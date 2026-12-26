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
	"errors"
	"fmt"
	"reflect"
	"strings"
	"time"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/operations"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/multicluster"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	customops "github.com/apecloud/kubeblocks/pkg/operations/custom"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

// OpsRequestReconciler reconciles a OpsRequest object
type OpsRequestReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=operations.kubeblocks.io,resources=opsrequests,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=operations.kubeblocks.io,resources=opsrequests/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=operations.kubeblocks.io,resources=opsrequests/finalizers,verbs=update
// +kubebuilder:rbac:groups=workloads.kubeblocks.io,resources=instances,verbs=get;list;watch

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.11.0/pkg/reconcile
func (r *OpsRequestReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reqCtx := intctrlutil.RequestCtx{
		Ctx:      ctx,
		Req:      req,
		Log:      log.FromContext(ctx).WithValues("opsRequest", req.NamespacedName),
		Recorder: r.Recorder,
	}
	reqCtx.Log.Info("reconcile", "opsRequest", req.NamespacedName)
	opsCtrlHandler := &opsControllerHandler{}
	return opsCtrlHandler.Handle(reqCtx, &operations.OpsResource{Recorder: r.Recorder},
		r.fetchOpsRequest,
		r.fetchCluster,
		r.handleDeletion,
		r.addClusterLabelAndSetOwnerReference,
		r.handleCancelSignal,
		r.handleOpsRequestByPhase,
	)
}

// SetupWithManager sets up the controller with the Manager.
func (r *OpsRequestReconciler) SetupWithManager(mgr ctrl.Manager, multiClusterMgr multicluster.Manager) error {
	if err := mgr.GetFieldIndexer().IndexField(context.Background(), &opsv1alpha1.OpsRequest{}, dependencyIndex, indexPendingDependencies); err != nil {
		return err
	}
	b := intctrlutil.NewControllerManagedBy(mgr).
		For(&opsv1alpha1.OpsRequest{}).
		Watches(&opsv1alpha1.OpsRequest{}, handler.EnqueueRequestsFromMapFunc(r.dependentRequests),
			builder.WithPredicates(predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
				old, next := e.ObjectOld.(*opsv1alpha1.OpsRequest), e.ObjectNew.(*opsv1alpha1.OpsRequest)
				return old.Status.Phase != next.Status.Phase ||
					old.Spec.EnqueueOnForce != next.Spec.EnqueueOnForce ||
					old.Annotations[constant.DisableHAAnnotationKey] != next.Annotations[constant.DisableHAAnnotationKey] ||
					old.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] != next.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey]
			}})).
		Watches(&appsv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(queuedRequests),
			builder.WithPredicates(predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
				return e.ObjectOld.GetAnnotations()[constant.OpsRequestAnnotationKey] != e.ObjectNew.GetAnnotations()[constant.OpsRequestAnnotationKey]
			}})).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: viper.GetInt(constant.CfgKBReconcileWorkers) / 2,
		}).
		Watches(&appsv1.Cluster{}, handler.EnqueueRequestsFromMapFunc(r.parseRunningOpsRequests)).
		Watches(&workloads.InstanceSet{}, handler.EnqueueRequestsFromMapFunc(r.parseRunningOpsRequestsForInstanceSet)).
		Watches(&parametersv1alpha1.ComponentParameter{}, handler.EnqueueRequestsFromMapFunc(r.parseRunningOpsRequestsForComponentParameter)).
		Watches(&dpv1alpha1.Backup{}, handler.EnqueueRequestsFromMapFunc(r.parseBackupOpsRequest)).
		Owns(&dpv1alpha1.Restore{}).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
			return customops.PodRequests(ctx, r.Client, object.(*corev1.Pod))
		})).
		Watches(&corev1.Pod{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
			return operations.RebuildInstancePodRequests(ctx, r.Client, object.(*corev1.Pod))
		})).
		Watches(&batchv1.Job{}, handler.EnqueueRequestsFromMapFunc(func(ctx context.Context, object client.Object) []reconcile.Request {
			return customops.JobRequests(ctx, r.Client, object.(*batchv1.Job))
		}))
	if multiClusterMgr != nil {
		multiClusterMgr.Watch(b, &workloads.Instance{}, handler.EnqueueRequestsFromMapFunc(r.parseRunningOpsRequestsForInstance))
	}
	return b.Complete(r)
}

