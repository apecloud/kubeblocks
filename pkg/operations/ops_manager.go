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
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

var (
	opsManagerOnce sync.Once
	opsManager     *OpsManager
)

// RegisterOps registers operation with OpsType and OpsBehaviour
func (opsMgr *OpsManager) RegisterOps(opsType opsv1alpha1.OpsType, opsBehaviour OpsBehaviour) {
	opsManager.OpsMap[opsType] = opsBehaviour
	opsv1alpha1.OpsRequestBehaviourMapper[opsType] = opsv1alpha1.OpsRequestBehaviour{
		FromClusterPhases: opsBehaviour.FromClusterPhases,
		ToClusterPhase:    opsBehaviour.ToClusterPhase,
	}
}

// Do the entry function for handling OpsRequest
func (opsMgr *OpsManager) Do(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (*ctrl.Result, error) {
	var (
		opsBehaviour OpsBehaviour
		err          error
		ok           bool
		opsRequest   = opsRes.OpsRequest
	)
	if opsBehaviour, ok = opsMgr.OpsMap[opsRequest.Spec.Type]; !ok || opsBehaviour.OpsHandler == nil {
		return &ctrl.Result{}, PatchOpsHandlerNotSupported(reqCtx.Ctx, cli, opsRes)
	}
	if _, expired := opsTimeout(opsRequest); opsRequest.Status.Phase == opsv1alpha1.OpsCreatingPhase && expired {
		return &ctrl.Result{}, abortExpiredOpsBeforeDispatch(reqCtx, cli, opsRes)
	}
	if err = opsMgr.initRuntime(reqCtx, cli, opsRes); err != nil {
		return nil, err
	}

	if opsRequest.Spec.Type == opsv1alpha1.CustomType {
		err = initOpsDefAndValidate(reqCtx, cli, opsRes)
	} else {
		// validate OpsRequest.spec
		err = opsRequest.ValidateOps(reqCtx.Ctx, cli, opsRes.Cluster)
	}
	if err != nil {
		return &ctrl.Result{}, patchValidateErrorCondition(reqCtx.Ctx, cli, opsRes, err.Error())
	}

	if opsRequest.Status.Phase == opsv1alpha1.OpsPendingPhase {
		if opsRequest.Spec.Cancel {
			return &ctrl.Result{}, PatchOpsStatus(reqCtx.Ctx, cli, opsRes, opsv1alpha1.OpsCancelledPhase)
		}
		if err = opsMgr.doPreConditionAndTransPhaseToCreating(reqCtx, cli, opsRes, opsBehaviour); intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal) {
			return &ctrl.Result{}, patchValidateErrorCondition(reqCtx.Ctx, cli, opsRes, err.Error())
		} else if err != nil {
			if _, ok := err.(*WaitForClusterPhaseErr); ok {
				return intctrlutil.ResultToP(intctrlutil.RequeueAfter(time.Second, reqCtx.Log, "wait cluster to a right phase"))
			}
			return nil, err
		}
		return intctrlutil.ResultToP(intctrlutil.Reconciled())
	}

	stopped, err := checkOpsTargets(reqCtx, cli, opsRes)
	if stopped != "" {
		return &ctrl.Result{}, patchValidateErrorCondition(reqCtx.Ctx, cli, opsRes, stoppedTargetMessage(opsRequest, stopped))
	}
	if err == nil {
		if err = updateHAConfigIfNecessary(reqCtx, cli, opsRequest, "false"); err != nil {
			return nil, err
		}
		err = opsBehaviour.OpsHandler.Action(reqCtx, cli, opsRes)
	}
	if err != nil {
		// patch the status.phase to Failed when the error is Fatal, which means the operation is failed and there is no need to retry
		if intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal) {
			return &ctrl.Result{}, patchFatalFailErrorCondition(reqCtx.Ctx, cli, opsRes, err)
		}
		if intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting) {
			return intctrlutil.ResultToP(intctrlutil.RequeueAfter(time.Second, reqCtx.Log, err.Error()))
		}
		return nil, err
	}
	return nil, nil
}

