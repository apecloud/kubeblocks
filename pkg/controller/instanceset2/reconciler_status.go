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

package instanceset2

import (
	"encoding/json"
	"fmt"
	"slices"
	"sort"
	"time"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	instctrl "github.com/apecloud/kubeblocks/pkg/controller/instance"
	"github.com/apecloud/kubeblocks/pkg/controller/instancetemplate"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	"github.com/apecloud/kubeblocks/pkg/controller/revisionmap"
	workloadctrl "github.com/apecloud/kubeblocks/pkg/controller/workloads"
	"github.com/apecloud/kubeblocks/pkg/controller/workloads/instancestatus"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

func NewStatusReconciler() kubebuilderx.Reconciler {
	return &statusReconciler{}
}

type statusReconciler struct{}

var _ kubebuilderx.Reconciler = &statusReconciler{}

func (r *statusReconciler) PreCondition(tree *kubebuilderx.ObjectTree) *kubebuilderx.CheckResult {
	if tree.GetRoot() == nil || model.IsObjectDeleting(tree.GetRoot()) {
		return kubebuilderx.ConditionUnsatisfied
	}
	return kubebuilderx.ConditionSatisfied
}

func (r *statusReconciler) Reconcile(tree *kubebuilderx.ObjectTree) (kubebuilderx.Result, error) {
	its, _ := tree.GetRoot().(*workloads.InstanceSet)

	instanceList := instancesForStatus(tree, its)
	// A child may have withdrawn its applied hash since the last status pass.
	// Refresh configs before publishing the new generation, even if the child
	// has not received the new target yet.
	if model.IsObjectUpdating(its) {
		return kubebuilderx.Continue, refreshConfigStatus(tree, its, instanceList)
	}
	assignments, templateNames, err := instancetemplate.BuildAssignments(tree, its)
	if err != nil {
		if instancetemplate.IsAssignmentIncomplete(err) {
			return kubebuilderx.Continue, nil
		}
		return kubebuilderx.Continue, err
	}
	replicas := int32(0)
	currentReplicas, updatedReplicas := int32(0), int32(0)
	readyReplicas, availableReplicas := int32(0), int32(0)
	notReadyNames := sets.New[string]()
	for _, assignment := range assignments {
		notReadyNames.Insert(assignment.InstanceName)
	}
	notAvailableNames := notReadyNames.Clone()
	currentRevisions := map[string]string{}
	updateRevisions, err := revisionmap.Decode(its.Status.UpdateRevisions)
	if err != nil {
		return kubebuilderx.Continue, err
	}

	template2TemplatesStatus := map[string]*workloads.InstanceTemplateStatus{}
	template2TotalReplicas := map[string]int32{}
	for _, template := range its.Spec.Instances {
		templateReplicas := int32(1)
		if template.Replicas != nil {
			templateReplicas = *template.Replicas
		}
		template2TotalReplicas[template.Name] = templateReplicas
	}

	for _, inst := range instanceList {
		templateName := getInstanceTemplateName(inst)
		if template2TemplatesStatus[templateName] == nil {
			template2TemplatesStatus[templateName] = &workloads.InstanceTemplateStatus{
				Name: templateName,
			}
		}
		if hasObservedStoppedRuntime(inst) {
			continue
		}
		{
			replicas++
			template2TemplatesStatus[templateName].Replicas++
		}
		if intctrlutil.IsInstanceReady(inst) {
			readyReplicas++
			template2TemplatesStatus[templateName].ReadyReplicas++
			notReadyNames.Delete(inst.Name)
			if its.Spec.MinReadySeconds == 0 ||
				(inst.Spec.MinReadySeconds >= its.Spec.MinReadySeconds && intctrlutil.IsInstanceAvailable(inst)) {
				availableReplicas++
				template2TemplatesStatus[templateName].AvailableReplicas++
				notAvailableNames.Delete(inst.Name)
			}
		}
		currentRevisions[inst.Name] = getInstanceRevision(inst)
		if !intctrlutil.IsInstanceTerminating(inst) {
			if !isStopRequested(its) && isInstanceUpdatedWithRevisions(inst, currentRevisions[inst.Name], updateRevisions) {
				updatedReplicas++
				template2TemplatesStatus[templateName].UpdatedReplicas++
			} else {
				currentReplicas++
				template2TemplatesStatus[templateName].CurrentReplicas++
			}
		}
	}
	its.Status.Replicas = replicas
	its.Status.ReadyReplicas = readyReplicas
	its.Status.AvailableReplicas = availableReplicas
	its.Status.CurrentReplicas = currentReplicas
	its.Status.UpdatedReplicas = updatedReplicas
	its.Status.CurrentRevisions, _ = revisionmap.Encode(currentRevisions)
	its.Status.TemplatesStatus = buildTemplatesStatus(template2TemplatesStatus)
	// all pods have been updated
	totalReplicas := int32(1)
	if its.Spec.Replicas != nil {
		totalReplicas = *its.Spec.Replicas
	}
	if its.Status.Replicas == totalReplicas && its.Status.UpdatedReplicas == totalReplicas {
		its.Status.CurrentRevision = its.Status.UpdateRevision
		its.Status.CurrentReplicas = totalReplicas
	}
	for idx, templateStatus := range its.Status.TemplatesStatus {
		templateTotalReplicas := template2TotalReplicas[templateStatus.Name]
		if templateStatus.Replicas == templateTotalReplicas && templateStatus.UpdatedReplicas == templateTotalReplicas {
			its.Status.TemplatesStatus[idx].CurrentReplicas = templateTotalReplicas
		}
	}

	readyCondition, err := buildReadyCondition(its, notReadyNames.Len() == 0, notReadyNames)
	if err != nil {
		return kubebuilderx.Continue, err
	}
	meta.SetStatusCondition(&its.Status.Conditions, *readyCondition)

	availableCondition, err := buildAvailableCondition(its, notAvailableNames.Len() == 0, notAvailableNames)
	if err != nil {
		return kubebuilderx.Continue, err
	}
	meta.SetStatusCondition(&its.Status.Conditions, *availableCondition)

	// 3. set InstanceFailure condition
	failureCondition, err := buildFailureCondition(its, instanceList)
	if err != nil {
		return kubebuilderx.Continue, err
	}
	if failureCondition != nil {
		meta.SetStatusCondition(&its.Status.Conditions, *failureCondition)
	} else {
		meta.RemoveStatusCondition(&its.Status.Conditions, string(workloads.InstanceFailure))
	}

	if err = r.reconcileRestoreCondition(tree, its, instanceList); err != nil {
		return kubebuilderx.Continue, err
	}

	// 4. set instance status
	if err := setInstanceStatus(tree, its, instanceList, assignments, templateNames); err != nil {
		return kubebuilderx.Continue, err
	}

	pendingLifecycle := isStopRequested(its)
	for _, inst := range instanceList {
		pendingLifecycle = pendingLifecycle || ptr.Deref(inst.Spec.Stop, false)
	}
	if !pendingLifecycle && its.Spec.MinReadySeconds > 0 && availableReplicas != readyReplicas {
		return kubebuilderx.ContinueWithRetryAfter(time.Second), nil
	}
	return kubebuilderx.Continue, nil
}

func (r *statusReconciler) reconcileRestoreCondition(tree *kubebuilderx.ObjectTree, its *workloads.InstanceSet, instances []*workloads.Instance) error {
	restoreCond := meta.FindStatusCondition(its.Status.Conditions, string(workloads.InstanceRestore))
	if restoreCond != nil && (restoreCond.Status == metav1.ConditionTrue || restoreCond.Status == metav1.ConditionFalse) {
		return nil
	}
	condition, err := buildRestoreCondition(tree, its, instances)
	if err != nil {
		return err
	}
	if condition == nil {
		meta.RemoveStatusCondition(&its.Status.Conditions, string(workloads.InstanceRestore))
		return nil
	}
	meta.SetStatusCondition(&its.Status.Conditions, *condition)
	return nil
}

func buildRestoreCondition(tree *kubebuilderx.ObjectTree, its *workloads.InstanceSet, instances []*workloads.Instance) (*metav1.Condition, error) {
	desiredInstances, _, err := buildDesiredInstancesByName(tree, its)
	if err != nil {
		return nil, err
	}
	expectedNames := sets.New[string]()
	for name, inst := range desiredInstances {
		for i := range inst.Spec.VolumeClaimTemplates {
			if inst.Spec.VolumeClaimTemplates[i].Annotations[constant.RestoreSourceKindAnnotationKey] != "" {
				expectedNames.Insert(name)
				break
			}
		}
	}
	if expectedNames.Len() == 0 {
		return nil, nil
	}

	instancesByName := make(map[string]*workloads.Instance, len(instances))
	for _, inst := range instances {
		instancesByName[inst.Name] = inst
	}
	completed := 0
	waiting := sets.New[string]()
	for name := range expectedNames {
		inst := instancesByName[name]
		if inst == nil {
			waiting.Insert(name)
			continue
		}
		cond := meta.FindStatusCondition(inst.Status.Conditions, string(workloads.InstanceRestore))
		if cond == nil || cond.Status == metav1.ConditionUnknown {
			waiting.Insert(name)
			continue
		}
		if cond.Status == metav1.ConditionFalse {
			return &metav1.Condition{
				Type:               string(workloads.InstanceRestore),
				Status:             metav1.ConditionFalse,
				ObservedGeneration: its.Generation,
				Reason:             workloads.ReasonRestoreFailed,
				Message:            fmt.Sprintf("Instance %s restore failed: %s", inst.Name, cond.Message),
			}, nil
		}
		if cond.Status == metav1.ConditionTrue {
			completed++
		}
	}
	if completed == expectedNames.Len() {
		return &metav1.Condition{
			Type:               string(workloads.InstanceRestore),
			Status:             metav1.ConditionTrue,
			ObservedGeneration: its.Generation,
			Reason:             workloads.ReasonRestoreCompleted,
			Message:            "All initial restore Instances have completed",
		}, nil
	}
	message, err := buildConditionMessageWithNames(waiting.UnsortedList())
	if err != nil {
		return nil, err
	}
	return &metav1.Condition{
		Type:               string(workloads.InstanceRestore),
		Status:             metav1.ConditionUnknown,
		ObservedGeneration: its.Generation,
		Reason:             workloads.ReasonRestoreRunning,
		Message:            fmt.Sprintf("Waiting for initial restore Instances to complete: %s", message),
	}, nil
}

func getInstanceTemplateName(inst *workloads.Instance) string {
	if inst.Labels == nil {
		return ""
	}
	if templateName := inst.Labels[instancetemplate.TemplateNameLabelKey]; templateName != "" {
		return templateName
	}
	return inst.Labels[constant.KBAppInstanceTemplateLabelKey]
}

func buildConditionMessageWithNames(instanceNames []string) ([]byte, error) {
	baseSort(instanceNames, func(i int) (string, int) {
		return parseParentNameAndOrdinal(instanceNames[i])
	}, nil, true)
	return json.Marshal(instanceNames)
}

func buildTemplatesStatus(template2TemplatesStatus map[string]*workloads.InstanceTemplateStatus) []workloads.InstanceTemplateStatus {
	var templatesStatus []workloads.InstanceTemplateStatus
	for templateName, templateStatus := range template2TemplatesStatus {
		if len(templateName) == 0 {
			continue
		}
		templatesStatus = append(templatesStatus, *templateStatus)
	}
	sort.Slice(templatesStatus, func(i, j int) bool {
		return templatesStatus[i].Name < templatesStatus[j].Name
	})
	return templatesStatus
}

func buildReadyCondition(its *workloads.InstanceSet, ready bool, notReadyNames sets.Set[string]) (*metav1.Condition, error) {
	condition := &metav1.Condition{
		Type:               string(workloads.InstanceReady),
		Status:             metav1.ConditionTrue,
		ObservedGeneration: its.Generation,
		Reason:             workloads.ReasonReady,
	}
	if !ready {
		condition.Status = metav1.ConditionFalse
		condition.Reason = workloads.ReasonNotReady
		message, err := buildConditionMessageWithNames(notReadyNames.UnsortedList())
		if err != nil {
			return nil, err
		}
		condition.Message = string(message)
	}
	return condition, nil
}

func buildAvailableCondition(its *workloads.InstanceSet, available bool, notAvailableNames sets.Set[string]) (*metav1.Condition, error) {
	condition := &metav1.Condition{
		Type:               string(workloads.InstanceAvailable),
		Status:             metav1.ConditionTrue,
		ObservedGeneration: its.Generation,
		Reason:             workloads.ReasonAvailable,
	}
	if !available {
		condition.Status = metav1.ConditionFalse
		condition.Reason = workloads.ReasonNotAvailable
		message, err := buildConditionMessageWithNames(notAvailableNames.UnsortedList())
		if err != nil {
			return nil, err
		}
		condition.Message = string(message)
	}
	return condition, nil
}

func buildFailureCondition(its *workloads.InstanceSet, instances []*workloads.Instance) (*metav1.Condition, error) {
	var failureNames []string
	for _, inst := range instances {
		if intctrlutil.IsInstanceFailure(inst) {
			failureNames = append(failureNames, inst.Name)
		}
	}
	if len(failureNames) == 0 {
		return nil, nil
	}
	message, err := buildConditionMessageWithNames(failureNames)
	if err != nil {
		return nil, err
	}
	return &metav1.Condition{
		Type:               string(workloads.InstanceFailure),
		Status:             metav1.ConditionTrue,
		ObservedGeneration: its.Generation,
		Reason:             workloads.ReasonInstanceFailure,
		Message:            string(message),
	}, nil
}

func setInstanceStatus(tree *kubebuilderx.ObjectTree, its *workloads.InstanceSet, instances []*workloads.Instance,
	desiredAssignments []instancetemplate.Assignment, templateNames []string) error {
	for _, inst := range instances {
		if (isStopRequested(its) || ptr.Deref(inst.Spec.Stop, false)) &&
			(inst.Status.CurrentState == "" || (inst.Status.CurrentState == workloads.InstanceCurrentStateAbsent && !hasObservedStoppedRuntime(inst))) {
			return nil
		}
	}
	desiredTemplateAssignments := make([]instancestatus.TemplateAssignment, 0, len(desiredAssignments))
	desiredNames := make(map[string]struct{}, len(desiredAssignments))
	for _, assignment := range desiredAssignments {
		desiredTemplateAssignments = append(desiredTemplateAssignments, instancestatus.TemplateAssignment{InstanceName: assignment.InstanceName, TemplateName: assignment.TemplateName})
		desiredNames[assignment.InstanceName] = struct{}{}
	}
	instanceSpecUpdateRevisions, err := revisionmap.Decode(its.Status.UpdateRevisions)
	if err != nil {
		return err
	}
	desiredInstances, _, err := buildDesiredInstancesByName(tree, its)
	if err != nil {
		return err
	}
	podUpdateRevisions := make(map[string]string, len(desiredInstances))
	for name, desired := range desiredInstances {
		podRevision, err := instctrl.BuildPodRevision(desired)
		if err != nil {
			return err
		}
		podUpdateRevisions[name] = podRevision
	}
	offlineNames := append([]string(nil), its.Spec.OfflineInstances...)
	templateHints := make([]instancestatus.TemplateAssignment, 0, len(desiredTemplateAssignments)+len(instances)+len(offlineNames))
	retainedTemplates := make(map[string]string, len(instances)+len(its.Status.InstanceStatus))
	for _, inst := range instances {
		retainedTemplates[inst.Name] = inst.Spec.InstanceTemplateName
	}
	for _, status := range its.Status.InstanceStatus {
		if status.TemplateName != nil {
			retainedTemplates[status.PodName] = *status.TemplateName
		}
	}
	stopped := its.Spec.Stop != nil && *its.Spec.Stop
	if stopped {
		for _, assignment := range desiredTemplateAssignments {
			offlineNames = append(offlineNames, assignment.InstanceName)
			if _, known := retainedTemplates[assignment.InstanceName]; !known {
				retainedTemplates[assignment.InstanceName] = assignment.TemplateName
			}
		}
		desiredTemplateAssignments = nil
	}

	observations := make([]instancestatus.Observation, 0, len(instances))
	seenInstances := make(map[string]struct{}, len(instances))
	roleMap := composeRoleMap(*its)
	for _, inst := range instances {
		if _, ok := seenInstances[inst.Name]; ok {
			return fmt.Errorf("duplicate Instance object for %q", inst.Name)
		}
		seenInstances[inst.Name] = struct{}{}
		switch inst.Status.CurrentState {
		case workloads.InstanceCurrentStatePresent, workloads.InstanceCurrentStateTerminating:
			// InstanceSet revisions identify desired Instance specs, while Instance CurrentRevision identifies the
			// actual Pod revision. Keep the two revision domains separate.
			instanceSpecRevision := getInstanceRevision(inst)
			available := its.Spec.MinReadySeconds == 0 ||
				(inst.Spec.MinReadySeconds >= its.Spec.MinReadySeconds && intctrlutil.IsInstanceAvailable(inst))
			var configs []workloads.ConfigTemplate
			if desired := desiredInstances[inst.Name]; desired != nil {
				configs = desired.Spec.Configs
			}
			observation := instancestatus.Observation{
				InstanceName:    inst.Name,
				State:           inst.Status.CurrentState,
				Revision:        inst.Status.CurrentRevision,
				UpToDate:        isInstanceUpdatedWithRevisions(inst, instanceSpecRevision, instanceSpecUpdateRevisions),
				Ready:           intctrlutil.IsInstanceReady(inst),
				Available:       available,
				Failed:          meta.IsStatusConditionTrue(inst.Status.Conditions, string(workloads.InstanceFailure)),
				Configs:         currentConfigs(configs, inst),
				VolumeExpansion: inst.Status.VolumeExpansion,
			}
			if inst.Status.Ready {
				if role, ok := roleMap[getInstanceRoleName(inst)]; ok {
					observation.Role = role.Name
				}
			}
			observations = append(observations, observation)
		case workloads.InstanceCurrentStateAbsent, "":
		default:
			return fmt.Errorf("instance %q has invalid current state %q", inst.Name, inst.Status.CurrentState)
		}
	}

	for _, name := range append(append([]string(nil), offlineNames...), observationNames(observations)...) {
		if _, ok := desiredNames[name]; !stopped && ok {
			continue
		}
		if templateName, ok := retainedTemplates[name]; ok {
			templateHints = append(templateHints, instancestatus.TemplateAssignment{InstanceName: name, TemplateName: templateName})
			continue
		}
		if templateName, ok, err := instancetemplate.ResolveHistoricalTemplate(its, name, templateNames); err != nil {
			return err
		} else if ok {
			templateHints = append(templateHints, instancestatus.TemplateAssignment{InstanceName: name, TemplateName: templateName})
		}
	}

	statuses, err := instancestatus.Build(instancestatus.Input{
		Previous:           its.Status.InstanceStatus,
		DesiredAssignments: desiredTemplateAssignments,
		Offline:            offlineNames,
		Observations:       observations,
		TemplateHints:      templateHints,
		UpdateRevisions:    podUpdateRevisions,
	})
	if err != nil {
		return err
	}
	its.Status.InstanceStatus = statuses
	return nil
}

func observationNames(observations []instancestatus.Observation) []string {
	names := make([]string, 0, len(observations))
	for _, observation := range observations {
		names = append(names, observation.InstanceName)
	}
	return names
}

// A demoted Instance may finish delivery while the new primary is still
// unknown. Do not publish delivery as a completed role reload in that gap.
// Keep the underlying Instance observations intact for rolling admission.
func instancesForStatus(tree *kubebuilderx.ObjectTree, its *workloads.InstanceSet) []*workloads.Instance {
	var instances []*workloads.Instance
	roles := sets.New[string]()
	for _, obj := range tree.List(&workloads.Instance{}) {
		inst := obj.(*workloads.Instance)
		instances = append(instances, inst)
		if inst.Status.CurrentState == workloads.InstanceCurrentStatePresent && !intctrlutil.IsInstanceTerminating(inst) {
			roles.Insert(inst.Status.Role)
		}
	}
	if len(its.Spec.Roles) == 0 {
		return instances
	}
	for i, inst := range instances {
		unconfirmed := func(status workloads.InstanceConfigStatus) bool {
			if status.ConfigHash == nil {
				return false
			}
			for _, config := range inst.Spec.Configs {
				if config.Name == status.Name && *status.ConfigHash == ptr.Deref(config.ConfigHash, "") {
					role := workloadctrl.InPlaceReloadRole(config, inst.Spec.PodUpdatePolicy)
					return role != "" && !roles.Has(role)
				}
			}
			return false
		}
		if slices.ContainsFunc(inst.Status.Configs, unconfirmed) {
			view := inst.DeepCopy()
			view.Status.UpToDate = false
			view.Status.Configs = slices.DeleteFunc(view.Status.Configs, unconfirmed)
			instances[i] = view
		}
	}
	return instances
}

func refreshConfigStatus(tree *kubebuilderx.ObjectTree, its *workloads.InstanceSet, instances []*workloads.Instance) error {
	if len(its.Status.InstanceStatus) == 0 {
		return nil
	}
	templates, err := instancetemplate.BuildInstanceTemplateExtMap(its, tree)
	if err != nil {
		return err
	}
	byName := make(map[string]*workloads.Instance, len(instances))
	for _, inst := range instances {
		byName[inst.Name] = inst
	}
	for i := range its.Status.InstanceStatus {
		status := &its.Status.InstanceStatus[i]
		if status.EffectiveCurrentState() != workloads.InstanceCurrentStatePresent {
			status.Configs = nil
			continue
		}
		var configs []workloads.ConfigTemplate
		if template := templates[status.PodName]; template != nil {
			configs = template.Configs
		}
		status.Configs = currentConfigs(configs, byName[status.PodName])
	}
	return nil
}

func currentConfigs(configs []workloads.ConfigTemplate, inst *workloads.Instance) []workloads.InstanceConfigStatus {
	if inst == nil || intctrlutil.IsInstanceTerminating(inst) ||
		inst.Status.CurrentState != workloads.InstanceCurrentStatePresent || inst.Status.ObservedGeneration != inst.Generation {
		return nil
	}
	return workloadctrl.ConfigStatusForTarget(configs, inst.Status.Configs)
}