// fetchOpsRequestAndCluster fetches the OpsRequest from the request.
func (r *OpsRequestReconciler) fetchOpsRequest(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	opsRequest := &opsv1alpha1.OpsRequest{}
	if err := r.Client.Get(reqCtx.Ctx, reqCtx.Req.NamespacedName, opsRequest); err != nil {
		if !apierrors.IsNotFound(err) {
			return intctrlutil.ResultToP(intctrlutil.RequeueWithError(err, reqCtx.Log, ""))
		}
		// if the opsRequest is not found, we need to check if this opsRequest is deleted abnormally
		if err = r.handleOpsReqDeletedDuringRunning(reqCtx); err != nil {
			return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
		}
		return intctrlutil.ResultToP(intctrlutil.Reconciled())
	}
	opsRes.OpsRequest = opsRequest
	return nil, nil
}

// handleDeletion handles the delete event of the OpsRequest.
func (r *OpsRequestReconciler) handleDeletion(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	cluster := opsRes.Cluster
	if cluster != nil {
		if opsRes.OpsRequest.Status.Phase == opsv1alpha1.OpsRunningPhase && !cluster.IsDeleting() {
			return nil, nil
		}
		if cluster.IsDeleting() && opsRes.OpsRequest.DeletionTimestamp.IsZero() {
			// Temporary pods created by the request may prevent the Cluster's PVCs from being deleted.
			if err := r.Client.Delete(reqCtx.Ctx, opsRes.OpsRequest); err != nil {
				return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
			}
			return intctrlutil.ResultToP(intctrlutil.Reconciled())
		}
	}
	return intctrlutil.HandleCRDeletion(reqCtx, r, opsRes.OpsRequest, constant.OpsRequestFinalizerName, func() (*ctrl.Result, error) {
		if opsRes.OpsRequest.Spec.Type == opsv1alpha1.CustomType {
			if err := customops.DeleteManagerNamespacePods(reqCtx.Ctx, r.Client, opsRes.OpsRequest); err != nil {
				return nil, err
			}
		}
		return nil, operations.RemoveFromQueue(reqCtx.Ctx, r.Client, cluster, opsRes.OpsRequest.Name)
	})
}

