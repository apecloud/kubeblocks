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

package component

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

const (
	// componentPhaseTransition the event reason indicates that the component transits to a new phase.
	componentPhaseTransition = "ComponentPhaseTransition"

	// defaultRoleProbeTimeoutAfterPodsReady the default role probe timeout for application when all pods of component are ready.
	defaultRoleProbeTimeoutAfterPodsReady int32 = 60
)

type componentMessageMap map[string]string

func (m componentMessageMap) setObjectMessage(kind, name, message string) {
	m[fmt.Sprintf("%s/%s", kind, name)] = message
}

// componentStatusTransformer computes the current status: read the underlying workload status and update the component status
type componentStatusTransformer struct {
	client.Client

	comp           *appsv1.Component
	synthesizeComp *component.SynthesizedComponent
	dag            *graph.DAG

	// runningITS is a snapshot of the ITS that is already running
	runningITS *workloads.InstanceSet
	// protoITS is the ITS object that is rebuilt from scratch during each reconcile process
	protoITS *workloads.InstanceSet
}

var _ graph.Transformer = &componentStatusTransformer{}

func (t *componentStatusTransformer) Transform(ctx graph.TransformContext, dag *graph.DAG) error {
	transCtx, _ := ctx.(*componentTransformContext)
	if isCompDeleting(transCtx.ComponentOrig) {
		return nil
	}

	comp := transCtx.Component
	t.init(transCtx, dag)

	workloadGeneration, err := t.workloadGeneration()
	if err != nil {
		return err
	}
	if t.runningITS == nil {
		// A replacement workload cannot inherit the previous workload's reconfigure error.
		cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
		if cond == nil || (cond.Reason != appsutil.ReasonReconfigureFailed && cond.Reason != appsutil.ReasonReconfigureResultUnknown) {
			return nil
		}
		if err = t.reconcileProgressingCondition(transCtx); err != nil {
			return err
		}
	} else if workloadGeneration == nil || *workloadGeneration >= comp.Status.ObservedGeneration {
		if err = t.reconcileStatus(transCtx); err != nil {
			return err
		}
		if workloadGeneration != nil {
			comp.Status.ObservedGeneration = *workloadGeneration
		}
	}

	graphCli, _ := transCtx.Client.(model.GraphClient)
	if v := graphCli.FindMatchedVertex(dag, comp); v == nil {
		graphCli.Status(dag, transCtx.ComponentOrig, comp)
	}
	return nil
}

func (t *componentStatusTransformer) init(transCtx *componentTransformContext, dag *graph.DAG) {
	t.comp = transCtx.Component
	t.synthesizeComp = transCtx.SynthesizeComponent
	t.runningITS = transCtx.RunningWorkload
	t.protoITS = transCtx.ProtoWorkload
	t.dag = dag
}

