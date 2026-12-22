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
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/instancetemplate"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
)

func reloadSelector(action *kbappsv1.Action) kbappsv1.TargetPodSelector {
	if action.TargetPodSelector == "" && action.Exec != nil {
		return action.Exec.TargetPodSelector
	}
	return action.TargetPodSelector
}

func selectiveReload(config workloads.ConfigTemplate) bool {
	if !synchronousReload(config) {
		return false
	}
	selector := reloadSelector(config.Reconfigure)
	return selector == kbappsv1.RoleSelector || selector == kbappsv1.OrdinalSelector
}

// InPlaceReloadRole returns the role that needs an action for this delivery.
// A replacement Pod starts with the desired configuration independently of role.
func InPlaceReloadRole(config workloads.ConfigTemplate, policy workloads.PodUpdatePolicyType) string {
	if policy == kbappsv1.ReCreatePodUpdatePolicyType || ptr.Deref(config.Restart, false) || !synchronousReload(config) ||
		reloadSelector(config.Reconfigure) != kbappsv1.RoleSelector {
		return ""
	}
	if config.Reconfigure.TargetPodSelector == "" {
		return config.Reconfigure.Exec.MatchingKey
	}
	return config.Reconfigure.MatchingKey
}

// InvalidateRoleDelivery withdraws a delivery hash before publishing a new
// role that requires Exec. During an election the previous non-target role
// can disappear first, so clear its delivery hash before losing that observation.
func InvalidateRoleDelivery(pod *corev1.Pod, configs []workloads.ConfigTemplate, previous, current string, policy workloads.PodUpdatePolicyType) (bool, error) {
	if previous == "" || previous == current {
		return false, nil
	}
	var affected []workloads.ConfigTemplate
	for _, config := range configs {
		role := InPlaceReloadRole(config, policy)
		if role != "" && previous != role && (current == "" || current == role) {
			affected = append(affected, config)
		}
	}
	if len(affected) == 0 {
		return false, nil
	}
	hashes, err := readHashes(pod)
	if err != nil {
		return false, err
	}
	before := len(hashes)
	for _, config := range affected {
		if hashes[config.Name] == ptr.Deref(config.ConfigHash, "") {
			delete(hashes, config.Name)
		}
	}
	if before == len(hashes) {
		return false, nil
	}
	return true, writeHashes(pod, hashes)
}

// selectPodReloads narrows the private pending list from ToUpdate. Non-targets
// keep their configuration delivery and restart policy, without running Exec.
func selectPodReloads(pending []workloads.ConfigTemplate, pod *corev1.Pod) (kubebuilderx.Result, error) {
	for i, config := range pending {
		if !selectiveReload(config) {
			continue
		}
		if reloadSelector(config.Reconfigure) == kbappsv1.RoleSelector && pod.Labels[constant.RoleLabelKey] == "" {
			return kubebuilderx.RetryAfter(time.Second), nil
		}
		targets, err := lifecycle.SelectTargetPods([]*corev1.Pod{pod}, pod, config.Reconfigure)
		if err != nil {
			return kubebuilderx.Continue, err
		}
		if len(targets) == 0 {
			pending[i].Reconfigure = nil
		}
	}
	return kubebuilderx.Continue, nil
}

// CheckReloadTargets checks the whole set before treating a non-target as
// delivery-only. One Pod cannot distinguish an unmatched or ambiguous selector.
func CheckReloadTargets(pending []workloads.ConfigTemplate, pods []*corev1.Pod) (kubebuilderx.Result, error) {
	for _, config := range pending {
		if !selectiveReload(config) {
			continue
		}
		targets, err := lifecycle.SelectTargetPods(pods, nil, config.Reconfigure)
		if err != nil {
			return kubebuilderx.Continue, err
		}
		if len(targets) == 0 {
			return kubebuilderx.RetryAfter(time.Second), nil
		}
	}
	return kubebuilderx.Continue, nil
}

// CheckInstanceReloadTargets uses only Instance identities and observed roles
// before handoff. The Instance checks its actual Pod again before execution.
func CheckInstanceReloadTargets(current, desired *workloads.Instance, members []*workloads.Instance) (kubebuilderx.Result, error) {
	var pending []workloads.ConfigTemplate
	for _, config := range desired.Spec.Configs {
		if !selectiveReload(config) {
			continue
		}
		// Without declared roles, only the Instance can see the Pod's role label.
		if reloadSelector(config.Reconfigure) == kbappsv1.RoleSelector && len(desired.Spec.Roles) == 0 {
			continue
		}
		if !slices.ContainsFunc(current.Spec.Configs, func(old workloads.ConfigTemplate) bool {
			return old.Name == config.Name && ptr.Equal(old.ConfigHash, config.ConfigHash)
		}) {
			pending = append(pending, config)
		}
	}
	if len(pending) == 0 {
		return kubebuilderx.Continue, nil
	}
	pending = instancetemplate.ConfigsForMountedVolumes(pending, &corev1.Pod{Spec: current.Spec.Template.Spec}, &corev1.Pod{Spec: desired.Spec.Template.Spec})
	// SelectTargetPods only needs name and role for Ordinal and Role.
	candidates := make([]*corev1.Pod, 0, len(members))
	for _, member := range members {
		pod := &corev1.Pod{}
		pod.Name = member.Name
		pod.Labels = map[string]string{constant.RoleLabelKey: member.Status.Role}
		candidates = append(candidates, pod)
	}
	return CheckReloadTargets(pending, candidates)
}
