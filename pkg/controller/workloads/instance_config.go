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

package workloads

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloadsv1 "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/instancetemplate"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	kbagt "github.com/apecloud/kubeblocks/pkg/kbagent"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

// ConfigsToPod initializes the applied hashes on a desired Pod.
func ConfigsToPod(configs []workloadsv1.ConfigTemplate, pod *corev1.Pod) error {
	if len(configs) == 0 {
		return nil
	}
	hashes := make(map[string]string, len(configs))
	for _, config := range configs {
		hashes[config.Name] = ptr.Deref(config.ConfigHash, "")
	}
	return writeConfigHashes(pod, hashes)
}

func writeConfigHashes(pod *corev1.Pod, hashes map[string]string) error {
	data, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	if pod.Annotations == nil {
		pod.Annotations = make(map[string]string)
	}
	pod.Annotations[constant.CMInsConfigurationHashLabelKey] = string(data)
	return nil
}

func readConfigHashes(pod *corev1.Pod) (map[string]string, error) {
	var hashes map[string]string
	if raw := pod.Annotations[constant.CMInsConfigurationHashLabelKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &hashes); err != nil {
			return nil, err
		}
	}
	if hashes == nil {
		hashes = make(map[string]string)
	}
	return hashes, nil
}

func invalidateConfigHashes(hashes map[string]string, configs []workloadsv1.ConfigTemplate) bool {
	before := len(hashes)
	for _, config := range configs {
		if synchronousReload(config) {
			delete(hashes, config.Name)
		}
	}
	return len(hashes) != before
}

// ConfigsFromPod returns only configurations with an applied hash.
func ConfigsFromPod(pod *corev1.Pod) ([]workloadsv1.InstanceConfigStatus, error) {
	hashes, err := readConfigHashes(pod)
	if err != nil {
		return nil, err
	}
	var configs []workloadsv1.InstanceConfigStatus
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		configs = append(configs, workloadsv1.InstanceConfigStatus{Name: name, ConfigHash: ptr.To(hashes[name])})
	}
	return configs, nil
}

// ConfigsToUpdate distinguishes a missing entry from an applied empty hash.
func ConfigsToUpdate(desired []workloadsv1.ConfigTemplate, pod *corev1.Pod) ([]workloadsv1.ConfigTemplate, error) {
	if len(desired) == 0 {
		return nil, nil
	}
	hashes, err := readConfigHashes(pod)
	if err != nil {
		return nil, err
	}
	var pending []workloadsv1.ConfigTemplate
	for _, config := range desired {
		if hash, ok := hashes[config.Name]; !ok || hash != ptr.Deref(config.ConfigHash, "") {
			pending = append(pending, config)
		}
	}
	return pending, nil
}

// ConfigsRequireRestart reports pending configurations that require Pod replacement.
func ConfigsRequireRestart(configs []workloadsv1.ConfigTemplate, pod *corev1.Pod) (bool, []string, error) {
	pending, err := ConfigsToUpdate(configs, pod)
	if err != nil {
		return false, nil, err
	}
	var names []string
	for _, config := range pending {
		if ptr.Deref(config.Restart, false) {
			names = append(names, config.Name)
		}
	}
	return len(names) > 0, names, nil
}

type reloadActionFactory func(*kbappsv1.Action) (lifecycle.Lifecycle, error)

func synchronousReload(config workloadsv1.ConfigTemplate) bool {
	action := config.Reconfigure
	return action != nil && action.Exec != nil && !action.NonBlocking
}

// ReconcileConfigs runs mounted configuration changes in spec order. The Pod update
// policy decides whether success is published in place or by a replacement.
func ReconcileConfigs(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, pending []workloadsv1.ConfigTemplate,
	recreate bool, observed *[]workloadsv1.InstanceConfigStatus, newAction reloadActionFactory) (kubebuilderx.Result, error) {
	if res, err := selectPodReloads(pending, pod); err != nil || res != kubebuilderx.Continue {
		return res, err
	}
	configs, hasReload := configsForPass(pending, recreate)
	var hashes map[string]string
	if hasReload {
		var err error
		hashes, err = readConfigHashes(pod)
		if err != nil {
			return kubebuilderx.Continue, err
		}
		// A batch can fail after changing some values. Commit invalidation
		// before the first call, even when the old Pod is due for replacement.
		if invalidateConfigHashes(hashes, configs) {
			if observed != nil {
				discardInvalidated(observed, hashes)
			}
			return updateConfigHashes(tree, pod, hashes)
		}
	}

	for _, config := range configs {
		if config.Reconfigure == nil {
			continue
		}
		res, err := runReloadAction(tree, pod, config, recreate, observed, newAction)
		if err != nil || res != kubebuilderx.Continue {
			return res, err
		}
	}

	// Publishing hashes on an old Pod could cancel a policy-required replacement.
	if recreate || !hasReload {
		return kubebuilderx.Continue, nil
	}
	for _, config := range configs {
		hashes[config.Name] = ptr.Deref(config.ConfigHash, "")
	}
	return updateConfigHashes(tree, pod, hashes)
}

