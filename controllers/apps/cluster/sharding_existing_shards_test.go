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

package cluster

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	"github.com/apecloud/kubeblocks/pkg/kbagent"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

const (
	shardingDefWithoutActions = "db-without-actions"
	shardingDefWithRemove     = "db-with-remove"
)

// shardActionsEnv keeps the shard Components between reconciliations. It is also the agent of their Pods,
// and like the real one it only knows the actions registered in the Component spec.
type shardActionsEnv struct {
	t          *testing.T
	comps      map[string]*appsv1.Component
	action     appsv1.ShardingAction
	generation int64
	executed   []string
}

func (e *shardActionsEnv) Close() error { return nil }

func (e *shardActionsEnv) Action(_ context.Context, req proto.ActionRequest) (proto.ActionResponse, error) {
	shard := req.Parameters[shardingRemoveShardNameVar]
	for name, comp := range e.comps {
		if e.action.TargetShardSelector != appsv1.AllShards && name != shard {
			continue
		}
		if !slices.ContainsFunc(comp.Spec.CustomActions, func(a appsv1.CustomAction) bool {
			return lifecycle.UDFActionName(a.Name) == req.Action
		}) {
			return proto.ActionResponse{Error: proto.Error2Type(proto.ErrNotDefined)}, nil
		}
	}
	e.executed = append(e.executed, shard)
	return proto.ActionResponse{}, nil
}

// update changes the cluster spec and reconciles it once.
func (e *shardActionsEnv) update(shardingDef string, shards int32) []string {
	e.generation++
	return e.reconcile(shardingDef, shards)
}

// reconcile returns the names of the deleted shards.
func (e *shardActionsEnv) reconcile(shardingDef string, shards int32) []string {
	objs := []client.Object{
		&appsv1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: "db"},
			Spec:       appsv1.ComponentDefinitionSpec{ServiceKind: "db", ServiceVersion: "1.0.0"},
			Status:     appsv1.ComponentDefinitionStatus{Phase: appsv1.AvailablePhase},
		},
		&appsv1.ShardingDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: shardingDefWithoutActions},
			Spec:       appsv1.ShardingDefinitionSpec{Template: appsv1.ShardingTemplate{CompDef: "db"}},
			Status:     appsv1.ShardingDefinitionStatus{Phase: appsv1.AvailablePhase},
		},
		&appsv1.ShardingDefinition{
			ObjectMeta: metav1.ObjectMeta{Name: shardingDefWithRemove},
			Spec: appsv1.ShardingDefinitionSpec{
				Template:         appsv1.ShardingTemplate{CompDef: "db"},
				LifecycleActions: &appsv1.ShardingLifecycleActions{ShardRemove: &e.action},
			},
			Status: appsv1.ShardingDefinitionStatus{Phase: appsv1.AvailablePhase},
		},
	}
	for name, comp := range e.comps {
		objs = append(objs, comp, &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Namespace: comp.Namespace, Name: name + "-0",
				Labels: constant.GetCompLabels("demo", comp.Labels[constant.KBAppComponentLabelKey])},
			Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: kbagent.ContainerName,
				Ports: []corev1.ContainerPort{{Name: kbagent.DefaultHTTPPortName, ContainerPort: 3501}}}}},
			Status: corev1.PodStatus{PodIP: "10.0.0.1"},
		})
	}
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "demo", UID: "uid", Generation: e.generation},
		Spec: appsv1.ClusterSpec{Shardings: []appsv1.ClusterSharding{{
			Name: "shard", ShardingDef: shardingDef, Shards: shards,
			Template: appsv1.ClusterComponentSpec{ComponentDef: "db", Replicas: 1},
		}}},
	}
	graphCli := model.NewGraphClient(&appsutil.MockReader{Objects: objs})
	transCtx := &clusterTransformContext{Context: context.Background(), Logger: logr.Discard(), Client: graphCli,
		Cluster: cluster, OrigCluster: cluster.DeepCopy()}
	dag := graph.NewDAG()
	graphCli.Root(dag, transCtx.OrigCluster, cluster, model.ActionStatusPtr())
	require.NoError(e.t, (&clusterNormalizationTransformer{}).Transform(transCtx, dag))
	if err := (&clusterComponentTransformer{}).Transform(transCtx, dag); err != nil {
		e.t.Logf("reconcile: %v", err)
	}

	var deleted []string
	for _, v := range dag.Vertices() {
		vertex := v.(*model.ObjectVertex)
		comp, ok := vertex.Obj.(*appsv1.Component)
		if !ok {
			continue
		}
		if *vertex.Action == model.DELETE {
			deleted = append(deleted, comp.Name)
			delete(e.comps, comp.Name)
			continue
		}
		e.comps[comp.Name] = comp.DeepCopy()
	}
	return deleted
}

