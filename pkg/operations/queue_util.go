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
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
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
		index = len(queue)
		queue = append(queue, opsv1alpha1.OpsRecorder{
			Name: op.Name, Type: op.Spec.Type, QueueBySelf: behaviour.QueueBySelf, InQueue: true,
		})
	}

	deps, err := forAdmission.pendingDependencies(ctx, cli, res, queue)
	if err != nil {
		return nil, err
	}
	node := deps[op.Name]
	original := index
	if !node.blocked && len(node.before) > 0 {
		index = swapWithDirectPrerequisites(queue, index, SuccessfulOpsDependencies(op), node.before)
	}
	current := queue[index]
	current.InQueue = index != original || node.blocked || !canHoldSlot(queue, index, deps)
	queue[index] = current
	if !slices.Equal(queue, before) {
		if err := opsutil.UpdateClusterOpsAnnotations(ctx, cli, res.Cluster, queue); err != nil {
			return nil, err
		}
	}
	return &current, nil
}

// Handlers use position to select preemption targets. Preserve the existing
// direct swaps on retry, but never move records for indirect dependencies.
func swapWithDirectPrerequisites(queue []opsv1alpha1.OpsRecorder, index int, direct []string, unfinished sets.Set[string]) int {
	for i := index + 1; i < len(queue); i++ {
		if unfinished.Has(queue[i].Name) && slices.Contains(direct, queue[i].Name) {
			queue[index], queue[i] = queue[i], queue[index]
			index = i
		}
	}
	return index
}

// Holding a slot is safe if no unfinished prerequisite needs it, even
// indirectly through another holder or the Stop/VolumeExpansion order.
func canHoldSlot(queue []opsv1alpha1.OpsRecorder, index int, deps map[string]*queueDependencies) bool {
	current := queue[index]
	node := deps[current.Name]
	if current.InQueue && !node.force && len(node.before) != 0 {
		return false
	}
	order := stopQueueOrder(queue, deps)
	if current.InQueue && len(slotBlockers(queue, order, current, node.force)) > 0 {
		return false
	}
	if len(node.before) == 0 {
		return true
	}

	// Check the same grant on acquisition and retry. Follow only Pending
	// requests, since started operations no longer need admission.
	if current.InQueue {
		queue = slices.Clone(queue)
		queue[index].InQueue = false
	}
	seen := sets.New[string]()
	work := node.before.UnsortedList()
	for len(work) > 0 {
		name := work[0]
		work = work[1:]
		if name == current.Name {
			return false
		}
		if seen.Has(name) || !deps[name].pending {
			continue
		}
		seen.Insert(name)
		work = append(work, deps[name].before.UnsortedList()...)
		if _, record := GetOpsRecorderFromSlice(queue, name); record.InQueue {
			work = append(work, slotBlockers(queue, order, record, deps[name].force)...)
		}
	}
	return true
}

func slotBlockers(queue, order []opsv1alpha1.OpsRecorder, waiter opsv1alpha1.OpsRecorder, force bool) []string {
	var blockers []string
	for _, other := range queue {
		if other.InQueue {
			continue
		}
		sameScope := waiter.Type == other.Type || (!waiter.QueueBySelf && !other.QueueBySelf)
		if stopConflict(waiter.Type, other.Type) || (!force && sameScope) {
			blockers = append(blockers, other.Name)
		}
	}
	for _, other := range order {
		if other.Name == waiter.Name {
			break
		}
		if stopConflict(waiter.Type, other.Type) {
			blockers = append(blockers, other.Name)
		}
	}
	return blockers
}

func inStopQueue(kind opsv1alpha1.OpsType) bool {
	return kind == opsv1alpha1.StopType || GetOpsManager().OpsMap[kind].QueueWithStop
}

func stopConflict(a, b opsv1alpha1.OpsType) bool {
	if b == opsv1alpha1.StopType {
		a, b = b, a
	}
	return a == opsv1alpha1.StopType && GetOpsManager().OpsMap[b].QueueWithStop
}

// SuccessfulOpsDependencies returns the names declared by the request in its namespace.
func SuccessfulOpsDependencies(op *opsv1alpha1.OpsRequest) []string {
	if names := op.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey]; names != "" {
		return strings.Split(names, ",")
	}
	return nil
}

type dependencyPurpose int

const (
	forAdmission dependencyPurpose = iota
	forPreemption
)

// Admission stops at the first decisive result in declaration order. For
// preemption, a failed or missing sibling does not erase a declared successor.
// That successor must evaluate the failure itself when admitted.
func (purpose dependencyPurpose) readPrerequisites(ctx context.Context, reader client.Reader, op *opsv1alpha1.OpsRequest) ([]*opsv1alpha1.OpsRequest, *opsv1alpha1.OpsRequest, error) {
	var unfinished []*opsv1alpha1.OpsRequest
	seen := sets.New[string]()
	for _, name := range SuccessfulOpsDependencies(op) {
		if seen.Has(name) {
			continue
		}
		seen.Insert(name)
		dep := &opsv1alpha1.OpsRequest{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: op.Namespace, Name: name}, dep); err != nil {
			if purpose == forPreemption && apierrors.IsNotFound(err) {
				continue
			}
			return nil, nil, err
		}
		if dep.Status.Phase == opsv1alpha1.OpsSucceedPhase || (purpose == forPreemption && dep.IsComplete()) {
			continue
		}
		if dep.IsComplete() {
			return nil, dep, nil
		}
		unfinished = append(unfinished, dep)
	}
	return unfinished, nil, nil
}