// fetchCluster resolves the request's target. A deleting request may proceed without
// a Cluster when its original target is gone; handleDeletion then cleans up only the request.
func (r *OpsRequestReconciler) fetchCluster(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	cluster := &appsv1.Cluster{}
	opsBehaviour, ok := operations.GetOpsManager().OpsMap[opsRes.OpsRequest.Spec.Type]
	if !ok || opsBehaviour.OpsHandler == nil {
		return nil, operations.PatchOpsHandlerNotSupported(reqCtx.Ctx, r.Client, opsRes)
	}
	if opsBehaviour.IsClusterCreation {
		// check if the cluster already exists
		cluster.Name = opsRes.OpsRequest.Spec.GetClusterName()
		cluster.Namespace = opsRes.OpsRequest.GetNamespace()
		opsRes.Cluster = cluster
		return nil, nil
	}
	if err := r.Client.Get(reqCtx.Ctx, client.ObjectKey{
		Namespace: opsRes.OpsRequest.GetNamespace(),
		Name:      opsRes.OpsRequest.Spec.GetClusterName(),
	}, cluster); err != nil {
		if apierrors.IsNotFound(err) {
			_ = operations.PatchClusterNotFound(reqCtx.Ctx, r.Client, opsRes)
			if !opsRes.OpsRequest.DeletionTimestamp.IsZero() {
				return nil, nil
			}
		}
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	if owner := clusterOwnerReference(opsRes.OpsRequest); owner != nil &&
		(owner.Name != cluster.Name || owner.UID != cluster.UID) {
		if !opsRes.OpsRequest.DeletionTimestamp.IsZero() {
			return nil, nil
		}
		return nil, fmt.Errorf("cluster %s/%s UID %s does not match OpsRequest owner %s UID %s",
			cluster.Namespace, cluster.Name, cluster.UID, owner.Name, owner.UID)
	}
	opsRes.Cluster = cluster
	return nil, nil
}

// handleOpsRequestByPhase handles the OpsRequest by its phase.
func (r *OpsRequestReconciler) handleOpsRequestByPhase(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	switch opsRes.OpsRequest.Status.Phase {
	case "":
		// update status.phase to pending
		if err := operations.PatchOpsStatus(reqCtx.Ctx, r.Client, opsRes, opsv1alpha1.OpsPendingPhase,
			opsv1alpha1.NewWaitForProcessingCondition(opsRes.OpsRequest)); err != nil {
			return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
		}
		return intctrlutil.ResultToP(intctrlutil.Reconciled())
	case opsv1alpha1.OpsPendingPhase, opsv1alpha1.OpsCreatingPhase:
		return r.doOpsRequestAction(reqCtx, opsRes)
	case opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsCancellingPhase:
		return r.reconcileStatusDuringRunningOrCanceling(reqCtx, opsRes)
	case opsv1alpha1.OpsSucceedPhase:
		return r.handleSucceedOpsRequest(reqCtx, opsRes.OpsRequest)
	default:
		return r.handleUnsuccessfulCompletionOpsRequest(reqCtx, opsRes)
	}
}

// handleCancelSignal handles the cancel signal for opsRequest.
func (r *OpsRequestReconciler) handleCancelSignal(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	opsRequest := opsRes.OpsRequest
	if !opsRequest.Spec.Cancel {
		return nil, nil
	}
	if opsRequest.IsComplete() || opsRequest.Status.Phase == opsv1alpha1.OpsCancellingPhase {
		return nil, nil
	}
	if opsRequest.Status.Phase == opsv1alpha1.OpsPendingPhase {
		return &ctrl.Result{}, operations.PatchOpsStatus(reqCtx.Ctx, r.Client, opsRes, opsv1alpha1.OpsCancelledPhase)
	}
	opsBehaviour := operations.GetOpsManager().OpsMap[opsRequest.Spec.Type]
	if opsBehaviour.CancelFunc == nil {
		r.Recorder.Eventf(opsRequest, corev1.EventTypeWarning, reasonOpsCancelActionNotSupported,
			"Type: %s does not support cancel action if the phase is not Pending.", opsRequest.Spec.Type)
		return nil, nil
	}
	deepCopyOps := opsRequest.DeepCopy()
	if err := opsBehaviour.CancelFunc(reqCtx, r.Client, opsRes); err != nil {
		if intctrlutil.IsTargetError(err, intctrlutil.ErrorIgnoreCancel) {
			r.Recorder.Eventf(opsRequest, corev1.EventTypeWarning, reasonOpsCancelActionNotSupported, err.Error())
			return nil, nil
		}
		r.Recorder.Eventf(opsRequest, corev1.EventTypeWarning, reasonOpsCancelActionFailed, err.Error())
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	opsRequest.Status.CancelTimestamp = metav1.Time{Time: time.Now()}
	if err := operations.PatchOpsStatusWithOpsDeepCopy(reqCtx.Ctx, r.Client, opsRes, deepCopyOps,
		opsv1alpha1.OpsCancellingPhase, opsv1alpha1.NewCancelingCondition(opsRes.OpsRequest)); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	return intctrlutil.ResultToP(intctrlutil.Reconciled())
}

// handleSucceedOpsRequest the opsRequest will be deleted after one hour when status.phase is Succeed
func (r *OpsRequestReconciler) handleSucceedOpsRequest(reqCtx intctrlutil.RequestCtx, opsRequest *opsv1alpha1.OpsRequest) (*ctrl.Result, error) {
	if err := r.annotateRelatedOps(reqCtx, opsRequest); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	if opsRequest.Spec.Type == opsv1alpha1.CustomType {
		if err := customops.DeleteJobs(reqCtx.Ctx, r.Client, opsRequest); err != nil {
			return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
		}
	}
	if opsRequest.Status.CompletionTimestamp.IsZero() || opsRequest.Spec.TTLSecondsAfterSucceed == 0 {
		return intctrlutil.ResultToP(intctrlutil.Reconciled())
	}
	deadline := opsRequest.Status.CompletionTimestamp.Add(time.Duration(opsRequest.Spec.TTLSecondsAfterSucceed) * time.Second)
	if time.Now().Before(deadline) {
		return intctrlutil.ResultToP(intctrlutil.RequeueAfter(time.Until(deadline), reqCtx.Log, ""))
	}
	// the opsRequest will be deleted after spec.ttlSecondsAfterSucceed seconds when status.phase is Succeed
	if err := r.Client.Delete(reqCtx.Ctx, opsRequest); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	return intctrlutil.ResultToP(intctrlutil.Reconciled())
}

func (r *OpsRequestReconciler) handleUnsuccessfulCompletionOpsRequest(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	opsRequest := opsRes.OpsRequest
	if err := r.annotateRelatedOps(reqCtx, opsRes.OpsRequest); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	if err := r.cleanupQueue(reqCtx, opsRes.Cluster); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	if opsRequest.Status.CompletionTimestamp.IsZero() || opsRequest.Spec.TTLSecondsAfterUnsuccessfulCompletion == 0 {
		return intctrlutil.ResultToP(intctrlutil.Reconciled())
	}
	deadline := opsRequest.Status.CompletionTimestamp.Add(time.Duration(opsRequest.Spec.TTLSecondsAfterUnsuccessfulCompletion) * time.Second)
	if time.Now().Before(deadline) {
		return intctrlutil.ResultToP(intctrlutil.RequeueAfter(time.Until(deadline), reqCtx.Log, ""))
	}
	// the opsRequest will be deleted after spec.ttlSecondsAfterUnsuccessfulCompletion seconds when status.phase is Failed, Cancelled or Aborted
	if err := r.Client.Delete(reqCtx.Ctx, opsRequest); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	return intctrlutil.ResultToP(intctrlutil.Reconciled())
}

// reconcileStatusDuringRunningOrCanceling reconciles the status of OpsRequest when it is running or canceling.
func (r *OpsRequestReconciler) reconcileStatusDuringRunningOrCanceling(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	opsRequest := opsRes.OpsRequest
	// wait for OpsRequest.status.phase to Succeed
	if requeueAfter, err := operations.GetOpsManager().Reconcile(reqCtx, r.Client, opsRes); err != nil {
		if !apierrors.IsConflict(err) {
			r.Recorder.Eventf(opsRequest, corev1.EventTypeWarning, reasonOpsReconcileStatusFailed, "Failed to reconcile the status of OpsRequest: %s", err.Error())
		}
		return intctrlutil.ResultToP(intctrlutil.RequeueWithError(err, reqCtx.Log, ""))
	} else if requeueAfter != 0 {
		// if the reconcileAction need requeue, do it
		return intctrlutil.ResultToP(intctrlutil.RequeueAfter(requeueAfter, reqCtx.Log, ""))
	}
	return intctrlutil.ResultToP(intctrlutil.Reconciled())
}

// addClusterLabelAndSetOwnerReference adds the cluster label and set the owner reference of the OpsRequest.
func (r *OpsRequestReconciler) addClusterLabelAndSetOwnerReference(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	// if the opsBehaviour will create cluster, the cluster don't exist now
	// so don't add label and set owner reference in here
	// it should be done in this opsRequest action
	opsBehaviour := operations.GetOpsManager().OpsMap[opsRes.OpsRequest.Spec.Type]
	if opsBehaviour.IsClusterCreation {
		return nil, nil
	}

	// add label of clusterRef
	opsRequest := opsRes.OpsRequest
	clusterName := opsRequest.Labels[constant.AppInstanceLabelKey]
	opsType := opsRequest.Labels[constant.OpsRequestTypeLabelKey]
	if clusterName == opsRequest.Spec.GetClusterName() && opsType == string(opsRequest.Spec.Type) && clusterOwnerReference(opsRequest) != nil {
		return nil, nil
	}
	patch := client.MergeFrom(opsRequest.DeepCopy())
	if opsRequest.Labels == nil {
		opsRequest.Labels = map[string]string{}
	}
	opsRequest.Labels[constant.AppInstanceLabelKey] = opsRequest.Spec.GetClusterName()
	opsRequest.Labels[constant.OpsRequestTypeLabelKey] = string(opsRequest.Spec.Type)
	scheme, _ := appsv1.SchemeBuilder.Build()
	if err := controllerutil.SetOwnerReference(opsRes.Cluster, opsRequest, scheme); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	if err := r.Client.Patch(reqCtx.Ctx, opsRequest, patch); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	return intctrlutil.ResultToP(intctrlutil.Reconciled())
}

func clusterOwnerReference(opsRequest *opsv1alpha1.OpsRequest) *metav1.OwnerReference {
	for i := range opsRequest.OwnerReferences {
		owner := &opsRequest.OwnerReferences[i]
		gv, err := schema.ParseGroupVersion(owner.APIVersion)
		if err == nil && gv.Group == appsv1.GroupVersion.Group && owner.Kind == appsv1.ClusterKind {
			return owner
		}
	}
	return nil
}

// doOpsRequestAction will do the action of the OpsRequest.
func (r *OpsRequestReconciler) doOpsRequestAction(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error) {
	// process opsRequest entry function
	opsRequest := opsRes.OpsRequest
	opsDeepCopy := opsRequest.DeepCopy()
	res, err := operations.GetOpsManager().Do(reqCtx, r.Client, opsRes)
	if err != nil {
		if !apierrors.IsConflict(err) {
			r.Recorder.Eventf(opsRequest, corev1.EventTypeWarning, reasonOpsDoActionFailed, "Failed to process the operation of OpsRequest: %s", err.Error())
		}
		if !reflect.DeepEqual(opsRequest.Status, opsDeepCopy.Status) {
			if patchErr := r.Client.Status().Patch(reqCtx.Ctx, opsRequest, client.MergeFrom(opsDeepCopy)); patchErr != nil {
				return intctrlutil.ResultToP(intctrlutil.RequeueWithError(err, reqCtx.Log, ""))
			}
		}
		return intctrlutil.ResultToP(intctrlutil.RequeueWithError(err, reqCtx.Log, ""))
	}

	if res != nil {
		return res, nil
	}
	opsRequest.Status.Phase = opsv1alpha1.OpsRunningPhase
	opsRequest.Status.ClusterGeneration = opsRes.Cluster.Generation
	if err = r.Client.Status().Patch(reqCtx.Ctx, opsRequest, client.MergeFrom(opsDeepCopy)); err != nil {
		return intctrlutil.ResultToP(intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, ""))
	}
	return intctrlutil.ResultToP(intctrlutil.Reconciled())
}

// handleOpsReqDeletedDuringRunning handles the cluster annotation if the OpsRequest is deleted during running.
func (r *OpsRequestReconciler) handleOpsReqDeletedDuringRunning(reqCtx intctrlutil.RequestCtx) error {
	clusterList := &appsv1.ClusterList{}
	if err := r.Client.List(reqCtx.Ctx, clusterList, client.InNamespace(reqCtx.Req.Namespace)); err != nil {
		return err
	}
	for _, cluster := range clusterList.Items {
		if err := r.cleanupQueue(reqCtx, &cluster); err != nil {
			return err
		}
	}
	return nil
}

// Cleanup after completion or deletion skips unreadable queues but retries failed writes.
func (r *OpsRequestReconciler) cleanupQueue(reqCtx intctrlutil.RequestCtx, cluster *appsv1.Cluster) error {
	err := operations.RemoveFromQueue(reqCtx.Ctx, r.Client, cluster, reqCtx.Req.Name)
	if errors.Is(err, operations.ErrInvalidQueue) {
		return nil
	}
	return err
}

const dependencyIndex = "opsRequest.successfulDependency"

func indexPendingDependencies(obj client.Object) []string {
	op := obj.(*opsv1alpha1.OpsRequest)
	if op.Status.Phase != opsv1alpha1.OpsPendingPhase {
		return nil
	}
	return operations.SuccessfulOpsDependencies(op)
}

// A dependency edit can change the order through several non-queued requests
// without changing any intermediate object's phase. Follow the reverse edges
// in the informer cache and enqueue each affected Pending request once.
func (r *OpsRequestReconciler) dependentRequests(ctx context.Context, obj client.Object) []reconcile.Request {
	root := client.ObjectKeyFromObject(obj)
	clusters := map[string]bool{}
	trackQueue := func(op *opsv1alpha1.OpsRequest) {
		if op.Status.Phase == opsv1alpha1.OpsPendingPhase || op.Annotations[constant.DisableHAAnnotationKey] != "" {
			clusters[op.Spec.ClusterName] = true
		}
	}
	trackQueue(obj.(*opsv1alpha1.OpsRequest))
	seen := map[string]bool{root.Name: true}
	work := []reconcile.Request{{NamespacedName: root}}
	for i := 0; i < len(work); i++ {
		var dependents opsv1alpha1.OpsRequestList
		if err := r.List(ctx, &dependents, client.InNamespace(root.Namespace), client.MatchingFields{dependencyIndex: work[i].Name}); err != nil {
			log.FromContext(ctx).Error(err, "Cannot read OpsRequest dependency index", "request", work[i])
			continue
		}
		for j := range dependents.Items {
			op := &dependents.Items[j]
			if !seen[op.Name] {
				seen[op.Name] = true
				trackQueue(op)
				work = append(work, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(op)})
			}
		}
	}
	// An edit can change the order of other waiters without writing the queue.
	for name := range clusters {
		cluster := &appsv1.Cluster{}
		if err := r.Get(ctx, client.ObjectKey{Namespace: root.Namespace, Name: name}, cluster); err != nil {
			if !apierrors.IsNotFound(err) {
				log.FromContext(ctx).Error(err, "Cannot read OpsRequest queue", "cluster", name)
			}
			continue
		}
		for _, req := range queuedRequests(ctx, cluster) {
			if !seen[req.Name] {
				seen[req.Name] = true
				work = append(work, req)
			}
		}
	}
	return work[1:]
}