// Commit each in-place reload before processing the next configuration. All
// actions preceding a replacement must finish in the pass that deletes the Pod.
func configsForPass(pending []workloadsv1.ConfigTemplate, recreate bool) ([]workloadsv1.ConfigTemplate, bool) {
	for i, config := range pending {
		if synchronousReload(config) {
			if recreate {
				return pending, true
			}
			return pending[:i+1], true
		}
	}
	return pending, false
}

func runReloadAction(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, config workloadsv1.ConfigTemplate,
	recreate bool, observed *[]workloadsv1.InstanceConfigStatus, newAction reloadActionFactory) (kubebuilderx.Result, error) {
	if !synchronousReload(config) {
		err := invokeReload(tree, config, newAction, "")
		if errors.Is(err, lifecycle.ErrPreconditionFailed) {
			return kubebuilderx.Continue, intctrlutil.NewDelayedRequeueError(time.Second,
				fmt.Sprintf("replicas not up-to-date when reconfiguring: %s", err.Error()))
		}
		if errors.Is(err, lifecycle.ErrActionNotDefined) {
			return kubebuilderx.Continue, nil
		}
		return kubebuilderx.Continue, err
	}

	// Lifecycle skips Pods without an agent. Allow a planned replacement to
	// install the agent, but never confirm a skipped in-place action.
	if _, err := intctrlutil.GetPortByName(*pod, kbagt.ContainerName, kbagt.DefaultHTTPPortName); err != nil {
		if recreate {
			return kubebuilderx.Continue, nil
		}
		return kubebuilderx.RetryAfter(time.Second), nil
	}
	err := invokeReload(tree, config, newAction, pod.Name)
	if errors.Is(err, lifecycle.ErrPreconditionFailed) {
		return kubebuilderx.RetryAfter(time.Second), nil
	}
	if observed != nil {
		updateReloadError(observed, config, err)
	}
	if err != nil {
		// Returning the action error would discard the status change at Commit.
		return kubebuilderx.RetryAfter(5 * time.Second), nil
	}
	return kubebuilderx.Continue, nil
}

func updateConfigHashes(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, hashes map[string]string) (kubebuilderx.Result, error) {
	updated := pod.DeepCopy()
	if err := writeConfigHashes(updated, hashes); err != nil {
		return kubebuilderx.Continue, err
	}
	return kubebuilderx.RetryAfter(0), tree.Update(updated)
}

func invokeReload(tree *kubebuilderx.ObjectTree, config workloadsv1.ConfigTemplate, newAction reloadActionFactory, podName string) error {
	action, err := newAction(config.Reconfigure)
	if err != nil {
		return err
	}
	opts := reconfigureOptions(config, podName)
	if config.ReconfigureActionName == "" {
		return action.Reconfigure(tree.Context, nil, opts, config.Parameters)
	}
	return action.UserDefined(tree.Context, nil, opts, config.ReconfigureActionName, config.Reconfigure, config.Parameters)
}

func reconfigureOptions(config workloadsv1.ConfigTemplate, podName string) *lifecycle.Options {
	opts := &lifecycle.Options{Arguments: config.ReconfigureArgs}
	selector := reloadSelector(config.Reconfigure)
	if podName != "" && (selector == kbappsv1.AnyReplica || selector == kbappsv1.AllReplicas || selectiveReload(config)) {
		// Run on the admitted Pod whose hash and status we update.
		opts.TargetPodName = podName
	} else if len(opts.Arguments) == 0 {
		return nil
	}
	return opts
}

func reloadSelector(action *kbappsv1.Action) kbappsv1.TargetPodSelector {
	if action.TargetPodSelector == "" && action.Exec != nil {
		return action.Exec.TargetPodSelector
	}
	return action.TargetPodSelector
}

func selectiveReload(config workloadsv1.ConfigTemplate) bool {
	if !synchronousReload(config) {
		return false
	}
	selector := reloadSelector(config.Reconfigure)
	return selector == kbappsv1.RoleSelector || selector == kbappsv1.OrdinalSelector
}

