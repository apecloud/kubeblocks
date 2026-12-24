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
	"maps"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
)

// The sender and receiver must evaluate the same policy, including queue order.
type preemptionPolicy struct {
	target           opsv1alpha1.OpsType
	includeFollowing bool
	matches          func(*appsv1.Cluster, *opsv1alpha1.OpsRequest, *opsv1alpha1.OpsRequest) bool
}

func (r *OpsResource) preemptionReader(cli client.Client) client.Reader {
	if r.PreemptionReader != nil {
		return r.PreemptionReader
	}
	return cli
}

func (r *OpsResource) preemptionPeer(ctx context.Context, cli client.Client, name string) (*opsv1alpha1.OpsRequest, error) {
	peer := &opsv1alpha1.OpsRequest{}
	if err := r.preemptionReader(cli).Get(ctx, client.ObjectKey{Namespace: r.OpsRequest.Namespace, Name: name}, peer); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if !r.sameCluster(peer) {
		return nil, nil
	}
	return peer, nil
}

func (r *OpsResource) sameCluster(peer *opsv1alpha1.OpsRequest) bool {
	if peer.Spec.GetClusterName() != r.Cluster.Name {
		return false
	}
	for _, owner := range peer.OwnerReferences {
		if owner.Kind == appsv1.ClusterKind && owner.UID != r.Cluster.UID {
			return false
		}
	}
	return true
}

// UsesCooperativePreemption reports whether the handler participates in
// preemption before publishing its action.
func (r *OpsResource) UsesCooperativePreemption() bool {
	return GetOpsManager().OpsMap[r.OpsRequest.Spec.Type].preemption != nil
}

func preemptorIndex(queue []opsv1alpha1.OpsRecorder, by *opsv1alpha1.OpsRequest) int {
	i, record := GetOpsRecorderFromSlice(queue, by.Name)
	if record.InQueue || record.Type != by.Spec.Type || by.Status.Phase != opsv1alpha1.OpsCreatingPhase || !by.DeletionTimestamp.IsZero() {
		return -1
	}
	return i
}

func (p *preemptionPolicy) candidate(queue []opsv1alpha1.OpsRecorder, sender, target int) bool {
	return sender >= 0 && target >= 0 && (target < sender || p.includeFollowing && target != sender) &&
		queue[target].Type == p.target
}

func preemptionQueue(res *OpsResource) ([]opsv1alpha1.OpsRecorder, int, error) {
	queue, err := opsutil.GetOpsRequestSliceFromCluster(res.Cluster)
	if err != nil {
		return nil, -1, err
	}
	by := res.OpsRequest
	sender := preemptorIndex(queue, by)
	if sender < 0 {
		// A failed terminal write can leave an admitted Restart without an
		// entry. It can retry its action, but has no position to preempt from.
		if by.Spec.Type == opsv1alpha1.RestartType && by.Status.Phase == opsv1alpha1.OpsCreatingPhase && by.DeletionTimestamp.IsZero() {
			if i, _ := GetOpsRecorderFromSlice(queue, by.Name); i < 0 {
				return queue, -1, nil
			}
		}
		return nil, -1, intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for queue entry of %s", res.OpsRequest.Name)
	}
	return queue, sender, nil
}

func patchPreemption(ctx context.Context, cli client.Client, old, updated *opsv1alpha1.OpsRequest) error {
	return cli.Patch(ctx, updated, client.MergeFromWithOptions(old, client.MergeFromWithOptimisticLock{}))
}

