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
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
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

type preemptionTarget struct {
	Name string    `json:"name"`
	UID  types.UID `json:"uid"`
}

// Keep the identities across the gap between dequeue and acknowledgement.
type preemptionWait struct {
	ClusterUID types.UID          `json:"clusterUID"`
	SelfUID    types.UID          `json:"selfUID"`
	Targets    []preemptionTarget `json:"targets"`
}

// The sender UID is part of the annotation key. Only acknowledgements carry a phase.
type preemptionMessage struct {
	Name       string               `json:"name"`
	TargetUID  types.UID            `json:"targetUID"`
	ClusterUID types.UID            `json:"clusterUID"`
	Phase      opsv1alpha1.OpsPhase `json:"phase,omitempty"`
}

func readWait(cluster *appsv1.Cluster, op *opsv1alpha1.OpsRequest) []preemptionTarget {
	var wait preemptionWait
	if json.Unmarshal([]byte(op.Annotations[constant.PreemptWaitAnnotationKey]), &wait) != nil ||
		wait.SelfUID != op.UID || wait.ClusterUID != cluster.UID {
		return nil
	}
	return wait.Targets
}

func preemptionJSON[T preemptionMessage | preemptionWait](v T) string {
	// All fields in the two wire types are strings or lists of string pairs.
	data, _ := json.Marshal(v)
	return string(data)
}

func patchPreemption(ctx context.Context, cli client.Client, old, updated *opsv1alpha1.OpsRequest) error {
	if maps.Equal(old.Annotations, updated.Annotations) {
		return nil
	}
	return cli.Patch(ctx, updated, client.MergeFromWithOptions(old, client.MergeFromWithOptimisticLock{}))
}

func setPreemptionAnnotation(op *opsv1alpha1.OpsRequest, key, value string) {
	if op.Annotations == nil {
		op.Annotations = make(map[string]string)
	}
	op.Annotations[key] = value
}

// A cache miss cannot prove deletion, and a stale wait cannot authorize an abort.
func (r *OpsResource) preemptionPeer(ctx context.Context, cli client.Client, name string) (*opsv1alpha1.OpsRequest, error) {
	reader := r.PreemptionReader
	if reader == nil {
		reader = cli
	}
	peer := &opsv1alpha1.OpsRequest{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: r.OpsRequest.Namespace, Name: name}, peer); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	if peer.Spec.GetClusterName() != r.Cluster.Name {
		return nil, nil
	}
	for _, owner := range peer.OwnerReferences {
		if owner.Kind == appsv1.ClusterKind && owner.UID != r.Cluster.UID {
			return nil, nil
		}
	}
	return peer, nil
}

// UsesCooperativePreemption reports whether the handler participates in
// the request/ack protocol before publishing its action.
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

// Returning NeedWaiting stops Do from advancing the requester to Running.
func waitForPreemption(ctx context.Context, cli client.Client, res *OpsResource) error {
	by := res.OpsRequest
	policy := GetOpsManager().OpsMap[by.Spec.Type].preemption
	queue, sender, err := preemptionQueue(res)
	if err != nil {
		return err
	}
	if sender < 0 {
		return waitForRestartRecovery(ctx, cli, res, queue)
	}
	updated := by.DeepCopy()
	var firstErr error
	targets := readWait(res.Cluster, by)
	if len(targets) == 0 {
		for i, record := range queue {
			if !policy.candidate(queue, sender, i) {
				continue
			}
			target, err := res.preemptionPeer(ctx, cli, record.Name)
			if err != nil {
				return err
			}
			// Another requester may have triggered Aborted while the
			// receiver is still cleaning up its queue entry.
			if target != nil && target.Spec.Type == policy.target &&
				(!target.IsComplete() || target.Status.Phase == opsv1alpha1.OpsAbortedPhase) && policy.matches(res.Cluster, by, target) {
				targets = append(targets, preemptionTarget{target.Name, target.UID})
			}
		}
		if len(targets) == 0 && by.Annotations[constant.PreemptWaitAnnotationKey] == "" {
			return nil
		}
	} else {
		pending := make([]preemptionTarget, 0, len(targets))
		for _, target := range targets {
			done, err := reconcilePreemptionTarget(ctx, cli, res, policy, queue, sender, target)
			// A blocked notification must not prevent other targets from
			// acknowledging their exit or leave their ACKs unconsumed.
			if err != nil && firstErr == nil {
				firstErr = err
			}
			if done {
				delete(updated.Annotations, constant.PreemptAckPrefix+string(target.UID))
			} else {
				pending = append(pending, target)
			}
		}
		targets = pending
	}

	if len(targets) == 0 {
		delete(updated.Annotations, constant.PreemptWaitAnnotationKey)
	} else {
		setPreemptionAnnotation(updated, constant.PreemptWaitAnnotationKey, preemptionJSON(preemptionWait{res.Cluster.UID, by.UID, targets}))
	}
	if err := patchPreemption(ctx, cli, by, updated); err != nil {
		return err
	}
	if firstErr != nil {
		return firstErr
	}
	// Also rescan on the next pass after consuming the last ack.
	return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for preemption of %v", targets)
}

