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
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/pointer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/generics"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testops "github.com/apecloud/kubeblocks/pkg/testutil/operations"
)

var _ = Describe("OpsUtil functions", func() {

	var (
		randomStr   = testCtx.GetRandomStr()
		compDefName = "test-compdef-" + randomStr
		clusterName = "test-cluster-" + randomStr
	)

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		// delete cluster(and all dependent sub-resources), cluster definition
		testapps.ClearClusterResourcesWithRemoveFinalizerOption(&testCtx)

		// delete rest resources
		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}
		// namespaced
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.InstanceSetSignature, true, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PodSignature, true, inNS, ml)
		testapps.ClearResources(&testCtx, generics.ConfigMapSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.OpsRequestSignature, inNS, ml)
	}

	BeforeEach(cleanEnv)

	AfterEach(cleanEnv)

	Context("Test ops_util functions", func() {
		It("Test ops_util functions", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			By("Test the functions in ops_util.go")
			opsRes.OpsRequest = createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleIn: &opsv1alpha1.ScaleIn{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{
						ReplicaChanges: pointer.Int32(2),
					},
				},
			}, false)
			Expect(patchValidateErrorCondition(ctx, k8sClient, opsRes, "validate error")).Should(Succeed())
			Expect(PatchOpsHandlerNotSupported(ctx, k8sClient, opsRes)).Should(Succeed())
			Expect(PatchClusterNotFound(ctx, k8sClient, opsRes)).Should(Succeed())
		})

		It("handles timeout and precondition deadline timing branches", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			reqCtx := intctrlutil.RequestCtx{Ctx: ctx}

			ops := testops.NewOpsRequestObj("timeout-ops-"+randomStr, testCtx.DefaultNamespace,
				clusterName, opsv1alpha1.RestartType)
			ops.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: defaultCompName}}
			timeoutSeconds := int32(1)
			ops.Spec.TimeoutSeconds = &timeoutSeconds
			opsRes.OpsRequest = testops.CreateOpsRequest(ctx, testCtx, ops)
			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsRunningPhase
			opsRes.OpsRequest.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-2 * time.Second))

			requeueAfter, err := GetOpsManager().checkAndHandleOpsTimeout(reqCtx, k8sClient, opsRes, time.Minute)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(requeueAfter).Should(BeZero())
			Expect(opsRes.OpsRequest.Status.Phase).Should(Equal(opsv1alpha1.OpsAbortedPhase))

			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsRunningPhase
			opsRes.OpsRequest.Status.StartTimestamp = metav1.Now()
			opsRes.OpsRequest.Spec.TimeoutSeconds = &timeoutSeconds
			requeueAfter, err = GetOpsManager().checkAndHandleOpsTimeout(reqCtx, k8sClient, opsRes, time.Minute)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(requeueAfter).Should(BeNumerically(">", 0))
			Expect(requeueAfter).Should(BeNumerically("<", time.Minute))

			requeueAfter, err = GetOpsManager().checkAndHandleOpsTimeout(reqCtx, k8sClient, opsRes, time.Millisecond)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(requeueAfter).Should(Equal(time.Millisecond))

			opsRes.OpsRequest.Spec.TimeoutSeconds = nil
			requeueAfter, err = GetOpsManager().checkAndHandleOpsTimeout(reqCtx, k8sClient, opsRes, time.Second)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(requeueAfter).Should(Equal(time.Second))

			Expect(preConditionDeadlineSecondsIsSet(opsRes.OpsRequest)).Should(BeFalse())
			preConditionDeadlineSeconds := int32(60)
			opsRes.OpsRequest.Spec.PreConditionDeadlineSeconds = &preConditionDeadlineSeconds
			opsRes.OpsRequest.CreationTimestamp = metav1.Now()
			Expect(preConditionDeadlineSecondsIsSet(opsRes.OpsRequest)).Should(BeTrue())
			Expect(needWaitPreConditionDeadline(opsRes.OpsRequest)).Should(BeTrue())
			opsRes.OpsRequest.Annotations = map[string]string{
				constant.QueueEndTimeAnnotationKey: time.Now().Add(-2 * time.Minute).Format(time.RFC3339),
			}
			Expect(needWaitPreConditionDeadline(opsRes.OpsRequest)).Should(BeFalse())
			opsRes.OpsRequest.Annotations[constant.QueueEndTimeAnnotationKey] = time.Now().Format(time.RFC3339)
			Expect(needWaitPreConditionDeadline(opsRes.OpsRequest)).Should(BeTrue())
		})

		It("Test opsRequest with disable ha", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)

			By("Test the functions in ops_util.go")
			ops := testops.NewOpsRequestObj("restart-ops-"+randomStr, testCtx.DefaultNamespace,
				clusterName, opsv1alpha1.RestartType)
			ops.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: defaultCompName}}
			opsRes.OpsRequest = testops.CreateOpsRequest(ctx, testCtx, ops)
			Expect(testapps.ChangeObjStatus(&testCtx, opsRes.OpsRequest, func() {
				opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsCreatingPhase
				opsRes.OpsRequest.Status.StartTimestamp = metav1.Time{Time: time.Now()}
			})).Should(Succeed())
			By("create ha configmap and do horizontalScaling with disable ha")
			haConfigName := "ha-config"
			haConfig := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{
					Name:      haConfigName,
					Namespace: testCtx.DefaultNamespace,
					Annotations: map[string]string{
						"enable": "true",
					},
				},
			}
			Expect(k8sClient.Create(ctx, haConfig)).Should(Succeed())
			opsRes.OpsRequest.Annotations = map[string]string{
				constant.DisableHAAnnotationKey: haConfigName,
			}

			By("mock instance set")
			its := testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			By("expect to disable ha")
			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(haConfig), func(g Gomega, cm *corev1.ConfigMap) {
				cm.Annotations["enable"] = "false"
			})).Should(Succeed())

			By("mock restart ops to succeed and expect to enable ha")
			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsRunningPhase
			_ = testapps.MockInstanceSetPods(&testCtx, its, opsRes.Cluster, defaultCompName)
			mockRunningInstanceStatus(opsRes.Cluster, defaultCompName)
			mockRollingTargetStatus(opsRes.Cluster, appsv1.RunningComponentPhase, defaultCompName)
			_, err = GetOpsManager().Reconcile(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsSucceedPhase))
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(haConfig), func(g Gomega, cm *corev1.ConfigMap) {
				cm.Annotations["enable"] = "true"
			})).Should(Succeed())
		})

		It("Test opsRequest Queue functions", func() {
			By("init operations resources ")
			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)

			runHscaleOps := func(expectPhase opsv1alpha1.OpsPhase) *opsv1alpha1.OpsRequest {
				ops := createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
					ScaleIn: &opsv1alpha1.ScaleIn{
						ReplicaChanger: opsv1alpha1.ReplicaChanger{
							ReplicaChanges: pointer.Int32(1),
						},
					},
				}, false)
				opsRes.OpsRequest = ops
				_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(opsRes.OpsRequest.Status.Phase).Should(Equal(expectPhase))
				return ops
			}

			By("run first h-scale ops, expect phase to Creating")
			ops1 := runHscaleOps(opsv1alpha1.OpsCreatingPhase)

			By("run next h-scale ops, expect phase to Pending")
			ops2 := runHscaleOps(opsv1alpha1.OpsPendingPhase)

			By("check opsRequest annotation in cluster")
			cluster := &appsv1.Cluster{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(opsRes.Cluster), cluster)).Should(Succeed())
			opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(cluster)
			Expect(len(opsSlice)).Should(Equal(2))
			Expect(opsSlice[0].InQueue).Should(BeFalse())
			Expect(opsSlice[1].InQueue).Should(BeTrue())

			By("test admitOpsRequest function with Reentry")
			opsBehaviour := opsManager.OpsMap[ops2.Spec.Type]
			_, _ = admitOpsRequest(ctx, k8sClient, opsRes, opsBehaviour)
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(opsRes.Cluster), cluster)).Should(Succeed())
			opsSlice, _ = opsutil.GetOpsRequestSliceFromCluster(cluster)
			Expect(len(opsSlice)).Should(Equal(2))

			By("keeping the next scaling request and the separate Expose queue when removing the head")
			opsSlice = append(opsSlice,
				opsv1alpha1.OpsRecorder{Name: "expose-active", Type: opsv1alpha1.ExposeType, QueueBySelf: true},
				opsv1alpha1.OpsRecorder{Name: "expose-waiting", Type: opsv1alpha1.ExposeType, QueueBySelf: true, InQueue: true},
			)
			Expect(opsutil.UpdateClusterOpsAnnotations(ctx, k8sClient, cluster, opsSlice)).To(Succeed())
			Expect(RemoveFromQueue(ctx, k8sClient, cluster, ops1.Name)).To(Succeed())
			Expect(RemoveFromQueue(ctx, k8sClient, cluster, ops1.Name)).To(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			remaining, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
			Expect(err).NotTo(HaveOccurred())
			Expect(remaining).To(Equal(opsSlice[1:]))
		})

		DescribeTable("a forced request waits for its prerequisite", func(result, expected opsv1alpha1.OpsPhase) {
			By("init operations resources ")
			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)

			By("create a first horizontal opsRequest")
			ops1 := createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleIn: &opsv1alpha1.ScaleIn{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)},
				},
			}, false)
			opsRes.OpsRequest = ops1
			_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(opsRes.OpsRequest.Status.Phase).Should(Equal(opsv1alpha1.OpsCreatingPhase))

			ops2 := testops.NewOpsRequestObj("forced-"+testCtx.GetRandomStr(), testCtx.DefaultNamespace, clusterName, opsv1alpha1.HorizontalScalingType)
			ops2.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleOut:     &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)}},
			}}
			ops2.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: ops1.Name}
			ops2.Spec.Force = true
			ops2 = testops.CreateOpsRequest(ctx, testCtx, ops2)
			ops2.Status.Phase = opsv1alpha1.OpsPendingPhase
			opsRes.OpsRequest = ops2
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(opsRes.OpsRequest.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))

			opsRes.OpsRequest = ops1
			Expect(PatchOpsStatus(reqCtx.Ctx, k8sClient, opsRes, result)).To(Succeed())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(result))
			opsRes.OpsRequest = ops2
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops2))).Should(Equal(expected))
		},
			Entry("success", opsv1alpha1.OpsSucceedPhase, opsv1alpha1.OpsCreatingPhase),
			Entry("failure", opsv1alpha1.OpsFailedPhase, opsv1alpha1.OpsCancelledPhase),
		)

		It("Test EnqueueOnForce=true", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			By("mock cluster phase to Updating")
			Expect(testapps.ChangeObjStatus(&testCtx, opsRes.Cluster, func() {
				opsRes.Cluster.Status.Phase = appsv1.UpdatingClusterPhase
			})).Should(Succeed())

			By("expect the ops phase is failed")
			opsRes.OpsRequest = createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleIn: &opsv1alpha1.ScaleIn{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{
						ReplicaChanges: pointer.Int32(1),
					},
				},
			}, false)
			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			_, _ = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsFailedPhase))

			By("release the failed request after observing its result")
			Expect(RemoveFromQueue(ctx, k8sClient, opsRes.Cluster, opsRes.OpsRequest.Name)).To(Succeed())

			By("Test EnqueueOnForce=true")
			opsRes.OpsRequest = createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleIn: &opsv1alpha1.ScaleIn{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{
						ReplicaChanges: pointer.Int32(1),
					},
				},
			}, false)
			opsRes.OpsRequest.Spec.Force = true
			opsRes.OpsRequest.Spec.EnqueueOnForce = true
			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsPendingPhase
			By("expect the ops phase is Creating")
			_, _ = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsCreatingPhase))
		})

		It("returns the slot when a forced request precedes its prerequisites", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			By("create a force opsRequest that depends on another ops")
			ops1 := createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleIn: &opsv1alpha1.ScaleIn{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)},
				},
			}, false)
			ops2 := createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleOut: &opsv1alpha1.ScaleOut{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)},
				},
			}, false)
			ops3 := testops.NewOpsRequestObj("forced-"+testCtx.GetRandomStr(), testCtx.DefaultNamespace, clusterName, opsv1alpha1.HorizontalScalingType)
			ops3.Spec.HorizontalScalingList = ops2.Spec.HorizontalScalingList
			ops3.Spec.Force = true
			ops3.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: ops1.Name + "," + ops2.Name}
			ops3 = testops.CreateOpsRequest(ctx, testCtx, ops3)
			Expect(testapps.ChangeObjStatus(&testCtx, ops3, func() {
				ops3.Status.Phase = opsv1alpha1.OpsPendingPhase
			})).Should(Succeed())

			By("resuming a Pending request that acquired its slot before the dependencies were added")
			queue := []opsv1alpha1.OpsRecorder{
				{Name: ops3.Name, Type: ops3.Spec.Type},
				{Name: ops1.Name, Type: ops1.Spec.Type, InQueue: true},
				{Name: ops2.Name, Type: ops2.Spec.Type, InQueue: true},
			}
			Expect(testapps.ChangeObj(&testCtx, opsRes.Cluster, func(cluster *appsv1.Cluster) {
				opsutil.SetOpsRequestToCluster(cluster, queue)
			})).Should(Succeed())
			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			opsRes.OpsRequest = ops3
			_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			queue[0].InQueue = true
			Expect(opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster)).To(Equal(queue))

			By("starting the first prerequisite in place")
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ops1), ops1)).To(Succeed())
			ops1.Status.Phase = opsv1alpha1.OpsPendingPhase
			opsRes.OpsRequest = ops1
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(ops1.Status.Phase).Should(Equal(opsv1alpha1.OpsCreatingPhase))
			queue[1].InQueue = false
			Expect(opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster)).To(Equal(queue))
		})

		It("Test the queue lock is not acquired when the dependent opsRequest is still in the queue", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			newOps := func() *opsv1alpha1.OpsRequest {
				return createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
					ScaleOut: &opsv1alpha1.ScaleOut{
						ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)},
					},
				}, false)
			}
			ops1 := newOps()
			ops2 := newOps()
			ops2.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = ops1.Name

			By("mock the queue where both opsRequests are queued and the dependent one is still in it")
			Expect(testapps.ChangeObj(&testCtx, opsRes.Cluster, func(cluster *appsv1.Cluster) {
				opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{
					{Name: ops1.Name, Type: opsv1alpha1.HorizontalScalingType, InQueue: true},
					{Name: ops2.Name, Type: opsv1alpha1.HorizontalScalingType, InQueue: true},
				})
			})).Should(Succeed())

			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			opsBehaviour := GetOpsManager().OpsMap[opsv1alpha1.HorizontalScalingType]

			By("reconcile ops2, it must not acquire the queue lock because its dependent is still in the queue")
			opsRes.OpsRequest = ops2
			admitted, err := admitOpsRequest(reqCtx.Ctx, k8sClient, opsRes, opsBehaviour)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(admitted).Should(BeFalse())
			opsRequestSlice, _ := opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster)
			Expect(opsRequestSlice[0].InQueue).Should(BeTrue())
			Expect(opsRequestSlice[1].InQueue).Should(BeTrue())

			By("reconcile ops1, it can acquire the queue lock and be handled")
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ops1), ops1)).To(Succeed())
			ops1.Status.Phase = opsv1alpha1.OpsPendingPhase
			opsRes.OpsRequest = ops1
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(opsRes.OpsRequest.Status.Phase).Should(Equal(opsv1alpha1.OpsCreatingPhase))
			opsRequestSlice, _ = opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster)
			Expect(opsRequestSlice[0].Name).Should(Equal(ops1.Name))
			Expect(opsRequestSlice[0].InQueue).Should(BeFalse())
			Expect(opsRequestSlice[1].InQueue).Should(BeTrue())
		})

		It("Test the queue lock is acquired when the dependent opsRequest is not in the queue", func() {
			By("init operations resources ")
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			ops1 := createHorizontalScaling(clusterName, opsv1alpha1.HorizontalScaling{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
				ScaleOut: &opsv1alpha1.ScaleOut{
					ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)},
				},
			}, false)
			completed := createHorizontalScaling(clusterName, ops1.Spec.HorizontalScalingList[0], false)
			Expect(testapps.ChangeObjStatus(&testCtx, completed, func() {
				completed.Status.Phase = opsv1alpha1.OpsSucceedPhase
			})).Should(Succeed())
			ops1.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = completed.Name

			Expect(testapps.ChangeObj(&testCtx, opsRes.Cluster, func(cluster *appsv1.Cluster) {
				opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{
					{Name: ops1.Name, Type: opsv1alpha1.HorizontalScalingType, InQueue: true},
				})
			})).Should(Succeed())

			reqCtx := intctrlutil.RequestCtx{Ctx: testCtx.Ctx}
			opsBehaviour := GetOpsManager().OpsMap[opsv1alpha1.HorizontalScalingType]
			opsRes.OpsRequest = ops1
			_, err := admitOpsRequest(reqCtx.Ctx, k8sClient, opsRes, opsBehaviour)
			Expect(err).ShouldNot(HaveOccurred())
			opsRequestSlice, _ := opsutil.GetOpsRequestSliceFromCluster(opsRes.Cluster)
			Expect(opsRequestSlice).Should(HaveLen(1))
			Expect(opsRequestSlice[0].InQueue).Should(BeFalse())
		})
	})
})

