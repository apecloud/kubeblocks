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
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
)

const opsRequestQueueLimitSize = 20

var ErrInvalidQueue = errors.New("invalid OpsRequest queue")

func RemoveFromQueue(ctx context.Context, cli client.Client, cluster *appsv1.Cluster, name string) error {
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil {
		return fmt.Errorf("%w: %w", ErrInvalidQueue, err)
	}
	index, _ := GetOpsRecorderFromSlice(queue, name)
	if index == -1 {
		return nil
	}
	return opsutil.UpdateClusterOpsAnnotations(ctx, cli, cluster, slices.Delete(queue, index, index+1))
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

	deps, err := forAdmission.pendingDependencies(ctx, cli, res, queue)
	if err != nil {
		return nil, err
	}
	orderQueue(queue, deps)
	index, current := GetOpsRecorderFromSlice(queue, op.Name)
	switch {
	case deps[op.Name].blocked || deps[op.Name].waitsForSlot:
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
