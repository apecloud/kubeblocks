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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
)

var _ = Describe("cluster component status transformer", func() {
	const (
		compDefName = "test-compdef"
	)

	var (
		transCtx *clusterTransformContext
		dag      *graph.DAG
	)

	newDag := func(graphCli model.GraphClient) *graph.DAG {
		dag = graph.NewDAG()
		graphCli.Root(dag, transCtx.OrigCluster, transCtx.Cluster, model.ActionStatusPtr())
		return dag
	}

	normalizeTransformContext := func(transCtx *clusterTransformContext) {
		var (
			cluster = transCtx.Cluster
			err     error
		)
		transformer := clusterNormalizationTransformer{}
		transCtx.components, transCtx.shardings, err = transformer.resolveCompsNShardingsFromSpecified(transCtx, cluster)
		Expect(err).Should(BeNil())

		transCtx.shardingComps, transCtx.shardingCompsWithTpl, err = transformer.buildShardingComps(transCtx)
		Expect(err).Should(BeNil())
	}

	BeforeEach(func() {
		cluster := testapps.NewClusterFactory(testCtx.DefaultNamespace, "test-cluster", "").
			AddComponent("comp1", compDefName).
			AddComponent("comp2", compDefName).
			AddSharding("sharding1", "", compDefName).
			AddSharding("sharding2", "", compDefName).
			GetObject()

		transCtx = &clusterTransformContext{
			Context:       testCtx.Ctx,
			Client:        model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{}}),
			EventRecorder: clusterRecorder,
			Logger:        logger,
			Cluster:       cluster.DeepCopy(),
			OrigCluster:   cluster,
		}
		normalizeTransformContext(transCtx)

		dag = newDag(transCtx.Client.(model.GraphClient))
	})

	It("collects current reconfigure diagnostics for components and every affected shard", func() {
		cluster := transCtx.Cluster
		cluster.Generation = 5
		cluster.UID = "cluster"
		newComp := func(name, shard, reason, message string) *appsv1.Component {
			labels := constant.GetClusterLabels(cluster.Name)
			if shard != "" {
				labels[constant.KBAppShardingNameLabelKey] = shard
			}
			return &appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Name: cluster.Name + "-" + name, Namespace: cluster.Namespace, Generation: 2,
					Labels: labels, Annotations: map[string]string{constant.KubeBlocksGenerationKey: "5"},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(cluster, appsv1.GroupVersion.WithKind("Cluster"))},
				},
				Status: appsv1.ComponentStatus{
					Phase: appsv1.UpdatingComponentPhase, ObservedGeneration: 2,
					Conditions: []metav1.Condition{{
						Type: appsv1.ComponentConditionProgressing, Status: metav1.ConditionTrue,
						Reason: reason, Message: message, ObservedGeneration: 2,
					}},
				},
			}
		}
		const (
			ordinaryMessage = "Pod comp1-0, configuration main: Unknown system variable."
			firstMessage    = "Pod sharding1-0-0, configuration main: Timed out waiting for a response."
			secondMessage   = "Pod sharding1-1-0, configuration main: Invalid value."
		)
		ordinary := newComp("comp1", "", "ReconfigureFailed", ordinaryMessage)
		first := newComp("sharding1-0", "sharding1", "ReconfigureResultUnknown", firstMessage)
		second := newComp("sharding1-1", "sharding1", "ReconfigureFailed", secondMessage)
		ordinary.Status.Message = map[string]string{"existing": "keep"}
		first.Status.Conditions = append(first.Status.Conditions, metav1.Condition{
			Type: appsv1.ComponentConditionProvisioningStarted, Status: metav1.ConditionFalse,
			ObservedGeneration: 2, Message: "missing image",
		})
		transCtx.Client = model.NewGraphClient(&appsutil.MockReader{Objects: []client.Object{ordinary, first, second}})
		transformer := &clusterComponentStatusTransformer{}
		Expect(transformer.Transform(transCtx, dag)).To(Succeed())
		Expect(cluster.Status.Components["comp1"].Message).To(HaveKeyWithValue("Component/"+ordinary.Name, ordinaryMessage))
		Expect(ordinary.Status.Message).To(Equal(map[string]string{"existing": "keep"}))
		messages := cluster.Status.Shardings["sharding1"].Message
		Expect(messages["Component/"+first.Name]).To(ContainSubstring("missing image"))
		Expect(messages["Component/"+first.Name]).To(ContainSubstring(firstMessage))
		Expect(messages["Component/"+second.Name]).To(Equal(secondMessage))

		ordinary.Annotations[constant.KubeBlocksGenerationKey] = "4"
		first.Status.Conditions[0].Reason = "WorkloadNotUpdated"
		Expect(transformer.Transform(transCtx, dag)).To(Succeed())
		Expect(cluster.Status.Shardings["sharding1"].Message).To(Equal(map[string]string{
			"Component/" + first.Name:  "missing image",
			"Component/" + second.Name: secondMessage,
		}))

		second.Generation++
		Expect(transformer.Transform(transCtx, dag)).To(Succeed())
		Expect(cluster.Status.Components["comp1"].Message).To(Equal(ordinary.Status.Message))
		Expect(cluster.Status.Shardings["sharding1"].Message).To(Equal(map[string]string{"Component/" + first.Name: "missing image"}))
	})

	Context("component", func() {
		It("detects pending non-blocking actions", func() {
			comp := &appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{shardingAddShardKey: "pending"},
				},
				Spec: appsv1.ComponentSpec{
					CustomActions: []appsv1.CustomAction{{
						Name:   shardingAddShardAction,
						Action: &appsv1.Action{},
					}},
				},
			}

			Expect(hasPendingNonBlockingAction(comp)).Should(BeFalse())
			comp.Spec.CustomActions[0].Action.NonBlocking = true
			Expect(hasPendingNonBlockingAction(comp)).Should(BeTrue())

			comp.Spec.CustomActions = nil
			comp.Annotations = map[string]string{shardingRemoveActionTargetsKey: `{"version":1}`}
			Expect(hasPendingNonBlockingAction(comp)).Should(BeTrue())
		})

		It("empty", func() {
			transCtx.components = nil

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(BeNil())
		})

		It("comp not created", func() {
			transCtx.Cluster.Status.Components = nil

			// only have comp1 object in the cluster
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp1"))
			Expect(transCtx.Cluster.Status.Components["comp1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp2"))
			Expect(transCtx.Cluster.Status.Components["comp2"].Phase).Should(Equal(appsv1.ComponentPhase("")))
		})

		It("comp spec deleted", func() {
			// have seen the comp1 and comp2 objects in the cluster
			transCtx.Cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
				"comp1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"comp2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp2",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			// delete comp2 from cluster spec
			transCtx.components = transCtx.components[:1]

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp1"))
			Expect(transCtx.Cluster.Status.Components["comp1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp2"))
			Expect(transCtx.Cluster.Status.Components["comp2"].Phase).Should(Equal(appsv1.DeletingComponentPhase))
		})

		It("comp object deleted", func() {
			// have seen the comp1 and comp2 objects in the cluster
			transCtx.Cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
				"comp1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"comp2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			// comp2 object is deleted???
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp1"))
			Expect(transCtx.Cluster.Status.Components["comp1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp2"))
			Expect(transCtx.Cluster.Status.Components["comp2"].Phase).Should(Equal(appsv1.ComponentPhase("")))
		})

		It("comp deleted", func() {
			// have seen the comp1 and comp2 objects in the cluster
			transCtx.Cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
				"comp1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"comp2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			// delete comp2 object
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			// delete comp2 spec
			transCtx.components = transCtx.components[:1]

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(HaveLen(1))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp1"))
			Expect(transCtx.Cluster.Status.Components["comp1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Components).ShouldNot(HaveKey("comp2"))
		})

		It("ok", func() {
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp2",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.CreatingComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp1"))
			Expect(transCtx.Cluster.Status.Components["comp1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp2"))
			Expect(transCtx.Cluster.Status.Components["comp2"].Phase).Should(Equal(appsv1.CreatingComponentPhase))
		})

		It("phase changed", func() {
			transCtx.Cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
				"comp1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"comp2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.UpdatingComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-comp2",
							Labels: map[string]string{
								constant.AppManagedByLabelKey: constant.AppName,
								constant.AppInstanceLabelKey:  transCtx.Cluster.Name,
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.DeletingComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Components).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp1"))
			Expect(transCtx.Cluster.Status.Components["comp1"].Phase).Should(Equal(appsv1.UpdatingComponentPhase))
			Expect(transCtx.Cluster.Status.Components).Should(HaveKey("comp2"))
			Expect(transCtx.Cluster.Status.Components["comp2"].Phase).Should(Equal(appsv1.DeletingComponentPhase))
		})
	})

	Context("sharding", func() {
		It("empty", func() {
			transCtx.shardings = nil

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(BeNil())
		})

		It("sharding not created", func() {
			transCtx.Cluster.Status.Shardings = nil

			// only have sharding1 object in the cluster
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding2"))
			Expect(transCtx.Cluster.Status.Shardings["sharding2"].Phase).Should(Equal(appsv1.ComponentPhase("")))
		})

		It("sharding spec deleted", func() {
			// have seen the sharding1 and sharding2 objects in the cluster
			transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
				"sharding1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"sharding2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding2",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding2",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			// delete sharding2 from cluster spec
			transCtx.shardings = transCtx.shardings[:1]

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding2"))
			Expect(transCtx.Cluster.Status.Shardings["sharding2"].Phase).Should(Equal(appsv1.DeletingComponentPhase))
		})

		It("sharding object deleted", func() {
			// have seen the sharding1 and sharding2 objects in the cluster
			transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
				"sharding1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"sharding2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			// sharding2 object is deleted???
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding2"))
			Expect(transCtx.Cluster.Status.Shardings["sharding2"].Phase).Should(Equal(appsv1.ComponentPhase("")))
		})

		It("sharding deleted", func() {
			// have seen the sharding1 and sharding2 objects in the cluster
			transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
				"sharding1": {
					Phase: appsv1.RunningComponentPhase,
				},
				"sharding2": {
					Phase: appsv1.RunningComponentPhase,
				},
			}

			// delete sharding2 object
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			// delete sharding2 spec
			transCtx.shardings = transCtx.shardings[:1]

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(1))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Components).ShouldNot(HaveKey("sharding2"))
		})

		It("ok", func() {
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding2",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding2",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.CreatingComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding2"))
			Expect(transCtx.Cluster.Status.Shardings["sharding2"].Phase).Should(Equal(appsv1.CreatingComponentPhase))
		})

		It("compose phases", func() {
			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1-01",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1-02",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.CreatingComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.UpdatingComponentPhase))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding2"))
			Expect(transCtx.Cluster.Status.Shardings["sharding2"].Phase).Should(Equal(appsv1.ComponentPhase("")))
		})

		It("phase changed", func() {
			transCtx.Cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{
				"sharding1": {
					Phase: appsv1.CreatingComponentPhase,
				},
			}

			reader := &appsutil.MockReader{
				Objects: []client.Object{
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1-01",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
					&appsv1.Component{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: testCtx.DefaultNamespace,
							Name:      "test-cluster-sharding1-02",
							Labels: map[string]string{
								constant.AppManagedByLabelKey:      constant.AppName,
								constant.AppInstanceLabelKey:       transCtx.Cluster.Name,
								constant.KBAppShardingNameLabelKey: "sharding1",
							},
						},
						Status: appsv1.ComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						},
					},
				},
			}
			transCtx.Client = model.NewGraphClient(reader)

			transformer := &clusterComponentStatusTransformer{}
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveLen(2))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding1"))
			Expect(transCtx.Cluster.Status.Shardings["sharding1"].Phase).Should(Equal(appsv1.RunningComponentPhase))
			Expect(transCtx.Cluster.Status.Shardings).Should(HaveKey("sharding2"))
			Expect(transCtx.Cluster.Status.Shardings["sharding2"].Phase).Should(Equal(appsv1.ComponentPhase("")))
		})
	})
})