// reconcileStatus reconciles component status.
func (t *componentStatusTransformer) reconcileStatus(transCtx *componentTransformContext) error {
	if t.runningITS == nil {
		return t.reconcileStatusCondition(transCtx)
	}

	// check if the ITS is deleting
	isDeleting := func() bool {
		return !t.runningITS.DeletionTimestamp.IsZero()
	}()

	stopped := isCompStopped(t.synthesizeComp)

	hasRunningPods := func() bool {
		return t.runningITS.Status.Replicas > 0
	}()

	// check if the ITS is running
	isITSUpdatedNRunning := t.isInstanceSetRunning()

	// check if the component has failed pod
	hasFailedPod, messages := t.hasFailedPod()

	// check if the component scale out failed
	hasRunningScaleOut, hasFailedScaleOut, err := t.hasScaleOutRunning(transCtx)
	if err != nil {
		return err
	}

	// check if the volume expansion is running
	hasRunningVolumeExpansion := t.hasVolumeExpansionRunning()

	// check if the component has failure
	hasFailure := func() bool {
		return hasFailedPod || hasFailedScaleOut
	}()

	// check if the component is in creating phase
	isInCreatingPhase := func() bool {
		phase := t.comp.Status.Phase
		return phase == "" || phase == appsv1.CreatingComponentPhase
	}()

	// check if the component is in starting phase
	// TODO: differentiate between starting and updating based on replicas status
	isInStartingPhase := func() bool {
		phase := t.comp.Status.Phase
		return slices.Contains([]appsv1.ComponentPhase{
			appsv1.StoppedComponentPhase, appsv1.StoppingComponentPhase, appsv1.StartingComponentPhase,
		}, phase)
	}()

	switch {
	case isDeleting:
		t.setComponentStatusPhase(transCtx, appsv1.DeletingComponentPhase, nil, "component is Deleting")
	case stopped && (hasRunningPods || !checkPostProvisionDone(transCtx)):
		t.setComponentStatusPhase(transCtx, appsv1.StoppingComponentPhase, nil, "component is Stopping")
	case stopped:
		t.setComponentStatusPhase(transCtx, appsv1.StoppedComponentPhase, nil, "component is Stopped")
	case isITSUpdatedNRunning && !hasRunningScaleOut && !hasRunningVolumeExpansion:
		t.setComponentStatusPhase(transCtx, appsv1.RunningComponentPhase, nil, "component is Running")
	case !hasFailure && isInCreatingPhase:
		t.setComponentStatusPhase(transCtx, appsv1.CreatingComponentPhase, nil, "component is Creating")
	case !hasFailure && isInStartingPhase:
		t.setComponentStatusPhase(transCtx, appsv1.StartingComponentPhase, nil, "component is Starting")
	case !hasFailure:
		t.setComponentStatusPhase(transCtx, appsv1.UpdatingComponentPhase, nil, "component is Updating")
	default:
		t.setComponentStatusPhase(transCtx, appsv1.FailedComponentPhase, messages, "component is Failed")
	}

	return t.reconcileStatusCondition(transCtx)
}

func (t *componentStatusTransformer) workloadGeneration() (*int64, error) {
	if t.runningITS == nil {
		return nil, nil
	}
	generation, ok := t.runningITS.GetAnnotations()[constant.KubeBlocksGenerationKey]
	if !ok {
		return nil, nil
	}
	val, err := strconv.ParseInt(generation, 10, 64)
	if err != nil {
		return nil, err
	}
	return &val, nil
}

func (t *componentStatusTransformer) isWorkloadObserved() bool {
	if t.comp == nil || t.runningITS == nil {
		return false
	}
	its := t.runningITS
	generation := its.GetAnnotations()[constant.KubeBlocksGenerationKey]
	if generation != strconv.FormatInt(t.comp.Generation, 10) {
		return false
	}

	return its.Status.ObservedGeneration == its.Generation
}

func (t *componentStatusTransformer) isWorkloadUpdated() bool {
	if !t.isWorkloadObserved() {
		return false
	}
	its := t.runningITS
	if its.Spec.Replicas == nil {
		return false
	}
	replicas := *its.Spec.Replicas
	if its.Status.Replicas != replicas ||
		its.Status.UpdatedReplicas != replicas {
		return false
	}
	return true
}

// isRunning checks if the component's underlying workload is running.
func (t *componentStatusTransformer) isInstanceSetRunning() bool {
	if t.runningITS == nil {
		return false
	}
	if !t.isWorkloadUpdated() {
		return false
	}
	return t.runningITS.IsInstanceSetReady()
}

// hasScaleOutRunning checks if the scale out is running.
func (t *componentStatusTransformer) hasScaleOutRunning(transCtx *componentTransformContext) (running bool, failed bool, err error) {
	if t.runningITS == nil || t.runningITS.Spec.Replicas == nil {
		return false, false, nil
	}

	replicas, err := component.GetReplicasStatusFunc(t.protoITS, func(status component.ReplicaStatus) bool {
		return status.DataLoaded != nil && !*status.DataLoaded ||
			status.MemberJoined != nil && !*status.MemberJoined
	})
	if err != nil {
		return false, false, err
	}
	if len(replicas) == 0 {
		return false, false, nil
	}

	// TODO: scale-out failed

	return true, false, nil
}

func (t *componentStatusTransformer) hasVolumeExpansionRunning() bool {
	if t.runningITS == nil {
		return false
	}
	for _, inst := range t.runningITS.ActivePresentInstanceStatuses() {
		if inst.VolumeExpansion {
			return true
		}
	}
	return false
}