// A dequeued Restart can retry its idempotent action, but cannot issue
// requests or require an ACK from a peer that no longer sees it in the queue.
func waitForRestartRecovery(ctx context.Context, cli client.Client, res *OpsResource, queue []opsv1alpha1.OpsRecorder) error {
	// Validation passed. Honor a live request before replaying the action.
	if handled, err := reconcilePreemption(ctx, cli, res, true); err != nil {
		return err
	} else if handled {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "reconciling preemption of %s", res.OpsRequest.Name)
	}
	for _, component := range res.OpsRequest.Spec.RestartList {
		spec := getComponentSpecOrShardingTemplate(res.Cluster, component.ComponentName)
		if spec != nil && spec.Stop != nil && *spec.Stop {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for stopped component %s", component.ComponentName)
		}
	}
	// An earlier target may itself have dequeued before committing status.
	for _, ref := range readWait(res.Cluster, res.OpsRequest) {
		if i, _ := GetOpsRecorderFromSlice(queue, ref.Name); i >= 0 {
			continue
		}
		target, err := res.preemptionPeer(ctx, cli, ref.Name)
		if err != nil {
			return err
		}
		if target != nil && target.UID == ref.UID && !target.IsComplete() {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for previous restart %s", ref.Name)
		}
	}
	for _, entry := range queue {
		if entry.InQueue || entry.QueueBySelf {
			continue
		}
		peer, err := res.preemptionPeer(ctx, cli, entry.Name)
		if err != nil {
			return err
		}
		if peer == nil || peer.IsComplete() {
			continue
		}
		// Pending requests can hold the lock while waiting for this
		// Restart, directly or through another queued dependency.
		if peer.Status.Phase == opsv1alpha1.OpsPendingPhase {
			waiting, err := waitsForRecoveringRestart(ctx, cli, res, queue, peer)
			if err != nil {
				return err
			}
			if waiting {
				continue
			}
		}
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for active operation %s", entry.Name)
	}
	return nil
}

// A Pending lock holder may depend on a dequeued Restart which is itself
// waiting for us through one or more persisted handoffs. Follow only those
// handoffs, never the dependencies of unrelated operations.
func waitsForRecoveringRestart(ctx context.Context, cli client.Client, res *OpsResource, queue []opsv1alpha1.OpsRecorder, peer *opsv1alpha1.OpsRequest) (bool, error) {
	deps := peer.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey]
	if deps == "" {
		return false, nil
	}
	if anyDependentOpsInQueue(queue, peer) {
		return true, nil
	}
	var pending []preemptionTarget
	for _, name := range strings.Split(deps, ",") {
		if name == res.OpsRequest.Name {
			return true, nil
		}
		if name != "" {
			pending = append(pending, preemptionTarget{Name: name})
		}
	}
	seen := make(map[types.UID]bool)
	for len(pending) > 0 {
		ref := pending[0]
		pending = pending[1:]
		if seen[ref.UID] {
			continue
		}
		if i, _ := GetOpsRecorderFromSlice(queue, ref.Name); i >= 0 {
			continue
		}
		op, err := res.preemptionPeer(ctx, cli, ref.Name)
		if err != nil {
			return false, err
		}
		if op == nil || op.Spec.Type != opsv1alpha1.RestartType || op.Status.Phase != opsv1alpha1.OpsCreatingPhase ||
			!op.DeletionTimestamp.IsZero() || (ref.UID != "" && ref.UID != op.UID) {
			continue
		}
		seen[op.UID] = true
		for _, target := range readWait(res.Cluster, op) {
			if target.UID == "" {
				continue
			}
			if target.Name == res.OpsRequest.Name && target.UID == res.OpsRequest.UID {
				return true, nil
			}
			pending = append(pending, target)
		}
	}
	return false, nil
}

