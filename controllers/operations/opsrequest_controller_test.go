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
	"strings"
	"testing"
	"testing/synctest"
	"time"
	"unicode/utf8"

	"github.com/golang/mock/gomock"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/pointer"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	ctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/generics"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	kbagentproto "github.com/apecloud/kubeblocks/pkg/kbagent/proto"
	kboperations "github.com/apecloud/kubeblocks/pkg/operations"
	customops "github.com/apecloud/kubeblocks/pkg/operations/custom"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testk8s "github.com/apecloud/kubeblocks/pkg/testutil/k8s"
	testops "github.com/apecloud/kubeblocks/pkg/testutil/operations"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

func newOperationsTestScheme() *runtime.Scheme {
	scheme := runtime.NewScheme()
	mustAddToScheme := []func(*runtime.Scheme) error{
		corev1.AddToScheme,
		batchv1.AddToScheme,
		appsv1.AddToScheme,
		dpv1alpha1.AddToScheme,
		opsv1alpha1.AddToScheme,
		parametersv1alpha1.AddToScheme,
		workloads.AddToScheme,
	}
	for _, addToScheme := range mustAddToScheme {
		Expect(addToScheme(scheme)).Should(Succeed())
	}
	return scheme
}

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

	Context("direct controller helper branches", func() {
		const helperNamespace = "helper-ns"
		const helperClusterName = "helper-cluster"

		newOpsRequestReconciler := func(objs ...client.Object) *OpsRequestReconciler {
			scheme := newOperationsTestScheme()
			return &OpsRequestReconciler{
				Client: fake.NewClientBuilder().
					WithScheme(scheme).
					WithStatusSubresource(&opsv1alpha1.OpsRequest{}, &appsv1.Cluster{}).
					WithObjects(objs...).
					Build(),
				Scheme:   scheme,
				Recorder: record.NewFakeRecorder(20),
			}
		}

		newClusterWithOps := func() *appsv1.Cluster {
			cluster := &appsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      helperClusterName,
					Namespace: helperNamespace,
				},
			}
			opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{
				{Name: "running-restart", Type: opsv1alpha1.RestartType},
				{Name: "queued-restart", Type: opsv1alpha1.RestartType, InQueue: true},
				{Name: "queued-expose", Type: opsv1alpha1.ExposeType, InQueue: true, QueueBySelf: true},
			})
			return cluster
		}

		expectMappedRequests := func(requests []reconcile.Request) {
			Expect(requests).Should(ConsistOf(
				reconcile.Request{NamespacedName: types.NamespacedName{Namespace: helperNamespace, Name: "running-restart"}},
				reconcile.Request{NamespacedName: types.NamespacedName{Namespace: helperNamespace, Name: "queued-expose"}},
			))
		}

		It("maps dependent resources to running ops requests", func() {
			cluster := newClusterWithOps()
			volumeOps := testops.NewOpsRequestObj("volume-ops", helperNamespace, helperClusterName, opsv1alpha1.VolumeExpansionType)
			volumeOps.Status.Phase = opsv1alpha1.OpsRunningPhase
			reconciler := newOpsRequestReconciler(cluster, volumeOps)

			instance := &workloads.Instance{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "instance",
					Namespace: helperNamespace,
					Labels: map[string]string{
						constant.AppInstanceLabelKey: helperClusterName,
					},
				},
			}
			expectMappedRequests(reconciler.parseRunningOpsRequestsForInstance(ctx, instance))
			Expect(reconciler.parseRunningOpsRequestsForInstance(ctx, &workloads.Instance{})).Should(BeNil())

			componentParameter := &parametersv1alpha1.ComponentParameter{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "parameters",
					Namespace: helperNamespace,
				},
				Spec: parametersv1alpha1.ComponentParameterSpec{
					ClusterName: helperClusterName,
				},
			}
			expectMappedRequests(reconciler.parseRunningOpsRequestsForComponentParameter(ctx, componentParameter))
			Expect(reconciler.parseRunningOpsRequestsForComponentParameter(ctx, &parametersv1alpha1.ComponentParameter{})).Should(BeNil())

		})

		It("maps backup records to the owning ops request", func() {
			reconciler := newOpsRequestReconciler()
			backup := &dpv1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "backup",
					Namespace: helperNamespace,
					Labels: map[string]string{
						constant.OpsRequestNameLabelKey: "backup-ops",
						constant.OpsRequestTypeLabelKey: string(opsv1alpha1.BackupType),
					},
				},
			}

			Expect(reconciler.parseBackupOpsRequest(ctx, backup)).Should(Equal([]reconcile.Request{
				{NamespacedName: types.NamespacedName{Namespace: helperNamespace, Name: "backup-ops"}},
			}))
			Expect(reconciler.parseBackupOpsRequest(ctx, &dpv1alpha1.Backup{})).Should(BeNil())
		})

		It("maps only Custom and Rebuild Pods and Custom-owned Jobs", func() {
			customOps := testops.NewOpsRequestObj("custom-ops", helperNamespace, helperClusterName, opsv1alpha1.CustomType)
			customOps.UID = "custom-uid"
			rebuildOps := testops.NewOpsRequestObj("rebuild-ops", helperNamespace, helperClusterName, opsv1alpha1.RebuildInstanceType)
			rebuildOps.UID = "rebuild-uid"
			restartOps := testops.NewOpsRequestObj("restart-ops", helperNamespace, helperClusterName, opsv1alpha1.RestartType)
			restartOps.UID = "restart-uid"
			reconciler := newOpsRequestReconciler(customOps, rebuildOps, restartOps)

			newTaskPod := func(ops *opsv1alpha1.OpsRequest) *corev1.Pod {
				return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
					Name:      ops.Name + "-pod",
					Namespace: helperNamespace,
					Labels: map[string]string{
						constant.OpsRequestNameLabelKey:      ops.Name,
						constant.OpsRequestNamespaceLabelKey: ops.Namespace,
					},
				}}
			}
			expectTaskRequest := func(ops *opsv1alpha1.OpsRequest) []reconcile.Request {
				return []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(ops)}}
			}
			Expect(customops.PodRequests(ctx, reconciler.Client, newTaskPod(customOps))).Should(Equal(expectTaskRequest(customOps)))
			Expect(kboperations.RebuildInstancePodRequests(ctx, reconciler.Client, newTaskPod(rebuildOps))).Should(Equal(expectTaskRequest(rebuildOps)))
			Expect(customops.PodRequests(ctx, reconciler.Client, newTaskPod(rebuildOps))).Should(BeNil())
			Expect(kboperations.RebuildInstancePodRequests(ctx, reconciler.Client, newTaskPod(customOps))).Should(BeNil())
			Expect(customops.PodRequests(ctx, reconciler.Client, newTaskPod(restartOps))).Should(BeNil())
			Expect(kboperations.RebuildInstancePodRequests(ctx, reconciler.Client, newTaskPod(restartOps))).Should(BeNil())

			customJob := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
				Name:            "custom-job",
				Namespace:       helperNamespace,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(customOps, opsv1alpha1.GroupVersion.WithKind("OpsRequest"))},
			}}
			Expect(customops.JobRequests(ctx, reconciler.Client, customJob)).Should(Equal(expectTaskRequest(customOps)))

			rebuildJob := customJob.DeepCopy()
			rebuildJob.Name = "rebuild-job"
			rebuildJob.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(rebuildOps, opsv1alpha1.GroupVersion.WithKind("OpsRequest"))}
			Expect(customops.JobRequests(ctx, reconciler.Client, rebuildJob)).Should(BeNil())

			labelOnlyJob := customJob.DeepCopy()
			labelOnlyJob.OwnerReferences = nil
			labelOnlyJob.Labels = map[string]string{constant.OpsRequestNameLabelKey: customOps.Name}
			Expect(customops.JobRequests(ctx, reconciler.Client, labelOnlyJob)).Should(BeNil())

			staleOwnerJob := customJob.DeepCopy()
			staleOwnerJob.OwnerReferences[0].UID = "stale-uid"
			Expect(customops.JobRequests(ctx, reconciler.Client, staleOwnerJob)).Should(BeNil())
		})

		It("requeues resolved resource owners when the OpsRequest read fails transiently", func() {
			key := types.NamespacedName{Namespace: helperNamespace, Name: "task-ops"}
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
				Name:      "task-pod",
				Namespace: helperNamespace,
				Labels: map[string]string{
					constant.OpsRequestNameLabelKey:      key.Name,
					constant.OpsRequestNamespaceLabelKey: key.Namespace,
				},
			}}
			opsOwner := &opsv1alpha1.OpsRequest{ObjectMeta: metav1.ObjectMeta{Name: key.Name, UID: "task-uid"}}
			job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
				Name:            "task-job",
				Namespace:       key.Namespace,
				OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(opsOwner, opsv1alpha1.GroupVersion.WithKind("OpsRequest"))},
			}}
			transientErr := errors.New("transient OpsRequest read failure")
			baseClient := fake.NewClientBuilder().WithScheme(newOperationsTestScheme()).Build()
			failingClient := interceptor.NewClient(baseClient, interceptor.Funcs{
				Get: func(_ context.Context, _ client.WithWatch, _ client.ObjectKey, _ client.Object, _ ...client.GetOption) error {
					return transientErr
				},
			})
			expected := []reconcile.Request{{NamespacedName: key}}
			Expect(customops.PodRequests(ctx, failingClient, pod)).Should(Equal(expected))
			Expect(kboperations.RebuildInstancePodRequests(ctx, failingClient, pod)).Should(Equal(expected))
			Expect(customops.JobRequests(ctx, failingClient, job)).Should(Equal(expected))

			Expect(customops.PodRequests(ctx, baseClient, pod)).Should(BeNil())
			Expect(kboperations.RebuildInstancePodRequests(ctx, baseClient, pod)).Should(BeNil())
			Expect(customops.JobRequests(ctx, baseClient, job)).Should(BeNil())
		})

		It("keeps resource cleanup on the existing Custom lifecycle paths", func() {
			customOps := testops.NewOpsRequestObj("cleanup-custom", helperNamespace, helperClusterName, opsv1alpha1.CustomType)
			customOps.Status.Phase = opsv1alpha1.OpsSucceedPhase
			customJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "custom-job",
					Namespace: helperNamespace,
					Labels: map[string]string{
						constant.OpsRequestNameLabelKey: customOps.Name,
					},
				},
			}
			reconciler := newOpsRequestReconciler(customJob)
			reqCtx := ctrlutil.RequestCtx{Ctx: ctx}
			_, err := reconciler.handleCompletedOpsRequest(reqCtx, &kboperations.OpsResource{OpsRequest: customOps})
			Expect(err).ShouldNot(HaveOccurred())
			jobList := &batchv1.JobList{}
			Expect(reconciler.Client.List(ctx, jobList, client.InNamespace(helperNamespace))).Should(Succeed())
			Expect(jobList.Items).Should(BeEmpty())

			restartOps := testops.NewOpsRequestObj("cleanup-restart", helperNamespace, helperClusterName, opsv1alpha1.RestartType)
			restartOps.Status.Phase = opsv1alpha1.OpsSucceedPhase
			restartJob := customJob.DeepCopy()
			restartJob.Name = "restart-job"
			restartJob.Labels[constant.OpsRequestNameLabelKey] = restartOps.Name
			reconciler = newOpsRequestReconciler(restartJob)
			_, err = reconciler.handleCompletedOpsRequest(reqCtx, &kboperations.OpsResource{OpsRequest: restartOps})
			Expect(err).ShouldNot(HaveOccurred())
			Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(restartJob), &batchv1.Job{})).Should(Succeed())

			for _, phase := range []opsv1alpha1.OpsPhase{opsv1alpha1.OpsFailedPhase, opsv1alpha1.OpsCancelledPhase} {
				incompleteOps := testops.NewOpsRequestObj("cleanup-"+strings.ToLower(string(phase)), helperNamespace, helperClusterName, opsv1alpha1.CustomType)
				incompleteOps.Status.Phase = phase
				incompleteJob := customJob.DeepCopy()
				incompleteJob.Name = incompleteOps.Name + "-job"
				incompleteJob.Labels[constant.OpsRequestNameLabelKey] = incompleteOps.Name
				reconciler = newOpsRequestReconciler(incompleteJob)
				reqCtx.Req = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(incompleteOps)}
				_, err = reconciler.handleCompletedOpsRequest(reqCtx, &kboperations.OpsResource{OpsRequest: incompleteOps})
				Expect(err).ShouldNot(HaveOccurred())
				Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(incompleteJob), &batchv1.Job{})).Should(Succeed())
			}

			oldControllerNamespace := viper.GetString(constant.CfgKeyCtrlrMgrNS)
			viper.Set(constant.CfgKeyCtrlrMgrNS, helperNamespace)
			defer viper.Set(constant.CfgKeyCtrlrMgrNS, oldControllerNamespace)

			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "cleanup-pod",
					Namespace: helperNamespace,
					Labels: map[string]string{
						constant.OpsRequestNameLabelKey:      customOps.Name,
						constant.OpsRequestNamespaceLabelKey: customOps.Namespace,
					},
				},
			}
			customOps.Finalizers = []string{constant.OpsRequestFinalizerName}
			reconciler = newOpsRequestReconciler(customOps, pod)
			Expect(reconciler.Client.Delete(ctx, customOps)).Should(Succeed())
			deletingOps := &opsv1alpha1.OpsRequest{}
			Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(customOps), deletingOps)).Should(Succeed())
			_, err = reconciler.handleDeletion(reqCtx, &kboperations.OpsResource{OpsRequest: deletingOps})
			Expect(err).ShouldNot(HaveOccurred())
			podList := &corev1.PodList{}
			Expect(reconciler.Client.List(ctx, podList, client.InNamespace(helperNamespace))).Should(Succeed())
			Expect(podList.Items).Should(BeEmpty())
		})

		It("removes a deleted request from all Cluster queues", func() {
			deletedOpsName := "deleted-ops"
			firstCluster := &appsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "first",
					Namespace: helperNamespace,
				},
			}
			opsutil.SetOpsRequestToCluster(firstCluster, []opsv1alpha1.OpsRecorder{{Name: deletedOpsName, Type: opsv1alpha1.RestartType}})
			secondCluster := &appsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "second",
					Namespace: helperNamespace,
				},
			}
			opsutil.SetOpsRequestToCluster(secondCluster, []opsv1alpha1.OpsRecorder{{Name: deletedOpsName, Type: opsv1alpha1.RestartType}})
			invalid := &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{
				Name: "invalid", Namespace: helperNamespace,
				Annotations: map[string]string{constant.OpsRequestAnnotationKey: "invalid"},
			}}
			reconciler := newOpsRequestReconciler(firstCluster, invalid, secondCluster)

			reqCtx := ctrlutil.RequestCtx{
				Ctx: ctx,
				Req: reconcile.Request{NamespacedName: types.NamespacedName{Namespace: helperNamespace, Name: deletedOpsName}},
			}
			_, err := reconciler.Reconcile(ctx, reqCtx.Req)
			Expect(err).NotTo(HaveOccurred())

			fetchedCluster := &appsv1.Cluster{}
			Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(firstCluster), fetchedCluster)).Should(Succeed())
			opsSlice, err := opsutil.GetOpsRequestSliceFromCluster(fetchedCluster)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(opsSlice).Should(BeEmpty())

			Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(secondCluster), fetchedCluster)).Should(Succeed())
			opsSlice, err = opsutil.GetOpsRequestSliceFromCluster(fetchedCluster)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(opsSlice).Should(BeEmpty())
		})

		It("fetches clusters for supported ops requests and reports unsupported or missing targets", func() {
			cluster := &appsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Name:      helperClusterName,
					Namespace: helperNamespace,
				},
			}
			restartOps := testops.NewOpsRequestObj("restart-fetch", helperNamespace, helperClusterName, opsv1alpha1.RestartType)
			reconciler := newOpsRequestReconciler(cluster, restartOps)
			reqCtx := ctrlutil.RequestCtx{
				Ctx: ctx,
				Req: reconcile.Request{NamespacedName: client.ObjectKeyFromObject(restartOps)},
			}
			opsRes := &kboperations.OpsResource{OpsRequest: restartOps, Recorder: reconciler.Recorder}
			res, err := reconciler.fetchCluster(reqCtx, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(res).Should(BeNil())
			Expect(opsRes.Cluster.Name).Should(Equal(helperClusterName))

			restoreOps := testops.NewOpsRequestObj("restore-fetch", helperNamespace, "restored-cluster", opsv1alpha1.RestoreType)
			reconciler = newOpsRequestReconciler(restoreOps)
			reqCtx.Req = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(restoreOps)}
			opsRes = &kboperations.OpsResource{OpsRequest: restoreOps, Recorder: reconciler.Recorder}
			res, err = reconciler.fetchCluster(reqCtx, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(res).Should(BeNil())
			Expect(opsRes.Cluster.Name).Should(Equal("restored-cluster"))
			Expect(opsRes.Cluster.Namespace).Should(Equal(helperNamespace))

			unsupportedOps := testops.NewOpsRequestObj("unsupported-fetch", helperNamespace, helperClusterName, opsv1alpha1.OpsType("Unsupported"))
			reconciler = newOpsRequestReconciler(unsupportedOps)
			reqCtx.Req = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(unsupportedOps)}
			opsRes = &kboperations.OpsResource{OpsRequest: unsupportedOps, Recorder: reconciler.Recorder}
			res, err = reconciler.fetchCluster(reqCtx, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(res).ShouldNot(BeNil())
			fetchedOps := &opsv1alpha1.OpsRequest{}
			Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(unsupportedOps), fetchedOps)).Should(Succeed())
			Expect(fetchedOps.Status.Phase).Should(Equal(opsv1alpha1.OpsFailedPhase))

			missingClusterOps := testops.NewOpsRequestObj("missing-cluster-fetch", helperNamespace, "missing-cluster", opsv1alpha1.RestartType)
			reconciler = newOpsRequestReconciler(missingClusterOps)
			reqCtx.Req = reconcile.Request{NamespacedName: client.ObjectKeyFromObject(missingClusterOps)}
			opsRes = &kboperations.OpsResource{OpsRequest: missingClusterOps, Recorder: reconciler.Recorder}
			res, err = reconciler.fetchCluster(reqCtx, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(res).ShouldNot(BeNil())
			Expect(reconciler.Client.Get(ctx, client.ObjectKeyFromObject(missingClusterOps), fetchedOps)).Should(Succeed())
			Expect(fetchedOps.Status.Phase).Should(Equal(opsv1alpha1.OpsFailedPhase))
		})

		It("reconciles cleanly when the ops request no longer exists", func() {
			reconciler := newOpsRequestReconciler()
			reqCtx := ctrlutil.RequestCtx{
				Ctx: ctx,
				Req: reconcile.Request{NamespacedName: types.NamespacedName{Namespace: helperNamespace, Name: "missing-ops"}},
			}
			opsRes := &kboperations.OpsResource{Recorder: reconciler.Recorder}

			res, err := reconciler.fetchOpsRequest(reqCtx, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(res).ShouldNot(BeNil())
			Expect(opsRes.OpsRequest).Should(BeNil())
		})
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
		mockDefaultTemplateReady := func(its *workloads.InstanceSet) {
			testk8s.MockInstanceSetReady(its, pod)
			// This fixture has one default-template instance. Publish its API
			// assignment separately from the actual Pod resource update below.
			for i := range its.Status.InstanceStatus {
				status := &its.Status.InstanceStatus[i]
				status.TemplateName = pointer.String("")
				status.DesiredState = workloads.InstanceDesiredStateActive
				status.CurrentState = workloads.InstanceCurrentStatePresent
				status.UpToDate = true
				status.Ready = true
				status.Available = true
			}
		}
		Expect(testapps.ChangeObjStatus(&testCtx, mysqlIts, func() {
			mockDefaultTemplateReady(mysqlIts)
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
			mockDefaultTemplateReady(tmpIts)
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
				for i := range its.Status.InstanceStatus {
					status := &its.Status.InstanceStatus[i]
					status.TemplateName = ptr.To("")
					status.DesiredState = workloads.InstanceDesiredStateActive
					status.CurrentState = workloads.InstanceCurrentStatePresent
					status.UpToDate = true
					status.Ready = true
					status.Available = true
				}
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
				for i := range its.Status.InstanceStatus {
					status := &its.Status.InstanceStatus[i]
					status.TemplateName = ptr.To("")
					status.DesiredState = workloads.InstanceDesiredStateActive
					status.CurrentState = workloads.InstanceCurrentStatePresent
					status.UpToDate, status.Ready, status.Available = true, true, true
				}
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

		DescribeTable("wakes a queued forced restart when its non-queued prerequisite changes", func(deleted bool, want opsv1alpha1.OpsPhase) {
			createMysqlCluster(3)
			mockCompRunning(3, false)
			first := createRestartOps(clusterObj.Name, 1)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(first))).Should(Equal(opsv1alpha1.OpsRunningPhase))

			create := func(name string, kind opsv1alpha1.OpsType, dep string, force bool) *opsv1alpha1.OpsRequest {
				op := testops.NewOpsRequestObj(name, testCtx.DefaultNamespace, clusterObj.Name, kind)
				op.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: dep}
				if kind == opsv1alpha1.BackupType {
					op.Spec.Backup = &opsv1alpha1.Backup{}
				} else {
					op.Spec.RestartList = first.Spec.RestartList
					op.Spec.Force = force
				}
				return testops.CreateOpsRequest(ctx, testCtx, op)
			}
			expectQueue := func(records ...opsv1alpha1.OpsRecorder) {
				Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
					queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(queue).To(Equal(records))
				})).Should(Succeed())
			}
			backup := create("source-backup", opsv1alpha1.BackupType, first.Name, false)
			earlier := create("earlier", opsv1alpha1.RestartType, backup.Name, true)
			running := opsv1alpha1.OpsRecorder{Name: first.Name, Type: first.Spec.Type}
			expectQueue(running, opsv1alpha1.OpsRecorder{Name: earlier.Name, Type: earlier.Spec.Type, InQueue: true})

			if deleted {
				Expect(k8sClient.Delete(ctx, backup)).To(Succeed())
			} else {
				Eventually(testapps.ChangeObj(&testCtx, backup, func(op *opsv1alpha1.OpsRequest) {
					op.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = "missing"
				})).Should(Succeed())
				Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(backup))).Should(Equal(opsv1alpha1.OpsFailedPhase))
			}
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(earlier))).Should(Equal(want))
			expectQueue(running)
		},
			Entry("deletion", true, opsv1alpha1.OpsFailedPhase),
			Entry("failure", false, opsv1alpha1.OpsCancelledPhase),
		)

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
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(queue).To(HaveLen(2))
				g.Expect(queue[1].Name).To(Equal(ops2.Name))
			})).Should(Succeed())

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
			// Restart uses a second-resolution timestamp. Give ops2 a distinct restart target.
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ops1), ops1)).To(Succeed())
			time.Sleep(time.Until(ops1.Status.StartTimestamp.Add(time.Second)))
			mockCompRunning(replicas, true)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops1))).Should(Equal(opsv1alpha1.OpsSucceedPhase))

			By("running ops2 after ops1 leaves the queue while ops3 keeps waiting")
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops2))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(g Gomega, cluster *appsv1.Cluster) {
				opsSlice, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(opsSlice).To(HaveLen(2))
				g.Expect(opsSlice[0].Name).To(Equal(ops2.Name))
				g.Expect(opsSlice[0].InQueue).Should(BeFalse())
				g.Expect(opsSlice[1].Name).To(Equal(ops3.Name))
				g.Expect(opsSlice[1].InQueue).Should(BeTrue())
			})).Should(Succeed())
		})

		It("wakes running and pending targets of a forced restart", func() {
			By("create cluster and mock it to running")
			replicas := int32(3)
			createMysqlCluster(replicas)
			mockCompRunning(replicas, false)

			By("create first restart ops")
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

			By("only the replacement remains after its targets exit")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(g Gomega, cluster *appsv1.Cluster) {
				opsSlice, _ := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(len(opsSlice)).Should(Equal(1))
				g.Expect(opsSlice[0].InQueue).Should(BeFalse())
				g.Expect(opsSlice[0].Name).To(Equal(ops3.Name))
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

		It("releases a queued forced restart when scaling times out", func() {
			By("create cluster and mock it to running")
			replicas := int32(3)
			createMysqlCluster(replicas)
			mockCompRunning(replicas, false)

			By("allow time to observe both queue records before scaling times out")
			ops := testops.NewOpsRequestObj("restart-ops-1", testCtx.DefaultNamespace,
				clusterObj.Name, opsv1alpha1.HorizontalScalingType)
			ops.Spec.TimeoutSeconds = pointer.Int32(3)
			ops.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{
				{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: mysqlCompName},
					ScaleOut:     &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: pointer.Int32(1)}},
				},
			}
			testops.CreateOpsRequest(ctx, testCtx, ops)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops))).Should(Equal(opsv1alpha1.OpsRunningPhase))

			restart := testops.NewOpsRequestObj("queued-restart", testCtx.DefaultNamespace, clusterObj.Name, opsv1alpha1.RestartType)
			restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: mysqlCompName}}
			restart.Spec.Force, restart.Spec.EnqueueOnForce = true, true
			testops.CreateOpsRequest(ctx, testCtx, restart)
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(queue).To(Equal([]opsv1alpha1.OpsRecorder{
					{Name: ops.Name, Type: ops.Spec.Type},
					{Name: restart.Name, Type: restart.Spec.Type, InQueue: true},
				}))
			})).Should(Succeed())

			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(ops))).Should(Equal(opsv1alpha1.OpsAbortedPhase))
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(restart))).Should(Equal(opsv1alpha1.OpsRunningPhase))
		})
	})
})

func ownerTestObjects() (*appsv1.Cluster, *opsv1alpha1.OpsRequest) {
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", UID: "original", Generation: 1},
		Spec:       appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: "db", ComponentDef: "database", Replicas: 1}}},
		Status:     appsv1.ClusterStatus{Phase: appsv1.RunningClusterPhase, Components: map[string]appsv1.ClusterComponentStatus{"db": {Phase: appsv1.RunningComponentPhase}}},
	}
	ops := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "stop-demo", Namespace: "default", UID: "request", Finalizers: []string{constant.OpsRequestFinalizerName},
			Labels:          map[string]string{constant.AppInstanceLabelKey: cluster.Name, constant.OpsRequestTypeLabelKey: string(opsv1alpha1.StopType)},
			OwnerReferences: []metav1.OwnerReference{{APIVersion: appsv1.GroupVersion.String(), Kind: appsv1.ClusterKind, Name: cluster.Name, UID: cluster.UID}}},
		Spec: opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.StopType},
	}
	return cluster, ops
}

