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
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"time"

	"github.com/go-logr/logr"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/golang/mock/gomock"
	"github.com/onsi/gomega/types"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloadsv1 "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/instancetemplate"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	ictrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	kbagentproto "github.com/apecloud/kubeblocks/pkg/kbagent/proto"
	kbagentservice "github.com/apecloud/kubeblocks/pkg/kbagent/service"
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
			policy := func(compName string) *appsv1.SchedulingPolicy {
				term := corev1.PodAffinityTerm{
					TopologyKey: corev1.LabelHostname,
					LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
						constant.KBAppComponentLabelKey: compName,
					}},
				}
				return &appsv1.SchedulingPolicy{Affinity: &corev1.Affinity{
					PodAffinity: &corev1.PodAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{*term.DeepCopy()},
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 50, PodAffinityTerm: *term.DeepCopy()}},
					},
					PodAntiAffinity: &corev1.PodAntiAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution:  []corev1.PodAffinityTerm{*term.DeepCopy()},
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 50, PodAffinityTerm: *term.DeepCopy()}},
					},
				}}
			}
			transformer, transCtx, dag := newTransformerNCtx(clusterTopologyShardingOnly, func(f *testapps.MockClusterFactory) {
				f.AddSharding(sharding1aName, "", "").SetShards(2)
				tpl := &f.GetObject().Spec.Shardings[0].Template
				tpl.Replicas = 4
				switch topLevel {
				case "component":
					tpl.SchedulingPolicy = policy("")
				case "cluster":
					f.SetSchedulingPolicy(policy(""))
				case "node affinity":
					tpl.SchedulingPolicy = &appsv1.SchedulingPolicy{Affinity: &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{}}}
				case "selectors without placeholders":
					tpl.SchedulingPolicy = &appsv1.SchedulingPolicy{Affinity: &corev1.Affinity{PodAntiAffinity: &corev1.PodAntiAffinity{
						RequiredDuringSchedulingIgnoredDuringExecution: []corev1.PodAffinityTerm{{TopologyKey: corev1.LabelHostname}},
						PreferredDuringSchedulingIgnoredDuringExecution: []corev1.WeightedPodAffinityTerm{{Weight: 50, PodAffinityTerm: corev1.PodAffinityTerm{
							TopologyKey: corev1.LabelHostname,
							LabelSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{
								{Key: constant.KBAppComponentLabelKey, Operator: metav1.LabelSelectorOpExists},
							}},
						}}},
					}}}
				}
				tpl.Instances = []appsv1.InstanceTemplate{
					{Name: "pair", Replicas: ptr.To[int32](2), SchedulingPolicy: policy("")},
					{Name: "explicit", Replicas: ptr.To[int32](1), SchedulingPolicy: policy("other-component")},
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
				Expect(comp.Spec.Instances[0].SchedulingPolicy).Should(Equal(policy(compName)))
				Expect(comp.Spec.Instances[1].SchedulingPolicy).Should(Equal(policy("other-component")))
				if topLevel == "component" || topLevel == "cluster" {
					Expect(comp.Spec.SchedulingPolicy).Should(Equal(policy(compName)))
				} else {
					Expect(comp.Spec.SchedulingPolicy).Should(Equal(original.Spec.Shardings[0].Template.SchedulingPolicy))
				}

				By("checking the effective instance Pod templates")
				compDef := testapps.NewComponentDefinitionFactory(comp.Spec.CompDef).SetRuntime(nil).GetObject()
				synthesized, err := component.BuildSynthesizedComponent(ctx, graphCli, compDef, comp)
				Expect(err).ShouldNot(HaveOccurred())
				its, err := component.BuildInstanceSet(synthesized, compDef)
				Expect(err).ShouldNot(HaveOccurred())
				itsExt, err := instancetemplate.BuildInstanceSetExt(its, nil)
				Expect(err).ShouldNot(HaveOccurred())
				for _, tpl := range instancetemplate.BuildInstanceTemplateExt(itsExt) {
					switch tpl.Name {
					case "pair":
						Expect(tpl.Spec.Affinity).Should(Equal(policy(compName).Affinity))
					case "explicit":
						Expect(tpl.Spec.Affinity).Should(Equal(policy("other-component").Affinity))
					default:
						Expect(tpl.Spec.Affinity).Should(Equal(its.Spec.Template.Spec.Affinity))
					}
				}

				// Model existing Components created before the fix.
				running := comp.DeepCopy()
				running.Spec.Instances[0].SchedulingPolicy = policy("")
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
				Expect(comp.Spec.Instances[0].SchedulingPolicy).Should(Equal(policy(comp.Labels[constant.KBAppComponentLabelKey])))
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

			DescribeTable("persists completed shard-add when shard-remove fails", func(transportError bool) {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd:    mockShardingAction("shard-add"),
					ShardRemove: mockShardingAction("shard-remove"),
				}
				transCtx.shardingCompsWithTpl[sharding1aName][""] = nil
				shardComp, pod := mockShardCompWithPod(appsv1.RunningComponentPhase, map[string]string{
					constant.KBAppClusterUIDKey: "test-uid",
					shardingAddShardKey:         "test",
				})
				original := shardComp.DeepCopy()
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shardComp, pod}})
				var calls []string
				removeFails := true
				testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
					recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(
						func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
							calls = append(calls, req.Action)
							if req.Action == "udf-"+shardingRemoveShardAction && removeFails {
								if transportError {
									return kbagentproto.ActionResponse{}, fmt.Errorf("remove transport error")
								}
								return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrFailed)}, nil
							}
							return kbagentproto.ActionResponse{}, nil
						}).AnyTimes()
				})

				err := transformer.Transform(transCtx, dag)
				Expect(err).ShouldNot(BeNil())
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeFalse())
				Expect(calls).Should(Equal([]string{"udf-" + shardingAddShardAction, "udf-" + shardingRemoveShardAction}))

				By("persisting only the completed add marker without scheduling deletion")
				expected := original.DeepCopy()
				delete(expected.Annotations, shardingAddShardKey)
				var persisted *appsv1.Component
				updates := 0
				Expect(dag.WalkReverseTopoOrder(func(vertex graph.Vertex) error {
					node := vertex.(*model.ObjectVertex)
					if comp, ok := node.Obj.(*appsv1.Component); ok {
						Expect(*node.Action).Should(Equal(model.UPDATE))
						Expect(node.OriObj).Should(Equal(original))
						Expect(comp).Should(Equal(expected))
						persisted = comp.DeepCopy()
						updates++
					}
					return nil
				}, nil)).Should(Succeed())
				Expect(updates).Should(Equal(1))

				By("retrying only remove from the persisted Component in a fresh DAG")
				removeFails = false
				graphCli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{persisted, pod}})
				transCtx.Client = graphCli
				dag = newDAG(graphCli, transCtx.Cluster)
				Expect(transformer.Transform(transCtx, dag)).Should(Succeed())
				Expect(calls).Should(Equal([]string{
					"udf-" + shardingAddShardAction, "udf-" + shardingRemoveShardAction, "udf-" + shardingRemoveShardAction,
				}))
				deletes := 0
				Expect(dag.WalkReverseTopoOrder(func(vertex graph.Vertex) error {
					node := vertex.(*model.ObjectVertex)
					if comp, ok := node.Obj.(*appsv1.Component); ok && *node.Action == model.DELETE {
						Expect(comp.Name).Should(Equal(persisted.Name))
						deletes++
					}
					return nil
				}, nil)).Should(Succeed())
				Expect(deletes).Should(Equal(1))
			},
				Entry("terminal failure", false),
				Entry("transport error", true),
			)

			DescribeTable("finishes marked shard-add before deletion", func(removeDefined, addFails bool) {
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd: mockShardingAction("shard-add"),
				}
				if removeDefined {
					transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions.ShardRemove = mockShardingAction("shard-remove")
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

				var calls []string
				testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
					recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(
						func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
							calls = append(calls, req.Action)
							if req.Action == "udf-"+shardingAddShardAction && addFails {
								return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrFailed)}, nil
							}
							return kbagentproto.ActionResponse{}, nil
						}).AnyTimes()
				})

				err := transformer.Transform(transCtx, dag)
				expectedCalls := []string{"udf-" + shardingAddShardAction}
				if addFails {
					Expect(err).ShouldNot(BeNil())
					By("check failed shard-add blocks deletion even without shard-remove")
					graphCli := transCtx.Client.(model.GraphClient)
					Expect(graphCli.FindAll(dag, &appsv1.Component{})).Should(BeEmpty())
				} else {
					Expect(err).Should(BeNil())
					if removeDefined {
						expectedCalls = append(expectedCalls, "udf-"+shardingRemoveShardAction)
					}

					By("check deletion is scheduled after the action prerequisites succeed")
					deletes := 0
					walk := func(vertex graph.Vertex) error {
						node, ok := vertex.(*model.ObjectVertex)
						Expect(ok).Should(BeTrue())
						if comp, ok := node.Obj.(*appsv1.Component); ok && *node.Action == model.DELETE {
							Expect(comp.Name).Should(Equal(shardComp.Name))
							Expect(comp.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
							deletes++
						}
						return nil
					}
					Expect(dag.WalkReverseTopoOrder(walk, nil)).Should(Succeed())
					Expect(deletes).Should(Equal(1))
				}
				Expect(calls).Should(Equal(expectedCalls))
			},
				Entry("add failure with remove defined", true, true),
				Entry("add failure without remove defined", false, true),
				Entry("add succeeds before remove", true, false),
				Entry("add succeeds without remove defined", false, false),
			)
		})

		Context("non-blocking shard actions", func() {
			buildShard := func(name string, podNames ...string) (*appsv1.Component, []*corev1.Pod) {
				spec := transCtx.shardingComps[sharding1aName][0].DeepCopy()
				spec.Name = name
				comp := newCompObj(transCtx, spec, func(comp *appsv1.Component) {
					comp.Status.Phase = appsv1.RunningComponentPhase
					comp.Status.ObservedGeneration = comp.Generation
					comp.Spec.Replicas = int32(len(podNames))
					comp.Labels[constant.KBAppShardingNameLabelKey] = sharding1aName
					comp.Labels[constant.ShardingDefLabelKey] = shardingDefName
					if comp.Annotations == nil {
						comp.Annotations = map[string]string{}
					}
					comp.Annotations[constant.KBAppClusterUIDKey] = "test-uid"
				})
				shortName, err := component.ShortName(transCtx.Cluster.Name, comp.Name)
				Expect(err).Should(BeNil())
				pods := make([]*corev1.Pod, 0, len(podNames))
				for _, podName := range podNames {
					pods = append(pods, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
						Namespace: testCtx.DefaultNamespace,
						Name:      podName,
						Labels: map[string]string{
							constant.AppManagedByLabelKey:   constant.AppName,
							constant.AppInstanceLabelKey:    transCtx.Cluster.Name,
							constant.KBAppComponentLabelKey: shortName,
						},
					}})
				}
				return comp, pods
			}

			action := func() *appsv1.ShardingAction {
				result := mockShardingAction("non-blocking")
				result.NonBlocking = true
				return result
			}
			reconcileActions := func(runningComps, protoComps map[string]*appsv1.Component,
				toCreate, toDelete, toUpdate sets.Set[string]) (sets.Set[string], error) {
				graphCli := transCtx.Client.(model.GraphClient)
				dag = newDAG(graphCli, transCtx.Cluster)
				blocked, _, err := (&clusterShardingHandler{}).handleShardAddNRemove(transCtx, dag,
					sharding1aName, runningComps, protoComps, toCreate, toDelete, toUpdate)
				return blocked, err
			}

			It("keeps serial shard updates on the active shard across a target change", func() {
				transCtx.shardingDefs[shardingDefName].Spec.UpdateStrategy = ptr.To(appsv1.SerialStrategy)
				a, _ := buildShard("shard-a", "pod-a")
				b, _ := buildShard("shard-b", "pod-b")
				a.Generation, a.Status.ObservedGeneration = 1, 1
				b.Generation, b.Status.ObservedGeneration = 2, 1
				b.Spec.ServiceVersion = "2.0"
				running := map[string]*appsv1.Component{a.Name: a, b.Name: b}
				desired := map[string]*appsv1.Component{a.Name: a.DeepCopy(), b.Name: b.DeepCopy()}
				desired[a.Name].Spec.ServiceVersion = "3.0"
				plan := func() []client.Object {
					cli := transCtx.Client.(model.GraphClient)
					dag = newDAG(cli, transCtx.Cluster)
					Expect((&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName, running, desired)).To(Succeed())
					return cli.FindAll(dag, &appsv1.Component{})
				}

				By("waiting for B to observe its current spec before starting A")
				Expect(plan()).To(BeEmpty())
				By("allowing a corrected target on B even when A sorts first")
				b.Status.ObservedGeneration = b.Generation
				b.Status.Phase = appsv1.FailedComponentPhase
				desired[b.Name].Spec.ServiceVersion = "3.0"
				updates := plan()
				Expect(updates).To(HaveLen(1))
				Expect(updates[0].GetName()).To(Equal(b.Name))
				Expect(updates[0].(*appsv1.Component).Spec.ServiceVersion).To(Equal("3.0"))

				By("keeping B first when A fails during the rollout")
				a.Status.Phase = appsv1.FailedComponentPhase
				b.Status.Phase = appsv1.UpdatingComponentPhase
				updates = plan()
				Expect(updates).To(HaveLen(1))
				Expect(updates[0].GetName()).To(Equal(b.Name))

				By("revising only B while its previous write is unobserved, even when A is updating")
				a.Status.Phase = appsv1.UpdatingComponentPhase
				b.Status.Phase = appsv1.FailedComponentPhase
				b.Generation++
				updates = plan()
				Expect(updates).To(HaveLen(1))
				Expect(updates[0].GetName()).To(Equal(b.Name))

				By("waiting when multiple earlier writes are still unobserved")
				a.Generation++
				Expect(plan()).To(BeEmpty())
				By("synchronizing metadata without starting a workload update")
				desired[a.Name].Spec = a.Spec
				desired[a.Name].Annotations[constant.KubeBlocksGenerationKey] = "4"
				updates = plan()
				Expect(updates).To(HaveLen(1))
				Expect(updates[0].GetName()).To(Equal(a.Name))
				Expect(updates[0].GetAnnotations()).To(HaveKeyWithValue(constant.KubeBlocksGenerationKey, "4"))
			})

			It("continues blocking adds into non-blocking remove preparation in one call", func() {
				retained, retainedPods := buildShard("shard-0", "pod-0")
				removed, removedPods := buildShard("shard-1", "pod-1")
				retained.Annotations[shardingAddShardKey] = "pending"
				removed.Annotations[shardingAddShardKey] = "pending"
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd: mockShardingAction("blocking-add"), ShardRemove: action(),
				}
				running := map[string]*appsv1.Component{retained.Name: retained, removed.Name: removed}
				desired := retained.DeepCopy()
				desired.Spec.Replicas = 2
				calls := []string{}
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						calls = append(calls, req.Action)
						if req.Action == "udf-"+shardingRemoveShardAction && !req.Query {
							return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
						}
						return kbagentproto.ActionResponse{}, nil
					}).Times(4)
				})
				for round := 0; round < 3; round++ {
					cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{
						running[retained.Name], running[removed.Name], retainedPods[0], removedPods[0],
					}})
					transCtx.Client = cli
					dag = newDAG(cli, transCtx.Cluster)
					Expect(ictrlutil.IsDelayedRequeueError((&clusterShardingHandler{}).updateShards(
						transCtx, dag, sharding1aName, running, map[string]*appsv1.Component{desired.Name: desired}))).Should(BeTrue())
					var deleted []string
					Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
						n := v.(*model.ObjectVertex)
						if comp, ok := n.Obj.(*appsv1.Component); ok {
							switch *n.Action {
							case model.UPDATE:
								Expect(comp.Spec.Replicas).Should(Equal(int32(1)))
								running[comp.Name] = comp.DeepCopy()
							case model.DELETE:
								deleted = append(deleted, comp.Name)
							}
						}
						return nil
					}, nil)).Should(Succeed())
					Expect(running[retained.Name].Annotations).ShouldNot(HaveKey(shardingAddShardKey))
					Expect(running[removed.Name].Annotations).ShouldNot(HaveKey(shardingAddShardKey))
					Expect(running[removed.Name].Annotations).Should(HaveKey(shardingRemoveActionTargetsKey))
					if round == 0 {
						// Both blocking adds and the remove snapshot commit together, before any remove RPC.
						Expect(calls).Should(Equal([]string{"udf-" + shardingAddShardAction, "udf-" + shardingAddShardAction}))
					}
					if round < 2 {
						Expect(deleted).Should(BeEmpty())
					} else {
						Expect(deleted).Should(ConsistOf(removed.Name))
					}
				}
				Expect(calls).Should(Equal([]string{"udf-" + shardingAddShardAction, "udf-" + shardingAddShardAction,
					"udf-" + shardingRemoveShardAction, "udf-" + shardingRemoveShardAction}))
			})

			DescribeTable("does not defer blocking actions because an unused hook is non-blocking", func(remove bool) {
				first, firstPods := buildShard("shard-0", "pod-0")
				second, secondPods := buildShard("shard-1", "pod-1")
				actions := &appsv1.ShardingLifecycleActions{ShardAdd: mockShardingAction("add"), ShardRemove: action()}
				toDelete, toUpdate := sets.New[string](), sets.New(first.Name, second.Name)
				name := "udf-" + shardingAddShardAction
				if remove {
					actions.ShardAdd, actions.ShardRemove = action(), mockShardingAction("remove")
					toDelete, toUpdate = toUpdate, toDelete
					name = "udf-" + shardingRemoveShardAction
				} else {
					first.Annotations[shardingAddShardKey], second.Annotations[shardingAddShardKey] = "pending", "pending"
				}
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = actions
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{first, second, firstPods[0], secondPods[0]}})
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						Expect(req.Action).Should(Equal(name))
						return kbagentproto.ActionResponse{}, nil
					}).Times(2)
				})
				blocked, err := reconcileActions(map[string]*appsv1.Component{first.Name: first, second.Name: second}, nil,
					sets.New[string](), toDelete, toUpdate)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(blocked).Should(BeEmpty())
			}, Entry("blocking adds", false), Entry("blocking removes", true))

			DescribeTable("resumes persisted actions before fresh work", func(remove, freshAdd bool) {
				fresh, freshPods := buildShard("shard-0", "pod-0")
				pending, pendingPods := buildShard("shard-1", "pod-1")
				actions := &appsv1.ShardingLifecycleActions{ShardAdd: action(), ShardRemove: mockShardingAction("remove")}
				annotation, name := shardingAddActionTargetsKey, "udf-"+shardingAddShardAction
				toDelete, toUpdate := sets.New(fresh.Name), sets.New(pending.Name)
				if !remove {
					pending.Annotations[shardingAddShardKey] = "pending"
				}
				if remove {
					actions.ShardAdd, actions.ShardRemove = mockShardingAction("add"), action()
					annotation, name = shardingRemoveActionTargetsKey, "udf-"+shardingRemoveShardAction
					toDelete, toUpdate = sets.New(pending.Name), sets.New(fresh.Name)
					fresh.Annotations[shardingAddShardKey] = "pending"
				}
				if freshAdd {
					toDelete, toUpdate = sets.New[string](), sets.New(fresh.Name, pending.Name)
					fresh.Annotations[shardingAddShardKey] = "pending"
				}
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = actions
				Expect(setShardingActionTargets(pending, annotation, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{{Component: pending.Name, Pods: []shardingActionTargetPod{{Name: pendingPods[0].Name, Query: true}}}},
				})).Should(Succeed())
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{fresh, pending, freshPods[0], pendingPods[0]}})
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						Expect(req.Action).Should(Equal(name))
						Expect(req.Query).Should(BeTrue())
						return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
					}).Times(1)
				})
				blocked, err := reconcileActions(map[string]*appsv1.Component{fresh.Name: fresh, pending.Name: pending}, nil,
					sets.New[string](), toDelete, toUpdate)
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
				Expect(sets.List(blocked)).Should(ConsistOf(fresh.Name, pending.Name))
				Expect(fresh.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
			},
				Entry("pending add before blocking remove", false, false),
				Entry("pending remove before blocking add", true, false),
				Entry("pending add before another non-blocking add", false, true),
			)

			It("waits for earlier blocking removal before freezing non-blocking add targets", func() {
				first, firstPods := buildShard("shard-0", "pod-0")
				next, nextPods := buildShard("shard-1", "pod-1")
				retained, retainedPods := buildShard("shard-2", "pod-2")
				next.Annotations[shardingAddShardKey] = "pending"
				add := action()
				add.TargetShardSelector = appsv1.AllShards
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{
					ShardAdd: add, ShardRemove: mockShardingAction("blocking-remove"),
				}
				running := map[string]*appsv1.Component{first.Name: first, next.Name: next, retained.Name: retained}
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						Expect(req.Action).Should(Equal("udf-" + shardingRemoveShardAction))
						Expect(req.Parameters).Should(HaveKeyWithValue(shardingRemoveShardNameVar, first.Name))
						return kbagentproto.ActionResponse{}, nil
					}).Times(2)
				})
				for round := 0; round < 4; round++ {
					switch round {
					case 2:
						now := metav1.Now()
						first.DeletionTimestamp = &now
						first.Finalizers = []string{constant.DBComponentFinalizerName}
					case 3:
						delete(running, first.Name)
					}
					cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{
						first, next, retained, firstPods[0], nextPods[0], retainedPods[0],
					}})
					transCtx.Client = cli
					dag = newDAG(cli, transCtx.Cluster)
					Expect(ictrlutil.IsDelayedRequeueError((&clusterShardingHandler{}).updateShards(transCtx, dag,
						sharding1aName, running, map[string]*appsv1.Component{retained.Name: retained.DeepCopy()}))).Should(BeTrue())
					if round == 2 {
						Expect((&clusterOwnershipTransformer{}).Transform(transCtx, dag)).Should(Succeed())
						Expect(first.Finalizers).Should(ConsistOf(constant.DBComponentFinalizerName))
					}
					var deleted []string
					Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
						n := v.(*model.ObjectVertex)
						if comp, ok := n.Obj.(*appsv1.Component); ok {
							if comp.Name == first.Name && model.IsObjectDeleting(comp) {
								Expect(*n.Action).Should(Equal(model.DELETE))
							}
							if *n.Action == model.DELETE {
								deleted = append(deleted, comp.Name)
							}
						}
						return nil
					}, nil)).Should(Succeed())
					if round < 3 {
						Expect(deleted).Should(ConsistOf(first.Name))
						Expect(next.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
					} else {
						Expect(deleted).Should(BeEmpty())
						targets, found, err := getShardingActionTargets(next, shardingAddActionTargetsKey)
						Expect(err).ShouldNot(HaveOccurred())
						Expect(found).Should(BeTrue())
						Expect(targets.Targets).Should(HaveLen(2))
						Expect([]string{targets.Targets[0].Component, targets.Targets[1].Component}).Should(ConsistOf(next.Name, retained.Name))
					}
				}
			})

			It("finishes partial Component creation before preparing the first add", func() {
				source, pods := buildShard("shard-0", "pod-0")
				missing, missingPods := buildShard("shard-1", "pod-1")
				source.Annotations[shardingAddShardKey] = "pending"
				transCtx.Cluster.Spec.ComponentSpecs = nil
				transCtx.Cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: sharding1aName, Shards: 2,
					Template: appsv1.ClusterComponentSpec{ComponentDef: source.Spec.CompDef}}}
				transCtx.componentDefs[source.Spec.CompDef].Spec.Vars = []appsv1.EnvVar{{
					Name: "ALL_HOSTS", ValueFrom: &appsv1.VarSource{ServiceVarRef: &appsv1.ServiceVarSelector{
						ClusterObjectReference: appsv1.ClusterObjectReference{CompDef: source.Spec.CompDef, Name: "headless",
							Optional: ptr.To(false), MultipleClusterObjectOption: &appsv1.MultipleClusterObjectOption{
								RequireAllComponentObjects: ptr.To(true), Strategy: appsv1.MultipleClusterObjectStrategyIndividual}},
						ServiceVars: appsv1.ServiceVars{Host: &appsv1.VarRequired},
					}},
				}}
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{ShardAdd: action()}
				running := map[string]*appsv1.Component{source.Name: source}
				objects := []client.Object{transCtx.Cluster, source, pods[0]}
				for round := 0; round < 3; round++ {
					cli := model.NewGraphClient(&appsutil.MockReader{Objects: objects})
					transCtx.Client = cli
					dag = newDAG(cli, transCtx.Cluster)
					err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName, running,
						map[string]*appsv1.Component{source.Name: source.DeepCopy(), missing.Name: missing.DeepCopy()})
					Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue(), "round %d: %v", round, err)
					var created *appsv1.Component
					Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
						n := v.(*model.ObjectVertex)
						if comp, ok := n.Obj.(*appsv1.Component); ok && *n.Action == model.CREATE {
							Expect(comp.Name).Should(Equal(missing.Name))
							created = comp.DeepCopy()
						}
						return nil
					}, nil)).Should(Succeed())
					if round < 2 {
						Expect(source.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
						Expect(created).ShouldNot(BeNil())
						Expect(created.Annotations).Should(HaveKey(shardingAddShardKey))
						// Simulate one failed CREATE, then a successful retry.
						if round == 1 {
							running[created.Name] = created
							objects = append(objects, created, missingPods[0])
							for _, comp := range []*appsv1.Component{source, created} {
								objects = append(objects, &corev1.Service{ObjectMeta: metav1.ObjectMeta{
									Namespace: comp.Namespace, Name: comp.Name + "-headless"}})
							}
						}
					} else {
						Expect(created).Should(BeNil())
						Expect(source.Annotations).Should(HaveKey(shardingAddActionTargetsKey))
					}
				}
			})

			DescribeTable("waits for existing pod topology changes before selecting targets",
				func(podCount int, replicas int32, unobserved, deleting bool) {
					shard, pods := buildShard("shard-0", "pod-0", "pod-1")
					pods = pods[:podCount]
					shard.Spec.Replicas = replicas
					shard.Generation = 2
					shard.Status.ObservedGeneration = 2
					// Topology stability must not introduce a business-ready precondition.
					shard.Status.Phase = appsv1.UpdatingComponentPhase
					if unobserved {
						shard.Status.ObservedGeneration = 1
					}
					if deleting {
						now := metav1.Now()
						pods[len(pods)-1].DeletionTimestamp = &now
					}
					setObjects := func() {
						objects := []client.Object{shard}
						for _, pod := range pods {
							objects = append(objects, pod)
						}
						transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: objects})
					}
					setObjects()
					shardAction := action()
					shardAction.TargetPodSelector = appsv1.AllReplicas
					calls := 0
					testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
						r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, _ kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
							calls++
							return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
						}).Times(int(replicas))
					})
					poll := func() error {
						return (&clusterShardingHandler{}).nonBlockingShardingAction(transCtx, sharding1aName,
							shardingAddShardAction, shardingAddActionTargetsKey, shardAction,
							nil, []*appsv1.Component{shard}, shard)
					}
					for i := 0; i < 2; i++ {
						Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue())
						Expect(shard.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
						Expect(calls).Should(BeZero())
					}

					By("selecting the complete stable topology before invoking any target")
					_, pods = buildShard("shard-0", "pod-0", "pod-1")
					pods = pods[:replicas]
					shard.Status.ObservedGeneration = shard.Generation
					setObjects()
					Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue())
					Expect(calls).Should(BeZero())
					targets, found, err := getShardingActionTargets(shard, shardingAddActionTargetsKey)
					Expect(err).ShouldNot(HaveOccurred())
					Expect(found).Should(BeTrue())
					Expect(targets.Targets[0].Pods).Should(HaveLen(int(replicas)))
					Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue())
					Expect(calls).Should(Equal(int(replicas)))
				},
				Entry("surplus replica during scale-in", 2, int32(1), false, true),
				Entry("missing replica during scale-out", 1, int32(2), false, false),
				Entry("component update not yet observed", 1, int32(1), true, false),
				Entry("deleting pod despite a matching count", 1, int32(1), false, true),
			)

			It("checks startup preconditions for starts and retries but not accepted request polls", func() {
				shard, pods := buildShard("shard-0", "pod-0")
				shardAction := action()
				shardAction.PreCondition = ptr.To(appsv1.ComponentReadyPreConditionType)
				shard.Status.Phase = appsv1.UpdatingComponentPhase
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shard, pods[0]}})
				calls := 0
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						calls++
						Expect(req.Query).Should(Equal(calls != 1 && calls != 3))
						switch calls {
						case 1, 3:
							return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
						case 2:
							return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrFailed)}, nil
						default:
							return kbagentproto.ActionResponse{}, nil
						}
					}).Times(4)
				})
				poll := func() error {
					err := (&clusterShardingHandler{}).nonBlockingShardingAction(transCtx, sharding1aName,
						shardingAddShardAction, shardingAddActionTargetsKey, shardAction,
						nil, []*appsv1.Component{shard}, shard)
					Expect(shardAction.PreCondition).ShouldNot(BeNil())
					Expect(*shardAction.PreCondition).Should(Equal(appsv1.ComponentReadyPreConditionType))
					return err
				}
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // save targets
				Expect(errors.Is(poll(), lifecycle.ErrPreconditionFailed)).Should(BeTrue())
				Expect(calls).Should(BeZero())

				shard.Status.Phase = appsv1.RunningComponentPhase
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // accepted
				shard.Status.Phase = appsv1.UpdatingComponentPhase
				Expect(errors.Is(poll(), lifecycle.ErrActionFailed)).Should(BeTrue())
				Expect(calls).Should(Equal(2))
				Expect(errors.Is(poll(), lifecycle.ErrPreconditionFailed)).Should(BeTrue()) // retry still gated
				Expect(calls).Should(Equal(2))

				shard.Status.Phase = appsv1.RunningComponentPhase
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // retry accepted
				shard.Status.Phase = appsv1.UpdatingComponentPhase
				Expect(poll()).Should(Succeed()) // successful result remains observable
				Expect(calls).Should(Equal(4))
				Expect(shard.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
			})

			DescribeTable("rechecks startup conditions after losing an agent result", func(precondition appsv1.PreConditionType, replacePod bool) {
				shard, pods := buildShard("shard-0", "pod-0")
				shard.Annotations[shardingAddShardKey] = "pending"
				shardAction := action()
				shardAction.PreCondition = &precondition
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{ShardAdd: shardAction}
				its := &workloadsv1.InstanceSet{ObjectMeta: metav1.ObjectMeta{
					Name: shard.Name, Namespace: shard.Namespace, Labels: shard.Labels},
					Spec:   workloadsv1.InstanceSetSpec{Replicas: ptr.To(int32(1))},
					Status: workloadsv1.InstanceSetStatus{Replicas: 1, ReadyReplicas: 1, UpdatedReplicas: 1}}
				counter := filepath.Join(GinkgoT().TempDir(), "calls")
				newAgent := func() kbagentservice.Service {
					services, err := kbagentservice.New(logr.Discard(), []kbagentproto.Action{{
						Name: "udf-" + shardingAddShardAction, NonBlocking: true,
						Exec: &kbagentproto.ExecAction{Commands: []string{"/bin/sh", "-c", `echo run >> "$1"`, "sh", counter}},
					}}, nil, nil)
					Expect(err).ShouldNot(HaveOccurred())
					return services[0]
				}
				agent := newAgent()
				invoke := func(req kbagentproto.ActionRequest) kbagentproto.ActionResponse {
					payload, err := json.Marshal(req)
					Expect(err).ShouldNot(HaveOccurred())
					data, err := agent.HandleRequest(transCtx.Context, payload)
					Expect(err).ShouldNot(HaveOccurred())
					var rsp kbagentproto.ActionResponse
					Expect(json.Unmarshal(data, &rsp)).Should(Succeed())
					return rsp
				}
				var lastRequest kbagentproto.ActionRequest
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						lastRequest = req
						return invoke(req), nil
					}).AnyTimes()
				})
				poll := func() error {
					cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shard, pods[0], its}})
					transCtx.Client = cli
					dag = newDAG(cli, transCtx.Cluster)
					err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName,
						map[string]*appsv1.Component{shard.Name: shard}, map[string]*appsv1.Component{shard.Name: shard.DeepCopy()})
					Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
						n := v.(*model.ObjectVertex)
						if comp, ok := n.Obj.(*appsv1.Component); ok && *n.Action == model.UPDATE {
							shard = comp.DeepCopy()
						}
						return nil
					}, nil)).Should(Succeed())
					return err
				}
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // snapshot
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // start
				lastRequest.Query = true
				Eventually(func() string { return invoke(lastRequest).Error }, 3*time.Second).Should(BeEmpty())
				if replacePod {
					pods[0] = pods[0].DeepCopy()
					pods[0].UID = "replacement"
				}
				agent = newAgent() // same-name Pod replacement or kb-agent restart
				shard.Status.Phase = appsv1.UpdatingComponentPhase
				its.Status.ReadyReplicas = 0
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // miss, no execution
				targets, _, err := getShardingActionTargets(shard, shardingAddActionTargetsKey)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(targets.Targets[0].Pods[0].Query).Should(BeFalse())
				Expect(errors.Is(poll(), lifecycle.ErrPreconditionFailed)).Should(BeTrue())
				data, err := os.ReadFile(counter)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(string(data)).Should(Equal("run\n"))
				shard.Status.Phase = appsv1.RunningComponentPhase
				its.Status.ReadyReplicas = 1
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // restart after readiness
				lastRequest.Query = true
				Eventually(func() string { return invoke(lastRequest).Error }, 3*time.Second).Should(BeEmpty())
				shard.Status.Phase = appsv1.UpdatingComponentPhase
				its.Status.ReadyReplicas = 0
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue()) // terminal result observable
				Expect(shard.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
				data, err = os.ReadFile(counter)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(string(data)).Should(Equal("run\nrun\n"))
			},
				Entry("ComponentReady after agent restart", appsv1.ComponentReadyPreConditionType, false),
				Entry("ComponentReady after Pod replacement", appsv1.ComponentReadyPreConditionType, true),
				Entry("RuntimeReady after agent restart", appsv1.RuntimeReadyPreConditionType, false),
				Entry("RuntimeReady after Pod replacement", appsv1.RuntimeReadyPreConditionType, true),
			)

			DescribeTable("persists action progress through the shared update path on target errors", func(terminal bool) {
				source, pods := buildShard("shard-0", "pod-0", "pod-1")
				fresh, _ := buildShard("shard-1", "pod-2")
				source.Annotations[shardingAddShardKey] = "pending"
				Expect(setShardingActionTargets(source, shardingAddActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{{Component: source.Name, Pods: []shardingActionTargetPod{
						{Name: pods[0].Name}, {Name: pods[1].Name},
					}}},
				})).Should(Succeed())
				desired := source.DeepCopy()
				desired.Spec.Replicas = 1
				delete(desired.Annotations, shardingAddShardKey)
				delete(desired.Annotations, shardingAddActionTargetsKey)
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{ShardAdd: action()}
				round, calls := 0, 0
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						target := calls % 2
						calls++
						Expect(req.Query).Should(Equal(round != 0 && (round != 1 || target != 1)))
						if target == 0 || round == 2 {
							return kbagentproto.ActionResponse{}, nil
						}
						if round == 1 {
							return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
						}
						if terminal {
							return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrFailed)}, nil
						}
						return kbagentproto.ActionResponse{}, fmt.Errorf("target transport error")
					}).Times(6)
				})

				for ; round < 4; round++ {
					original := source.DeepCopy()
					cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{source, pods[0], pods[1]}})
					transCtx.Client = cli
					dag = newDAG(cli, transCtx.Cluster)
					err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName,
						map[string]*appsv1.Component{source.Name: source},
						map[string]*appsv1.Component{source.Name: desired, fresh.Name: fresh})
					switch round {
					case 0:
						Expect(err).Should(HaveOccurred())
						Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeFalse())
					case 1, 2:
						Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
					default:
						Expect(err).ShouldNot(HaveOccurred())
					}
					var persisted *appsv1.Component
					var created []string
					Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
						n := v.(*model.ObjectVertex)
						if comp, ok := n.Obj.(*appsv1.Component); ok {
							switch *n.Action {
							case model.UPDATE:
								Expect(n.OriObj).Should(Equal(original))
								persisted = comp.DeepCopy()
							case model.CREATE:
								created = append(created, comp.Name)
								Expect(comp.Annotations).Should(HaveKey(shardingAddShardKey))
							case model.DELETE:
								Fail("no Component should be deleted")
							}
						}
						return nil
					}, nil)).Should(Succeed())
					Expect(persisted).ShouldNot(BeNil())
					if round < 3 {
						Expect(created).Should(BeEmpty())
						Expect(persisted.Spec.Replicas).Should(Equal(int32(2)))
					} else {
						Expect(created).Should(ConsistOf(fresh.Name))
						Expect(persisted.Spec.Replicas).Should(Equal(int32(1)))
					}
					if round < 2 {
						targets, found, err := getShardingActionTargets(persisted, shardingAddActionTargetsKey)
						Expect(err).ShouldNot(HaveOccurred())
						Expect(found).Should(BeTrue())
						Expect(targets.Targets[0].Pods[0].Query).Should(BeTrue())
						Expect(targets.Targets[0].Pods[1].Query).Should(Equal(round != 0))
					} else {
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
					}
					source = persisted
				}
			}, Entry("transport error", false), Entry("terminal failure", true))
			DescribeTable("persists shard-add progress before scale-in", func(remove *appsv1.ShardingAction) {
				shard, pods := buildShard("shard-0", "shard-0-0")
				shard.Annotations[shardingAddShardKey] = "pending"
				actions := &appsv1.ShardingLifecycleActions{ShardAdd: action(), ShardRemove: remove}
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = actions
				var calls []string
				addCompleted := false
				nonBlockingRemove := remove != nil && remove.NonBlocking
				round, rounds := 0, 4
				if nonBlockingRemove {
					rounds = 6 // remove target selection, start and query follow the completed add
				}
				testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
					recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(
						func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
							calls = append(calls, req.Action)
							if req.Action == "udf-"+shardingAddShardAction {
								Expect(req.Query).Should(Equal(addCompleted))
								if !addCompleted {
									return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
								}
							} else if nonBlockingRemove {
								Expect(req.Query).Should(Equal(round == 5))
								if !req.Query {
									return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
								}
							}
							return kbagentproto.ActionResponse{}, nil
						}).AnyTimes()
				})

				for ; round < rounds; round++ {
					By(fmt.Sprintf("reconciling scale-in round %d from the previously persisted Component", round))
					original := shard.DeepCopy()
					graphCli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shard, pods[0]}})
					transCtx.Client = graphCli
					dag = newDAG(graphCli, transCtx.Cluster)
					addCompleted = round >= 2
					err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName,
						map[string]*appsv1.Component{shard.Name: shard}, map[string]*appsv1.Component{})
					if round < 3 || nonBlockingRemove {
						Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
					} else {
						// No asynchronous work remains; ordinary deletion needs no extra action round.
						Expect(err).ShouldNot(HaveOccurred())
					}

					var persisted *appsv1.Component
					deletes := 0
					Expect(dag.WalkReverseTopoOrder(func(vertex graph.Vertex) error {
						node := vertex.(*model.ObjectVertex)
						if comp, ok := node.Obj.(*appsv1.Component); ok {
							switch *node.Action {
							case model.DELETE:
								deletes++
								Expect(comp.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
								Expect(comp.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
							case model.UPDATE:
								if round < 3 {
									Expect(node.OriObj).Should(Equal(original))
								}
								persisted = comp.DeepCopy()
							}
						}
						return nil
					}, nil)).Should(Succeed())
					if round < 3 {
						Expect(persisted).ShouldNot(BeNil())
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingRemoveActionTargetsKey))
					}
					if round < 2 {
						Expect(deletes).Should(BeZero())
						Expect(persisted).ShouldNot(BeNil())
						Expect(persisted.Annotations[shardingAddShardKey]).Should(Equal("pending"))
						targets, found, err := getShardingActionTargets(persisted, shardingAddActionTargetsKey)
						Expect(err).ShouldNot(HaveOccurred())
						Expect(found).Should(BeTrue())
						Expect(targets.Targets).Should(Equal([]shardingActionTarget{{
							Component: shard.Name, Pods: []shardingActionTargetPod{{Name: pods[0].Name, Query: round != 0}},
						}}))
						Expect(calls).Should(HaveLen(round))
						shard = persisted
					} else if round == 2 {
						Expect(deletes).Should(BeZero())
						Expect(persisted).ShouldNot(BeNil())
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
						Expect(calls).Should(HaveLen(2))
						shard = persisted
					} else if round < rounds-1 {
						Expect(deletes).Should(BeZero())
						Expect(persisted).ShouldNot(BeNil())
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
						Expect(persisted.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))
						targets, found, err := getShardingActionTargets(persisted, shardingRemoveActionTargetsKey)
						Expect(err).ShouldNot(HaveOccurred())
						Expect(found).Should(BeTrue())
						Expect(targets.Targets[0].Pods[0].Query).Should(Equal(round == 4))
						Expect(calls).Should(HaveLen(round - 1))
						shard = persisted
					} else {
						Expect(deletes).Should(Equal(1))
					}
				}
				expectedCalls := []string{"udf-" + shardingAddShardAction, "udf-" + shardingAddShardAction}
				if remove != nil {
					expectedCalls = append(expectedCalls, "udf-"+shardingRemoveShardAction)
				}
				if nonBlockingRemove {
					expectedCalls = append(expectedCalls, "udf-"+shardingRemoveShardAction)
				}
				Expect(calls).Should(Equal(expectedCalls))
			},
				Entry("without shard-remove", nil),
				Entry("with blocking shard-remove", mockShardingAction("shard-remove")),
				Entry("with non-blocking shard-remove", action()),
			)

			It("waits for a pending action before releasing ordered dependents", func() {
				shard, pods := buildShard("shard-0", "pod-0")
				shard.Status.ObservedGeneration = shard.Generation
				Expect(setShardingActionTargets(shard, shardingAddActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{{Component: shard.Name, Pods: []shardingActionTargetPod{{Name: pods[0].Name, Query: true}}}},
				})).Should(Succeed())
				transCtx.shardingComps[sharding1aName] = transCtx.shardingComps[sharding1aName][:1]
				cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shard, pods[0]}})
				transCtx.Client = cli
				dag = newDAG(cli, transCtx.Cluster)
				Expect(hasPendingNonBlockingAction(shard)).Should(BeTrue())
				ready, err := (&phasePrecondition{}).shardingMatch(transCtx, dag, sharding1aName)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(ready).Should(BeFalse())
				delete(shard.Annotations, shardingAddActionTargetsKey)
				ready, err = (&phasePrecondition{}).shardingMatch(transCtx, dag, sharding1aName)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(ready).Should(BeTrue())
			})

			It("preserves request parameters while polling the same targets", func() {
				shard, pods := buildShard("shard-0", "pod-0")
				cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Name: "action-input", Namespace: shard.Namespace,
				}, Data: map[string]string{"value": "before"}}
				secret := &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "action-secret", Namespace: shard.Namespace},
					Data: map[string][]byte{"password": []byte("not-for-the-annotation")}}
				transCtx.componentDefs[shard.Spec.CompDef].Spec.Vars = []appsv1.EnvVar{
					{Name: "ACTION_INPUT", ValueFrom: &appsv1.VarSource{ConfigMapKeyRef: &corev1.ConfigMapKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}, Key: "value",
					}}},
					{Name: "ACTION_PASSWORD", ValueFrom: &appsv1.VarSource{SecretKeyRef: &corev1.SecretKeySelector{
						LocalObjectReference: corev1.LocalObjectReference{Name: secret.Name}, Key: "password",
					}}},
					{Name: "ACTION_REFERENCE", Value: "$(ACTION_PASSWORD)"},
				}
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shard, pods[0], cm, secret}})
				poll := func() error {
					return (&clusterShardingHandler{}).nonBlockingShardingAction(transCtx, sharding1aName,
						shardingAddShardAction, shardingAddActionTargetsKey, action(),
						map[string]string{shardingAddShardNameVar: shard.Name}, []*appsv1.Component{shard}, shard)
				}
				Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue())
				targets, found, err := getShardingActionTargets(shard, shardingAddActionTargetsKey)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(found).Should(BeTrue())
				Expect(targets.Targets[0].TemplateVars).Should(HaveKeyWithValue("ACTION_INPUT", "before"))
				Expect(targets.Targets[0].TemplateVars).ShouldNot(HaveKey("ACTION_PASSWORD"))
				Expect(shard.Annotations[shardingAddActionTargetsKey]).ShouldNot(ContainSubstring(string(secret.Data["password"])))
				var requests []kbagentproto.ActionRequest
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						requests = append(requests, req)
						return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
					}).Times(2)
				})
				for i := 0; i < 2; i++ {
					Expect(ictrlutil.IsDelayedRequeueError(poll())).Should(BeTrue())
					cm.Data["value"] = "after"
					// A continuing request must not even depend on the referenced
					// ConfigMap remaining available.
					transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{shard, pods[0]}})
				}
				Expect(requests[0].Parameters).Should(HaveKeyWithValue("ACTION_INPUT", "before"))
				Expect(requests[1].Parameters).Should(Equal(requests[0].Parameters))
			})

			It("recreates a missing target needed by a pending action", func() {
				source, pods := buildShard("shard-0", "pod-0")
				missing, _ := buildShard("shard-1", "pod-1")
				unrelated, _ := buildShard("shard-2", "pod-2")
				source.Annotations[shardingAddShardKey] = "pending"
				Expect(setShardingActionTargets(source, shardingAddActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{
						{Component: source.Name, Pods: []shardingActionTargetPod{{Name: pods[0].Name, Query: true}}},
						{Component: missing.Name, Pods: []shardingActionTargetPod{{Name: "pod-1", Query: true}}},
					},
				})).Should(Succeed())
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{ShardAdd: action()}
				cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{source, pods[0]}})
				transCtx.Client = cli
				dag = newDAG(cli, transCtx.Cluster)
				err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName,
					map[string]*appsv1.Component{source.Name: source},
					map[string]*appsv1.Component{source.Name: source.DeepCopy(), missing.Name: missing, unrelated.Name: unrelated})
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
				created := []string{}
				Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
					n := v.(*model.ObjectVertex)
					if comp, ok := n.Obj.(*appsv1.Component); ok && *n.Action == model.CREATE {
						created = append(created, comp.Name)
						Expect(comp.Annotations).Should(HaveKey(shardingAddShardKey))
					}
					return nil
				}, nil)).Should(Succeed())
				Expect(created).Should(ConsistOf(missing.Name))
			})

			It("waits for actual deletion before selecting the next all-shard remove", func() {
				first, firstPods := buildShard("shard-0", "pod-0")
				next, nextPods := buildShard("shard-1", "pod-1")
				retained, retainedPods := buildShard("shard-2", "pod-2")
				remove := action()
				remove.TargetShardSelector = appsv1.AllShards
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{ShardRemove: remove}
				Expect(setShardingActionTargets(first, shardingRemoveActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{
						{Component: first.Name, Pods: []shardingActionTargetPod{{Name: firstPods[0].Name, Query: true}}},
						{Component: next.Name, Pods: []shardingActionTargetPod{{Name: nextPods[0].Name, Query: true}}},
						{Component: retained.Name, Pods: []shardingActionTargetPod{{Name: retainedPods[0].Name, Query: true}}},
					},
				})).Should(Succeed())
				calls := 0
				expectedSource := first.Name
				testapps.MockKBAgentClient(func(r *kbacli.MockClientMockRecorder) {
					r.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
						calls++
						Expect(req.Parameters).Should(HaveKeyWithValue(shardingRemoveShardNameVar, expectedSource))
						// A failed DELETE must retry cached results, not rerun A.
						Expect(req.Query).Should(Equal(expectedSource != next.Name))
						return kbagentproto.ActionResponse{}, nil
					}).Times(8)
				})
				running := map[string]*appsv1.Component{first.Name: first, next.Name: next, retained.Name: retained}
				handle := func() []string {
					objects := []client.Object{firstPods[0], nextPods[0], retainedPods[0]}
					for _, comp := range running {
						objects = append(objects, comp)
					}
					cli := model.NewGraphClient(&appsutil.MockReader{Objects: objects})
					transCtx.Client = cli
					dag = newDAG(cli, transCtx.Cluster)
					err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName,
						running, map[string]*appsv1.Component{retained.Name: retained.DeepCopy()})
					Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
					var deleted []string
					Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
						n := v.(*model.ObjectVertex)
						if comp, ok := n.Obj.(*appsv1.Component); ok {
							switch *n.Action {
							case model.DELETE:
								deleted = append(deleted, comp.Name)
							case model.UPDATE:
								running[comp.Name] = comp.DeepCopy()
							}
						}
						return nil
					}, nil)).Should(Succeed())
					return deleted
				}

				By("completing A, and retrying its DELETE without selecting B")
				for i := 0; i < 2; i++ {
					Expect(handle()).Should(ConsistOf(first.Name))
					Expect(running[first.Name].Annotations).Should(HaveKey(shardingRemoveActionTargetsKey))
					Expect(running[next.Name].Annotations).ShouldNot(HaveKey(shardingRemoveActionTargetsKey))
				}
				By("waiting while A still exists with a deletion timestamp")
				now := metav1.Now()
				running[first.Name].DeletionTimestamp = &now
				Expect(handle()).Should(BeEmpty())
				Expect(calls).Should(Equal(6))
				Expect(running[next.Name].Annotations).ShouldNot(HaveKey(shardingRemoveActionTargetsKey))

				By("selecting B only after A has actually disappeared")
				delete(running, first.Name)
				Expect(handle()).Should(BeEmpty())
				Expect(calls).Should(Equal(6))
				targets, found, err := getShardingActionTargets(running[next.Name], shardingRemoveActionTargetsKey)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(found).Should(BeTrue())
				Expect(targets.Targets).Should(HaveLen(2))
				Expect([]string{targets.Targets[0].Component, targets.Targets[1].Component}).Should(ConsistOf(next.Name, retained.Name))
				expectedSource = next.Name
				Expect(handle()).Should(ConsistOf(next.Name))
			})

			It("does not scale down a snapshotted target on initial selection", func() {
				source, sourcePods := buildShard("shard-0", "pod-0")
				peer, peerPods := buildShard("shard-1", "pod-1", "pod-2")
				source.Annotations[shardingAddShardKey] = "pending"
				peer.Spec.Replicas = 2
				peerDesired := peer.DeepCopy()
				peerDesired.Spec.Replicas = 1
				add := action()
				add.TargetShardSelector = appsv1.AllShards
				add.TargetPodSelector = appsv1.AllReplicas
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = &appsv1.ShardingLifecycleActions{ShardAdd: add}
				cli := model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{source, peer, sourcePods[0], peerPods[0], peerPods[1]}})
				transCtx.Client = cli
				dag = newDAG(cli, transCtx.Cluster)
				err := (&clusterShardingHandler{}).updateShards(transCtx, dag, sharding1aName,
					map[string]*appsv1.Component{source.Name: source, peer.Name: peer},
					map[string]*appsv1.Component{source.Name: source.DeepCopy(), peer.Name: peerDesired})
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
				targets, found, err := getShardingActionTargets(source, shardingAddActionTargetsKey)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(found).Should(BeTrue())
				Expect(targets.Targets[1].Pods).Should(HaveLen(2))
				Expect(dag.WalkReverseTopoOrder(func(v graph.Vertex) error {
					n := v.(*model.ObjectVertex)
					if comp, ok := n.Obj.(*appsv1.Component); ok && comp.Name == peer.Name && *n.Action == model.UPDATE {
						Expect(comp.Spec.Replicas).Should(Equal(int32(2)))
					}
					return nil
				}, nil)).Should(Succeed())
			})

			It("persists the selected targets before invoking the action", func() {
				shard0, pods0 := buildShard("shard-0", "shard-0-0", "shard-0-1")
				shard1, pods1 := buildShard("shard-1", "shard-1-0", "shard-1-1")
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{
					shard0, shard1, pods0[0], pods0[1], pods1[0], pods1[1],
				}})
				shardAction := action()
				shardAction.TargetShardSelector = appsv1.AllShards
				shardAction.TargetPodSelector = appsv1.AllReplicas

				err := (&clusterShardingHandler{}).nonBlockingShardingAction(
					transCtx, sharding1aName, shardingAddShardAction, shardingAddActionTargetsKey,
					shardAction, nil, []*appsv1.Component{shard1, shard0}, shard0)
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())

				targets, found, err := getShardingActionTargets(shard0, shardingAddActionTargetsKey)
				Expect(err).Should(BeNil())
				Expect(found).Should(BeTrue())
				Expect(targets.Targets).Should(HaveLen(2))
				Expect(targets.Targets[0].Component).Should(Equal(shard0.Name))
				Expect(targets.Targets[0].Pods).Should(HaveLen(2))
				Expect(targets.Targets[0].Pods[0].Query).Should(BeFalse())
				Expect(targets.Targets[1].Component).Should(Equal(shard1.Name))
			})

			It("repairs only missing pod slots in a persisted snapshot", func() {
				shard, pods := buildShard("shard-0", "pod-surviving", "pod-replacement")
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{
					Objects: []client.Object{shard, pods[0], pods[1]},
				})
				Expect(setShardingActionTargets(shard, shardingAddActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{{
						Component: shard.Name,
						Pods: []shardingActionTargetPod{
							{Name: pods[0].Name, Query: true},
							{Name: "pod-missing", Query: true},
						},
					}},
				})).Should(Succeed())
				shardAction := action()
				shardAction.TargetPodSelector = appsv1.AllReplicas

				targets, changed, err := (&clusterShardingHandler{}).resolveShardingActionTargets(
					transCtx, shardAction, shardingAddActionTargetsKey, []*appsv1.Component{shard}, shard)
				Expect(err).Should(BeNil())
				Expect(changed).Should(BeTrue())
				Expect(targets.Targets).Should(HaveLen(1))
				Expect(targets.Targets[0].Component).Should(Equal(shard.Name))
				Expect(targets.Targets[0].Pods).Should(ConsistOf(
					shardingActionTargetPod{Name: pods[0].Name, Query: true},
					shardingActionTargetPod{Name: pods[1].Name}))
			})

			It("does not replace or shrink persisted all-shard targets", func() {
				retained, pods := buildShard("shard-0", "pod-0")
				replacement, replacementPods := buildShard("shard-2", "pod-2")
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{
					retained, replacement, pods[0], replacementPods[0],
				}})
				Expect(setShardingActionTargets(retained, shardingAddActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{
						{Component: retained.Name, Pods: []shardingActionTargetPod{{Name: pods[0].Name, Query: true}}},
						{Component: "shard-1", Pods: []shardingActionTargetPod{{Name: "pod-1", Query: true}}},
					},
				})).Should(Succeed())
				shardAction := action()
				shardAction.TargetShardSelector = appsv1.AllShards

				targets, changed, err := (&clusterShardingHandler{}).resolveShardingActionTargets(
					transCtx, shardAction, shardingAddActionTargetsKey,
					[]*appsv1.Component{replacement, retained}, retained)
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeTrue())
				Expect(targets).Should(BeNil())
				Expect(changed).Should(BeFalse())
				persisted, _, err := getShardingActionTargets(retained, shardingAddActionTargetsKey)
				Expect(err).Should(BeNil())
				Expect(persisted.Targets).Should(HaveLen(2))
				Expect([]string{persisted.Targets[0].Component, persisted.Targets[1].Component}).Should(
					ConsistOf(retained.Name, "shard-1"))
			})

			It("polls every target and retries only terminal failures", func() {
				shard, pods := buildShard("shard-0", "pod-0", "pod-1")
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{
					Objects: []client.Object{shard, pods[0], pods[1]},
				})
				Expect(setShardingActionTargets(shard, shardingAddActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{{
						Component: shard.Name,
						Pods: []shardingActionTargetPod{
							{Name: pods[0].Name, Query: true},
							{Name: pods[1].Name, Query: true},
						},
					}},
				})).Should(Succeed())
				call := 0
				testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
					recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(
						func(context.Context, kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
							call++
							if call == 1 {
								return kbagentproto.ActionResponse{
									Error: kbagentproto.Error2Type(kbagentproto.ErrFailed),
								}, nil
							}
							return kbagentproto.ActionResponse{
								Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress),
							}, nil
						}).Times(2)
				})

				err := (&clusterShardingHandler{}).nonBlockingShardingAction(
					transCtx, sharding1aName, shardingAddShardAction, shardingAddActionTargetsKey,
					action(), nil, []*appsv1.Component{shard}, shard)
				Expect(errors.Is(err, lifecycle.ErrActionFailed)).Should(BeTrue())
				Expect(ictrlutil.IsDelayedRequeueError(err)).Should(BeFalse())
				targets, _, err := getShardingActionTargets(shard, shardingAddActionTargetsKey)
				Expect(err).Should(BeNil())
				Expect(targets.Targets[0].Pods[0].Query).Should(BeFalse())
				Expect(targets.Targets[0].Pods[1].Query).Should(BeTrue())
			})

			DescribeTable("finishes reversed shard remove before applying retained intent", func(addDefined bool) {
				shard, pods := buildShard("shard-0", "shard-0-0")
				Expect(setShardingActionTargets(shard, shardingRemoveActionTargetsKey, &shardingActionTargets{
					Version: shardingActionTargetsVersion,
					Targets: []shardingActionTarget{{
						Component: shard.Name,
						Pods:      []shardingActionTargetPod{{Name: pods[0].Name, Query: true}},
					}},
				})).Should(Succeed())
				transCtx.Client = model.NewGraphClient(&appsutil.MockReader{
					Objects: []client.Object{shard, pods[0]},
				})
				actions := &appsv1.ShardingLifecycleActions{ShardRemove: action()}
				if addDefined {
					actions.ShardAdd = action()
				}
				transCtx.shardingDefs[shardingDefName].Spec.LifecycleActions = actions
				calls := 0
				testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
					recorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(
						func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
							calls++
							Expect(req.Action).Should(Equal("udf-" + shardingRemoveShardAction))
							if calls == 1 {
								return kbagentproto.ActionResponse{
									Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress),
								}, nil
							}
							return kbagentproto.ActionResponse{}, nil
						}).Times(2)
				})
				handle := func() error {
					_, err := reconcileActions(
						map[string]*appsv1.Component{shard.Name: shard},
						map[string]*appsv1.Component{shard.Name: shard.DeepCopy()},
						sets.New[string](), sets.New[string](), sets.New(shard.Name))
					return err
				}

				Expect(ictrlutil.IsDelayedRequeueError(handle())).Should(BeTrue())
				Expect(shard.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
				Expect(shard.Annotations).Should(HaveKey(shardingRemoveActionTargetsKey))

				Expect(ictrlutil.IsDelayedRequeueError(handle())).Should(BeTrue())
				Expect(shard.Annotations).ShouldNot(HaveKey(shardingRemoveActionTargetsKey))
				Expect(shard.Annotations).ShouldNot(HaveKey(shardingAddActionTargetsKey))

				if addDefined {
					Expect(shard.Annotations).Should(HaveKey(shardingAddShardKey))
					// Persist fresh add targets before invoking the reverse action.
					Expect(ictrlutil.IsDelayedRequeueError(handle())).Should(BeTrue())
					Expect(shard.Annotations).Should(HaveKey(shardingAddActionTargetsKey))
				} else {
					Expect(shard.Annotations).ShouldNot(HaveKey(shardingAddShardKey))
					Expect(handle()).Should(Succeed())
				}
				Expect(calls).Should(Equal(2))
			}, Entry("with shard-add", true), Entry("without shard-add", false))

			It("rejects malformed persisted targets", func() {
				shard, _ := buildShard("shard-0")
				shard.Annotations[shardingAddActionTargetsKey] = "{"
				_, _, err := getShardingActionTargets(shard, shardingAddActionTargetsKey)
				Expect(err).Should(MatchError(ContainSubstring("invalid " + shardingAddActionTargetsKey)))
			})
		})
	})
})