func (opsMgr *OpsManager) doPreConditionAndTransPhaseToCreating(reqCtx intctrlutil.RequestCtx,
	cli client.Client,
	opsRes *OpsResource,
	opsBehaviour OpsBehaviour) error {
	if opsBehaviour.QueueByCluster || opsBehaviour.QueueBySelf {
		// if ToClusterPhase is not empty, enqueue OpsRequest to the cluster Annotation.
		opsRecorde, err := enqueueOpsRequestToClusterAnnotation(reqCtx.Ctx, cli, opsRes, opsBehaviour)
		if err != nil {
			return err
		}
		if opsRecorde != nil && opsRecorde.InQueue {
			// if the opsRequest is in the queue, return
			return nil
		}
	}
	// validate if the dependent ops have been successful
	pass, err := opsMgr.validateDependOnSuccessfulOps(reqCtx, cli, opsRes)
	if err != nil || !pass {
		return err
	}
	if stopped, err := checkOpsTargets(reqCtx, cli, opsRes); err != nil {
		return err
	} else if stopped != "" {
		return intctrlutil.NewFatalError(stoppedTargetMessage(opsRes.OpsRequest, stopped))
	}
	if preConditionDeadlineSecondsIsSet(opsRes.OpsRequest) &&
		opsRes.OpsRequest.Annotations[constant.QueueEndTimeAnnotationKey] == "" {
		// set the queue end time for preConditionDeadline validation
		if opsRes.OpsRequest.Annotations == nil {
			opsRes.OpsRequest.Annotations = map[string]string{}
		}
		opsRes.OpsRequest.Annotations[constant.QueueEndTimeAnnotationKey] = time.Now().Format(time.RFC3339)
		return cli.Update(reqCtx.Ctx, opsRes.OpsRequest)
	}
	// if the operation will create a new cluster, don't validate the cluster phase
	if !opsBehaviour.IsClusterCreation {
		// validate entry condition for OpsRequest, check if the cluster is in the right phase
		if err = validateOpsNeedWaitingClusterPhase(opsRes.Cluster, opsRes.OpsRequest, opsBehaviour); err != nil {
			return err
		}
		if err = opsRes.OpsRequest.ValidateClusterPhase(opsRes.Cluster); err != nil {
			return intctrlutil.NewFatalError(err.Error())
		}
	}
	return patchOpsRequestToCreating(reqCtx, cli, opsRes, opsBehaviour.OpsHandler)
}

