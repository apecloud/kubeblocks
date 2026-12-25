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

package operations

import (
	"context"
	"fmt"
	"reflect"
	"time"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/tools/record"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

// switchover constants
const (
	KBSwitchoverKey = "Switchover"
)

type switchoverOpsHandler struct{}

var _ OpsHandler = switchoverOpsHandler{}

func init() {
	switchoverBehaviour := OpsBehaviour{
		FromClusterPhases: appsv1.GetClusterUpRunningPhases(),
		ToClusterPhase:    appsv1.UpdatingClusterPhase,
		QueueByCluster:    true,
		OpsHandler:        switchoverOpsHandler{},
	}

	opsMgr := GetOpsManager()
	opsMgr.RegisterOps(opsv1alpha1.SwitchoverType, switchoverBehaviour)
}

// ActionStartedCondition the started condition when handle the switchover request.
func (r switchoverOpsHandler) ActionStartedCondition(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (*metav1.Condition, error) {
	return opsv1alpha1.NewSwitchoveringCondition(opsRes.Cluster.Generation, ""), nil
}

func (r switchoverOpsHandler) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	if err := switchoverPreCheck(reqCtx, cli, opsRes, opsRes.OpsRequest.Spec.SwitchoverList); err != nil {
		return err
	}
	return updateHAConfigIfNecessary(reqCtx, cli, opsRes.OpsRequest, "false")
}

// ReconcileAction will be performed when action is done and loops till OpsRequest.status.phase is Succeed/Failed.
// the Reconcile function for switchover opsRequest.
func (r switchoverOpsHandler) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	var (
		opsRequestPhase = opsv1alpha1.OpsRunningPhase
	)

	expectCount, actualCount, failedCount, err := handleSwitchovers(reqCtx, cli, opsRes)
	if err != nil {
		return "", 0, err
	}

	if expectCount == actualCount {
		opsRequestPhase = opsv1alpha1.OpsSucceedPhase
		if failedCount > 0 {
			opsRequestPhase = opsv1alpha1.OpsFailedPhase
		}
	}

	return opsRequestPhase, 5 * time.Second, nil
}

// SaveLastConfiguration this operation only restart the pods of the component, no changes for Cluster.spec.
// empty implementation here.
func (r switchoverOpsHandler) SaveLastConfiguration(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	return nil
}