// InPlaceReloadRole returns the role that needs an action for this delivery.
// A replacement Pod starts with the desired configuration independently of role.
func InPlaceReloadRole(config workloadsv1.ConfigTemplate, policy workloadsv1.PodUpdatePolicyType) string {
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
func InvalidateRoleDelivery(pod *corev1.Pod, configs []workloadsv1.ConfigTemplate, previous, current string, policy workloadsv1.PodUpdatePolicyType) (bool, error) {
	if previous == "" || previous == current {
		return false, nil
	}
	var affected []workloadsv1.ConfigTemplate
	for _, config := range configs {
		role := InPlaceReloadRole(config, policy)
		if role != "" && previous != role && (current == "" || current == role) {
			affected = append(affected, config)
		}
	}
	if len(affected) == 0 {
		return false, nil
	}
	hashes, err := readConfigHashes(pod)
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
	return true, writeConfigHashes(pod, hashes)
}

// selectPodReloads narrows the private pending list from ConfigsToUpdate. Non-targets
// keep their configuration delivery and restart policy, without running Exec.
func selectPodReloads(pending []workloadsv1.ConfigTemplate, pod *corev1.Pod) (kubebuilderx.Result, error) {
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
func CheckReloadTargets(pending []workloadsv1.ConfigTemplate, pods []*corev1.Pod) (kubebuilderx.Result, error) {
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
func CheckInstanceReloadTargets(current, desired *workloadsv1.Instance, members []*workloadsv1.Instance) (kubebuilderx.Result, error) {
	var pending []workloadsv1.ConfigTemplate
	for _, config := range desired.Spec.Configs {
		if !selectiveReload(config) {
			continue
		}
		// Without declared roles, only the Instance can see the Pod's role label.
		if reloadSelector(config.Reconfigure) == kbappsv1.RoleSelector && len(desired.Spec.Roles) == 0 {
			continue
		}
		if !slices.ContainsFunc(current.Spec.Configs, func(old workloadsv1.ConfigTemplate) bool {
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

// ConfigStatusWithErrors combines observed Pod hashes with errors that still describe
// the current target. A missing hash alone is not evidence of failure.
func ConfigStatusWithErrors(desired []workloadsv1.ConfigTemplate, applied, previous []workloadsv1.InstanceConfigStatus) []workloadsv1.InstanceConfigStatus {
	result := applied
	for _, status := range previous {
		if status.Reconfigure == nil || !matchesTarget(desired, status) {
			continue
		}
		if !slices.ContainsFunc(applied, func(s workloadsv1.InstanceConfigStatus) bool { return s.Name == status.Name }) {
			result = append(result, status)
		}
	}
	if len(result) > len(applied) {
		sortConfigs(result)
	}
	return result
}

// ConfigStatusForTarget discards stale reload errors when publishing a new desired
// configuration, including while an Instance still has the previous spec.
func ConfigStatusForTarget(desired []workloadsv1.ConfigTemplate, observed []workloadsv1.InstanceConfigStatus) []workloadsv1.InstanceConfigStatus {
	var result []workloadsv1.InstanceConfigStatus
	for _, status := range observed {
		if status.Reconfigure == nil || matchesTarget(desired, status) {
			result = append(result, status)
		}
	}
	return result
}

func matchesTarget(desired []workloadsv1.ConfigTemplate, status workloadsv1.InstanceConfigStatus) bool {
	for _, config := range desired {
		if config.Name == status.Name {
			return synchronousReload(config) && status.Reconfigure.ConfigHash == ptr.Deref(config.ConfigHash, "")
		}
	}
	return false
}

func sortConfigs(configs []workloadsv1.InstanceConfigStatus) {
	slices.SortFunc(configs, func(a, b workloadsv1.InstanceConfigStatus) int {
		return strings.Compare(a.Name, b.Name)
	})
}

// The Pod update commits before the owner's status. Withdraw the corresponding
// observations in that same pass, even if a later action result cannot be saved.
func discardInvalidated(observed *[]workloadsv1.InstanceConfigStatus, hashes map[string]string) {
	*observed = slices.DeleteFunc(*observed, func(status workloadsv1.InstanceConfigStatus) bool {
		_, applied := hashes[status.Name]
		return status.ConfigHash != nil && !applied
	})
}

func updateReloadError(observed *[]workloadsv1.InstanceConfigStatus, config workloadsv1.ConfigTemplate, err error) {
	if err == nil {
		// A later action may still block replacement. Clear this error without
		// publishing a hash before the replacement Pod exists.
		*observed = slices.DeleteFunc(*observed, func(status workloadsv1.InstanceConfigStatus) bool {
			return status.Name == config.Name && status.Reconfigure != nil
		})
		return
	}
	entry := workloadsv1.InstanceConfigStatus{Name: config.Name, Reconfigure: reloadFailure(config, err)}
	for i := range *observed {
		if (*observed)[i].Name == config.Name {
			(*observed)[i] = entry
			return
		}
	}
	*observed = append(*observed, entry)
	sortConfigs(*observed)
}

func reloadFailure(config workloadsv1.ConfigTemplate, err error) *workloadsv1.ReconfigureStatus {
	failure := &workloadsv1.ReconfigureStatus{
		ConfigHash: ptr.Deref(config.ConfigHash, ""),
		Result:     workloadsv1.ReconfigureUnknown,
		Reason:     "ActionResultUnknown",
		Message:    "Could not confirm the reconfigure action result.",
	}
	switch {
	case errors.Is(err, lifecycle.ErrActionFailed):
		failure.Result = workloadsv1.ReconfigureFailed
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
