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
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"

	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
)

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
	before       sets.Set[string] // unfinished prerequisites in this Cluster's queue
	blocked      bool             // in a cycle or waiting for one
	waitsForSlot bool             // a queued prerequisite still needs to start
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
			node.waitsForSlot = node.waitsForSlot || parent.waitsForSlot
			if index, _ := GetOpsRecorderFromSlice(queue, dep.Name); index >= 0 {
				node.before.Insert(dep.Name)
				if dep.Status.Phase == "" || dep.Status.Phase == opsv1alpha1.OpsPendingPhase {
					node.waitsForSlot = true
				}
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
	for _, record := range queue {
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

// Choose the earliest eligible record across the whole queue. Pinning started
// records to fixed indices would let a later prerequisite jump over them and
// hide an active request from the operation's preemption checks.
func orderQueue(queue []opsv1alpha1.OpsRecorder, deps map[string]*queueDependencies) {
	placed := sets.New[string]()
	for len(queue) > 0 {
		next := slices.IndexFunc(queue, func(candidate opsv1alpha1.OpsRecorder) bool {
			node := deps[candidate.Name]
			return !node.blocked && placed.IsSuperset(node.before)
		})
		if next < 0 {
			return // keep cycles and their dependents in their original order
		}
		record := queue[next]
		copy(queue[1:next+1], queue[:next])
		queue[0] = record
		placed.Insert(record.Name)
		queue = queue[1:]
	}
}
