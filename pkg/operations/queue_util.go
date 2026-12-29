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
	"maps"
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

// Keep the queue order used for preemption. A Pending request can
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

	deps := forAdmission.graph(cli, res, queue)
	node, err := deps.visit(ctx, op, nil)
	if err != nil {
		return false, err
	}
	wait := node.waiting
	if index >= 0 {
		if !wait && queue[index].InQueue {
			if err := deps.loadQueue(ctx); err != nil {
				return false, err
			}
			wait = queueBlocked(queue, index, deps.nodes)
		}
		if added || queue[index].InQueue != wait {
			queue[index].InQueue = wait
			if err := opsutil.UpdateClusterOpsAnnotations(ctx, cli, res.Cluster, queue); err != nil {
				return false, err
			}
		}
	}
	if wait {
		return false, nil
	}
	return node.checkPrerequisites(ctx, cli, res)
}

func bypassesQueue(op *opsv1alpha1.OpsRequest) bool {
	return op != nil && op.Force() && !op.Spec.EnqueueOnForce
}

func sameQueue(a, b opsv1alpha1.OpsRecorder) bool {
	return a.Type == b.Type || (!a.QueueBySelf && !b.QueueBySelf)
}

// Grants are not reordered. Force can bypass older grants, but a request
// resuming with a later holder can only overlap it in the cases below.
func queueBlocked(queue []opsv1alpha1.OpsRecorder, index int, deps map[string]*queueDependencies) bool {
	current := queue[index]
	op := deps[current.Name].op
	for i, holder := range queue {
		if holder.InQueue {
			continue
		}
		if stopConflict(current.Type, holder.Type) {
			return true
		}
		if !sameQueue(current, holder) {
			continue
		}
		if !bypassesQueue(op) || (i > index && !canRunWithLaterHolder(op, deps[holder.Name].op)) {
			return true
		}
	}
	return waitsForEarlierRequest(queue, index, deps)
}

func canRunWithLaterHolder(op, holder *opsv1alpha1.OpsRequest) bool {
	if holder == nil {
		return false
	}
	if ha := op.Annotations[constant.DisableHAAnnotationKey]; ha != "" && ha == holder.Annotations[constant.DisableHAAnnotationKey] {
		return false
	}
	switch op.Spec.Type {
	case opsv1alpha1.HorizontalScalingType:
		return holder.Spec.Type == opsv1alpha1.VerticalScalingType
	case opsv1alpha1.VerticalScalingType:
		return holder.Spec.Type == opsv1alpha1.HorizontalScalingType
	case opsv1alpha1.StopType:
		return stopCanAbort(newComponentOpsHelper(op.Spec.StopList), holder)
	}
	return false
}

type preemptionDecision struct {
	by       string
	wait     bool
	matchErr error // Checked after the request handles incoming preemption and validates its targets.
}

// preemption returns an error only when the queue or dependencies cannot be read.
// An outgoing match error does not prevent another request from preempting us.
func preemption(ctx context.Context, cli client.Reader, res *OpsResource) (preemptionDecision, error) {
	var decision preemptionDecision
	op := res.OpsRequest
	if !ParticipatesInPreemption(op.Spec.Type) {
		return decision, nil
	}
	queue, err := opsutil.GetOpsRequestSliceFromCluster(res.Cluster)
	if err != nil || len(queue) < 2 {
		return decision, err
	}
	current, _ := GetOpsRecorderFromSlice(queue, op.Name)
	if current < 0 {
		return decision, nil
	}
	requests := make([]*opsv1alpha1.OpsRequest, len(queue))
	for i, record := range queue {
		if i == current {
			requests[i] = op
			continue
		}
		if !ParticipatesInPreemption(record.Type) {
			continue
		}
		other := &opsv1alpha1.OpsRequest{}
		if err := cli.Get(ctx, client.ObjectKey{Namespace: op.Namespace, Name: record.Name}, other); err != nil {
			if apierrors.IsNotFound(err) {
				continue
			}
			return decision, err
		}
		requests[i] = other
	}

	deps := forPreemption.graph(cli, res, queue)
	edges := make([]sets.Set[int], len(queue))
	for i, source := range requests {
		if queue[i].InQueue || !canPreempt(res.Cluster, source, i == current) {
			continue
		}
		edges[i] = sets.New[int]()
		for j, target := range requests {
			if target == nil || i == j || (j < i && queue[j].InQueue && !bypassesQueue(source)) {
				continue
			}
			// Check every earlier scaling request in queue order. A rejected
			// scale-in cannot preempt a later shard change, even when a
			// different request is evaluating the same queue.
			match, err := matchesPreemption(res, source, target, j < i)
			if err != nil {
				if i == current {
					decision.matchErr = err
				}
				break
			}
			if !match {
				continue
			}
			if target.Status.Phase == opsv1alpha1.OpsPendingPhase && target.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] != "" {
				if i != current && j != current {
					continue // Pending requests cannot be part of a preemption cycle.
				}
				// A prerequisite must not abort its own successor or an isolated cycle.
				node, err := deps.visit(ctx, target, nil)
				if err != nil {
					return decision, err
				}
				if node.waitsOnCycle || node.before.Has(source.Name) {
					continue
				}
			}
			edges[i].Insert(j)
		}
	}
	if i := preemptor(edges, current); i >= 0 {
		decision.by = queue[i].Name
	}
	decision.wait = len(edges[current]) != 0
	return decision, nil
}