func ownerTestReconciler(t *testing.T, objects ...client.Object) *OpsRequestReconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{batchv1.AddToScheme, corev1.AddToScheme, appsv1.AddToScheme, opsv1alpha1.AddToScheme, workloads.AddToScheme, dpv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	return &OpsRequestReconciler{Client: fake.NewClientBuilder().WithScheme(scheme).
		WithIndex(&opsv1alpha1.OpsRequest{}, dependencyIndex, indexPendingDependencies).
		WithStatusSubresource(&appsv1.Cluster{}, &opsv1alpha1.OpsRequest{}).WithObjects(objects...).Build(),
		Scheme: scheme, Recorder: record.NewFakeRecorder(100)}
}

func reconcileOwnerTest(t *testing.T, r *OpsRequestReconciler, ops *opsv1alpha1.OpsRequest) {
	t.Helper()
	if _, err := r.Reconcile(context.Background(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}); err != nil {
		t.Fatal(err)
	}
}

func TestOpsRequestEstablishesOwnerWithExistingLabels(t *testing.T) {
	cluster, ops := ownerTestObjects()
	ops.OwnerReferences = nil
	r := ownerTestReconciler(t, cluster, ops)
	reconcileOwnerTest(t, r, ops)
	actual := &opsv1alpha1.OpsRequest{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(ops), actual); err != nil {
		t.Fatal(err)
	}
	if len(actual.OwnerReferences) != 1 || actual.OwnerReferences[0].UID != cluster.UID {
		t.Fatalf("pre-labelled request did not acquire Cluster owner: %v", actual.OwnerReferences)
	}
	reconcileOwnerTest(t, r, ops)
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(ops), actual); err != nil {
		t.Fatal(err)
	}
	if actual.Status.Phase != opsv1alpha1.OpsPendingPhase {
		t.Fatalf("owned request did not advance: %s", actual.Status.Phase)
	}
}

func TestOpsRequestDoesNotRetargetRecreatedCluster(t *testing.T) {
	for _, tc := range []struct {
		name       string
		phase      opsv1alpha1.OpsPhase
		cancel     bool
		deleting   bool
		apiVersion string
	}{
		{name: "action", phase: opsv1alpha1.OpsCreatingPhase},
		{name: "result", phase: opsv1alpha1.OpsRunningPhase},
		{name: "cancel", phase: opsv1alpha1.OpsRunningPhase, cancel: true},
		{name: "cancelling", phase: opsv1alpha1.OpsCancellingPhase, cancel: true},
		{name: "completed", phase: opsv1alpha1.OpsSucceedPhase},
		{name: "deleting", phase: opsv1alpha1.OpsRunningPhase, deleting: true},
		{name: "older-owner-api", phase: opsv1alpha1.OpsCreatingPhase, apiVersion: "apps.kubeblocks.io/v1alpha1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			cluster, ops := ownerTestObjects()
			ops.Status.Phase = tc.phase
			if tc.apiVersion != "" {
				ops.OwnerReferences[0].APIVersion = tc.apiVersion
			}
			if tc.cancel {
				ops.Spec.Type = opsv1alpha1.VerticalScalingType
				ops.Spec.Cancel = true
				ops.Labels[constant.OpsRequestTypeLabelKey] = string(ops.Spec.Type)
			}
			r := ownerTestReconciler(t, cluster, ops)
			if err := r.Delete(ctx, cluster); err != nil {
				t.Fatal(err)
			}
			replacement := cluster.DeepCopy()
			replacement.UID = "replacement"
			replacement.ResourceVersion = ""
			replacement.Annotations = map[string]string{constant.OpsRequestAnnotationKey: `[{"name":"new-request"},{"name":"stop-demo"}]`}
			if err := r.Create(ctx, replacement); err != nil {
				t.Fatal(err)
			}
			before := replacement.DeepCopy()
			if tc.deleting {
				if err := r.Delete(ctx, ops); err != nil {
					t.Fatal(err)
				}
			}
			actual := &opsv1alpha1.OpsRequest{}
			if !tc.deleting {
				if err := r.Get(ctx, client.ObjectKeyFromObject(ops), actual); err != nil {
					t.Fatal(err)
				}
				beforeOps := actual.DeepCopy()
				for i := 0; i < 2; i++ {
					if _, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}); err == nil {
						t.Fatal("expected owner mismatch error")
					}
					if err := r.Get(ctx, client.ObjectKeyFromObject(ops), actual); err != nil {
						t.Fatal(err)
					}
					if !reflect.DeepEqual(beforeOps, actual) {
						t.Fatal("owner mismatch changed or started deleting the request")
					}
				}
				// Simulate GC marking the dependent for deletion after the owner has disappeared.
				if err := r.Delete(ctx, actual); err != nil {
					t.Fatal(err)
				}
			}
			// The deletion event must reach finalizer cleanup despite the owner mismatch.
			reconcileOwnerTest(t, r, ops)
			if err := r.Get(ctx, client.ObjectKeyFromObject(ops), actual); !apierrors.IsNotFound(err) {
				t.Fatalf("old request was not finalized: %v", err)
			}
			after := &appsv1.Cluster{}
			if err := r.Get(ctx, client.ObjectKeyFromObject(replacement), after); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(before, after) {
				t.Fatalf("old request changed replacement Cluster: before=%#v after=%#v", before, after)
			}
		})
	}
}

func TestOpsRequestDeletionWithoutCluster(t *testing.T) {
	_, ops := ownerTestObjects()
	ops.Status.Phase = opsv1alpha1.OpsRunningPhase
	r := ownerTestReconciler(t, ops)
	ctx := context.Background()
	if err := r.Delete(ctx, ops); err != nil {
		t.Fatal(err)
	}
	reconcileOwnerTest(t, r, ops)
	if err := r.Get(ctx, client.ObjectKeyFromObject(ops), &opsv1alpha1.OpsRequest{}); !apierrors.IsNotFound(err) {
		t.Fatalf("request without its Cluster was not finalized: %v", err)
	}
	// A queued retry after deletion should stop.
	result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)})
	if err != nil || !result.IsZero() {
		t.Fatalf("deleted request requeued: result=%v err=%v", result, err)
	}
}

func TestOpsRequestSameOwnerStillExecutesStop(t *testing.T) {
	cluster, ops := ownerTestObjects()
	ops.Status.Phase = opsv1alpha1.OpsCreatingPhase
	r := ownerTestReconciler(t, cluster, ops)
	reconcileOwnerTest(t, r, ops)
	actual := &appsv1.Cluster{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(cluster), actual); err != nil {
		t.Fatal(err)
	}
	if !ptr.Deref(actual.Spec.ComponentSpecs[0].Stop, false) {
		t.Fatal("Stop did not update its original Cluster")
	}
}

func TestOpsRequestRejectedTerminalWriteRetainsGrant(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, restart := pendingTargetOps(opsv1alpha1.RestartType)
	restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	next := pendingQueueOps("next", opsv1alpha1.StopType, "")
	r := ownerTestReconciler(t, cluster, restart, next)
	reconcileOwnerTest(t, r, restart)
	reconcileOwnerTest(t, r, next)
	clusterKey := client.ObjectKeyFromObject(cluster)
	g.Expect(r.Get(ctx, clusterKey, cluster)).To(Succeed())
	cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
	g.Expect(r.Update(ctx, cluster)).To(Succeed())

	// Reject only the first attempt. A second, unconditional status patch would succeed.
	base := r.Client.(client.WithWatch)
	recorder := record.NewFakeRecorder(10)
	r.Recorder = recorder
	writes := 0
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cli client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			writes++
			if writes == 1 {
				return apierrors.NewConflict(schema.GroupResource{Resource: "opsrequests"}, obj.GetName(), errors.New("conflict"))
			}
			return cli.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	key := client.ObjectKeyFromObject(restart)
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	g.Expect(apierrors.IsConflict(err)).To(BeTrue())
	g.Expect(writes).To(Equal(1))
	g.Expect(recorder.Events).NotTo(Receive())
	r.Client = base
	g.Expect(r.Get(ctx, key, restart)).To(Succeed())
	g.Expect(restart.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	reconcileOwnerTest(t, r, next)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(next), next)).To(Succeed())
	g.Expect(next.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))

	// The rejected result was never committed. The same grant can now be used.
	g.Expect(r.Get(ctx, clusterKey, cluster)).To(Succeed())
	cluster.Spec.ComponentSpecs[0].Stop = nil
	g.Expect(r.Update(ctx, cluster)).To(Succeed())
	reconcileOwnerTest(t, r, restart)
	g.Expect(r.Get(ctx, key, restart)).To(Succeed())
	g.Expect(restart.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
	g.Expect(r.Get(ctx, clusterKey, cluster)).To(Succeed())
	g.Expect(cluster.Spec.ComponentSpecs[0].Annotations).To(HaveKey(constant.RestartAnnotationKey))
}

func TestOpsRequestSuccessRetriesOnlyCleanup(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, stop := ownerTestObjects()
	stop.Status.Phase = opsv1alpha1.OpsPendingPhase
	r := ownerTestReconciler(t, cluster, stop)
	reconcileOwnerTest(t, r, stop)
	reconcileOwnerTest(t, r, stop)
	observeStoppedCluster(t, r, cluster)
	base := r.Client.(client.WithWatch)
	fault := errors.New("status response lost")
	// The server committed Succeed, but the controller did not receive the response.
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cli client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if err := cli.SubResource(sub).Patch(ctx, obj, patch, opts...); err != nil {
				return err
			}
			if obj.(*opsv1alpha1.OpsRequest).Status.Phase == opsv1alpha1.OpsSucceedPhase {
				return fault
			}
			return nil
		},
	})
	req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(stop)}
	_, err := r.Reconcile(ctx, req)
	g.Expect(err).To(MatchError(fault))
	g.Expect(base.Get(ctx, req.NamespacedName, stop)).To(Succeed())
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsSucceedPhase))
	result := stop.Status.DeepCopy()
	g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))

	// Even if the desired state changes, retrying cleanup cannot change the result.
	cluster.Spec.ComponentSpecs[0].Stop = nil
	g.Expect(base.Update(ctx, cluster)).To(Succeed())
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
			return apierrors.NewConflict(schema.GroupResource{Resource: "clusters"}, cluster.Name, errors.New("conflict"))
		},
	})
	_, err = r.Reconcile(ctx, req)
	g.Expect(apierrors.IsConflict(err)).To(BeTrue())
	r.Client = base
	reconcileOwnerTest(t, r, stop)
	reconcileOwnerTest(t, r, stop)
	g.Expect(base.Get(ctx, req.NamespacedName, stop)).To(Succeed())
	g.Expect(&stop.Status).To(Equal(result))
	g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
}

func TestRestoreReleasesCreatedCluster(t *testing.T) {
	for _, tc := range []struct {
		name string
		want opsv1alpha1.OpsPhase
	}{
		{"success", opsv1alpha1.OpsSucceedPhase},
		{"failure", opsv1alpha1.OpsFailedPhase},
		{"timeout", opsv1alpha1.OpsAbortedPhase},
		{"deleting target", opsv1alpha1.OpsFailedPhase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := NewWithT(t)
				ctx := t.Context()
				ops := pendingQueueOps("restore", opsv1alpha1.RestoreType, "")
				ops.OwnerReferences, ops.Labels = nil, nil
				ops.Spec.Restore = &opsv1alpha1.Restore{BackupName: "snapshot"}
				ops.Spec.TimeoutSeconds = ptr.To(int32(60))
				backup := &dpv1alpha1.Backup{
					ObjectMeta: metav1.ObjectMeta{Name: "snapshot", Namespace: ops.Namespace, Annotations: map[string]string{
						constant.ClusterSnapshotAnnotationKey: `{"spec":{"componentSpecs":[{"name":"db","componentDef":"database","replicas":1}]}}`,
					}},
					Status: dpv1alpha1.BackupStatus{Phase: dpv1alpha1.BackupPhaseCompleted},
				}
				r := ownerTestReconciler(t, ops, backup)
				reconcileOwnerTest(t, r, ops)
				reconcileOwnerTest(t, r, ops)
				cluster := &appsv1.Cluster{}
				key := client.ObjectKey{Namespace: ops.Namespace, Name: ops.Spec.ClusterName}
				g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
				g.Expect(cluster.Annotations[constant.OpsRequestAnnotationKey]).To(ContainSubstring(ops.Name))
				switch tc.name {
				case "timeout":
					time.Sleep(time.Minute)
				case "deleting target":
					cluster.Finalizers = []string{"test.kubeblocks.io/hold"}
					g.Expect(r.Update(ctx, cluster)).To(Succeed())
					g.Expect(r.Delete(ctx, cluster)).To(Succeed())
				default:
					condition := metav1.Condition{Type: appsv1.ConditionTypeRestore, Status: metav1.ConditionFalse}
					if tc.want == opsv1alpha1.OpsSucceedPhase {
						condition.Status = metav1.ConditionTrue
						cluster.Status.Phase = appsv1.RunningClusterPhase
					}
					cluster.Status.Conditions = []metav1.Condition{condition}
					g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
				}
				reconcileOwnerTest(t, r, ops)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
				g.Expect(ops.Status.Phase).To(Equal(tc.want))
				g.Expect(ops.DeletionTimestamp).To(BeNil())
				reconcileOwnerTest(t, r, ops)
				g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
				g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
			})
		})
	}
}

func TestOpsRequestMissingRestoreTarget(t *testing.T) {
	g := NewWithT(t)
	ops := pendingQueueOps("restore", opsv1alpha1.RestoreType, "")
	ops.OwnerReferences = nil
	ops.Spec.Restore = &opsv1alpha1.Restore{BackupName: "snapshot"}
	ops.Status.Phase = opsv1alpha1.OpsRunningPhase
	ops.SetStatusCondition(*opsv1alpha1.NewValidatePassedCondition(ops.Name))
	r := ownerTestReconciler(t, ops)
	writes := 0
	r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cli client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			writes++
			return cli.SubResource(sub).Patch(ctx, obj, patch, opts...)
		},
	})
	reconcileOwnerTest(t, r, ops)
	reconcileOwnerTest(t, r, ops)
	g.Expect(writes).To(Equal(1))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
	g.Expect(meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)).NotTo(BeNil())
	validated := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeValidated)
	g.Expect(validated.Status).To(Equal(metav1.ConditionFalse))
	g.Expect(validated.Reason).To(Equal(opsv1alpha1.ReasonClusterNotFound))
}

func startBackup(t *testing.T, name string) (*OpsRequestReconciler, *opsv1alpha1.OpsRequest) {
	t.Helper()
	cluster, ops := pendingTargetOps(opsv1alpha1.BackupType)
	policy := &dpv1alpha1.BackupPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "policy", Namespace: cluster.Namespace, Labels: map[string]string{constant.AppInstanceLabelKey: cluster.Name}},
		Status:     dpv1alpha1.BackupPolicyStatus{Phase: dpv1alpha1.AvailablePhase},
		Spec:       dpv1alpha1.BackupPolicySpec{BackupMethods: []dpv1alpha1.BackupMethod{{Name: "snapshot", SnapshotVolumes: ptr.To(true)}}},
	}
	ops.Spec.Backup = &opsv1alpha1.Backup{BackupName: name, BackupPolicyName: policy.Name, BackupMethod: "snapshot"}
	r := ownerTestReconciler(t, cluster, ops, policy)
	preemptionStep(t, r)(ops, opsv1alpha1.OpsCreatingPhase)
	return r, ops
}

func TestOpsRequestBackupReturnsProgressConflict(t *testing.T) {
	for _, name := range []string{"one-backup", ""} {
		t.Run("name="+name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := NewWithT(t)
				ctx := t.Context()
				r, ops := startBackup(t, name)
				time.Sleep(time.Second)
				key := client.ObjectKeyFromObject(ops)
				base := r.Client.(client.WithWatch)
				r.Client = interceptor.NewClient(base, interceptor.Funcs{
					Create: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if err := cli.Create(ctx, obj, opts...); err != nil {
							return err
						}
						g.Expect(cli.Get(ctx, key, ops)).To(Succeed())
						ops.Labels["owner"] = "db"
						return cli.Update(ctx, ops)
					},
				})
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
				g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
				g.Expect(base.Get(ctx, key, ops)).To(Succeed())
				g.Expect(ops.Labels).To(HaveKeyWithValue("owner", "db"))
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))

				time.Sleep(time.Second)
				r.Client = base
				step := preemptionStep(t, r)
				step(ops, opsv1alpha1.OpsRunningPhase)
				backups := &dpv1alpha1.BackupList{}
				g.Expect(base.List(ctx, backups)).To(Succeed())
				g.Expect(backups.Items).To(HaveLen(1))
				backup := &backups.Items[0]
				expected := name
				if expected == "" {
					expected = "backup-default-demo-" + ops.Status.StartTimestamp.UTC().Format("20060102150405")
				}
				g.Expect(backup.Name).To(Equal(expected))
				g.Expect(backup.Labels).To(HaveKeyWithValue(constant.OpsRequestUIDLabelKey, string(ops.UID)))
				g.Expect(r.parseBackupOpsRequest(ctx, backup)).To(Equal([]reconcile.Request{{NamespacedName: key}}))
				backup.Status.Phase = dpv1alpha1.BackupPhaseCompleted
				g.Expect(base.Update(ctx, backup)).To(Succeed())
				step(ops, opsv1alpha1.OpsSucceedPhase)
			})
		})
	}
}

func TestOpsRequestBackupIdentity(t *testing.T) {
	for _, tc := range []struct {
		scenario, reason string
	}{
		{"rename before retry", "changing backup name"},
		{"rename while running", "changing backup name"},
		{"multiple", "multiple backups"},
		{"foreign", "already exists"},
		{"deleted", "backup not found"},
	} {
		t.Run(tc.scenario, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			r, ops := startBackup(t, "original")
			step := preemptionStep(t, r)
			backup := &dpv1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{
					Name:      ops.Spec.Backup.BackupName,
					Namespace: ops.Namespace,
					Labels: map[string]string{
						constant.OpsRequestNameLabelKey: ops.Name,
						constant.OpsRequestTypeLabelKey: string(ops.Spec.Type),
						constant.AppInstanceLabelKey:    ops.Spec.ClusterName,
						constant.OpsRequestUIDLabelKey:  string(ops.UID),
					},
				},
				Spec: dpv1alpha1.BackupSpec{BackupPolicyName: "policy", BackupMethod: "snapshot"},
			}
			if tc.scenario == "foreign" {
				backup.Labels[constant.OpsRequestUIDLabelKey] = "previous-request"
			}
			g.Expect(r.Create(ctx, backup)).To(Succeed())
			count := 1
			switch tc.scenario {
			case "rename before retry", "rename while running":
				if tc.scenario == "rename while running" {
					step(ops, opsv1alpha1.OpsRunningPhase)
				}
				ops.Spec.Backup.BackupName = "changed"
				g.Expect(r.Update(ctx, ops)).To(Succeed())
			case "multiple":
				other := backup.DeepCopy()
				other.Name = "second"
				other.ResourceVersion = ""
				g.Expect(r.Create(ctx, other)).To(Succeed())
				count = 2
			case "deleted":
				step(ops, opsv1alpha1.OpsRunningPhase)
				g.Expect(r.Delete(ctx, backup)).To(Succeed())
				count = 0
			}
			step(ops, opsv1alpha1.OpsFailedPhase)
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).To(ContainSubstring(tc.reason))
			backups := &dpv1alpha1.BackupList{}
			g.Expect(r.List(ctx, backups)).To(Succeed())
			g.Expect(backups.Items).To(HaveLen(count))
		})
	}
}

func TestOpsRequestBackupCacheLag(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		r, ops := startBackup(t, "")
		key := client.ObjectKeyFromObject(ops)
		base := r.Client.(client.WithWatch)
		// First the old object is still visible, then the cache sees only its deletion.
		oldVisible := true
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			List: func(ctx context.Context, cli client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
				if _, ok := list.(*dpv1alpha1.BackupList); ok {
					return nil
				}
				return cli.List(ctx, list, opts...)
			},
			Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
				if backup, ok := obj.(*dpv1alpha1.Backup); ok {
					if oldVisible {
						backup.Name, backup.Namespace, backup.UID = key.Name, key.Namespace, "old-backup"
						backup.Labels = map[string]string{constant.OpsRequestUIDLabelKey: "old-request"}
						return nil
					}
					return apierrors.NewNotFound(schema.GroupResource{Resource: "backups"}, key.Name)
				}
				return cli.Get(ctx, key, obj, opts...)
			},
		})
		// Both Create and AlreadyExists can precede the Backup watch event.
		for range 2 {
			result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
			oldVisible = false
			time.Sleep(result.RequeueAfter)
		}
		backups := &dpv1alpha1.BackupList{}
		g.Expect(base.List(ctx, backups)).To(Succeed())
		g.Expect(backups.Items).To(HaveLen(1))
		r.Client = base
		step := preemptionStep(t, r)
		step(ops, opsv1alpha1.OpsRunningPhase)
		backups.Items[0].Status.Phase = dpv1alpha1.BackupPhaseFailed
		g.Expect(base.Update(ctx, &backups.Items[0])).To(Succeed())
		step(ops, opsv1alpha1.OpsFailedPhase)
	})
}

func TestCustomProgressOnRetry(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, op := pendingTargetOps(opsv1alpha1.CustomType)
	op.UID = "abcdeabc-1234-1234-1234-123456789abc"
	op.Spec.CustomOps = &opsv1alpha1.CustomOps{OpsDefinitionName: "run-pod", CustomOpsComponents: []opsv1alpha1.CustomOpsComponent{
		{ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"}},
	}}
	def := &opsv1alpha1.OpsDefinition{ObjectMeta: metav1.ObjectMeta{Name: op.Spec.CustomOps.OpsDefinitionName},
		Spec: opsv1alpha1.OpsDefinitionSpec{Actions: []opsv1alpha1.OpsAction{{
			Name: "run", FailurePolicy: opsv1alpha1.FailurePolicyFail,
			Workload: &opsv1alpha1.OpsWorkloadAction{Type: opsv1alpha1.PodWorkload, BackoffLimit: 1,
				PodSpec: corev1.PodSpec{Containers: []corev1.Container{{Name: "test", Image: "test/image"}}}},
		}}},
	}
	op.Spec.PreConditionDeadlineSeconds = ptr.To(int32(60))
	comp := testapps.NewComponentFactory(cluster.Namespace, "demo-db", "database").GetObject()
	comp.Status.Phase = appsv1.RunningComponentPhase
	def.Spec.PreConditions = []opsv1alpha1.PreCondition{{Rule: &opsv1alpha1.Rule{
		Expression: `{{ eq .component.status.phase "Running" }}`, Message: "wait for running",
	}}}
	r := ownerTestReconciler(t, cluster, op, def, comp)
	reconcileOwnerTest(t, r, op) // set the precondition deadline
	step := preemptionStep(t, r)
	step(op, opsv1alpha1.OpsCreatingPhase)
	step(op, opsv1alpha1.OpsRunningPhase)
	key := client.ObjectKeyFromObject(op)
	base := r.Client.(client.WithWatch)
	unavailable := errors.New("cannot create Pod")
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return unavailable
		},
	})
	failCreate := func() {
		t.Helper()
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(err).To(MatchError(unavailable))
		g.Expect(base.Get(ctx, key, op)).To(Succeed())
	}
	// Initialization is confirmed even when the first dispatch fails.
	failCreate()
	details := op.Status.Components["db"].ProgressDetails
	g.Expect(details).To(HaveLen(1))
	g.Expect(details[0].Status).To(Equal(opsv1alpha1.PendingProgressStatus))
	g.Expect(details[0].ActionTasks).To(BeEmpty())

	failing := r.Client
	r.Client = base
	// Pending details do not mean that the first action has started.
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(comp), comp)).To(Succeed())
	comp.Status.Phase = appsv1.FailedComponentPhase
	g.Expect(r.Update(ctx, comp)).To(Succeed())
	result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
	g.Expect(r.Get(ctx, key, op)).To(Succeed())
	g.Expect(op.Status.Components["db"].PreCheckResult.Pass).To(BeFalse())
	pendingPods := &corev1.PodList{}
	g.Expect(r.List(ctx, pendingPods)).To(Succeed())
	g.Expect(pendingPods.Items).To(BeEmpty())
	// Removing the rule while waiting also removes its failed result.
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(def), def)).To(Succeed())
	def.Spec.PreConditions = nil
	g.Expect(r.Update(ctx, def)).To(Succeed())
	step(op, opsv1alpha1.OpsRunningPhase)
	g.Expect(op.Status.Components["db"].PreCheckResult).To(BeNil())
	task := func() opsv1alpha1.ActionTask {
		return op.Status.Components["db"].ProgressDetails[0].ActionTasks[0]
	}
	first := task()
	pods := &corev1.PodList{}
	g.Expect(r.List(ctx, pods)).To(Succeed())
	g.Expect(pods.Items).To(HaveLen(1))
	pods.Items[0].Status.Phase = corev1.PodFailed
	g.Expect(r.Status().Update(ctx, &pods.Items[0])).To(Succeed())

	// A failed retry creation cannot consume the only available retry.
	r.Client = failing
	version := op.ResourceVersion
	failCreate()
	g.Expect(task()).To(Equal(first))
	g.Expect(op.ResourceVersion).To(Equal(version))
	r.Client = base
	step(op, opsv1alpha1.OpsRunningPhase)
	g.Expect(task().Retries).To(Equal(int32(1)))
	g.Expect(task().ObjectKey).NotTo(Equal(first.ObjectKey))
}

func preemptionStep(t *testing.T, r *OpsRequestReconciler) func(*opsv1alpha1.OpsRequest, opsv1alpha1.OpsPhase) {
	g := NewWithT(t)
	return func(op *opsv1alpha1.OpsRequest, want opsv1alpha1.OpsPhase) {
		t.Helper()
		reconcileOwnerTest(t, r, op)
		g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(op), op)).To(Succeed())
		g.Expect(op.Status.Phase).To(Equal(want), "%s: %v", op.Name, op.Status.Conditions)
	}
}