// hasFailedPod checks if the instance set has failed pod.
func (t *componentStatusTransformer) hasFailedPod() (bool, componentMessageMap) {
	if t.runningITS == nil {
		return false, nil
	}

	messages := componentMessageMap{}
	// check InstanceFailure condition
	hasFailedPod := meta.IsStatusConditionTrue(t.runningITS.Status.Conditions, string(workloads.InstanceFailure))
	if hasFailedPod {
		failureCondition := meta.FindStatusCondition(t.runningITS.Status.Conditions, string(workloads.InstanceFailure))
		messages.setObjectMessage(workloads.InstanceSetKind, t.runningITS.Name, failureCondition.Message)
		return true, messages
	}

	// A stopped or updating workload can retain InstanceReady=True from an earlier
	// generation, including when there are no pods. Only use its ready timestamp
	// for the role-probe deadline once the desired workload is updated and ready.
	if !t.isWorkloadUpdated() || t.runningITS.Status.ReadyReplicas != *t.runningITS.Spec.Replicas {
		return false, nil
	}

	// check InstanceReady condition
	condition := meta.FindStatusCondition(t.runningITS.Status.Conditions, string(workloads.InstanceReady))
	if condition == nil || condition.Status != metav1.ConditionTrue || condition.ObservedGeneration != t.runningITS.Generation {
		return false, nil
	}

	// all instances are in Ready condition, check role probe
	if t.runningITS.IsRoleProbeDone() {
		return false, nil
	}
	probeTimeoutDuration := time.Duration(defaultRoleProbeTimeoutAfterPodsReady) * time.Second
	if time.Now().After(condition.LastTransitionTime.Add(probeTimeoutDuration)) {
		messages.setObjectMessage(workloads.InstanceSetKind, t.runningITS.Name, "Role probe timeout, check whether the application is available")
		return true, messages
	}

	return false, nil
}

// setComponentStatusPhase sets the component phase and messages conditionally.
func (t *componentStatusTransformer) setComponentStatusPhase(transCtx *componentTransformContext,
	phase appsv1.ComponentPhase, statusMessage map[string]string, phaseTransitionMsg string) {
	updateFn := func(status *appsv1.ComponentStatus) error {
		if status.Phase == phase {
			return nil
		}
		status.Phase = phase
		if status.Message == nil {
			status.Message = statusMessage
		} else {
			for k, v := range statusMessage {
				status.Message[k] = v
			}
		}
		return nil
	}
	if err := t.updateComponentStatus(transCtx, phaseTransitionMsg, updateFn); err != nil {
		panic(fmt.Sprintf("unexpected error occurred while updating component status: %s", err.Error()))
	}
}

// updateComponentStatus updates the component status by @updateFn, with additional message to explain the transition occurred.
func (t *componentStatusTransformer) updateComponentStatus(transCtx *componentTransformContext,
	phaseTransitionMsg string, updateFn func(status *appsv1.ComponentStatus) error) error {
	if updateFn == nil {
		return nil
	}
	phase := t.comp.Status.Phase
	err := updateFn(&t.comp.Status)
	if err != nil {
		return err
	}
	if phase != t.comp.Status.Phase {
		if transCtx.EventRecorder != nil && phaseTransitionMsg != "" {
			transCtx.EventRecorder.Eventf(t.comp, corev1.EventTypeNormal, componentPhaseTransition, phaseTransitionMsg)
		}
	}
	return nil
}

func (t *componentStatusTransformer) reconcileStatusCondition(transCtx *componentTransformContext) error {
	return errors.Join(
		t.reconcileAvailableCondition(transCtx),
		t.reconcileProgressingCondition(transCtx),
		t.reconcileHealthyCondition(transCtx),
		t.reconcileRestoreCondition(transCtx),
	)
}

