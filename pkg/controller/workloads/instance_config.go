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

// InitPodConfigHashes initializes the applied hashes on a desired Pod.
func InitPodConfigHashes(configs []workloadsv1.ConfigTemplate, pod *corev1.Pod) error {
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

// Withdraw both the Pod hashes and their status observations before the first
// action, since a batch can fail after changing some values.
func invalidateConfigHashes(hashes map[string]string, configs []workloadsv1.ConfigTemplate, observed *[]workloadsv1.InstanceConfigStatus) bool {
	before := len(hashes)
	for _, config := range configs {
		if hasSyncReconfigureExec(config) {
			delete(hashes, config.Name)
		}
	}
	if len(hashes) == before {
		return false
	}
	if observed != nil {
		*observed = slices.DeleteFunc(*observed, func(status workloadsv1.InstanceConfigStatus) bool {
			_, applied := hashes[status.Name]
			return status.ConfigHash != nil && !applied
		})
	}
	return true
}

// ConfigStatusFromPod reports applied hashes and retains a current reconfigure
// error only while the Pod has no applied hash for that configuration.
func ConfigStatusFromPod(pod *corev1.Pod, desired []workloadsv1.ConfigTemplate,
	previous []workloadsv1.InstanceConfigStatus) ([]workloadsv1.InstanceConfigStatus, error) {
	hashes, err := readConfigHashes(pod)
	if err != nil {
		return nil, err
	}
	var configs []workloadsv1.InstanceConfigStatus
	for name, hash := range hashes {
		configs = append(configs, workloadsv1.InstanceConfigStatus{Name: name, ConfigHash: ptr.To(hash)})
	}
	for _, status := range previous {
		if _, applied := hashes[status.Name]; !applied && isCurrentReconfigureError(desired, status) {
			configs = append(configs, status)
		}
	}
	sortConfigStatuses(configs)
	return configs, nil
}

// ConfigsToUpdate returns configurations whose applied hash is missing or differs from the desired hash.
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

type reconfigureLifecycleFactory func(*kbappsv1.Action) (lifecycle.Lifecycle, error)

func hasSyncReconfigureExec(config workloadsv1.ConfigTemplate) bool {
	action := config.Reconfigure
	return action != nil && action.Exec != nil && !action.NonBlocking
}

// ExecuteReconfigureActions executes the actions selected for this Pod in spec order.
// It withdraws affected hashes before synchronous Exec and publishes them on
// success for in-place updates. A replacement Pod starts with the desired hashes.
func ExecuteReconfigureActions(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, pending []workloadsv1.ConfigTemplate,
	recreate bool, observed *[]workloadsv1.InstanceConfigStatus, newLifecycle reconfigureLifecycleFactory) (kubebuilderx.Result, error) {
	if res, err := filterReconfigureActionsForPod(pending, pod); err != nil || res != kubebuilderx.Continue {
		return res, err
	}
	batch, hasSyncExec := selectReconfigureBatch(pending, recreate)
	var hashes map[string]string
	if hasSyncExec {
		var err error
		hashes, err = readConfigHashes(pod)
		if err != nil {
			return kubebuilderx.Continue, err
		}
		if invalidateConfigHashes(hashes, batch, observed) {
			return updateConfigHashesAndRequeue(tree, pod, hashes)
		}
	}

	for _, config := range batch {
		if config.Reconfigure == nil {
			continue
		}
		res, err := executeReconfigureAction(tree, pod, config, recreate, observed, newLifecycle)
		if err != nil || res != kubebuilderx.Continue {
			return res, err
		}
	}

	// Publishing hashes on an old Pod could cancel a policy-required replacement.
	if recreate || !hasSyncExec {
		return kubebuilderx.Continue, nil
	}
	for _, config := range batch {
		hashes[config.Name] = ptr.Deref(config.ConfigHash, "")
	}
	return updateConfigHashesAndRequeue(tree, pod, hashes)
}

// Commit each in-place synchronous Exec before processing the next configuration.
// All actions preceding a replacement must finish in the pass that deletes the Pod.
func selectReconfigureBatch(pending []workloadsv1.ConfigTemplate, recreate bool) ([]workloadsv1.ConfigTemplate, bool) {
	for i, config := range pending {
		if hasSyncReconfigureExec(config) {
			if recreate {
				return pending, true
			}
			return pending[:i+1], true
		}
	}
	return pending, false
}

func executeReconfigureAction(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, config workloadsv1.ConfigTemplate,
	recreate bool, observed *[]workloadsv1.InstanceConfigStatus, newLifecycle reconfigureLifecycleFactory) (kubebuilderx.Result, error) {
	if !hasSyncReconfigureExec(config) {
		err := invokeReconfigureViaLifecycle(tree, config, newLifecycle, "")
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
	err := invokeReconfigureViaLifecycle(tree, config, newLifecycle, pod.Name)
	if errors.Is(err, lifecycle.ErrPreconditionFailed) {
		return kubebuilderx.RetryAfter(time.Second), nil
	}
	if observed != nil {
		updateReconfigureError(observed, config, err)
	}
	if err != nil {
		// Returning the action error would discard the status change at Commit.
		return kubebuilderx.RetryAfter(5 * time.Second), nil
	}
	return kubebuilderx.Continue, nil
}

func updateConfigHashesAndRequeue(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, hashes map[string]string) (kubebuilderx.Result, error) {
	updated := pod.DeepCopy()
	if err := writeConfigHashes(updated, hashes); err != nil {
		return kubebuilderx.Continue, err
	}
	return kubebuilderx.RetryAfter(0), tree.Update(updated)
}

func invokeReconfigureViaLifecycle(tree *kubebuilderx.ObjectTree, config workloadsv1.ConfigTemplate, newLifecycle reconfigureLifecycleFactory, podName string) error {
	lfa, err := newLifecycle(config.Reconfigure)
	if err != nil {
		return err
	}
	opts := reconfigureOptions(config, podName)
	if config.ReconfigureActionName == "" {
		return lfa.Reconfigure(tree.Context, nil, opts, config.Parameters)
	}
	return lfa.UserDefined(tree.Context, nil, opts, config.ReconfigureActionName, config.Reconfigure, config.Parameters)
}

func reconfigureOptions(config workloadsv1.ConfigTemplate, podName string) *lifecycle.Options {
	opts := &lifecycle.Options{Arguments: config.ReconfigureArgs}
	selector := effectiveReconfigureSelector(config.Reconfigure)
	if podName != "" && (selector == kbappsv1.AnyReplica || selector == kbappsv1.AllReplicas || syncExecTargetsRoleOrOrdinal(config)) {
		// Run on the admitted Pod whose hash and status we update.
		opts.TargetPodName = podName
	} else if len(opts.Arguments) == 0 {
		return nil
	}
	return opts
}

func effectiveReconfigureSelector(action *kbappsv1.Action) kbappsv1.TargetPodSelector {
	if action.TargetPodSelector == "" && action.Exec != nil {
		return action.Exec.TargetPodSelector
	}
	return action.TargetPodSelector
}

func syncExecTargetsRoleOrOrdinal(config workloadsv1.ConfigTemplate) bool {
	if !hasSyncReconfigureExec(config) {
		return false
	}
	selector := effectiveReconfigureSelector(config.Reconfigure)
	return selector == kbappsv1.RoleSelector || selector == kbappsv1.OrdinalSelector
}

// inPlaceReconfigureRole returns the role that needs an action for this delivery.
// A replacement Pod starts with the desired configuration independently of role.
func inPlaceReconfigureRole(config workloadsv1.ConfigTemplate, policy workloadsv1.PodUpdatePolicyType) string {
	if policy == kbappsv1.ReCreatePodUpdatePolicyType || ptr.Deref(config.Restart, false) || !hasSyncReconfigureExec(config) ||
		effectiveReconfigureSelector(config.Reconfigure) != kbappsv1.RoleSelector {
		return ""
	}
	if config.Reconfigure.TargetPodSelector == "" {
		return config.Reconfigure.Exec.MatchingKey
	}
	return config.Reconfigure.MatchingKey
}

// InvalidateConfigHashesOnRoleChange clears hashes when a Pod gains a role
// that requires an in-place action or loses its non-target role during an election.
func InvalidateConfigHashesOnRoleChange(pod *corev1.Pod, configs []workloadsv1.ConfigTemplate, previous, current string, policy workloadsv1.PodUpdatePolicyType) (bool, error) {
	if previous == "" || previous == current {
		return false, nil
	}
	var affected []workloadsv1.ConfigTemplate
	for _, config := range configs {
		role := inPlaceReconfigureRole(config, policy)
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

// filterReconfigureActionsForPod clears actions that do not target this Pod.
// The configuration and its restart policy still apply.
func filterReconfigureActionsForPod(pending []workloadsv1.ConfigTemplate, pod *corev1.Pod) (kubebuilderx.Result, error) {
	for i, config := range pending {
		if !syncExecTargetsRoleOrOrdinal(config) {
			continue
		}
		if effectiveReconfigureSelector(config.Reconfigure) == kbappsv1.RoleSelector && pod.Labels[constant.RoleLabelKey] == "" {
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

// CheckReconfigureTargets checks role and ordinal selectors across the Pod set.
// It waits for a match and rejects an ordinal shared by multiple Pods.
func CheckReconfigureTargets(pending []workloadsv1.ConfigTemplate, pods []*corev1.Pod) (kubebuilderx.Result, error) {
	for _, config := range pending {
		if !syncExecTargetsRoleOrOrdinal(config) {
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

// CheckInstanceReconfigureTargets checks changed configurations before updating an Instance.
// Only the InstanceSet can detect missing roles or ambiguous ordinals across members.
// Each Instance checks its own Pod before running the action.
func CheckInstanceReconfigureTargets(current, desired *workloadsv1.Instance, members []*workloadsv1.Instance) (kubebuilderx.Result, error) {
	var pending []workloadsv1.ConfigTemplate
	for _, config := range desired.Spec.Configs {
		if !syncExecTargetsRoleOrOrdinal(config) {
			continue
		}
		// Without declared roles, only the Instance can see the Pod's role label.
		if effectiveReconfigureSelector(config.Reconfigure) == kbappsv1.RoleSelector && len(desired.Spec.Roles) == 0 {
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
	return CheckReconfigureTargets(pending, candidates)
}

// ConfigStatusFromInstance keeps observed hashes and only errors for the desired target.
func ConfigStatusFromInstance(inst, desired *workloadsv1.Instance) []workloadsv1.InstanceConfigStatus {
	if intctrlutil.IsInstanceTerminating(inst) {
		return nil
	}
	var result []workloadsv1.InstanceConfigStatus
	for _, status := range inst.Status.Configs {
		if status.Reconfigure == nil || (desired != nil && isCurrentReconfigureError(desired.Spec.Configs, status)) {
			result = append(result, status)
		}
	}
	return result
}

func isCurrentReconfigureError(desired []workloadsv1.ConfigTemplate, status workloadsv1.InstanceConfigStatus) bool {
	if status.Reconfigure == nil {
		return false
	}
	for _, config := range desired {
		if config.Name == status.Name {
			return hasSyncReconfigureExec(config) && status.Reconfigure.ConfigHash == ptr.Deref(config.ConfigHash, "")
		}
	}
	return false
}

func sortConfigStatuses(statuses []workloadsv1.InstanceConfigStatus) {
	slices.SortFunc(statuses, func(a, b workloadsv1.InstanceConfigStatus) int {
		return strings.Compare(a.Name, b.Name)
	})
}

func updateReconfigureError(observed *[]workloadsv1.InstanceConfigStatus, config workloadsv1.ConfigTemplate, err error) {
	if err == nil {
		// A later action may still block replacement. Clear this error without
		// publishing a hash before the replacement Pod exists.
		*observed = slices.DeleteFunc(*observed, func(status workloadsv1.InstanceConfigStatus) bool {
			return status.Name == config.Name && status.Reconfigure != nil
		})
		return
	}
	entry := workloadsv1.InstanceConfigStatus{Name: config.Name, Reconfigure: reconfigureErrorStatus(config, err)}
	for i := range *observed {
		if (*observed)[i].Name == config.Name {
			(*observed)[i] = entry
			return
		}
	}
	*observed = append(*observed, entry)
	sortConfigStatuses(*observed)
}

func reconfigureErrorStatus(config workloadsv1.ConfigTemplate, err error) *workloadsv1.ReconfigureStatus {
	status := &workloadsv1.ReconfigureStatus{
		ConfigHash: ptr.Deref(config.ConfigHash, ""),
		Result:     workloadsv1.ReconfigureUnknown,
		Reason:     "ActionResultUnknown",
		Message:    "Could not confirm the reconfigure action result.",
	}
	switch {
	case errors.Is(err, lifecycle.ErrActionFailed):
		status.Result = workloadsv1.ReconfigureFailed
		status.Reason = "ActionFailed"
		status.Message = "The reconfigure action failed."
	case errors.Is(err, lifecycle.ErrActionTimedOut):
		status.Reason = "ActionTimedOut"
		status.Message = "The reconfigure action timed out."
	case !errors.Is(err, proto.ErrUnknown):
		// Internal errors and waiting responses can contain private details.
		return status
	}
	// Only the default reconfigure action and this template's generated actions provide
	// user-facing diagnostics. Other custom actions may return raw errors.
	switch config.ReconfigureActionName {
	case "", "reconfigure-cmpd-" + config.Name, "reconfigure-user-" + config.Name:
		if message := lifecycle.ActionMessage(err); message != "" {
			status.Message = message
		}
	}
	return status
}