func (e *shardActionsEnv) registered() int {
	count := 0
	for _, comp := range e.comps {
		if len(comp.Spec.CustomActions) == 1 && comp.Spec.CustomActions[0].Name == shardingRemoveShardAction {
			count++
		}
	}
	return count
}

// The shards may exist before the ShardingDefinition gets the shardRemove action.
func TestShardRemoveOfExistingShards(t *testing.T) {
	for _, created := range []struct{ name, shardingDef string }{
		{"created with the action", shardingDefWithRemove},
		{"created without the action", shardingDefWithoutActions},
		{"created without shardingDef", ""},
	} {
		for _, action := range []struct {
			name        string
			nonBlocking bool
			selector    appsv1.TargetShardSelector
		}{
			{"blocking", false, appsv1.AnyShard},
			{"blocking on all shards", false, appsv1.AllShards},
			{"non-blocking", true, appsv1.AnyShard},
			{"non-blocking on all shards", true, appsv1.AllShards},
		} {
			for _, atOnce := range []bool{false, true} {
				name := created.name + "/" + action.name + map[bool]string{false: "/scale in later", true: "/scale in at once"}[atOnce]
				t.Run(name, func(t *testing.T) {
					env := &shardActionsEnv{t: t, comps: map[string]*appsv1.Component{}, action: appsv1.ShardingAction{
						Action: appsv1.Action{
							Exec:        &appsv1.ExecAction{Command: []string{"move-data-to-other-shards.sh"}},
							NonBlocking: action.nonBlocking,
						},
						TargetShardSelector: action.selector,
					}}
					kbacli.SetMockClient(env, nil)
					defer kbacli.UnsetMockClient()

					env.update(created.shardingDef, 3)
					require.Len(t, env.comps, 3)
					if !atOnce {
						env.update(shardingDefWithRemove, 3)
						require.Equal(t, 3, env.registered(), "the existing shards must get the action")
					}

					deleted := env.update(shardingDefWithRemove, 2)
					for i := 0; i < 5 && len(deleted) == 0; i++ {
						deleted = env.reconcile(shardingDefWithRemove, 2)
					}
					require.Len(t, deleted, 1, "the shard must be deleted")
					require.Contains(t, env.executed, deleted[0], "the shard was deleted without shardRemove")
				})
			}
		}
	}
}

func TestHandleActionNotDefined(t *testing.T) {
	notDefined := fmt.Errorf("shard-0: %w", lifecycle.ErrActionNotDefined)
	action := &appsv1.ShardingAction{Action: appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"remove"}}}}

	shards := []*appsv1.Component{{}, {}}
	require.NoError(t, handleActionNotDefined(notDefined, shardingAddShardAction, action, shards...))
	require.NoError(t, handleActionNotDefined(nil, shardingRemoveShardAction, action, shards...))
	require.ErrorIs(t, handleActionNotDefined(lifecycle.ErrActionFailed, shardingRemoveShardAction, action, shards...), lifecycle.ErrActionFailed)
	for _, shard := range shards {
		require.Empty(t, shard.Spec.CustomActions)
	}

	// the action is registered once, the error stays until the Pods have it.
	for range 2 {
		require.ErrorIs(t, handleActionNotDefined(notDefined, shardingRemoveShardAction, action, shards...), lifecycle.ErrActionNotDefined)
		for _, shard := range shards {
			require.Equal(t, []appsv1.CustomAction{{Name: shardingRemoveShardAction, Action: &action.Action}}, shard.Spec.CustomActions)
		}
	}
}