func TestPreemptionAfterScalingTargetRemoved(t *testing.T) {
	for _, preempt := range []bool{false, true} {
		t.Run(fmt.Sprintf("preempt-%t", preempt), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, first := pendingTargetOps(opsv1alpha1.HorizontalScalingType)
			cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: "aux", ComponentDef: "database", Replicas: 1})
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			def.Namespace = cluster.Namespace
			second := pendingQueueOps("second", opsv1alpha1.HorizontalScalingType, "")
			second.Spec.Force = true
			add := func(name string) opsv1alpha1.HorizontalScaling {
				return opsv1alpha1.HorizontalScaling{ComponentOps: opsv1alpha1.ComponentOps{ComponentName: name},
					ScaleOut: &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))}}}
			}
			first.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{add("db")}
			second.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{add("db"), add("aux")}
			stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
			stop.Spec.Force = true
			stop.Spec.StopList = []opsv1alpha1.ComponentOps{{ComponentName: "aux"}}
			r := ownerTestReconciler(t, cluster, def, first, second, stop)
			step := preemptionStep(t, r)
			step(first, opsv1alpha1.OpsCreatingPhase)
			step(first, opsv1alpha1.OpsRunningPhase)
			step(second, opsv1alpha1.OpsCreatingPhase)
			// The second request can no longer compare instance sets with the first.
			key := client.ObjectKeyFromObject(cluster)
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			cluster.Spec.ComponentSpecs = cluster.Spec.ComponentSpecs[1:]
			g.Expect(r.Update(ctx, cluster)).To(Succeed())
			if preempt {
				step(stop, opsv1alpha1.OpsCreatingPhase)
				step(second, opsv1alpha1.OpsAbortedPhase)
			} else {
				step(second, opsv1alpha1.OpsFailedPhase)
				condition := meta.FindStatusCondition(second.Status.Conditions, opsv1alpha1.ConditionTypeValidated)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Message).To(ContainSubstring("db"))
				step(stop, opsv1alpha1.OpsCreatingPhase)
			}
			reconcileOwnerTest(t, r, second)
			step(stop, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))
			g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(1)))
		})
	}
}

func TestForceStopPreemptsBackupScalingWithoutRecheckingBackup(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, scale := pendingTargetOps(opsv1alpha1.HorizontalScalingType)
	cluster.Status = appsv1.ClusterStatus{Phase: appsv1.CreatingClusterPhase}
	def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
	def.Namespace = cluster.Namespace
	backup := &dpv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: "snapshot", Namespace: cluster.Namespace},
		Status: dpv1alpha1.BackupStatus{Phase: dpv1alpha1.BackupPhaseCompleted}}
	scale.Spec.Force = true
	scale.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
		ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
		ScaleOut: &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))},
			FromBackup: &opsv1alpha1.FromBackup{Name: backup.Name}},
	}}
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
	stop.Spec.Force = true
	r := ownerTestReconciler(t, cluster, def, scale, stop, backup)
	step := preemptionStep(t, r)
	step(scale, opsv1alpha1.OpsCreatingPhase)
	step(scale, opsv1alpha1.OpsRunningPhase)
	step(stop, opsv1alpha1.OpsCreatingPhase)
	step(stop, opsv1alpha1.OpsCreatingPhase)

	// A new scaling reconciliation would report the missing backup as a failure.
	g.Expect(r.Delete(ctx, backup)).To(Succeed())
	before := scale.Status.DeepCopy()
	step(scale, opsv1alpha1.OpsAbortedPhase)
	g.Expect(scale.Status.Progress).To(Equal(before.Progress))
	g.Expect(scale.Status.Components).To(Equal(before.Components))
	step(scale, opsv1alpha1.OpsAbortedPhase)
	step(stop, opsv1alpha1.OpsRunningPhase)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))
	g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(1)))
	restores := &dpv1alpha1.RestoreList{}
	g.Expect(r.List(ctx, restores)).To(Succeed())
	g.Expect(restores.Items).To(BeEmpty())
}

func observeRestartReady(t *testing.T, r *OpsRequestReconciler, cluster *appsv1.Cluster) {
	t.Helper()
	g := NewWithT(t)
	ctx := t.Context()
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	cluster.Status.ObservedGeneration = cluster.Generation
	cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{Phase: appsv1.RunningComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true}
	g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
	its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace}}
	its.Spec.Replicas = ptr.To(int32(1))
	its.Status.InstanceStatus = []workloads.InstanceStatus{{PodName: "demo-db-0", DesiredState: workloads.InstanceDesiredStateActive,
		CurrentState: workloads.InstanceCurrentStatePresent, Ready: true, Available: true, UpToDate: true}}
	g.Expect(r.Create(ctx, its)).To(Succeed())
}

func TestOpsRequestRestartPreemptionDuringCompletion(t *testing.T) {
	for _, conflict := range []bool{false, true} {
		t.Run(fmt.Sprintf("conflict=%t", conflict), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, a := pendingTargetOps(opsv1alpha1.RestartType)
			a.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
			b := pendingQueueOps("replacement", opsv1alpha1.RestartType, "")
			b.Spec.Force = true
			b.Spec.RestartList = a.Spec.RestartList
			dependent := queueTestExpose()
			dependent.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = a.Name
			r := ownerTestReconciler(t, cluster, a, b, dependent)
			step := preemptionStep(t, r)
			step(a, opsv1alpha1.OpsCreatingPhase)
			step(a, opsv1alpha1.OpsRunningPhase)
			step(dependent, opsv1alpha1.OpsPendingPhase)
			observeRestartReady(t, r, cluster)

			// Admit B while A is already submitting its result.
			base := r.Client.(client.WithWatch)
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, cli client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if obj.GetName() == a.Name && obj.(*opsv1alpha1.OpsRequest).Status.Phase == opsv1alpha1.OpsSucceedPhase {
						step(b, opsv1alpha1.OpsCreatingPhase)
						if conflict {
							return apierrors.NewConflict(opsv1alpha1.GroupVersion.WithResource("opsrequests").GroupResource(), a.Name, errors.New("conflict"))
						}
					}
					return cli.SubResource(sub).Patch(ctx, obj, patch, opts...)
				},
			})
			req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)}
			_, err := r.Reconcile(ctx, req)
			r.Client = base
			g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			g.Expect(r.Get(ctx, req.NamespacedName, a)).To(Succeed())
			if conflict {
				g.Expect(apierrors.IsConflict(err)).To(BeTrue())
				g.Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				step(b, opsv1alpha1.OpsCreatingPhase)
				step(a, opsv1alpha1.OpsAbortedPhase)
				step(dependent, opsv1alpha1.OpsCancelledPhase)
			} else {
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsSucceedPhase))
				step(dependent, opsv1alpha1.OpsCreatingPhase)
			}
			step(b, opsv1alpha1.OpsCreatingPhase)
			step(a, a.Status.Phase)
			step(b, opsv1alpha1.OpsRunningPhase)
		})
	}
}

func TestOpsRequestRestartPreemption(t *testing.T) {
	for _, state := range []string{"creating", "running", "ready", "disjoint"} {
		t.Run(state, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, a := pendingTargetOps(opsv1alpha1.RestartType)
			cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: "aux", ComponentDef: "database", Replicas: 1})
			a.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
			b := pendingQueueOps("replacement", opsv1alpha1.RestartType, "")
			b.Spec.Force = true
			b.Spec.RestartList = a.Spec.RestartList
			if state == "disjoint" {
				b.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "aux"}}
			}
			ha := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha", Namespace: a.Namespace, Annotations: map[string]string{"enable": "true"}}}
			if state == "running" {
				a.Annotations = map[string]string{constant.DisableHAAnnotationKey: ha.Name}
				b.Annotations[constant.DisableHAAnnotationKey] = ha.Name
			}
			r := ownerTestReconciler(t, cluster, a, b, ha)
			checkHA := func(enabled string) {
				t.Helper()
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ha), ha)).To(Succeed())
				g.Expect(ha.Annotations["enable"]).To(Equal(enabled))
			}
			step := preemptionStep(t, r)
			step(a, opsv1alpha1.OpsCreatingPhase)
			if state != "creating" {
				step(a, opsv1alpha1.OpsRunningPhase)
			}
			if state == "ready" {
				observeRestartReady(t, r, cluster)
			}
			step(b, opsv1alpha1.OpsCreatingPhase)
			g.Expect(dependentRequests(ctx, r.Client, b)).To(ContainElement(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)}))

			if state == "disjoint" {
				step(b, opsv1alpha1.OpsRunningPhase)
				step(a, opsv1alpha1.OpsRunningPhase)
				return
			}

			// The replacement waits without touching the target or the Cluster.
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			before, version := a.Status.DeepCopy(), cluster.ResourceVersion
			step(b, opsv1alpha1.OpsCreatingPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
			g.Expect(&a.Status).To(Equal(before))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.ResourceVersion).To(Equal(version))
			if state == "running" {
				checkHA("false")
			}
			step(a, opsv1alpha1.OpsAbortedPhase)
			g.Expect(a.Status.CompletionTimestamp.IsZero()).To(BeFalse())
			step(b, opsv1alpha1.OpsCreatingPhase)
			if state == "running" {
				checkHA("false")
			}
			step(a, opsv1alpha1.OpsAbortedPhase)
			step(b, opsv1alpha1.OpsRunningPhase)
			if state == "running" {
				checkHA("false")
			}
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(queuedRequests(ctx, cluster)).To(ConsistOf(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(b)}))
			if state == "running" {
				observeRestartReady(t, r, cluster)
				step(b, opsv1alpha1.OpsSucceedPhase)
				checkHA("true")
			}
		})
	}
}

func TestPreemptionWakesQueuedRestart(t *testing.T) {
	for _, change := range []string{"cluster resumes", "timeout removed", "stop all"} {
		t.Run(change, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, stop := pendingTargetOps(opsv1alpha1.StopType)
			stop.Spec.Force = true
			stop.Spec.StopList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
			restart := pendingQueueOps("restart", opsv1alpha1.RestartType, "")
			restart.Spec.RestartList = stop.Spec.StopList
			cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: "aux", ComponentDef: "database", Replicas: 1})
			switch change {
			case "cluster resumes":
				cluster.Spec.ComponentSpecs[1].Stop = ptr.To(true)
				cluster.Status.Components["aux"] = appsv1.ClusterComponentStatus{Phase: appsv1.StoppingComponentPhase}
				cluster.Status.Phase = appsv1.StoppingClusterPhase
			case "timeout removed":
				stop.Spec.TimeoutSeconds = ptr.To(int32(1))
			case "stop all":
				restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "aux"}}
			}
			r := ownerTestReconciler(t, cluster, stop, restart)
			read := func(obj client.Object) {
				t.Helper()
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(obj), obj)).To(Succeed())
			}
			reconcileOwnerTest(t, r, stop)
			read(stop)
			g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			if change == "timeout removed" {
				stop.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
				g.Expect(r.Status().Update(ctx, stop)).To(Succeed())
			}
			reconcileOwnerTest(t, r, restart)
			reconcileOwnerTest(t, r, restart)
			read(restart)
			g.Expect(restart.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
			read(cluster)
			var wake []reconcile.Request
			if change == "cluster resumes" {
				old := cluster.DeepCopy()
				cluster.Status.Components["aux"] = appsv1.ClusterComponentStatus{Phase: appsv1.StoppedComponentPhase}
				cluster.Status.Phase = appsv1.RunningClusterPhase
				g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
				g.Expect(clusterAffectsQueue(event.UpdateEvent{ObjectOld: old, ObjectNew: cluster})).To(BeTrue())
				old.Status.Phase = appsv1.UpdatingClusterPhase
				g.Expect(clusterAffectsQueue(event.UpdateEvent{ObjectOld: old, ObjectNew: cluster})).To(BeFalse())
				wake = queuedRequests(ctx, cluster)
			} else {
				old := stop.DeepCopy()
				if change == "stop all" {
					stop.Spec.StopList = nil
				} else {
					stop.Spec.TimeoutSeconds = ptr.To(int32(0))
				}
				// The fake client does not increment generation on spec edits.
				stop.Generation++
				g.Expect(r.Update(ctx, stop)).To(Succeed())
				g.Expect(opsRequestAffectsQueue(event.UpdateEvent{ObjectOld: old, ObjectNew: stop})).To(BeTrue())
				wake = dependentRequests(ctx, r.Client, stop)
			}
			g.Expect(wake).To(ContainElement(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(restart)}))
			reconcileOwnerTest(t, r, restart)
			read(restart)
			g.Expect(restart.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
			reconcileOwnerTest(t, r, restart)
			reconcileOwnerTest(t, r, stop)
			read(cluster)
			g.Expect(cluster.Spec.GetComponentByName(restart.Spec.RestartList[0].ComponentName).Stop).To(HaveValue(BeTrue()))
		})
	}
}

func TestPreemptionWakesReplacementWhenTargetChanges(t *testing.T) {
	for _, phase := range []opsv1alpha1.OpsPhase{opsv1alpha1.OpsPendingPhase, opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsCancellingPhase} {
		t.Run(string(phase), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, _ := ownerTestObjects()
			cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: "aux", ComponentDef: "database", Replicas: 1})
			a := queueTestScale("earlier", "", "1")
			aux := a.Spec.VerticalScalingList[0]
			aux.ComponentName = "aux"
			a.Spec.VerticalScalingList = append(a.Spec.VerticalScalingList, aux)
			backup := pendingQueueOps("backup", opsv1alpha1.BackupType, "")
			backup.Status.Phase = opsv1alpha1.OpsRunningPhase
			if phase == opsv1alpha1.OpsPendingPhase {
				a.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: backup.Name}
			}
			b := queueTestScale("replacement", "", "2")
			b.Spec.Force = true
			r := ownerTestReconciler(t, cluster, a, b, backup)
			step := func(op *opsv1alpha1.OpsRequest) {
				t.Helper()
				reconcileOwnerTest(t, r, op)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
			}
			step(a)
			if phase != opsv1alpha1.OpsPendingPhase {
				step(a)
			}
			if phase == opsv1alpha1.OpsCancellingPhase {
				a.Spec.Cancel = true
				g.Expect(r.Update(ctx, a)).To(Succeed())
				step(a)
			}
			g.Expect(a.Status.Phase).To(Equal(phase))
			step(b)
			step(b)
			g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			// B is waiting for A. Dropping db removes their conflict without a phase or queue change.
			old := a.DeepCopy()
			a.Spec.VerticalScalingList = a.Spec.VerticalScalingList[1:]
			a.Generation++
			g.Expect(r.Update(ctx, a)).To(Succeed())
			g.Expect(opsRequestAffectsQueue(event.UpdateEvent{ObjectOld: old, ObjectNew: a})).To(BeTrue())
			g.Expect(dependentRequests(ctx, r.Client, a)).To(ContainElement(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(b)}))
			beforeProgress := a.DeepCopy()
			step(a)
			g.Expect(a.Status.Phase).To(Equal(phase))
			g.Expect(opsRequestAffectsQueue(event.UpdateEvent{ObjectOld: beforeProgress, ObjectNew: a})).To(BeFalse())
			step(b)
			g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Resources.Requests.Cpu().String()).To(Equal("2"))
		})
	}
}

func TestForceStopPreemptsUnfinishedRollback(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, resize := pendingTargetOps(opsv1alpha1.VerticalScalingType)
	resize.Spec.VerticalScalingList = []opsv1alpha1.VerticalScaling{{
		ComponentOps:         opsv1alpha1.ComponentOps{ComponentName: "db"},
		ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
	}}
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
	stop.Spec.Force = true
	r := ownerTestReconciler(t, cluster, resize, stop)
	step := preemptionStep(t, r)
	step(resize, opsv1alpha1.OpsCreatingPhase)
	step(resize, opsv1alpha1.OpsRunningPhase)
	resize.Spec.Cancel = true
	g.Expect(r.Update(ctx, resize)).To(Succeed())
	step(resize, opsv1alpha1.OpsCancellingPhase)
	step(stop, opsv1alpha1.OpsCreatingPhase)
	step(stop, opsv1alpha1.OpsCreatingPhase)
	step(resize, opsv1alpha1.OpsAbortedPhase)
	step(stop, opsv1alpha1.OpsCreatingPhase)
	step(resize, opsv1alpha1.OpsAbortedPhase)
	step(stop, opsv1alpha1.OpsRunningPhase)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))
}

func TestOpsRequestPreemptionCycle(t *testing.T) {
	for _, three := range []bool{false, true} {
		t.Run(fmt.Sprintf("with-scaling=%t", three), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, start := pendingTargetOps(opsv1alpha1.StartType)
			stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
			stop.Spec.Force = true
			cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "group", Shards: 3, Template: cluster.Spec.ComponentSpecs[0]}}
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			scale := pendingQueueOps("scale", opsv1alpha1.HorizontalScalingType, "")
			scale.Spec.Force = true
			scale.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "group"}, Shards: ptr.To(int32(5)),
			}}
			const dep = constant.OpsDependentOnSuccessfulOpsAnnoKey
			if three {
				stop.Annotations[dep] = start.Name
			}
			r := ownerTestReconciler(t, cluster, def, start, stop, scale)
			step := preemptionStep(t, r)
			if three {
				step(stop, opsv1alpha1.OpsPendingPhase)
			}
			step(start, opsv1alpha1.OpsCreatingPhase)
			if three {
				step(scale, opsv1alpha1.OpsCreatingPhase)
				delete(stop.Annotations, dep)
				g.Expect(r.Update(ctx, stop)).To(Succeed())
			}
			step(stop, opsv1alpha1.OpsCreatingPhase)
			winner := stop
			if three {
				// Stop targets both later requests, Start targets Stop, and scaling targets Start.
				step(scale, opsv1alpha1.OpsCreatingPhase)
				step(start, opsv1alpha1.OpsCreatingPhase)
				step(stop, opsv1alpha1.OpsAbortedPhase)
				step(stop, opsv1alpha1.OpsAbortedPhase)
				winner = scale
			}
			step(winner, opsv1alpha1.OpsCreatingPhase)
			step(start, opsv1alpha1.OpsAbortedPhase)
			step(start, opsv1alpha1.OpsAbortedPhase)
			step(winner, opsv1alpha1.OpsRunningPhase)
		})
	}
}

func TestOpsRequestPreemptionWithdrawal(t *testing.T) {
	for _, withdraw := range []string{"delete", "timeout", "cancel"} {
		t.Run(withdraw, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				g := NewWithT(t)
				ctx := t.Context()
				cluster, a := pendingTargetOps(opsv1alpha1.VerticalScalingType)
				a.Spec.VerticalScalingList = []opsv1alpha1.VerticalScaling{{
					ComponentOps:         opsv1alpha1.ComponentOps{ComponentName: "db"},
					ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
				}}
				b := pendingQueueOps("resize", opsv1alpha1.VerticalScalingType, "")
				b.Spec.VerticalScalingList = a.Spec.VerticalScalingList
				b.Spec.Force = true
				b.Spec.TimeoutSeconds = ptr.To(int32(10))
				r := ownerTestReconciler(t, cluster, a, b)
				reconcileOwnerTest(t, r, a)
				reconcileOwnerTest(t, r, b)
				base := r.Client.(client.WithWatch)
				r.Client = interceptor.NewClient(base, interceptor.Funcs{
					SubResourcePatch: func(ctx context.Context, cli client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
						g.Expect(obj.GetName()).To(Equal(a.Name))
						g.Expect(obj.(*opsv1alpha1.OpsRequest).Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
						return apierrors.NewConflict(schema.GroupResource{Resource: "opsrequests"}, obj.GetName(), errors.New("conflict"))
					},
				})
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
				g.Expect(apierrors.IsConflict(err)).To(BeTrue())
				r.Client = base
				result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(b)})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(result.RequeueAfter).To(Equal(10 * time.Second))
				switch withdraw {
				case "cancel":
					g.Expect(r.Get(ctx, client.ObjectKeyFromObject(b), b)).To(Succeed())
					b.Spec.Cancel = true
					g.Expect(r.Update(ctx, b)).To(Succeed())
				case "delete":
					g.Expect(r.Delete(ctx, b)).To(Succeed())
				case "timeout":
					time.Sleep(result.RequeueAfter)
				}
				// The rejected abort was never committed. A withdrawn request cannot renew it.
				reconcileOwnerTest(t, r, a)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(a), a)).To(Succeed())
				g.Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				reconcileOwnerTest(t, r, b)
				err = r.Get(ctx, client.ObjectKeyFromObject(b), b)
				switch withdraw {
				case "timeout":
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				case "cancel":
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsCancellingPhase))
				case "delete":
					g.Expect(apierrors.IsNotFound(err)).To(BeTrue())
				}
			})
		})
	}
}

func TestOpsPreemptionStoppedCluster(t *testing.T) {
	g := NewWithT(t)
	cluster, start := pendingTargetOps(opsv1alpha1.StartType)
	cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
	cluster.Status.Phase = appsv1.StoppedClusterPhase
	cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{Phase: appsv1.StoppedComponentPhase}
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
	stop.Spec.Force = true
	r := ownerTestReconciler(t, cluster, start, stop)
	reconcileOwnerTest(t, r, start)
	reconcileOwnerTest(t, r, stop)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(stop), stop)).To(Succeed())
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	reconcileOwnerTest(t, r, start)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(start), start)).To(Succeed())
	g.Expect(start.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	reconcileOwnerTest(t, r, stop)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(stop), stop)).To(Succeed())
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
	reconcileOwnerTest(t, r, stop)
	reconcileOwnerTest(t, r, start)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
}

func TestHorizontalScalingPreemptionSkipsUnrelatedTargets(t *testing.T) {
	shards := func(name string, count int32) opsv1alpha1.HorizontalScaling {
		return opsv1alpha1.HorizontalScaling{ComponentOps: opsv1alpha1.ComponentOps{ComponentName: name}, Shards: ptr.To(count)}
	}
	db := opsv1alpha1.ComponentOps{ComponentName: "db"}
	delta := opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))}
	out := opsv1alpha1.HorizontalScaling{ComponentOps: db, ScaleOut: &opsv1alpha1.ScaleOut{ReplicaChanger: delta}}
	in := opsv1alpha1.HorizontalScaling{ComponentOps: db, ScaleIn: &opsv1alpha1.ScaleIn{ReplicaChanger: delta}}
	left, right, replace := shards("left", 2), shards("right", 2), shards("right", 3)
	for _, tc := range []struct {
		name                  string
		first, second, next   opsv1alpha1.HorizontalScaling
		wantEarlier, wantNext opsv1alpha1.OpsPhase
	}{
		{"component first", out, right, replace, opsv1alpha1.OpsAbortedPhase, opsv1alpha1.OpsRunningPhase},
		{"sharding first", right, out, replace, opsv1alpha1.OpsAbortedPhase, opsv1alpha1.OpsRunningPhase},
		{"two shardings", left, right, replace, opsv1alpha1.OpsAbortedPhase, opsv1alpha1.OpsRunningPhase},
		{"disjoint", out, left, replace, opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsRunningPhase},
		{"replica conflict", left, out, in, opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsFailedPhase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			cluster, a := pendingTargetOps(opsv1alpha1.HorizontalScalingType)
			cluster.Spec.Shardings = []appsv1.ClusterSharding{
				{Name: "left", Shards: 1, Template: cluster.Spec.ComponentSpecs[0]},
				{Name: "right", Shards: 1, Template: cluster.Spec.ComponentSpecs[0]},
			}
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			def.Namespace = cluster.Namespace
			a.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{tc.first, tc.second}
			b := pendingQueueOps("replace", opsv1alpha1.HorizontalScalingType, "")
			b.Spec.Force = true
			b.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{tc.next}
			r := ownerTestReconciler(t, cluster, a, b, def)
			step := preemptionStep(t, r)
			step(a, opsv1alpha1.OpsCreatingPhase)
			step(a, opsv1alpha1.OpsRunningPhase)
			step(b, opsv1alpha1.OpsCreatingPhase)
			if tc.wantEarlier == opsv1alpha1.OpsAbortedPhase {
				// The replacement must wait for the earlier request to release its slot.
				step(b, opsv1alpha1.OpsCreatingPhase)
				step(a, opsv1alpha1.OpsAbortedPhase)
			}
			step(a, tc.wantEarlier)
			step(b, tc.wantNext)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			if tc.wantNext == opsv1alpha1.OpsFailedPhase {
				g.Expect(b.Status.Conditions[len(b.Status.Conditions)-1].Message).To(ContainSubstring("cannot be taken offline"))
				g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(2)))
			} else {
				g.Expect(cluster.Spec.Shardings[1].Shards).To(Equal(int32(3)))
			}
		})
	}
}

func TestOpsPreemptionMixedScaling(t *testing.T) {
	for _, split := range []bool{false, true} {
		t.Run(fmt.Sprintf("separate-requests-%t", split), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, a := pendingTargetOps(opsv1alpha1.HorizontalScalingType)
			cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "group", Shards: 3, Template: cluster.Spec.ComponentSpecs[0]}}
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			def.Namespace = cluster.Namespace // The fake client keys ComponentDefinition by the namespace supplied by the validator.
			b := pendingQueueOps("replace", opsv1alpha1.HorizontalScalingType, "")
			b.Spec.Force = true
			db := opsv1alpha1.ComponentOps{ComponentName: "db"}
			group := opsv1alpha1.ComponentOps{ComponentName: "group"}
			delta := opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))}
			a.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{
				{ComponentOps: db, ScaleOut: &opsv1alpha1.ScaleOut{ReplicaChanger: delta}},
				{ComponentOps: group, Shards: ptr.To(int32(4))},
			}
			b.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{
				{ComponentOps: db, ScaleIn: &opsv1alpha1.ScaleIn{ReplicaChanger: delta}},
				{ComponentOps: group, Shards: ptr.To(int32(5))},
			}
			// The replica conflict precedes the shard match both within a request and across the queue.
			sharding := a
			if split {
				sharding = pendingQueueOps("shards", opsv1alpha1.HorizontalScalingType, "")
				sharding.Spec.Force = true
				sharding.Spec.HorizontalScalingList = a.Spec.HorizontalScalingList[1:]
				a.Spec.HorizontalScalingList = a.Spec.HorizontalScalingList[:1]
			}
			r := ownerTestReconciler(t, cluster, a, b, def)
			if split {
				g.Expect(r.Create(ctx, sharding)).To(Succeed())
			}
			step := preemptionStep(t, r)
			step(a, opsv1alpha1.OpsCreatingPhase)
			step(a, opsv1alpha1.OpsRunningPhase)
			if split {
				step(sharding, opsv1alpha1.OpsCreatingPhase)
				step(sharding, opsv1alpha1.OpsRunningPhase)
			}
			step(b, opsv1alpha1.OpsCreatingPhase)
			step(sharding, opsv1alpha1.OpsRunningPhase)
			step(b, opsv1alpha1.OpsFailedPhase)
			g.Expect(b.Status.Conditions[len(b.Status.Conditions)-1].Message).To(ContainSubstring("cannot be taken offline"))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(2)))
			g.Expect(cluster.Spec.Shardings[0].Shards).To(Equal(int32(4)))
		})
	}
}