func checkSwitchoverTargets(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (string, error) {
	items := opsRes.OpsRequest.Spec.SwitchoverList
	var targets []opsv1alpha1.ComponentOps
	var lookupErr error
	var firstMissing int
	for i, sw := range items {
		name, err := getSwitchoverClusterComponentName(reqCtx.Ctx, cli, opsRes.Cluster, sw)
		if err != nil {
			if lookupErr == nil {
				firstMissing, lookupErr = i, err
			}
			continue
		}
		targets = append(targets, opsv1alpha1.ComponentOps{ComponentName: name})
	}
	if name := stoppedTarget(opsRes.Cluster, targets); name != "" {
		return name, nil
	}
	// Retry unresolved objects in Creating, where timeoutSeconds applies. Preserve
	// earlier precheck failures without disabling HA or retrying the lookup in this pass.
	if lookupErr != nil && opsRes.OpsRequest.Status.Phase == opsv1alpha1.OpsCreatingPhase {
		if firstMissing > 0 {
			if err := switchoverPreCheck(reqCtx, cli, opsRes, items[:firstMissing]); err != nil {
				return "", err
			}
		}
		return "", lookupErr
	}
	return "", nil
}

// switchoverPreCheck checks whether the component need switchover.
func switchoverPreCheck(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource, switchoverList []opsv1alpha1.Switchover) error {
	opsRequest := opsRes.OpsRequest
	if opsRequest.Status.Components == nil {
		opsRequest.Status.Components = make(map[string]opsv1alpha1.OpsRequestComponentStatus)
	}

	for _, switchover := range switchoverList {
		compName, err := getSwitchoverClusterComponentName(reqCtx.Ctx, cli, opsRes.Cluster, switchover)
		if err != nil {
			return err
		}
		synthesizedComp, err := buildSynthesizedComp(reqCtx.Ctx, cli, opsRes, switchover)
		if err != nil {
			return err
		}
		if synthesizedComp.LifecycleActions.ComponentLifecycleActions == nil || synthesizedComp.LifecycleActions.Switchover == nil {
			return intctrlutil.NewFatalError(fmt.Sprintf(`the component "%s" does not define switchover lifecycle action`, compName))
		}
		if len(synthesizedComp.Roles) == 0 {
			return intctrlutil.NewFatalError(fmt.Sprintf(`the component "%s" does not have any role`, compName))
		}

		runtime, err := opsRes.GetRuntime(compName)
		if err != nil {
			return err
		}
		instance, err := getSwitchoverPodBackedInstance(runtime, synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name, switchover.InstanceName)
		if err != nil {
			if apierrors.IsNotFound(err) {
				return intctrlutil.NewFatalError(fmt.Sprintf(`instance "%s" not found`, switchover.InstanceName))
			}
			return err
		}
		roleName := instance.GetRole()
		if roleName == "" {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for instance %s role label", switchover.InstanceName)
		}

		if switchover.CandidateName != "" {
			_, err := getSwitchoverPodBackedInstance(runtime, synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name, switchover.CandidateName)
			if err != nil {
				if apierrors.IsNotFound(err) {
					return intctrlutil.NewFatalError(fmt.Sprintf(`candidate instance "%s" not found`, switchover.CandidateName))
				}
				return err
			}
		}

		opsRequest.Status.Components[compName] = opsv1alpha1.OpsRequestComponentStatus{
			Phase: appsv1.UpdatingComponentPhase,
			ProgressDetails: []opsv1alpha1.ProgressStatusDetail{
				{
					Group:     roleName,
					ObjectKey: getProgressObjectKey(KBSwitchoverKey, compName),
					Status:    opsv1alpha1.PendingProgressStatus,
					Message:   fmt.Sprintf("start to switchover for component %s", compName),
				},
			},
		}
	}
	return nil
}

// handleSwitchovers handles the component progressDetails during switchover.
// Returns:
// - expectCount: the expected count of switchover operations
// - completedCount: the number of completed switchover operations
// - failedCount: the number of failed switchover operations
// - error: any error that occurred during the handling
func handleSwitchovers(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (int32, int32, int32, error) {
	expectCount := int32(len(opsRes.OpsRequest.Spec.SwitchoverList))
	var completedCount, failedCount int32

	opsRequest := opsRes.OpsRequest
	oldOpsRequestStatus := opsRequest.Status.DeepCopy()
	patch := client.MergeFrom(opsRequest.DeepCopy())

	for _, switchover := range opsRequest.Spec.SwitchoverList {
		if err := handleSwitchover(reqCtx, cli, opsRes, &switchover, opsRequest, &completedCount, &failedCount); err != nil {
			return expectCount, completedCount, failedCount, err
		}
	}

	opsRequest.Status.Progress = fmt.Sprintf("%d/%d", completedCount, expectCount)
	if !reflect.DeepEqual(*oldOpsRequestStatus, opsRequest.Status) {
		if err := cli.Status().Patch(reqCtx.Ctx, opsRequest, patch); err != nil {
			return expectCount, completedCount, failedCount, err
		}
	}

	return expectCount, completedCount, failedCount, nil
}

func handleSwitchover(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource, switchover *opsv1alpha1.Switchover, opsRequest *opsv1alpha1.OpsRequest, completedCount, failedCount *int32) error {
	switchoverCondition := meta.FindStatusCondition(opsRequest.Status.Conditions, opsv1alpha1.ConditionTypeSwitchover)
	if switchoverCondition == nil {
		return errors.New("switchover condition is nil")
	}

	synthesizedComp, err := buildSynthesizedComp(reqCtx.Ctx, cli, opsRes, *switchover)
	if err != nil {
		return err
	}

	compDef, err := component.GetCompDefByName(reqCtx.Ctx, cli, synthesizedComp.CompDefName)
	if err != nil {
		return err
	}
	synthesizedComp.TemplateVars, _, err = component.ResolveTemplateNEnvVars(reqCtx.Ctx, cli, synthesizedComp, compDef.Spec.Vars)
	if err != nil {
		return err
	}

	compName, err := getSwitchoverClusterComponentName(reqCtx.Ctx, cli, opsRes.Cluster, *switchover)
	if err != nil {
		return err
	}
	objectKey := getProgressObjectKey(KBSwitchoverKey, compName)
	progressDetail := findStatusProgressDetail(opsRequest.Status.Components[compName].ProgressDetails, objectKey)
	if progressDetail == nil {
		return fmt.Errorf("progress detail not found for component %s", compName)
	}
	runtime, err := opsRes.GetRuntime(compName)
	if err != nil {
		return err
	}

	switch progressDetail.Status {
	case opsv1alpha1.PendingProgressStatus:
		if err = runtime.Switchover(reqCtx.Ctx, synthesizedComp, switchover.InstanceName, switchover.CandidateName); err != nil {
			progressDetail.Status = opsv1alpha1.FailedProgressStatus
			progressDetail.Message = fmt.Sprintf("component %s %s", compName, err.Error())
		} else {
			progressDetail.Message = "doing switchover"
			progressDetail.Status = opsv1alpha1.ProcessingProgressStatus
		}
		progressDetail.StartTime = metav1.Now()
	case opsv1alpha1.ProcessingProgressStatus:
		targetRole := progressDetail.Group
		if switchover.CandidateName != "" {
			candidateInstance, err := getSwitchoverPodBackedInstance(runtime, synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name, switchover.CandidateName)
			switch {
			case err != nil && !apierrors.IsNotFound(err):
				return err
			case err != nil:
				progressDetail.Message = fmt.Sprintf(`component %s candidate instance "%s" not found`, compName, switchover.CandidateName)
				progressDetail.Status = opsv1alpha1.FailedProgressStatus
			case targetRole == candidateInstance.GetRole():
				progressDetail.Message = "do switchover succeed"
				progressDetail.Status = opsv1alpha1.SucceedProgressStatus
			default:
				progressDetail.Message = fmt.Sprintf("component %s is waiting for candidate pod %s role change, current role %q, expected role %q",
					compName, switchover.CandidateName, candidateInstance.GetRole(), targetRole)
			}
		} else {
			observed, err := switchoverTargetRoleObserved(reqCtx.Ctx, cli, opsRes.Cluster, synthesizedComp.Name, switchover.InstanceName, targetRole)
			if err != nil {
				return err
			}
			if observed {
				progressDetail.Message = "do switchover succeed"
				progressDetail.Status = opsv1alpha1.SucceedProgressStatus
			} else {
				progressDetail.Message = fmt.Sprintf("waiting for an instance to assume role %q", targetRole)
			}
		}
	}
	handleProgressDetail(reqCtx, opsRequest, progressDetail, compName, completedCount, failedCount)
	return nil
}

func switchoverTargetRoleObserved(ctx context.Context, cli client.Client, cluster *appsv1.Cluster,
	componentName, sourceName, targetRole string) (bool, error) {
	its := &workloads.InstanceSet{}
	if err := cli.Get(ctx, client.ObjectKey{
		Namespace: cluster.Namespace,
		Name:      constant.GenerateClusterComponentName(cluster.Name, componentName),
	}, its); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, err
	}
	source := its.FindInstanceStatus(sourceName)
	if source == nil {
		return false, nil
	}
	switch source.EffectiveCurrentState() {
	case workloads.InstanceCurrentStatePresent:
		if source.Role == "" || source.Role == targetRole {
			return false, nil
		}
	case workloads.InstanceCurrentStateAbsent:
	default:
		return false, nil
	}
	for _, status := range its.Status.InstanceStatus {
		if status.PodName == sourceName || status.EffectiveDesiredState() != workloads.InstanceDesiredStateActive ||
			status.EffectiveCurrentState() != workloads.InstanceCurrentStatePresent {
			continue
		}
		if status.Role == targetRole {
			return true, nil
		}
	}
	return false, nil
}

func getSwitchoverPodBackedInstance(runtime OpsRuntime, namespace, clusterName, compName, instanceName string) (Instance, error) {
	instance, err := runtime.GetInstance(namespace, clusterName, compName, instanceName)
	if err != nil {
		return nil, err
	}
	if !instance.HasPod() {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: "pods"}, instanceName)
	}
	return instance, nil
}

