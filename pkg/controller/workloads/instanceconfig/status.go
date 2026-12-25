/*
Copyright (C) 2022-2026 ApeCloud Co., Ltd

This file is part of KubeBlocks project

This program is free software: you can redistribute it and/or modify
it under the terms of the GNU Affero General Public License as published by
the Free Software Foundation, either version 3 of the License, or
(at your option) any later version.

This program is distributed in the hope that it will be useful
but WITHOUT ANY WARRANTY; without even the implied warranty of
MERCHANTABILITY or FITNESS FOR A PARTICULAR PURPOSE.  See the
GNU Affero General Public License for more details.

You should have received a copy of the GNU Affero General Public License
along with this program.  If not, see <http://www.gnu.org/licenses/>.
*/

package instanceconfig

import (
	"errors"
	"slices"
	"strings"

	"k8s.io/utils/ptr"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

// WithErrors combines observed Pod hashes with errors that still describe
// the current target. A missing hash alone is not evidence of failure.
func WithErrors(desired []workloads.ConfigTemplate, applied, previous []workloads.InstanceConfigStatus) []workloads.InstanceConfigStatus {
	result := applied
	for _, status := range previous {
		if status.Reconfigure == nil || !matchesTarget(desired, status) {
			continue
		}
		if !slices.ContainsFunc(applied, func(s workloads.InstanceConfigStatus) bool { return s.Name == status.Name }) {
			result = append(result, status)
		}
	}
	if len(result) > len(applied) {
		sortConfigs(result)
	}
	return result
}

// ForTarget discards stale reload errors when publishing a new desired
// configuration, including while an Instance still has the previous spec.
func ForTarget(desired []workloads.ConfigTemplate, observed []workloads.InstanceConfigStatus) []workloads.InstanceConfigStatus {
	var result []workloads.InstanceConfigStatus
	for _, status := range observed {
		if status.Reconfigure == nil || matchesTarget(desired, status) {
			result = append(result, status)
		}
	}
	return result
}

func matchesTarget(desired []workloads.ConfigTemplate, status workloads.InstanceConfigStatus) bool {
	for _, config := range desired {
		if config.Name == status.Name {
			return synchronousReload(config) && status.Reconfigure.ConfigHash == ptr.Deref(config.ConfigHash, "")
		}
	}
	return false
}

func sortConfigs(configs []workloads.InstanceConfigStatus) {
	slices.SortFunc(configs, func(a, b workloads.InstanceConfigStatus) int {
		return strings.Compare(a.Name, b.Name)
	})
}

// The Pod update commits before the owner's status. Withdraw the corresponding
// observations in that same pass, even if a later action result cannot be saved.
func discardInvalidated(observed *[]workloads.InstanceConfigStatus, hashes map[string]string) {
	*observed = slices.DeleteFunc(*observed, func(status workloads.InstanceConfigStatus) bool {
		_, applied := hashes[status.Name]
		return status.ConfigHash != nil && !applied
	})
}

func updateReloadError(observed *[]workloads.InstanceConfigStatus, config workloads.ConfigTemplate, err error) {
	if err == nil {
		// A later action may still block replacement. Clear this error without
		// publishing a hash before the replacement Pod exists.
		*observed = slices.DeleteFunc(*observed, func(status workloads.InstanceConfigStatus) bool {
			return status.Name == config.Name && status.Reconfigure != nil
		})
		return
	}
	entry := workloads.InstanceConfigStatus{Name: config.Name, Reconfigure: reloadFailure(config, err)}
	for i := range *observed {
		if (*observed)[i].Name == config.Name {
			(*observed)[i] = entry
			return
		}
	}
	*observed = append(*observed, entry)
	sortConfigs(*observed)
}

func reloadFailure(config workloads.ConfigTemplate, err error) *workloads.ReconfigureStatus {
	failure := &workloads.ReconfigureStatus{
		ConfigHash: ptr.Deref(config.ConfigHash, ""),
		Result:     workloads.ReconfigureUnknown,
		Reason:     "ActionResultUnknown",
		Message:    "Could not confirm the reconfigure action result.",
	}
	switch {
	case errors.Is(err, lifecycle.ErrActionFailed):
		failure.Result = workloads.ReconfigureFailed
		failure.Reason = "ActionFailed"
		failure.Message = "The reconfigure action failed."
	case errors.Is(err, lifecycle.ErrActionTimedOut):
		failure.Reason = "ActionTimedOut"
		failure.Message = "The reconfigure action timed out."
	case !errors.Is(err, proto.ErrUnknown):
		// Internal errors and waiting responses can contain private details.
		return failure
	}
	// Only the default reload and this template's generated actions provide
	// user-facing diagnostics. Other custom actions may return raw errors.
	switch config.ReconfigureActionName {
	case "", "reconfigure-cmpd-" + config.Name, "reconfigure-user-" + config.Name:
		if message := lifecycle.ActionMessage(err); message != "" {
			failure.Message = message
		}
	}
	return failure
}