func TestOpsPreemptionSharedHA(t *testing.T) {
	g := NewWithT(t)
	cluster, a := pendingTargetOps(opsv1alpha1.RestartType)
	cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: "aux", ComponentDef: "database", Replicas: 1})
	ha := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha", Namespace: a.Namespace, Annotations: map[string]string{"enable": "true"}}}
	a.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	a.Annotations = map[string]string{constant.DisableHAAnnotationKey: ha.Name}
	b := pendingQueueOps("aux", opsv1alpha1.RestartType, "")
	c := pendingQueueOps("replace", opsv1alpha1.RestartType, "")
	b.Annotations[constant.DisableHAAnnotationKey] = ha.Name
	for _, op := range []*opsv1alpha1.OpsRequest{b, c} {
		op.Spec.Force = true
		op.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "aux"}}
	}
	r := ownerTestReconciler(t, cluster, ha, a, b, c)
	// Only A has dispatched. C supersedes B before B has touched the shared switch.
	for _, op := range []*opsv1alpha1.OpsRequest{a, a, b, c, b, c} {
		reconcileOwnerTest(t, r, op)
	}
	for _, obj := range []client.Object{a, b, ha} {
		g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(obj), obj)).To(Succeed())
	}
	g.Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
	g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
	g.Expect(ha.Annotations["enable"]).To(Equal("false"))
}

func TestFailedQueueHeadOnlyCancelsExplicitDependents(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, independent := ownerTestObjects()
	cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{
		Name: "aux", ComponentDef: "database", Replicas: 1,
	})
	independent.Status.Phase = opsv1alpha1.OpsPendingPhase
	head := independent.DeepCopy()
	head.Name, head.UID = "restart-aux", "restart"
	head.Spec.Type = opsv1alpha1.RestartType
	head.Labels[constant.OpsRequestTypeLabelKey] = string(head.Spec.Type)
	head.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "aux"}}
	// Backup runs outside the Cluster queue. Waiting for it must not hide a failed Restart.
	backup := independent.DeepCopy()
	backup.Name, backup.UID = "backup-db", "backup"
	backup.Spec.Type = opsv1alpha1.BackupType
	backup.Labels[constant.OpsRequestTypeLabelKey] = string(backup.Spec.Type)
	backup.Status.Phase = opsv1alpha1.OpsRunningPhase
	dependent := independent.DeepCopy()
	dependent.Name, dependent.UID = "stop-after-restart", "dependent"
	dependent.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: backup.Name + "," + head.Name}
	last := independent.DeepCopy()
	last.Name, last.UID = "stop-after-stop", "last"
	last.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: dependent.Name}
	r := ownerTestReconciler(t, cluster, head, backup, dependent, last, independent)
	step := func(op *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
		t.Helper()
		reconcileOwnerTest(t, r, op)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
		g.Expect(op.Status.Phase).To(Equal(phase), op.Name)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	}
	step(head, opsv1alpha1.OpsCreatingPhase)
	for _, op := range []*opsv1alpha1.OpsRequest{dependent, last, independent} {
		step(op, opsv1alpha1.OpsPendingPhase)
	}

	// Restart fails validation on its Creating retry after the target disappears.
	cluster.Spec.ComponentSpecs = cluster.Spec.ComponentSpecs[:1]
	g.Expect(r.Update(ctx, cluster)).To(Succeed())
	step(head, opsv1alpha1.OpsFailedPhase)
	for _, op := range []*opsv1alpha1.OpsRequest{independent, dependent, last} {
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
		g.Expect(op.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase), op.Name)
	}

	// Phase changes can wake dependents before the completed holder has left the queue.
	step(dependent, opsv1alpha1.OpsPendingPhase)
	step(head, opsv1alpha1.OpsFailedPhase)

	// On wake-up the next waiter can check dependencies as soon as it acquires the slot.
	advance := func(op *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
		t.Helper()
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(op)}
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))
		step(op, phase)
	}
	checkCancelled := func(op, prerequisite *opsv1alpha1.OpsRequest) {
		t.Helper()
		advance(op, opsv1alpha1.OpsCancelledPhase)
		step(op, opsv1alpha1.OpsCancelledPhase)
		condition := meta.FindStatusCondition(op.Status.Conditions, opsv1alpha1.ConditionTypeCancelled)
		g.Expect(condition).NotTo(BeNil(), op.Name)
		g.Expect(condition.Status).To(Equal(metav1.ConditionTrue))
		g.Expect(condition.Reason).To(Equal(opsv1alpha1.ReasonOpsCancelByController))
		g.Expect(condition.Message).To(ContainSubstring(prerequisite.Name))
		g.Expect(condition.Message).To(ContainSubstring(string(prerequisite.Status.Phase)))
	}
	checkCancelled(dependent, head)
	checkCancelled(last, dependent)
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
	advance(independent, opsv1alpha1.OpsCreatingPhase)
	step(independent, opsv1alpha1.OpsRunningPhase)
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))
}

func TestOpsRequestWakesOnCurrentPrerequisite(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, _ := ownerTestObjects()
	first := pendingQueueOps("first", opsv1alpha1.BackupType, "")
	second := pendingQueueOps("second", opsv1alpha1.BackupType, "")
	first.Status.Phase, second.Status.Phase = opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsRunningPhase
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, first.Name)
	// An old registration may survive an upgrade and a subsequent dependency edit.
	first.Annotations[constant.RelatedOpsAnnotationKey] = stop.Name
	r := ownerTestReconciler(t, cluster, first, second, stop)
	refresh := func(op *opsv1alpha1.OpsRequest) {
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
	}
	reconcileOwnerTest(t, r, stop)
	refresh(stop)
	stop.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = second.Name
	g.Expect(r.Update(ctx, stop)).To(Succeed())
	refresh(second)
	version := second.ResourceVersion
	reconcileOwnerTest(t, r, stop)
	refresh(second)
	g.Expect(second.ResourceVersion).To(Equal(version), "waiting must not write the prerequisite")
	refresh(stop)
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
	version = stop.ResourceVersion
	refresh(first)
	first.Status.Phase = opsv1alpha1.OpsFailedPhase
	g.Expect(r.Status().Update(ctx, first)).To(Succeed())
	reconcileOwnerTest(t, r, first)
	refresh(stop)
	g.Expect(stop.ResourceVersion).To(Equal(version), "completion must not write the former waiter")
	g.Expect(dependentRequests(ctx, r.Client, first)).To(BeEmpty())

	second.Status.Phase = opsv1alpha1.OpsSucceedPhase
	g.Expect(r.Status().Update(ctx, second)).To(Succeed())
	requests := dependentRequests(ctx, r.Client, second)
	g.Expect(requests).To(ConsistOf(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(stop)}))
	_, err := r.Reconcile(ctx, requests[0])
	g.Expect(err).NotTo(HaveOccurred())
	refresh(stop)
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
}

func TestOpsRequestRetriesMissingDependency(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		cluster, ops := ownerTestObjects()
		// OpsManager reads this ConfigMap before dispatch and again on completion.
		ops.Annotations = map[string]string{constant.DisableHAAnnotationKey: "ha"}
		ops.Spec.TimeoutSeconds = ptr.To(int32(10))
		ops.Status.Phase = opsv1alpha1.OpsPendingPhase
		r := ownerTestReconciler(t, cluster, ops)
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
		expectRetry := func(phase opsv1alpha1.OpsPhase) {
			t.Helper()
			result, err := r.Reconcile(ctx, req)
			if !apierrors.IsNotFound(err) {
				t.Errorf("%s lost dependency error: result=%v err=%v", phase, result, err)
			}
			g.Expect(r.Get(ctx, req.NamespacedName, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(phase))
		}

		reconcileOwnerTest(t, r, ops)
		expectRetry(opsv1alpha1.OpsCreatingPhase)
		config := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
			Name: "ha", Namespace: ops.Namespace, Annotations: map[string]string{"enable": "true"},
		}}
		g.Expect(r.Create(ctx, config)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(HaveValue(BeTrue()))

		// Stop has completed, but its dependency disappeared before the final reconcile.
		observeStoppedCluster(t, r, cluster)
		g.Expect(r.Delete(ctx, config)).To(Succeed())
		expectRetry(opsv1alpha1.OpsRunningPhase)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))

		time.Sleep(10 * time.Second)
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, req.NamespacedName, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	})
}

func pendingTargetOps(kind opsv1alpha1.OpsType) (*appsv1.Cluster, *opsv1alpha1.OpsRequest) {
	cluster, ops := ownerTestObjects()
	ops.Name = strings.ToLower(string(kind))
	ops.UID = types.UID(ops.Name)
	ops.Spec.Type = kind
	ops.Labels[constant.OpsRequestTypeLabelKey] = string(kind)
	ops.Status.Phase = opsv1alpha1.OpsPendingPhase
	return cluster, ops
}

func TestOpsRequestRejectsStoppedTargets(t *testing.T) {
	db := opsv1alpha1.ComponentOps{ComponentName: "db"}
	aux := opsv1alpha1.ComponentOps{ComponentName: "aux"}
	for _, kind := range []opsv1alpha1.OpsType{
		opsv1alpha1.RestartType, opsv1alpha1.HorizontalScalingType, opsv1alpha1.VerticalScalingType,
		opsv1alpha1.UpgradeType, opsv1alpha1.RebuildInstanceType, opsv1alpha1.SwitchoverType,
	} {
		t.Run(string(kind), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, ops := pendingTargetOps(kind)
			// The target is stopping while the Cluster still reports Running.
			cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
			cluster.Spec.ComponentSpecs[0].Replicas = 2
			cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: "aux", ComponentDef: "database", Replicas: 1})
			switch kind {
			case opsv1alpha1.RestartType:
				ops.Spec.RestartList = []opsv1alpha1.ComponentOps{aux, db}
			case opsv1alpha1.HorizontalScalingType:
				ops.Spec.Force = true
				ops.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
					ComponentOps: db, ScaleOut: &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))}},
				}}
			case opsv1alpha1.VerticalScalingType:
				ops.Spec.Force, ops.Spec.EnqueueOnForce = true, true
				ops.Spec.VerticalScalingList = []opsv1alpha1.VerticalScaling{{
					ComponentOps: db, ResourceRequirements: corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}},
				}}
			case opsv1alpha1.UpgradeType:
				ops.Spec.PreConditionDeadlineSeconds = ptr.To(int32(60))
				ops.Spec.Upgrade = &opsv1alpha1.Upgrade{Components: []opsv1alpha1.UpgradeComponent{{ComponentOps: db, ServiceVersion: ptr.To("2.0.0")}}}
			case opsv1alpha1.RebuildInstanceType:
				ops.Spec.Force = true
				ops.Spec.RebuildFrom = []opsv1alpha1.RebuildInstance{{ComponentOps: db, Instances: []opsv1alpha1.Instance{{Name: "demo-db-0"}}, InPlace: true}}
			case opsv1alpha1.SwitchoverType:
				ops.Spec.SwitchoverList = []opsv1alpha1.Switchover{{ComponentName: "db", InstanceName: "demo-db-0"}}
			}
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			// The fake client uses the namespace in the horizontal scaling validator's lookup.
			def.Namespace = cluster.Namespace
			r := ownerTestReconciler(t, cluster, ops, def)

			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			condition := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeValidated)
			g.Expect(condition).NotTo(BeNil())
			g.Expect(condition.Reason).To(Equal(opsv1alpha1.ReasonValidateFailed))
			g.Expect(condition.Message).To(ContainSubstring(`"db"`))
			g.Expect(ops.Status.StartTimestamp.IsZero()).To(BeTrue())
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))

			// A later Start must be able to clear the stop intent.
			_, start := pendingTargetOps(opsv1alpha1.StartType)
			g.Expect(r.Create(ctx, start)).To(Succeed())
			reconcileOwnerTest(t, r, start)
			reconcileOwnerTest(t, r, start)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
		})
	}
}

func TestOpsRequestRechecksShardingBeforeDispatch(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, ops := pendingTargetOps(opsv1alpha1.RestartType)
	cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
	cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "shards", Shards: 2, Template: appsv1.ClusterComponentSpec{ComponentDef: "database", Replicas: 1}}}
	ops.Spec.Force = true
	ops.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "shards"}}
	ha := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha", Namespace: cluster.Namespace, Annotations: map[string]string{"enable": "true"}}}
	ops.Annotations = map[string]string{constant.DisableHAAnnotationKey: ha.Name}
	r := ownerTestReconciler(t, cluster, ops, ha)

	// An unrelated stopped component does not block the sharding.
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	cluster.Spec.Shardings[0].Template.Stop = ptr.To(true)
	g.Expect(r.Update(ctx, cluster)).To(Succeed())
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ha), ha)).To(Succeed())
	g.Expect(ha.Annotations["enable"]).To(Equal("true"))
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Spec.Shardings[0].Template.Annotations).NotTo(HaveKey(constant.RestartAnnotationKey))
	g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
}

func TestOpsRequestWaitsForStartBeforeCheckingTarget(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%t", force), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, start := pendingTargetOps(opsv1alpha1.StartType)
			cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
			cluster.Status.Phase = appsv1.StoppedClusterPhase
			cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{Phase: appsv1.StoppedComponentPhase}
			_, restart := pendingTargetOps(opsv1alpha1.RestartType)
			restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
			if force {
				// Bypass the queue, but still wait for the explicit prerequisite.
				restart.Spec.Force = true
				restart.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: start.Name}
			}
			r := ownerTestReconciler(t, cluster, start, restart)
			step := func(op *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
				t.Helper()
				reconcileOwnerTest(t, r, op)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
				g.Expect(op.Status.Phase).To(Equal(phase))
			}
			step(start, opsv1alpha1.OpsCreatingPhase)
			step(restart, opsv1alpha1.OpsPendingPhase)
			step(start, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
			cluster.Status.Phase = appsv1.RunningClusterPhase
			cluster.Status.ObservedGeneration = cluster.Generation
			cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{Phase: appsv1.RunningComponentPhase, UpToDate: true, ObservedGeneration: cluster.Generation}
			g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
			its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace}}
			its.Status.InstanceStatus = []workloads.InstanceStatus{{
				PodName: "demo-db-0", DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
				UpToDate: true, Ready: true, Available: true,
			}}
			g.Expect(r.Create(ctx, its)).To(Succeed())
			step(start, opsv1alpha1.OpsSucceedPhase)
			reconcileOwnerTest(t, r, start)
			for i := 0; i < 3 && restart.Status.Phase != opsv1alpha1.OpsRunningPhase; i++ {
				reconcileOwnerTest(t, r, restart)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(restart), restart)).To(Succeed())
			}
			g.Expect(restart.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		})
	}
}

func TestOpsRequestSwitchoverResolvesStoppedShard(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, ops := pendingTargetOps(opsv1alpha1.SwitchoverType)
	cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "shards", Shards: 2, Template: appsv1.ClusterComponentSpec{
		ComponentDef: "database", Replicas: 2, Stop: ptr.To(true),
	}}}
	ops.Spec.SwitchoverList = []opsv1alpha1.Switchover{
		{ComponentObjectName: "demo-shards-xyz", InstanceName: "demo-shards-xyz-0"},
		{ComponentObjectName: "demo-shards-abc", InstanceName: "demo-shards-abc-0"},
	}
	ops.Spec.TimeoutSeconds = ptr.To(int32(60))
	ha := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha", Namespace: cluster.Namespace, Annotations: map[string]string{"enable": "true"}}}
	ops.Annotations = map[string]string{constant.DisableHAAnnotationKey: ha.Name}
	def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().SetLifecycleAction("Switchover", testapps.NewLifecycleAction("switchover")).GetObject()
	r := ownerTestReconciler(t, cluster, ops, def, ha)

	// Missing Component objects retry in Creating, where timeoutSeconds applies.
	reconcileOwnerTest(t, r, ops)
	_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)})
	g.Expect(err).To(HaveOccurred())
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ha), ha)).To(Succeed())
	g.Expect(ha.Annotations["enable"]).To(Equal("true"))
	// A stopped target takes precedence even if the first object is still missing.
	comp := testapps.NewComponentFactory(cluster.Namespace, "demo-shards-abc", "database").
		AddAppInstanceLabel(cluster.Name).AddAnnotations(constant.KBAppClusterUIDKey, string(cluster.UID)).
		AddAppComponentLabel("shards-abc").AddLabels(constant.KBAppShardingNameLabelKey, "shards").GetObject()
	g.Expect(r.Create(ctx, comp)).To(Succeed())
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
	condition := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeValidated)
	g.Expect(condition).NotTo(BeNil())
	g.Expect(condition.Message).To(ContainSubstring(`"shards"`))
}

func startShardSwitchover(t *testing.T, byName bool) (*OpsRequestReconciler, *opsv1alpha1.OpsRequest, *kbacli.MockClient) {
	t.Helper()
	cluster, ops := pendingTargetOps(opsv1alpha1.SwitchoverType)
	cluster.Spec.ComponentSpecs = nil
	cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "shards", Shards: 2, Template: appsv1.ClusterComponentSpec{
		ComponentDef: "database", Replicas: 2,
	}}}
	def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().
		SetLifecycleAction("Switchover", testapps.NewLifecycleAction("switchover")).GetObject()
	objects := []client.Object{cluster, ops, def}
	for _, name := range []string{"shards-axp", "shards-bqp"} {
		comp := testapps.NewComponentFactory(cluster.Namespace, "demo-"+name, def.Name).
			AddAppInstanceLabel(cluster.Name).AddAppComponentLabel(name).AddAppManagedByLabel().
			AddLabels(constant.KBAppShardingNameLabelKey, "shards").
			AddAnnotations(constant.KBAppClusterUIDKey, string(cluster.UID)).SetReplicas(2).GetObject()
		source := testapps.NewPodFactory(cluster.Namespace, comp.Name+"-0").AddLabelsInMap(comp.Labels).AddRoleLabel(testapps.Leader).GetObject()
		candidate := testapps.NewPodFactory(cluster.Namespace, comp.Name+"-1").AddLabelsInMap(comp.Labels).AddRoleLabel(testapps.Follower).GetObject()
		objects = append(objects, comp, source, candidate)
		target := opsv1alpha1.Switchover{InstanceName: source.Name, CandidateName: candidate.Name}
		if byName {
			target.ComponentName = "shards"
		} else {
			target.ComponentObjectName = comp.Name
		}
		ops.Spec.SwitchoverList = append(ops.Spec.SwitchoverList, target)
	}
	agent := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(agent, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	r := ownerTestReconciler(t, objects...)
	reconcileOwnerTest(t, r, ops)
	reconcileOwnerTest(t, r, ops)
	g := NewWithT(t)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
	return r, ops, agent
}

func switchShardRoles(t *testing.T, r *OpsRequestReconciler, namespace string, target opsv1alpha1.Switchover) {
	t.Helper()
	g := NewWithT(t)
	for name, role := range map[string]string{target.InstanceName: testapps.Follower, target.CandidateName: testapps.Leader} {
		pod := &corev1.Pod{}
		g.Expect(r.Get(t.Context(), client.ObjectKey{Namespace: namespace, Name: name}, pod)).To(Succeed())
		pod.Labels[constant.RoleLabelKey] = role
		g.Expect(r.Update(t.Context(), pod)).To(Succeed())
	}
}

func TestOpsRequestSwitchoverTracksEachShard(t *testing.T) {
	for _, scenario := range []string{"success", "retry first lookup", "retry second lookup", "second fails"} {
		t.Run(scenario, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			r, ops, agent := startShardSwitchover(t, false)
			first, second := ops.Spec.SwitchoverList[0], ops.Spec.SwitchoverList[1]
			var calls []string
			agent.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
				source := req.Parameters["KB_SWITCHOVER_CURRENT_NAME"]
				calls = append(calls, source)
				if scenario == "second fails" && source == second.InstanceName {
					return kbagentproto.ActionResponse{}, errors.New("switch failed")
				}
				return kbagentproto.ActionResponse{}, nil
			}).Times(2)
			check := func(phase opsv1alpha1.OpsPhase, progress string) {
				t.Helper()
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
				g.Expect(ops.Status.Phase).To(Equal(phase))
				g.Expect(ops.Status.Progress).To(Equal(progress))
			}
			if scenario == "retry first lookup" || scenario == "retry second lookup" {
				unavailable := second.ComponentObjectName
				if scenario == "retry first lookup" {
					unavailable = first.ComponentObjectName
				}
				base := r.Client.(client.WithWatch)
				lookupErr := errors.New("component unavailable")
				r.Client = interceptor.NewClient(base, interceptor.Funcs{
					Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*appsv1.Component); ok && key.Name == unavailable {
							return lookupErr
						}
						return cli.Get(ctx, key, obj, opts...)
					},
				})
				_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)})
				g.Expect(err).To(MatchError(lookupErr))
				if scenario == "retry first lookup" {
					g.Expect(calls).To(BeEmpty())
					// Retry before the informer has observed any status write from the failed pass.
					r.Client = withCachedOpsRequest(base, ops)
					reconcileOwnerTest(t, r, ops)
					g.Expect(calls).To(Equal([]string{first.InstanceName, second.InstanceName}))
				} else {
					g.Expect(calls).To(Equal([]string{first.InstanceName}))
				}
				r.Client = base
			} else {
				reconcileOwnerTest(t, r, ops)
				g.Expect(calls).To(Equal([]string{first.InstanceName, second.InstanceName}))
			}
			switchShardRoles(t, r, ops.Namespace, first)
			reconcileOwnerTest(t, r, ops)
			g.Expect(calls).To(Equal([]string{first.InstanceName, second.InstanceName}))
			if scenario == "second fails" {
				check(opsv1alpha1.OpsFailedPhase, "2/2")
				return
			}
			check(opsv1alpha1.OpsRunningPhase, "1/2")
			details := ops.Status.Components["shards"].ProgressDetails
			g.Expect(details).To(HaveLen(2))
			g.Expect(details[0].ObjectKey).To(Equal("Switchover/shards-axp"))
			g.Expect(details[0].Status).To(Equal(opsv1alpha1.SucceedProgressStatus))
			g.Expect(details[1].ObjectKey).To(Equal("Switchover/shards-bqp"))
			g.Expect(details[1].Status).To(Equal(opsv1alpha1.ProcessingProgressStatus))
			cluster := &appsv1.Cluster{}
			key := client.ObjectKey{Namespace: ops.Namespace, Name: ops.Spec.ClusterName}
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))
			switchShardRoles(t, r, ops.Namespace, second)
			reconcileOwnerTest(t, r, ops)
			check(opsv1alpha1.OpsSucceedPhase, "2/2")
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
		})
	}
}

func TestOpsRequestSwitchoverProgressOnError(t *testing.T) {
	for _, completed := range []int{0, 1} {
		t.Run(fmt.Sprintf("shard %d completed", completed), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			r, ops, agent := startShardSwitchover(t, true)
			agent.EXPECT().Action(gomock.Any(), gomock.Any()).Return(kbagentproto.ActionResponse{}, nil).Times(2)
			reconcileOwnerTest(t, r, ops)
			switchShardRoles(t, r, ops.Namespace, ops.Spec.SwitchoverList[completed])
			if completed == 1 {
				// The next pass will stop before reaching this previously completed shard.
				reconcileOwnerTest(t, r, ops)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
				g.Expect(ops.Status.Progress).To(Equal("1/2"))
			}
			source := ops.Spec.SwitchoverList[1-completed].InstanceName
			g.Expect(r.Delete(ctx, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Namespace: ops.Namespace, Name: source}})).To(Succeed())
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			g.Expect(ops.Status.Components["shards"].ProgressDetails[completed].Status).To(Equal(opsv1alpha1.SucceedProgressStatus))
			g.Expect(ops.Status.Progress).To(Equal("1/2"))
		})
	}
}

func TestOpsRequestSwitchoverKeepsPrecheckOrder(t *testing.T) {
	g := NewWithT(t)
	cluster, ops := pendingTargetOps(opsv1alpha1.SwitchoverType)
	cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "shards", Shards: 2, Template: appsv1.ClusterComponentSpec{
		ComponentDef: "database", Replicas: 2,
	}}}
	ops.Spec.SwitchoverList = []opsv1alpha1.Switchover{
		{ComponentName: "shards", InstanceName: "demo-shards-abc-0"},
		{ComponentObjectName: "demo-missing", InstanceName: "demo-missing-0"},
	}
	ha := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha", Namespace: cluster.Namespace, Annotations: map[string]string{"enable": "true"}}}
	ops.Annotations = map[string]string{constant.DisableHAAnnotationKey: ha.Name}
	r := ownerTestReconciler(t, cluster, ops, ha)
	// The missing instance fails the first item before the unresolved second item can retry.
	reconcileOwnerTest(t, r, ops)
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
	condition := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
	g.Expect(condition).NotTo(BeNil())
	g.Expect(condition.Message).To(ContainSubstring("demo-shards-abc-0"))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(ha), ha)).To(Succeed())
	g.Expect(ha.Annotations["enable"]).To(Equal("true"))
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
}

