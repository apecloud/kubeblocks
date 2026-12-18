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

package instanceset2

import (
	"errors"
	"math"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

func newUpdatePlan(its workloads.InstanceSet, instances []*workloads.Instance) updatePlan {
	var instanceList []workloads.Instance
	for _, inst := range instances {
		instanceList = append(instanceList, *inst)
	}
	return &realUpdatePlan{
		its:       its,
		instances: instanceList,
		dag:       graph.NewDAG(),
	}
}

type updatePlan interface {
	// Execute executes the plan
	// return error when any error occurred
	// return instances to be updated,
	// nil slice means no instance need to be updated
	Execute() ([]*workloads.Instance, error)
}

var (
	ErrContinue error
	ErrWait     = errors.New("wait")
	ErrStop     = errors.New("stop")
)

type realUpdatePlan struct {
	its                  workloads.InstanceSet
	instances            []workloads.Instance
	dag                  *graph.DAG
	instancesToBeUpdated []*workloads.Instance
}

var _ updatePlan = &realUpdatePlan{}

func (p *realUpdatePlan) planWalkFunc(vertex graph.Vertex) error {
	v, _ := vertex.(*model.ObjectVertex)
	if v.Obj == nil {
		return ErrContinue
	}
	inst, ok := v.Obj.(*workloads.Instance)
	if !ok {
		return ErrContinue
	}

	// if DeletionTimestamp is not nil, it is terminating.
	if !inst.DeletionTimestamp.IsZero() {
		return ErrWait
	}

	// if instance is the latest version, we do nothing
	if isInstanceUpdated(&p.its, inst) {
		if !intctrlutil.IsInstanceReady(inst) {
			return ErrWait
		}
		isRoleful := func() bool { return len(p.its.Spec.Roles) > 0 }()
		if isRoleful && !intctrlutil.IsInstanceReadyWithRole(inst) {
			// If none of the replicas are ready, and the system is employing a serial update strategy, it may end up
			// waiting indefinitely. To prevent this, we choose to bypass the role label check if there are no replicas
			// that have had their role probed.
			//
			// This change may lead to false alarms, as when all replicas are temporarily unavailable for some reason,
			// the system will update them without waiting for their roles to be elected and probed. This cloud
			// potentially hide some uncertain risks.
			memberUpdateStrategy := getMemberUpdateStrategy(&p.its)
			serialUpdate := memberUpdateStrategy == workloads.SerialUpdateStrategy
			hasRoleProbed := func() bool {
				for _, status := range p.its.ActivePresentInstanceStatuses() {
					if len(status.Role) > 0 {
						return true
					}
				}
				return false
			}()
			if !serialUpdate || hasRoleProbed {
				return ErrWait
			}
		}
		return ErrContinue
	}

	// delete the instance to trigger associate workload to re-create it
	p.instancesToBeUpdated = append(p.instancesToBeUpdated, inst)
	return ErrStop
}

func (p *realUpdatePlan) build() {
	// make a root vertex with nil Obj
	root := &model.ObjectVertex{}
	p.dag.AddVertex(root)

	memberUpdateStrategy := getMemberUpdateStrategy(&p.its)

	rolePriorityMap := composeRolePriorityMap(p.its.Spec.Roles)
	sortInstances(p.instances, rolePriorityMap, false)

	// generate plan by memberUpdateStrategy
	switch memberUpdateStrategy {
	case workloads.SerialUpdateStrategy:
		p.buildSerialUpdatePlan()
	case workloads.ParallelUpdateStrategy:
		p.buildParallelUpdatePlan()
	case workloads.BestEffortParallelUpdateStrategy, workloads.OrderedParallelUpdateStrategy:
		p.buildRoleBasedUpdatePlan(rolePriorityMap, memberUpdateStrategy == workloads.OrderedParallelUpdateStrategy)
	}
}

func (p *realUpdatePlan) buildRoleBasedUpdatePlan(rolePriorityMap map[string]int, ordered bool) {
	quorumPriority := math.MaxInt32
	leaderPriority := 0
	for _, role := range p.its.Spec.Roles {
		rolePriority := getRolePriority(rolePriorityMap, role.Name)
		if rolePriority > leaderPriority {
			leaderPriority = rolePriority
		}
		if role.ParticipatesInQuorum && quorumPriority > rolePriority {
			quorumPriority = rolePriority
		}
	}

	// Keep the BestEffortParallel boundaries, including the split between equal-priority followers.
	followerStart, followerCount := 0, 0
	for i := range p.instances {
		role := getInstanceRoleName(&p.instances[i])
		priority, known := rolePriorityMap[role]
		if ordered && len(p.its.Spec.Roles) > 0 && (role == "" || !known) {
			// Wait for the role probe before admitting any batch. Zero is a valid priority,
			// so using it for an unconfirmed role could let a later batch start early.
			return
		}
		switch {
		case priority < quorumPriority:
			followerStart++
		case priority < leaderPriority:
			followerCount++
		}
	}

	tail, _ := model.FindRootVertex(p.dag)
	appendBatch := func(start, end int) {
		parent := tail
		var previousPriority int
		for i := start; i < end; i++ {
			if ordered {
				priority := getRolePriority(rolePriorityMap, getInstanceRoleName(&p.instances[i]))
				if i > start && priority != previousPriority {
					// WalkBFS finishes the current level before visiting children of its last member.
					parent = tail
				}
				previousPriority = priority
			}
			vertex := &model.ObjectVertex{Obj: &p.instances[i]}
			p.dag.AddConnect(parent, vertex)
			tail = vertex
		}
	}

	mid := followerStart + followerCount/2
	leaderStart := followerStart + followerCount
	appendBatch(0, followerStart)
	appendBatch(followerStart, mid)
	appendBatch(mid, leaderStart)
	appendBatch(leaderStart, len(p.instances))
}

// unknown & empty & all roles
func (p *realUpdatePlan) buildParallelUpdatePlan() {
	root, _ := model.FindRootVertex(p.dag)
	for i := range p.instances {
		vertex := &model.ObjectVertex{Obj: &p.instances[i]}
		p.dag.AddConnect(root, vertex)
	}
}

// update according to role update priority
func (p *realUpdatePlan) buildSerialUpdatePlan() {
	preVertex, _ := model.FindRootVertex(p.dag)
	for i := range p.instances {
		vertex := &model.ObjectVertex{Obj: &p.instances[i]}
		p.dag.AddConnect(preVertex, vertex)
		preVertex = vertex
	}
}

func (p *realUpdatePlan) Execute() ([]*workloads.Instance, error) {
	p.build()
	if err := p.dag.WalkBFS(p.planWalkFunc); err != ErrContinue && err != ErrWait && err != ErrStop {
		return nil, err
	}
	return p.instancesToBeUpdated, nil
}