func TestPatchRunningStatusRejectsStaleResult(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	scheme := runtime.NewScheme()
	g.Expect(opsv1alpha1.AddToScheme(scheme)).To(Succeed())
	ops := &opsv1alpha1.OpsRequest{ObjectMeta: metav1.ObjectMeta{Name: "running", Namespace: "default"}}
	ops.Status.Phase = opsv1alpha1.OpsRunningPhase
	cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(ops).WithObjects(ops).Build()
	key := client.ObjectKeyFromObject(ops)
	g.Expect(cli.Get(ctx, key, ops)).To(Succeed())
	before := ops.DeepCopy()
	ops.Status.Progress = "2/3"
	g.Expect(PatchOpsStatusWithOpsDeepCopy(ctx, cli, &OpsResource{OpsRequest: ops}, before, ops.Status.Phase)).To(Succeed())

	stale := before.DeepCopy()
	stale.Status.Progress = "1/3"
	err := PatchOpsStatusWithOpsDeepCopy(ctx, cli, &OpsResource{OpsRequest: stale}, before, stale.Status.Phase)
	g.Expect(cli.Get(ctx, key, ops)).To(Succeed())
	g.Expect(ops.Status.Progress).To(Equal("2/3"))
	g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "stale result returned %v", err)
}

func TestProgressConflictWithUnchangedCount(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	scheme := runtime.NewScheme()
	g.Expect(opsv1alpha1.AddToScheme(scheme)).To(Succeed())
	op := &opsv1alpha1.OpsRequest{ObjectMeta: metav1.ObjectMeta{Name: "batch", Namespace: "default", UID: "first"}}
	op.Status.Phase = opsv1alpha1.OpsCreatingPhase
	op.Status.Progress = "-/-"
	cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(op).WithObjects(op).Build()
	key := client.ObjectKeyFromObject(op)
	g.Expect(cli.Get(ctx, key, op)).To(Succeed())
	before := op.Status.DeepCopy()
	op.Status.Components = map[string]opsv1alpha1.OpsRequestComponentStatus{"db": {Reason: reconfigureSubmitted}}
	stale := op.DeepCopy()
	op.Status.Components["peer"] = opsv1alpha1.OpsRequestComponentStatus{Reason: reconfigureSubmitted}
	g.Expect(patchOpsProgress(ctx, cli, op, before)).To(Succeed())

	err := patchOpsProgress(ctx, cli, stale, before)
	g.Expect(apierrors.IsConflict(err)).To(BeTrue())
	g.Expect(cli.Get(ctx, key, op)).To(Succeed())
	g.Expect(op.Status.Components).To(HaveLen(2))
}