// A queue update can unblock more than one scope, including forced
// requests behind the head. Ordinary workload events keep their narrow fanout.
func queuedRequests(_ context.Context, obj client.Object) []reconcile.Request {
	queue, err := opsutil.GetOpsRequestSliceFromCluster(obj.(*appsv1.Cluster))
	if err != nil {
		return nil
	}
	var requests []reconcile.Request
	for _, record := range queue {
		requests = append(requests, reconcile.Request{NamespacedName: types.NamespacedName{Namespace: obj.GetNamespace(), Name: record.Name}})
	}
	return requests
}

func (r *OpsRequestReconciler) getRunningOpsRequestsFromCluster(cluster *appsv1.Cluster) []reconcile.Request {
	var (
		opsRequestSlice []opsv1alpha1.OpsRecorder
		err             error
		requests        []reconcile.Request
		clusterType     = "cluster"
		typeSet         = map[string]opsv1alpha1.OpsRecorder{}
	)
	if opsRequestSlice, err = opsutil.GetOpsRequestSliceFromCluster(cluster); err != nil {
		return nil
	}
	for i := range opsRequestSlice {
		ops := opsRequestSlice[i]
		if !ops.InQueue {
			// append running opsRequest
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: cluster.Namespace,
					Name:      ops.Name,
				},
			})
		}
		opsType := string(ops.Type)
		if !opsRequestSlice[i].QueueBySelf {
			// If opsRequest is not the type-scope queue, unified as "cluster" scope.
			opsType = clusterType
		}
		if _, ok := typeSet[opsType]; !ok {
			typeSet[opsType] = ops
		}
	}

	for _, v := range typeSet {
		if v.InQueue {
			// append the first opsRequest which is in the queue.
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: cluster.Namespace,
					Name:      v.Name,
				},
			})
		}
	}
	return requests
}