func (t *componentStatusTransformer) reconcileRestoreCondition(transCtx *componentTransformContext) error {
	if transCtx.SynthesizeComponent == nil {
		return nil
	}
	restoreCond := meta.FindStatusCondition(t.comp.Status.Conditions, appsv1.ConditionTypeRestore)
	if restoreCond != nil && (restoreCond.Status == metav1.ConditionTrue || restoreCond.Status == metav1.ConditionFalse) {
		return nil
	}
	expectedPVCs := expectedComponentRestorePVCCount(transCtx.SynthesizeComponent)
	if expectedPVCs == 0 {
		return nil
	}
	if t.runningITS == nil {
		meta.SetStatusCondition(&t.comp.Status.Conditions, metav1.Condition{
			Type:               appsv1.ConditionTypeRestore,
			Status:             metav1.ConditionUnknown,
			ObservedGeneration: t.comp.Generation,
			Reason:             workloads.ReasonRestoreRunning,
			Message:            "Waiting for workload restore status",
		})
		return nil
	}
	workloadCond := meta.FindStatusCondition(t.runningITS.Status.Conditions, string(workloads.InstanceRestore))
	if workloadCond == nil {
		meta.SetStatusCondition(&t.comp.Status.Conditions, metav1.Condition{
			Type:               appsv1.ConditionTypeRestore,
			Status:             metav1.ConditionUnknown,
			ObservedGeneration: t.comp.Generation,
			Reason:             workloads.ReasonRestoreRunning,
			Message:            "Waiting for workload restore status",
		})
		return nil
	}
	switch workloadCond.Status {
	case metav1.ConditionTrue:
		meta.SetStatusCondition(&t.comp.Status.Conditions, metav1.Condition{
			Type:               appsv1.ConditionTypeRestore,
			Status:             metav1.ConditionTrue,
			ObservedGeneration: t.comp.Generation,
			Reason:             workloads.ReasonRestoreCompleted,
			Message:            workloadCond.Message,
		})
	case metav1.ConditionFalse:
		meta.SetStatusCondition(&t.comp.Status.Conditions, metav1.Condition{
			Type:               appsv1.ConditionTypeRestore,
			Status:             metav1.ConditionFalse,
			ObservedGeneration: t.comp.Generation,
			Reason:             workloads.ReasonRestoreFailed,
			Message:            workloadCond.Message,
		})
	default:
		meta.SetStatusCondition(&t.comp.Status.Conditions, metav1.Condition{
			Type:               appsv1.ConditionTypeRestore,
			Status:             metav1.ConditionUnknown,
			ObservedGeneration: t.comp.Generation,
			Reason:             workloads.ReasonRestoreRunning,
			Message:            workloadCond.Message,
		})
	}
	return nil
}

func expectedComponentRestorePVCCount(comp *component.SynthesizedComponent) int {
	total := 0
	replicasInTemplates := int32(0)
	for i := range comp.Instances {
		instanceReplicas := int32(1)
		if comp.Instances[i].Replicas != nil {
			instanceReplicas = *comp.Instances[i].Replicas
		}
		if instanceReplicas < 0 {
			instanceReplicas = 0
		}
		replicasInTemplates += instanceReplicas
		total += int(instanceReplicas) * mergedComponentRestoreVCTCount(comp.VolumeClaimTemplates, comp.Instances[i].VolumeClaimTemplates)
	}
	defaultReplicas := comp.Replicas - replicasInTemplates
	if defaultReplicas < 0 {
		defaultReplicas = 0
	}
	return total + int(defaultReplicas)*componentRestoreVCTCount(comp.VolumeClaimTemplates)
}

func mergedComponentRestoreVCTCount(base []corev1.PersistentVolumeClaimTemplate, overrides []appsv1.PersistentVolumeClaimTemplate) int {
	restoreVCTs := map[string]bool{}
	for i := range base {
		restoreVCTs[base[i].Name] = coreVCTHasRestoreIntent(&base[i])
	}
	for i := range overrides {
		restoreVCTs[overrides[i].Name] = appVCTHasRestoreIntent(&overrides[i])
	}
	total := 0
	for _, hasRestore := range restoreVCTs {
		if hasRestore {
			total++
		}
	}
	return total
}

func componentRestoreVCTCount(vcts []corev1.PersistentVolumeClaimTemplate) int {
	total := 0
	for i := range vcts {
		if coreVCTHasRestoreIntent(&vcts[i]) {
			total++
		}
	}
	return total
}

func coreVCTHasRestoreIntent(vct *corev1.PersistentVolumeClaimTemplate) bool {
	return vct.Annotations[constant.RestoreSourceKindAnnotationKey] != ""
}