// Check the same update the sender will make before its action, without
// disabling HA while it waits for a peer to leave the queue.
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

func reconcilePreemptionTarget(ctx context.Context, cli client.Client, res *OpsResource, policy *preemptionPolicy,
	queue []opsv1alpha1.OpsRecorder, sender int, ref preemptionTarget) (bool, error) {
	by := res.OpsRequest
	index, _ := GetOpsRecorderFromSlice(queue, ref.Name)
	target, err := res.preemptionPeer(ctx, cli, ref.Name)
	if err != nil {
		return false, err
	}
	if target == nil {
		// A delete can release the wait only once its queue entry is gone.
		return index < 0, nil
	}
	if target.UID != ref.UID {
		// Never use an old ack for a replacement. Rescan the new candidate.
		return true, nil
	}
	if target.Spec.Type != policy.target || !policy.matches(res.Cluster, by, target) ||
		(index >= 0 && !policy.candidate(queue, sender, index)) {
		return true, nil
	}
	ack := by.Annotations[constant.PreemptAckPrefix+string(target.UID)]
	if target.IsComplete() && ack == preemptionJSON(preemptionMessage{target.Name, by.UID, res.Cluster.UID, target.Status.Phase}) {
		return index < 0, nil
	}
	key := constant.PreemptRequestPrefix + string(by.UID)
	msg := preemptionJSON(preemptionMessage{Name: by.Name, TargetUID: target.UID, ClusterUID: res.Cluster.UID})
	if target.Annotations[key] == msg {
		return false, nil
	}
	// Terminal peers still need to acknowledge their exit even if HA is unavailable.
	if !target.IsComplete() {
		if err := checkPreemptionHA(ctx, cli, by); err != nil {
			return false, err
		}
	}
	updated := target.DeepCopy()
	setPreemptionAnnotation(updated, key, msg)
	if err := patchPreemption(ctx, cli, target, updated); err != nil && !apierrors.IsNotFound(err) {
		return false, err
	}
	return false, nil
}

// ReconcilePreemption handles inbound requests before normal phase dispatch.
// A request remains on the receiver until its terminal state and dequeue are
// durable and it has notified every live requester.
func ReconcilePreemption(ctx context.Context, cli client.Client, res *OpsResource) (bool, error) {
	return reconcilePreemption(ctx, cli, res, false)
}