func canPreempt(cluster *appsv1.Cluster, source *opsv1alpha1.OpsRequest, current bool) bool {
	if source == nil || source.Status.Phase != opsv1alpha1.OpsCreatingPhase || !source.DeletionTimestamp.IsZero() {
		return false
	}
	// A supported cancellation takes precedence over dispatch, even before
	// the source has reconciled the change to spec.cancel.
	if source.Spec.Cancel && GetOpsManager().OpsMap[source.Spec.Type].CancelFunc != nil && !changesShardCount(source) {
		return false
	}
	// Stop is a no-op and horizontal scaling is rejected in these phases.
	if (source.Spec.Type == opsv1alpha1.StopType || source.Spec.Type == opsv1alpha1.HorizontalScalingType) && IsClusterStoppedOrStopping(cluster) {
		return false
	}
	if _, expired := opsTimeout(source); expired && !current {
		return false
	}
	return true
}

// ParticipatesInPreemption reports whether a request of this type can preempt or be preempted.
func ParticipatesInPreemption(kind opsv1alpha1.OpsType) bool {
	switch kind {
	case opsv1alpha1.StartType, opsv1alpha1.StopType, opsv1alpha1.RestartType,
		opsv1alpha1.VerticalScalingType, opsv1alpha1.HorizontalScalingType, opsv1alpha1.UpgradeType:
		return true
	}
	return false
}

// Start and Stop scan both sides of their queue entry. The other actions
// can only supersede earlier requests, even when admitted out of order.
func matchesPreemption(res *OpsResource, source, target *opsv1alpha1.OpsRequest, earlier bool) (bool, error) {
	a, b := &source.Spec, &target.Spec
	switch a.Type {
	case opsv1alpha1.StopType:
		return stopCanAbort(newComponentOpsHelper(a.StopList), target), nil
	case opsv1alpha1.StartType:
		return b.Type == opsv1alpha1.StopType && stopCanAbort(newComponentOpsHelper(b.StopList), source), nil
	}
	if !earlier {
		return false, nil
	}
	switch a.Type {
	case opsv1alpha1.RestartType:
		return b.Type == a.Type && hasIntersectionCompOpsList(newComponentOpsHelper(a.RestartList).componentOpsSet, b.RestartList), nil
	case opsv1alpha1.VerticalScalingType:
		return b.Type == a.Type && hasIntersectionCompOpsList(newComponentOpsHelper(a.VerticalScalingList).componentOpsSet, b.VerticalScalingList), nil
	case opsv1alpha1.UpgradeType:
		return b.Type == a.Type && a.Upgrade != nil && b.Upgrade != nil &&
			hasIntersectionCompOpsList(newComponentOpsHelper(a.Upgrade.Components).componentOpsSet, b.Upgrade.Components), nil
	case opsv1alpha1.HorizontalScalingType:
		if b.Type == a.Type {
			candidate := &OpsResource{Cluster: res.Cluster, Runtimes: res.Runtimes, OpsRequest: source}
			return (horizontalScalingOpsHandler{}).preempts(candidate, target)
		}
		return b.Type == opsv1alpha1.StartType, nil
	}
	return false, nil
}

// Only the earliest member of a cycle yields to an internal edge. An
// incoming edge from outside the cycle always applies. The queue is bounded.
func preemptor(edges []sets.Set[int], current int) int {
	if len(edges[current]) == 0 {
		return slices.IndexFunc(edges, func(targets sets.Set[int]) bool { return targets.Has(current) })
	}
	reach := make([]sets.Set[int], len(edges))
	for i := range edges {
		reach[i] = edges[i].Clone()
	}
	for k := range reach {
		for i := range reach {
			if reach[i].Has(k) {
				maps.Copy(reach[i], reach[k])
			}
		}
	}
	first := true
	for i := range current {
		if reach[i].Has(current) && reach[current].Has(i) {
			first = false
			break
		}
	}
	for i, targets := range edges {
		if targets.Has(current) && (first || !reach[current].Has(i)) {
			return i
		}
	}
	return -1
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
	op           *opsv1alpha1.OpsRequest
	before       sets.Set[string] // transitive predecessors in this Cluster's queue
	waitsOnCycle bool             // in a cycle or waiting for one
	waiting      bool             // at least one unfinished direct prerequisite
	failed       *opsv1alpha1.OpsRequest
	missing      error
}