// setComponentSwitchoverProgressDetails sets component switchover progress details.
func setComponentSwitchoverProgressDetails(recorder record.EventRecorder,
	opsRequest *opsv1alpha1.OpsRequest,
	phase appsv1.ComponentPhase,
	processDetail opsv1alpha1.ProgressStatusDetail,
	componentName string) {
	componentProcessDetails := opsRequest.Status.Components[componentName].ProgressDetails
	setComponentStatusProgressDetail(recorder, opsRequest, &componentProcessDetails, processDetail)
	opsRequest.Status.Components[componentName] = opsv1alpha1.OpsRequestComponentStatus{
		Phase:           phase,
		ProgressDetails: componentProcessDetails,
	}
}

func getClusterCompSpec(cluster *appsv1.Cluster, clusterCompName string) (*appsv1.ClusterComponentSpec, error) {
	compSpec := cluster.Spec.GetComponentByName(clusterCompName)
	if compSpec != nil {
		return compSpec, nil
	}
	shardingSpec := cluster.Spec.GetShardingByName(clusterCompName)
	if shardingSpec != nil {
		return &shardingSpec.Template, nil
	}
	return nil, fmt.Errorf(`component "%s" not found`, clusterCompName)
}

func getCompSpecBySwitchover(ctx context.Context, cli client.Client, cluster *appsv1.Cluster, switchover opsv1alpha1.Switchover) (*appsv1.ClusterComponentSpec, error) {
	if len(switchover.ComponentName) > 0 {
		return getClusterCompSpec(cluster, switchover.ComponentName)
	}
	compObj := &appsv1.Component{}
	if err := cli.Get(ctx, client.ObjectKey{
		Namespace: cluster.Namespace,
		Name:      switchover.ComponentObjectName,
	}, compObj); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, fmt.Errorf(`component object "%s" not found`, switchover.ComponentObjectName)
		}
		return nil, err
	}
	clusterCompName := compObj.Labels[constant.KBAppShardingNameLabelKey]
	if len(clusterCompName) == 0 {
		clusterCompName = compObj.Labels[constant.KBAppComponentLabelKey]
	}
	return getClusterCompSpec(cluster, clusterCompName)
}