// Check stop intent after queue and dependency waits, and again before dispatch.
// Force can bypass cluster phase checks, but cannot make a stopped target run.
func checkOpsTargets(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (string, error) {
	spec := &opsRes.OpsRequest.Spec
	switch spec.Type {
	case opsv1alpha1.RestartType:
		return stoppedTarget(opsRes.Cluster, spec.RestartList), nil
	case opsv1alpha1.HorizontalScalingType:
		return stoppedTarget(opsRes.Cluster, spec.HorizontalScalingList), nil
	case opsv1alpha1.VerticalScalingType:
		return stoppedTarget(opsRes.Cluster, spec.VerticalScalingList), nil
	case opsv1alpha1.UpgradeType:
		return stoppedTarget(opsRes.Cluster, spec.Upgrade.Components), nil
	case opsv1alpha1.RebuildInstanceType:
		return stoppedTarget(opsRes.Cluster, spec.RebuildFrom), nil
	case opsv1alpha1.SwitchoverType:
		return checkSwitchoverTargets(reqCtx, cli, opsRes)
	}
	return "", nil
}

func stoppedTarget[T ComponentOpsInterface](cluster *appsv1.Cluster, targets []T) string {
	for _, target := range targets {
		name := target.GetComponentName()
		if isTargetStopped(cluster, name) {
			return name
		}
	}
	return ""
}

func isTargetStopped(cluster *appsv1.Cluster, name string) bool {
	comp := getComponentSpecOrShardingTemplate(cluster, name)
	return comp != nil && ptr.Deref(comp.Stop, false)
}

func stoppedTargetMessage(ops *opsv1alpha1.OpsRequest, name string) string {
	return fmt.Sprintf("cannot execute %s on stopped component %q. Start it before retrying", ops.Spec.Type, name)
}

// Reconcile entry function when OpsRequest.status.phase is Running.
// loops till the operation is completed.
func (opsMgr *OpsManager) Reconcile(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (time.Duration, error) {
	var (
		opsBehaviour    OpsBehaviour
		ok              bool
		err             error
		requeueAfter    time.Duration
		opsRequestPhase opsv1alpha1.OpsPhase
		opsRequest      = opsRes.OpsRequest
	)

	if opsBehaviour, ok = opsMgr.OpsMap[opsRes.OpsRequest.Spec.Type]; !ok || opsBehaviour.OpsHandler == nil {
		return 0, PatchOpsHandlerNotSupported(reqCtx.Ctx, cli, opsRes)
	}
	// ReconcileAction can dispatch new work. Keep cancellation's existing result ordering.
	if _, expired := opsTimeout(opsRequest); opsRequest.Status.Phase == opsv1alpha1.OpsRunningPhase && expired {
		return 0, abortExpiredOpsBeforeDispatch(reqCtx, cli, opsRes)
	}
	if err = opsMgr.initRuntime(reqCtx, cli, opsRes); err != nil {
		return 0, err
	}
	opsRes.ToClusterPhase = opsBehaviour.ToClusterPhase
	if opsRequest.Spec.Type == opsv1alpha1.CustomType {
		err = initOpsDefAndValidate(reqCtx, cli, opsRes)
		if intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal) {
			return requeueAfter, opsMgr.handleOpsCompleted(reqCtx, cli, opsRes, opsv1alpha1.OpsFailedPhase,
				opsv1alpha1.NewCancelFailedCondition(opsRequest, err), opsv1alpha1.NewValidateFailedCondition(opsv1alpha1.ReasonValidateFailed, err.Error()))
		}
		if err != nil {
			return requeueAfter, err
		}
	}
	opsRequestPhase, requeueAfter, err = opsBehaviour.OpsHandler.ReconcileAction(reqCtx, cli, opsRes)
	if err != nil && opsRequestPhase != opsv1alpha1.OpsFailedPhase && opsRequestPhase != opsv1alpha1.OpsAbortedPhase {
		if intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal) {
			return requeueAfter, opsMgr.handleOpsCompleted(reqCtx, cli, opsRes, opsv1alpha1.OpsFailedPhase,
				opsv1alpha1.NewCancelFailedCondition(opsRequest, err), opsv1alpha1.NewFailedCondition(opsRequest, err))
		}
		return requeueAfter, err
	}
	switch opsRequestPhase {
	case opsv1alpha1.OpsSucceedPhase:
		return 0, opsMgr.handleOpsCompleted(reqCtx, cli, opsRes, opsRequestPhase,
			opsv1alpha1.NewCancelSucceedCondition(opsRequest.Name), opsv1alpha1.NewSucceedCondition(opsRequest))
	case opsv1alpha1.OpsFailedPhase:
		return 0, opsMgr.handleOpsCompleted(reqCtx, cli, opsRes, opsRequestPhase,
			opsv1alpha1.NewCancelFailedCondition(opsRequest, err), opsv1alpha1.NewFailedCondition(opsRequest, err))
	case opsv1alpha1.OpsAbortedPhase:
		if err := updateHAConfigIfNecessary(reqCtx, cli, opsRes.OpsRequest, "true"); err != nil {
			return 0, err
		}
		message := "Aborted because the Cluster spec fields managed by this OpsRequest were overwritten"
		if err != nil {
			message = err.Error()
		}
		return 0, PatchOpsStatus(reqCtx.Ctx, cli, opsRes, opsRequestPhase, opsv1alpha1.NewAbortedCondition(message))
	default:
		return opsMgr.checkAndHandleOpsTimeout(reqCtx, cli, opsRes, requeueAfter)
	}
}

func (opsMgr *OpsManager) handleOpsCompleted(reqCtx intctrlutil.RequestCtx,
	cli client.Client,
	opsRes *OpsResource,
	opsRequestPhase opsv1alpha1.OpsPhase,
	cancelledCondition,
	completedCondition *metav1.Condition) error {
	if err := updateHAConfigIfNecessary(reqCtx, cli, opsRes.OpsRequest, "true"); err != nil {
		return err
	}
	if opsRes.OpsRequest.Status.Phase == opsv1alpha1.OpsCancellingPhase {
		return PatchOpsStatus(reqCtx.Ctx, cli, opsRes, opsv1alpha1.OpsCancelledPhase, cancelledCondition)
	}
	return PatchOpsStatus(reqCtx.Ctx, cli, opsRes, opsRequestPhase, completedCondition)
}

