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

type queueDependencies struct {
	before  sets.Set[string] // pending prerequisites in this Cluster's queue
	blocked bool             // in a cycle or waiting for one
	pending bool
}

// Walk Pending prerequisites, including requests such as Backup that do not
// queue. Only the direct dependency validator interprets missing or finished
// requests. A started operation no longer waits for its original dependencies.
func pendingDependencies(ctx context.Context, reader client.Reader, res *OpsResource, queue []opsv1alpha1.OpsRecorder) (map[string]*queueDependencies, error) {
	current := res.OpsRequest
	nodes := make(map[string]*queueDependencies)
	var path []string
	var visit func(string) (*queueDependencies, error)
	visit = func(name string) (*queueDependencies, error) {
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
		op := current
		if name != current.Name {
			op = &opsv1alpha1.OpsRequest{}
			if err := reader.Get(ctx, client.ObjectKey{Namespace: current.Namespace, Name: name}, op); err != nil {
				return node, client.IgnoreNotFound(err)
			}
		}
		if op.Status.Phase != "" && op.Status.Phase != opsv1alpha1.OpsPendingPhase {
			return node, nil
		}
		node.pending = true
		node.before = sets.New[string]()
		nodes[name] = nil // on the active path
		path = append(path, name)
		for _, dep := range SuccessfulOpsDependencies(op) {
			parent, err := visit(dep)
			if err != nil {
				return nil, err
			}
			node.blocked = node.blocked || parent.blocked
			if index, _ := GetOpsRecorderFromSlice(queue, dep); index >= 0 && parent.pending {
				node.before.Insert(dep)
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
	if _, err := visit(current.Name); err != nil {
		return nil, err
	}
	for _, record := range queue {
		if _, err := visit(record.Name); err != nil {
			return nil, err
		}
	}
	return nodes, nil
}

// Stable topological order over Pending slots only. Select the first eligible
// record each time, leaving cycles and their dependents at the tail in order.
func orderQueue(queue []opsv1alpha1.OpsRecorder, deps map[string]*queueDependencies) {
	var pending []opsv1alpha1.OpsRecorder
	placed := sets.New[string]()
	for _, record := range queue {
		if deps[record.Name].pending {
			pending = append(pending, record)
		}
	}
	for i, record := range queue {
		if !deps[record.Name].pending {
			continue
		}
		next := slices.IndexFunc(pending, func(candidate opsv1alpha1.OpsRecorder) bool {
			node := deps[candidate.Name]
			return !node.blocked && placed.IsSuperset(node.before)
		})
		if next < 0 {
			next = 0
		}
		queue[i] = pending[next]
		placed.Insert(queue[i].Name)
		pending = slices.Delete(pending, next, next+1)
	}
}