// Only the queue can authorize a new request. A label on the receiver keeps
// an existing request visible across dequeue until the receiver is terminal.
func waitForPreemption(ctx context.Context, cli client.Client, res *OpsResource) error {
	queue, sender, err := preemptionQueue(res)
	if err != nil {
		return err
	}
	by := res.OpsRequest
	wait := intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "checking preemption for %s", by.Name)
	if sender < 0 {
		// Validation passed. Honor an incoming request before retrying Action.
		if handled, err := reconcilePreemption(ctx, cli, res, true); err != nil {
			return err
		} else if handled {
			return wait
		}
		return nil
	}

	policy := GetOpsManager().OpsMap[by.Spec.Type].preemption
	key := constant.PreemptRequestPrefix + string(by.UID)
	blocked, checkedHA := false, false
	for i, record := range queue {
		if !policy.candidate(queue, sender, i) {
			continue
		}
		target, err := res.preemptionPeer(ctx, cli, record.Name)
		if err != nil {
			return err
		}
		if target == nil || target.Spec.Type != policy.target || !policy.matches(res.Cluster, by, target) {
			continue
		}
		// A terminal Restart can still be removing its queue entry.
		blocked = true
		if target.IsComplete() || target.Labels[key] == string(target.UID) {
			continue
		}
		if !checkedHA {
			if err := checkPreemptionHA(ctx, cli, by); err != nil {
				return err
			}
			checkedHA = true
		}
		updated := target.DeepCopy()
		if updated.Labels == nil {
			updated.Labels = make(map[string]string)
		}
		updated.Labels[key] = string(target.UID)
		if err := patchPreemption(ctx, cli, target, updated); err != nil && !apierrors.IsNotFound(err) {
			return err
		}
	}
	if blocked {
		return wait
	}

	// An informer may not have observed our last notification yet. Never
	// release the action based on a missing ACK or a stale label search.
	var notified opsv1alpha1.OpsRequestList
	if err := res.preemptionReader(cli).List(ctx, &notified, client.InNamespace(by.Namespace), client.HasLabels{key}); err != nil {
		return err
	}
	for i := range notified.Items {
		target := &notified.Items[i]
		if index, _ := GetOpsRecorderFromSlice(queue, target.Name); index >= 0 {
			continue // Already checked against the current queue order.
		}
		if target.Labels[key] == string(target.UID) && !target.IsComplete() && target.Spec.Type == policy.target &&
			res.sameCluster(target) && policy.matches(res.Cluster, by, target) {
			return wait
		}
	}
	return nil
}

func checkPreemptionHA(ctx context.Context, cli client.Client, by *opsv1alpha1.OpsRequest) error {
	if _, ok := by.Annotations[constant.DisableHAAnnotationKey]; !ok {
		return nil
	}
	err := updateHAConfigIfNecessary(intctrlutil.RequestCtx{Ctx: ctx}, client.NewDryRunClient(cli), by, "false")
	if apierrors.IsNotFound(err) {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for HA configuration: %v", err)
	}
	return err
}

// ReconcilePreemption handles notifications before dependency checks and phase dispatch.
func ReconcilePreemption(ctx context.Context, cli client.Client, res *OpsResource) (bool, error) {
	return reconcilePreemption(ctx, cli, res, false)
}

// HasPreemptionRequest reports whether a requester has notified this operation.
func (r *OpsResource) HasPreemptionRequest() bool {
	for key := range r.OpsRequest.Labels {
		if strings.HasPrefix(key, constant.PreemptRequestPrefix) {
			return true
		}
	}
	return false
}

func reconcilePreemption(ctx context.Context, cli client.Client, res *OpsResource, resumeDequeued bool) (bool, error) {
	op := res.OpsRequest
	requested := res.HasPreemptionRequest()
	// A stale Creating must not repeat Action after an abort or miss a request.
	if res.PreemptionReader != nil && (requested || (op.Status.Phase == opsv1alpha1.OpsCreatingPhase && res.UsesCooperativePreemption())) {
		current := &opsv1alpha1.OpsRequest{}
		if err := res.PreemptionReader.Get(ctx, client.ObjectKeyFromObject(op), current); err != nil {
			return true, client.IgnoreNotFound(err)
		}
		if current.UID != op.UID || current.ResourceVersion != op.ResourceVersion {
			return true, nil
		}
	}

	updated := op.DeepCopy()
	if op.Status.Phase != opsv1alpha1.OpsCreatingPhase {
		for key := range updated.Annotations {
			if strings.HasPrefix(key, constant.PreemptAckPrefix) {
				delete(updated.Annotations, key)
			}
		}
	}
	if requested {
		if handled, err := handlePreemptionRequests(ctx, cli, res, updated, resumeDequeued); handled || err != nil {
			return handled, err
		}
	}
	if !maps.Equal(updated.Labels, op.Labels) || !maps.Equal(updated.Annotations, op.Annotations) {
		return true, patchPreemption(ctx, cli, op, updated)
	}
	return false, nil
}