func getSwitchoverClusterComponentName(ctx context.Context, cli client.Client, cluster *appsv1.Cluster, switchover opsv1alpha1.Switchover) (string, error) {
	if len(switchover.ComponentName) > 0 {
		if cluster.Spec.GetComponentByName(switchover.ComponentName) != nil ||
			cluster.Spec.GetShardingByName(switchover.ComponentName) != nil {
			return switchover.ComponentName, nil
		}
		return "", fmt.Errorf(`component "%s" not found`, switchover.ComponentName)
	}

	compObj := &appsv1.Component{}
	if err := cli.Get(ctx, client.ObjectKey{
		Namespace: cluster.Namespace,
		Name:      switchover.ComponentObjectName,
	}, compObj); err != nil {
		if apierrors.IsNotFound(err) {
			return "", fmt.Errorf(`component object "%s" not found`, switchover.ComponentObjectName)
		}
		return "", err
	}
	if shardingName := compObj.Labels[constant.KBAppShardingNameLabelKey]; len(shardingName) > 0 {
		return shardingName, nil
	}
	if compName := compObj.Labels[constant.KBAppComponentLabelKey]; len(compName) > 0 {
		return compName, nil
	}
	return "", fmt.Errorf(`component object "%s" has no component label`, switchover.ComponentObjectName)
}