func appVCTHasRestoreIntent(vct *appsv1.PersistentVolumeClaimTemplate) bool {
	return vct.Annotations[constant.RestoreSourceKindAnnotationKey] != ""
}

func (t *componentStatusTransformer) checkNSetCondition(
	eventRecorder record.EventRecorder,
	conditionType string,
	checker func() (status metav1.ConditionStatus, reason, message string, err error),
) error {
	status, reason, message, err := checker()
	if err != nil {
		return err
	}
	cond := metav1.Condition{
		Type:               conditionType,
		Status:             status,
		ObservedGeneration: t.comp.Generation,
		Reason:             reason,
		Message:            message,
	}
	if meta.SetStatusCondition(&t.comp.Status.Conditions, cond) {
		intctrlutil.SendEvent(eventRecorder, t.comp, corev1.EventTypeNormal, reason, message)
	}
	return nil
}

// Instance configuration observations can lag behind the observed generation.
func matchesReconfigureTarget(spec *workloads.InstanceSetSpec, templateName *string, status workloads.InstanceConfigStatus) bool {
	if status.Reconfigure == nil {
		return false
	}
	sameName := func(c workloads.ConfigTemplate) bool { return c.Name == status.Name }
	i := slices.IndexFunc(spec.Configs, sameName)
	if i < 0 {
		return false
	}
	target := &spec.Configs[i]
	// A nil template name is unknown. Only an empty name identifies the default template.
	if templateName == nil && len(spec.Instances) > 0 {
		return false
	}
	if templateName != nil && *templateName != "" {
		idx := slices.IndexFunc(spec.Instances, func(t workloads.InstanceTemplate) bool { return t.Name == *templateName })
		if idx < 0 {
			return false
		}
		overrides := spec.Instances[idx].Configs
		if override := slices.IndexFunc(overrides, sameName); override >= 0 {
			target = &overrides[override]
		}
	}
	action := target.Reconfigure
	return action != nil && action.Exec != nil && !action.NonBlocking &&
		status.Reconfigure.ConfigHash == ptr.Deref(target.ConfigHash, "")
}

func (t *componentStatusTransformer) reconfigureDiagnostic() (string, string) {
	its := t.runningITS
	if !t.isWorkloadObserved() || !its.DeletionTimestamp.IsZero() || !metav1.IsControlledBy(its, t.comp) ||
		ptr.Deref(its.Spec.Stop, false) || isCompStopped(t.synthesizeComp) {
		return "", ""
	}
	var unknown string
	for _, inst := range its.ActivePresentInstanceStatuses() {
		for _, cfg := range inst.Configs {
			if !matchesReconfigureTarget(&its.Spec, inst.TemplateName, cfg) {
				continue
			}
			if cfg.Reconfigure.IsFailed() {
				return appsutil.ReasonReconfigureFailed, reconfigureMessage(inst.PodName, cfg, "Reconfigure action failed.")
			}
			if unknown == "" {
				unknown = reconfigureMessage(inst.PodName, cfg, "Could not confirm the reconfigure result.")
			}
		}
	}
	if unknown != "" {
		return appsutil.ReasonReconfigureResultUnknown, unknown
	}
	return "", ""
}

func reconfigureMessage(podName string, cfg workloads.InstanceConfigStatus, fallback string) string {
	message := cfg.Reconfigure.Message
	if message == "" {
		message = fallback
	}
	return intctrlutil.TruncateConditionMessage(fmt.Sprintf("Pod %s, configuration %s: %s", podName, cfg.Name, message))
}

func (t *componentStatusTransformer) reconcileProgressingCondition(transCtx *componentTransformContext) error {
	return t.checkNSetCondition(
		transCtx.EventRecorder,
		appsv1.ComponentConditionProgressing,
		func() (status metav1.ConditionStatus, reason string, message string, err error) {
			if !t.isWorkloadUpdated() {
				if reason, message := t.reconfigureDiagnostic(); reason != "" {
					return metav1.ConditionTrue, reason, message, nil
				}
				return metav1.ConditionTrue, "WorkloadNotUpdated", "observed workload's generation not matching component's", nil
			}

			hasRunningScaleOut, _, err := t.hasScaleOutRunning(transCtx)
			if err != nil {
				return "", "", "", err
			}
			if hasRunningScaleOut {
				return metav1.ConditionTrue, "ScaleOut", "component scale out is running", nil
			}

			hasRunningVolumeExpansion := t.hasVolumeExpansionRunning()
			if hasRunningVolumeExpansion {
				return metav1.ConditionTrue, "VolumeExpansion", "component volume expansion is running", nil
			}

			if !checkPostProvisionDone(transCtx) {
				return metav1.ConditionTrue, "PostProvision", "component is running post-provision action", nil
			}

			return metav1.ConditionFalse, "Completed", "", nil
		},
	)
}