// validateDependOnSuccessfulOps checks whether all prerequisites have succeeded.
func (opsMgr *OpsManager) validateDependOnSuccessfulOps(reqCtx intctrlutil.RequestCtx,
	cli client.Client,
	opsRes *OpsResource) (bool, error) {
	dependentOpsStr := opsRes.OpsRequest.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey]
	if dependentOpsStr == "" {
		return true, nil
	}
	unfinished := make(map[string]*opsv1alpha1.OpsRequest)
	for _, opsName := range strings.Split(dependentOpsStr, ",") {
		ops := &opsv1alpha1.OpsRequest{}
		if err := cli.Get(reqCtx.Ctx, client.ObjectKey{Name: opsName, Namespace: opsRes.OpsRequest.Namespace}, ops); err != nil {
			if apierrors.IsNotFound(err) {
				return false, intctrlutil.NewFatalError(err.Error())
			}
			return false, err
		}
		if ops.Status.Phase == opsv1alpha1.OpsSucceedPhase {
			continue
		}
		if ops.IsComplete() {
			condition := &metav1.Condition{
				Type:    opsv1alpha1.ConditionTypeCancelled,
				Status:  metav1.ConditionTrue,
				Reason:  opsv1alpha1.ReasonOpsCancelByController,
				Message: fmt.Sprintf("Required OpsRequest %q ended in phase %s", ops.Name, ops.Status.Phase),
			}
			return false, PatchOpsStatus(reqCtx.Ctx, cli, opsRes, opsv1alpha1.OpsCancelledPhase, condition)
		}
		unfinished[opsName] = ops
	}

	// Register wake-ups only after ruling out cancellation or a missing prerequisite.
	for _, ops := range unfinished {
		var related []string
		if names := ops.Annotations[constant.RelatedOpsAnnotationKey]; names != "" {
			related = strings.Split(names, ",")
		}
		if slices.Contains(related, opsRes.OpsRequest.Name) {
			continue
		}
		if ops.Annotations == nil {
			ops.Annotations = map[string]string{}
		}
		ops.Annotations[constant.RelatedOpsAnnotationKey] = strings.Join(append(related, opsRes.OpsRequest.Name), ",")
		if err := cli.Update(reqCtx.Ctx, ops); err != nil {
			return false, err
		}
	}
	return len(unfinished) == 0, nil
}

// opsTimeout returns zero and false when the request has no deadline.
func opsTimeout(ops *opsv1alpha1.OpsRequest) (remaining time.Duration, expired bool) {
	if ops.Spec.TimeoutSeconds == nil || *ops.Spec.TimeoutSeconds == 0 {
		return 0, false
	}
	remaining = time.Until(ops.Status.StartTimestamp.Add(time.Duration(*ops.Spec.TimeoutSeconds) * time.Second))
	return remaining, remaining <= 0
}

const opsTimeoutMessage = "Aborted due to exceeding the specified timeout period (timeoutSeconds)"

func abortExpiredOpsBeforeDispatch(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	// Keep the candidate private so the controller cannot flush a rejected timeout on error.
	original := opsRes.OpsRequest
	candidate := *opsRes
	candidate.OpsRequest = original.DeepCopy()
	condition := opsv1alpha1.NewAbortedCondition(opsTimeoutMessage)
	candidate.OpsRequest.SetStatusCondition(*condition)
	candidate.OpsRequest.Status.Phase = opsv1alpha1.OpsAbortedPhase
	candidate.OpsRequest.Status.CompletionTimestamp = metav1.Now()

	// A delayed wake-up may still see a request that has already completed.
	patch := client.MergeFromWithOptions(original, client.MergeFromWithOptimisticLock{})
	if err := cli.Status().Patch(reqCtx.Ctx, candidate.OpsRequest, patch); err != nil {
		return err
	}
	recordOpsEvents(&candidate, []*metav1.Condition{condition})
	if err := RemoveFromQueue(reqCtx.Ctx, cli, opsRes.Cluster, original.Name); err != nil {
		return err
	}
	*original = *candidate.OpsRequest
	return nil
}

func (opsMgr *OpsManager) checkAndHandleOpsTimeout(reqCtx intctrlutil.RequestCtx,
	cli client.Client,
	opsRes *OpsResource,
	requeueAfter time.Duration) (time.Duration, error) {
	remaining, expired := opsTimeout(opsRes.OpsRequest)
	if expired {
		return 0, PatchOpsStatus(reqCtx.Ctx, cli, opsRes, opsv1alpha1.OpsAbortedPhase,
			opsv1alpha1.NewAbortedCondition(opsTimeoutMessage))
	}
	if remaining > 0 && (requeueAfter == 0 || remaining < requeueAfter) {
		return remaining, nil
	}
	return requeueAfter, nil
}

func GetOpsManager() *OpsManager {
	opsManagerOnce.Do(func() {
		opsManager = &OpsManager{
			OpsMap: make(map[opsv1alpha1.OpsType]OpsBehaviour),
		}
	})
	return opsManager
}

func (opsMgr *OpsManager) initRuntime(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	if opsRes.Runtimes != nil {
		return nil
	}
	runtimes, err := buildOpsRuntimes(reqCtx.Ctx, cli, opsRes)
	if err != nil {
		return err
	}
	opsRes.Runtimes = runtimes
	return nil
}