// One traversal per reconciliation. A nil node marks the active path.
type dependencyGraph struct {
	purpose dependencyPurpose
	reader  client.Reader
	res     *OpsResource
	queue   []opsv1alpha1.OpsRecorder
	nodes   map[string]*queueDependencies
}

func (purpose dependencyPurpose) graph(reader client.Reader, res *OpsResource, queue []opsv1alpha1.OpsRecorder) *dependencyGraph {
	return &dependencyGraph{purpose: purpose, reader: reader, res: res, queue: queue, nodes: make(map[string]*queueDependencies)}
}

// A started operation still precedes its waiters, but no longer waits on
// its own prerequisites. Follow Pending operations even outside the queue.
func (g *dependencyGraph) visit(ctx context.Context, op *opsv1alpha1.OpsRequest, path []string) (*queueDependencies, error) {
	name := op.Name
	if node, seen := g.nodes[name]; seen {
		if node == nil {
			// A back edge to our root proves membership. A cycle farther
			// upstream only blocks us, and its members report it themselves.
			if name == g.res.OpsRequest.Name && g.res.Recorder != nil {
				g.res.Recorder.Eventf(g.res.OpsRequest, corev1.EventTypeWarning, "CircularDependency",
					"Circular dependency detected: %s -> %s", strings.Join(path, " -> "), name)
			}
			return &queueDependencies{waitsOnCycle: true}, nil
		}
		return node, nil
	}
	node := &queueDependencies{op: op, before: sets.New[string]()}
	g.nodes[name] = node
	if op.Status.Phase != "" && op.Status.Phase != opsv1alpha1.OpsPendingPhase {
		return node, nil
	}
	// Only the owner applies cancellation or validation errors after admission.
	unfinished, failed, err := g.purpose.readPrerequisites(ctx, g.reader, op)
	node.failed = failed
	node.waiting = len(unfinished) > 0
	if err != nil {
		node.missing = err
		return node, client.IgnoreNotFound(err)
	}
	g.nodes[name] = nil
	path = append(path, name)
	for _, dep := range unfinished {
		parent, err := g.visit(ctx, dep, path)
		if err != nil {
			return nil, err
		}
		node.waitsOnCycle = node.waitsOnCycle || parent.waitsOnCycle
		if index, _ := GetOpsRecorderFromSlice(g.queue, dep.Name); index >= 0 {
			node.before.Insert(dep.Name)
		}
		maps.Copy(node.before, parent.before)
	}
	g.nodes[name] = node
	return node, nil
}

// Only admission needs the other waiters' ordering. Preemption follows the
// dependencies of its candidates using the same traversal.
func (g *dependencyGraph) loadQueue(ctx context.Context) error {
	current := g.res.OpsRequest
	for _, record := range g.queue {
		if !record.InQueue && !bypassesQueue(current) {
			continue
		}
		if _, seen := g.nodes[record.Name]; seen {
			continue
		}
		op := &opsv1alpha1.OpsRequest{}
		if err := g.reader.Get(ctx, client.ObjectKey{Namespace: current.Namespace, Name: record.Name}, op); err != nil {
			if !apierrors.IsNotFound(err) {
				return err
			}
			g.nodes[record.Name] = &queueDependencies{before: sets.New[string]()}
			continue
		}
		if _, err := g.visit(ctx, op, nil); err != nil {
			return err
		}
	}
	return nil
}

// Preserve the earliest waiter's priority first. For [A, B, C] where A
// needs C, keeping A before B means C must also precede B. Neither a FIFO
// edge nor the Stop/VolumeExpansion order may close a dependency cycle.
func waitsForEarlierRequest(queue []opsv1alpha1.OpsRecorder, index int, deps map[string]*queueDependencies) bool {
	for i, first := range queue[:index] {
		if !first.InQueue || deps[first.Name].waitsOnCycle {
			continue
		}
		for _, next := range queue[i+1:] {
			if !next.InQueue || deps[next.Name].waitsOnCycle || deps[first.Name].before.Has(next.Name) {
				continue
			}
			ordinary := sameQueue(first, next) && !bypassesQueue(deps[next.Name].op)
			if !ordinary && !stopConflict(first.Type, next.Type) {
				continue
			}
			if next.Name == queue[index].Name {
				return true
			}
			addQueuePrecedence(queue, deps, first.Name, next.Name)
		}
	}
	return false
}

// When first precedes next, all waiters that need next inherit the same
// predecessors. Only queue members participate, including paths via Backup.
func addQueuePrecedence(queue []opsv1alpha1.OpsRecorder, deps map[string]*queueDependencies, first, next string) {
	for _, entry := range queue {
		if !entry.InQueue {
			continue
		}
		before := deps[entry.Name].before
		if entry.Name == next || before.Has(next) {
			before.Insert(first)
			maps.Copy(before, deps[first].before)
		}
	}
}