func handlePreemptionRequests(ctx context.Context, cli client.Client, res *OpsResource, updated *opsv1alpha1.OpsRequest, resumeDequeued bool) (bool, error) {
	op := res.OpsRequest
	queue, err := opsutil.GetOpsRequestSliceFromCluster(res.Cluster)
	if err != nil {
		return false, err
	}
	index, _ := GetOpsRecorderFromSlice(queue, op.Name)
	if op.IsComplete() && index >= 0 {
		return true, DequeueOpsRequestInClusterAnnotation(ctx, cli, res)
	}
	// Remove stale requests, retaining only valid senders. Queue order picks
	// the first eligible sender when several requests arrive together.
	for key := range updated.Labels {
		if strings.HasPrefix(key, constant.PreemptRequestPrefix) {
			delete(updated.Labels, key)
		}
	}
	for i, record := range queue {
		policy := GetOpsManager().OpsMap[record.Type].preemption
		if record.InQueue || record.Name == op.Name || policy == nil || policy.target != op.Spec.Type ||
			(index >= 0 && !policy.candidate(queue, i, index)) {
			continue
		}
		by, err := res.preemptionPeer(ctx, cli, record.Name)
		if err != nil {
			return false, err
		}
		if by == nil || preemptorIndex(queue, by) != i || !policy.matches(res.Cluster, by, op) {
			continue
		}
		key := constant.PreemptRequestPrefix + string(by.UID)
		if op.Labels[key] != string(op.UID) {
			continue
		}
		if op.IsComplete() {
			// The ACK only wakes the sender. Its next pass checks the actual exit.
			ack := constant.PreemptAckPrefix + string(op.UID)
			if by.Annotations[ack] != string(op.Status.Phase) {
				reply := by.DeepCopy()
				if reply.Annotations == nil {
					reply.Annotations = make(map[string]string)
				}
				reply.Annotations[ack] = string(op.Status.Phase)
				if err := patchPreemption(ctx, cli, by, reply); err != nil && !apierrors.IsNotFound(err) {
					return true, err
				}
			}
			continue
		}
		if index < 0 && !resumeDequeued {
			// Retry interrupted validation or natural completion first.
			updated.Labels[key] = string(op.UID)
			continue
		}
		return true, abortForPreemption(ctx, cli, res, by.Name)
	}
	return false, nil
}

// The generic terminal helper dequeues first. Commit our own result first
// so that a conflict cannot release the requester prematurely.
func abortForPreemption(ctx context.Context, cli client.Client, res *OpsResource, by string) error {
	op := res.OpsRequest
	updated := op.DeepCopy()
	condition := opsv1alpha1.NewAbortedCondition(fmt.Sprintf("Preempted by OpsRequest %q", by))
	updated.Status.Phase = opsv1alpha1.OpsAbortedPhase
	updated.Status.CompletionTimestamp = metav1.Now()
	updated.SetStatusCondition(*condition)
	if err := cli.Status().Patch(ctx, updated, client.MergeFromWithOptions(op, client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	if res.Recorder != nil {
		res.Recorder.Event(updated, corev1.EventTypeNormal, condition.Type, condition.Message)
	}
	return nil
}