func (r *OpsRequestReconciler) parseRunningOpsRequests(ctx context.Context, object client.Object) []reconcile.Request {
	cluster := object.(*appsv1.Cluster)
	if cluster.IsDeleting() {
		// if the cluster is deleting, we should enqueue all the opsRequests in this cluster.
		opsList := &opsv1alpha1.OpsRequestList{}
		_ = r.Client.List(ctx, opsList, client.InNamespace(cluster.Namespace), client.MatchingLabels{
			constant.AppInstanceLabelKey: cluster.Name,
		})
		var requests []reconcile.Request
		for i := range opsList.Items {
			requests = append(requests, reconcile.Request{
				NamespacedName: types.NamespacedName{
					Namespace: cluster.Namespace,
					Name:      opsList.Items[i].Name,
				},
			})
		}
		return requests
	}
	return r.getRunningOpsRequestsFromCluster(cluster)
}

func (r *OpsRequestReconciler) parseRunningOpsRequestsForInstanceSet(ctx context.Context, object client.Object) []reconcile.Request {
	its := object.(*workloads.InstanceSet)
	clusterName := its.Labels[constant.AppInstanceLabelKey]
	if clusterName == "" {
		return nil
	}
	cluster := &appsv1.Cluster{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: its.Namespace}, cluster); err != nil {
		return nil
	}
	return r.getRunningOpsRequestsFromCluster(cluster)
}

