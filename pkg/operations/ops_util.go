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
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	apiequality "k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
)

var _ error = &WaitForClusterPhaseErr{}

type WaitForClusterPhaseErr struct {
	clusterName   string
	currentPhase  appsv1.ClusterPhase
	expectedPhase []appsv1.ClusterPhase
}

func (e *WaitForClusterPhaseErr) Error() string {
	return fmt.Sprintf("wait for cluster %s to reach phase %v, current status is :%s", e.clusterName, e.expectedPhase, e.currentPhase)
}

// patchOpsProgress saves confirmed work even if the handler returned an error.
// A failed write must stop this pass before any terminal result is published.
func patchOpsProgress(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, old *opsv1alpha1.OpsRequestStatus) error {
	if old.Phase == ops.Status.Phase && old.Progress == ops.Status.Progress &&
		apiequality.Semantic.DeepEqual(old.Components, ops.Status.Components) {
		return nil
	}

	// Use the version returned by any guarded write during Action. If only
	// metadata changed after dispatch, retry the write without repeating work.
	before := *ops
	before.Status = *old
	var conflict error
	var changed bool
	retryable := func(err error) bool { return !changed && apierrors.IsConflict(err) }
	return retry.OnError(retry.DefaultBackoff, retryable, func() error {
		if conflict != nil {
			latest := &opsv1alpha1.OpsRequest{}
			if err := cli.Get(ctx, client.ObjectKeyFromObject(ops), latest); err != nil {
				return err
			}
			changed = latest.UID != ops.UID || latest.Generation != ops.Generation || !apiequality.Semantic.DeepEqual(old, &latest.Status)
			if changed {
				return conflict
			}
			if latest.ResourceVersion == before.ResourceVersion {
				return conflict // the cache has not caught up yet
			}
			before.ResourceVersion = latest.ResourceVersion
		}
		patch := client.MergeFromWithOptions(&before, client.MergeFromWithOptimisticLock{})
		conflict = cli.Status().Patch(ctx, ops, patch)
		return conflict
	})
}

// PatchOpsStatusWithOpsDeepCopy patches OpsRequest.status with the deepCopy opsRequest.
func PatchOpsStatusWithOpsDeepCopy(ctx context.Context,
	cli client.Client,
	opsRes *OpsResource,
	opsRequestDeepCopy *opsv1alpha1.OpsRequest,
	phase opsv1alpha1.OpsPhase,
	condition ...*metav1.Condition) error {

	opsRequest := opsRes.OpsRequest.DeepCopy()
	for _, v := range condition {
		if v != nil {
			opsRequest.SetStatusCondition(*v)
		}
	}
	opsRequest.Status.Phase = phase
	if phase == opsv1alpha1.OpsCreatingPhase && opsRequest.Status.StartTimestamp.IsZero() {
		opsRequest.Status.StartTimestamp = metav1.Now()
	}
	if opsRequest.IsComplete() {
		opsRequest.Status.CompletionTimestamp = metav1.Now()
	}
	// Only a subsequent reconciliation that observes completion may release the queue.
	patch := client.MergeFromWithOptions(opsRequestDeepCopy, client.MergeFromWithOptimisticLock{})
	if err := cli.Status().Patch(ctx, opsRequest, patch); err != nil {
		return err
	}
	*opsRes.OpsRequest = *opsRequest
	recordOpsEvents(opsRes, condition)
	return nil
}

func recordOpsEvents(opsRes *OpsResource, conditions []*metav1.Condition) {
	eventType := corev1.EventTypeNormal
	if opsRes.OpsRequest.Status.Phase == opsv1alpha1.OpsFailedPhase {
		eventType = corev1.EventTypeWarning
	}
	for _, condition := range conditions {
		if condition != nil {
			opsRes.Recorder.Event(opsRes.OpsRequest, eventType, condition.Reason, condition.Message)
		}
	}
}

// PatchOpsStatus patches OpsRequest.status
func PatchOpsStatus(ctx context.Context,
	cli client.Client,
	opsRes *OpsResource,
	phase opsv1alpha1.OpsPhase,
	condition ...*metav1.Condition) error {
	return PatchOpsStatusWithOpsDeepCopy(ctx, cli, opsRes, opsRes.OpsRequest, phase, condition...)
}

// PatchClusterNotFound patches ClusterNotFound condition to the OpsRequest.status.conditions.
func PatchClusterNotFound(ctx context.Context, cli client.Client, opsRes *OpsResource) error {
	return PatchOpsStatus(ctx, cli, opsRes, opsv1alpha1.OpsFailedPhase, clusterNotFoundCondition(opsRes.OpsRequest))
}

func clusterNotFoundCondition(ops *opsv1alpha1.OpsRequest) *metav1.Condition {
	message := fmt.Sprintf("spec.clusterName %s is not found", ops.Spec.GetClusterName())
	return opsv1alpha1.NewValidateFailedCondition(opsv1alpha1.ReasonClusterNotFound, message)
}

// PatchOpsHandlerNotSupported patches OpsNotSupported condition to the OpsRequest.status.conditions.
func PatchOpsHandlerNotSupported(ctx context.Context, cli client.Client, opsRes *OpsResource) error {
	message := fmt.Sprintf("spec.type %s is not supported by operator", opsRes.OpsRequest.Spec.Type)
	condition := opsv1alpha1.NewValidateFailedCondition(opsv1alpha1.ReasonOpsTypeNotSupported, message)
	return PatchOpsStatus(ctx, cli, opsRes, opsv1alpha1.OpsFailedPhase, condition)
}

