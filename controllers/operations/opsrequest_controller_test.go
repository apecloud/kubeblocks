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
	"reflect"
	"slices"
	"testing"
	"testing/synctest"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/pointer"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/generics"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testk8s "github.com/apecloud/kubeblocks/pkg/testutil/k8s"
	testops "github.com/apecloud/kubeblocks/pkg/testutil/operations"
)

var _ = Describe("OpsRequest Controller", func() {
	const compDefName = "test-compdef"
	const clusterNamePrefix = "test-cluster"
	const mysqlCompName = "mysql"
	const defaultMinReadySeconds = 10

	var (
		_1c1g = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("1"),
			corev1.ResourceMemory: resource.MustParse("1Gi"),
		}
		_2c4g = corev1.ResourceList{
			corev1.ResourceCPU:    resource.MustParse("2"),
			corev1.ResourceMemory: resource.MustParse("4Gi"),
		}
		podAnnotationKey4Test = "component-replicas-test"
	)

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}

		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, intctrlutil.PodSignature, true, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, intctrlutil.OpsRequestSignature, true, inNS, ml)

		// delete cluster(and all dependent sub-resources), cluster definition
		testapps.ClearClusterResourcesWithRemoveFinalizerOption(&testCtx)
		testapps.ClearResources(&testCtx, intctrlutil.StorageClassSignature, ml)

		// non-namespaced
		testapps.ClearResources(&testCtx, intctrlutil.BackupPolicyTemplateSignature, ml)
	}

	BeforeEach(func() {
		cleanEnv()
	})

	AfterEach(func() {
		cleanEnv()
	})

	var (
		compDefObj *appsv1.ComponentDefinition
		clusterObj *appsv1.Cluster
		clusterKey types.NamespacedName
	)

	mockSetClusterStatusPhaseToRunning := func(namespacedName types.NamespacedName) {
		Expect(testapps.GetAndChangeObjStatus(&testCtx, namespacedName,
			func(fetched *appsv1.Cluster) {
				// i.e., add annotation info for the mocked context
				fetched.Status.Phase = appsv1.RunningClusterPhase
				if len(fetched.Status.Components) == 0 {
					fetched.Status.Components = map[string]appsv1.ClusterComponentStatus{}
					for _, v := range fetched.Spec.ComponentSpecs {
						fetched.Status.SetComponentStatus(v.Name, appsv1.ClusterComponentStatus{
							Phase: appsv1.RunningComponentPhase,
						})
					}
					return
				}
				for componentKey, componentStatus := range fetched.Status.Components {
					componentStatus.Phase = appsv1.RunningComponentPhase
					fetched.Status.SetComponentStatus(componentKey, componentStatus)
				}
			})()).ShouldNot(HaveOccurred())
	}

	type verticalScalingContext struct {
		source corev1.ResourceRequirements
		target corev1.ResourceRequirements
	}

	testVerticalScaleCPUAndMemory := func(scalingCtx verticalScalingContext) {
		const opsName = "mysql-verticalscaling"

		By("Create a cluster obj")
		clusterFactory := testapps.NewClusterFactory(testCtx.DefaultNamespace, clusterNamePrefix, "").
			WithRandomName().
			AddComponent(mysqlCompName, compDefName).
			SetReplicas(1).
			SetResources(scalingCtx.source)
		clusterObj = clusterFactory.Create(&testCtx).GetObject()
		clusterKey = client.ObjectKeyFromObject(clusterObj)

		By("Waiting for the cluster enters creating phase")
		Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.CreatingClusterPhase))

		By("mock pods are available and wait for cluster enter running phase")
		podName := fmt.Sprintf("%s-%s-0", clusterObj.Name, mysqlCompName)
		pod := testapps.MockInstanceSetPod(&testCtx, nil, clusterObj.Name, mysqlCompName,
			podName, "leader")

		// the opsRequest will use startTime to check some condition.
		// if there is no sleep for 1 second, unstable error may occur.
		time.Sleep(time.Second)
		lastTransTime := metav1.NewTime(time.Now().Add(-1 * (defaultMinReadySeconds + 1) * time.Second))
		Expect(testapps.ChangeObjStatus(&testCtx, pod, func() {
			testk8s.MockPodAvailable(pod, lastTransTime)
		})).ShouldNot(HaveOccurred())

		itsList := testk8s.ListAndCheckInstanceSetWithComponent(&testCtx, clusterKey, mysqlCompName)
		mysqlIts := &itsList.Items[0]
		Expect(testapps.ChangeObjStatus(&testCtx, mysqlIts, func() {
			testk8s.MockInstanceSetReady(mysqlIts, pod)
		})).ShouldNot(HaveOccurred())
		Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.RunningClusterPhase))

		By("send VerticalScalingOpsRequest successfully")
		opsKey := types.NamespacedName{Name: opsName, Namespace: testCtx.DefaultNamespace}
		verticalScalingOpsRequest := testops.NewOpsRequestObj(opsKey.Name, opsKey.Namespace,
			clusterObj.Name, opsv1alpha1.VerticalScalingType)
		verticalScalingOpsRequest.Spec.VerticalScalingList = []opsv1alpha1.VerticalScaling{
			{
				ComponentOps:         opsv1alpha1.ComponentOps{ComponentName: mysqlCompName},
				ResourceRequirements: scalingCtx.target,
			},
		}
		Expect(testCtx.CreateObj(testCtx.Ctx, verticalScalingOpsRequest)).Should(Succeed())

		By("wait for VerticalScalingOpsRequest is running")
		Eventually(testops.GetOpsRequestPhase(&testCtx, opsKey)).Should(Equal(opsv1alpha1.OpsRunningPhase))

		By("check cluster & component phase as updating")
		Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.UpdatingClusterPhase))
		Eventually(testapps.GetClusterComponentPhase(&testCtx, clusterKey, mysqlCompName)).Should(Equal(appsv1.UpdatingComponentPhase))

		By("mock bring Cluster and changed component back to running status")
		Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(mysqlIts), func(tmpIts *workloads.InstanceSet) {
			testk8s.MockInstanceSetReady(tmpIts, pod)
		})()).ShouldNot(HaveOccurred())
		Eventually(testapps.GetClusterComponentPhase(&testCtx, clusterKey, mysqlCompName)).Should(Equal(appsv1.RunningComponentPhase))
		Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.RunningClusterPhase))

		By("notice opsrequest controller to run")
		testk8s.MockPodIsTerminating(ctx, testCtx, pod)
		testk8s.RemovePodFinalizer(ctx, testCtx, pod)
		testapps.MockInstanceSetPod(&testCtx, nil, clusterObj.Name, mysqlCompName,
			pod.Name, "leader", scalingCtx.target)
		Expect(testapps.ChangeObj(&testCtx, verticalScalingOpsRequest, func(lopsReq *opsv1alpha1.OpsRequest) {
			if lopsReq.Annotations == nil {
				lopsReq.Annotations = map[string]string{}
			}
			lopsReq.Annotations[constant.ReconcileAnnotationKey] = time.Now().Format(time.RFC3339Nano)
		})).ShouldNot(HaveOccurred())

		By("check VerticalScalingOpsRequest succeed")
		Eventually(testops.GetOpsRequestPhase(&testCtx, opsKey)).Should(Equal(opsv1alpha1.OpsSucceedPhase))

		By("check cluster resource requirements changed")
		targetRequests := scalingCtx.target.Requests
		itsList = testk8s.ListAndCheckInstanceSetWithComponent(&testCtx, clusterKey, mysqlCompName)
		mysqlIts = &itsList.Items[0]
		Expect(reflect.DeepEqual(mysqlIts.Spec.Template.Spec.Containers[0].Resources.Requests, targetRequests)).Should(BeTrue())

		By("check OpsRequest reclaimed after ttl")
		Expect(testapps.ChangeObj(&testCtx, verticalScalingOpsRequest, func(lopsReq *opsv1alpha1.OpsRequest) {
			lopsReq.Spec.TTLSecondsAfterSucceed = 1
		})).ShouldNot(HaveOccurred())

		Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(verticalScalingOpsRequest), verticalScalingOpsRequest, false)).Should(Succeed())
	}

	// Scenarios

	// TODO: should focus on OpsRequest control actions, and iterator through all component workload types.
	Context("with Cluster which has MySQL Component", func() {
		BeforeEach(func() {
			By("Create a componentDefinition obj")
			compDefObj = testapps.NewComponentDefinitionFactory(compDefName).
				SetDefaultSpec().
				Create(&testCtx).
				GetObject()

			By("Mock kb-agent client for the default transformer of system accounts provision")
			testapps.MockKBAgentClientDefault()
		})

		It("create cluster by resource, vertical scaling by resource", func() {
			ctx := verticalScalingContext{
				source: corev1.ResourceRequirements{Requests: _1c1g, Limits: _1c1g},
				target: corev1.ResourceRequirements{Requests: _2c4g, Limits: _2c4g},
			}
			testVerticalScaleCPUAndMemory(ctx)
		})
	})

	Context("with Cluster which has MySQL ConsensusSet", func() {
		BeforeEach(func() {
			By("Create a componentDefinition obj")
			compDefObj = testapps.NewComponentDefinitionFactory(compDefName).
				SetDefaultSpec().
				Create(&testCtx).
				GetObject()

			By("Mock kb-agent client for the default transformer of system accounts provision")
			testapps.MockKBAgentClientDefault()
		})

		componentWorkload := func() client.Object {
			itsList := testk8s.ListAndCheckInstanceSetWithComponent(&testCtx, clusterKey, mysqlCompName)
			return &itsList.Items[0]
		}

		mockCompRunning := func(replicas int32, reCreatePod bool) {
			// to wait the component object becomes stable
			compKey := types.NamespacedName{
				Namespace: clusterKey.Namespace,
				Name:      component.FullName(clusterKey.Name, mysqlCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, compKey, func(g Gomega, comp *appsv1.Component) {
				g.Expect(comp.Generation).Should(Equal(comp.Status.ObservedGeneration))
			})).Should(Succeed())

			wl := componentWorkload()
			its, _ := wl.(*workloads.InstanceSet)
			if reCreatePod {
				podList := &corev1.PodList{}
				Expect(k8sClient.List(ctx, podList, client.MatchingLabels{
					constant.AppInstanceLabelKey:    clusterKey.Name,
					constant.KBAppComponentLabelKey: mysqlCompName,
				})).Should(Succeed())
				for i := range podList.Items {
					testk8s.MockPodIsTerminating(ctx, testCtx, &podList.Items[i])
					testk8s.RemovePodFinalizer(ctx, testCtx, &podList.Items[i])
				}
			}
			cluster := &appsv1.Cluster{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(clusterObj), cluster)).Should(Succeed())
			mockPods := testapps.MockInstanceSetPods(&testCtx, its, cluster, mysqlCompName)

			// mock currentRevisions and updateRevisions
			testapps.MockInstanceSetStatus(testCtx, clusterObj, mysqlCompName)
			Expect(testapps.ChangeObjStatus(&testCtx, its, func() {
				testk8s.MockInstanceSetReady(its, mockPods...)
			})).ShouldNot(HaveOccurred())

			Eventually(testapps.GetComponentPhase(&testCtx, compKey)).Should(Equal(appsv1.RunningComponentPhase))
			Eventually(testapps.GetClusterComponentPhase(&testCtx, clusterKey, mysqlCompName)).Should(Equal(appsv1.RunningComponentPhase))
		}

		createMysqlCluster := func(replicas int32) {
			pvcSpec := testapps.NewPVCSpec("1Gi")
			clusterObj = testapps.NewClusterFactory(testCtx.DefaultNamespace, clusterNamePrefix, "").
				WithRandomName().
				AddComponent(mysqlCompName, compDefObj.GetName()).
				SetServiceVersion(compDefObj.Spec.ServiceVersion).
				SetReplicas(replicas).
				AddVolumeClaimTemplate(testapps.DataVolumeName, pvcSpec).
				Create(&testCtx).GetObject()
			clusterKey = client.ObjectKeyFromObject(clusterObj)

			By("mock component is Running")
			mockCompRunning(replicas, false)

			By("mock pvc created")
			for i := 0; i < int(replicas); i++ {
				pvcName := fmt.Sprintf("%s-%s-%s-%d", testapps.DataVolumeName, clusterKey.Name, mysqlCompName, i)
				pvc := testapps.NewPersistentVolumeClaimFactory(testCtx.DefaultNamespace, pvcName, clusterKey.Name,
					mysqlCompName, testapps.DataVolumeName).
					SetStorage("1Gi").
					SetStorageClass(testk8s.DefaultStorageClassName).
					Create(&testCtx).
					GetObject()
				// mock pvc bound
				Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(pvc), func(pvc *corev1.PersistentVolumeClaim) {
					pvc.Status.Phase = corev1.ClaimBound
				})()).ShouldNot(HaveOccurred())
			}

			// mock and wait for the cluster running
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				g.Expect(cluster.Status.ObservedGeneration).Should(Equal(cluster.Generation))
			})).Should(Succeed())
			mockSetClusterStatusPhaseToRunning(clusterKey)
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				g.Expect(cluster.Status.ObservedGeneration).Should(Equal(cluster.Generation))
				g.Expect(cluster.Status.Phase).Should(Equal(appsv1.RunningClusterPhase))
				g.Expect(cluster.Status.Components[mysqlCompName].Phase).Should(Equal(appsv1.RunningComponentPhase))
			})).Should(Succeed())
		}

		createClusterHScaleOps := func(replicaChanges int32, isScaleOut bool) *opsv1alpha1.OpsRequest {
			By("create a opsRequest to horizontal scale")
			opsName := "hscale-ops-" + testCtx.GetRandomStr()
			ops := testops.NewOpsRequestObj(opsName, testCtx.DefaultNamespace,
				clusterObj.Name, opsv1alpha1.HorizontalScalingType)
			ops.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{
				{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: mysqlCompName},
				},
			}
			if isScaleOut {
				ops.Spec.HorizontalScalingList[0].ScaleOut = &opsv1alpha1.ScaleOut{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{
						ReplicaChanges: &replicaChanges,
					},
				}
			} else {
				ops.Spec.HorizontalScalingList[0].ScaleIn = &opsv1alpha1.ScaleIn{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{
						ReplicaChanges: &replicaChanges,
					},
				}
			}
			// for reconciling the ops labels
			ops.Labels = nil
			Expect(testCtx.CreateObj(testCtx.Ctx, ops)).Should(Succeed())
			return ops
		}

		It("issue an VerticalScalingOpsRequest should change Cluster's resource requirements successfully", func() {
			ctx := verticalScalingContext{
				source: corev1.ResourceRequirements{Requests: _1c1g, Limits: _1c1g},
				target: corev1.ResourceRequirements{Requests: _2c4g, Limits: _2c4g},
			}
			testVerticalScaleCPUAndMemory(ctx)
		})

		It("HorizontalScaling when not support snapshot", func() {
			By("init backup policy template, mysql cluster and hscale ops")
			createMysqlCluster(3)
			cluster := &appsv1.Cluster{}
			Expect(testCtx.Cli.Get(testCtx.Ctx, clusterKey, cluster)).Should(Succeed())
			initGeneration := cluster.Status.ObservedGeneration
			Eventually(testapps.GetClusterObservedGeneration(&testCtx, clusterKey)).Should(Equal(initGeneration))

			ops := createClusterHScaleOps(2, true)
			opsKey := client.ObjectKeyFromObject(ops)

			By("expect component is Running if don't support volume snapshot during doing h-scale ops")
			Eventually(testops.GetOpsRequestPhase(&testCtx, opsKey)).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, fetched *appsv1.Cluster) {
				// the cluster spec has been updated by ops-controller to scale out.
				g.Expect(fetched.Generation == initGeneration+1).Should(BeTrue())
				// expect cluster phase is Updating during Hscale.
				g.Expect(fetched.Generation > fetched.Status.ObservedGeneration).Should(BeTrue())
				g.Expect(fetched.Status.Phase).Should(Equal(appsv1.UpdatingClusterPhase))
				// when snapshot is not supported, the expected component phase is running.
				g.Expect(fetched.Status.Components[mysqlCompName].Phase).Should(Equal(appsv1.RunningComponentPhase))
				// expect preCheckFailed condition to occur.
				condition := meta.FindStatusCondition(fetched.Status.Conditions, appsv1.ConditionTypeProvisioningStarted)
				g.Expect(condition).ShouldNot(BeNil())
				g.Expect(condition.Status).Should(BeFalse())
				g.Expect(condition.Reason).Should(Equal("PreCheckFailed"))
				g.Expect(condition.Message).Should(Equal("HorizontalScaleFailed: volume snapshot not support"))
			}))

			By("reset replicas to 3 and cluster phase should be reconciled to Running")
			Expect(testapps.GetAndChangeObj(&testCtx, clusterKey, func(cluster *appsv1.Cluster) {
				cluster.Spec.ComponentSpecs[0].Replicas = int32(3)
			})()).ShouldNot(HaveOccurred())
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, lcluster *appsv1.Cluster) {
				g.Expect(lcluster.Generation == initGeneration+2).Should(BeTrue())
				g.Expect(lcluster.Generation == lcluster.Status.ObservedGeneration).Should(BeTrue())
				g.Expect(cluster.Status.Phase).Should(Equal(appsv1.RunningClusterPhase))
			})).Should(Succeed())
		})

		It("HorizontalScaling when the number of pods is inconsistent with the number of replicas", func() {
			testapps.MockKBAgentClient4HScale(&testCtx, clusterKey, mysqlCompName, podAnnotationKey4Test, 2)

			// create it with new API since the scale-in operation depends on the member leave action.
			By("create a cluster with 3 pods")
			createMysqlCluster(3)

			By("mock component replicas to 4 and actual pods is 3")
			Expect(testapps.ChangeObj(&testCtx, clusterObj, func(clusterObj *appsv1.Cluster) {
				clusterObj.Spec.ComponentSpecs[0].Replicas = 4
			})).Should(Succeed())

			By("scale in the cluster replicas to 2")
			phase := opsv1alpha1.OpsPendingPhase
			ops := createClusterHScaleOps(2, false)
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(ops), func(g Gomega, ops *opsv1alpha1.OpsRequest) {
				phases := []opsv1alpha1.OpsPhase{opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsFailedPhase}
				g.Expect(slices.Contains(phases, ops.Status.Phase)).Should(BeTrue())
				phase = ops.Status.Phase
			})).Should(Succeed())

			// Since the component replicas is different with running pods, the cluster and component phase may be
			// Running or Updating, it depends on the timing of cluster reconciling and ops request submission.
			// If the phase is Updating, ops request will be failed because of cluster phase conflict.
			if phase == opsv1alpha1.OpsFailedPhase {
				return
			}

			By("wait for cluster and component phase are Updating")
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				g.Expect(cluster.Status.Components[mysqlCompName].Phase).Should(Equal(appsv1.UpdatingComponentPhase))
				g.Expect(cluster.Status.Phase).Should(Equal(appsv1.UpdatingClusterPhase))
			})).Should(Succeed())

			By("check the underlying workload been updated")
			expectReplicas := int32(2)
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(componentWorkload()),
				func(g Gomega, its *workloads.InstanceSet) {
					g.Expect(*its.Spec.Replicas).Should(Equal(expectReplicas))
				})).Should(Succeed())
			its := componentWorkload()
			Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(its), func(its *workloads.InstanceSet) {
				its.Spec.Replicas = &expectReplicas
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(componentWorkload()),
				func(g Gomega, its *workloads.InstanceSet) {
					g.Expect(*its.Spec.Replicas).Should(Equal(expectReplicas))
				})).Should(Succeed())

			By("mock scale down successfully by deleting one pod ")
			podName := fmt.Sprintf("%s-%s-%d", clusterObj.Name, mysqlCompName, 2)
			dPodKeys := types.NamespacedName{Name: podName, Namespace: testCtx.DefaultNamespace}
			testapps.DeleteObject(&testCtx, dPodKeys, &corev1.Pod{})

			By("expect opsRequest phase to Succeed after cluster is Running")
			mockCompRunning(expectReplicas, false)
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(ops), func(g Gomega, ops *opsv1alpha1.OpsRequest) {
				g.Expect(ops.Status.Phase).Should(Equal(opsv1alpha1.OpsSucceedPhase))
				g.Expect(ops.Status.Progress).Should(Equal("2/2"))
			})).Should(Succeed())
		})

		It("delete Running opsRequest", func() {
			By("Create a horizontalScaling ops")
			createMysqlCluster(3)
			ops := createClusterHScaleOps(2, true)
			opsKey := client.ObjectKeyFromObject(ops)
			Eventually(testops.GetOpsRequestPhase(&testCtx, opsKey)).Should(Equal(opsv1alpha1.OpsRunningPhase))

			By("check if existing horizontalScaling opsRequest annotation in cluster")
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, tmlCluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(tmlCluster)
				g.Expect(opsSlice).Should(HaveLen(1))
				g.Expect(opsSlice[0].Name).Should(Equal(ops.Name))
			})).Should(Succeed())

			By("delete the Running ops")
			testapps.DeleteObject(&testCtx, opsKey, ops)
			Expect(testapps.ChangeObj(&testCtx, ops, func(lopsReq *opsv1alpha1.OpsRequest) {
				lopsReq.SetFinalizers([]string{})
			})).ShouldNot(HaveOccurred())

			By("check the cluster annotation")
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, tmlCluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(tmlCluster)
				g.Expect(opsSlice).Should(HaveLen(0))
			})).Should(Succeed())
		})

		It("cancel HorizontalScaling opsRequest which is Running", func() {
			By("create cluster and mock it to running")
			oldReplicas := int32(3)
			createMysqlCluster(oldReplicas)
			mockCompRunning(oldReplicas, false)

			By("create a horizontalScaling ops")
			ops := createClusterHScaleOps(2, true)

			By("check the horizontalScaling is running")
			opsKey := client.ObjectKeyFromObject(ops)
			Eventually(testops.GetOpsRequestPhase(&testCtx, opsKey)).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.UpdatingClusterPhase))

			By("cancel the opsRequest")
			Eventually(testapps.ChangeObj(&testCtx, ops, func(opsRequest *opsv1alpha1.OpsRequest) {
				opsRequest.Spec.Cancel = true
			})).Should(Succeed())

			By("check opsRequest is Cancelling")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(ops), func(g Gomega, opsRequest *opsv1alpha1.OpsRequest) {
				g.Expect(opsRequest.Status.Phase).Should(Equal(opsv1alpha1.OpsCancellingPhase))
				g.Expect(opsRequest.Status.CancelTimestamp.IsZero()).Should(BeFalse())
				cancelCondition := meta.FindStatusCondition(opsRequest.Status.Conditions, opsv1alpha1.ConditionTypeCancelled)
				g.Expect(cancelCondition).ShouldNot(BeNil())
				g.Expect(cancelCondition.Reason).Should(Equal(opsv1alpha1.ReasonOpsCanceling))
			})).Should(Succeed())

			By("mock ITS as ready with original replicas")
			itsKey := types.NamespacedName{
				Namespace: clusterKey.Namespace,
				Name:      constant.GenerateWorkloadNamePattern(clusterKey.Name, mysqlCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, itsKey, func(g Gomega, its *workloads.InstanceSet) {
				g.Expect(*its.Spec.Replicas).Should(Equal(oldReplicas))
			})).Should(Succeed())
			Expect(testapps.GetAndChangeObjStatus(&testCtx, itsKey, func(its *workloads.InstanceSet) {
				testk8s.MockInstanceSetReady(its, testapps.MockInstanceSetPods(&testCtx, its, clusterObj, mysqlCompName)...)
			})()).ShouldNot(HaveOccurred())

			By("opsRequest phase should be Cancelled")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(ops), func(g Gomega, opsRequest *opsv1alpha1.OpsRequest) {
				g.Expect(opsRequest.Status.Phase).Should(Equal(opsv1alpha1.OpsCancelledPhase))
				cancelCondition := meta.FindStatusCondition(opsRequest.Status.Conditions, opsv1alpha1.ConditionTypeCancelled)
				g.Expect(cancelCondition).ShouldNot(BeNil())
				g.Expect(cancelCondition.Reason).Should(Equal(opsv1alpha1.ReasonOpsCancelSucceed))
			})).Should(Succeed())

			By("cluster phase should be Running and delete the opsRequest annotation")
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, tmlCluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(tmlCluster)
				g.Expect(opsSlice).Should(HaveLen(0))
				g.Expect(tmlCluster.Status.Phase).Should(Equal(appsv1.RunningClusterPhase))
			})).Should(Succeed())

			By("check OpsRequest reclaimed after ttl")
			Expect(testapps.ChangeObj(&testCtx, ops, func(lopsReq *opsv1alpha1.OpsRequest) {
				lopsReq.Spec.TTLSecondsAfterUnsuccessfulCompletion = 1
			})).ShouldNot(HaveOccurred())

			Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(ops), ops, false)).Should(Succeed())
		})

		createRestartOps := func(clusterName string, index int, force ...bool) *opsv1alpha1.OpsRequest {
			opsName := fmt.Sprintf("restart-ops-%d", index)
			ops := testops.NewOpsRequestObj(opsName, testCtx.DefaultNamespace,
				clusterName, opsv1alpha1.RestartType)
			ops.Spec.RestartList = []opsv1alpha1.ComponentOps{
				{ComponentName: mysqlCompName},
			}
			if len(force) > 0 {
				ops.Spec.Force = force[0]
			}
			return testops.CreateOpsRequest(ctx, testCtx, ops)
		}

		It("test opsRequest queue", func() {
			By("create cluster and mock it to running")
			replicas := int32(3)
			createMysqlCluster(replicas)
			mockCompRunning(replicas, false)

			By("create first restart ops")
			time.Sleep(time.Second)
			ops1 := createRestartOps(clusterObj.Name, 1)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.UpdatingClusterPhase))

			By("create second restart ops")
			ops2 := createRestartOps(clusterObj.Name, 2)
			Eventually(testapps.ChangeObj(&testCtx, ops2, func(request *opsv1alpha1.OpsRequest) {
				if request.Annotations == nil {
					request.Annotations = map[string]string{}
				}
				request.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = ops1.Name
			})).Should(Succeed())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops2))).Should(Equal(opsv1alpha1.OpsPendingPhase))

			By("create third restart ops")
			ops3 := createRestartOps(clusterObj.Name, 3)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops3))).Should(Equal(opsv1alpha1.OpsPendingPhase))

			By("expect for all opsRequests in the queue")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(g Gomega, cluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(len(opsSlice)).Should(Equal(3))
				// ops1 is running
				g.Expect(opsSlice[0].InQueue).Should(BeFalse())
				g.Expect(opsSlice[1].InQueue).Should(BeTrue())
				g.Expect(opsSlice[2].InQueue).Should(BeTrue())
			})).Should(Succeed())

			By("mock ops1 phase to Succeed")
			mockCompRunning(replicas, true)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(opsv1alpha1.OpsSucceedPhase))
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(ops2), func(g Gomega, opsRequest *opsv1alpha1.OpsRequest) {
				g.Expect(opsRequest.Annotations[constant.ReconcileAnnotationKey]).ShouldNot(BeEmpty())
			})).Should(Succeed())

			By("expect for next ops is Running")
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops2))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(g Gomega, cluster *appsv1.Cluster) {
				// ops1 should be dequeue
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(len(opsSlice)).Should(Equal(2))
				g.Expect(opsSlice[0].InQueue).Should(BeFalse())
				g.Expect(opsSlice[1].InQueue).Should(BeTrue())
			})).Should(Succeed())

			// TODO: test head opsRequest phase is Failed by mocking pod is Failed
		})

		It("hands off running and pending restarts to a forced restart", func() {
			By("create cluster and mock it to running")
			replicas := int32(3)
			createMysqlCluster(replicas)
			mockCompRunning(replicas, false)

			By("create first restart ops")
			time.Sleep(time.Second)
			ops1 := createRestartOps(clusterObj.Name, 1)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.UpdatingClusterPhase))

			By("create secondary restart ops")
			ops2 := createRestartOps(clusterObj.Name, 2)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops2))).Should(Equal(opsv1alpha1.OpsPendingPhase))

			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(queue).To(HaveLen(2))
				g.Expect(queue[1].Name).To(Equal(ops2.Name))
				g.Expect(queue[1].InQueue).To(BeTrue())
			})).Should(Succeed())

			By("create third restart ops with force flag")
			ops3 := createRestartOps(clusterObj.Name, 3, true)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops3))).Should(Equal(opsv1alpha1.OpsRunningPhase))

			By("expect only the forced restart to remain in the queue")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(g Gomega, cluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(len(opsSlice)).Should(Equal(1))
				g.Expect(opsSlice[0].Name).To(Equal(ops3.Name))
				g.Expect(opsSlice[0].InQueue).Should(BeFalse())
			})).Should(Succeed())

			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(opsv1alpha1.OpsAbortedPhase))
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops2))).Should(Equal(opsv1alpha1.OpsAbortedPhase))

			By("mock component to running and expect op3 phase to Succeed")
			mockCompRunning(replicas, true)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops3))).Should(Equal(opsv1alpha1.OpsSucceedPhase))
		})

		It("test opsRequest queue for QueueBySelf", func() {
			By("create cluster and mock it to running")
			replicas := int32(3)
			createMysqlCluster(replicas)
			mockCompRunning(replicas, false)

			By("create first restart ops")
			time.Sleep(time.Second)
			restartOps1 := createRestartOps(clusterObj.Name, 0)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(restartOps1))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.GetClusterPhase(&testCtx, clusterKey)).Should(Equal(appsv1.UpdatingClusterPhase))

			createExposeOps := func(clusterName string, index int, exposeSwitch opsv1alpha1.ExposeSwitch) *opsv1alpha1.OpsRequest {
				ops := testops.NewOpsRequestObj(fmt.Sprintf("expose-ops-%d", index), testCtx.DefaultNamespace,
					clusterName, opsv1alpha1.ExposeType)
				ops.Spec.ExposeList = []opsv1alpha1.Expose{
					{
						ComponentName: mysqlCompName,
						Switch:        exposeSwitch,
						Services: []opsv1alpha1.OpsService{
							{
								Name:         "svc1",
								ServiceType:  corev1.ServiceTypeLoadBalancer,
								RoleSelector: testapps.Leader,
								Ports: []corev1.ServicePort{
									{Name: "port1", Port: 3306, TargetPort: intstr.IntOrString{Type: intstr.String, StrVal: "mysql"}},
								},
							},
						},
					},
				}
				return testops.CreateOpsRequest(ctx, testCtx, ops)
			}
			By("create expose ops which needs to queue by self")
			exposeOps1 := createExposeOps(clusterObj.Name, 1, opsv1alpha1.EnableExposeSwitch)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(exposeOps1))).Should(Equal(opsv1alpha1.OpsRunningPhase))

			By("create secondary restart ops and expect it to Pending")
			restartOps2 := createRestartOps(clusterObj.Name, 2)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(restartOps2))).Should(Equal(opsv1alpha1.OpsPendingPhase))

			By("create secondary expose ops and expect it to Pending")
			exposeOps2 := createExposeOps(clusterObj.Name, 3, opsv1alpha1.DisableExposeSwitch)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(exposeOps2))).Should(Equal(opsv1alpha1.OpsPendingPhase))

			By("check opsRequest queue")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(g Gomega, cluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(len(opsSlice)).Should(Equal(4))
				// restartOps1 is running
				g.Expect(opsSlice[0].InQueue).Should(BeFalse())
				// exposOps1 is running
				g.Expect(opsSlice[1].InQueue).Should(BeFalse())
				// restartOps2 type is pending
				g.Expect(opsSlice[2].InQueue).Should(BeTrue())
				// exposOps2 is pending
				g.Expect(opsSlice[3].InQueue).Should(BeTrue())
			})).Should(Succeed())

			By("mock component to running and expect restartOps1 phase to Succeed")
			mockCompRunning(replicas, true)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(restartOps1))).Should(Equal(opsv1alpha1.OpsSucceedPhase))

			By("mock loadBalance service is ready")
			Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKey{Name: fmt.Sprintf("%s-%s-svc1", clusterObj.Name, mysqlCompName), Namespace: testCtx.DefaultNamespace}, func(svc *corev1.Service) {
				svc.Status.LoadBalancer.Ingress = []corev1.LoadBalancerIngress{{Hostname: "test", IP: "192.168.1.110"}}
			})()).Should(Succeed())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(exposeOps1))).Should(Equal(opsv1alpha1.OpsSucceedPhase))

			By("expect restartOps2 to Running and exposeOps2 to Succeed")
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(restartOps2))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(exposeOps2))).Should(Equal(opsv1alpha1.OpsSucceedPhase))
		})

		It("test opsRequest timeout", func() {
			By("create cluster and mock it to running")
			replicas := int32(3)
			createMysqlCluster(replicas)
			mockCompRunning(replicas, false)

			By("create a opsRequest and specified the timeoutSeconds to 1")
			ops := testops.NewOpsRequestObj("restart-ops-1", testCtx.DefaultNamespace,
				clusterObj.Name, opsv1alpha1.HorizontalScalingType)
			ops.Spec.TimeoutSeconds = pointer.Int32(1)
			ops.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{
				{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: mysqlCompName},
					ScaleOut:     &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)}},
				},
			}
			testops.CreateOpsRequest(ctx, testCtx, ops)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops))).Should(Equal(opsv1alpha1.OpsRunningPhase))

			By("create a next opsRequest")
			ops1 := createRestartOps(clusterObj.Name, 2, true)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(opsv1alpha1.OpsPendingPhase))

			By("mock timeout")
			time.Sleep(time.Second)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops))).Should(Equal(opsv1alpha1.OpsAbortedPhase))

			By("expect for the next ops is running")
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).ShouldNot(Equal(opsv1alpha1.OpsPendingPhase))
		})
	})

	Context("Restart preemption", func() {
		// Drive each worker separately so a competing reconcile can run at a specific API write.
		var (
			r       *OpsRequestReconciler
			cluster *appsv1.Cluster
			a, b    *opsv1alpha1.OpsRequest
		)

		setup := func(kind opsv1alpha1.OpsType) {
			GinkgoHelper()
			cluster = testapps.NewClusterFactory("default", "demo", "").AddComponent("db", "mysql").Get()
			cluster.UID = "cluster"
			cluster.Spec.ComponentSpecs[0].Replicas = 1
			cluster.Status.Phase = appsv1.RunningClusterPhase
			cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{"db": {Phase: appsv1.RunningComponentPhase}}
			compDef := testapps.NewComponentDefinitionFactory("mysql").SetDefaultSpec().GetObject()
			a = testops.NewOpsRequestObj("restart-a", cluster.Namespace, cluster.Name, opsv1alpha1.RestartType)
			a.UID = "uid-a"
			a.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
			b = testops.NewOpsRequestObj("request-b", cluster.Namespace, cluster.Name, kind)
			b.UID = "uid-b"
			if kind == opsv1alpha1.RestartType {
				b.Spec.RestartList = a.Spec.RestartList
				b.Spec.Force = true
			}
			for _, op := range []*opsv1alpha1.OpsRequest{a, b} {
				op.Finalizers = []string{constant.OpsRequestFinalizerName}
				op.Status.Phase = opsv1alpha1.OpsPendingPhase
			}
			a.Annotations = map[string]string{"keep": "a"}
			b.Annotations = map[string]string{"keep": "b"}
			scheme := k8sClient.Scheme()
			base := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cluster, a).
				WithObjects(cluster, compDef, a, b).Build()
			r = &OpsRequestReconciler{Client: base, apiReader: base, Scheme: scheme, Recorder: record.NewFakeRecorder(100)}
		}
		reload := func(objects ...client.Object) {
			GinkgoHelper()
			for _, obj := range objects {
				Expect(r.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
			}
		}
		queue := func() []opsv1alpha1.OpsRecorder {
			GinkgoHelper()
			reload(cluster)
			entries, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
			Expect(err).NotTo(HaveOccurred())
			return entries
		}
		restartTime := func() string {
			GinkgoHelper()
			reload(cluster)
			return cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey]
		}
		request := func(op *opsv1alpha1.OpsRequest) reconcile.Request {
			return reconcile.Request{NamespacedName: client.ObjectKeyFromObject(op)}
		}
		step := func(op *opsv1alpha1.OpsRequest) reconcile.Result {
			GinkgoHelper()
			result, err := r.Reconcile(ctx, request(op))
			Expect(err).NotTo(HaveOccurred())
			reload(op)
			return result
		}
		remove := func(op *opsv1alpha1.OpsRequest) {
			GinkgoHelper()
			Expect(r.Delete(ctx, op)).To(Succeed())
			_, err := r.Reconcile(ctx, request(op))
			Expect(err).NotTo(HaveOccurred())
		}
		notify := func(target, sender *opsv1alpha1.OpsRequest) {
			GinkgoHelper()
			key := constant.PreemptRequestPrefix + string(sender.UID)
			for range 5 {
				result := step(sender)
				reload(target)
				Expect(target.IsComplete()).To(BeFalse())
				Expect(sender.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				if target.Annotations[key] != "" {
					Expect(result.RequeueAfter).To(BeNumerically(">", 0))
					Expect(sender.Annotations[constant.PreemptWaitAnnotationKey]).NotTo(BeEmpty())
					return
				}
			}
			Fail("the sender did not notify the target")
		}
		finishHandoff := func(target, sender *opsv1alpha1.OpsRequest) {
			GinkgoHelper()
			for range 6 {
				step(target)
				step(sender)
				if sender.Status.Phase == opsv1alpha1.OpsRunningPhase {
					break
				}
			}
			reload(target, cluster)
			Expect(sender.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		}

		Context("when preemption requires disabling HA", func() {
			var ha *corev1.ConfigMap
			prepare := func(kind opsv1alpha1.OpsType) {
				GinkgoHelper()
				setup(kind)
				ha = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Name: "ha", Namespace: b.Namespace, Annotations: map[string]string{"enable": "true"},
				}}
				b.Spec.Force = true
				b.Annotations[constant.DisableHAAnnotationKey] = ha.Name
				Expect(r.Update(ctx, b)).To(Succeed())
				step(a)
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				step(b)
			}

			It("keeps HA enabled if a waiting Stop is deleted", func() {
				prepare(opsv1alpha1.StopType)
				Expect(r.Create(ctx, ha)).To(Succeed())
				notify(a, b)
				remove(b)
				step(a)
				reload(ha, cluster)
				Expect(ha.Annotations["enable"]).To(Equal("true"))
				Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			})

			It("retries a missing config and a rejected update without preempting Restart", func() {
				prepare(opsv1alpha1.RestartType)
				for range 3 {
					Expect(step(b).RequeueAfter).To(BeNumerically(">", 0))
					reload(a)
					Expect(a.Annotations).NotTo(HaveKey(constant.PreemptRequestPrefix + string(b.UID)))
				}
				Expect(r.Create(ctx, ha)).To(Succeed())
				denied := errors.New("HA update rejected")
				worker := *r
				worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
					Update: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
						if _, ok := obj.(*corev1.ConfigMap); ok {
							return denied
						}
						return cli.Update(ctx, obj, opts...)
					},
				})
				_, err := worker.Reconcile(ctx, request(b))
				Expect(err).To(MatchError(denied))
				reload(a, ha)
				Expect(a.Annotations).NotTo(HaveKey(constant.PreemptRequestPrefix + string(b.UID)))
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				Expect(ha.Annotations["enable"]).To(Equal("true"))
				finishHandoff(a, b)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
			})

			It("consumes a cancelled target's acknowledgement while another target is blocked by HA", func() {
				prepare(opsv1alpha1.StopType)
				c := a.DeepCopy()
				c.Name, c.UID, c.ResourceVersion = "restart-c", "uid-c", ""
				c.Status = opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase}
				Expect(r.Create(ctx, c)).To(Succeed())
				step(c)
				step(b)
				Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).To(ContainSubstring(string(c.UID)))
				c.Spec.Cancel = true
				Expect(r.Update(ctx, c)).To(Succeed())
				step(c)
				Expect(c.Status.Phase).To(Equal(opsv1alpha1.OpsCancelledPhase))

				Expect(step(b).RequeueAfter).To(BeNumerically(">", 0))
				step(c)
				reload(a, b)
				Expect(a.Annotations).NotTo(HaveKey(constant.PreemptRequestPrefix + string(b.UID)))
				Expect(b.Annotations).To(HaveKey(constant.PreemptAckPrefix + string(c.UID)))
				Expect(step(b).RequeueAfter).To(BeNumerically(">", 0))
				Expect(b.Annotations).NotTo(HaveKey(constant.PreemptAckPrefix + string(c.UID)))
				Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).To(ContainSubstring(string(a.UID)))
				Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).NotTo(ContainSubstring(string(c.UID)))
			})

			It("withdraws a stale notification and retries it after HA recovers", func() {
				prepare(opsv1alpha1.StopType)
				Expect(r.Create(ctx, ha)).To(Succeed())
				notify(a, b)
				reload(ha)
				Expect(ha.Annotations["enable"]).To(Equal("true"))
				Expect(r.Delete(ctx, ha)).To(Succeed())
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				Expect(a.Annotations).To(Equal(map[string]string{"keep": "a"}))
				Expect(step(b).RequeueAfter).To(BeNumerically(">", 0))
				reload(a)
				Expect(a.Annotations).NotTo(HaveKey(constant.PreemptRequestPrefix + string(b.UID)))
				Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).NotTo(BeEmpty())
				ha.ResourceVersion = ""
				Expect(r.Create(ctx, ha)).To(Succeed())
				notify(a, b)
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				By("allowing dequeue and acknowledgement even when HA disappears again")
				Expect(r.Delete(ctx, ha)).To(Succeed())
				step(a)
				step(a)
				reload(b)
				Expect(b.Annotations).To(HaveKey(constant.PreemptAckPrefix + string(a.UID)))
				step(b)
				Expect(step(b).RequeueAfter).To(BeNumerically(">", 0))
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				ha.ResourceVersion = ""
				Expect(r.Create(ctx, ha)).To(Succeed())
				step(b)
				reload(ha, cluster)
				Expect(ha.Annotations["enable"]).To(Equal("false"))
				Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			})
		})

		It("rejects a stale Running write and retries a lost acknowledgement after dequeue", func() {
			setup(opsv1alpha1.RestartType)
			step(a)
			By("delivering B's request after A updates the Cluster but before A publishes Running")
			base := r.Client.(client.WithWatch)
			worker := *r
			worker.Client = interceptor.NewClient(base, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if op, ok := obj.(*opsv1alpha1.OpsRequest); ok && op.Status.Phase == opsv1alpha1.OpsRunningPhase {
						notify(a, b)
					}
					return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
				},
			})
			_, err := worker.Reconcile(ctx, request(a))
			Expect(apierrors.IsConflict(err)).To(BeTrue(), "stale Running write returned %v", err)
			reload(a)
			Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			Expect(restartTime()).NotTo(BeEmpty())

			By("committing Aborted before releasing the queue entry")
			step(a)
			Expect(queue()).To(HaveLen(2))
			Expect(a.IsComplete()).To(BeTrue())
			Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
			completed := a.Status.CompletionTimestamp
			Expect(completed.IsZero()).To(BeFalse())
			step(a)
			Expect(queue()).To(ConsistOf(HaveField("Name", b.Name)))

			By("restarting the controller before A acknowledges its exit")
			r = &OpsRequestReconciler{Client: base, apiReader: base, Scheme: r.Scheme, Recorder: r.Recorder}
			step(b)
			Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).NotTo(BeEmpty())

			By("losing the response after the acknowledgement reaches storage")
			lost := errors.New("ack response lost")
			worker.Client = interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if err := cli.Patch(ctx, obj, patch, opts...); err != nil {
						return err
					}
					if obj.GetName() == b.Name {
						return lost
					}
					return nil
				},
			})
			_, err = worker.Reconcile(ctx, request(a))
			Expect(err).To(MatchError(lost))
			reload(b)
			Expect(b.Annotations[constant.PreemptAckPrefix+string(a.UID)]).NotTo(BeEmpty())
			for range 3 {
				step(b)
				step(a)
			}
			reload(b)
			Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
			Expect(a.Status.CompletionTimestamp).To(Equal(completed))
			Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			Expect(a.Annotations).To(Equal(map[string]string{"keep": "a"}))
			Expect(b.Annotations).To(Equal(map[string]string{"keep": "b"}))
		})

		Context("when Stop preempts a pending Restart", func() {
			BeforeEach(func() { setup(opsv1alpha1.StopType) })
			checkStop := func() {
				GinkgoHelper()
				notify(a, b)
				reload(cluster)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				Expect(ptr.Deref(cluster.Spec.ComponentSpecs[0].Stop, false)).To(BeFalse())
				finishHandoff(a, b)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))
				Expect(restartTime()).To(BeEmpty())
			}

			It("aborts a conflicting Start before waiting for Restart", func() {
				start := b.DeepCopy()
				start.Name, start.UID, start.ResourceVersion = "start", "uid-start", ""
				start.Spec.Type = opsv1alpha1.StartType
				start.Labels[constant.OpsRequestTypeLabelKey] = string(opsv1alpha1.StartType)
				Expect(r.Create(ctx, start)).To(Succeed())
				b.Spec.Force = true
				Expect(r.Update(ctx, b)).To(Succeed())
				step(start)
				step(a)
				step(b)
				reload(start, a)
				Expect(start.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				By("resuming Start as soon as Stop yields")
				step(b)
				step(start)
				reload(b, cluster)
				Expect(start.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(ptr.Deref(cluster.Spec.ComponentSpecs[0].Stop, false)).To(BeFalse())
				checkStop()
			})

			It("also waits for a Restart queued after Stop", func() {
				step(b)
				step(a)
				checkStop()
			})
		})

		Context("when natural completion is interrupted after dequeue", func() {
			checkStaleRead := func(stale *opsv1alpha1.OpsRequest) {
				GinkgoHelper()
				worker := *r
				worker.apiReader = r.Client
				worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
					Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if op, ok := obj.(*opsv1alpha1.OpsRequest); ok && key == client.ObjectKeyFromObject(stale) {
							stale.DeepCopyInto(op)
							return nil
						}
						return cli.Get(ctx, key, obj, opts...)
					},
					Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
						return errors.New("stale reconcile attempted a Cluster update")
					},
					SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
						return errors.New("stale reconcile attempted a status change")
					},
				})
				result, err := worker.Reconcile(ctx, request(stale))
				Expect(err).NotTo(HaveOccurred())
				Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			}
			DescribeTable("rechecks readiness before handing off", func(ready bool) {
				setup(opsv1alpha1.RestartType)
				step(a)
				step(a)
				reload(cluster)
				// Restart completion here requires a ready Pod created after the restart began.
				labels := constant.GetCompLabels(cluster.Name, "db")
				labels[constant.RoleLabelKey] = "primary"
				pod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{Namespace: a.Namespace, Name: "demo-db-0", Labels: labels, CreationTimestamp: metav1.Now()},
					Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
				}
				Expect(r.Create(ctx, pod)).To(Succeed())
				step(b)
				beforeWait := b.DeepCopy()
				By("delivering B's request while A is completing and interrupting the terminal write")
				worker := *r
				interrupted := errors.New("interrupted after dequeue")
				worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
					Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						err := cli.Get(ctx, key, obj, opts...)
						if key == client.ObjectKeyFromObject(a) {
							notify(a, b)
						}
						return err
					},
					SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
						if op, ok := obj.(*opsv1alpha1.OpsRequest); ok && op.Status.Phase == opsv1alpha1.OpsSucceedPhase {
							return interrupted
						}
						return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
					},
				})
				_, err := worker.Reconcile(ctx, request(a))
				Expect(err).To(MatchError(interrupted))
				reload(a)
				Expect(queue()).To(ConsistOf(HaveField("Name", b.Name)))
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				checkStaleRead(beforeWait)
				step(b)
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))

				wantPhase, wantProgress := opsv1alpha1.OpsSucceedPhase, "1/1"
				if !ready {
					wantPhase, wantProgress = opsv1alpha1.OpsAbortedPhase, "0/1"
					pod.Status.Conditions[0].Status = corev1.ConditionFalse
					Expect(r.Status().Update(ctx, pod)).To(Succeed())
				}
				beforeCompletion := a.DeepCopy()
				step(a)
				Expect(a.Status.Phase).To(Equal(wantPhase))
				Expect(a.Status.Progress).To(Equal(wantProgress))
				Expect(a.Status.CompletionTimestamp.IsZero()).To(BeFalse())
				checkStaleRead(beforeCompletion)
				finishHandoff(a, b)
				Expect(a.Status.Phase).To(Equal(wantPhase))
			},
				Entry("preserves natural completion", true),
				Entry("exits when readiness is lost", false),
			)
		})

		It("ignores a request from a deleted sender after its name is reused", func() {
			setup(opsv1alpha1.RestartType)
			step(a)
			notify(a, b)
			remove(b)
			b.UID, b.ResourceVersion, b.Status = "replacement", "", opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase}
			b.Annotations = nil
			Expect(r.Create(ctx, b)).To(Succeed())
			step(b)
			step(a)
			step(a)
			reload(b)
			Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			Expect(a.Annotations).To(Equal(map[string]string{"keep": "a"}))
			Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
		})

		It("keeps C waiting for A even after B acknowledges C", func() {
			setup(opsv1alpha1.RestartType)
			step(a)
			notify(a, b)
			c := b.DeepCopy()
			c.Name, c.UID, c.ResourceVersion = "restart-c", "uid-c", ""
			c.Status = opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase}
			c.Annotations = nil
			Expect(r.Create(ctx, c)).To(Succeed())
			notify(b, c)
			reload(a)
			for _, uid := range []string{string(b.UID), string(c.UID)} {
				Expect(a.Annotations[constant.PreemptRequestPrefix+uid]).NotTo(BeEmpty())
			}
			By("letting B exit while A has yet to process either request")
			for range 4 {
				step(b)
				step(c)
			}
			reload(a, b)
			Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
			Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).To(BeEmpty())
			Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			Expect(c.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			Expect(restartTime()).To(BeEmpty())
			finishHandoff(a, c)
			Expect(queue()).To(ConsistOf(HaveField("Name", c.Name)))
			Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
			Expect(c.Annotations).To(BeEmpty())
			Expect(a.Annotations).To(Equal(map[string]string{"keep": "a"}))
		})

		Context("when a Creating Restart loses its queue entry", func() {
			interruptStatus := func(target *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
				GinkgoHelper()
				lost := errors.New("interrupted status update")
				worker := *r
				worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
					SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
						if op, ok := obj.(*opsv1alpha1.OpsRequest); ok && op.Name == target.Name && op.Status.Phase == phase {
							return lost
						}
						return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
					},
				})
				_, err := worker.Reconcile(ctx, request(target))
				Expect(err).To(MatchError(lost))
				reload(target)
				Expect(target.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			}
			// Make validation fail and interrupt both status writes after dequeue.
			interruptCreating := func(op *opsv1alpha1.OpsRequest) {
				GinkgoHelper()
				reload(cluster)
				cluster.Spec.ComponentSpecs[0].Name = "other"
				Expect(r.Update(ctx, cluster)).To(Succeed())
				interruptStatus(op, opsv1alpha1.OpsFailedPhase)
				Expect(queue()).NotTo(ContainElement(HaveField("Name", op.Name)))
				cluster.Spec.ComponentSpecs[0].Name = "db"
				Expect(r.Update(ctx, cluster)).To(Succeed())
			}

			It("reuses the original restart timestamp and polls for progress", func() {
				setup(opsv1alpha1.RestartType)
				step(a)
				interruptStatus(a, opsv1alpha1.OpsRunningPhase)
				stamp := restartTime()
				Expect(stamp).NotTo(BeEmpty())
				interruptCreating(a)
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				Expect(restartTime()).To(Equal(stamp))
				Expect(step(a).RequeueAfter).To(BeNumerically(">", 0))
			})

			It("waits for a previous target that also dequeued without issuing a new request", func() {
				setup(opsv1alpha1.RestartType)
				step(a)
				step(b)
				step(b)
				interruptCreating(b)
				interruptCreating(a)
				step(b)
				reload(a)
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(restartTime()).To(BeEmpty())
				Expect(a.Annotations[constant.PreemptRequestPrefix+string(b.UID)]).To(BeEmpty())
				remove(a)
				step(b)
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			})

			It("recovers through a chain of dequeued Restarts behind a dependent Stop", func() {
				setup(opsv1alpha1.RestartType)
				aux := cluster.Spec.ComponentSpecs[0]
				aux.Name = "aux"
				cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, aux)
				Expect(r.Update(ctx, cluster)).To(Succeed())
				c := b.DeepCopy()
				c.Name, c.UID, c.ResourceVersion = "restart-c", "uid-c", ""
				c.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "aux"}}
				Expect(r.Create(ctx, c)).To(Succeed())
				b.Spec.RestartList = append(b.Spec.RestartList, c.Spec.RestartList...)
				Expect(r.Update(ctx, b)).To(Succeed())
				d := a.DeepCopy()
				d.Name, d.UID, d.ResourceVersion = "stop-d", "uid-d", ""
				d.Spec.Type, d.Spec.RestartList = opsv1alpha1.StopType, nil
				d.Labels = map[string]string{constant.AppInstanceLabelKey: cluster.Name, constant.OpsRequestTypeLabelKey: string(d.Spec.Type)}
				d.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = c.Name

				By("saving C's wait for B and B's wait for A before notifying either target")
				step(a)
				step(b)
				step(b)
				step(c)
				step(c)
				Expect(c.Annotations[constant.PreemptWaitAnnotationKey]).To(ContainSubstring(string(b.UID)))
				Expect(c.Annotations[constant.PreemptWaitAnnotationKey]).NotTo(ContainSubstring(string(a.UID)))
				interruptCreating(a)
				interruptCreating(b)
				reload(cluster)
				cluster.Spec.ComponentSpecs = cluster.Spec.ComponentSpecs[:1]
				Expect(r.Update(ctx, cluster)).To(Succeed())
				interruptStatus(c, opsv1alpha1.OpsFailedPhase)
				Expect(queue()).To(BeEmpty())
				cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, aux)
				Expect(r.Update(ctx, cluster)).To(Succeed())

				By("admitting D while it still depends on C")
				Expect(r.Create(ctx, d)).To(Succeed())
				step(d)
				Expect(d.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				Expect(queue()).To(ConsistOf(HaveField("InQueue", false)))
				step(c)
				step(b)
				Expect(restartTime()).To(BeEmpty())
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				Expect(restartTime()).NotTo(BeEmpty())
				Expect(queue()).To(ConsistOf(HaveField("Name", d.Name)))
			})

			It("resumes while two queued Stops hold locks and depend on this Restart", func() {
				setup(opsv1alpha1.StopType)
				step(a)
				interruptCreating(a)
				b.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = a.Name
				Expect(r.Update(ctx, b)).To(Succeed())
				c := b.DeepCopy()
				c.Name, c.UID, c.ResourceVersion = "stop-c", "uid-c", ""
				c.Spec.Force = true
				c.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = b.Name
				Expect(r.Create(ctx, c)).To(Succeed())
				step(b)
				step(c)
				reload(b)
				entries := queue()
				Expect(entries).To(HaveLen(2))
				Expect(entries[0].InQueue).To(BeFalse())
				Expect(entries[1].InQueue).To(BeFalse())
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				Expect(c.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				Expect(restartTime()).NotTo(BeEmpty())
			})

			It("honors a request delivered after dequeue", func() {
				setup(opsv1alpha1.RestartType)
				step(a)
				step(b)
				step(b)
				interruptCreating(a)
				step(a)
				reload(b)
				Expect(b.Annotations[constant.PreemptWaitAnnotationKey]).NotTo(BeEmpty())
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(restartTime()).To(BeEmpty())
				notify(a, b)
				finishHandoff(a, b)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				Expect(restartTime()).NotTo(BeEmpty())
			})

			It("preserves validation failure when a request arrives late", func() {
				setup(opsv1alpha1.RestartType)
				step(a)
				step(b)
				step(b)
				interruptCreating(a)
				notify(a, b)
				reload(cluster)
				cluster.Spec.ComponentSpecs[0].Name = "other"
				Expect(r.Update(ctx, cluster)).To(Succeed())
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			})

			It("respects a Stop admitted before deadline setup", func() {
				setup(opsv1alpha1.StopType)
				step(a)
				interruptCreating(a)
				b.Spec.PreConditionDeadlineSeconds = ptr.To(int32(60))
				Expect(r.Update(ctx, b)).To(Succeed())
				step(b)
				step(a)
				reload(b)
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				Expect(b.Annotations[constant.QueueEndTimeAnnotationKey]).NotTo(BeEmpty())
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(restartTime()).To(BeEmpty())
			})

			It("waits for a stopped component to start before resuming", func() {
				setup(opsv1alpha1.StopType)
				step(a)
				interruptCreating(a)
				cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
				Expect(r.Update(ctx, cluster)).To(Succeed())
				Expect(step(a).RequeueAfter).To(BeNumerically(">", 0))
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(restartTime()).To(BeEmpty())
				cluster.Spec.ComponentSpecs[0].Stop = nil
				Expect(r.Update(ctx, cluster)).To(Succeed())
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			})

			It("cannot preempt a later Restart and resumes when it is deleted", func() {
				setup(opsv1alpha1.RestartType)
				step(a)
				interruptCreating(a)
				step(b)
				step(a)
				reload(b)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				Expect(a.Annotations[constant.PreemptWaitAnnotationKey]).To(BeEmpty())
				Expect(restartTime()).To(BeEmpty())
				remove(b)
				step(a)
				Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			})
		})
	})
})

