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

// Keep the order used by Action for preemption. A Pending request can
// change only its own grant, and never holds one while waiting for success.
func admitOpsRequest(ctx context.Context, cli client.Client, res *OpsResource, behaviour OpsBehaviour) (bool, error) {
	op := res.OpsRequest
	if !op.DeletionTimestamp.IsZero() {
		return false, nil
	}
	var queue []opsv1alpha1.OpsRecorder
	index := -1
	added := false
	if behaviour.QueueByCluster || behaviour.QueueBySelf {
		var err error
		queue, err = opsutil.GetOpsRequestSliceFromCluster(res.Cluster)
		if err != nil {
			return false, err
		}
		index, _ = GetOpsRecorderFromSlice(queue, op.Name)
		if index < 0 {
			if len(queue) >= opsRequestQueueLimitSize {
				return false, intctrlutil.NewFatalError(fmt.Sprintf("The opsRequest queue is limited to a size of %d", opsRequestQueueLimitSize))
			}
			added = true
			index = len(queue)
			queue = append(queue, opsv1alpha1.OpsRecorder{
				Name: op.Name, Type: op.Spec.Type, QueueBySelf: behaviour.QueueBySelf, InQueue: true,
			})
		}
	}

	deps, err := forAdmission.pendingDependencies(ctx, cli, res, queue)
	if err != nil {
		return false, err
	}
	node := deps[op.Name]
	blocked := node.blocked
	if index >= 0 {
		if queue[index].InQueue && !blocked {
			blocked, err = queueBlocked(ctx, cli, op, queue, index, deps)
			if err != nil {
				return false, err
			}
		}
		wait := blocked || len(node.unfinished) > 0
		if added || queue[index].InQueue != wait {
			queue[index].InQueue = wait
			if err := opsutil.UpdateClusterOpsAnnotations(ctx, cli, res.Cluster, queue); err != nil {
				return false, err
			}
		}
	}
	if blocked {
		return false, nil
	}
	return node.checkPrerequisites(ctx, cli, res)
}

func queueBlocked(ctx context.Context, reader client.Reader, op *opsv1alpha1.OpsRequest, queue []opsv1alpha1.OpsRecorder,
	index int, deps map[string]*queueDependencies) (bool, error) {
	current := queue[index]
	forced := op.Force() && !op.Spec.EnqueueOnForce
	for i, other := range queue {
		if other.InQueue {
			continue
		}
		if stopConflict(current.Type, other.Type) {
			return true, nil
		}
		if !forced {
			if current.Type == other.Type || (!current.QueueBySelf && !other.QueueBySelf) {
				return true, nil
			}
			continue
		}
		// Positional preemption stops at the caller. A forced request that
		// becomes ready later must not overwrite a holder beyond that boundary.
		if i > index {
			conflict, err := conflictsWithLaterHolder(ctx, reader, op, other)
			if err != nil || conflict {
				return conflict, err
			}
		}
	}
	if !inStopQueue(current.Type) {
		return false, nil
	}
	for _, other := range stopQueueOrder(queue, deps) {
		if other.Name == current.Name {
			break
		}
		if stopConflict(current.Type, other.Type) {
			return true, nil
		}
	}
	return false, nil
}

func conflictsWithLaterHolder(ctx context.Context, reader client.Reader, op *opsv1alpha1.OpsRequest, holder opsv1alpha1.OpsRecorder) (bool, error) {
	if op.Spec.Type == opsv1alpha1.HorizontalScalingType && holder.Type == opsv1alpha1.StartType {
		return true, nil
	}
	if op.Spec.Type != holder.Type {
		return false, nil
	}
	other := &opsv1alpha1.OpsRequest{}
	if err := reader.Get(ctx, client.ObjectKey{Namespace: op.Namespace, Name: holder.Name}, other); err != nil {
		return false, client.IgnoreNotFound(err)
	}
	switch op.Spec.Type {
	case opsv1alpha1.RestartType:
		return hasIntersectionCompOpsList(newComponentOpsHelper(op.Spec.RestartList).componentOpsSet, other.Spec.RestartList), nil
	case opsv1alpha1.VerticalScalingType:
		return hasIntersectionCompOpsList(newComponentOpsHelper(op.Spec.VerticalScalingList).componentOpsSet, other.Spec.VerticalScalingList), nil
	case opsv1alpha1.HorizontalScalingType:
		return hasIntersectionCompOpsList(newComponentOpsHelper(op.Spec.HorizontalScalingList).componentOpsSet, other.Spec.HorizontalScalingList), nil
	case opsv1alpha1.UpgradeType:
		return op.Spec.Upgrade != nil && other.Spec.Upgrade != nil &&
			hasIntersectionCompOpsList(newComponentOpsHelper(op.Spec.Upgrade.Components).componentOpsSet, other.Spec.Upgrade.Components), nil
	}
	// Stop scans both sides of its queue record.
	return false, nil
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
	before     sets.Set[string] // unfinished prerequisites in this Cluster's queue
	blocked    bool             // in a cycle or waiting for one
	unfinished []*opsv1alpha1.OpsRequest
	failed     *opsv1alpha1.OpsRequest
	missing    error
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
		// Only the owner applies cancellation or validation errors after admission.
		var err error
		node.unfinished, node.failed, err = purpose.readPrerequisites(ctx, reader, op)
		if err != nil {
			node.missing = err
			return node, client.IgnoreNotFound(err)
		}
		node.before = sets.New[string]()
		nodes[name] = nil // on the active path
		path = append(path, name)
		for _, dep := range node.unfinished {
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
	// Only Stop and VolumeExpansion need the other waiters' order.
	if purpose == forAdmission && !inStopQueue(current.Spec.Type) {
		return nodes, nil
	}
	for _, record := range queue {
		if purpose == forAdmission && (!record.InQueue || !inStopQueue(record.Type)) {
			continue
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