func TestOpsRequestSwitchoverPrechecksBeforeHA(t *testing.T) {
	for _, next := range []string{"force stop", "delete", "retry"} {
		t.Run(next, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, ops := pendingTargetOps(opsv1alpha1.SwitchoverType)
			cluster.Spec.ComponentSpecs[0].Replicas = 2
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().
				SetLifecycleAction("Switchover", testapps.NewLifecycleAction("switchover")).GetObject()
			comp := testapps.NewComponentFactory(cluster.Namespace, "demo-db", def.Name).
				AddAppInstanceLabel(cluster.Name).AddAppComponentLabel("db").AddAppManagedByLabel().
				AddAnnotations(constant.KBAppClusterUIDKey, string(cluster.UID)).GetObject()
			comp.Spec.Replicas = 2
			source := testapps.NewPodFactory(cluster.Namespace, "demo-db-0").AddLabelsInMap(comp.Labels).GetObject()
			candidate := testapps.NewPodFactory(cluster.Namespace, "demo-db-1").AddLabelsInMap(comp.Labels).AddRoleLabel(testapps.Follower).GetObject()
			ops.Spec.SwitchoverList = []opsv1alpha1.Switchover{{ComponentName: "db", InstanceName: source.Name, CandidateName: candidate.Name}}
			ha := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ha", Namespace: cluster.Namespace, Annotations: map[string]string{"enable": "true"}}}
			ops.Annotations = map[string]string{constant.DisableHAAnnotationKey: ha.Name}
			r := ownerTestReconciler(t, cluster, ops, def, comp, source, candidate, ha)
			check := func(phase opsv1alpha1.OpsPhase, enabled string) {
				t.Helper()
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
				g.Expect(ops.Status.Phase).To(Equal(phase))
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ha), ha)).To(Succeed())
				g.Expect(ha.Annotations["enable"]).To(Equal(enabled))
			}

			req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
			expectWaiting := func() {
				t.Helper()
				result, err := r.Reconcile(ctx, req)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				check(opsv1alpha1.OpsCreatingPhase, "true")
			}
			setRole := func(role string) {
				t.Helper()
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(source), source)).To(Succeed())
				source.Labels[constant.RoleLabelKey] = role
				g.Expect(r.Update(ctx, source)).To(Succeed())
			}
			reconcileOwnerTest(t, r, ops)
			expectWaiting()
			setRole(testapps.Leader)

			agent := kbacli.NewMockClient(gomock.NewController(t))
			kbacli.SetMockClient(agent, nil)
			t.Cleanup(kbacli.UnsetMockClient)
			base := r.Client.(client.WithWatch)
			writeErr := errors.New("HA update unavailable")
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				Update: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if _, ok := obj.(*corev1.ConfigMap); ok {
						return writeErr
					}
					return cli.Update(ctx, obj, opts...)
				},
			})
			_, err := r.Reconcile(ctx, req)
			g.Expect(err).To(MatchError(writeErr))
			check(opsv1alpha1.OpsCreatingPhase, "true")
			r.Client = base

			switch next {
			case "delete":
				g.Expect(r.Delete(ctx, ops)).To(Succeed())
				reconcileOwnerTest(t, r, ops)
				g.Expect(apierrors.IsNotFound(r.Get(ctx, req.NamespacedName, ops))).To(BeTrue())
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
				g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
				return
			case "force stop":
				_, forceStop := pendingTargetOps(opsv1alpha1.StopType)
				forceStop.Spec.Force = true
				g.Expect(r.Create(ctx, forceStop)).To(Succeed())
				reconcileOwnerTest(t, r, forceStop)
				reconcileOwnerTest(t, r, forceStop)
				reconcileOwnerTest(t, r, ops)
				check(opsv1alpha1.OpsFailedPhase, "true")
				condition := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeValidated)
				g.Expect(condition).NotTo(BeNil())
				g.Expect(condition.Reason).To(Equal(opsv1alpha1.ReasonValidateFailed))
				reconcileOwnerTest(t, r, ops)
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
				g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ConsistOf(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(forceStop)}))
				return
			}

			// The role can disappear again while the HA write is retried.
			setRole("")
			expectWaiting()
			setRole(testapps.Leader)
			reconcileOwnerTest(t, r, ops)
			check(opsv1alpha1.OpsRunningPhase, "false")
			agent.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
				check(opsv1alpha1.OpsRunningPhase, "false")
				return kbagentproto.ActionResponse{}, nil
			})
			reconcileOwnerTest(t, r, ops)
			check(opsv1alpha1.OpsRunningPhase, "false")
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(candidate), candidate)).To(Succeed())
			candidate.Labels[constant.RoleLabelKey] = testapps.Leader
			g.Expect(r.Update(ctx, candidate)).To(Succeed())
			reconcileOwnerTest(t, r, ops)
			check(opsv1alpha1.OpsSucceedPhase, "true")
		})
	}
}

func TestOpsRequestTimeoutBeforeActionRetry(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		cluster, ops := ownerTestObjects()
		ops.Status.Phase = opsv1alpha1.OpsPendingPhase
		ops.Spec.TimeoutSeconds = ptr.To(int32(10))
		r := ownerTestReconciler(t, cluster, ops)
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, req.NamespacedName, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))

		// The first Stop attempt fails before the Cluster accepts the change.
		base := r.Client.(client.WithWatch)
		writeErr := errors.New("cluster write unavailable")
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
				return writeErr
			},
		})
		_, err := r.Reconcile(ctx, req)
		g.Expect(err).To(MatchError(writeErr))
		r.Client = base
		time.Sleep(10 * time.Second)
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, req.NamespacedName, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
		g.Expect(ops.Status.CompletionTimestamp.IsZero()).To(BeFalse())
		g.Expect(meta.IsStatusConditionTrue(ops.Status.Conditions, opsv1alpha1.ConditionTypeAborted)).To(BeTrue())
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())
		g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	})
}

func TestOpsRequestTimeoutRejectsStaleCreatingAndRetriesDequeue(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		cluster, ops := ownerTestObjects()
		ops.Status.Phase = opsv1alpha1.OpsPendingPhase
		ops.Spec.TimeoutSeconds = ptr.To(int32(10))
		r := ownerTestReconciler(t, cluster, ops)
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
		reconcileOwnerTest(t, r, ops)
		creating := &opsv1alpha1.OpsRequest{}
		g.Expect(r.Get(ctx, req.NamespacedName, creating)).To(Succeed())
		g.Expect(creating.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, req.NamespacedName, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))

		// A stale Creating timeout cannot replace Running or release the grant.
		time.Sleep(10 * time.Second)
		base := r.Client.(client.WithWatch)
		recorder := record.NewFakeRecorder(10)
		r.Recorder = recorder
		r.Client = withCachedOpsRequest(base, creating)
		_, err := r.Reconcile(ctx, req)
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "stale timeout returned %v", err)
		current := &opsv1alpha1.OpsRequest{}
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status).To(Equal(ops.Status))
		g.Expect(recorder.Events).NotTo(Receive())
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))

		// The current request can expire even if releasing the queue needs a retry.
		dequeueErr := errors.New("cluster update unavailable")
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
				return dequeueErr
			},
		})
		reconcileOwnerTest(t, r, ops)
		_, err = r.Reconcile(ctx, req)
		g.Expect(err).To(MatchError(dequeueErr))
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))
		r.Client = base
		reconcileOwnerTest(t, r, current)
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	})
}

func TestOpsRequestRunningDeletionStillWaitsForCompletion(t *testing.T) {
	cluster, ops := ownerTestObjects()
	cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
	cluster.Annotations = map[string]string{constant.OpsRequestAnnotationKey: `[{"name":"stop-demo"}]`}
	ops.Status.Phase = opsv1alpha1.OpsRunningPhase
	r := ownerTestReconciler(t, cluster, ops)
	if err := r.Delete(context.Background(), ops); err != nil {
		t.Fatal(err)
	}
	reconcileOwnerTest(t, r, ops)
	actual := &opsv1alpha1.OpsRequest{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(ops), actual); err != nil {
		t.Fatal(err)
	}
	if len(actual.Finalizers) == 0 || actual.Status.Phase != opsv1alpha1.OpsRunningPhase {
		t.Fatalf("Running deletion stopped waiting: %#v", actual)
	}
	after := &appsv1.Cluster{}
	if err := r.Get(context.Background(), client.ObjectKeyFromObject(cluster), after); err != nil {
		t.Fatal(err)
	}
	if after.Annotations[constant.OpsRequestAnnotationKey] != cluster.Annotations[constant.OpsRequestAnnotationKey] {
		t.Fatal("Running deletion removed its queue entry")
	}
}

func newReconfigureParameter(name string, generation int64) *parametersv1alpha1.ComponentParameter {
	return &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{Name: "demo-" + name, Namespace: "default", Generation: generation},
		Spec:       parametersv1alpha1.ComponentParameterSpec{ClusterName: "demo", ComponentName: name},
		Status:     parametersv1alpha1.ComponentParameterStatus{Phase: parametersv1alpha1.CFinishedPhase, ObservedGeneration: 1},
	}
}

func pendingReconfigure(t *testing.T, first opsv1alpha1.ParameterPair, timeout *int32, parameters ...*parametersv1alpha1.ComponentParameter) (*OpsRequestReconciler, *appsv1.Cluster, *opsv1alpha1.OpsRequest) {
	t.Helper()
	g := NewWithT(t)
	cluster, ops := ownerTestObjects()
	ops.Name = "reconfigure-demo"
	ops.Spec.Type = opsv1alpha1.ReconfiguringType
	ops.Labels[constant.OpsRequestTypeLabelKey] = string(ops.Spec.Type)
	ops.Spec.TimeoutSeconds = timeout
	ops.Status.Phase = opsv1alpha1.OpsPendingPhase
	cluster.Spec.ComponentSpecs = nil
	r := ownerTestReconciler(t)
	g.Expect(parametersv1alpha1.AddToScheme(r.Scheme)).To(Succeed())
	builder := fake.NewClientBuilder().WithScheme(r.Scheme).WithStatusSubresource(cluster, ops, &parametersv1alpha1.ComponentParameter{})
	for i, cp := range parameters {
		builder.WithObjects(cp)
		name := cp.Spec.ComponentName
		cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: name, ComponentDef: "database", Replicas: 1})
		pair := first
		if i > 0 {
			pair = opsv1alpha1.ParameterPair{Key: "general_log", Value: ptr.To("1")}
		}
		ops.Spec.Reconfigures = append(ops.Spec.Reconfigures, opsv1alpha1.Reconfigure{
			ComponentOps: opsv1alpha1.ComponentOps{ComponentName: name},
			Parameters:   []opsv1alpha1.ParameterPair{pair},
		})
	}
	r.Client = builder.WithObjects(cluster, ops).Build()
	return r, cluster, ops
}

func rejectMaxConnections(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter) {
	t.Helper()
	cp.Status.ObservedGeneration = cp.Generation
	cp.Status.Phase = parametersv1alpha1.CMergeFailedPhase
	cp.Status.Message = "max_connections must be positive"
	cp.Status.Validation = &parametersv1alpha1.ParameterValidationStatus{
		ObservedGeneration: cp.Generation,
		Errors: []parametersv1alpha1.ParameterValidationError{{
			Parameter: "max_connections",
			Reason:    parametersv1alpha1.ParameterValidationReasonInvalidValue,
			Message:   "invalid max_connections",
		}},
	}
	NewWithT(t).Expect(cli.Status().Update(t.Context(), cp)).To(Succeed())
}

func TestReconfigureSubmission(t *testing.T) {
	pending := func(t *testing.T, parameters ...*parametersv1alpha1.ComponentParameter) (*OpsRequestReconciler, *appsv1.Cluster, *opsv1alpha1.OpsRequest) {
		t.Helper()
		return pendingReconfigure(t, opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("0")}, nil, parameters...)
	}
	start := func(t *testing.T, parameters ...*parametersv1alpha1.ComponentParameter) (*OpsRequestReconciler, *appsv1.Cluster, *opsv1alpha1.OpsRequest) {
		t.Helper()
		g := NewWithT(t)
		r, cluster, ops := pending(t, parameters...)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
		g.Expect(ops.Status.StartTimestamp.IsZero()).To(BeFalse())
		g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))
		return r, cluster, ops
	}
	t.Run("a stale Creating request cannot submit a rejected change after an unrelated repair", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		db.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"bad_key": ptr.To("1")}}
		db.Status.Phase = parametersv1alpha1.CMergeFailedPhase
		db.Status.Message = "unknown parameter bad_key"
		r, _, ops := start(t, db)
		base := r.Client.(client.WithWatch)
		cached := ops.DeepCopy()
		key := client.ObjectKeyFromObject(ops)
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureBlocked"))

		// The repair is visible before the OpsRequest cache observes Running.
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		db.Spec.Desired = nil
		db.Generation++
		g.Expect(base.Update(ctx, db)).To(Succeed())
		db.Status = parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: db.Generation, Phase: parametersv1alpha1.CFinishedPhase}
		g.Expect(base.Status().Update(ctx, db)).To(Succeed())
		r.Client = withCachedOpsRequest(base, cached)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(BeNil())
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		r.Client = base
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureBlocked"))
		g.Expect(ops.Status.Components["db"].Message).To(Equal("Changes were not submitted because the current configuration has errors: unknown parameter bad_key"))
	})

	t.Run("a stale Running event cannot replace a persisted Failed result after repair", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, cluster, ops := pendingReconfigure(t, opsv1alpha1.ParameterPair{Key: "general_log", Value: ptr.To("1")}, nil, db)
		base := r.Client.(client.WithWatch)
		key := client.ObjectKeyFromObject(ops)
		dbKey := client.ObjectKeyFromObject(db)
		reconcileOwnerTest(t, r, ops)
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		cached := ops.DeepCopy()

		// An unrelated change blocks the submitted parameter.
		g.Expect(base.Get(ctx, dbKey, db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
		db.Spec.Desired.Assignments["max_connections"] = ptr.To("0")
		db.Generation++
		g.Expect(base.Update(ctx, db)).To(Succeed())
		rejectMaxConnections(t, base, db)
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))

		// The parameter repair is visible before the OpsRequest cache observes Failed.
		delete(db.Spec.Desired.Assignments, "max_connections")
		db.Generation++
		g.Expect(base.Update(ctx, db)).To(Succeed())
		db.Status = parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: db.Generation, Phase: parametersv1alpha1.CFinishedPhase}
		g.Expect(base.Status().Update(ctx, db)).To(Succeed())
		r.Client = withCachedOpsRequest(base, cached)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
	})

	t.Run("publishes both submissions when entering Running", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 2)
		r, _, ops := start(t, db, peer)
		base := r.Client.(client.WithWatch)
		var patches []opsv1alpha1.OpsPhase
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if request, ok := obj.(*opsv1alpha1.OpsRequest); ok {
					patches = append(patches, request.Status.Phase)
					if request.Status.Phase == opsv1alpha1.OpsCreatingPhase {
						g.Expect(request.Status.Components).To(BeEmpty())
					}
				}
				return cli.SubResource(subresource).Patch(ctx, obj, patch, opts...)
			},
		})
		result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
		g.Expect(patches).To(BeEmpty())
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
		peer.Status.ObservedGeneration = peer.Generation
		g.Expect(base.Status().Update(ctx, peer)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		g.Expect(patches).To(Equal([]opsv1alpha1.OpsPhase{opsv1alpha1.OpsCreatingPhase, opsv1alpha1.OpsRunningPhase}))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			g.Expect(ops.Status.Components[cp.Spec.ComponentName].Reason).To(Equal("ReconfigureSubmitted"))
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
			g.Expect(cp.Spec.Desired).NotTo(BeNil())
		}
	})

	t.Run("only submitted changes can succeed after a configuration repair", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		blocked := newReconfigureParameter("blocked", 1)
		blocked.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"max_connections": ptr.To("0")}}
		blocked.Status.Phase = parametersv1alpha1.CMergeFailedPhase
		blocked.Status.Message = "invalid max_connections"
		r, _, ops := start(t, db, peer, blocked)
		reconcileOwnerTest(t, r, ops)
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
			cp.Generation++
			if cp == peer {
				cp.Spec.Desired.Assignments["max_connections"] = ptr.To("0")
			}
			g.Expect(r.Update(ctx, cp)).To(Succeed())
		}
		rejectMaxConnections(t, r.Client, peer)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		g.Expect(ops.Status.Components["blocked"].Reason).To(Equal("ReconfigureBlocked"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(blocked), blocked)).To(Succeed())
		g.Expect(blocked.Spec.Desired.Assignments).NotTo(HaveKey("general_log"))
		g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureFailed"))
		g.Expect(ops.Status.Components["peer"].Message).To(Equal("Submitted changes could not be applied because other parameters are invalid: " + peer.Status.Message))

		// Both targets now have the requested value, but only peer received it from this request.
		blocked.Spec.Desired.Assignments["general_log"] = ptr.To("1")
		for _, cp := range []*parametersv1alpha1.ComponentParameter{blocked, peer} {
			delete(cp.Spec.Desired.Assignments, "max_connections")
			cp.Generation++
			g.Expect(r.Update(ctx, cp)).To(Succeed())
			cp.Status = parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: cp.Generation, Phase: parametersv1alpha1.CFinishedPhase}
			g.Expect(r.Status().Update(ctx, cp)).To(Succeed())
		}
		db.Status = parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: db.Generation, Phase: parametersv1alpha1.CFailedAndPausePhase, Message: "reload failed"}
		g.Expect(r.Status().Update(ctx, db)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["blocked"].Reason).To(Equal("ReconfigureBlocked"))
		g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSucceeded"))
		g.Expect(ops.Status.Components["peer"].Message).To(BeEmpty())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureFailed"))
		g.Expect(ops.Status.Components["db"].Message).To(Equal("reload failed"))
	})

	t.Run("an apply failure leaves the submitted value intact", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, _, ops := pending(t, db)
		ops.Spec.Reconfigures[0].Parameters[0].Value = ptr.To("500")
		g.Expect(r.Update(ctx, ops)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("500")))
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		db.Status = parametersv1alpha1.ComponentParameterStatus{
			ObservedGeneration: db.Generation,
			Phase:              parametersv1alpha1.CFailedAndPausePhase,
			ConfigurationItemStatus: []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
				Name:            "mysql-config",
				Phase:           parametersv1alpha1.CFailedAndPausePhase,
				UpdateRevision:  "2",
				ReconcileDetail: &parametersv1alpha1.ReconcileDetail{CurrentRevision: "2", ErrMessage: "reload failed"},
			}},
		}
		g.Expect(r.Status().Update(ctx, db)).To(Succeed())

		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureFailed"))
		g.Expect(ops.Status.Components["db"].Message).To(Equal("Failed to apply configuration changes"))
		failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
		g.Expect(failed).NotTo(BeNil())
		g.Expect(failed.Message).To(Equal(opsv1alpha1.NewFailedCondition(ops, nil).Message))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("500")))
	})

	t.Run("rollback waits for the rejection to be saved", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, _, ops := start(t, db)
		base := r.Client.(client.WithWatch)
		key := client.ObjectKeyFromObject(ops)
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		db.Generation++
		g.Expect(base.Update(ctx, db)).To(Succeed())
		rejectMaxConnections(t, base, db)

		// Change the request after validation, just before the result is persisted.
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				op, ok := obj.(*opsv1alpha1.OpsRequest)
				if ok && op.Status.Phase == opsv1alpha1.OpsRunningPhase && op.Status.Components["db"].Reason == "ReconfigureRejected" {
					g.Expect(cli.Get(ctx, key, ops)).To(Succeed())
					ops.Labels["test"] = "updated"
					g.Expect(cli.Update(ctx, ops)).To(Succeed())
				}
				return cli.SubResource(subresource).Patch(ctx, obj, patch, opts...)
			},
		})
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureSubmitted"))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))

		r.Client = base
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureRejected"))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))

		// Only a subsequent reconciliation may erase the validation failure.
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureRejected"))
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(BeNil())
	})

	t.Run("a stale Running event cannot replace a recorded rejection after rollback", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		r, _, ops := start(t, db, peer)
		base := r.Client.(client.WithWatch)
		key := client.ObjectKeyFromObject(ops)
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		cached := ops.DeepCopy()
		g.Expect(cached.Status.Components["db"].Reason).To(Equal("ReconfigureSubmitted"))
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
			cp.Generation++
			g.Expect(base.Update(ctx, cp)).To(Succeed())
		}
		rejectMaxConnections(t, base, db)
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureRejected"))
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(BeNil())
		db.Generation++
		g.Expect(base.Update(ctx, db)).To(Succeed())
		db.Status = parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: db.Generation, Phase: parametersv1alpha1.CFinishedPhase}
		g.Expect(base.Status().Update(ctx, db)).To(Succeed())

		r.Client = withCachedOpsRequest(base, cached)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(err == nil || apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureRejected"))
		g.Expect(ops.Status.Components["db"].Message).To(ContainSubstring("invalid max_connections"))

		r.Client = base
		peer.Status.ObservedGeneration = peer.Generation
		g.Expect(base.Status().Update(ctx, peer)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
		g.Expect(ops.Status.Components["db"].Message).To(ContainSubstring("invalid max_connections"))
		g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSucceeded"))
		g.Expect(meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)).To(HaveField("Message", opsv1alpha1.NewFailedCondition(ops, nil).Message))
	})

	t.Run("a later edit is preserved after rollback while another target is pending", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		r, _, ops := start(t, db, peer)
		reconcileOwnerTest(t, r, ops)
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
			cp.Generation++
			g.Expect(r.Update(ctx, cp)).To(Succeed())
		}
		rejectMaxConnections(t, r.Client, db)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureRejected"))
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(BeNil())

		db.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"max_connections": ptr.To("500")}}
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			cp.Status = parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: cp.Generation, Phase: parametersv1alpha1.CFinishedPhase}
			g.Expect(r.Status().Update(ctx, cp)).To(Succeed())
		}
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsAbortedPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureAborted"))
		g.Expect(ops.Status.Components["db"].Message).To(Equal("Submitted parameter values were overwritten"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("500")))
	})

	t.Run("a missing ComponentParameter fails preparation without saving partial values", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		r, cluster, ops := pending(t, db, peer)
		g.Expect(r.Delete(ctx, peer)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.LastConfiguration.Components).To(BeEmpty())
		g.Expect(ops.Status.Conditions).To(ContainElement(HaveField("Reason", opsv1alpha1.ReasonValidateFailed)))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(BeNil())
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	})

	t.Run("a target lost after preparation prevents the first write", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		// A pending validation on the first target must not hide the loss of the second.
		db, peer := newReconfigureParameter("db", 2), newReconfigureParameter("peer", 1)
		r, _, ops := start(t, db, peer)
		g.Expect(r.Delete(ctx, peer)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsAbortedPhase)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(BeNil())
	})

	t.Run("losing a target after a partial submission still restores the rejected change", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer, rest := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1), newReconfigureParameter("rest", 1)
		previous := &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": ptr.To("500"), "other": ptr.To("unchanged")},
			Updates: []parametersv1alpha1.ParameterUpdate{
				{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "max_connections"},
				{Type: parametersv1alpha1.ParameterUpdateSet, Key: "max_connections", Value: ptr.To("600")},
			},
		}
		db.Spec.Desired = previous.DeepCopy()
		r, _, ops := start(t, db, peer, rest)
		saved := ops.Status.LastConfiguration.DeepCopy()
		g.Expect(saved.Components["db"].Parameters).To(Equal(&opsv1alpha1.LastParameters{
			Assignments: map[string]*string{"max_connections": ptr.To("500")},
			Updates:     previous.Updates,
		}))
		g.Expect(saved.Components["peer"].Parameters).To(Equal(&opsv1alpha1.LastParameters{}))
		g.Expect(saved.Components["rest"].Parameters).To(Equal(&opsv1alpha1.LastParameters{}))
		base := r.Client.(client.WithWatch)
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				if obj.GetName() == peer.Name {
					return apierrors.NewConflict(schema.GroupResource{}, peer.Name, errors.New("concurrent update"))
				}
				return cli.Patch(ctx, obj, patch, opts...)
			},
		})
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)})
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		r.Client = base
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments["max_connections"]).To(HaveValue(Equal("0")))
		g.Expect(db.Spec.Desired.Updates).To(BeEmpty())
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		rejectMaxConnections(t, base, db)
		g.Expect(r.Delete(ctx, peer)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		reconcileOwnerTest(t, r, ops)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.LastConfiguration).To(Equal(*saved))
		g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureAborted"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired).To(Equal(previous))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(rest), rest)).To(Succeed())
		g.Expect(rest.Spec.Desired).To(BeNil())
	})

	for _, shrink := range []bool{false, true} {
		t.Run(fmt.Sprintf("stop survives a lost status response, scale-in=%t", shrink), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer, rest := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1), newReconfigureParameter("rest", 1)
			r, cluster, ops := pending(t, db, peer, rest)
			base := r.Client.(client.WithWatch)
			removed := "rest"
			var shard *appsv1.Component
			if shrink {
				removed = "group-1"
				cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "group", Shards: 2}}
				g.Expect(r.Update(ctx, cluster)).To(Succeed())
				ops.Spec.Reconfigures = append(ops.Spec.Reconfigures, opsv1alpha1.Reconfigure{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "group"},
					Parameters:   []opsv1alpha1.ParameterPair{{Key: "general_log", Value: ptr.To("1")}},
				})
				g.Expect(r.Update(ctx, ops)).To(Succeed())
				for _, name := range []string{"group-0", "group-1"} {
					shard = &appsv1.Component{ObjectMeta: metav1.ObjectMeta{
						Name: constant.GenerateClusterComponentName(cluster.Name, name), Namespace: cluster.Namespace,
						Labels:     constant.GetClusterLabels(cluster.Name, map[string]string{constant.KBAppShardingNameLabelKey: "group"}),
						Finalizers: []string{constant.DBComponentFinalizerName},
					}}
					g.Expect(r.Create(ctx, shard)).To(Succeed())
					cp := newReconfigureParameter(name, 1)
					g.Expect(r.Create(ctx, cp)).To(Succeed())
					cp.Status = db.Status
					g.Expect(r.Status().Update(ctx, cp)).To(Succeed())
				}
			}
			reconcileOwnerTest(t, r, ops)
			req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
			interrupted := errors.New("interrupted submission")
			lost := errors.New("lost response after publishing the stop decision")
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if obj.GetName() == peer.Name {
						return interrupted
					}
					return cli.Patch(ctx, obj, patch, opts...)
				},
				SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if err := cli.SubResource(subresource).Patch(ctx, obj, patch, opts...); err != nil {
						return err
					}
					if request, ok := obj.(*opsv1alpha1.OpsRequest); ok && request.Status.Components[removed].Reason == "ReconfigureAborted" {
						return lost
					}
					return nil
				},
			})
			_, err := r.Reconcile(ctx, req)
			g.Expect(err).To(MatchError(interrupted))
			g.Expect(base.Get(ctx, req.NamespacedName, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureSubmitted"))
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			cluster.Generation++
			if shrink {
				g.Expect(ops.Status.Components[removed].Reason).To(Equal("ReconfigureSubmitted"))
				cluster.Spec.Shardings[0].Shards--
				g.Expect(base.Delete(ctx, shard)).To(Succeed())
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(shard), shard)).To(Succeed())
				g.Expect(shard.DeletionTimestamp.IsZero()).To(BeFalse())
			} else {
				cluster.Spec.ComponentSpecs = cluster.Spec.ComponentSpecs[:2]
			}
			g.Expect(base.Update(ctx, cluster)).To(Succeed())
			_, err = r.Reconcile(ctx, req)
			g.Expect(err).To(MatchError(lost))
			stored := &opsv1alpha1.OpsRequest{}
			g.Expect(base.Get(ctx, req.NamespacedName, stored)).To(Succeed())
			g.Expect(stored.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			g.Expect(stored.Status.ClusterGeneration).To(Equal(cluster.Generation))
			g.Expect(stored.Status.Components[removed].Reason).To(Equal("ReconfigureAborted"))
			g.Expect(stored.Status.Components["peer"].Reason).To(Equal("ReconfigureAborted"))
			g.Expect(stored.Status.Components["peer"].Message).To(ContainSubstring(removed))
			if !shrink {
				cluster.Spec.ComponentSpecs = append(cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: removed})
				cluster.Generation++
				g.Expect(base.Update(ctx, cluster)).To(Succeed())
				r.Client = withCachedOpsRequest(base, ops)
				_, err = r.Reconcile(ctx, req)
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
				g.Expect(peer.Spec.Desired).To(BeNil())
				g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
			}
			r.Client = base
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments["max_connections"]).To(HaveValue(Equal("0")))
			rejectMaxConnections(t, base, db)
			reconcileOwnerTest(t, r, ops)
			reconcileOwnerTest(t, r, ops)
			g.Expect(base.Get(ctx, req.NamespacedName, stored)).To(Succeed())
			g.Expect(stored.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer, rest} {
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
				g.Expect(cp.Spec.Desired).To(BeNil(), "component %s", cp.Name)
			}
		})
	}

	for _, next := range []string{"wait", "external reset", "delete", "progress conflict"} {
		t.Run("partial submission then "+next, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, cluster, ops := start(t, db, peer)
			base := r.Client.(client.WithWatch)
			key := client.ObjectKeyFromObject(ops)
			writes := map[string]int{}
			r.Client = interceptor.NewClient(base, interceptor.Funcs{Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, p client.Patch, opts ...client.PatchOption) error {
				writes[obj.GetName()]++
				if obj.GetName() == peer.Name && writes[peer.Name] == 1 {
					if next == "progress conflict" {
						g.Expect(cli.Get(ctx, key, ops)).To(Succeed())
						ops.Labels["owner"] = "db"
						g.Expect(cli.Update(ctx, ops)).To(Succeed())
					}
					return apierrors.NewConflict(schema.GroupResource{}, peer.Name, errors.New("peer conflict"))
				}
				return cli.Patch(ctx, obj, p, opts...)
			}})
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
			g.Expect(base.Get(ctx, key, ops)).To(Succeed())
			if next == "progress conflict" {
				// Recover the submission from ComponentParameter on the next pass.
				g.Expect(ops.Status.Components).NotTo(HaveKey("db"))
			} else {
				g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureSubmitted"))
			}
			g.Expect(ops.Status.Components).NotTo(HaveKey("peer"))
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
			if next == "delete" {
				g.Expect(base.Delete(ctx, ops)).To(Succeed())
				reconcileOwnerTest(t, r, ops)
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
				g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
				g.Expect(peer.Spec.Desired).To(BeNil())
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
				g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
				return
			}
			db.Generation++
			if next == "external reset" {
				// Another writer restored the original settings before the batch was retried.
				db.Spec.Desired = nil
				db.Generation++
			}
			g.Expect(base.Update(ctx, db)).To(Succeed())
			if next == "external reset" {
				db.Status.ObservedGeneration = db.Generation
				g.Expect(base.Status().Update(ctx, db)).To(Succeed())
			} else {
				// The batch resumes when Parameters observes the peer's current settings.
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
				peer.Generation++
				g.Expect(base.Update(ctx, peer)).To(Succeed())
				rejectMaxConnections(t, base, db)
				result, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
				g.Expect(base.Get(ctx, key, ops)).To(Succeed())
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
				g.Expect(writes[peer.Name]).To(Equal(1))
				peer.Status.ObservedGeneration = peer.Generation
				g.Expect(base.Status().Update(ctx, peer)).To(Succeed())
			}
			reconcileOwnerTest(t, r, ops)
			g.Expect(base.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSubmitted"))
			g.Expect(writes[peer.Name]).To(Equal(2))
			g.Expect(writes[db.Name]).To(Equal(1))
			r.Client = base
			reconcileOwnerTest(t, r, ops)
			if next == "wait" || next == "progress conflict" {
				reconcileOwnerTest(t, r, ops)
			}
			g.Expect(base.Get(ctx, key, ops)).To(Succeed())
			if next == "external reset" {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureAborted"))
				g.Expect(ops.Status.Components["db"].Message).To(Equal("Submitted parameter values were overwritten"))
			} else {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
				g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureRejected"))
			}
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired).To(BeNil())
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
		})
	}

}