// patchValidateErrorCondition patches ValidateError condition to the OpsRequest.status.conditions.
func patchValidateErrorCondition(ctx context.Context, cli client.Client, opsRes *OpsResource, errMessage string) error {
	condition := opsv1alpha1.NewValidateFailedCondition(opsv1alpha1.ReasonValidateFailed, errMessage)
	return PatchOpsStatus(ctx, cli, opsRes, opsv1alpha1.OpsFailedPhase, condition)
}

// patchFatalFailErrorCondition patches a new failed condition to the OpsRequest.status.conditions.
func patchFatalFailErrorCondition(ctx context.Context, cli client.Client, opsRes *OpsResource, err error) error {
	condition := opsv1alpha1.NewFailedCondition(opsRes.OpsRequest, err)
	return PatchOpsStatus(ctx, cli, opsRes, opsv1alpha1.OpsFailedPhase, condition)
}

// GetOpsRecorderFromSlice gets OpsRequest recorder from slice by target cluster phase
func GetOpsRecorderFromSlice(opsRequestSlice []opsv1alpha1.OpsRecorder,
	opsRequestName string) (int, opsv1alpha1.OpsRecorder) {
	for i, v := range opsRequestSlice {
		if v.Name == opsRequestName {
			return i, v
		}
	}
	// if not found, return -1 and an empty OpsRecorder object
	return -1, opsv1alpha1.OpsRecorder{}
}

func patchOpsRequestToCreating(reqCtx intctrlutil.RequestCtx,
	cli client.Client,
	opsRes *OpsResource,
	opsHandler OpsHandler) error {
	before := opsRes.OpsRequest.DeepCopy()
	if err := opsHandler.SaveLastConfiguration(reqCtx, cli, opsRes); err != nil {
		return err
	}
	condition, err := opsHandler.ActionStartedCondition(reqCtx, cli, opsRes)
	if err != nil {
		return err
	}
	return PatchOpsStatusWithOpsDeepCopy(reqCtx.Ctx, cli, opsRes, before, opsv1alpha1.OpsCreatingPhase,
		opsv1alpha1.NewValidatePassedCondition(before.Name), condition)
}

// validateOpsWaitingPhase validates whether the current cluster phase is expected, and whether the waiting time exceeds the limit.
// only requests with `Pending` phase will be validated.
func validateOpsNeedWaitingClusterPhase(cluster *appsv1.Cluster, ops *opsv1alpha1.OpsRequest, opsBehaviour OpsBehaviour) error {
	if ops.Force() {
		return nil
	}
	// if opsRequest don't need to wait for the cluster phase
	// or opsRequest status.phase is not Pending,
	// or opsRequest will create cluster,
	// we don't validate the cluster phase.
	if len(opsBehaviour.FromClusterPhases) == 0 || ops.Status.Phase != opsv1alpha1.OpsPendingPhase || opsBehaviour.IsClusterCreation {
		return nil
	}
	if slices.Contains(opsBehaviour.FromClusterPhases, cluster.Status.Phase) {
		return nil
	}

	opsRequestSlice, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil {
		return intctrlutil.NewFatalError(err.Error())
	}
	// skip the preConditionDeadline check if the ops is in queue.
	index, opsRecorder := GetOpsRecorderFromSlice(opsRequestSlice, ops.Name)
	if index != -1 && opsRecorder.InQueue {
		return nil
	}

	// check if entry-condition is met
	// if the cluster is not in the expected phase, we should wait for it for up to TTLSecondsBeforeAbort seconds.
	if !needWaitPreConditionDeadline(ops) {
		return nil
	}

	return &WaitForClusterPhaseErr{
		clusterName:   cluster.Name,
		currentPhase:  cluster.Status.Phase,
		expectedPhase: opsBehaviour.FromClusterPhases,
	}
}

func preConditionDeadlineSecondsIsSet(ops *opsv1alpha1.OpsRequest) bool {
	return ops.Spec.PreConditionDeadlineSeconds != nil && *ops.Spec.PreConditionDeadlineSeconds != 0
}

func needWaitPreConditionDeadline(ops *opsv1alpha1.OpsRequest) bool {
	if !preConditionDeadlineSecondsIsSet(ops) {
		return false
	}
	baseTime := ops.GetCreationTimestamp()
	if queueEndTimeStr, ok := ops.Annotations[constant.QueueEndTimeAnnotationKey]; ok {
		queueEndTime, _ := time.Parse(time.RFC3339, queueEndTimeStr)
		if !queueEndTime.IsZero() {
			baseTime = metav1.Time{Time: queueEndTime}
		}
	}
	return time.Now().Before(baseTime.Add(time.Duration(*ops.Spec.PreConditionDeadlineSeconds) * time.Second))
}

func updateHAConfigIfNecessary(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRequest *opsv1alpha1.OpsRequest, switchBoolStr string) error {
	haConfigName, ok := opsRequest.Annotations[constant.DisableHAAnnotationKey]
	if !ok {
		return nil
	}
	haConfig := &corev1.ConfigMap{}
	if err := cli.Get(reqCtx.Ctx, client.ObjectKey{Name: haConfigName, Namespace: opsRequest.Namespace}, haConfig); err != nil {
		return err
	}
	val, ok := haConfig.Annotations["enable"]
	if !ok || val == switchBoolStr {
		return nil
	}
	haConfig.Annotations["enable"] = switchBoolStr
	return cli.Update(reqCtx.Ctx, haConfig)
}

func getComponentSpecOrShardingTemplate(cluster *appsv1.Cluster, componentName string) *appsv1.ClusterComponentSpec {
	for _, v := range cluster.Spec.ComponentSpecs {
		if v.Name == componentName {
			return &v
		}
	}
	for _, v := range cluster.Spec.Shardings {
		if v.Name == componentName {
			return &v.Template
		}
	}
	return nil
}