type queueDependencies struct {
	before  sets.Set[string] // unfinished prerequisites in this Cluster's queue
	blocked bool             // in a cycle or waiting for one
	pending bool
	force   bool
}

// A started operation still precedes its waiters, but no longer waits on
// its own prerequisites. Follow Pending operations even outside the queue.
func (purpose dependencyPurpose) pendingDependencies(ctx context.Context, reader client.Reader, res *OpsResource, queue []opsv1alpha1.OpsRecorder) (map[string]*queueDependencies, error) {
	current := res.OpsRequest
	nodes := make(map[string]*queueDependencies)
	var path []string
	var visit func(*opsv1alpha1.OpsRequest) (*queueDependencies, error)
	visit = func(op *opsv1alpha1.OpsRequest) (*queueDependencies, error) {
		name := op.Name
		if node, seen := nodes[name]; seen {
			if node == nil {
				// A back edge to our root proves membership. A cycle farther
				// upstream only blocks us, and its members report it themselves.
				if name == current.Name && res.Recorder != nil {
					res.Recorder.Eventf(current, corev1.EventTypeWarning, "CircularDependency",
						"Circular dependency detected: %s -> %s", strings.Join(path, " -> "), name)
				}
				return &queueDependencies{blocked: true}, nil
			}
			return node, nil
		}
		node := &queueDependencies{}
		nodes[name] = node
		if op.Status.Phase != "" && op.Status.Phase != opsv1alpha1.OpsPendingPhase {
			return node, nil
		}
		node.pending = true
		node.force = op.Force() && !op.Spec.EnqueueOnForce
		// Only the owner applies cancellation or validation errors after admission.
		unfinished, _, err := purpose.readPrerequisites(ctx, reader, op)
		if err != nil {
			return node, client.IgnoreNotFound(err)
		}
		node.before = sets.New[string]()
		nodes[name] = nil // on the active path
		path = append(path, name)
		for _, dep := range unfinished {
			parent, err := visit(dep)
			if err != nil {
				return nil, err
			}
			node.blocked = node.blocked || parent.blocked
			if index, _ := GetOpsRecorderFromSlice(queue, dep.Name); index >= 0 {
				node.before.Insert(dep.Name)
			}
			for ancestor := range parent.before {
				node.before.Insert(ancestor)
			}
		}
		path = path[:len(path)-1]
		nodes[name] = node
		return node, nil
	}
	// Visit the owner first so even intersecting cycles report the owner's path.
	if _, err := visit(current); err != nil {
		return nil, err
	}
	// Additional wait edges come from grants and the Stop/VolumeExpansion
	// order. Ordinary unrelated waiters cannot block a prerequisite.
	checkHolders := len(nodes[current.Name].before) != 0
	for _, record := range queue {
		if purpose == forAdmission {
			checkOrder := inStopQueue(record.Type) && (checkHolders || inStopQueue(current.Spec.Type))
			if !checkOrder && (!checkHolders || record.InQueue) {
				continue
			}
		}
		if _, seen := nodes[record.Name]; seen {
			continue
		}
		op := &opsv1alpha1.OpsRequest{}
		if err := reader.Get(ctx, client.ObjectKey{Namespace: current.Namespace, Name: record.Name}, op); err != nil {
			if !apierrors.IsNotFound(err) {
				return nil, err
			}
			nodes[record.Name] = &queueDependencies{}
			continue
		}
		if _, err := visit(op); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

// Only Stop and QueueWithStop have a pairwise ordering constraint. Paths
// through other kinds count, but those kinds get no position.
func stopQueueOrder(queue []opsv1alpha1.OpsRecorder, deps map[string]*queueDependencies) []opsv1alpha1.OpsRecorder {
	var order []opsv1alpha1.OpsRecorder
	remaining := sets.New[string]()
	for _, record := range queue {
		if record.InQueue && inStopQueue(record.Type) && deps[record.Name] != nil && !deps[record.Name].blocked {
			remaining.Insert(record.Name)
		}
	}
	for len(remaining) > 0 {
		next := slices.IndexFunc(queue, func(record opsv1alpha1.OpsRecorder) bool {
			return remaining.Has(record.Name) && len(deps[record.Name].before.Intersection(remaining)) == 0
		})
		if next < 0 {
			break
		}
		order = append(order, queue[next])
		remaining.Delete(queue[next].Name)
	}
	return order
}
