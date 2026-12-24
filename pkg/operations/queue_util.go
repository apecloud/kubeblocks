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
	"strings"

	"sigs.k8s.io/controller-runtime/pkg/client"

	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
)

const opsRequestQueueLimitSize = 20

// DequeueOpsRequestInClusterAnnotation removes only the current request.
// Waiting requests evaluate their own explicit dependencies before starting.
func DequeueOpsRequestInClusterAnnotation(ctx context.Context, cli client.Client, opsRes *OpsResource) error {
	queue, err := opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster)
	if err != nil {
		return err
	}
	index, _ := GetOpsRecorderFromSlice(queue, opsRes.OpsRequest.Name)
	if index == -1 {
		return nil
	}
	return opsutil.UpdateClusterOpsAnnotations(ctx, cli, opsRes.Cluster, slices.Delete(queue, index, index+1))
}

// enqueueOpsRequestToClusterAnnotation adds the OpsRequest Annotation to Cluster.metadata.Annotations to acquire the lock.
func enqueueOpsRequestToClusterAnnotation(ctx context.Context, cli client.Client, opsRes *OpsResource, opsBehaviour OpsBehaviour) (*opsv1alpha1.OpsRecorder, error) {
	var (
		opsRequestSlice []opsv1alpha1.OpsRecorder
		err             error
	)
	if !opsBehaviour.QueueByCluster && !opsBehaviour.QueueBySelf {
		return nil, nil
	}
	// if the running opsRequest is deleted, do not enqueue the opsRequest to cluster annotation.
	if !opsRes.OpsRequest.DeletionTimestamp.IsZero() {
		return nil, nil
	}
	if opsRequestSlice, err = opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster); err != nil {
		return nil, err
	}

	index, opsRecorder := GetOpsRecorderFromSlice(opsRequestSlice, opsRes.OpsRequest.Name)
	currentIndex := index
	if currentIndex == -1 {
		currentIndex = len(opsRequestSlice)
	}
	inQueue := func() bool {
		if hasStopQueueConflict(opsRequestSlice, currentIndex, opsRes.OpsRequest.Spec.Type, opsBehaviour.QueueWithStop) {
			return true
		}
		if opsRes.OpsRequest.Force() && !opsRes.OpsRequest.Spec.EnqueueOnForce {
			return false
		}
		return existOtherRunningOps(opsRequestSlice, opsRes.OpsRequest, opsBehaviour)
	}

	switch index {
	case -1:
		// if not exists but reach the queue limit size, throw an error
		if len(opsRequestSlice) >= opsRequestQueueLimitSize {
			return nil, intctrlutil.NewFatalError(fmt.Sprintf("The opsRequest queue is limited to a size of %d", opsRequestQueueLimitSize))
		}
		// if not exists, enqueue
		if opsRequestSlice == nil {
			opsRequestSlice = make([]opsv1alpha1.OpsRecorder, 0)
		}
		opsRecorder = opsv1alpha1.OpsRecorder{
			Name:        opsRes.OpsRequest.Name,
			Type:        opsRes.OpsRequest.Spec.Type,
			QueueBySelf: opsBehaviour.QueueBySelf,
			// check if the opsRequest should be in the queue.
			InQueue: inQueue(),
		}
		opsRequestSlice = append(opsRequestSlice, opsRecorder)
	default:
		var doSwap bool
		opsRequestSlice, doSwap = swapOpsWithDependentBefore(opsRequestSlice, index, opsRes)
		// check if dependent ops are after current ops in the slice, if so swap positions and update the queue in the cluster annotation.
		if doSwap {
			// the opsRequest has been moved behind its dependent opsRequests and put back into the queue by
			// swapOpsWithDependentBefore, so it can not be handled now.
			_, opsRecorder = GetOpsRecorderFromSlice(opsRequestSlice, opsRes.OpsRequest.Name)
			return &opsRecorder, opsutil.UpdateClusterOpsAnnotations(ctx, cli, opsRes.Cluster, opsRequestSlice)
		}
		if !opsRecorder.InQueue {
			// the opsRequest is already running.
			return &opsRecorder, nil
		}
		if hasStopQueueConflict(opsRequestSlice, index, opsRes.OpsRequest.Spec.Type, opsBehaviour.QueueWithStop) {
			return &opsRecorder, nil
		}
		if !opsRes.OpsRequest.Spec.Force && existOtherRunningOps(opsRequestSlice, opsRes.OpsRequest, opsBehaviour) {
			// if exists other running opsRequest, return.
			return &opsRecorder, nil
		}
		// mark to handle the next opsRequest
		opsRequestSlice[index].InQueue = false
	}
	return &opsRecorder, opsutil.UpdateClusterOpsAnnotations(ctx, cli, opsRes.Cluster, opsRequestSlice)
}