var _ = Describe("current Component provisioning diagnostics", func() {
	It("retains every shard diagnostic without mutating Component messages and clears repaired or stale failures", func() {
		cluster := &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{Generation: 7}}
		newComponent := func(name string) *appsv1.Component {
			return &appsv1.Component{ObjectMeta: metav1.ObjectMeta{Name: name, Generation: 3, Annotations: map[string]string{constant.KubeBlocksGenerationKey: "7"}}, Status: appsv1.ComponentStatus{Phase: appsv1.RunningComponentPhase, ObservedGeneration: 3, Message: map[string]string{"existing": "keep"}, Conditions: []metav1.Condition{{Type: appsv1.ComponentConditionProvisioningStarted, Status: metav1.ConditionFalse, Reason: "PreCheckFailed", Message: name + " missing image", ObservedGeneration: 3}}}}
		}
		first, second := newComponent("shard-0"), newComponent("shard-1")
		transformer := &clusterComponentStatusTransformer{}
		status := transformer.clusterCompStatus(cluster, first)
		Expect(status.Phase).Should(Equal(appsv1.RunningComponentPhase))
		Expect(status.ObservedGeneration).Should(Equal(int64(7)))
		Expect(status.UpToDate).Should(BeTrue())
		Expect(status.Message).Should(HaveKeyWithValue("Component/shard-0", "shard-0 missing image"))
		Expect(first.Status.Message).Should(Equal(map[string]string{"existing": "keep"}))
		shards := transformer.clusterShardingStatus(cluster, []*appsv1.Component{first, second})
		Expect(shards.UpToDate).Should(BeTrue())
		Expect(shards.Message).Should(HaveKeyWithValue("Component/shard-0", "shard-0 missing image"))
		Expect(shards.Message).Should(HaveKeyWithValue("Component/shard-1", "shard-1 missing image"))
		first.Status.Conditions[0].Status = metav1.ConditionTrue
		Expect(transformer.clusterCompStatus(cluster, first).Message).Should(Equal(first.Status.Message))
		first.Status.Conditions[0].Status = metav1.ConditionFalse
		first.Status.Conditions[0].ObservedGeneration = 2
		Expect(transformer.clusterCompStatus(cluster, first).Message).Should(Equal(first.Status.Message))
		first.Status.Conditions[0].ObservedGeneration = 3
		first.Annotations[constant.KubeBlocksGenerationKey] = "6"
		Expect(transformer.clusterCompStatus(cluster, first).Message).Should(HaveKeyWithValue("Component/shard-0", "shard-0 missing image"))
		first.Annotations[constant.KubeBlocksGenerationKey] = "7"
		now := metav1.Now()
		first.DeletionTimestamp = &now
		Expect(transformer.clusterCompStatus(cluster, first).Message).Should(Equal(first.Status.Message))
	})
})