func (r *OpsRequestReconciler) parseRunningOpsRequestsForInstance(ctx context.Context, object client.Object) []reconcile.Request {
	inst := object.(*workloads.Instance)
	clusterName := inst.Labels[constant.AppInstanceLabelKey]
	if clusterName == "" {
		return nil
	}
	cluster := &appsv1.Cluster{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: inst.Namespace}, cluster); err != nil {
		return nil
	}
	return r.getRunningOpsRequestsFromCluster(cluster)
}

func (r *OpsRequestReconciler) parseRunningOpsRequestsForComponentParameter(ctx context.Context, object client.Object) []reconcile.Request {
	componentParameter := object.(*parametersv1alpha1.ComponentParameter)
	clusterName := componentParameter.Labels[constant.AppInstanceLabelKey]
	if clusterName == "" {
		clusterName = componentParameter.Spec.ClusterName
	}
	if clusterName == "" {
		return nil
	}
	cluster := &appsv1.Cluster{}
	if err := r.Client.Get(ctx, client.ObjectKey{Name: clusterName, Namespace: componentParameter.Namespace}, cluster); err != nil {
		return nil
	}
	return r.getRunningOpsRequestsFromCluster(cluster)
}

func (r *OpsRequestReconciler) parseBackupOpsRequest(ctx context.Context, object client.Object) []reconcile.Request {
	backup := object.(*dpv1alpha1.Backup)
	var (
		requests []reconcile.Request
	)
	opsRequestRecorder := opsutil.GetOpsRequestFromBackup(backup)
	if opsRequestRecorder != nil {
		requests = append(requests, reconcile.Request{
			NamespacedName: types.NamespacedName{
				Namespace: backup.Namespace,
				Name:      opsRequestRecorder.Name,
			},
		})
	}
	return requests
}