func reconcilePreemption(ctx context.Context, cli client.Client, res *OpsResource, resumeDequeued bool) (bool, error) {
	op := res.OpsRequest
	var requests []string
	var cleanup []string
	for k := range op.Annotations {
		if strings.HasPrefix(k, constant.PreemptRequestPrefix) {
			requests = append(requests, k)
		}
		if op.Status.Phase != opsv1alpha1.OpsCreatingPhase &&
			(k == constant.PreemptWaitAnnotationKey || strings.HasPrefix(k, constant.PreemptAckPrefix)) {
			cleanup = append(cleanup, k)
		}
	}
	// Cluster events can arrive before the informer's own wait or terminal
	// update. A stale Creating could issue an action after a target dequeued,
	// and a stale Running could repeat natural completion. Check before either
	// side effect, not just at the subsequent status write.
	if res.PreemptionReader != nil && (len(requests) > 0 ||
		(op.Status.Phase == opsv1alpha1.OpsCreatingPhase && res.UsesCooperativePreemption())) {
		current := &opsv1alpha1.OpsRequest{}
		if err := res.PreemptionReader.Get(ctx, client.ObjectKeyFromObject(op), current); err != nil {
			return true, client.IgnoreNotFound(err)
		}
		if current.UID != op.UID || current.ResourceVersion != op.ResourceVersion {
			return true, nil
		}
	}
	if len(requests) == 0 && len(cleanup) == 0 {
		return false, nil
	}
	queue, err := opsutil.GetOpsRequestSliceFromCluster(res.Cluster)
	if err != nil {
		return false, err
	}
	index, _ := GetOpsRecorderFromSlice(queue, op.Name)
	updated := op.DeepCopy()
	for _, key := range cleanup {
		delete(updated.Annotations, key)
	}
	var winner *opsv1alpha1.OpsRequest
	first := len(queue)
	for _, key := range requests {
		by, err := preemptionSender(ctx, cli, res, queue, key)
		if err != nil {
			return false, err
		}
		sender := -1
		if by != nil {
			sender = preemptorIndex(queue, by)
		}
		if sender < 0 {
			delete(updated.Annotations, key)
			continue
		}
		if op.IsComplete() {
			if index >= 0 {
				return true, DequeueOpsRequestInClusterAnnotation(ctx, cli, res)
			}
			reply := by.DeepCopy()
			setPreemptionAnnotation(reply, constant.PreemptAckPrefix+string(op.UID),
				preemptionJSON(preemptionMessage{op.Name, by.UID, res.Cluster.UID, op.Status.Phase}))
			if err := patchPreemption(ctx, cli, by, reply); err != nil && !apierrors.IsNotFound(err) {
				return false, err
			}
			delete(updated.Annotations, key)
			continue
		}
		// Give an interrupted validation failure or natural completion
		// a chance to finish before honoring a late request.
		if index < 0 && !resumeDequeued {
			continue
		}
		policy := GetOpsManager().OpsMap[by.Spec.Type].preemption
		if index >= 0 && !policy.candidate(queue, sender, index) {
			delete(updated.Annotations, key)
			continue
		}
		if sender < first {
			// HA may have changed since notification. Drop only this request
			// so the sender's persisted wait can trigger a fresh notification.
			if err := checkPreemptionHA(ctx, cli, by); err != nil {
				delete(updated.Annotations, key)
				continue
			}
			first, winner = sender, by
		}
	}
	if winner != nil {
		return true, abortForPreemption(ctx, cli, res, winner.Name)
	}
	if !maps.Equal(updated.Annotations, op.Annotations) {
		return true, patchPreemption(ctx, cli, op, updated)
	}
	return false, nil
}

func preemptionSender(ctx context.Context, cli client.Client, res *OpsResource, queue []opsv1alpha1.OpsRecorder, key string) (*opsv1alpha1.OpsRequest, error) {
	op := res.OpsRequest
	var msg preemptionMessage
	if json.Unmarshal([]byte(op.Annotations[key]), &msg) != nil || msg.TargetUID != op.UID ||
		msg.ClusterUID != res.Cluster.UID || msg.Name == "" || msg.Name == op.Name || msg.Phase != "" {
		return nil, nil
	}
	if i, record := GetOpsRecorderFromSlice(queue, msg.Name); i < 0 || record.InQueue {
		return nil, nil
	}
	by, err := res.preemptionPeer(ctx, cli, msg.Name)
	if err != nil || by == nil {
		return nil, err
	}
	policy := GetOpsManager().OpsMap[by.Spec.Type].preemption
	if key != constant.PreemptRequestPrefix+string(by.UID) || policy == nil || policy.target != op.Spec.Type ||
		!slices.Contains(readWait(res.Cluster, by), preemptionTarget{op.Name, op.UID}) ||
		!policy.matches(res.Cluster, by, op) {
		return nil, nil
	}
	return by, nil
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