func withCachedOpsRequest(base client.WithWatch, cached *opsv1alpha1.OpsRequest) client.Client {
	return interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if request, ok := obj.(*opsv1alpha1.OpsRequest); ok && key == client.ObjectKeyFromObject(cached) {
				cached.DeepCopyInto(request)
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
		cluster, ops := ownerTestObjects()
		ops.Name = "restart-demo"
		ops.Spec.Type = opsv1alpha1.RestartType
		ops.Labels[constant.OpsRequestTypeLabelKey] = string(ops.Spec.Type)
		ops.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
		ops.Status.Phase = opsv1alpha1.OpsPendingPhase
		r := ownerTestReconciler(t)
		base := fake.NewClientBuilder().WithScheme(r.Scheme).WithStatusSubresource(cluster, ops).WithObjects(cluster, ops).Build()
		r.Client = base
		recorder := record.NewFakeRecorder(20)
		r.Recorder = recorder
		req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
		pending := &opsv1alpha1.OpsRequest{}
		g.Expect(base.Get(ctx, req.NamespacedName, pending)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, req.NamespacedName, ops)).To(Succeed())
		g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
		g.Expect(ops.Status.StartTimestamp.IsZero()).To(BeFalse())
		started := ops.Status.StartTimestamp
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(r.parseRunningOpsRequests(ctx, cluster)).To(ContainElement(req))
		g.Expect(recorder.Events).To(Receive(ContainSubstring(opsv1alpha1.ReasonValidateOpsRequestPassed)))
		g.Expect(recorder.Events).To(Receive(ContainSubstring(opsv1alpha1.ReasonRestartStarted)))

		// The Cluster watch wakes the request before the OpsRequest cache observes Creating.
		time.Sleep(time.Second)
		r.Client = withCachedOpsRequest(base, pending)
		_, err := r.Reconcile(ctx, req)
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "stale Pending returned %v", err)
		g.Expect(recorder.Events).NotTo(Receive())
		current := &opsv1alpha1.OpsRequest{}
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status).To(Equal(ops.Status))

		// Lose the Running write after the restart has reached the Cluster.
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
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Spec).To(Equal(target.Spec))
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		g.Expect(current.Status.StartTimestamp).To(Equal(started))

		cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{Phase: appsv1.RunningComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true}
		g.Expect(base.Status().Update(ctx, cluster)).To(Succeed())
		its := &workloads.InstanceSet{
			ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace, Generation: 2},
			Spec:       workloads.InstanceSetSpec{Replicas: ptr.To(int32(1))},
			Status: workloads.InstanceSetStatus{ObservedGeneration: 2, InstanceStatus: []workloads.InstanceStatus{{
				PodName: "demo-db-0", DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
				UpToDate: true, Ready: true, Available: true,
			}}},
		}
		g.Expect(base.Create(ctx, its)).To(Succeed())
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, req.NamespacedName, current)).To(Succeed())
		g.Expect(current.Status.Phase).To(Equal(opsv1alpha1.OpsSucceedPhase))
		reconcileOwnerTest(t, r, ops)
		g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	})
}

func TestHorizontalScalingReplacedTarget(t *testing.T) {
	for _, stage := range []string{"running", "cancelling", "retry-cancel"} {
		t.Run(stage, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, scale := pendingTargetOps(opsv1alpha1.HorizontalScalingType)
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			def.Namespace = cluster.Namespace
			scale.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
				ScaleOut:     &opsv1alpha1.ScaleOut{ReplicaChanger: opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))}},
			}}
			dependent := queueTestExpose()
			dependent.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = scale.Name
			r := ownerTestReconciler(t, cluster, def, scale, dependent)
			step := preemptionStep(t, r)
			step(scale, opsv1alpha1.OpsCreatingPhase)
			step(scale, opsv1alpha1.OpsRunningPhase)
			step(scale, opsv1alpha1.OpsRunningPhase)
			step(dependent, opsv1alpha1.OpsPendingPhase)
			key := client.ObjectKeyFromObject(cluster)
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(2)))
			replacement := int32(1)
			if stage != "running" {
				scale.Spec.Cancel = true
				g.Expect(r.Update(ctx, scale)).To(Succeed())
				if stage == "retry-cancel" {
					// The rollback reaches the Cluster but its phase update conflicts.
					base := r.Client.(client.WithWatch)
					r.Client = interceptor.NewClient(base, interceptor.Funcs{
						SubResourcePatch: func(ctx context.Context, cli client.Client, sub string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
							if obj.(*opsv1alpha1.OpsRequest).Status.Phase == opsv1alpha1.OpsCancellingPhase {
								return apierrors.NewConflict(opsv1alpha1.GroupVersion.WithResource("opsrequests").GroupResource(), scale.Name, errors.New("conflict"))
							}
							return cli.SubResource(sub).Patch(ctx, obj, patch, opts...)
						},
					})
					_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(scale)})
					g.Expect(apierrors.IsConflict(err)).To(BeTrue())
					r.Client = base
				} else {
					step(scale, opsv1alpha1.OpsCancellingPhase)
				}
				g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
				g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(1)))
				replacement = 3
			}

			// Only the replacement configuration has converged.
			cluster.Spec.ComponentSpecs[0].Replicas = replacement
			g.Expect(r.Update(ctx, cluster)).To(Succeed())
			cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{
				Phase: appsv1.RunningComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true,
			}
			g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
			its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace}}
			its.Spec.Replicas = &replacement
			for i := range replacement {
				its.Status.InstanceStatus = append(its.Status.InstanceStatus, workloads.InstanceStatus{
					PodName: fmt.Sprintf("demo-db-%d", i), TemplateName: ptr.To(""),
					DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
					Ready: true, Available: true, UpToDate: true,
				})
			}
			g.Expect(r.Create(ctx, its)).To(Succeed())
			before := scale.Status.DeepCopy()
			if stage == "retry-cancel" {
				step(scale, opsv1alpha1.OpsCancellingPhase)
				g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
				g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(replacement))
			}
			step(scale, opsv1alpha1.OpsAbortedPhase)
			g.Expect(scale.Status.Progress).To(Equal(before.Progress))
			g.Expect(scale.Status.Components).To(Equal(before.Components))
			step(scale, opsv1alpha1.OpsAbortedPhase)
			step(dependent, opsv1alpha1.OpsCancelledPhase)
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(replacement))
			g.Expect(cluster.Spec.Services).To(BeEmpty())
		})
	}
}

func TestHorizontalScalingAfterValidationAnnotationRemoved(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancel), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, ops := pendingTargetOps(opsv1alpha1.HorizontalScalingType)
			def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
			def.Namespace = cluster.Namespace
			ops.Annotations = map[string]string{constant.IgnoreHscaleValidateAnnoKey: "true"}
			ops.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
				ScaleOut: &opsv1alpha1.ScaleOut{
					ReplicaChanger:           opsv1alpha1.ReplicaChanger{ReplicaChanges: ptr.To(int32(1))},
					OfflineInstancesToOnline: []string{"demo-db-1"},
				},
			}}
			its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace}}
			its.Status.InstanceStatus = []workloads.InstanceStatus{{
				PodName: "demo-db-0", TemplateName: ptr.To(""), DesiredState: workloads.InstanceDesiredStateActive,
				CurrentState: workloads.InstanceCurrentStatePresent, Ready: true, Available: true, UpToDate: true,
			}}
			r := ownerTestReconciler(t, cluster, def, ops, its)
			step := preemptionStep(t, r)
			step(ops, opsv1alpha1.OpsCreatingPhase)
			step(ops, opsv1alpha1.OpsRunningPhase)
			key := client.ObjectKeyFromObject(cluster)
			g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(2)))

			// No named instance was offline. Only the explicit replica change was applied.
			delete(ops.Annotations, constant.IgnoreHscaleValidateAnnoKey)
			ops.Spec.Cancel = cancel
			g.Expect(r.Update(ctx, ops)).To(Succeed())
			want := opsv1alpha1.OpsSucceedPhase
			if cancel {
				step(ops, opsv1alpha1.OpsCancellingPhase)
				g.Expect(r.Get(ctx, key, cluster)).To(Succeed())
				g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(1)))
				want = opsv1alpha1.OpsCancelledPhase
			} else {
				second := its.Status.InstanceStatus[0]
				second.PodName = "demo-db-1"
				its.Status.InstanceStatus = append(its.Status.InstanceStatus, second)
			}
			its.Spec.Replicas = ptr.To(cluster.Spec.ComponentSpecs[0].Replicas)
			g.Expect(r.Update(ctx, its)).To(Succeed())
			cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{
				Phase: appsv1.RunningComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true,
			}
			g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
			step(ops, want)
		})
	}
}

func TestHorizontalScalingPreparesConfigurationBeforeCreating(t *testing.T) {
	for _, cancel := range []bool{false, true} {
		t.Run(fmt.Sprintf("cancel=%t", cancel), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, ops := ownerTestObjects()
			cluster.Spec.ComponentSpecs[0].Replicas = 2
			cluster.Spec.ComponentSpecs[0].Instances = []appsv1.InstanceTemplate{{Name: "blue", Replicas: ptr.To(int32(1))}}
			compDef := &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "database", Namespace: cluster.Namespace}}
			ops.Name = "scale-demo"
			ops.Spec.Type = opsv1alpha1.HorizontalScalingType
			ops.Labels[constant.OpsRequestTypeLabelKey] = string(ops.Spec.Type)
			ops.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
				ScaleIn:      &opsv1alpha1.ScaleIn{OnlineInstancesToOffline: []string{"demo-db-blue-0"}},
			}}
			ops.Status.Phase = opsv1alpha1.OpsPendingPhase
			its := &workloads.InstanceSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace, Labels: constant.GetCompLabels(cluster.Name, "db")},
				Status: workloads.InstanceSetStatus{InstanceStatus: []workloads.InstanceStatus{
					{PodName: "demo-db-0", DesiredState: workloads.InstanceDesiredStateActive, TemplateName: ptr.To("")},
				}},
			}
			r := ownerTestReconciler(t)
			base := fake.NewClientBuilder().WithScheme(r.Scheme).WithStatusSubresource(cluster, ops, its).WithObjects(cluster, ops, its, compDef).Build()
			r.Client = base
			req := reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)}
			_, err := r.Reconcile(ctx, req)
			g.Expect(ctrlutil.IsTargetError(err, ctrlutil.ErrorTypeNeedWaiting)).To(BeTrue(), "got %v", err)
			g.Expect(base.Get(ctx, req.NamespacedName, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
			g.Expect(ops.Status.LastConfiguration.Components).To(BeEmpty())
			its.Status.InstanceStatus = append(its.Status.InstanceStatus, workloads.InstanceStatus{
				PodName: "demo-db-blue-0", DesiredState: workloads.InstanceDesiredStateActive, TemplateName: ptr.To("blue"),
			})
			g.Expect(base.Status().Update(ctx, its)).To(Succeed())
			g.Expect(r.parseRunningOpsRequestsForInstanceSet(ctx, its)).To(ContainElement(req))
			if cancel {
				// A cancellation arrives while the controller is preparing the allocation.
				r.Client = interceptor.NewClient(base, interceptor.Funcs{
					Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*workloads.InstanceSet); ok {
							ops.Spec.Cancel = true
							g.Expect(cli.Update(ctx, ops)).To(Succeed())
						}
						return cli.Get(ctx, key, obj, opts...)
					},
				})
				_, err = r.Reconcile(ctx, req)
				g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
				g.Expect(base.Get(ctx, req.NamespacedName, ops)).To(Succeed())
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
				g.Expect(ops.Status.LastConfiguration.Components).To(BeEmpty())
				r.Client = base
				g.Expect(r.parseRunningOpsRequestsForInstanceSet(ctx, its)).To(ContainElement(req))
			}
			reconcileOwnerTest(t, r, ops)
			g.Expect(base.Get(ctx, req.NamespacedName, ops)).To(Succeed())
			g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Replicas).To(Equal(int32(2)))
			if cancel {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCancelledPhase))
				reconcileOwnerTest(t, r, ops)
				g.Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
				g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
				return
			}
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
			last := ops.Status.LastConfiguration.Components["db"]
			g.Expect(last.Replicas).To(HaveValue(Equal(int32(2))))
			g.Expect(last.Instances).To(Equal([]opsv1alpha1.LastInstanceConfiguration{{Name: "demo-db-blue-0", TemplateName: "blue"}}))
		})
	}
}

func TestVolumeExpansionControllerWakesAndRetriesCurrentProgress(t *testing.T) {
	synctest.Test(t, testVolumeExpansionControllerWakesAndRetriesCurrentProgress)
}

func testVolumeExpansionControllerWakesAndRetriesCurrentProgress(t *testing.T) {
	ctx := context.Background()
	cluster, ops := ownerTestObjects()
	cluster.Spec.ComponentSpecs[0].VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{{Name: "data", Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")}}}}}
	cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{ObservedGeneration: cluster.Generation, UpToDate: true, Phase: appsv1.FailedComponentPhase}
	ops.Spec.Type = opsv1alpha1.VolumeExpansionType
	ops.Spec.TimeoutSeconds = ptr.To(int32(60))
	ops.Labels[constant.OpsRequestTypeLabelKey] = string(ops.Spec.Type)
	ops.Spec.VolumeExpansionList = []opsv1alpha1.VolumeExpansion{{ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"}, VolumeClaimTemplates: []opsv1alpha1.OpsRequestVolumeClaimTemplate{{Name: "data", Storage: resource.MustParse("5Gi")}}}}
	ops.Status.Phase = opsv1alpha1.OpsRunningPhase
	ops.Status.StartTimestamp = metav1.Now()
	opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{{Name: ops.Name, Type: ops.Spec.Type}})
	its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: "default", Generation: 4, Labels: constant.GetCompLabels("demo", "db")}, Spec: workloads.InstanceSetSpec{Replicas: ptr.To(int32(1)), VolumeClaimTemplates: []corev1.PersistentVolumeClaim{{ObjectMeta: metav1.ObjectMeta{Name: "data"}, Spec: *cluster.Spec.ComponentSpecs[0].VolumeClaimTemplates[0].Spec.DeepCopy()}}}, Status: workloads.InstanceSetStatus{ObservedGeneration: 4, InstanceStatus: []workloads.InstanceStatus{{PodName: "owner-selected", TemplateName: ptr.To(""), DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent}}}}
	its.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("2Gi")
	r := ownerTestReconciler(t)
	base := fake.NewClientBuilder().WithScheme(r.Scheme).WithStatusSubresource(cluster, ops, its).WithObjects(cluster, ops, its).Build()
	failProgressPatch := false
	r.Client = interceptor.NewClient(base, interceptor.Funcs{
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			switch obj.(type) {
			case *corev1.Pod, *corev1.PersistentVolumeClaim, *corev1.PersistentVolume, *corev1.Service, *corev1.ConfigMap, *batchv1.Job:
				return fmt.Errorf("forbidden observation %T", obj)
			}
			return cli.Get(ctx, key, obj, opts...)
		},
		List: func(ctx context.Context, cli client.WithWatch, obj client.ObjectList, opts ...client.ListOption) error {
			switch obj.(type) {
			case *corev1.PodList, *corev1.PersistentVolumeClaimList, *corev1.PersistentVolumeList, *corev1.ServiceList, *corev1.ConfigMapList, *batchv1.JobList:
				return fmt.Errorf("forbidden observation %T", obj)
			}
			return cli.List(ctx, obj, opts...)
		},
		SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if failProgressPatch && name == "status" {
				failProgressPatch = false
				return fmt.Errorf("injected progress patch failure")
			}
			return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
		},
	})
	wantRequest := []reconcile.Request{{NamespacedName: client.ObjectKeyFromObject(ops)}}
	if !reflect.DeepEqual(r.parseRunningOpsRequests(ctx, cluster), wantRequest) || !reflect.DeepEqual(r.parseRunningOpsRequestsForInstanceSet(ctx, its), wantRequest) {
		t.Fatal("Cluster/ITS event failed to wake running VolumeExpansion")
	}
	g := NewWithT(t)
	cached := &opsv1alpha1.OpsRequest{}
	g.Expect(base.Get(ctx, wantRequest[0].NamespacedName, cached)).To(Succeed())
	result, err := r.Reconcile(ctx, wantRequest[0])
	if err != nil || result.RequeueAfter != time.Minute {
		t.Fatalf("waiting result=%#v error=%v", result, err)
	}
	if err := r.Get(ctx, client.ObjectKeyFromObject(ops), ops); err != nil {
		t.Fatal(err)
	}
	if ops.Status.Phase != opsv1alpha1.OpsRunningPhase || ops.Status.Progress != "0/1" {
		t.Fatalf("premature result: %#v", ops.Status)
	}
	waiting := ops.DeepCopy()
	its.Spec.VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("5Gi")
	if err := r.Update(ctx, its); err != nil {
		t.Fatal(err)
	}
	its.Status.ObservedGeneration = its.Generation
	its.Status.InstanceStatus = []workloads.InstanceStatus{{PodName: "owner-selected", TemplateName: ptr.To(""), DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent, UpToDate: true}}
	if err := r.Status().Update(ctx, its); err != nil {
		t.Fatal(err)
	}
	failProgressPatch = true
	// A failed progress write must not persist terminal success; the controller retry reloads status.
	_, _ = r.Reconcile(ctx, wantRequest[0])
	if err := r.Get(ctx, client.ObjectKeyFromObject(ops), ops); err != nil {
		t.Fatal(err)
	}
	if ops.Status.Phase != opsv1alpha1.OpsRunningPhase || ops.Status.Progress != "0/1" {
		t.Fatalf("failed patch persisted premature result: %#v", ops.Status)
	}
	reconcileOwnerTest(t, r, ops)
	if err := r.Get(ctx, client.ObjectKeyFromObject(ops), ops); err != nil {
		t.Fatal(err)
	}
	if ops.Status.Phase != opsv1alpha1.OpsSucceedPhase || ops.Status.Progress != "1/1" {
		t.Fatalf("retry failed to persist complete result: %#v", ops.Status)
	}
	details := ops.Status.Components["db"].ProgressDetails
	if len(details) != 1 || details[0].ObjectKey != "Pod/owner-selected" || details[0].Status != opsv1alpha1.SucceedProgressStatus || details[0].EndTime.IsZero() {
		t.Fatalf("incomplete persisted progress: %#v", details)
	}

	// The InstanceSet changes before the OpsRequest cache observes completion.
	its.Status.InstanceStatus[0].UpToDate = false
	g.Expect(base.Status().Update(ctx, its)).To(Succeed())
	r.Client = withCachedOpsRequest(base, cached)
	_, err = r.Reconcile(ctx, wantRequest[0])
	current := &opsv1alpha1.OpsRequest{}
	g.Expect(base.Get(ctx, wantRequest[0].NamespacedName, current)).To(Succeed())
	g.Expect(current.Status).To(Equal(ops.Status))
	g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "stale progress returned %v", err)

	// The original deadline can fire before the cache sees the successful expansion.
	its.Status.InstanceStatus[0].UpToDate = true
	g.Expect(base.Status().Update(ctx, its)).To(Succeed())
	time.Sleep(result.RequeueAfter)
	r.Client = withCachedOpsRequest(base, waiting)
	_, err = r.Reconcile(ctx, wantRequest[0])
	g.Expect(base.Get(ctx, wantRequest[0].NamespacedName, current)).To(Succeed())
	g.Expect(current.Status).To(Equal(ops.Status))
	g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "stale timeout returned %v", err)
	r.Client = base
	reconcileOwnerTest(t, r, ops)
	g.Expect(base.Get(ctx, wantRequest[0].NamespacedName, current)).To(Succeed())
	g.Expect(current.Status).To(Equal(ops.Status))
}

func pendingQueueOps(name string, kind opsv1alpha1.OpsType, deps string) *opsv1alpha1.OpsRequest {
	_, op := ownerTestObjects()
	op.Name, op.UID = name, types.UID(name)
	op.Spec.Type = kind
	op.Labels[constant.OpsRequestTypeLabelKey] = string(kind)
	op.Status.Phase = opsv1alpha1.OpsPendingPhase
	op.Annotations = map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: deps}
	if kind == opsv1alpha1.BackupType {
		op.Spec.Backup = &opsv1alpha1.Backup{}
	}
	return op
}

func TestOpsQueueThroughBackup(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	a := pendingQueueOps("a", opsv1alpha1.StopType, "")
	b := pendingQueueOps("b", opsv1alpha1.StopType, "backup")
	x := pendingQueueOps("backup", opsv1alpha1.BackupType, "c")
	c := pendingQueueOps("c", opsv1alpha1.StopType, "a")
	d := pendingQueueOps("d", opsv1alpha1.StopType, "")
	r := ownerTestReconciler(t, cluster, a, b, x, c, d)
	read := func(op *opsv1alpha1.OpsRequest) opsv1alpha1.OpsPhase {
		g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(op), op)).To(Succeed())
		return op.Status.Phase
	}
	for _, op := range []*opsv1alpha1.OpsRequest{a, x, b, c, d} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(read(a)).To(Equal(opsv1alpha1.OpsCreatingPhase))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(queue).To(HaveLen(4))
	g.Expect([]string{queue[0].Name, queue[1].Name, queue[2].Name, queue[3].Name}).To(Equal([]string{"a", "b", "c", "d"}))
	// Deleting A before dispatch leaves C to handle the missing prerequisite.
	g.Expect(r.Delete(t.Context(), a)).To(Succeed())
	reconcileOwnerTest(t, r, a)
	reconcileOwnerTest(t, r, b)
	g.Expect(read(b)).To(Equal(opsv1alpha1.OpsPendingPhase))
	reconcileOwnerTest(t, r, c)
	g.Expect(read(c)).To(Equal(opsv1alpha1.OpsFailedPhase))
	reconcileOwnerTest(t, r, d)
	g.Expect(read(d)).To(Equal(opsv1alpha1.OpsPendingPhase))
	reconcileOwnerTest(t, r, x)
	reconcileOwnerTest(t, r, c)
	reconcileOwnerTest(t, r, b)
	g.Expect(read(x)).To(Equal(opsv1alpha1.OpsCancelledPhase))
	g.Expect(read(b)).To(Equal(opsv1alpha1.OpsCancelledPhase))
	reconcileOwnerTest(t, r, b)
	reconcileOwnerTest(t, r, d)
	g.Expect(read(d)).To(Equal(opsv1alpha1.OpsCreatingPhase))
}