// annotateRelatedOps annotates the related opsRequests to reconcile.
func (r *OpsRequestReconciler) annotateRelatedOps(reqCtx intctrlutil.RequestCtx, opsRequest *opsv1alpha1.OpsRequest) error {
	relatedOpsStr := opsRequest.Annotations[constant.RelatedOpsAnnotationKey]
	if relatedOpsStr == "" {
		return nil
	}
	relatedOpsNames := strings.Split(relatedOpsStr, ",")
	for _, opsName := range relatedOpsNames {
		relatedOps := &opsv1alpha1.OpsRequest{}
		if err := r.Client.Get(reqCtx.Ctx, client.ObjectKey{Name: opsName, Namespace: opsRequest.Namespace}, relatedOps); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return err
		}
		// Old registrations can point both ways after a dependency change.
		if relatedOps.IsComplete() {
			continue
		}
		if relatedOps.Annotations[constant.ReconcileAnnotationKey] == opsRequest.ResourceVersion {
			continue
		}
		if relatedOps.Annotations == nil {
			relatedOps.Annotations = map[string]string{}
		}
		relatedOps.Annotations[constant.ReconcileAnnotationKey] = opsRequest.ResourceVersion
		if err := r.Client.Update(reqCtx.Ctx, relatedOps); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	return nil
}

type opsRequestStep func(reqCtx intctrlutil.RequestCtx, opsRes *operations.OpsResource) (*ctrl.Result, error)

type opsControllerHandler struct {
}

func (h *opsControllerHandler) Handle(reqCtx intctrlutil.RequestCtx,
	opsRes *operations.OpsResource,
	steps ...opsRequestStep) (ctrl.Result, error) {
	for _, step := range steps {
		res, err := step(reqCtx, opsRes)
		if res != nil {
			return *res, err
		}
		if err != nil {
			return intctrlutil.RequeueWithError(err, reqCtx.Log, "")
		}
	}
	return intctrlutil.Reconciled()
}