func hasStopQueueConflict(queue []opsv1alpha1.OpsRecorder, index int, opsType opsv1alpha1.OpsType, queueWithStop bool) bool {
	if opsType != opsv1alpha1.StopType && !queueWithStop {
		return false
	}
	for i := 0; i < index; i++ {
		if opsType == opsv1alpha1.StopType {
			if behaviour, ok := GetOpsManager().OpsMap[queue[i].Type]; ok && behaviour.QueueWithStop {
				return true
			}
			continue
		}
		if queue[i].Type == opsv1alpha1.StopType {
			return true
		}
	}
	return false
}

func swapOpsWithDependentBefore(opsRequestSlice []opsv1alpha1.OpsRecorder, currentIndex int, opsRes *OpsResource) ([]opsv1alpha1.OpsRecorder, bool) {
	dependentOpsStr := opsRes.OpsRequest.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey]
	if dependentOpsStr == "" {
		return opsRequestSlice, false
	}
	dependentSet := make(map[string]struct{})
	for _, name := range strings.Split(dependentOpsStr, ",") {
		dependentSet[name] = struct{}{}
	}
	var doSwap bool
	for i := currentIndex + 1; i < len(opsRequestSlice); i++ {
		if _, ok := dependentSet[opsRequestSlice[i].Name]; ok {
			opsRequestSlice[currentIndex], opsRequestSlice[i] = opsRequestSlice[i], opsRequestSlice[currentIndex]
			currentIndex = i
			doSwap = true
		}
	}
	if doSwap {
		// the opsRequest has been moved behind its dependent opsRequests, and the opsRequests before it
		// are waiting for the queue lock. It must be put back into the queue (InQueue=true) instead of
		// keeping holding the queue lock, otherwise the opsRequests before it can never be handled
		// while it is waiting for them to succeed, which deadlocks the queue.
		opsRequestSlice[currentIndex].InQueue = true
	}
	return opsRequestSlice, doSwap
}

// existOtherRunningOps checks if exists other running opsRequest.
func existOtherRunningOps(opsRecorderSlice []opsv1alpha1.OpsRecorder, opsRequest *opsv1alpha1.OpsRequest, opsBehaviour OpsBehaviour) bool {
	// the dependent opsRequests of the current one are still in the queue, so it can not acquire
	// the queue lock now, otherwise it holds the lock while waiting for the opsRequests in front
	// of it, and the queue is deadlocked.
	if anyDependentOpsInQueue(opsRecorderSlice, opsRequest) {
		return true
	}
	for i := range opsRecorderSlice {
		if opsBehaviour.QueueByCluster && opsRecorderSlice[i].QueueBySelf {
			continue
		}
		if opsBehaviour.QueueBySelf && opsRecorderSlice[i].Type != opsRequest.Spec.Type {
			continue
		}
		if !opsRecorderSlice[i].InQueue {
			return true
		}
	}
	return false
}

// anyDependentOpsInQueue checks whether any dependent opsRequest of the current one is still in the
// queue. An opsRequest is removed from the queue once it is completed, so an opsRequest in the queue
// means it has not succeeded yet.
func anyDependentOpsInQueue(opsRecorderSlice []opsv1alpha1.OpsRecorder, opsRequest *opsv1alpha1.OpsRequest) bool {
	dependentOpsStr := opsRequest.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey]
	if dependentOpsStr == "" {
		return false
	}
	dependentOps := strings.Split(dependentOpsStr, ",")
	for i := range opsRecorderSlice {
		if slices.Contains(dependentOps, opsRecorderSlice[i].Name) {
			return true
		}
	}
	return false
}