func (t *componentStatusTransformer) reconcileHealthyCondition(transCtx *componentTransformContext) error {
	return t.checkNSetCondition(
		transCtx.EventRecorder,
		appsv1.ComponentConditionHealthy,
		func() (status metav1.ConditionStatus, reason string, message string, err error) {
			if t.runningITS == nil {
				return metav1.ConditionFalse, "WorkloadNotExist", "waiting for workload to be created", nil
			}
			if !t.runningITS.IsInstancesReady() {
				return metav1.ConditionFalse, "WorkloadNotReady", "some instances are not ready", nil
			}
			if !t.runningITS.IsRoleProbeDone() {
				return metav1.ConditionFalse, "RoleProbeNotDone", "some instances do not have roles", nil
			}

			_, hasFailedScaleOut, err := t.hasScaleOutRunning(transCtx)
			if err != nil {
				return "", "", "", err
			}
			if hasFailedScaleOut {
				return metav1.ConditionFalse, "ScaleOutFailure", "component scale out has failure", nil
			}

			return metav1.ConditionTrue, "Healthy", "component is healthy", nil
		},
	)
}

func (t *componentStatusTransformer) reconcileAvailableCondition(transCtx *componentTransformContext) error {
	policy := component.GetComponentAvailablePolicy(transCtx.CompDef)
	if policy.WithPhases == nil && policy.WithRole == nil {
		return nil
	}

	return t.checkNSetCondition(
		transCtx.EventRecorder,
		appsv1.ComponentConditionAvailable,
		func() (status metav1.ConditionStatus, reason string, message string, err error) {
			if policy.WithPhases != nil {
				status, message1 := t.availableWithPhases(transCtx, transCtx.Component, policy)
				if status != metav1.ConditionTrue {
					return status, "PhaseCheckFail", message1, nil
				}
				message += message1 + "; "
			}
			if policy.WithRole != nil {
				status, message2 := t.availableWithRole(transCtx, transCtx.Component, policy)
				if status != metav1.ConditionTrue {
					return status, "RoleCheckFail", message2, nil
				}
				message += message2 + "; "
			}

			return metav1.ConditionTrue, "Available", message, nil
		},
	)
}

func (t *componentStatusTransformer) availableWithPhases(_ *componentTransformContext,
	comp *appsv1.Component, policy appsv1.ComponentAvailable) (metav1.ConditionStatus, string) {
	if comp.Status.Phase == "" {
		return metav1.ConditionUnknown, "the component phase is unknown"
	}
	phases := sets.New(strings.Split(strings.ToLower(*policy.WithPhases), ",")...)
	if phases.Has(strings.ToLower(string(comp.Status.Phase))) {
		return metav1.ConditionTrue, fmt.Sprintf("the component phase is %s", comp.Status.Phase)
	}
	return metav1.ConditionFalse, fmt.Sprintf("the component phase is %s", comp.Status.Phase)
}

func (t *componentStatusTransformer) availableWithRole(transCtx *componentTransformContext,
	_ *appsv1.Component, policy appsv1.ComponentAvailable) (metav1.ConditionStatus, string) {
	its := transCtx.RunningWorkload
	if its == nil {
		return metav1.ConditionFalse, "the workload is not present"
	}
	for _, inst := range its.ActivePresentInstanceStatuses() {
		if len(inst.Role) > 0 {
			if strings.EqualFold(inst.Role, *policy.WithRole) {
				return metav1.ConditionTrue, fmt.Sprintf("the role %s is present", *policy.WithRole)
			}
		}
	}
	return metav1.ConditionFalse, fmt.Sprintf("the role %s is not present", *policy.WithRole)
}