var _ = Describe("cluster config execution targets", func() {
	newConfig := func(source, hash string) appsv1.ClusterComponentConfig {
		return appsv1.ClusterComponentConfig{
			Name: ptr.To("config"), ConfigHash: ptr.To(hash), Restart: ptr.To(false), Reconfigure: ptr.To(false),
			ExternalManaged: ptr.To(true),
			ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: source},
			}},
		}
	}
	setExecution := func(config *appsv1.ClusterComponentConfig, hash string) {
		config.ConfigHash = ptr.To(hash)
		config.Restart = ptr.To(true)
		config.Reconfigure = ptr.To(true)
		config.ReconfigureAction = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload-" + hash}}}
		config.ReconfigureArgs = [][]string{{"key", hash}}
		config.Variables = map[string]string{"KB_CONFIG_FILES_UPDATED": "checksum-" + hash}
	}

	DescribeTable("applies ordinary Component parent execution updates", func(parentSource bool) {
		running := &appsv1.Component{}
		running.Spec.Configs = []appsv1.ClusterComponentConfig{newConfig("external", "H1")}
		expected := running.DeepCopy()
		setExecution(&expected.Spec.Configs[0], "H2")
		expected.Spec.Configs[0].Variables["user"] = "parent"
		if !parentSource {
			expected.Spec.Configs[0].ConfigMap = nil
		}
		want := expected.DeepCopy()
		want.Spec.Configs[0].ConfigMap = running.Spec.Configs[0].ConfigMap.DeepCopy()

		got := copyAndMergeComponent(running, expected)
		Expect(got).NotTo(BeNil())
		Expect(got.Spec.Configs).To(Equal(want.Spec.Configs))
		Expect(copyAndMergeComponent(got, expected)).To(BeNil())
	}, Entry("with an explicit parent source", true), Entry("with source supplementation", false))

	DescribeTable("uses the whole explicit shard parent config", func(source string, clearedParent bool) {
		running := &appsv1.Component{}
		running.Spec.Configs = []appsv1.ClusterComponentConfig{newConfig("external", "H1")}
		setExecution(&running.Spec.Configs[0], "H1")
		expected := running.DeepCopy()
		expected.Spec.Configs[0] = newConfig(source, "H2")
		setExecution(&expected.Spec.Configs[0], "H2")
		expected.Spec.Configs[0].ConfigMap.Items = []corev1.KeyToPath{{Key: "settings.conf", Path: "projected.conf"}}
		expected.Spec.Configs[0].ConfigMap.Optional = ptr.To(true)
		expected.Spec.Configs[0].ConfigMap.DefaultMode = ptr.To(int32(0600))
		expected.Spec.Configs[0].ExternalManaged = ptr.To(false)
		expected.Spec.Configs[0].Variables["user"] = "parent"
		if clearedParent {
			expected.Spec.Configs[0].ConfigHash = nil
			expected.Spec.Configs[0].Restart = nil
			expected.Spec.Configs[0].Reconfigure = ptr.To(false)
			expected.Spec.Configs[0].ReconfigureAction = nil
			expected.Spec.Configs[0].ReconfigureArgs = nil
			expected.Spec.Configs[0].ExternalManaged = nil
			expected.Spec.Configs[0].Variables = nil
		}
		runningBefore, expectedBefore := running.DeepCopy(), expected.DeepCopy()

		got := copyAndMergeShardComponent(running, expected)
		Expect(got).NotTo(BeNil())
		Expect(got.Spec.Configs).To(Equal(expected.Spec.Configs))
		Expect(copyAndMergeShardComponent(got, expected)).To(BeNil())
		got.Spec.Configs[0].ConfigMap.Items[0].Path = "changed"
		if !clearedParent {
			got.Spec.Configs[0].Variables["user"] = "changed"
			got.Spec.Configs[0].ReconfigureAction.Exec.Command[0] = "changed"
			got.Spec.Configs[0].ReconfigureArgs[0][0] = "changed"
		}
		Expect(running).To(Equal(runningBefore))
		Expect(expected).To(Equal(expectedBefore))
	}, Entry("with the same ConfigMap name", "external", false),
		Entry("with a different ConfigMap name", "replacement", false),
		Entry("with an empty name left for source validation", "", false),
		Entry("with cleared fields and the same ConfigMap name", "external", true))

	DescribeTable("inherits each whole shard config when parent source is absent", func(staleParent, clearedChild bool) {
		parent := newConfig("", "")
		if staleParent {
			setExecution(&parent, "legacy-shared")
		}
		parent.ConfigMap = nil
		parent.ExternalManaged = ptr.To(true)
		parent.Variables = map[string]string{"user": "parent", "new-user": "applied", "KB_CONFIG_FILES_UPDATED": "stale-checksum"}
		expected := &appsv1.Component{}
		expected.Spec.Configs = []appsv1.ClusterComponentConfig{parent}
		expected.Spec.Replicas = 5
		expectedBefore := expected.DeepCopy()
		for i := range 2 {
			local := newConfig(fmt.Sprintf("shard-%d-config", i), "")
			if clearedChild {
				local.ConfigHash = nil
				local.Restart = nil
				local.Reconfigure = nil
				local.ExternalManaged = nil
				if i == 1 {
					local.ConfigHash = ptr.To("")
					local.Restart = ptr.To(false)
					local.Reconfigure = ptr.To(false)
					local.ExternalManaged = ptr.To(false)
					local.Variables = map[string]string{}
				}
			} else {
				setExecution(&local, fmt.Sprintf("shard-%d", i))
				local.ExternalManaged = ptr.To(false)
				local.Variables["user"] = "child"
				local.Variables["old-user"] = "retained"
			}
			local.ConfigMap.Items = []corev1.KeyToPath{{Key: "local.conf", Path: "local.conf"}}
			local.ConfigMap.Optional = ptr.To(false)
			local.ConfigMap.DefaultMode = ptr.To(int32(0400))
			running := &appsv1.Component{}
			running.Spec.Configs = []appsv1.ClusterComponentConfig{local}
			runningBefore := running.DeepCopy()
			want := *local.DeepCopy()

			got := copyAndMergeShardComponent(running, expected)
			Expect(got).NotTo(BeNil())
			Expect(got.Spec.Replicas).To(Equal(int32(5)))
			Expect(got.Spec.Configs).To(Equal([]appsv1.ClusterComponentConfig{want}))
			Expect(copyAndMergeShardComponent(got, expected)).To(BeNil())
			Expect(running).To(Equal(runningBefore))
			Expect(expected).To(Equal(expectedBefore))

			got.Spec.Configs[0].ConfigMap.Items[0].Path = "changed"
			if !clearedChild {
				got.Spec.Configs[0].Variables["user"] = "changed"
				got.Spec.Configs[0].ReconfigureAction.Exec.Command[0] = "changed"
				got.Spec.Configs[0].ReconfigureArgs[0][0] = "changed"
			}
			Expect(running).To(Equal(runningBefore))
			Expect(expected).To(Equal(expectedBefore))
		}
	}, Entry("with no parent execution", false, false),
		Entry("with stale shared parent execution", true, false),
		Entry("with cleared child execution", false, true),
		Entry("with stale parent execution and cleared child execution", true, true))

	It("inherits the whole child config for a name-only parent entry", func() {
		local := newConfig("shard-config", "H1")
		setExecution(&local, "H1")
		local.Variables["user"] = "child"
		running := &appsv1.Component{}
		running.Spec.Configs = []appsv1.ClusterComponentConfig{local}
		expected := &appsv1.Component{}
		expected.Spec.Configs = []appsv1.ClusterComponentConfig{{Name: ptr.To("config")}}
		expected.Spec.Replicas = 5
		want := *local.DeepCopy()

		got := copyAndMergeShardComponent(running, expected)
		Expect(got).NotTo(BeNil())
		Expect(got.Spec.Configs).To(Equal([]appsv1.ClusterComponentConfig{want}))
		Expect(expected.Spec.Configs[0].Variables).To(BeNil())
		Expect(copyAndMergeShardComponent(got, expected)).To(BeNil())
	})

	It("applies the expected config when neither side has a source", func() {
		running := &appsv1.Component{}
		running.Spec.Configs = []appsv1.ClusterComponentConfig{newConfig("", "H1")}
		running.Spec.Configs[0].ConfigMap = nil
		setExecution(&running.Spec.Configs[0], "H1")
		expected := running.DeepCopy()
		expected.Spec.Configs[0] = appsv1.ClusterComponentConfig{
			Name: ptr.To("config"), Variables: map[string]string{"user": "parent"}, ExternalManaged: ptr.To(false),
		}

		got := copyAndMergeShardComponent(running, expected)
		Expect(got).NotTo(BeNil())
		Expect(got.Spec.Configs).To(Equal(expected.Spec.Configs))
		Expect(copyAndMergeShardComponent(got, expected)).To(BeNil())
	})

	It("keeps the whole local config when the parent entry is absent", func() {
		running := &appsv1.Component{}
		local := newConfig("shard-config", "H1")
		setExecution(&local, "H1")
		local.Variables["user"] = "local"
		running.Spec.Configs = []appsv1.ClusterComponentConfig{local}
		expected := &appsv1.Component{}
		expected.Spec.Replicas = 5

		got := copyAndMergeShardComponent(running, expected)
		Expect(got).NotTo(BeNil())
		Expect(got.Spec.Replicas).To(Equal(int32(5)))
		Expect(got.Spec.Configs).To(Equal(running.Spec.Configs))
		Expect(copyAndMergeShardComponent(got, expected)).To(BeNil())
	})
})
