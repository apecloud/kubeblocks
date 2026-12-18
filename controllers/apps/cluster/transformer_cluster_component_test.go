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
	"reflect"
	"strings"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/golang/mock/gomock"
	"github.com/onsi/gomega/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	ictrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	kbagentproto "github.com/apecloud/kubeblocks/pkg/kbagent/proto"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
)

var _ = Describe("cluster component transformer test", func() {
	const (
		clusterDefName                              = "test-clusterdef"
		clusterTopologyDefault                      = "test-topology-default"
		clusterTopologyNoOrders                     = "test-topology-no-orders"
		clusterTopologyProvisionNUpdateOOD          = "test-topology-ood"
		clusterTopologyStop                         = "test-topology-stop"
		clusterTopologyTemplate                     = "test-topology-template"
		clusterTopologyDefault4Sharding             = "test-topology-default-sharding"
		clusterTopologyNoOrders4Sharding            = "test-topology-no-orders-sharding"
		clusterTopologyProvisionNUpdateOOD4Sharding = "test-topology-ood-sharding"
		clusterTopologyStop4Sharding                = "test-topology-stop-sharding"
		clusterTopologyCompNSharding                = "test-topology-comp-sharding"
		clusterTopologyShardingNComp                = "test-topology-sharding-comp"
		clusterTopologyCompNShardingOOD             = "test-topology-ood-comp-sharding"
		clusterTopologyShardingNCompOOD             = "test-topology-ood-sharding-comp"
		clusterTopologyShardingOnly                 = "test-topology-sharding-only"
		compDefName                                 = "test-compdef"
		shardingDefName                             = "test-shardingdef"
		clusterName                                 = "test-cluster"
		comp1aName                                  = "comp-1a"
		comp1bName                                  = "comp-1b"
		comp2aName                                  = "comp-2a"
		comp2bName                                  = "comp-2b"
		comp3aName                                  = "comp-3a"
		sharding1aName                              = "sharding-1a"
		sharding1bName                              = "sharding-1b"
		sharding2aName                              = "sharding-2a"
		sharding2bName                              = "sharding-2b"
		sharding3aName                              = "sharding-3a"
	)

	var (
		clusterDef *appsv1.ClusterDefinition
	)

	BeforeEach(func() {
		clusterDef = testapps.NewClusterDefFactory(clusterDefName).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyDefault,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
					{
						Name:    comp1bName,
						CompDef: compDefName,
					},
					{
						Name:    comp2aName,
						CompDef: compDefName,
					},
					{
						Name:    comp2bName,
						CompDef: compDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{
						fmt.Sprintf("%s,%s", comp1aName, comp1bName),
						fmt.Sprintf("%s,%s", comp2aName, comp2bName),
					},
					Terminate: []string{
						fmt.Sprintf("%s,%s", comp2aName, comp2bName),
						fmt.Sprintf("%s,%s", comp1aName, comp1bName),
					},
					Update: []string{
						fmt.Sprintf("%s,%s", comp1aName, comp1bName),
						fmt.Sprintf("%s,%s", comp2aName, comp2bName),
					},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyNoOrders,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
					{
						Name:    comp1bName,
						CompDef: compDefName,
					},
					{
						Name:    comp2aName,
						CompDef: compDefName,
					},
					{
						Name:    comp2bName,
						CompDef: compDefName,
					},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyProvisionNUpdateOOD,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
					{
						Name:    comp1bName,
						CompDef: compDefName,
					},
					{
						Name:    comp2aName,
						CompDef: compDefName,
					},
					{
						Name:    comp2bName,
						CompDef: compDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{
						fmt.Sprintf("%s,%s", comp1aName, comp1bName),
						fmt.Sprintf("%s,%s", comp2aName, comp2bName),
					},
					Update: []string{
						fmt.Sprintf("%s,%s", comp2aName, comp2bName),
						fmt.Sprintf("%s,%s", comp1aName, comp1bName),
					},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyStop,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
					{
						Name:    comp2aName,
						CompDef: compDefName,
					},
					{
						Name:    comp3aName,
						CompDef: compDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Update: []string{comp1aName, comp2aName, comp3aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyTemplate,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
					{
						Name:     comp2aName,
						CompDef:  compDefName,
						Template: ptr.To(true),
					},
					{
						Name:    comp2bName,
						CompDef: compDefName,
					},
					{
						Name:    comp3aName,
						CompDef: compDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{comp1aName, fmt.Sprintf("%s,%s", comp2aName, comp2bName), comp3aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyDefault4Sharding,
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding1bName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2bName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{
						fmt.Sprintf("%s,%s", sharding1aName, sharding1bName),
						fmt.Sprintf("%s,%s", sharding2aName, sharding2bName),
					},
					Terminate: []string{
						fmt.Sprintf("%s,%s", sharding2aName, sharding2bName),
						fmt.Sprintf("%s,%s", sharding1aName, sharding1bName),
					},
					Update: []string{
						fmt.Sprintf("%s,%s", sharding1aName, sharding1bName),
						fmt.Sprintf("%s,%s", sharding2aName, sharding2bName),
					},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyNoOrders4Sharding,
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding1bName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2bName,
						ShardingDef: shardingDefName,
					},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyProvisionNUpdateOOD4Sharding,
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding1bName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2bName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{
						fmt.Sprintf("%s,%s", sharding1aName, sharding1bName),
						fmt.Sprintf("%s,%s", sharding2aName, sharding2bName),
					},
					Update: []string{
						fmt.Sprintf("%s,%s", sharding2aName, sharding2bName),
						fmt.Sprintf("%s,%s", sharding1aName, sharding1bName),
					},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyStop4Sharding,
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding2aName,
						ShardingDef: shardingDefName,
					},
					{
						Name:        sharding3aName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Update: []string{sharding1aName, sharding2aName, sharding3aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyCompNSharding,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
				},
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{comp1aName, sharding1aName},
					Terminate: []string{sharding1aName, comp1aName},
					Update:    []string{comp1aName, sharding1aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyShardingNComp,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
				},
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{sharding1aName, comp1aName},
					Terminate: []string{comp1aName, sharding1aName},
					Update:    []string{sharding1aName, comp1aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyCompNShardingOOD,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
				},
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{comp1aName, sharding1aName},
					Update:    []string{sharding1aName, comp1aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyShardingNCompOOD,
				Components: []appsv1.ClusterTopologyComponent{
					{
						Name:    comp1aName,
						CompDef: compDefName,
					},
				},
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
				},
				Orders: &appsv1.ClusterTopologyOrders{
					Provision: []string{sharding1aName, comp1aName},
					Update:    []string{comp1aName, sharding1aName},
				},
			}).
			AddClusterTopology(appsv1.ClusterTopology{
				Name: clusterTopologyShardingOnly,
				Shardings: []appsv1.ClusterTopologySharding{
					{
						Name:        sharding1aName,
						ShardingDef: shardingDefName,
					},
				},
			}).
			GetObject()
	})

	AfterEach(func() {})

	newDAG := func(graphCli model.GraphClient, cluster *appsv1.Cluster) *graph.DAG {
		d := graph.NewDAG()
		graphCli.Root(d, cluster, cluster, model.ActionStatusPtr())
		return d
	}

	normalizeTransformContext := func(transCtx *clusterTransformContext) {
		var (
			clusterDef = transCtx.clusterDef
			cluster    = transCtx.Cluster
			err        error
		)
		transformer := clusterNormalizationTransformer{}
		transCtx.components, transCtx.shardings, err = transformer.resolveCompsNShardingsFromTopology(clusterDef, cluster)
		Expect(err).Should(BeNil())

		transCtx.shardingComps, transCtx.shardingCompsWithTpl, err = transformer.buildShardingComps(transCtx)
		Expect(err).Should(BeNil())
	}

	newTransformerNCtx := func(topology string, processors ...func(*testapps.MockClusterFactory)) (graph.Transformer, *clusterTransformContext, *graph.DAG) {
		f := testapps.NewClusterFactory(testCtx.DefaultNamespace, clusterName, clusterDefName).
			WithRandomName().
			SetTopology(topology)
		if len(processors) > 0 {
			for _, processor := range processors {
				processor(f)
			}
		} else {
			f.SetReplicas(1)
		}
		cluster := f.GetObject()

		graphCli := model.NewGraphClient(k8sClient)
		transCtx := &clusterTransformContext{
			Context:       ctx,
			Client:        graphCli,
			EventRecorder: nil,
			Logger:        logger,
			Cluster:       cluster,
			OrigCluster:   cluster.DeepCopy(),
			clusterDef:    clusterDef,
		}
		normalizeTransformContext(transCtx)

		return &clusterComponentTransformer{}, transCtx, newDAG(graphCli, cluster)
	}

	newCompObj := func(transCtx *clusterTransformContext, compSpec *appsv1.ClusterComponentSpec, setters ...func(*appsv1.Component)) *appsv1.Component {
		comp, err := component.BuildComponent(transCtx.Cluster, compSpec, nil, nil)
		Expect(err).Should(BeNil())
		for _, setter := range setters {
			if setter != nil {
				setter(comp)
			}
		}
		return comp
	}

	mockCompObj := func(transCtx *clusterTransformContext, compName string, setters ...func(*appsv1.Component)) *appsv1.Component {
		var compSpec *appsv1.ClusterComponentSpec
		for i, spec := range transCtx.components {
			if spec.Name == compName {
				compSpec = transCtx.components[i]
				break
			}
		}
		Expect(compSpec).ShouldNot(BeNil())
		return newCompObj(transCtx, compSpec, setters...)
	}

	mockShardingCompObj := func(transCtx *clusterTransformContext, shardingName string, setters ...func(*appsv1.Component)) *appsv1.Component {
		specs := transCtx.shardingComps[shardingName]
		Expect(specs).Should(HaveLen(1))
		Expect(specs[0]).ShouldNot(BeNil())

		if setters == nil {
			setters = []func(*appsv1.Component){}
		}
		setters = append(setters, func(comp *appsv1.Component) {
			comp.Labels[constant.KBAppShardingNameLabelKey] = shardingName
			comp.Labels[constant.ShardingDefLabelKey] = shardingDefName
		})
		return newCompObj(transCtx, specs[0], setters...)
	}

	Context("component orders", func() {
		It("w/o orders", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyNoOrders)
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(4))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("w/ orders provision - has no predecessors", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)
			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// check the first two components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(Equal(comp1aName), Equal(comp1bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("w/ orders provision - has a predecessor not ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock first two components status as running and creating
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.CreatingComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// should have no components to update
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(0))
		})

		It("w/ orders provision - has a predecessor in DAG", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock one of first two components status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// should have one component to create
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp1bName))
			Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
		})

		It("w/ orders provision - all predecessors ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock first two components status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the last two components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(Equal(comp2aName), Equal(comp2bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("w/ orders update - has no predecessors", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock first two components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// check the first component
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp1aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
		})

		It("w/ orders update - has a predecessor not ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.CreatingComponentPhase // not ready
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// should have no components to update
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(0))
		})

		It("w/ orders update - has a predecessor in DAG", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// should have one component to update
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp1aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
		})

		It("w/ orders update - all predecessors ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault)

			// mock components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp2aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
		})

		It("w/ orders update - stop", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyStop)

			// mock to stop all components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp2aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp3aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			for i := range transCtx.components {
				transCtx.components[i].Stop = ptr.To(true)
			}
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp2aName)))

			// should have the first component to update only
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp1aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
			Expect(comp.Spec.Stop).ShouldNot(BeNil())
			Expect(*comp.Spec.Stop).Should(BeTrue())
		})

		It("w/ orders update - stop the second component", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyStop)

			// mock to stop all components and the first component has been stopped
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Spec.Stop = ptr.To(true)
						comp.Status.Phase = appsv1.StoppedComponentPhase
					}),
					mockCompObj(transCtx, comp2aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp3aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			for i := range transCtx.components {
				transCtx.components[i].Stop = ptr.To(true)
			}
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp3aName)))

			// should have the second component to update only
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp2aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
			Expect(comp.Spec.Stop).ShouldNot(BeNil())
			Expect(*comp.Spec.Stop).Should(BeTrue())
		})

		It("w/ orders provision & update - OOD", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyProvisionNUpdateOOD)

			// mock first two components status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockCompObj(transCtx, comp1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			// comp2aName and comp2bName are not ready (exist) when updating comp1aName and comp1bName
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the last two components under provisioning
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(Equal(comp2aName), Equal(comp2bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}

			// mock last two components status as running
			reader.Objects = append(reader.Objects, []client.Object{
				mockCompObj(transCtx, comp2aName, func(comp *appsv1.Component) {
					comp.Status.Phase = appsv1.RunningComponentPhase
				}),
				mockCompObj(transCtx, comp2bName, func(comp *appsv1.Component) {
					comp.Status.Phase = appsv1.RunningComponentPhase
				}),
			}...)

			// try again
			err = transformer.Transform(transCtx, newDAG(graphCli, transCtx.Cluster))
			Expect(err).Should(BeNil())
		})

		It("template component - has no components instantiated", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyTemplate)

			// check the components created, no components should be instantiated from the template automatically
			Expect(transCtx.components).Should(HaveLen(3))
			Expect(transCtx.components[0].Name).Should(Equal(comp1aName))
			Expect(transCtx.components[1].Name).Should(Equal(comp2bName))
			Expect(transCtx.components[2].Name).Should(Equal(comp3aName))

			// mock first component status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp3aName)))

			// check other components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Equal(comp2bName))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("template component - has components instantiated", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyTemplate, func(f *testapps.MockClusterFactory) {
				f.AddComponent(fmt.Sprintf("%s-0", comp2aName), compDefName).
					AddComponent(fmt.Sprintf("%s-1", comp2aName), compDefName)
			})

			// check the components created
			Expect(transCtx.components).Should(HaveLen(5))
			Expect(transCtx.components[0].Name).Should(Equal(comp1aName))
			Expect(transCtx.components[1].Name).Should(HavePrefix(comp2aName))
			Expect(transCtx.components[2].Name).Should(HavePrefix(comp2aName))
			Expect(transCtx.components[3].Name).Should(Equal(comp2bName))
			Expect(transCtx.components[4].Name).Should(Equal(comp3aName))

			// mock first component status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(comp3aName)))

			// check other components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(3))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(HavePrefix(comp2aName), Equal(comp2bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})
	})

	Context("sharding orders", func() {
		It("w/o orders", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyNoOrders4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(4))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("w/ orders provision - has no predecessors", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})
			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// check the first two components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(HavePrefix(sharding1aName), HavePrefix(sharding1bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("w/ orders provision - has a predecessor not ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock first two components status as running and creating
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.CreatingComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// should have no components to update
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(0))
		})

		It("w/ orders provision - has a predecessor in DAG", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock one of first two components status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// should have one component to create
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(HavePrefix(sharding1bName))
			Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
		})

		It("w/ orders provision - all predecessors ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock first two components status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the last two components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(HavePrefix(sharding2aName), HavePrefix(sharding2bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}
		})

		It("w/ orders update - has no predecessors", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock first two components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// check the first component
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(HavePrefix(sharding1aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
		})

		It("w/ orders update - has a predecessor not ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.CreatingComponentPhase // not ready
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// should have no components to update
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(0))
		})

		It("w/ orders update - has a predecessor in DAG", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// should have one component to update
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(HavePrefix(sharding1aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
		})

		It("w/ orders update - all predecessors ready", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyDefault4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2aName, func(comp *appsv1.Component) {
						comp.Spec.Replicas = 2 // to update
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(HavePrefix(sharding2aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
		})

		It("w/ orders update - stop", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyStop4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding3aName, "", "")
			})

			// mock to stop all components
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding3aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			for i, sharding := range transCtx.shardings {
				transCtx.shardings[i].Template.Stop = ptr.To(true)
				for j := range transCtx.shardingComps[sharding.Name] {
					transCtx.shardingComps[sharding.Name][j].Stop = ptr.To(true)
				}
			}
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding2aName)))

			// should have the first component to update only
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(HavePrefix(sharding1aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
			Expect(comp.Spec.Stop).ShouldNot(BeNil())
			Expect(*comp.Spec.Stop).Should(BeTrue())
		})

		It("w/ orders update - stop the second component", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyStop4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding3aName, "", "")
			})

			// mock to stop all components and the first component has been stopped
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Spec.Stop = ptr.To(true)
						comp.Status.Phase = appsv1.StoppedComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding2aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding3aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)
			for i, sharding := range transCtx.shardings {
				transCtx.shardings[i].Template.Stop = ptr.To(true)
				for j := range transCtx.shardingComps[sharding.Name] {
					transCtx.shardingComps[sharding.Name][j].Stop = ptr.To(true)
				}
			}
			transCtx.OrigCluster.Generation += 1 // mock cluster spec update

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(And(ContainSubstring("retry later"), ContainSubstring(sharding3aName)))

			// should have the second component to update only
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(1))
			comp := objs[0].(*appsv1.Component)
			Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(HavePrefix(sharding2aName))
			Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
			Expect(comp.Spec.Stop).ShouldNot(BeNil())
			Expect(*comp.Spec.Stop).Should(BeTrue())
		})

		It("w/ orders provision & update - OOD", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyProvisionNUpdateOOD4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").
					AddSharding(sharding1bName, "", "").
					AddSharding(sharding2aName, "", "").
					AddSharding(sharding2bName, "", "")
			})

			// mock first two components status as running
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
					mockShardingCompObj(transCtx, sharding1bName, func(comp *appsv1.Component) {
						comp.Status.Phase = appsv1.RunningComponentPhase
					}),
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			// sharding2aName and sharding2bName are not ready (exist) when updating sharding1aName and sharding1bName
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the last two components under provisioning
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(Or(HavePrefix(sharding2aName), HavePrefix(sharding2bName)))
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
			}

			// mock last two components status as running
			reader.Objects = append(reader.Objects, []client.Object{
				mockShardingCompObj(transCtx, sharding2aName, func(comp *appsv1.Component) {
					comp.Status.Phase = appsv1.RunningComponentPhase
				}),
				mockShardingCompObj(transCtx, sharding2bName, func(comp *appsv1.Component) {
					comp.Status.Phase = appsv1.RunningComponentPhase
				}),
			}...)

			// try again
			err = transformer.Transform(transCtx, newDAG(graphCli, transCtx.Cluster))
			Expect(err).Should(BeNil())
		})
	})

	Context("component and sharding orders", func() {
		It("provision", func() {
			for _, suit := range []struct {
				topology                 string
				errMatcher               types.GomegaMatcher
				firstCreatedNameMatcher  types.GomegaMatcher
				secondCreatedNameMatcher types.GomegaMatcher
				mockObjects              func(*clusterTransformContext) []client.Object
			}{
				{
					topology:                 clusterTopologyCompNSharding,
					errMatcher:               ContainSubstring(sharding1aName),
					firstCreatedNameMatcher:  Equal(comp1aName),
					secondCreatedNameMatcher: HavePrefix(sharding1aName),
					mockObjects: func(transCtx *clusterTransformContext) []client.Object {
						return []client.Object{
							mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
								comp.Status.Phase = appsv1.RunningComponentPhase
							}),
						}
					},
				},
				{
					topology:                 clusterTopologyShardingNComp,
					errMatcher:               ContainSubstring(comp1aName),
					firstCreatedNameMatcher:  HavePrefix(sharding1aName),
					secondCreatedNameMatcher: Equal(comp1aName),
					mockObjects: func(transCtx *clusterTransformContext) []client.Object {
						return []client.Object{
							mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
								comp.Status.Phase = appsv1.RunningComponentPhase
							}),
						}
					},
				},
			} {
				By(suit.topology)
				transformer, transCtx, dag := newTransformerNCtx(suit.topology, func(f *testapps.MockClusterFactory) {
					f.AddSharding(sharding1aName, "", "")
				})
				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(err.Error()).Should(And(ContainSubstring("retry later"), suit.errMatcher))

				// check the first component
				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(1))
				for _, obj := range objs {
					comp := obj.(*appsv1.Component)
					Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(suit.firstCreatedNameMatcher)
					Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
				}

				// mock first component status as running
				reader := &appsutil.MockReader{Objects: suit.mockObjects(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				// try again and check the last component
				dag = newDAG(graphCli, transCtx.Cluster)
				err = transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				graphCli = transCtx.Client.(model.GraphClient)
				objs = graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(1))
				for _, obj := range objs {
					comp := obj.(*appsv1.Component)
					Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(suit.secondCreatedNameMatcher)
					Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
				}
			}
		})

		It("update", func() {
			for _, suit := range []struct {
				topology           string
				errMatcher         types.GomegaMatcher
				updatedNameMatcher types.GomegaMatcher
			}{
				{clusterTopologyCompNSharding, ContainSubstring(sharding1aName), Equal(comp1aName)},
				{clusterTopologyShardingNComp, ContainSubstring(comp1aName), HavePrefix(sharding1aName)},
			} {
				By(suit.topology)
				transformer, transCtx, dag := newTransformerNCtx(suit.topology, func(f *testapps.MockClusterFactory) {
					f.AddSharding(sharding1aName, "", "")
				})

				reader := &appsutil.MockReader{
					Objects: []client.Object{
						mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
							comp.Spec.Replicas = 2 // to update
							comp.Status.Phase = appsv1.RunningComponentPhase
						}),
						mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
							comp.Spec.Replicas = 2 // to update
							comp.Status.Phase = appsv1.RunningComponentPhase
						}),
					},
				}
				transCtx.Client = model.NewGraphClient(reader)
				transCtx.OrigCluster.Generation += 1 // mock cluster spec update

				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(err.Error()).Should(And(ContainSubstring("retry later"), suit.errMatcher))

				// check the updated component
				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(1))
				comp := objs[0].(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(suit.updatedNameMatcher)
				Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
			}
		})

		It("update - stop", func() {
			for _, suit := range []struct {
				topology           string
				errMatcher         types.GomegaMatcher
				updatedNameMatcher types.GomegaMatcher
			}{
				{clusterTopologyCompNSharding, ContainSubstring(sharding1aName), Equal(comp1aName)},
				{clusterTopologyShardingNComp, ContainSubstring(comp1aName), HavePrefix(sharding1aName)},
			} {
				By(suit.topology)
				transformer, transCtx, dag := newTransformerNCtx(suit.topology, func(f *testapps.MockClusterFactory) {
					f.AddSharding(sharding1aName, "", "").
						AddSharding(sharding2aName, "", "")
				})

				// mock to stop all components and shardings
				reader := &appsutil.MockReader{
					Objects: []client.Object{
						mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
							comp.Status.Phase = appsv1.RunningComponentPhase
						}),
						mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
							comp.Status.Phase = appsv1.RunningComponentPhase
						}),
					},
				}
				transCtx.Client = model.NewGraphClient(reader)
				for i := range transCtx.components {
					transCtx.components[i].Stop = ptr.To(true)
				}
				for i, sharding := range transCtx.shardings {
					transCtx.shardings[i].Template.Stop = ptr.To(true)
					for j := range transCtx.shardingComps[sharding.Name] {
						transCtx.shardingComps[sharding.Name][j].Stop = ptr.To(true)
					}
				}
				transCtx.OrigCluster.Generation += 1 // mock cluster spec update

				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(err.Error()).Should(And(ContainSubstring("retry later"), suit.errMatcher))

				// should have the first component to update only
				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(1))
				comp := objs[0].(*appsv1.Component)
				Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(suit.updatedNameMatcher)
				Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
				Expect(comp.Spec.Stop).ShouldNot(BeNil())
				Expect(*comp.Spec.Stop).Should(BeTrue())
			}
		})

		It("provision & update OOD", func() {
			for _, suit := range []struct {
				topology           string
				createdNameMatcher types.GomegaMatcher
				firstMockObjects   func(*clusterTransformContext) []client.Object
				secondMockObjects  func(*clusterTransformContext) []client.Object
			}{
				{
					topology:           clusterTopologyCompNShardingOOD,
					createdNameMatcher: HavePrefix(sharding1aName),
					firstMockObjects: func(transCtx *clusterTransformContext) []client.Object {
						return []client.Object{
							mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
								comp.Status.Phase = appsv1.RunningComponentPhase
							}),
						}
					},
					secondMockObjects: func(transCtx *clusterTransformContext) []client.Object {
						return []client.Object{
							mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
								comp.Status.Phase = appsv1.RunningComponentPhase
							}),
						}
					},
				},
				{
					topology:           clusterTopologyShardingNCompOOD,
					createdNameMatcher: Equal(comp1aName),
					firstMockObjects: func(transCtx *clusterTransformContext) []client.Object {
						return []client.Object{
							mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
								comp.Status.Phase = appsv1.RunningComponentPhase
							}),
						}
					},
					secondMockObjects: func(transCtx *clusterTransformContext) []client.Object {
						return []client.Object{
							mockCompObj(transCtx, comp1aName, func(comp *appsv1.Component) {
								comp.Status.Phase = appsv1.RunningComponentPhase
							}),
						}
					},
				},
			} {
				By(suit.topology)
				transformer, transCtx, dag := newTransformerNCtx(suit.topology, func(f *testapps.MockClusterFactory) {
					f.AddSharding(sharding1aName, "", "")
				})

				// mock first component status as running
				reader := &appsutil.MockReader{Objects: suit.firstMockObjects(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				// sharding1aName(comp1aName) is not ready (exist) when updating comp1aName(sharding1aName)
				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				// check another component under provisioning
				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(1))
				for _, obj := range objs {
					comp := obj.(*appsv1.Component)
					Expect(component.ShortName(transCtx.Cluster.Name, comp.Name)).Should(suit.createdNameMatcher)
					Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
				}

				// mock another component status as running
				reader.Objects = append(reader.Objects, suit.secondMockObjects(transCtx)...)

				// try again
				err = transformer.Transform(transCtx, newDAG(graphCli, transCtx.Cluster))
				Expect(err).Should(BeNil())
			}
		})
	})

	Context("sharding components", func() {
		DescribeTable("resolve instance scheduling placeholders", func(topLevel string) {
			clusterDef.Spec.Topologies = []appsv1.ClusterTopology{{
				Name:      clusterTopologyNoOrders4Sharding,
				Shardings: []appsv1.ClusterTopologySharding{{Name: sharding1aName, ShardingDef: shardingDefName}},
			}}
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyNoOrders4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").SetShards(2)
				tpl := &f.GetObject().Spec.Shardings[0].Template
				tpl.Replicas = 4
				switch topLevel {
				case "component":
					tpl.SchedulingPolicy = shardSchedulingPolicyForTest("")
				case "cluster":
					f.SetSchedulingPolicy(shardSchedulingPolicyForTest(""))
				case "node affinity":
					tpl.SchedulingPolicy = &appsv1.SchedulingPolicy{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}}
				case "selectors without placeholders":
					tpl.SchedulingPolicy = shardSelectorsWithoutPlaceholdersForTest()
				}
				pairReplicas, explicitReplicas := int32(2), int32(1)
				tpl.Instances = []appsv1.InstanceTemplate{
					{Name: "pair", Replicas: &pairReplicas, SchedulingPolicy: shardSchedulingPolicyForTest("")},
					{Name: "explicit", Replicas: &explicitReplicas, SchedulingPolicy: shardSchedulingPolicyForTest("other-component")},
				}
			})
			original := transCtx.Cluster.DeepCopy()
			reader := &appsutil.MockReader{Objects: []client.Object{transCtx.Cluster}}
			graphCli := model.NewGraphClient(reader)
			transCtx.Client = graphCli
			Expect(transformer.Transform(transCtx, dag)).Should(Succeed())
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(objs).Should(HaveLen(2))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())
				compName := comp.Labels[constant.KBAppComponentLabelKey]
				Expect(comp.Spec.Instances[0].SchedulingPolicy).Should(Equal(shardSchedulingPolicyForTest(compName)))
				Expect(comp.Spec.Instances[1].SchedulingPolicy).Should(Equal(shardSchedulingPolicyForTest("other-component")))
				if topLevel == "component" || topLevel == "cluster" {
					Expect(comp.Spec.SchedulingPolicy).Should(Equal(shardSchedulingPolicyForTest(compName)))
				} else {
					Expect(comp.Spec.SchedulingPolicy).Should(Equal(original.Spec.Shardings[0].Template.SchedulingPolicy))
				}

				By("checking the effective instance scheduling policies")
				expectShardInstanceSchedulingForTest(comp, graphCli)

				// Model existing Components created before the fix.
				running := comp.DeepCopy()
				running.Spec.Instances[0].SchedulingPolicy = shardSchedulingPolicyForTest("")
				reader.Objects = append(reader.Objects, running)
			}
			Expect(transCtx.Cluster.Spec).Should(Equal(original.Spec))

			By("repairing existing Components during a Cluster update")
			transCtx.Cluster.Generation++
			transCtx.OrigCluster = transCtx.Cluster.DeepCopy()
			normalizeTransformContext(transCtx)
			dag = newDAG(graphCli, transCtx.Cluster)
			Expect(transformer.Transform(transCtx, dag)).Should(Succeed())
			objs = graphCli.FindAll(dag, &appsv1.Component{})
			Expect(objs).Should(HaveLen(2))
			for i, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(graphCli.IsAction(dag, comp, model.ActionUpdatePtr())).Should(BeTrue())
				Expect(comp.Spec.Instances[0].SchedulingPolicy).Should(Equal(shardSchedulingPolicyForTest(comp.Labels[constant.KBAppComponentLabelKey])))
				reader.Objects[i+1] = comp.DeepCopy()
			}

			By("repeating reconciliation without changing the desired policies")
			normalizeTransformContext(transCtx)
			dag = newDAG(graphCli, transCtx.Cluster)
			Expect(transformer.Transform(transCtx, dag)).Should(Succeed())
			Expect(graphCli.FindAll(dag, &appsv1.Component{})).Should(BeEmpty())
		},
			Entry("with a component policy", "component"),
			Entry("with an inherited cluster policy", "cluster"),
			Entry("without a top-level policy", "none"),
			Entry("with only top-level node affinity", "node affinity"),
			Entry("with nil or expression-only selectors", "selectors without placeholders"),
		)

		It("shard pod anti-affinity", func() {
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyNoOrders4Sharding, func(f *testapps.MockClusterFactory) {
				f.AddAnnotations(constant.ShardPodAntiAffinityAnnotationKey, strings.Join([]string{sharding1bName, sharding2aName}, ",")).
					AddSharding(sharding1aName, "", "").SetShards(2).
					AddSharding(sharding1bName, "", "").SetShards(2).
					AddSharding(sharding2aName, "", "").SetShards(2).
					AddSharding(sharding2bName, "", "").SetShards(2)
			})
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			// check the components
			graphCli := transCtx.Client.(model.GraphClient)
			objs := graphCli.FindAll(dag, &appsv1.Component{})
			Expect(len(objs)).Should(Equal(8))
			for _, obj := range objs {
				comp := obj.(*appsv1.Component)
				Expect(graphCli.IsAction(dag, comp, model.ActionCreatePtr())).Should(BeTrue())

				shardingName := comp.Labels[constant.KBAppShardingNameLabelKey]
				compName := comp.Labels[constant.KBAppComponentLabelKey]
				if shardingName == sharding1aName || shardingName == sharding2bName {
					Expect(comp.Spec.SchedulingPolicy).Should(BeNil())
				} else {
					Expect(comp.Spec.SchedulingPolicy).ShouldNot(BeNil())
					Expect(comp.Spec.SchedulingPolicy.Affinity).ShouldNot(BeNil())
					Expect(comp.Spec.SchedulingPolicy.Affinity.PodAntiAffinity).ShouldNot(BeNil())
					Expect(comp.Spec.SchedulingPolicy.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution).Should(HaveLen(1))
					term := comp.Spec.SchedulingPolicy.Affinity.PodAntiAffinity.RequiredDuringSchedulingIgnoredDuringExecution[0]
					Expect(term.LabelSelector.MatchLabels).Should(HaveKeyWithValue(constant.KBAppShardingNameLabelKey, shardingName))
					Expect(term.LabelSelector.MatchLabels).Should(HaveKeyWithValue(constant.KBAppComponentLabelKey, compName))
					Expect(term.TopologyKey).Should(Equal(corev1.LabelHostname))
				}
			}
		})
	})

	Context("testing component merge functionality", func() {
		var (
			oldCompObj *appsv1.Component
			newCompObj *appsv1.Component
		)

		BeforeEach(func() {
			// Initialize a base component
			oldCompObj = &appsv1.Component{
				Spec: appsv1.ComponentSpec{
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("1"),
							corev1.ResourceMemory: resource.MustParse("1Gi"),
						},
						Requests: corev1.ResourceList{
							corev1.ResourceCPU:    resource.MustParse("500m"),
							corev1.ResourceMemory: resource.MustParse("512Mi"),
						},
					},
				},
			}
			newCompObj = oldCompObj.DeepCopy()
		})

		It("should return nil when no changes are made", func() {
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil())
		})

		It("should detect annotation changes", func() {
			newCompObj.Annotations = map[string]string{"key": "value"}
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Annotations).To(HaveKeyWithValue("key", "value"))
		})

		It("should detect label changes", func() {
			newCompObj.Labels = map[string]string{"app": "test"}
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Labels).To(HaveKeyWithValue("app", "test"))
		})

		It("should detect resource changes", func() {
			// Change CPU resource
			newCompObj.Spec.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("2")
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Spec.Resources.Limits[corev1.ResourceCPU]).To(Equal(resource.MustParse("2")))
		})

		It("should detect VolumeClaimTemplate changes", func() {
			// Add a volume claim template
			newCompObj.Spec.VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{
				{
					Name: "app-data",
					Spec: corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("1Gi"),
							},
						},
					},
				},
			}
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Spec.VolumeClaimTemplates).To(HaveLen(1))
		})

		It("should not inherit the restore annotation when the component has finished the restore", func() {
			oldCompObj.Annotations = map[string]string{constant.RestoreDoneAnnotationKey: "true"}
			newCompObj.Annotations = map[string]string{
				constant.RestoreFromBackupAnnotationKey: `{"shard":{"name":"test-backup"}}`,
			}
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil())
		})

		It("should inherit the restore annotation when the restore is not done", func() {
			oldCompObj.Annotations = map[string]string{}
			newCompObj.Annotations = map[string]string{
				constant.RestoreFromBackupAnnotationKey: `{"shard":{"name":"test-backup"}}`,
			}
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Annotations).To(HaveKey(constant.RestoreFromBackupAnnotationKey))
		})

		It("should normalize CPU resources", func() {
			// 1000m is equivalent to 1
			oldCompObj.Spec.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("1")
			newCompObj.Spec.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("1000m")
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil()) // No change after normalization
		})

		It("should normalize memory resources", func() {
			// 1024Mi is equivalent to 1Gi
			oldCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1Gi")
			newCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1024Mi")
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil()) // No change after normalization

			// 1536.5Mi is equivalent to 1611137024, and 1611137026 = 1611137024 + 2
			oldCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1611137024")
			newCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1536.5Mi")
			result = copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil())

			oldCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1611137026")
			newCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1536.5Mi")
			result = copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())

			oldCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1.5Gi")
			newCompObj.Spec.Resources.Limits[corev1.ResourceMemory] = resource.MustParse("1.512Gi")
			result = copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
		})

		It("should handle nil resource limits", func() {
			oldCompObj.Spec.Resources.Limits = nil
			newCompObj.Spec.Resources.Limits = nil
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil())
		})

		It("should handle nil resource requests", func() {
			oldCompObj.Spec.Resources.Requests = nil
			newCompObj.Spec.Resources.Requests = nil
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil())
		})

		It("should detect changes when adding limits", func() {
			oldCompObj.Spec.Resources.Limits = nil
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Spec.Resources.Limits).NotTo(BeNil())
		})

		It("should detect changes in VolumeClaimTemplate storage requests", func() {
			vct := appsv1.PersistentVolumeClaimTemplate{
				Name: "app-data",
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("1Gi"),
						},
					},
				},
			}

			oldCompObj.Spec.VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{vct}
			newCompObj.Spec.VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{*vct.DeepCopy()}
			newCompObj.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] =
				resource.MustParse("2Gi")
			// Change storage request
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]).
				To(Equal(resource.MustParse("2Gi")))
		})

		It("should normalize storage resources in VolumeClaimTemplates", func() {
			vct := appsv1.PersistentVolumeClaimTemplate{
				Name: "app-data",
				Spec: corev1.PersistentVolumeClaimSpec{
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("1Gi"),
						},
					},
				},
			}
			oldCompObj.Spec.VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{vct}
			newCompObj.Spec.VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{*vct.DeepCopy()}

			// 1536Mi is equivalent to 1.5Gi
			oldCompObj.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] =
				resource.MustParse("1.5Gi")
			newCompObj.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] =
				resource.MustParse("1536Mi")
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil()) // No change after normalization
		})

		It("should handle zero resource values", func() {
			oldCompObj.Spec.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("0")
			newCompObj.Spec.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("0m")

			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).To(BeNil()) // No change after normalization
		})

		It("should handle non-standard resource types", func() {
			customResource := "example.com/custom-resource"
			oldCompObj.Spec.Resources.Limits[corev1.ResourceName(customResource)] = resource.MustParse("5")
			newCompObj.Spec.Resources.Limits[corev1.ResourceName(customResource)] = resource.MustParse("10")
			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Spec.Resources.Limits[corev1.ResourceName(customResource)]).
				To(Equal(resource.MustParse("10")))
		})

		It("should detect all changes when multiple fields change", func() {
			newCompObj.Labels = map[string]string{"app": "test"}
			newCompObj.Spec.Resources.Limits[corev1.ResourceCPU] = resource.MustParse("2")
			newCompObj.Spec.Replicas = 3

			result := copyAndMergeComponent(oldCompObj, newCompObj)
			Expect(result).NotTo(BeNil())
			Expect(result.Labels).To(HaveKeyWithValue("app", "test"))
			Expect(result.Spec.Resources.Limits[corev1.ResourceCPU]).To(Equal(resource.MustParse("2")))
			Expect(result.Spec.Replicas).To(Equal(int32(3)))
		})
	})

	Context("sharding lifecycle actions", func() {
		var (
			transformer graph.Transformer
			transCtx    *clusterTransformContext
			dag         *graph.DAG
			actionDone  bool
		)

		BeforeEach(func() {
			actionDone = false
			transformer, transCtx, dag = newTransformerNCtx(clusterTopologyShardingOnly, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, shardingDefName, compDefName)
			})
			transCtx.shardingDefs = map[string]*appsv1.ShardingDefinition{
				shardingDefName: testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject(),
			}
			transCtx.componentDefs = map[string]*appsv1.ComponentDefinition{
				compDefName: testapps.NewComponentDefinitionFactory(compDefName).GetObject(),
			}
		})

		mockShardingAction := func(name string) *appsv1.ShardingAction {
			return &appsv1.ShardingAction{
				Action: *testapps.NewLifecycleAction(name),
			}
		}

		mockShardCompWithPod := func(phase appsv1.ComponentPhase, annotation map[string]string) (*appsv1.Component, *corev1.Pod) {
			shardComp := mockShardingCompObj(transCtx, sharding1aName, func(comp *appsv1.Component) {
				comp.Status.Phase = phase
				comp.Annotations = annotation
			})
			shortName, _ := component.ShortName(transCtx.Cluster.Name, shardComp.Name)
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: testCtx.DefaultNamespace,
					Name:      fmt.Sprintf("%s-0", constant.GenerateWorkloadNamePattern(transCtx.Cluster.Name, shortName)),
					Labels: map[string]string{
						constant.AppManagedByLabelKey:   constant.AppName,
						constant.AppInstanceLabelKey:    transCtx.Cluster.Name,
						constant.KBAppComponentLabelKey: shortName,
					},
				},
			}
			return shardComp, pod
		}

		mockKBAgent := func(actionName string) {
			testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
				recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
					if req.Action == "udf-"+actionName {
						actionDone = true
					}
					return kbagentproto.ActionResponse{}, nil
				}).AnyTimes()
			})
		}

		mockKBAgentWithError := func(actionName string) {
			testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
				recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
					if req.Action == "udf-"+actionName {
						return kbagentproto.ActionResponse{}, fmt.Errorf("action call error")
					}
					return kbagentproto.ActionResponse{}, nil
				}).AnyTimes()
			})
		}

		Context("custom actions", func() {
			It("sharding lifecycle actions", func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PostProvision: mockShardingAction("shard-post-provision"),
					PreTerminate:  mockShardingAction("shard-pre-terminate"),
					ShardAdd:      mockShardingAction("shard-add"),
					ShardRemove:   mockShardingAction("shard-remove"),
				}

				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())

				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(1))
				comp := objs[0].(*appsv1.Component)
				Expect(len(comp.Spec.CustomActions)).Should(Equal(4))
				Expect(comp.Spec.CustomActions[0].Name).Should(Equal(shardingPostProvisionAction))
				Expect(comp.Spec.CustomActions[1].Name).Should(Equal(shardingPreTerminateAction))
				Expect(comp.Spec.CustomActions[2].Name).Should(Equal(shardingAddShardAction))
				Expect(comp.Spec.CustomActions[3].Name).Should(Equal(shardingRemoveShardAction))
			})
		})

		Context("post-provision", func() {
			BeforeEach(func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PostProvision: mockShardingAction("post-provision"),
				}
			})

			It("pending", func() {
				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())

				Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey(sharding1aName))
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.ShardingDef).Should(Equal(shardingDefName))
				Expect(status.PostProvision).ShouldNot(BeNil())
				Expect(status.PostProvision.Phase).Should(Equal(appsv1.LifecycleActionPending))
				Expect(status.PostProvision.StartTime).ShouldNot(BeNil())
				Expect(status.PostProvision.CompletionTime).Should(BeNil())
			})

			It("not defined", func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = nil

				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey(sharding1aName))
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.ShardingDef).Should(Equal(shardingDefName))
				Expect(status.PostProvision).ShouldNot(BeNil())
				Expect(status.PostProvision.Phase).Should(Equal(appsv1.LifecycleActionSkipped))
				Expect(status.PostProvision.StartTime).ShouldNot(BeNil())
				Expect(status.PostProvision.CompletionTime).ShouldNot(BeNil())
			})

			It("succeed", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgent(shardingPostProvisionAction)

				By("trigger the post-provision action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())

				By("check the post-provision action status")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PostProvision.Phase).Should(Equal(appsv1.LifecycleActionPending))

				By("check the post-provision action is not done")
				Expect(actionDone).Should(BeFalse())

				By("trigger the post-provision action second time")
				err = transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the post-provision action status as succeeded")
				status = transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PostProvision.Phase).Should(Equal(appsv1.LifecycleActionSucceeded))
				Expect(status.PostProvision.CompletionTime).ShouldNot(BeNil())

				By("check the post-provision action is done")
				Expect(actionDone).Should(BeTrue())
			})

			It("error", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgentWithError(shardingPostProvisionAction)

				By("trigger the post-provision action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())

				By("check the post-provision action status")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PostProvision.Phase).Should(Equal(appsv1.LifecycleActionPending))

				By("check the post-provision action is not done")
				Expect(actionDone).Should(BeFalse())

				By("trigger the post-provision action second time")
				err = transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())

				By("check the post-provision action status as failed")
				status = transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PostProvision.Phase).Should(Equal(appsv1.LifecycleActionFailed))
				Expect(status.PostProvision.CompletionTime).Should(BeNil())

				By("check the post-provision action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})
		})

		Context("pre-terminate", func() {
			BeforeEach(func() {
				transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
					sharding1aName: {
						ShardingDef: shardingDefName,
					},
				}
				transCtx.shardings = nil
				transCtx.shardingDefs = nil
			})

			It("not defined", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardingDef := testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject()
				shardingDef.Spec.LifecycleActions = nil
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod, shardingDef}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgent(shardingPreTerminateAction)

				By("trigger the pre-terminate action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the pre-terminate action status as succeeded")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PreTerminate).ShouldNot(BeNil())
				Expect(status.PreTerminate.Phase).Should(Equal(appsv1.LifecycleActionSkipped))
				Expect(status.PreTerminate.StartTime).ShouldNot(BeNil())
				Expect(status.PreTerminate.CompletionTime).ShouldNot(BeNil())

				By("check the pre-terminate action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})

			It("succeed", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardingDef := testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject()
				shardingDef.Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PreTerminate: mockShardingAction("pre-terminate"),
				}
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod, shardingDef}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgent(shardingPreTerminateAction)

				By("trigger the pre-terminate action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the pre-terminate action status as succeeded")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PreTerminate).ShouldNot(BeNil())
				Expect(status.PreTerminate.Phase).Should(Equal(appsv1.LifecycleActionSucceeded))
				Expect(status.PreTerminate.StartTime).ShouldNot(BeNil())
				Expect(status.PreTerminate.CompletionTime).ShouldNot(BeNil())

				By("check the pre-terminate action is done")
				Expect(actionDone).Should(BeTrue())
			})

			It("error", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardingDef := testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject()
				shardingDef.Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PreTerminate: mockShardingAction("pre-terminate"),
				}
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod, shardingDef}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgentWithError(shardingPreTerminateAction)

				By("trigger the pre-terminate action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())

				By("check the pre-terminate action status as failed")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PreTerminate).ShouldNot(BeNil())
				Expect(status.PreTerminate.Phase).Should(Equal(appsv1.LifecycleActionFailed))
				Expect(status.PreTerminate.StartTime).ShouldNot(BeNil())
				Expect(status.PreTerminate.CompletionTime).Should(BeNil())

				By("check the pre-terminate action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})

			It("post-provision - succeed", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardingDef := testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject()
				shardingDef.Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PostProvision: mockShardingAction("post-provision"),
					PreTerminate:  mockShardingAction("pre-terminate"),
				}
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod, shardingDef}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				By("mock post-provision action succeeded")
				transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
					sharding1aName: {
						ShardingDef: shardingDefName,
						PostProvision: &appsv1.LifecycleActionStatus{
							Phase: appsv1.LifecycleActionSucceeded,
						},
					},
				}

				mockKBAgent(shardingPreTerminateAction)

				By("trigger the pre-terminate action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the pre-terminate action status as succeeded")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PreTerminate).ShouldNot(BeNil())
				Expect(status.PreTerminate.Phase).Should(Equal(appsv1.LifecycleActionSucceeded))
				Expect(status.PreTerminate.StartTime).ShouldNot(BeNil())
				Expect(status.PreTerminate.CompletionTime).ShouldNot(BeNil())

				By("check the pre-terminate action is done")
				Expect(actionDone).Should(BeTrue())
			})

			It("post-provision - pending", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardingDef := testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject()
				shardingDef.Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PostProvision: mockShardingAction("post-provision"),
					PreTerminate:  mockShardingAction("pre-terminate"),
				}
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod, shardingDef}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				By("mock post-provision action pending")
				transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
					sharding1aName: {
						ShardingDef: shardingDefName,
						PostProvision: &appsv1.LifecycleActionStatus{
							Phase: appsv1.LifecycleActionPending,
						},
					},
				}

				mockKBAgent(shardingPreTerminateAction)

				By("trigger the pre-terminate action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the pre-terminate action status as skipped")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PreTerminate).ShouldNot(BeNil())
				Expect(status.PreTerminate.Phase).Should(Equal(appsv1.LifecycleActionSkipped))
				Expect(status.PreTerminate.StartTime).ShouldNot(BeNil())
				Expect(status.PreTerminate.CompletionTime).ShouldNot(BeNil())

				By("check the pre-terminate action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})

			It("post-provision - fail", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardingDef := testapps.NewShardingDefinitionFactory(shardingDefName, compDefName).GetObject()
				shardingDef.Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					PostProvision: mockShardingAction("post-provision"),
					PreTerminate:  mockShardingAction("pre-terminate"),
				}
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod, shardingDef}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				By("mock post-provision action failed")
				transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
					sharding1aName: {
						ShardingDef: shardingDefName,
						PostProvision: &appsv1.LifecycleActionStatus{
							Phase: appsv1.LifecycleActionFailed,
						},
					},
				}

				mockKBAgent(shardingPreTerminateAction)

				By("trigger the pre-terminate action")
				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the pre-terminate action status as skipped")
				status := transCtx.Cluster.Status.Shardings[sharding1aName]
				Expect(status.PreTerminate).ShouldNot(BeNil())
				Expect(status.PreTerminate.Phase).Should(Equal(appsv1.LifecycleActionSkipped))
				Expect(status.PreTerminate.StartTime).ShouldNot(BeNil())
				Expect(status.PreTerminate.CompletionTime).ShouldNot(BeNil())

				By("check the pre-terminate action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})
		})

		Context("shard-add", func() {
			BeforeEach(func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd: mockShardingAction("shard-add"),
				}
			})

			It("annotation", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				shardSpec := transCtx.shardingCompsWithTpl[sharding1aName][""][0].DeepCopy()
				shardSpec.Name = "test"
				transCtx.shardingCompsWithTpl[sharding1aName][""] = append(transCtx.shardingCompsWithTpl[sharding1aName][""], shardSpec)
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(len(objs)).Should(Equal(2))
				for _, obj := range objs {
					comp := obj.(*appsv1.Component)
					if comp.Name == component.FullName(transCtx.Cluster.Name, "test") {
						Expect(comp.Annotations[shardingAddShardKey]).ShouldNot(BeEmpty())
					}
				}
			})

			DescribeTable("persists a successful blocking shard-add", func(replicas int32) {
				// Keep the update path active on both passes, even when the shard is up to date.
				transCtx.Cluster.UID = "test-uid"
				transCtx.Cluster.Generation = 2
				transCtx.Cluster.Status.ObservedGeneration = 1
				transCtx.OrigCluster = transCtx.Cluster.DeepCopy()
				_, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, nil)
				shards, err := (&clusterShardingHandler{}).protoComps(transCtx, sharding1aName, nil)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(shards).Should(HaveLen(1))
				shard := shards[0]
				shard.Status.Phase = appsv1.RunningComponentPhase
				shard.Annotations[shardingAddShardKey] = "pending"
				transCtx.shardingCompsWithTpl[sharding1aName][""][0].Replicas = replicas

				reader := &appsutil.MockReader{Objects: []client.Object{shard.DeepCopy(), pod}}
				graphCli := model.NewGraphClient(reader)
				transCtx.Client = graphCli
				mockKBAgent(shardingAddShardAction)
				Expect(transformer.Transform(transCtx, dag)).Should(Succeed())
				Expect(actionDone).Should(BeTrue())
				Expect(graphCli.IsAction(dag, shard, model.ActionUpdatePtr())).Should(BeTrue())
				Expect(reader.Objects[0]).Should(Equal(shard))
				vertex := graphCli.FindMatchedVertex(dag, shard).(*model.ObjectVertex)
				Expect(vertex.OriObj).Should(Equal(shard))
				updated := vertex.Obj.(*appsv1.Component)
				Expect(updated.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
				Expect(updated.Spec.Replicas).Should(Equal(replicas))

				By("reconciling the written Component without calling shard-add again")
				reader.Objects[0] = updated.DeepCopy()
				actionDone = false
				dag = newDAG(graphCli, transCtx.Cluster)
				Expect(transformer.Transform(transCtx, dag)).Should(Succeed())
				Expect(actionDone).Should(BeFalse())
				Expect(graphCli.FindAll(dag, &appsv1.Component{})).Should(BeEmpty())
			}, Entry("with only the add marker changed", int32(1)), Entry("with a replica change", int32(2)))

			DescribeTable("serial updates during shard add", func(phase appsv1.ComponentPhase, fail bool) {
				transCtx.shardingDefs[shardingDefName].Spec.UpdateStrategy = ptr.To(appsv1.SerialStrategy)
				shard, pod := mockShardCompWithPod(phase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
					shardingAddShardKey:         "pending",
				})
				shard.Generation, shard.Status.ObservedGeneration = 1, 1
				spec := transCtx.shardingCompsWithTpl[sharding1aName][""][0]
				spec.Replicas = shard.Spec.Replicas + 1
				other := spec.DeepCopy()
				other.Name = "aaa"
				transCtx.shardingCompsWithTpl[sharding1aName][""] = []*appsv1.ClusterComponentSpec{other, spec}
				existing := shard.DeepCopy()
				existing.Name = component.FullName(transCtx.Cluster.Name, other.Name)
				existing.Status.Phase = appsv1.RunningComponentPhase
				delete(existing.Annotations, shardingAddShardKey)
				cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{existing, shard, pod}})
				transCtx.Client = cli
				if fail {
					mockKBAgentWithError(shardingAddShardAction)
					Expect(transformer.Transform(transCtx, dag)).To(MatchError(ContainSubstring("action call error")))
					Expect(cli.FindAll(dag, &appsv1.Component{})).To(HaveLen(1))
				} else {
					mockKBAgent(shardingAddShardAction)
					Expect(transformer.Transform(transCtx, dag)).To(Succeed())
					Expect(actionDone).To(BeTrue())
					deferred := cli.FindMatchedVertex(dag, shard).(*model.ObjectVertex).Obj.(*appsv1.Component)
					Expect(deferred.Annotations).NotTo(HaveKey(shardingAddShardKey))
					Expect(deferred.Spec.Replicas).To(Equal(shard.Spec.Replicas))
				}
				target := existing
				if phase == appsv1.CreatingComponentPhase {
					target = shard
				}
				updated := cli.FindMatchedVertex(dag, target).(*model.ObjectVertex).Obj.(*appsv1.Component)
				Expect(updated.Spec.Replicas).To(Equal(spec.Replicas))
				if target == shard {
					Expect(updated.Annotations).To(HaveKeyWithValue(shardingAddShardKey, "pending"))
				}
			},
				Entry("allows a correction on the creating shard", appsv1.CreatingComponentPhase, true),
				Entry("keeps normal shard order when both are running", appsv1.RunningComponentPhase, true),
				Entry("persists a successful add even when the spec update is deferred", appsv1.RunningComponentPhase, false),
			)

			It("error", func() {
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
					shardingAddShardKey:         "test",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgentWithError(shardingAddShardAction)

				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())

				By("check the shard-add action status as failed")
				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(objs).Should(HaveLen(1))
				comp := objs[0].(*appsv1.Component)
				Expect(comp.Annotations).Should(HaveKeyWithValue(shardingAddShardKey, "test"))

				By("check the shard-add action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})
		})

		Context("shard-remove", func() {
			BeforeEach(func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardRemove: mockShardingAction("shard-remove"),
				}
			})

			It("succeed", func() {
				transCtx.shardingCompsWithTpl[sharding1aName][""] = nil
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgent(shardingRemoveShardAction)

				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the shard being deleted")
				walk := func(vertex graph.Vertex) error {
					node, ok := vertex.(*model.ObjectVertex)
					Expect(ok).Should(BeTrue())
					if reflect.TypeOf(node.Obj).AssignableTo(reflect.TypeOf(&appsv1.Component{})) {
						Expect(*node.Action).Should(BeElementOf(model.DELETE, model.UPDATE))
					}
					return nil
				}
				Expect(dag.WalkReverseTopoOrder(walk, nil)).Should(BeNil())

				By("check the shard-remove action is done")
				Expect(actionDone).Should(BeTrue())
			})

			It("error", func() {
				transCtx.shardingCompsWithTpl[sharding1aName][""] = nil
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgentWithError(shardingRemoveShardAction)

				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())

				By("check the shard is not deleted")
				graphCli := transCtx.Client.(model.GraphClient)
				objs := graphCli.FindAll(dag, &appsv1.Component{})
				Expect(objs).Should(HaveLen(0))

				By("check the shard-remove action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})

			It("shard-add - succeed", func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd:    mockShardingAction("shard-add"),
					ShardRemove: mockShardingAction("shard-remove"),
				}

				transCtx.shardingCompsWithTpl[sharding1aName][""] = nil
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgent(shardingRemoveShardAction)

				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the shard being deleted")
				walk := func(vertex graph.Vertex) error {
					node, ok := vertex.(*model.ObjectVertex)
					Expect(ok).Should(BeTrue())
					if reflect.TypeOf(node.Obj).AssignableTo(reflect.TypeOf(&appsv1.Component{})) {
						Expect(*node.Action).Should(BeElementOf(model.DELETE, model.UPDATE))
					}
					return nil
				}
				Expect(dag.WalkReverseTopoOrder(walk, nil)).Should(BeNil())

				By("check the shard-remove action is done")
				Expect(actionDone).Should(BeTrue())
			})

			It("shard-add - pending or failed", func() {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd:    mockShardingAction("shard-add"),
					ShardRemove: mockShardingAction("shard-remove"),
				}

				transCtx.shardingCompsWithTpl[sharding1aName][""] = nil
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
					shardingAddShardKey:         "test",
				})
				reader := &appsutil.MockReader{Objects: func(transCtx *clusterTransformContext) []client.Object {
					return []client.Object{shardComp, pod}
				}(transCtx)}
				transCtx.Client = model.NewGraphClient(reader)

				mockKBAgent(shardingRemoveShardAction)

				err := transformer.Transform(transCtx, dag)
				Expect(err).Should(BeNil())

				By("check the shard being deleted")
				walk := func(vertex graph.Vertex) error {
					node, ok := vertex.(*model.ObjectVertex)
					Expect(ok).Should(BeTrue())
					if reflect.TypeOf(node.Obj).AssignableTo(reflect.TypeOf(&appsv1.Component{})) {
						Expect(*node.Action).Should(BeElementOf(model.DELETE, model.UPDATE))
					}
					return nil
				}
				Expect(dag.WalkReverseTopoOrder(walk, nil)).Should(BeNil())

				By("check the shard-remove action is NOT done")
				Expect(actionDone).Should(BeFalse())
			})
		})
	})
})