func pendingOpsReconciler(t *testing.T, ops *opsv1alpha1.OpsRequest, recorder record.EventRecorder) (*OpsRequestReconciler, client.WithWatch, *appsv1.Cluster) {
	t.Helper()
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(appsv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(opsv1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(workloads.AddToScheme(scheme)).To(Succeed())
	cluster := testapps.NewClusterFactory(ops.Namespace, ops.Spec.ClusterName, "").AddComponent("db", "mysql").Get()
	cluster.Spec.ComponentSpecs[0].Replicas = 1
	cluster.Status.Phase = appsv1.RunningClusterPhase
	cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{"db": {Phase: appsv1.RunningComponentPhase}}
	compDef := testapps.NewComponentDefinitionFactory("mysql").SetDefaultSpec().GetObject()
	// The fake client matches the namespace in the scaling validator's lookup.
	if ops.Spec.Type == opsv1alpha1.HorizontalScalingType {
		compDef.Namespace = ops.Namespace
	}
	ops.Finalizers = []string{constant.OpsRequestFinalizerName}
	ops.Status.Phase = opsv1alpha1.OpsPendingPhase
	base := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cluster, ops).WithObjects(cluster, ops, compDef).Build()
	r := &OpsRequestReconciler{Client: base, Scheme: scheme, Recorder: recorder}
	g.Expect(base.Get(t.Context(), client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	return r, base, cluster
}

// Simulate an OpsRequest informer that has not caught up with the API server.
func withStalePending(base client.WithWatch, pending *opsv1alpha1.OpsRequest) client.Client {
	return interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if current, ok := obj.(*opsv1alpha1.OpsRequest); ok && key == client.ObjectKeyFromObject(pending) {
				pending.DeepCopyInto(current)
				return nil
			}
			return cli.Get(ctx, key, obj, opts...)
		},
	})
}