func TestOpsQueueReturnsOnlyOwnSlot(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	b := pendingQueueOps("b", opsv1alpha1.StopType, "")
	b.Spec.PreConditionDeadlineSeconds = ptr.To(int32(60))
	x := pendingQueueOps("x", opsv1alpha1.BackupType, "c")
	c := pendingQueueOps("c", opsv1alpha1.StopType, "")
	r := ownerTestReconciler(t, cluster, b, x, c)
	readQueue := func() []opsv1alpha1.OpsRecorder {
		g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		q, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
		g.Expect(err).NotTo(HaveOccurred())
		return q
	}
	// B was admitted while waiting for its cluster phase. Its dependency is
	// added before dispatch, so only B may return its existing grant.
	reconcileOwnerTest(t, r, b)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(b), b)).To(Succeed())
	g.Expect(b.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
	b.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = x.Name
	g.Expect(r.Update(t.Context(), b)).To(Succeed())
	g.Expect(readQueue()[0].InQueue).To(BeFalse())
	reconcileOwnerTest(t, r, c)
	g.Expect(readQueue()).To(Equal([]opsv1alpha1.OpsRecorder{
		{Name: "b", Type: b.Spec.Type, InQueue: false},
		{Name: "c", Type: c.Spec.Type, InQueue: true},
	}))

	// An interrupted handoff must not make C executable. Retry from persisted state.
	base := r.Client.(client.WithWatch)
	r.Client = interceptor.NewClient(base, interceptor.Funcs{Update: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
		if _, ok := obj.(*appsv1.Cluster); ok {
			return apierrors.NewConflict(appsv1.GroupVersion.WithResource("clusters").GroupResource(), cluster.Name, errors.New("retry"))
		}
		return cli.Update(ctx, obj, opts...)
	}})
	_, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(b)})
	g.Expect(apierrors.IsConflict(err)).To(BeTrue())
	r.Client = base
	reconcileOwnerTest(t, r, c)
	g.Expect(readQueue()[0].InQueue).To(BeFalse())
	reconcileOwnerTest(t, r, b)
	q := readQueue()
	g.Expect(q[0].InQueue && q[1].InQueue).To(BeTrue())
	reconcileOwnerTest(t, r, c)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(c), c)).To(Succeed())
	g.Expect(c.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	g.Expect(readQueue()[1].InQueue).To(BeFalse())
}

func TestOpsQueueCycleIsolation(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	a := pendingQueueOps("a", opsv1alpha1.RestartType, "x")
	a.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	x := pendingQueueOps("x", opsv1alpha1.BackupType, "a")
	waiter := pendingQueueOps("waiter", opsv1alpha1.StopType, "a")
	free := pendingQueueOps("free", opsv1alpha1.StopType, "")
	r := ownerTestReconciler(t, cluster, a, x, waiter, free)
	events := r.Recorder.(*record.FakeRecorder).Events
	for _, op := range []*opsv1alpha1.OpsRequest{a, x, waiter} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(events).To(Receive(ContainSubstring("Warning CircularDependency Circular dependency detected: a -> x -> a")))
	g.Expect(events).To(Receive(ContainSubstring("Warning CircularDependency Circular dependency detected: x -> a -> x")))
	g.Expect(events).NotTo(Receive())
	reconcileOwnerTest(t, r, free)
	reconcileOwnerTest(t, r, free)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(free), free)).To(Succeed())
	g.Expect(free.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
	for _, op := range []*opsv1alpha1.OpsRequest{a, x, waiter} {
		g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(op), op)).To(Succeed())
		g.Expect(op.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase), op.Name)
	}
}

func TestOpsQueueBreakCycleThroughNonQueuedRequest(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	a := pendingQueueOps("a", opsv1alpha1.StopType, "middle")
	middle := pendingQueueOps("middle", opsv1alpha1.BackupType, "source")
	source := pendingQueueOps("source", opsv1alpha1.BackupType, "a")
	other := pendingQueueOps("other", opsv1alpha1.StopType, "source")
	other.Namespace = "other"
	r := ownerTestReconciler(t, cluster, a, middle, source, other)
	for _, op := range []*opsv1alpha1.OpsRequest{a, middle, source} {
		reconcileOwnerTest(t, r, op)
	}
	requests := dependentRequests(t.Context(), r.Client, source)
	g.Expect(requests).To(ConsistOf(
		reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)},
		reconcile.Request{NamespacedName: client.ObjectKeyFromObject(middle)},
	))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	q, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(q).To(Equal([]opsv1alpha1.OpsRecorder{{Name: "a", Type: a.Spec.Type, InQueue: true}}))

	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(source), source)).To(Succeed())
	delete(source.Annotations, constant.OpsDependentOnSuccessfulOpsAnnoKey)
	g.Expect(r.Update(t.Context(), source)).To(Succeed())
	for _, req := range dependentRequests(t.Context(), r.Client, source) {
		_, err := r.Reconcile(t.Context(), req)
		g.Expect(err).NotTo(HaveOccurred())
	}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	q, err = opsutil.GetOpsRequestSliceFromCluster(cluster)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(q).To(Equal([]opsv1alpha1.OpsRecorder{{Name: "a", Type: a.Spec.Type, InQueue: true}}))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(a), a)).To(Succeed())
	g.Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase), "A must still wait for the backup to succeed")
}

func TestOpsQueueForcedPrerequisiteDoesNotAbortDependent(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	restart := pendingQueueOps("restart", opsv1alpha1.RestartType, "stop")
	restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
	stop.Spec.Force = true
	expose := queueTestExpose()
	r := ownerTestReconciler(t, cluster, restart, stop, expose)
	// The later Stop must leave its explicit successor queued.
	reconcileOwnerTest(t, r, restart)
	reconcileOwnerTest(t, r, stop)
	reconcileOwnerTest(t, r, expose)
	// Expose is in a different queue. Its availability must not affect Stop.Action.
	r.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*opsv1alpha1.OpsRequest); ok && key.Name == expose.Name {
				return errors.New("unrelated Expose unavailable")
			}
			return cli.Get(ctx, key, obj, opts...)
		},
	})
	reconcileOwnerTest(t, r, stop)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(stop), stop)).To(Succeed())
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(restart), restart)).To(Succeed())
	g.Expect(restart.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(queue).To(Equal([]opsv1alpha1.OpsRecorder{
		{Name: restart.Name, Type: restart.Spec.Type, InQueue: true},
		{Name: stop.Name, Type: stop.Spec.Type},
		{Name: expose.Name, Type: expose.Spec.Type, QueueBySelf: true},
	}))
}

func observeStoppedCluster(t *testing.T, r *OpsRequestReconciler, cluster *appsv1.Cluster) {
	t.Helper()
	g := NewWithT(t)
	ctx := t.Context()
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	cluster.Status.ObservedGeneration = cluster.Generation
	cluster.Status.Phase = appsv1.StoppedClusterPhase
	cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{
		Phase: appsv1.StoppedComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true,
	}
	g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
	its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace}}
	its.Spec.Stop = ptr.To(true)
	its.Spec.Replicas = ptr.To(int32(1))
	its.Status.InstanceStatus = []workloads.InstanceStatus{{
		PodName: "demo-db-0", DesiredState: workloads.InstanceDesiredStateOffline, CurrentState: workloads.InstanceCurrentStateAbsent,
	}}
	g.Expect(r.Create(ctx, its)).To(Succeed())
}

func TestOpsQueueStopPreemption(t *testing.T) {
	for _, forceStop := range []bool{true, false} {
		t.Run(fmt.Sprintf("forceStop=%t", forceStop), func(t *testing.T) {
			g := NewWithT(t)
			cluster, _ := ownerTestObjects()
			stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
			stop.Spec.Force = forceStop
			restart := pendingQueueOps("restart", opsv1alpha1.RestartType, "")
			restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
			restart.Spec.Force = !forceStop
			start := pendingQueueOps("start", opsv1alpha1.StartType, "")
			backup := pendingQueueOps("backup", opsv1alpha1.BackupType, stop.Name)
			successor := pendingQueueOps("successor", opsv1alpha1.StartType, backup.Name)
			r := ownerTestReconciler(t, cluster, stop, restart, start, backup, successor)
			expectPhase := func(op *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
				t.Helper()
				g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(op), op)).To(Succeed())
				g.Expect(op.Status.Phase).To(Equal(phase), op.Name)
			}

			// Stop targets matching requests on either side of its queue record.
			if !forceStop {
				reconcileOwnerTest(t, r, stop)
			}
			for _, op := range []*opsv1alpha1.OpsRequest{restart, start, successor} {
				reconcileOwnerTest(t, r, op)
			}
			if forceStop {
				reconcileOwnerTest(t, r, restart)
				expectPhase(restart, opsv1alpha1.OpsRunningPhase)
				reconcileOwnerTest(t, r, stop)
			} else {
				expectPhase(restart, opsv1alpha1.OpsCreatingPhase)
			}
			expectPhase(start, opsv1alpha1.OpsPendingPhase)
			reconcileOwnerTest(t, r, stop)
			expectPhase(stop, opsv1alpha1.OpsCreatingPhase)
			for _, target := range []*opsv1alpha1.OpsRequest{restart, start} {
				reconcileOwnerTest(t, r, target)
				expectPhase(target, opsv1alpha1.OpsAbortedPhase)
				reconcileOwnerTest(t, r, target)
			}
			reconcileOwnerTest(t, r, stop)
			expectPhase(stop, opsv1alpha1.OpsRunningPhase)
			expectPhase(successor, opsv1alpha1.OpsPendingPhase)

			observeStoppedCluster(t, r, cluster)
			reconcileOwnerTest(t, r, stop)
			expectPhase(stop, opsv1alpha1.OpsSucceedPhase)
			reconcileOwnerTest(t, r, stop)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(backup), backup)).To(Succeed())
			backup.Status.Phase = opsv1alpha1.OpsSucceedPhase
			g.Expect(r.Status().Update(t.Context(), backup)).To(Succeed())
			reconcileOwnerTest(t, r, successor)
			reconcileOwnerTest(t, r, successor)
			expectPhase(successor, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(ptr.Deref(cluster.Spec.ComponentSpecs[0].Stop, false)).To(BeFalse())
		})
	}
}

func TestOpsQueueStopChecksAllHoldersBeforePreemption(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, _ := ownerTestObjects()
	backup := pendingQueueOps("backup", opsv1alpha1.BackupType, "")
	backup.Status.Phase = opsv1alpha1.OpsRunningPhase
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, backup.Name)
	restart := pendingQueueOps("restart", opsv1alpha1.RestartType, "")
	restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	upgrade := pendingQueueOps("upgrade", opsv1alpha1.UpgradeType, "")
	upgrade.Spec.Upgrade = &opsv1alpha1.Upgrade{Components: []opsv1alpha1.UpgradeComponent{{
		ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"}, ServiceVersion: ptr.To("2.0.0"),
	}}}
	stop.Spec.Force, restart.Spec.Force, upgrade.Spec.Force = true, true, true
	r := ownerTestReconciler(t, cluster, backup, stop, restart, upgrade)
	phase := func(op *opsv1alpha1.OpsRequest) opsv1alpha1.OpsPhase {
		t.Helper()
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
		return op.Status.Phase
	}
	for _, op := range []*opsv1alpha1.OpsRequest{stop, restart, restart, upgrade} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(phase(upgrade)).To(Equal(opsv1alpha1.OpsCreatingPhase))
	g.Expect(phase(backup)).To(Equal(opsv1alpha1.OpsRunningPhase))
	backup.Status.Phase = opsv1alpha1.OpsSucceedPhase
	g.Expect(r.Status().Update(ctx, backup)).To(Succeed())
	for range 2 {
		reconcileOwnerTest(t, r, stop)
	}
	g.Expect(phase(stop)).To(Equal(opsv1alpha1.OpsPendingPhase))
	g.Expect(phase(restart)).To(Equal(opsv1alpha1.OpsRunningPhase))
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Spec.ComponentSpecs[0].Stop).To(BeNil())

	// Once the incompatible grant is gone, Stop may supersede Restart.
	g.Expect(r.Delete(ctx, upgrade)).To(Succeed())
	for _, op := range []*opsv1alpha1.OpsRequest{upgrade, stop, stop, restart, restart, stop} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(phase(stop)).To(Equal(opsv1alpha1.OpsRunningPhase))
	g.Expect(phase(restart)).To(Equal(opsv1alpha1.OpsAbortedPhase))
}

func TestOpsQueueDecisivePrerequisiteBreaksCycle(t *testing.T) {
	for _, tc := range []struct {
		name  string
		phase opsv1alpha1.OpsPhase
	}{
		{"failed", opsv1alpha1.OpsCancelledPhase},
		{"missing", opsv1alpha1.OpsFailedPhase},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			cluster, _ := ownerTestObjects()
			stop := pendingQueueOps("stop", opsv1alpha1.StopType, "backup,head")
			backup := pendingQueueOps("backup", opsv1alpha1.BackupType, stop.Name)
			free := pendingQueueOps("free", opsv1alpha1.StopType, "")
			head := pendingQueueOps("head", opsv1alpha1.StopType, "")
			r := ownerTestReconciler(t, cluster, stop, backup, free, head)
			reconcileOwnerTest(t, r, stop)
			g.Expect(r.Recorder.(*record.FakeRecorder).Events).To(Receive(ContainSubstring("CircularDependency")))
			if tc.name == "missing" {
				g.Expect(r.Delete(t.Context(), head)).To(Succeed())
				reconcileOwnerTest(t, r, head)
			} else {
				head.Status.Phase = opsv1alpha1.OpsFailedPhase
				g.Expect(r.Status().Update(t.Context(), head)).To(Succeed())
			}
			reconcileOwnerTest(t, r, stop)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(stop), stop)).To(Succeed())
			g.Expect(stop.Status.Phase).To(Equal(tc.phase))
			reconcileOwnerTest(t, r, backup)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(backup), backup)).To(Succeed())
			g.Expect(backup.Status.Phase).To(Equal(opsv1alpha1.OpsCancelledPhase))
			g.Expect(meta.FindStatusCondition(backup.Status.Conditions, opsv1alpha1.ConditionTypeCancelled).Message).To(ContainSubstring(stop.Name))
			reconcileOwnerTest(t, r, stop)
			reconcileOwnerTest(t, r, free)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(free), free)).To(Succeed())
			g.Expect(free.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
		})
	}
}

// A failed or missing prerequisite ends the wait, but only the successor can
// report its own result. A concurrent prerequisite must not abort it first.
func TestOpsQueueStopPreservesSuccessorWithFailedPrerequisite(t *testing.T) {
	for _, tc := range []struct {
		deps string
		want opsv1alpha1.OpsPhase
	}{
		{"failed,stop", opsv1alpha1.OpsCancelledPhase},
		{"missing,backup", opsv1alpha1.OpsFailedPhase},
	} {
		t.Run(tc.deps, func(t *testing.T) {
			g := NewWithT(t)
			cluster, _ := ownerTestObjects()
			stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
			backup := pendingQueueOps("backup", opsv1alpha1.BackupType, stop.Name)
			failed := pendingQueueOps("failed", opsv1alpha1.StopType, "")
			failed.Status.Phase = opsv1alpha1.OpsFailedPhase
			start := pendingQueueOps("start", opsv1alpha1.StartType, tc.deps)
			r := ownerTestReconciler(t, cluster, stop, backup, failed, start)
			for _, op := range []*opsv1alpha1.OpsRequest{stop, start, stop} {
				reconcileOwnerTest(t, r, op)
			}
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(start), start)).To(Succeed())
			g.Expect(start.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
			observeStoppedCluster(t, r, cluster)
			reconcileOwnerTest(t, r, stop)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(stop), stop)).To(Succeed())
			g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsSucceedPhase))
			reconcileOwnerTest(t, r, stop)
			reconcileOwnerTest(t, r, start)
			g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(start), start)).To(Succeed())
			g.Expect(start.Status.Phase).To(Equal(tc.want))
		})
	}
}

func queueTestScale(name, deps, cpu string) *opsv1alpha1.OpsRequest {
	op := pendingQueueOps(name, opsv1alpha1.VerticalScalingType, deps)
	op.Spec.VerticalScalingList = []opsv1alpha1.VerticalScaling{{
		ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
		ResourceRequirements: corev1.ResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)},
			Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse(cpu)},
		},
	}}
	return op
}

func queueTestVolume(cluster *appsv1.Cluster, name, deps string) *opsv1alpha1.OpsRequest {
	cluster.Spec.ComponentSpecs[0].VolumeClaimTemplates = []appsv1.PersistentVolumeClaimTemplate{{
		Name: "data", Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
			Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("5Gi")},
		}},
	}}
	op := pendingQueueOps(name, opsv1alpha1.VolumeExpansionType, deps)
	op.Spec.VolumeExpansionList = []opsv1alpha1.VolumeExpansion{{
		ComponentOps:         opsv1alpha1.ComponentOps{ComponentName: "db"},
		VolumeClaimTemplates: []opsv1alpha1.OpsRequestVolumeClaimTemplate{{Name: "data", Storage: resource.MustParse("10Gi")}},
	}}
	return op
}

func queueTestExpose() *opsv1alpha1.OpsRequest {
	op := pendingQueueOps("expose", opsv1alpha1.ExposeType, "")
	op.Spec.ExposeList = []opsv1alpha1.Expose{{Switch: opsv1alpha1.EnableExposeSwitch,
		Services: []opsv1alpha1.OpsService{{Name: "external", ServiceType: corev1.ServiceTypeLoadBalancer, Ports: []corev1.ServicePort{{Name: "db", Port: 3306}}}}}}
	return op
}

func TestOpsQueueWaiterKeepsPriorityWithoutHoldingGrant(t *testing.T) {
	for _, force := range []bool{false, true} {
		t.Run(fmt.Sprintf("force=%t", force), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			cluster, _ := ownerTestObjects()
			backup := pendingQueueOps("backup", opsv1alpha1.BackupType, "")
			backup.Status.Phase = opsv1alpha1.OpsRunningPhase
			first := queueTestScale("first", backup.Name, "2")
			first.Spec.Force = force
			second := queueTestScale("second", "", "4")
			expose := queueTestExpose()
			r := ownerTestReconciler(t, cluster, backup, first, second, expose)
			for _, op := range []*opsv1alpha1.OpsRequest{first, second, expose, expose, second} {
				reconcileOwnerTest(t, r, op)
			}
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			q, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(q).To(Equal([]opsv1alpha1.OpsRecorder{
				{Name: first.Name, Type: first.Spec.Type, InQueue: true},
				{Name: second.Name, Type: second.Spec.Type, InQueue: true},
				{Name: expose.Name, Type: expose.Spec.Type, QueueBySelf: true},
			}))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(backup), backup)).To(Succeed())
			backup.Status.Phase = opsv1alpha1.OpsSucceedPhase
			g.Expect(r.Status().Update(ctx, backup)).To(Succeed())
			// Even if the later request wakes first, it cannot supersede the first.
			for _, op := range []*opsv1alpha1.OpsRequest{second, first, first, second} {
				reconcileOwnerTest(t, r, op)
			}
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(second), second)).To(Succeed())
			g.Expect(second.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Spec.ComponentSpecs[0].Resources.Requests.Cpu().String()).To(Equal("2"))
		})
	}
}

func TestOpsQueuePrerequisitePassesWaitersWithoutAbortingThem(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, _ := ownerTestObjects()
	a := queueTestScale("a", "backup", "2")
	b := pendingQueueOps("b", opsv1alpha1.RestartType, "")
	c := pendingQueueOps("c", opsv1alpha1.RestartType, "")
	b.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	c.Spec.RestartList = b.Spec.RestartList
	backup := pendingQueueOps("backup", opsv1alpha1.BackupType, c.Name)
	r := ownerTestReconciler(t, cluster, a, b, c, backup)
	step := func(op *opsv1alpha1.OpsRequest, want opsv1alpha1.OpsPhase) {
		t.Helper()
		reconcileOwnerTest(t, r, op)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
		g.Expect(op.Status.Phase).To(Equal(want), op.Name)
	}
	// A needs C through Backup. Preserve A before B, even though B is ready.
	step(a, opsv1alpha1.OpsPendingPhase)
	step(b, opsv1alpha1.OpsPendingPhase)
	step(c, opsv1alpha1.OpsCreatingPhase)
	step(c, opsv1alpha1.OpsRunningPhase)
	step(b, opsv1alpha1.OpsPendingPhase)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	cluster.Status.ObservedGeneration = cluster.Generation
	cluster.Status.Components["db"] = appsv1.ClusterComponentStatus{Phase: appsv1.RunningComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true}
	g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
	its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "demo-db", Namespace: cluster.Namespace}}
	its.Spec.Replicas = ptr.To(int32(1))
	its.Status.InstanceStatus = []workloads.InstanceStatus{{PodName: "demo-db-0", DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
		Ready: true, Available: true, UpToDate: true}}
	g.Expect(r.Create(ctx, its)).To(Succeed())
	step(c, opsv1alpha1.OpsSucceedPhase)
	reconcileOwnerTest(t, r, c)
	step(b, opsv1alpha1.OpsPendingPhase)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(backup), backup)).To(Succeed())
	backup.Status.Phase = opsv1alpha1.OpsSucceedPhase
	g.Expect(r.Status().Update(ctx, backup)).To(Succeed())
	step(b, opsv1alpha1.OpsPendingPhase)
	step(a, opsv1alpha1.OpsCreatingPhase)
	step(a, opsv1alpha1.OpsRunningPhase)
	step(b, opsv1alpha1.OpsPendingPhase)
}

func TestOpsQueueStopWaitsForVolumeWithUnrelatedPrerequisite(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	first := queueTestVolume(cluster, "first", "")
	expose := queueTestExpose()
	backup := pendingQueueOps("backup", opsv1alpha1.BackupType, expose.Name)
	volume := queueTestVolume(cluster, "volume", backup.Name)
	stop := pendingQueueOps("stop", opsv1alpha1.StopType, "")
	stop.Spec.Force = true
	r := ownerTestReconciler(t, cluster, first, volume, stop, backup, expose)
	for _, op := range []*opsv1alpha1.OpsRequest{first, backup, volume, stop, expose, expose} {
		reconcileOwnerTest(t, r, op)
	}
	// Releasing the first slot leaves VolumeExpansion, Stop and Expose.
	g.Expect(r.Delete(t.Context(), first)).To(Succeed())
	for _, op := range []*opsv1alpha1.OpsRequest{first, volume, stop} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(stop), stop)).To(Succeed())
	g.Expect(stop.Status.Phase).To(Equal(opsv1alpha1.OpsPendingPhase))
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	q, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(q).To(HaveLen(3))
	g.Expect(q[0].Name).To(Equal(volume.Name))
	g.Expect(q[0].InQueue).To(BeTrue())
}

func TestOpsQueueBackupEditWakesVolumeWithoutQueueWrite(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, _ := ownerTestObjects()
	restart := pendingQueueOps("restart", opsv1alpha1.RestartType, "")
	restart.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	backup := pendingQueueOps("backup", opsv1alpha1.BackupType, "")
	first := pendingQueueOps("first", opsv1alpha1.StopType, backup.Name)
	volume := queueTestVolume(cluster, "volume", "")

	r := ownerTestReconciler(t, cluster, restart, first, volume, backup)
	for _, op := range []*opsv1alpha1.OpsRequest{restart, restart, first, volume} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	rv := cluster.ResourceVersion
	// The first Stop must now wait for the volume expansion. VolumeExpansion can
	// proceed, even though it has no explicit dependency on the Backup.
	backup.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = volume.Name
	g.Expect(r.Update(ctx, backup)).To(Succeed())
	reconcileOwnerTest(t, r, first)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.ResourceVersion).To(Equal(rv))
	requests := dependentRequests(ctx, r.Client, backup)
	g.Expect(requests).To(ContainElement(reconcile.Request{NamespacedName: client.ObjectKeyFromObject(volume)}))
	for _, req := range requests {
		_, err := r.Reconcile(ctx, req)
		g.Expect(err).NotTo(HaveOccurred())
	}
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(volume), volume)).To(Succeed())
	g.Expect(volume.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
}

// A pending Force request can become ready after a later request has been
// admitted. Its Action cannot see that holder behind its own queue record.
func TestOpsQueueForceResumesAfterLaterScaling(t *testing.T) {
	g := NewWithT(t)
	ctx := t.Context()
	cluster, _ := ownerTestObjects()
	cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "group", Shards: 3, Template: cluster.Spec.ComponentSpecs[0]}}
	def := testapps.NewComponentDefinitionFactory("database").SetDefaultSpec().GetObject()
	scale := func(name string, shards int32) *opsv1alpha1.OpsRequest {
		op := pendingQueueOps(name, opsv1alpha1.HorizontalScalingType, "")
		op.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{
			ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "group"}, Shards: &shards,
		}}
		return op
	}
	early, later := scale("forced", 5), scale("ordinary", 4)
	early.Spec.Force = true
	const dep = constant.OpsDependentOnSuccessfulOpsAnnoKey
	early.Annotations[dep] = later.Name
	r := ownerTestReconciler(t, cluster, def, early, later)
	step := func(op *opsv1alpha1.OpsRequest, want opsv1alpha1.OpsPhase) {
		t.Helper()
		reconcileOwnerTest(t, r, op)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(op), op)).To(Succeed())
		g.Expect(op.Status.Phase).To(Equal(want), op.Name)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	}
	step(early, opsv1alpha1.OpsPendingPhase)
	step(later, opsv1alpha1.OpsCreatingPhase)
	step(later, opsv1alpha1.OpsRunningPhase)
	delete(early.Annotations, dep)
	g.Expect(r.Update(ctx, early)).To(Succeed())
	step(early, opsv1alpha1.OpsPendingPhase)
	g.Expect(cluster.Spec.Shardings[0].Shards).To(Equal(int32(4)))

	// Observe both targets through the real horizontal scaling handler.
	observeShards := func(first, last int) {
		t.Helper()
		for i := first; i <= last; i++ {
			child := testapps.NewComponentFactory(cluster.Namespace, fmt.Sprintf("demo-group-%d", i), "database").SetReplicas(1).GetObject()
			child.Labels = constant.GetClusterLabels(cluster.Name, map[string]string{constant.KBAppShardingNameLabelKey: "group"})
			child.Status.ObservedGeneration = child.Generation
			child.Status.Phase = appsv1.RunningComponentPhase
			g.Expect(r.Create(ctx, child)).To(Succeed())
		}
		cluster.Status.ObservedGeneration = cluster.Generation
		cluster.Status.Shardings = map[string]appsv1.ClusterShardingStatus{"group": {
			Phase: appsv1.RunningComponentPhase, ObservedGeneration: cluster.Generation, UpToDate: true,
		}}
		g.Expect(r.Status().Update(ctx, cluster)).To(Succeed())
	}
	observeShards(1, 4)
	step(later, opsv1alpha1.OpsSucceedPhase)
	reconcileOwnerTest(t, r, later)
	step(early, opsv1alpha1.OpsCreatingPhase)
	step(early, opsv1alpha1.OpsRunningPhase)
	g.Expect(cluster.Spec.Shardings[0].Shards).To(Equal(int32(5)))
	observeShards(5, 5)
	step(early, opsv1alpha1.OpsSucceedPhase)
}

