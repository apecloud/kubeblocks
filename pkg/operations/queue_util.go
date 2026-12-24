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

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
)

const opsRequestQueueLimitSize = 20

// DequeueOpsRequestInClusterAnnotation when OpsRequest.status.phase is Succeeded or Failed
// we should remove the OpsRequest Annotation of cluster, then unlock cluster
func DequeueOpsRequestInClusterAnnotation(ctx context.Context, cli client.Client, opsRes *OpsResource) error {
	var (
		opsRequestSlice []opsv1alpha1.OpsRecorder
		err             error
	)
	if opsRequestSlice, err = opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster); err != nil {
		return err
	}
	index, _ := GetOpsRecorderFromSlice(opsRequestSlice, opsRes.OpsRequest.Name)
	if index == -1 {
		return nil
	}
	if opsRes.OpsRequest.Status.Phase == opsv1alpha1.OpsFailedPhase && index == 0 {
		var newOpsRequestSlice []opsv1alpha1.OpsRecorder
		// 1. update all pending opsRequest phase to Cancelled if the head opsRequest is Failed.
		for i := 1; i < len(opsRequestSlice); i++ {
			if !opsRequestSlice[i].InQueue {
				// ignore the running opsRequests.
				newOpsRequestSlice = append(newOpsRequestSlice, opsRequestSlice[i])
				continue
			}
			ops := &opsv1alpha1.OpsRequest{}
			if err = cli.Get(ctx, client.ObjectKey{Name: opsRequestSlice[i].Name, Namespace: opsRes.OpsRequest.Namespace}, ops); err != nil {
				if apierrors.IsNotFound(err) {
					continue
				}
				return err
			}
			patch := client.MergeFrom(ops.DeepCopy())
			ops.Status.Phase = opsv1alpha1.OpsCancelledPhase
			ops.Status.CompletionTimestamp = metav1.Time{Time: time.Now()}
			ops.SetStatusCondition(metav1.Condition{
				Type:    opsv1alpha1.ConditionTypeCancelled,
				Reason:  opsv1alpha1.ReasonOpsCancelByController,
				Status:  metav1.ConditionTrue,
				Message: fmt.Sprintf(`Cancelled by controller due to the failure of previous OpsRequest "%s"`, opsRes.OpsRequest.Name),
			})
			if err = cli.Status().Patch(ctx, ops, patch); err != nil && apierrors.IsNotFound(err) {
				return err
			}
		}
		// 2. cleanup opsRequest queue
		opsRequestSlice = newOpsRequestSlice
	} else {
		// delete the opsRequest in Cluster.annotations
		opsRequestSlice = slices.Delete(opsRequestSlice, index, index+1)
	}
	return opsutil.UpdateClusterOpsAnnotations(ctx, cli, opsRes.Cluster, opsRequestSlice)
}

// Only the Pending request being reconciled may acquire or return its slot.
// Reordering moves complete records, including any grants still held by others.
func enqueueOpsRequestToClusterAnnotation(ctx context.Context, cli client.Client, res *OpsResource, behaviour OpsBehaviour) (*opsv1alpha1.OpsRecorder, error) {
	op := res.OpsRequest
	if !op.DeletionTimestamp.IsZero() {
		return nil, nil
	}
	queue, err := opsutil.GetOpsRequestSliceFromCluster(res.Cluster)
	if err != nil {
		return nil, err
	}
	before := slices.Clone(queue)
	index, _ := GetOpsRecorderFromSlice(queue, op.Name)
	if index < 0 {
		if len(queue) >= opsRequestQueueLimitSize {
			return nil, intctrlutil.NewFatalError(fmt.Sprintf("The opsRequest queue is limited to a size of %d", opsRequestQueueLimitSize))
		}
		queue = append(queue, opsv1alpha1.OpsRecorder{
			Name: op.Name, Type: op.Spec.Type, QueueBySelf: behaviour.QueueBySelf, InQueue: true,
		})
	}

	deps, err := pendingDependencies(ctx, cli, res, queue)
	if err != nil {
		return nil, err
	}
	orderQueue(queue, deps)
	index, current := GetOpsRecorderFromSlice(queue, op.Name)
	switch {
	case deps[op.Name].blocked || len(deps[op.Name].before) != 0:
		// A prerequisite may have joined the queue after we acquired the slot.
		current.InQueue = true
	case current.InQueue:
		current.InQueue = !canAcquire(queue, index, op.Force() && !op.Spec.EnqueueOnForce)
	}
	queue[index] = current
	if !slices.Equal(queue, before) {
		if err := opsutil.UpdateClusterOpsAnnotations(ctx, cli, res.Cluster, queue); err != nil {
			return nil, err
		}
	}
	return &current, nil
}

func canAcquire(queue []opsv1alpha1.OpsRecorder, index int, force bool) bool {
	current := queue[index]
	for i, other := range queue {
		// Grants are binding even when a dependency edit moved the holder
		// behind us. Among waiters, only earlier conflicting requests win.
		if i == index || (i > index && other.InQueue) {
			continue
		}
		if stopConflict(current.Type, other.Type) {
			return false
		}
		if !force && (current.Type == other.Type || (!current.QueueBySelf && !other.QueueBySelf)) {
			return false
		}
	}
	return true
}

func stopConflict(a, b opsv1alpha1.OpsType) bool {
	if b == opsv1alpha1.StopType {
		a, b = b, a
	}
	return a == opsv1alpha1.StopType && GetOpsManager().OpsMap[b].QueueWithStop
}