func TestRestartRejectsStalePending(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		pending := testops.NewOpsRequestObj("restart", "default", "demo", opsv1alpha1.RestartType)
		pending.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
		recorder := record.NewFakeRecorder(20)
		r, base, cluster := pendingOpsReconciler(t, pending, recorder)
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(pending)}
		_, err := r.Reconcile(ctx, req)
		g.Expect(err).NotTo(HaveOccurred())
		creating := &opsv1alpha1.OpsRequest{}
		g.Expect(base.Get(ctx, req.NamespacedName, creating)).To(Succeed())
		g.Expect(creating.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
		started := creating.Status.StartTimestamp
		g.Expect(started.IsZero()).To(BeFalse())
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))
		g.Expect(recorder.Events).To(Receive(ContainSubstring(opsv1alpha1.NewValidatePassedCondition(pending.Name).Reason)))
		g.Expect(recorder.Events).To(Receive(ContainSubstring(opsv1alpha1.NewRestartingCondition(pending).Reason)))

		// A Cluster event wakes the request across a second boundary.
		time.Sleep(time.Second)
		r.Client = withStalePending(base, pending)
		_, err = r.Reconcile(ctx, req)
		current := &opsv1alpha1.OpsRequest{}
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status.StartTimestamp).To(Equal(started))
		g.Expect(current.Status).To(Equal(creating.Status))
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		g.Expect(recorder.Events).NotTo(Receive())

		// Retry Creating after the restart reached the Cluster but Running failed to persist.
		writeErr := errors.New("running status unavailable")
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if op, ok := obj.(*opsv1alpha1.OpsRequest); ok && op.Status.Phase == opsv1alpha1.OpsRunningPhase {
					return writeErr
				}
				return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
			},
		})
		_, err = r.Reconcile(ctx, req)
		g.Expect(err).To(MatchError(writeErr))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey]).To(Equal(started.Format(time.RFC3339)))
		target := cluster.DeepCopy()
		r.Client = base
		_, err = r.Reconcile(ctx, req)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Spec).To(Equal(target.Spec))
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		g.Expect(current.Status.StartTimestamp).To(Equal(started))

		// Restart completion on this branch requires a recreated, ready Pod.
		labels := constant.GetCompLabels(cluster.Name, "db")
		labels[constant.RoleLabelKey] = "primary"
		pod := &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{Name: "demo-db-0", Namespace: cluster.Namespace, Labels: labels, CreationTimestamp: metav1.Now()},
			Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
		}
		g.Expect(base.Create(ctx, pod)).To(Succeed())
		_, err = r.Reconcile(ctx, req)
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsSucceedPhase))
		g.Expect(current.Status.Progress).To(Equal("1/1"))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	})
}

func TestScalingStartRespectsPendingCancellation(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	pending := testops.NewOpsRequestObj("scale", "default", "demo", opsv1alpha1.HorizontalScalingType)
	pending.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
		ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
		ScaleOut:     &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)}},
	}}
	r, base, cluster := pendingOpsReconciler(t, pending, record.NewFakeRecorder(20))
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(pending)}
	current := pending.DeepCopy()
	current.Spec.Cancel = true
	g.Expect(base.Update(ctx, current)).To(Succeed())
	r.Client = withStalePending(base, pending)
	_, err := r.Reconcile(ctx, req)
	g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
	g.Expect(current.Status.LastConfiguration.Components).To(BeEmpty())
	g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
	g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
	r.Client = base
	_, err = r.Reconcile(ctx, req)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
	g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsCancelledPhase))
	g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(1)))
	g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
}