func TestOpsQueueForcedWaitersDoNotBlockEachOthersPrerequisites(t *testing.T) {
	g := NewWithT(t)
	cluster, _ := ownerTestObjects()
	a := queueTestScale("a", "x", "2")
	b := queueTestScale("b", "y", "4")
	a.Spec.Force, b.Spec.Force = true, true
	x := pendingQueueOps("x", opsv1alpha1.BackupType, "first")
	y := pendingQueueOps("y", opsv1alpha1.BackupType, "second")
	first := pendingQueueOps("first", opsv1alpha1.RestartType, "")
	second := pendingQueueOps("second", opsv1alpha1.RestartType, "")
	first.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: "db"}}
	second.Spec.RestartList = first.Spec.RestartList
	r := ownerTestReconciler(t, cluster, a, b, x, y, first, second)
	for _, op := range []*opsv1alpha1.OpsRequest{a, b, first, second, a, b, first} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(first), first)).To(Succeed())
	g.Expect(first.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
	g.Expect(r.Delete(t.Context(), first)).To(Succeed())
	// The first request disappears before dispatch. Let its dependents
	// observe that outcome before the second prerequisite can proceed.
	for _, op := range []*opsv1alpha1.OpsRequest{first, x, a} {
		reconcileOwnerTest(t, r, op)
	}
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(a), a)).To(Succeed())
	g.Expect(a.Status.Phase).To(Equal(opsv1alpha1.OpsCancelledPhase))
	reconcileOwnerTest(t, r, a)
	reconcileOwnerTest(t, r, second)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(second), second)).To(Succeed())
	g.Expect(second.Status.Phase).To(Equal(opsv1alpha1.OpsCreatingPhase))
}

func checkReloadQueueCleanup(t *testing.T, r *OpsRequestReconciler, cluster *appsv1.Cluster, ops *opsv1alpha1.OpsRequest) {
	t.Helper()
	g := NewWithT(t)
	ctx := t.Context()
	result := ops.Status.DeepCopy()
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(&ops.Status).To(Equal(result))
}

func reconcileOpsTo(t *testing.T, r *OpsRequestReconciler, ops *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
	t.Helper()
	g := NewWithT(t)
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(phase))
}

func startReload(t *testing.T, timeout *int32, parameters ...*parametersv1alpha1.ComponentParameter) (*OpsRequestReconciler, *appsv1.Cluster, *opsv1alpha1.OpsRequest) {
	t.Helper()
	pair := opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("0")}
	r, cluster, ops := pendingReconfigure(t, pair, timeout, parameters...)
	reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
	reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
	return r, cluster, ops
}

// The fake client does not advance generation on a spec write. Model the
// generation observed by Parameters after projecting the desired inputs.
func advanceParameterGeneration(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter) {
	t.Helper()
	g := NewWithT(t)
	g.Expect(cli.Get(t.Context(), client.ObjectKeyFromObject(cp), cp)).To(Succeed())
	cp.Generation += 2
	g.Expect(cli.Update(t.Context(), cp)).To(Succeed())
}

func reportCurrentReload(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter, result string) {
	t.Helper()
	phase, itemPhase := parametersv1alpha1.CFailedAndPausePhase, parametersv1alpha1.CFailedAndPausePhase
	switch result {
	case "None":
		phase, itemPhase = parametersv1alpha1.CFinishedPhase, parametersv1alpha1.CFinishedPhase
	case "Retry":
		phase, itemPhase = parametersv1alpha1.CRunningPhase, parametersv1alpha1.CUpgradingPhase
	}
	rev := fmt.Sprint(cp.Generation)
	cp.Status = parametersv1alpha1.ComponentParameterStatus{
		Phase: phase, ObservedGeneration: cp.Generation,
		ConfigurationItemStatus: []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
			Name: "mysql-config", Phase: itemPhase, UpdateRevision: rev,
			ReconcileDetail: &parametersv1alpha1.ReconcileDetail{CurrentRevision: rev, ExecResult: result, ErrMessage: "reload " + result},
		}},
	}
	NewWithT(t).Expect(cli.Status().Update(t.Context(), cp)).To(Succeed())
}

func reportReload(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter, result string) {
	t.Helper()
	advanceParameterGeneration(t, cli, cp)
	reportCurrentReload(t, cli, cp, result)
}

func TestReconfigureReloadResults(t *testing.T) {
	for _, tc := range []struct {
		original, recovery, reason string
	}{
		{"ActionFailed", "None", "ParameterRollbackSucceeded"},
		{"ActionFailed", "ActionFailed", "ParameterRollbackFailed"},
		{"ActionFailed", "OutcomeUnknown", "ParameterRollbackUnconfirmed"},
		{"OutcomeUnknown", "", "ParameterReloadOutcomeUnknown"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, cluster, ops := startReload(t, nil, db, peer)
			reportReload(t, r.Client, peer, "None")
			reportReload(t, r.Client, db, tc.original)
			expected := db.Spec.Desired.DeepCopy()
			if tc.recovery != "" {
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
				g.Expect(db.Spec.Desired).To(Equal(expected))
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				reportReload(t, r.Client, db, tc.recovery)
				expected = nil
			}
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired).To(Equal(expected))
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSucceeded"))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
			g.Expect(ops.Status.Components["db"].Reason).To(Equal(tc.reason))
			g.Expect(ops.Status.Components["db"].Message).To(ContainSubstring("reload " + tc.original))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).To(Equal("reconfigure failed: db: " + ops.Status.Components["db"].Message))
			checkReloadQueueCleanup(t, r, cluster, ops)
		})
	}
}

func TestReconfigureReloadAttribution(t *testing.T) {
	t.Run("neither an old template failure nor an unchanged input authorizes rollback", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		peer.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"general_log": ptr.To("1")}}
		r, _, ops := startReload(t, nil, db, peer)
		reportReload(t, r.Client, db, "ActionFailed")
		// The next configuration retains the previous template's failure.
		db.Spec.Desired.Assignments["general_log"] = ptr.To("1")
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		db.Status.ObservedGeneration = db.Generation
		g.Expect(r.Status().Update(ctx, db)).To(Succeed())
		// Only an unrelated change on peer reached the failing reload.
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
		peer.Spec.Desired.Assignments["expire_logs_days"] = ptr.To("1")
		peer.Generation++
		g.Expect(r.Update(ctx, peer)).To(Succeed())
		reportCurrentReload(t, r.Client, peer, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			g.Expect(ops.Status.Components[cp.Spec.ComponentName].Reason).To(Equal("ReconfigureFailed"))
			want := cp.Spec.Desired.DeepCopy()
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
			g.Expect(cp.Spec.Desired).To(Equal(want))
		}
	})
	t.Run("reordering removals for different keys does not create a rollback", func(t *testing.T) {
		g := NewWithT(t)
		db := newReconfigureParameter("db", 1)
		db.Spec.Desired = &parametersv1alpha1.ParameterInputs{Updates: []parametersv1alpha1.ParameterUpdate{
			{Key: "sql_mode", Type: parametersv1alpha1.ParameterUpdateRemove},
			{Key: "general_log", Type: parametersv1alpha1.ParameterUpdateRemove},
		}}
		r, _, ops := pendingReconfigure(t, opsv1alpha1.ParameterPair{Key: "general_log"}, nil, db)
		ops.Spec.Reconfigures[0].Parameters = nil
		ops.Spec.Reconfigures[0].Updates = db.Spec.Desired.Updates
		g.Expect(r.Update(t.Context(), ops)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		reportReload(t, r.Client, db, "ActionFailed")
		g.Expect(db.Spec.Desired.Updates[0].Key).To(Equal("general_log"))
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureFailed"))
	})
}

func TestReconfigureAfterRepair(t *testing.T) {
	for _, tc := range []struct{ intermediate, outcome string }{
		{"direct", "ActionFailed"},
		{"unobserved", "ActionFailed"},
		{"direct", "OutcomeUnknown"},
		{"upgrading", "OutcomeUnknown"},
		{"direct", "None"},
	} {
		t.Run("repaired configuration/"+tc.intermediate+"/"+tc.outcome, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, _, ops := pendingReconfigure(t, opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("600")}, nil, db, peer)
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			// Keep the batch running while an unrelated invalid key prevents
			// the submitted general_log change from reaching the reload.
			advanceParameterGeneration(t, r.Client, db)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			peer.Spec.Desired.Assignments["max_connections"] = ptr.To("0")
			peer.Generation++
			g.Expect(r.Update(ctx, peer)).To(Succeed())
			rejectMaxConnections(t, r.Client, peer)
			oldError := peer.Status.Message
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureFailed"))
			g.Expect(ops.Status.Components["peer"].Message).To(ContainSubstring(oldError))

			peer.Spec.Desired.Assignments["max_connections"] = ptr.To("600")
			peer.Generation++
			g.Expect(r.Update(ctx, peer)).To(Succeed())
			if tc.intermediate == "upgrading" {
				reportCurrentReload(t, r.Client, peer, "Retry")
			}
			if tc.intermediate != "direct" {
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			}
			reportCurrentReload(t, r.Client, db, "None")
			reportCurrentReload(t, r.Client, peer, tc.outcome)
			expected := map[string]*string{"general_log": ptr.To("1"), "max_connections": ptr.To("600")}
			phase, reason := opsv1alpha1.OpsFailedPhase, "ParameterReloadOutcomeUnknown"
			switch tc.outcome {
			case "None":
				phase, reason = opsv1alpha1.OpsSucceedPhase, "ReconfigureSucceeded"
			case "ActionFailed":
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ParameterReloadFailed"))
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
				g.Expect(peer.Spec.Desired.Assignments).To(Equal(expected))
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				delete(expected, "general_log")
				reportReload(t, r.Client, peer, "None")
				reason = "ParameterRollbackSucceeded"
			}
			reconcileOpsTo(t, r, ops, phase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(Equal(expected))
			result := ops.Status.Components["peer"]
			g.Expect(result.Reason).To(Equal(reason))
			g.Expect(result.Message).NotTo(ContainSubstring(oldError))
			if phase == opsv1alpha1.OpsFailedPhase {
				g.Expect(result.Message).To(ContainSubstring("reload " + tc.outcome))
				failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
				g.Expect(failed).NotTo(BeNil())
				g.Expect(failed.Message).To(Equal("reconfigure failed: peer: " + result.Message))
			}
		})
	}
}

func TestReconfigureConcurrentReloads(t *testing.T) {
	submitForced := func(t *testing.T, r *OpsRequestReconciler) *opsv1alpha1.OpsRequest {
		t.Helper()
		_, second := ownerTestObjects()
		second.Name, second.UID = "forced-reload", "forced"
		second.Spec.Type = opsv1alpha1.ReconfiguringType
		second.Labels[constant.OpsRequestTypeLabelKey] = string(second.Spec.Type)
		second.Spec.Force = true
		second.Spec.Reconfigures = []opsv1alpha1.Reconfigure{{
			ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
			Parameters:   []opsv1alpha1.ParameterPair{{Key: "expire_logs_days", Value: ptr.To("1")}},
		}}
		NewWithT(t).Expect(r.Create(t.Context(), second)).To(Succeed())
		reconcileOpsTo(t, r, second, opsv1alpha1.OpsPendingPhase)
		reconcileOpsTo(t, r, second, opsv1alpha1.OpsCreatingPhase)
		reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
		return second
	}
	for _, tc := range []struct {
		name                 string
		sawFailure           bool
		afterRestore, reason string
	}{
		{"first sees only success", false, "None", "ReconfigureSucceeded"},
		{"success before first restores", true, "None", "ParameterRollbackUnconfirmed"},
		{"failure persists after second restores", true, "ActionFailed", "ParameterRollbackSucceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			db := newReconfigureParameter("db", 1)
			pair := opsv1alpha1.ParameterPair{Key: "general_log", Value: ptr.To("1")}
			r, _, first := pendingReconfigure(t, pair, nil, db)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsCreatingPhase)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			reportReload(t, r.Client, db, "Retry")
			second := submitForced(t, r)
			reportReload(t, r.Client, db, "ActionFailed")
			if tc.sawFailure {
				reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
				g.Expect(first.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
			}
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			reportReload(t, r.Client, db, tc.afterRestore)
			g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"general_log": ptr.To("1")}))
			if tc.afterRestore == "ActionFailed" {
				reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
				reportReload(t, r.Client, db, "None")
				g.Expect(db.Spec.Desired).To(BeNil())
			}
			phase := opsv1alpha1.OpsSucceedPhase
			if tc.sawFailure {
				phase = opsv1alpha1.OpsFailedPhase
			}
			reconcileOpsTo(t, r, first, phase)
			result := first.Status.Components["db"]
			g.Expect(result.Reason).To(Equal(tc.reason))
			if tc.sawFailure {
				g.Expect(result.Message).To(ContainSubstring("reload ActionFailed"))
			}
			if tc.afterRestore == "None" {
				g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(db), db)).To(Succeed())
				g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"general_log": ptr.To("1")}))
			}
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsFailedPhase)
			g.Expect(second.Status.Components["db"].Reason).To(Equal("ParameterRollbackSucceeded"))
		})
	}
	t.Run("a later edit to one submitted key prevents the entire reload rollback", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		pair := opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("600")}
		r, _, ops := pendingReconfigure(t, pair, nil, db)
		change := &ops.Spec.Reconfigures[0]
		change.Parameters = append(change.Parameters, opsv1alpha1.ParameterPair{Key: "general_log", Value: ptr.To("1")})
		g.Expect(r.Update(ctx, ops)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		reportReload(t, r.Client, db, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
		db.Spec.Desired.Assignments["max_connections"] = ptr.To("700")
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		reportCurrentReload(t, r.Client, db, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		result := ops.Status.Components["db"]
		g.Expect(result.Reason).To(Equal("ParameterRollbackUnconfirmed"))
		g.Expect(result.Message).To(ContainSubstring("reload ActionFailed"))
		g.Expect(result.Message).To(ContainSubstring("parameter inputs changed"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"max_connections": ptr.To("700"), "general_log": ptr.To("1")}))
	})
	for _, observation := range []string{"unobserved", "upgrading", "failed"} {
		t.Run("completed target survives forced update to another key while "+observation, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			pair := opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("600")}
			r, _, first := pendingReconfigure(t, pair, nil, db, peer)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsCreatingPhase)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			advanceParameterGeneration(t, r.Client, peer)
			reportReload(t, r.Client, db, "None")
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			saved := first.Status.Components["db"]
			g.Expect(saved.Reason).To(Equal("ReconfigureSucceeded"))

			second := submitForced(t, r)
			advanceParameterGeneration(t, r.Client, db)
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("expire_logs_days", ptr.To("1")))
			if observation == "upgrading" {
				reportCurrentReload(t, r.Client, db, "Retry")
			}
			if observation != "failed" {
				reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
				g.Expect(first.Status.Components["db"]).To(Equal(saved))
			}
			reportCurrentReload(t, r.Client, db, "ActionFailed")
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			g.Expect(second.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
			// Give the first request both the failure observation and the restore pass.
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("600")))
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("expire_logs_days", ptr.To("1")))
			reportCurrentReload(t, r.Client, peer, "None")
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsSucceedPhase)
			g.Expect(first.Status.Components["db"]).To(Equal(saved))
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"max_connections": ptr.To("600")}))
		})
	}
}

func TestReconfigureReloadDiagnostics(t *testing.T) {
	// Targets are evaluated by name. Exercise a reload failure both before and after other outcomes.
	for _, tc := range []struct{ name, reload string }{
		{"db", "None"},
		{"a-db", "OutcomeUnknown"},
		{"z-db", "OutcomeUnknown"},
	} {
		t.Run("aggregate rejection, abort and configuration failure with "+tc.reload+" on "+tc.name, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, blocked := newReconfigureParameter(tc.name, 1), newReconfigureParameter("blocked", 1)
			removed, invalid := newReconfigureParameter("removed", 1), newReconfigureParameter("invalid", 1)
			rejected := newReconfigureParameter("rejected", 1)
			blocked.Status.Phase = parametersv1alpha1.CMergeFailedPhase
			blocked.Status.Message = "internal client error"
			r, _, ops := startReload(t, nil, db, blocked, removed, invalid, rejected)
			reportReload(t, r.Client, db, tc.reload)
			g.Expect(r.Delete(ctx, removed)).To(Succeed())
			for _, cp := range []*parametersv1alpha1.ComponentParameter{invalid, rejected} {
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
				cp.Generation++
				g.Expect(r.Update(ctx, cp)).To(Succeed())
				cp.Status.ObservedGeneration = cp.Generation
				cp.Status.Phase = parametersv1alpha1.CMergeFailedPhase
			}
			invalid.Status.Message = "internal merge details"
			g.Expect(r.Status().Update(ctx, invalid)).To(Succeed())
			rejected.Status.Validation = &parametersv1alpha1.ParameterValidationStatus{
				ObservedGeneration: rejected.Generation,
				Errors: []parametersv1alpha1.ParameterValidationError{{
					Parameter: "general_log", Reason: parametersv1alpha1.ParameterValidationReasonInvalidValue,
					Message: `parameter general_log value "1" is invalid`,
				}},
			}
			g.Expect(r.Status().Update(ctx, rejected)).To(Succeed())

			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["rejected"].Reason).To(Equal("ReconfigureRejected"))
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
			g.Expect(ops.Status.Components["blocked"].Reason).To(Equal("ReconfigureBlocked"))
			g.Expect(ops.Status.Components["blocked"].Message).To(ContainSubstring("internal client error"))
			g.Expect(ops.Status.Components["rejected"].Reason).To(Equal("ReconfigureRejected"))
			g.Expect(ops.Status.Components["rejected"].Message).To(ContainSubstring(`value "1"`))
			g.Expect(ops.Status.Components["removed"].Reason).To(Equal("ReconfigureAborted"))
			g.Expect(ops.Status.Components["invalid"].Reason).To(Equal("ReconfigureFailed"))
			g.Expect(ops.Status.Components["invalid"].Message).To(Equal("internal merge details"))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).NotTo(ContainSubstring("internal merge details"))
			g.Expect(failed.Message).NotTo(ContainSubstring("internal client error"))
			g.Expect(failed.Message).NotTo(ContainSubstring(`value "1"`))
			if tc.reload == "None" {
				g.Expect(failed.Message).To(Equal(opsv1alpha1.NewFailedCondition(ops, nil).Message))
			} else {
				g.Expect(failed.Message).To(ContainSubstring("blocked: parameter changes not applied"))
				g.Expect(failed.Message).To(ContainSubstring("rejected: parameter changes not applied"))
				for _, name := range []string{tc.name, "removed"} {
					g.Expect(failed.Message).To(ContainSubstring(name + ": " + ops.Status.Components[name].Message))
				}
			}
		})
	}
	t.Run("keep both diagnostics when the original and rollback errors are long", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		r, _, ops := startReload(t, nil, db, peer)
		reportReload(t, r.Client, peer, "None")
		for i, label := range []string{"original error", "restore error"} {
			reportReload(t, r.Client, db, "ActionFailed")
			db.Status.ConfigurationItemStatus[0].ReconcileDetail.ErrMessage = label + strings.Repeat("\u754c", 3000)
			g.Expect(r.Status().Update(ctx, db)).To(Succeed())
			reconcileOwnerTest(t, r, ops)
			if i == 0 {
				reconcileOwnerTest(t, r, ops)
			}
		}
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
		result := ops.Status.Components["db"]
		g.Expect(result.Reason).To(Equal("ParameterRollbackFailed"))
		g.Expect(result.Message).To(ContainSubstring("original error"))
		g.Expect(result.Message).To(ContainSubstring("restore error"))
		g.Expect(result.Message).NotTo(ContainSubstring("\ufffd"))
		g.Expect(utf8.ValidString(result.Message)).To(BeTrue())
		g.Expect(len(result.Message)).To(BeNumerically("<=", 15*1024))
		failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
		g.Expect(failed).NotTo(BeNil())
		g.Expect(failed.Message).To(ContainSubstring("db: " + result.Message))
	})
}

func TestReconfigureReloadWriteRetries(t *testing.T) {
	t.Run("failed progress write cannot authorize a restore", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, _, ops := startReload(t, nil, db)
		reportReload(t, r.Client, db, "ActionFailed")
		base := r.Client.(client.WithWatch)
		writeErr := errors.New("progress write failed")
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if request, ok := obj.(*opsv1alpha1.OpsRequest); ok && request.Status.Components["db"].Reason == "ParameterReloadFailed" {
					return writeErr
				}
				return cli.SubResource(subresource).Patch(ctx, obj, patch, opts...)
			},
		})
		key := client.ObjectKeyFromObject(ops)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(err).To(MatchError(writeErr))
		r.Client = base
		g.Expect(r.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureSubmitted"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))

		detail := db.Status.ConfigurationItemStatus[0].ReconcileDetail
		detail.ExecResult, detail.ErrMessage = "OutcomeUnknown", "reload OutcomeUnknown"
		g.Expect(r.Status().Update(ctx, db)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadOutcomeUnknown"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
	})
	for _, retryResult := range []string{"ActionFailed", "OutcomeUnknown"} {
		t.Run("retry a conflicting restore with "+retryResult, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, _, ops := startReload(t, nil, db, peer)
			reportReload(t, r.Client, db, "ActionFailed")
			advanceParameterGeneration(t, r.Client, peer)
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSubmitted"))

			// The restore must preserve a new result observed in the same pass.
			reportCurrentReload(t, r.Client, peer, "OutcomeUnknown")
			// Change an unrelated key between the read and the optimistic restore.
			base := r.Client.(client.WithWatch)
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if obj.GetName() == db.Name {
						db.Spec.Desired.Assignments["general_log"] = ptr.To("1")
						db.Generation++
						g.Expect(cli.Update(ctx, db)).To(Succeed())
					}
					return cli.Patch(ctx, obj, patch, opts...)
				},
			})
			key := client.ObjectKeyFromObject(ops)
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
			r.Client = base
			// Both observations must be durable despite the conflict.
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			saved := ops.Status.Components["db"]
			g.Expect(saved.Reason).To(Equal("ParameterReloadFailed"))
			g.Expect(saved.Message).To(ContainSubstring("reload ActionFailed"))
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ParameterReloadOutcomeUnknown"))
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["db"]).To(Equal(saved))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))

			reportCurrentReload(t, r.Client, db, "Retry")
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["db"]).To(Equal(saved))

			reportCurrentReload(t, r.Client, db, retryResult)
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
			want := "ParameterReloadOutcomeUnknown"
			if retryResult == "ActionFailed" {
				g.Expect(db.Spec.Desired.Assignments).NotTo(HaveKey("max_connections"))
				reportReload(t, r.Client, db, "None")
				reconcileOwnerTest(t, r, ops)
				want = "ParameterRollbackSucceeded"
			} else {
				g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
			}
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			g.Expect(ops.Status.Components["db"].Reason).To(Equal(want))
			g.Expect(ops.Status.Components["db"].Message).To(ContainSubstring("reload ActionFailed"))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).To(ContainSubstring("db: " + ops.Status.Components["db"].Message))
			g.Expect(failed.Message).To(ContainSubstring("peer: " + ops.Status.Components["peer"].Message))
		})
	}
}

func TestReconfigureReloadTerminalRetryAndTimeout(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("preserve unknown outcome on terminal write retry expired=%t", expired), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db := newReconfigureParameter("db", 1)
			r, cluster, ops := startReload(t, ptr.To(int32(30)), db)
			reportReload(t, r.Client, db, "OutcomeUnknown")
			// A definite failure on another template must not override the unknown result.
			item := db.Status.ConfigurationItemStatus[0].DeepCopy()
			item.Name = "other-config"
			item.ReconcileDetail.ExecResult = "ActionFailed"
			item.ReconcileDetail.ErrMessage = "other template failed"
			db.Status.ConfigurationItemStatus = append([]parametersv1alpha1.ConfigTemplateItemDetailStatus{*item}, db.Status.ConfigurationItemStatus...)
			g.Expect(r.Status().Update(ctx, db)).To(Succeed())
			base := r.Client.(client.WithWatch)
			writeErr := errors.New("terminal write failed")
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if request, ok := obj.(*opsv1alpha1.OpsRequest); ok && request.Status.Phase == opsv1alpha1.OpsFailedPhase {
						return writeErr
					}
					return cli.SubResource(subresource).Patch(ctx, obj, patch, opts...)
				},
			})
			key := client.ObjectKeyFromObject(ops)
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			g.Expect(err).To(MatchError(writeErr))
			r.Client = base
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			saved := ops.Status.Components["db"]
			g.Expect(saved.Reason).To(Equal("ParameterReloadOutcomeUnknown"))
			g.Expect(saved.Message).To(ContainSubstring("reload OutcomeUnknown"))
			g.Expect(meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)).To(BeNil())
			if expired {
				ops.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
				g.Expect(r.Status().Update(ctx, ops)).To(Succeed())
			}
			reportReload(t, r.Client, db, "ActionFailed")
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Components["db"]).To(Equal(saved))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			if expired {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				g.Expect(failed).To(BeNil())
			} else {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
				g.Expect(failed).NotTo(BeNil())
				g.Expect(failed.Message).To(Equal("reconfigure failed: db: " + saved.Message))
			}
			checkReloadQueueCleanup(t, r, cluster, ops)
		})
	}
	t.Run("timeout during recovery preserves the original failure", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, cluster, ops := startReload(t, ptr.To(int32(30)), db)
		reportReload(t, r.Client, db, "ActionFailed")
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
		saved := ops.Status.Components["db"]
		g.Expect(saved.Message).To(ContainSubstring("reload ActionFailed"))
		ops.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
		g.Expect(r.Status().Update(ctx, ops)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsAbortedPhase)
		g.Expect(ops.Status.Components["db"]).To(Equal(saved))
		condition := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeAborted)
		g.Expect(condition).NotTo(BeNil())
		g.Expect(condition.Message).To(ContainSubstring("timeoutSeconds"))
		g.Expect(condition.Message).NotTo(ContainSubstring("reload ActionFailed"))
		checkReloadQueueCleanup(t, r, cluster, ops)
	})
}