func buildSynthesizedComp(ctx context.Context, cli client.Client, opsRes *OpsResource, switchover opsv1alpha1.Switchover) (*component.SynthesizedComponent, error) {
	clusterCompSpec, err := getCompSpecBySwitchover(ctx, cli, opsRes.Cluster, switchover)
	if err != nil {
		return nil, err
	}
	componentObjectName := constant.GenerateClusterComponentName(opsRes.Cluster.Name, clusterCompSpec.Name)
	if len(switchover.ComponentObjectName) > 0 {
		componentObjectName = switchover.ComponentObjectName
	} else if opsRes.Cluster.Spec.GetShardingByName(switchover.ComponentName) != nil {
		componentObjectName, err = getShardingComponentObjectNameByInstance(ctx, cli, opsRes.Cluster, switchover.ComponentName, switchover.InstanceName)
		if err != nil {
			return nil, err
		}
	}
	compObj, compDefObj, err := component.GetCompNCompDefByName(ctx, cli, opsRes.Cluster.Namespace, componentObjectName)
	if err != nil {
		return nil, err
	}
	return component.BuildSynthesizedComponent(ctx, cli, compDefObj, compObj)
}

func getShardingComponentObjectNameByInstance(ctx context.Context, cli client.Client, cluster *appsv1.Cluster, shardingName, instanceName string) (string, error) {
	pod := &corev1.Pod{}
	if err := cli.Get(ctx, client.ObjectKey{Namespace: cluster.Namespace, Name: instanceName}, pod); err != nil {
		if apierrors.IsNotFound(err) {
			return "", intctrlutil.NewFatalError(fmt.Sprintf(`instance "%s" not found`, instanceName))
		}
		return "", err
	}
	if pod.Labels[constant.AppInstanceLabelKey] != cluster.Name {
		return "", intctrlutil.NewFatalError(fmt.Sprintf(`instance "%s" does not belong to cluster "%s"`, instanceName, cluster.Name))
	}
	if pod.Labels[constant.KBAppShardingNameLabelKey] != shardingName {
		return "", intctrlutil.NewFatalError(fmt.Sprintf(`instance "%s" does not belong to sharding "%s"`, instanceName, shardingName))
	}
	componentName := pod.Labels[constant.KBAppComponentLabelKey]
	if componentName == "" {
		return "", intctrlutil.NewFatalError(fmt.Sprintf(`instance "%s" does not have component label`, instanceName))
	}
	return constant.GenerateClusterComponentName(cluster.Name, componentName), nil
}

func handleProgressDetail(
	reqCtx intctrlutil.RequestCtx,
	opsRequest *opsv1alpha1.OpsRequest,
	progressDetail *opsv1alpha1.ProgressStatusDetail,
	compName string,
	completedCount,
	failedCount *int32) {
	// set timeout to 5 minutes for handling the switchover
	if progressDetail.Status == opsv1alpha1.ProcessingProgressStatus &&
		!progressDetail.StartTime.IsZero() && time.Now().After(progressDetail.StartTime.Add(5*time.Minute)) {
		progressDetail.Status = opsv1alpha1.FailedProgressStatus
		progressDetail.Message = "switchover timeout after 5 minutes"
	}
	if isCompletedProgressStatus(progressDetail.Status) {
		*completedCount++
		if progressDetail.Status == opsv1alpha1.FailedProgressStatus {
			*failedCount++
		}
	}
	setComponentSwitchoverProgressDetails(reqCtx.Recorder, opsRequest, appsv1.UpdatingComponentPhase, *progressDetail, compName)
}
