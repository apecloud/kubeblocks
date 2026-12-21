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

package dataprotection

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	vsv1 "github.com/kubernetes-csi/external-snapshotter/client/v6/apis/volumesnapshot/v1"
	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/workqueue"
	"k8s.io/utils/clock"
	"k8s.io/utils/pointer"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/event"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	dpbackup "github.com/apecloud/kubeblocks/pkg/dataprotection/backup"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	dputils "github.com/apecloud/kubeblocks/pkg/dataprotection/utils"
	"github.com/apecloud/kubeblocks/pkg/generics"
	"github.com/apecloud/kubeblocks/pkg/testutil"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testdp "github.com/apecloud/kubeblocks/pkg/testutil/dataprotection"
	testk8s "github.com/apecloud/kubeblocks/pkg/testutil/k8s"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

type getErrorClient struct {
	client.Client
}

func (c *getErrorClient) Get(context.Context, client.ObjectKey, client.Object, ...client.GetOption) error {
	return fmt.Errorf("get failed")
}

type statusPatchCountingClient struct {
	client.Client
	statusPatchCount int
	statusPatchErr   error
}

func (c *statusPatchCountingClient) Status() client.SubResourceWriter {
	return &statusPatchCountingWriter{
		SubResourceWriter: c.Client.Status(),
		count:             &c.statusPatchCount,
		patchErr:          c.statusPatchErr,
	}
}

type statusPatchCountingWriter struct {
	client.SubResourceWriter
	count    *int
	patchErr error
}

func (w *statusPatchCountingWriter) Patch(
	ctx context.Context,
	obj client.Object,
	patch client.Patch,
	opts ...client.SubResourcePatchOption,
) error {
	(*w.count)++
	if w.patchErr != nil {
		return w.patchErr
	}
	return w.SubResourceWriter.Patch(ctx, obj, patch, opts...)
}

func TestDeleteBackupFilesRecordsTerminatingNamespaceBlockerWithoutStoppingRetry(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(batchv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(dpv1alpha1.AddToScheme(scheme)).To(Succeed())

	now := metav1.Now()
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:              "terminating-backup",
		DeletionTimestamp: &now,
		Finalizers:        []string{"test.kubeblocks.io/finalizer"},
	}}
	backup := &dpv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "backup",
			Namespace:         namespace.Name,
			UID:               types.UID("backup-uid"),
			DeletionTimestamp: &now,
			Finalizers:        []string{dptypes.DataProtectionFinalizerName},
		},
		Spec: dpv1alpha1.BackupSpec{DeletionPolicy: dpv1alpha1.BackupDeletionPolicyDelete},
		Status: dpv1alpha1.BackupStatus{
			Phase:          dpv1alpha1.BackupPhaseDeleting,
			FailureReason:  "backup execution failed",
			BackupRepoName: "repo",
			Path:           "/backups/backup",
		},
	}
	repo := &dpv1alpha1.BackupRepo{ObjectMeta: metav1.ObjectMeta{Name: backup.Status.BackupRepoName}}
	baseClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&dpv1alpha1.Backup{}).
		WithObjects(namespace, backup, repo).
		Build()
	countingClient := &statusPatchCountingClient{Client: baseClient}
	reconciler := &BackupReconciler{Client: countingClient, Scheme: scheme}
	reqCtx := intctrlutil.RequestCtx{Ctx: context.Background()}

	_, err := reconciler.deleteBackupFiles(reqCtx, backup.DeepCopy())
	var terminatingErr *backupNamespaceTerminatingError
	g.Expect(errors.As(err, &terminatingErr)).To(BeTrue())
	g.Expect(err.Error()).To(ContainSubstring("is terminating; cannot create worker resources to delete backup files"))
	g.Expect(countingClient.statusPatchCount).To(Equal(1))

	stored := &dpv1alpha1.Backup{}
	g.Expect(baseClient.Get(reqCtx.Ctx, client.ObjectKeyFromObject(backup), stored)).To(Succeed())
	g.Expect(stored.Status.FailureReason).To(Equal("backup execution failed"))
	g.Expect(stored.Status.DeletionFailureReason).To(Equal(err.Error()))
	g.Expect(controllerutil.ContainsFinalizer(stored, dptypes.DataProtectionFinalizerName)).To(BeTrue())

	jobs := &batchv1.JobList{}
	g.Expect(baseClient.List(reqCtx.Ctx, jobs, client.InNamespace(namespace.Name))).To(Succeed())
	g.Expect(jobs.Items).To(BeEmpty())
	serviceAccounts := &corev1.ServiceAccountList{}
	g.Expect(baseClient.List(reqCtx.Ctx, serviceAccounts, client.InNamespace(namespace.Name))).To(Succeed())
	g.Expect(serviceAccounts.Items).To(BeEmpty())
	roleBindings := &rbacv1.RoleBindingList{}
	g.Expect(baseClient.List(reqCtx.Ctx, roleBindings, client.InNamespace(namespace.Name))).To(Succeed())
	g.Expect(roleBindings.Items).To(BeEmpty())

	_, err = reconciler.deleteBackupFiles(reqCtx, stored.DeepCopy())
	g.Expect(errors.As(err, &terminatingErr)).To(BeTrue())
	g.Expect(countingClient.statusPatchCount).To(Equal(1))
}

func TestDeleteBackupFilesDoesNotRecordOrdinaryDeletingError(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(batchv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(dpv1alpha1.AddToScheme(scheme)).To(Succeed())

	backup := &dpv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{
		Name:       "backup",
		Namespace:  "default",
		UID:        types.UID("backup-uid"),
		Finalizers: []string{dptypes.DataProtectionFinalizerName},
	}}
	baseClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&dpv1alpha1.Backup{}).
		WithObjects(backup).
		Build()
	countingClient := &statusPatchCountingClient{Client: baseClient}
	reconciler := &BackupReconciler{
		Client: &getErrorClient{Client: countingClient},
		Scheme: scheme,
	}

	_, err := reconciler.deleteBackupFiles(intctrlutil.RequestCtx{Ctx: context.Background()}, backup.DeepCopy())
	g.Expect(err).To(MatchError("get failed"))
	g.Expect(countingClient.statusPatchCount).To(Equal(0))
	g.Expect(backup.Status.FailureReason).To(BeEmpty())
	g.Expect(backup.Status.DeletionFailureReason).To(BeEmpty())
}

func TestDeleteBackupFilesReturnsStatusPatchError(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(batchv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(dpv1alpha1.AddToScheme(scheme)).To(Succeed())

	now := metav1.Now()
	namespace := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{
		Name:              "terminating-backup",
		DeletionTimestamp: &now,
		Finalizers:        []string{"test.kubeblocks.io/finalizer"},
	}}
	backup := &dpv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "backup",
			Namespace:  namespace.Name,
			UID:        types.UID("backup-uid"),
			Finalizers: []string{dptypes.DataProtectionFinalizerName},
		},
		Status: dpv1alpha1.BackupStatus{
			Phase:          dpv1alpha1.BackupPhaseDeleting,
			BackupRepoName: "repo",
			Path:           "/backups/backup",
		},
	}
	repo := &dpv1alpha1.BackupRepo{ObjectMeta: metav1.ObjectMeta{Name: backup.Status.BackupRepoName}}
	baseClient := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&dpv1alpha1.Backup{}).
		WithObjects(namespace, backup, repo).
		Build()
	patchErr := errors.New("status patch failed")
	countingClient := &statusPatchCountingClient{Client: baseClient, statusPatchErr: patchErr}
	reconciler := &BackupReconciler{Client: countingClient, Scheme: scheme}

	_, err := reconciler.deleteBackupFiles(intctrlutil.RequestCtx{Ctx: context.Background()}, backup.DeepCopy())
	g.Expect(err).To(MatchError(patchErr))
	g.Expect(countingClient.statusPatchCount).To(Equal(1))

	stored := &dpv1alpha1.Backup{}
	g.Expect(baseClient.Get(context.Background(), client.ObjectKeyFromObject(backup), stored)).To(Succeed())
	g.Expect(stored.Status.FailureReason).To(BeEmpty())
	g.Expect(stored.Status.DeletionFailureReason).To(BeEmpty())
}

func TestSyncJobActions(t *testing.T) {
	tests := []struct {
		name           string
		jobConditions  []batchv1.JobConditionType
		podPhases      []corev1.PodPhase
		notApplicable  bool
		getError       bool
		waiting        bool
		failed         bool
		expectedAction []dpv1alpha1.ActionPhase
	}{
		{
			name:          "no actions",
			notApplicable: true,
		},
		{
			name:          "job get error",
			jobConditions: []batchv1.JobConditionType{""},
			getError:      true,
		},
		{
			name:           "all jobs completed",
			jobConditions:  []batchv1.JobConditionType{batchv1.JobComplete, batchv1.JobComplete},
			expectedAction: []dpv1alpha1.ActionPhase{dpv1alpha1.ActionPhaseCompleted, dpv1alpha1.ActionPhaseCompleted},
		},
		{
			name:           "one job has a running pod",
			jobConditions:  []batchv1.JobConditionType{batchv1.JobComplete, ""},
			podPhases:      []corev1.PodPhase{"", corev1.PodRunning},
			waiting:        true,
			expectedAction: []dpv1alpha1.ActionPhase{dpv1alpha1.ActionPhaseCompleted, dpv1alpha1.ActionPhaseRunning},
		},
		{
			name:           "job has a succeeded pod",
			jobConditions:  []batchv1.JobConditionType{""},
			podPhases:      []corev1.PodPhase{corev1.PodSucceeded},
			waiting:        true,
			expectedAction: []dpv1alpha1.ActionPhase{dpv1alpha1.ActionPhaseRunning},
		},
		{
			name:          "job has a pending pod",
			jobConditions: []batchv1.JobConditionType{""},
			podPhases:     []corev1.PodPhase{corev1.PodPending},
			notApplicable: true,
		},
		{
			name:          "job has no pod",
			jobConditions: []batchv1.JobConditionType{""},
			notApplicable: true,
		},
		{
			name:           "job failed",
			jobConditions:  []batchv1.JobConditionType{batchv1.JobFailed},
			failed:         true,
			expectedAction: []dpv1alpha1.ActionPhase{dpv1alpha1.ActionPhaseFailed},
		},
		{
			name:           "one job failed while another is running",
			jobConditions:  []batchv1.JobConditionType{batchv1.JobFailed, ""},
			podPhases:      []corev1.PodPhase{"", corev1.PodRunning},
			waiting:        true,
			failed:         true,
			expectedAction: []dpv1alpha1.ActionPhase{dpv1alpha1.ActionPhaseFailed, dpv1alpha1.ActionPhaseRunning},
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			testScheme := runtime.NewScheme()
			g.Expect(batchv1.AddToScheme(testScheme)).To(Succeed())
			g.Expect(corev1.AddToScheme(testScheme)).To(Succeed())

			backup := &dpv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "backup"}}
			objects := make([]client.Object, 0, len(tt.jobConditions))
			for i, conditionType := range tt.jobConditions {
				jobName := fmt.Sprintf("job-%d", i)
				job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
					Namespace:         backup.Namespace,
					Name:              jobName,
					UID:               types.UID(jobName),
					CreationTimestamp: metav1.Now(),
					Labels:            map[string]string{dptypes.BackupNameLabelKey: backup.Name},
				}}
				if conditionType != "" {
					job.Status.Conditions = []batchv1.JobCondition{{
						Type:    conditionType,
						Status:  corev1.ConditionTrue,
						Reason:  "reason",
						Message: "message",
					}}
				}
				objects = append(objects, job)
				if i < len(tt.podPhases) && tt.podPhases[i] != "" {
					objects = append(objects, &corev1.Pod{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: job.Namespace,
							Name:      jobName + "-pod",
							Labels:    map[string]string{"job-name": jobName},
							OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
								job, batchv1.SchemeGroupVersion.WithKind(constant.JobKind))},
						},
						Status: corev1.PodStatus{Phase: tt.podPhases[i]},
					})
				}
				backup.Status.Actions = append(backup.Status.Actions, dpv1alpha1.ActionStatus{
					Name: jobName,
					ObjectRef: &corev1.ObjectReference{
						APIVersion: batchv1.SchemeGroupVersion.String(),
						Kind:       constant.JobKind,
						Namespace:  job.Namespace,
						Name:       job.Name,
						UID:        job.UID,
					},
				})
			}

			var cli client.Client = fake.NewClientBuilder().WithScheme(testScheme).WithObjects(objects...).Build()
			if tt.getError {
				cli = &getErrorClient{Client: cli}
			}
			reconciler := &BackupReconciler{
				Client: cli,
				clock:  clock.RealClock{},
			}
			targetErr := fmt.Errorf("target unavailable")
			waiting, failed, err := reconciler.syncJobActions(context.Background(), backup, targetErr)
			if tt.notApplicable {
				g.Expect(err).To(MatchError(targetErr))
				return
			}
			if tt.getError {
				g.Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeRequeue)).To(BeTrue())
				return
			}
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(waiting).To(Equal(tt.waiting))
			g.Expect(failed).To(Equal(tt.failed))
			for i := range backup.Status.Actions {
				actionStatus := backup.Status.Actions[i]
				g.Expect(actionStatus.Phase).To(Equal(tt.expectedAction[i]))
				g.Expect(actionStatus.StartTimestamp).NotTo(BeNil())
				if actionStatus.Phase == dpv1alpha1.ActionPhaseRunning {
					g.Expect(actionStatus.CompletionTimestamp).To(BeNil())
				} else {
					g.Expect(actionStatus.CompletionTimestamp).NotTo(BeNil())
				}
			}
		})
	}
}

var _ = Describe("Backup Controller test", func() {
	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		// delete rest mocked objects
		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}

		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ClusterSignature, true, inNS, ml)
		testapps.ClearResources(&testCtx, generics.PodSignature, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupScheduleSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupRepoSignature, true, ml)

		// wait all backups to be deleted, otherwise the controller maybe create
		// job to delete the backup between the ClearResources function delete
		// the job and get the job list, resulting the ClearResources panic.
		Eventually(testapps.List(&testCtx, generics.BackupSignature, inNS)).Should(HaveLen(0))

		testapps.ClearResources(&testCtx, generics.SecretSignature, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupPolicySignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.JobSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeClaimSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ActionSetSignature, true, ml)
		testapps.ClearResources(&testCtx, generics.StorageClassSignature, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeSignature, true, ml)
		testapps.ClearResources(&testCtx, generics.StorageProviderSignature, ml)
		testapps.ClearResources(&testCtx, generics.VolumeSnapshotClassSignature, ml)
	}

	var clusterInfo *testdp.BackupClusterInfo

	BeforeEach(func() {
		cleanEnv()
		clusterInfo = testdp.NewFakeCluster(&testCtx)
	})

	AfterEach(func() {
		cleanEnv()
	})

	Context("backup annotations", func() {
		It("records cluster snapshot and encrypted system account secrets", func() {
			cluster := clusterInfo.Cluster
			cluster.Annotations = map[string]string{
				constant.OpsRequestAnnotationKey:        "removed",
				corev1.LastAppliedConfigAnnotation:      "removed",
				"dataprotection.kubeblocks.io/retained": "true",
			}

			labels := constant.GetClusterLabels(cluster.Name)
			componentLabels := constant.GetCompLabels(cluster.Name, testdp.ComponentName)
			componentLabels[constant.SystemAccountLabelKey] = "admin"
			shardingLabels := constant.GetClusterLabels(cluster.Name, map[string]string{
				constant.KBAppShardingNameLabelKey: "shard",
			})
			componentSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: cluster.Namespace,
					Name:      "component-account",
					Labels:    componentLabels,
				},
				Data: map[string][]byte{
					constant.AccountNameForSecret:   []byte("admin"),
					constant.AccountPasswdForSecret: []byte("component-password"),
				},
			}
			shardingSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: cluster.Namespace,
					Name:      fmt.Sprintf("%s-%s-%s", cluster.Name, "shard", "root"),
					Labels:    shardingLabels,
				},
				Data: map[string][]byte{
					constant.AccountNameForSecret:   []byte("root"),
					constant.AccountPasswdForSecret: []byte("sharding-password"),
				},
			}
			ignoredSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: cluster.Namespace,
					Name:      "not-system-account",
					Labels:    labels,
				},
				Data: map[string][]byte{
					constant.AccountNameForSecret: []byte("ignored"),
				},
			}
			ordinarySecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: cluster.Namespace,
					Name:      "ordinary-credentials",
					Labels:    constant.GetCompLabels(cluster.Name, testdp.ComponentName),
				},
				Data: map[string][]byte{
					constant.AccountNameForSecret:   []byte("ordinary"),
					constant.AccountPasswdForSecret: []byte("ordinary-password"),
				},
			}
			ordinaryShardingSecret := &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: cluster.Namespace,
					Name:      "ordinary-sharding-credentials",
					Labels:    constant.GetClusterLabels(cluster.Name, map[string]string{constant.KBAppShardingNameLabelKey: "shard"}),
				},
				Data: map[string][]byte{
					constant.AccountNameForSecret:   []byte("ordinary-shard"),
					constant.AccountPasswdForSecret: []byte("ordinary-sharding-password"),
				},
			}
			Expect(testCtx.CreateObj(ctx, componentSecret)).Should(Succeed())
			Expect(testCtx.CreateObj(ctx, shardingSecret)).Should(Succeed())
			Expect(testCtx.CreateObj(ctx, ignoredSecret)).Should(Succeed())
			Expect(testCtx.CreateObj(ctx, ordinarySecret)).Should(Succeed())
			Expect(testCtx.CreateObj(ctx, ordinaryShardingSecret)).Should(Succeed())

			backup := &dpv1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:   cluster.Namespace,
					Name:        "annotation-backup",
					Annotations: map[string]string{},
				},
			}
			request := &dpbackup.Request{
				RequestCtx: intctrlutil.RequestCtx{Ctx: ctx},
				Client:     k8sClient,
				Backup:     backup,
			}

			Expect(setClusterSnapshotAnnotation(request, cluster)).Should(Succeed())
			Expect(backup.Annotations[constant.ClusterSnapshotAnnotationKey]).To(ContainSubstring(`"name":"` + cluster.Name + `"`))
			Expect(backup.Annotations[constant.ClusterSnapshotAnnotationKey]).To(ContainSubstring(`"dataprotection.kubeblocks.io/retained":"true"`))
			Expect(backup.Annotations[constant.ClusterSnapshotAnnotationKey]).NotTo(ContainSubstring(constant.OpsRequestAnnotationKey))
			Expect(backup.Annotations[constant.ClusterSnapshotAnnotationKey]).NotTo(ContainSubstring(corev1.LastAppliedConfigAnnotation))

			Expect(setEncryptedSystemAccountsAnnotation(request, cluster)).Should(Succeed())
			accounts := map[string]map[string]string{}
			Expect(json.Unmarshal([]byte(backup.Annotations[constant.EncryptedSystemAccountsAnnotationKey]), &accounts)).Should(Succeed())
			Expect(accounts).To(HaveKey(testdp.ComponentName))
			Expect(accounts[testdp.ComponentName]).To(HaveKey("admin"))
			Expect(accounts[testdp.ComponentName]).NotTo(HaveKey("ordinary"))
			Expect(accounts).To(HaveKey("shard"))
			Expect(accounts["shard"]).To(HaveKey("root"))
			Expect(accounts["shard"]).NotTo(HaveKey("ordinary-shard"))
			Expect(accounts).NotTo(HaveKey(""))
		})
	})

	Context("continuous backup validation", func() {
		It("validates schedule ownership and waits for creating clusters", func() {
			scheme := runtime.NewScheme()
			Expect(kbappsv1.AddToScheme(scheme)).Should(Succeed())
			Expect(dpv1alpha1.AddToScheme(scheme)).Should(Succeed())

			backup := &dpv1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Name:      "continuous-backup",
					Labels: map[string]string{
						constant.AppInstanceLabelKey: "cluster",
					},
				},
			}
			creatingCluster := &kbappsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: "default",
					Name:      "cluster",
				},
				Status: kbappsv1.ClusterStatus{
					Phase: kbappsv1.CreatingClusterPhase,
				},
			}
			reqCtx := intctrlutil.RequestCtx{Ctx: context.Background()}
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(creatingCluster).Build()

			Expect(clusterIsCreating(reqCtx, backup, cli)).To(BeTrue())
			Expect(validateContinuousBackup(backup, reqCtx, cli)).ShouldNot(Succeed())

			readyCluster := creatingCluster.DeepCopy()
			readyCluster.Status.Phase = kbappsv1.RunningClusterPhase
			backup.Labels[dptypes.BackupScheduleLabelKey] = "schedule"
			failedSchedule := &dpv1alpha1.BackupSchedule{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: backup.Namespace,
					Name:      "schedule",
				},
				Status: dpv1alpha1.BackupScheduleStatus{
					Phase: dpv1alpha1.BackupSchedulePhaseFailed,
				},
			}
			cli = fake.NewClientBuilder().WithScheme(scheme).WithObjects(readyCluster, failedSchedule).Build()

			Expect(clusterIsCreating(reqCtx, backup, cli)).To(BeFalse())
			Expect(validateContinuousBackup(backup, reqCtx, cli)).ShouldNot(Succeed())

			availableSchedule := failedSchedule.DeepCopy()
			availableSchedule.Status.Phase = dpv1alpha1.BackupSchedulePhaseAvailable
			cli = fake.NewClientBuilder().WithScheme(scheme).WithObjects(readyCluster, availableSchedule).Build()

			Expect(validateContinuousBackup(backup, reqCtx, cli)).Should(Succeed())
		})
	})

	When("with default settings", func() {
		var (
			actionSet    *dpv1alpha1.ActionSet
			incActionSet *dpv1alpha1.ActionSet
			backupPolicy *dpv1alpha1.BackupPolicy
			repoPVCName  string
			cluster      *kbappsv1.Cluster
			pvcName      string
			targetPod    *corev1.Pod
		)

		BeforeEach(func() {
			By("creating actionSets")
			actionSet = testdp.NewFakeActionSet(&testCtx, nil)
			incActionSet = testdp.NewFakeIncActionSet(&testCtx)

			By("creating storage provider")
			_ = testdp.NewFakeStorageProvider(&testCtx, nil)

			By("creating backup repo")
			_, repoPVCName = testdp.NewFakeBackupRepo(&testCtx, nil)

			By("creating a backupPolicy from actionSets: " + actionSet.Name + ", " + incActionSet.Name)
			backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, nil)

			cluster = clusterInfo.Cluster
			pvcName = clusterInfo.TargetPVC
			targetPod = clusterInfo.TargetPod
		})

		Context("creates a backup", func() {
			var (
				backupKey types.NamespacedName
				backup    *dpv1alpha1.Backup
			)

			getJobKey := func() client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, dpbackup.BackupDataJobNamePrefix+"-0"),
					Namespace: backup.Namespace,
				}
			}

			BeforeEach(func() {
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName) //nolint:goconst
				backup = testdp.NewFakeBackup(&testCtx, nil)
				backupKey = client.ObjectKeyFromObject(backup)
			})

			It("should succeed after job completes", func() {
				By("check backup status")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.PersistentVolumeClaimName).Should(Equal(repoPVCName))
					g.Expect(fetched.Status.Path).Should(Equal(dpbackup.BuildBaseBackupPath(fetched, "", backupPolicy.Spec.PathPrefix)))
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Annotations[constant.EncryptedSystemAccountsAnnotationKey]).ShouldNot(BeEmpty())
				})).Should(Succeed())

				By("check backup job's nodeName equals pod's nodeName")
				Eventually(testapps.CheckObj(&testCtx, getJobKey(), func(g Gomega, fetched *batchv1.Job) {
					g.Expect(fetched.Spec.Template.Spec.NodeSelector[corev1.LabelHostname]).To(Equal(targetPod.Spec.NodeName))
					// image should be expanded by env
					g.Expect(fetched.Spec.Template.Spec.Containers[0].Image).Should(ContainSubstring(testdp.ImageTag))
					g.Expect(fetched.Spec.Template.Spec.ServiceAccountName).Should(Equal(viper.GetString(dptypes.CfgKeyWorkerServiceAccountName)))
				})).Should(Succeed())

				testdp.PatchK8sJobStatus(&testCtx, getJobKey(), batchv1.JobComplete)

				By("backup job should have completed")
				Eventually(testapps.CheckObj(&testCtx, getJobKey(), func(g Gomega, fetched *batchv1.Job) {
					_, finishedType, _ := dputils.IsJobFinished(fetched)
					g.Expect(fetched.Labels[constant.AppManagedByLabelKey]).Should(Equal(dptypes.AppName))
					g.Expect(finishedType).To(Equal(batchv1.JobComplete))
				})).Should(Succeed())

				By("backup should have completed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
					g.Expect(fetched.Labels[dptypes.ClusterUIDLabelKey]).Should(Equal(string(cluster.UID)))
					g.Expect(fetched.Labels[constant.AppInstanceLabelKey]).Should(Equal(testdp.ClusterName))
					g.Expect(fetched.Labels[constant.KBAppComponentLabelKey]).Should(Equal(testdp.ComponentName))
					g.Expect(fetched.Labels[constant.AppManagedByLabelKey]).Should(Equal(dptypes.AppName))
					g.Expect(fetched.Annotations[constant.ClusterSnapshotAnnotationKey]).ShouldNot(BeEmpty())
				})).Should(Succeed())

				By("backup job should be deleted after backup completed")
				Eventually(testapps.CheckObjExists(&testCtx, getJobKey(), &batchv1.Job{}, false)).Should(Succeed())
			})

			It("should succeed when the target pod disappears after the job completes", func() {
				By("wait for the backup job to be created")
				Eventually(testapps.CheckObjExists(&testCtx, getJobKey(), &batchv1.Job{}, true)).Should(Succeed())

				By("pause backup reconciliation before completing the job")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
					if fetched.Annotations == nil {
						fetched.Annotations = map[string]string{}
					}
					fetched.Annotations[dptypes.SkipReconciliationAnnotationKey] = "true"
				})).Should(Succeed())
				Consistently(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				}), time.Second).Should(Succeed())

				testdp.PatchK8sJobStatus(&testCtx, getJobKey(), batchv1.JobComplete)
				Consistently(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				}), time.Second).Should(Succeed())

				By("delete the selected target pod before the job result is observed")
				Expect(k8sClient.Delete(ctx, targetPod)).Should(Succeed())
				Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(targetPod), &corev1.Pod{}, false)).Should(Succeed())

				By("resume backup reconciliation")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
					delete(fetched.Annotations, dptypes.SkipReconciliationAnnotationKey)
				})).Should(Succeed())

				By("expect the completed job to win over the missing target pod")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
				})).Should(Succeed())
			})

			It("should fail when the target disappears and the backup job pod is pending", func() {
				By("wait for the backup job to be created")
				job := &batchv1.Job{}
				Eventually(func() error {
					return k8sClient.Get(ctx, getJobKey(), job)
				}).Should(Succeed())

				By("pause backup reconciliation")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
					if fetched.Annotations == nil {
						fetched.Annotations = map[string]string{}
					}
					fetched.Annotations[dptypes.SkipReconciliationAnnotationKey] = "true"
				})).Should(Succeed())

				By("create a pending pod owned by the backup job")
				jobPod := &corev1.Pod{
					ObjectMeta: metav1.ObjectMeta{
						Name:      job.Name + "-retry",
						Namespace: job.Namespace,
						Labels: map[string]string{
							"job-name":                      job.Name,
							constant.AppManagedByLabelKey:   dptypes.AppName,
							dptypes.BackupNameLabelKey:      backup.Name,
							dptypes.BackupNamespaceLabelKey: backup.Namespace,
						},
						OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
							job, batchv1.SchemeGroupVersion.WithKind(constant.JobKind))},
					},
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{Name: "backup", Image: testapps.ApeCloudMySQLImage}},
						Volumes: []corev1.Volume{{
							Name: "data",
							VolumeSource: corev1.VolumeSource{PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
								ClaimName: pvcName,
							}},
						}},
						RestartPolicy: corev1.RestartPolicyNever,
					},
				}
				Expect(testCtx.CreateObj(ctx, jobPod)).Should(Succeed())
				Expect(testapps.ChangeObjStatus(&testCtx, jobPod, func() {
					jobPod.Status.Phase = corev1.PodPending
				})).Should(Succeed())

				By("delete the selected target pod and request PVC deletion")
				Expect(k8sClient.Delete(ctx, targetPod)).Should(Succeed())
				targetPVC := &corev1.PersistentVolumeClaim{}
				Expect(k8sClient.Get(ctx, client.ObjectKey{Namespace: targetPod.Namespace, Name: pvcName}, targetPVC)).Should(Succeed())
				Expect(k8sClient.Delete(ctx, targetPVC)).Should(Succeed())
				Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(targetPod), &corev1.Pod{}, false)).Should(Succeed())

				By("resume backup reconciliation")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
					delete(fetched.Annotations, dptypes.SkipReconciliationAnnotationKey)
				})).Should(Succeed())

				By("expect the pending job pod not to hide the missing target")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			It("should fail after job fails", func() {
				By("wait for the backup job to be created")
				Eventually(testapps.CheckObjExists(&testCtx, getJobKey(), &batchv1.Job{}, true)).Should(Succeed())

				By("pause backup reconciliation before failing the job")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
					if fetched.Annotations == nil {
						fetched.Annotations = map[string]string{}
					}
					fetched.Annotations[dptypes.SkipReconciliationAnnotationKey] = "true"
				})).Should(Succeed())

				testdp.PatchK8sJobStatus(&testCtx, getJobKey(), batchv1.JobFailed)
				Expect(k8sClient.Delete(ctx, targetPod)).Should(Succeed())
				Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(targetPod), &corev1.Pod{}, false)).Should(Succeed())

				By("check backup job failed")
				Eventually(testapps.CheckObj(&testCtx, getJobKey(), func(g Gomega, fetched *batchv1.Job) {
					_, finishedType, _ := dputils.IsJobFinished(fetched)
					g.Expect(finishedType).To(Equal(batchv1.JobFailed))
				})).Should(Succeed())

				By("resume reconciliation without the target pod")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
					delete(fetched.Annotations, dptypes.SkipReconciliationAnnotationKey)
				})).Should(Succeed())

				By("check backup failed from the persisted job status")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(fetched.Status.Actions).To(HaveLen(1))
					g.Expect(fetched.Status.Actions[0].Phase).To(Equal(dpv1alpha1.ActionPhaseFailed))
				})).Should(Succeed())
			})

			It("should skip reconciliation if skipReconciliation annotation is set", func() {
				By("set skipReconciliation annotation")
				bp := testdp.NewBackupFactory(testCtx.DefaultNamespace, "skip-reconciliation").
					WithRandomName().AddAnnotations(dptypes.SkipReconciliationAnnotationKey, "true").
					SetBackupPolicyName(testdp.BackupPolicyName).
					SetBackupMethod(testdp.BackupMethodName).
					Create(&testCtx).GetObject()
				By("check backup skip reconciliation")
				_, err := (&BackupReconciler{
					Client:   k8sClient,
					Scheme:   k8sManager.GetScheme(),
					Recorder: k8sManager.GetEventRecorderFor("backup-mock-controller"),
				}).Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bp)})
				Expect(err).NotTo(HaveOccurred())
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(bp), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(BeEmpty())
				})).Should(Succeed())
			})
		})

		Context("create an invalid backup", func() {
			It("should fail if backupPolicy is not found", func() {
				By("creating a backup using a not found backupPolicy")
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupPolicyName = "not-found"
				})
				backupKey := client.ObjectKeyFromObject(backup)

				By("check backup failed and its expiration when retentionPeriod is not set")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(fetched.Status.Expiration).Should(BeNil())
				})).Should(Succeed())
			})
		})

		Context("creates a backup with retentionPeriod", func() {
			const defaultRetentionPeriod = "7h"

			It("create a valid backup", func() {
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.RetentionPeriod = defaultRetentionPeriod
				})
				backupKey := client.ObjectKeyFromObject(backup)

				getJobKey := func() client.ObjectKey {
					return client.ObjectKey{
						Name:      dpbackup.GenerateBackupJobName(backup, dpbackup.BackupDataJobNamePrefix+"-0"),
						Namespace: backup.Namespace,
					}
				}

				By("check backup expiration is set by start time when backup is running")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Status.Expiration.Second()).Should(Equal(fetched.Status.StartTimestamp.Add(time.Hour).Second()))
				})).Should(Succeed())

				testdp.PatchK8sJobStatus(&testCtx, getJobKey(), batchv1.JobComplete)

				By("check backup expiration is updated by completion time when backup is completed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
					g.Expect(fetched.Status.CompletionTimestamp).ShouldNot(BeNil())
					g.Expect(fetched.Status.Expiration.Second()).Should(Equal(fetched.Status.CompletionTimestamp.Add(time.Hour).Second()))
				})).Should(Succeed())
			})

			It("create an invalid backup", func() {
				By("creating a backup using a not found backupPolicy")
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupPolicyName = "not-found"
					backup.Spec.RetentionPeriod = defaultRetentionPeriod
				})
				backupKey := client.ObjectKeyFromObject(backup)

				By("check backup failed and its expiration is set")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(fetched.Status.Expiration).ShouldNot(BeNil())
				})).Should(Succeed())
			})

			It("creates a backup with backupMethod and target", func() {
				By("Set backupMethod's target")
				Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupMethods[0].Target = &dpv1alpha1.BackupTarget{
						PodSelector: &dpv1alpha1.PodSelector{
							LabelSelector: &metav1.LabelSelector{
								MatchLabels: map[string]string{
									constant.AppInstanceLabelKey:    testdp.ClusterName,
									constant.KBAppComponentLabelKey: testdp.ComponentName,
									constant.RoleLabelKey:           testapps.Follower,
								},
							},
						},
					}
				})).Should(Succeed())
				By("check targets pod")
				reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
				targets, err := GetTargetPods(reqCtx, k8sClient, nil, backupPolicy, backupPolicy.Spec.BackupMethods[0].Target, dpv1alpha1.BackupTypeFull)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(targets).Should(HaveLen(1))
				Expect(targets[0].Name).Should(Equal(testdp.ClusterName + "-" + testdp.ComponentName + "-1"))
			})

			It("create a backup with backupMethod and podSelection strategy is All", func() {
				By("Set backupMethod's target and podSelection strategy to All")
				Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupMethods[0].Target = &dpv1alpha1.BackupTarget{
						PodSelector: &dpv1alpha1.PodSelector{
							LabelSelector: &metav1.LabelSelector{
								MatchLabels: map[string]string{
									constant.AppInstanceLabelKey:    testdp.ClusterName,
									constant.KBAppComponentLabelKey: testdp.ComponentName,
								},
							},
							Strategy: dpv1alpha1.PodSelectionStrategyAll,
						},
					}
				})).Should(Succeed())
				By("check targets pod")
				reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
				targets, err := GetTargetPods(reqCtx, k8sClient, nil, backupPolicy, backupPolicy.Spec.BackupMethods[0].Target, dpv1alpha1.BackupTypeFull)
				Expect(err).ShouldNot(HaveOccurred())
				Expect(targets).Should(HaveLen(2))
				By("create a backup")
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.RetentionPeriod = defaultRetentionPeriod
				})
				getJobKey := func(index int) client.ObjectKey {
					return client.ObjectKey{
						Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%d", dpbackup.BackupDataJobNamePrefix, index)),
						Namespace: backup.Namespace,
					}
				}
				By("mock jobs are completed and backup should be completed")
				testdp.PatchK8sJobStatus(&testCtx, getJobKey(0), batchv1.JobComplete)
				testdp.PatchK8sJobStatus(&testCtx, getJobKey(1), batchv1.JobComplete)
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
					g.Expect(fetched.Status.CompletionTimestamp).ShouldNot(BeNil())
					g.Expect(fetched.Status.Expiration.Second()).Should(Equal(fetched.Status.CompletionTimestamp.Add(time.Hour).Second()))
				})).Should(Succeed())
			})
		})

		It("create a backup with backupMethod and multi targets", func() {
			By("Set backupMethod's targets")
			Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
				podSelector := &dpv1alpha1.PodSelector{
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
						},
					},
					Strategy: dpv1alpha1.PodSelectionStrategyAny,
				}
				backupPolicy.Spec.BackupMethods[0].Targets = []dpv1alpha1.BackupTarget{
					{Name: testdp.ComponentName + "-0", PodSelector: podSelector},
					{Name: testdp.ComponentName + "-1", PodSelector: podSelector},
				}
			})).Should(Succeed())
			By("check targets pod")
			targets := backupPolicy.Spec.BackupMethods[0].Targets
			reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
			targetPods, err := GetTargetPods(reqCtx, k8sClient, nil, backupPolicy, &targets[0], dpv1alpha1.BackupTypeFull)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(targetPods).Should(HaveLen(1))
			By("create a backup")
			backup := testdp.NewFakeBackup(&testCtx, nil)
			backupKey := client.ObjectKeyFromObject(backup)
			getJobKey := func(targetName string) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targetName)),
					Namespace: backup.Namespace,
				}
			}
			By("check the complete action plan is persisted")
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				g.Expect(fetched.Status.Actions).To(HaveLen(2))
				g.Expect([]string{fetched.Status.Actions[0].Name, fetched.Status.Actions[1].Name}).To(ConsistOf(
					fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targets[0].Name),
					fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targets[1].Name),
				))
				for _, actionStatus := range fetched.Status.Actions {
					g.Expect(actionStatus.ObjectRef).ShouldNot(BeNil())
					g.Expect(actionStatus.ObjectRef.APIVersion).Should(Equal(batchv1.SchemeGroupVersion.String()))
					g.Expect(actionStatus.ObjectRef.Kind).Should(Equal(constant.JobKind))
					g.Expect(actionStatus.ObjectRef.Namespace).Should(Equal(backup.Namespace))
					g.Expect(actionStatus.ObjectRef.Name).Should(Equal(dpbackup.GenerateBackupJobName(backup, actionStatus.Name)))
				}
			})).Should(Succeed())
			By("mock backup jobs to completed and backup should be completed")
			testdp.PatchK8sJobStatus(&testCtx, getJobKey(targets[0].Name), batchv1.JobComplete)
			testdp.PatchK8sJobStatus(&testCtx, getJobKey(targets[1].Name), batchv1.JobComplete)
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
			})).Should(Succeed())
		})

		It("completes a multi-target backup from persisted job object refs", func() {
			By("Set backupMethod's targets")
			Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
				podSelector := &dpv1alpha1.PodSelector{
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
						},
					},
					Strategy: dpv1alpha1.PodSelectionStrategyAll,
				}
				backupPolicy.Spec.BackupMethods[0].Targets = []dpv1alpha1.BackupTarget{
					{Name: testdp.ComponentName + "-0", PodSelector: podSelector},
					{Name: testdp.ComponentName + "-1", PodSelector: podSelector},
				}
			})).Should(Succeed())
			backup := testdp.NewFakeBackup(&testCtx, nil)
			backupKey := client.ObjectKeyFromObject(backup)

			By("wait for all target jobs to be recorded and created")
			var jobKeys []client.ObjectKey
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				g.Expect(fetched.Status.Actions).To(HaveLen(4))
				jobKeys = jobKeys[:0]
				for _, actionStatus := range fetched.Status.Actions {
					g.Expect(actionStatus.ObjectRef).NotTo(BeNil())
					jobKeys = append(jobKeys, client.ObjectKey{
						Namespace: actionStatus.ObjectRef.Namespace,
						Name:      actionStatus.ObjectRef.Name,
					})
				}
			})).Should(Succeed())
			for _, jobKey := range jobKeys {
				Eventually(testapps.CheckObjExists(&testCtx, jobKey, &batchv1.Job{}, true)).Should(Succeed())
			}

			By("pause reconciliation")
			Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
				if fetched.Annotations == nil {
					fetched.Annotations = map[string]string{}
				}
				fetched.Annotations[dptypes.SkipReconciliationAnnotationKey] = "true"
			})).Should(Succeed())
			Consistently(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
			}), time.Second).Should(Succeed())

			for _, jobKey := range jobKeys {
				testdp.PatchK8sJobStatus(&testCtx, jobKey, batchv1.JobComplete)
			}
			Expect(k8sClient.Delete(ctx, targetPod)).Should(Succeed())
			Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(targetPod), &corev1.Pod{}, false)).Should(Succeed())

			By("resume reconciliation and fall back to the persisted job refs")
			Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
				delete(fetched.Annotations, dptypes.SkipReconciliationAnnotationKey)
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
				g.Expect(fetched.Status.Actions).To(HaveLen(len(jobKeys)))
				for _, actionStatus := range fetched.Status.Actions {
					g.Expect(actionStatus.Phase).To(Equal(dpv1alpha1.ActionPhaseCompleted))
				}
			})).Should(Succeed())
		})

		It("keeps reconciling a multi-target backup while a referenced job pod is running", func() {
			By("Set backupMethod's targets")
			Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
				podSelector := &dpv1alpha1.PodSelector{
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
						},
					},
					Strategy: dpv1alpha1.PodSelectionStrategyAny,
				}
				backupPolicy.Spec.BackupMethods[0].Targets = []dpv1alpha1.BackupTarget{
					{Name: testdp.ComponentName + "-0", PodSelector: podSelector},
					{Name: testdp.ComponentName + "-1", PodSelector: podSelector},
				}
			})).Should(Succeed())
			targets := backupPolicy.Spec.BackupMethods[0].Targets
			backup := testdp.NewFakeBackup(&testCtx, nil)
			backupKey := client.ObjectKeyFromObject(backup)
			getJobKey := func(targetName string) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targetName)),
					Namespace: backup.Namespace,
				}
			}

			By("wait for both target jobs to be created")
			Eventually(testapps.CheckObjExists(&testCtx, getJobKey(targets[0].Name), &batchv1.Job{}, true)).Should(Succeed())
			Eventually(testapps.CheckObjExists(&testCtx, getJobKey(targets[1].Name), &batchv1.Job{}, true)).Should(Succeed())

			By("pause reconciliation")
			Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
				if fetched.Annotations == nil {
					fetched.Annotations = map[string]string{}
				}
				fetched.Annotations[dptypes.SkipReconciliationAnnotationKey] = "true"
			})).Should(Succeed())
			Consistently(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
			}), time.Second).Should(Succeed())

			completedJobKey := getJobKey(targets[0].Name)
			testdp.PatchK8sJobStatus(&testCtx, completedJobKey, batchv1.JobComplete)
			runningJob := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, getJobKey(targets[1].Name), runningJob)).Should(Succeed())
			runningPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      runningJob.Name + "-running",
					Namespace: runningJob.Namespace,
					Labels:    map[string]string{"job-name": runningJob.Name},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
						runningJob, batchv1.SchemeGroupVersion.WithKind(constant.JobKind))},
				},
				Spec: corev1.PodSpec{
					Containers:    []corev1.Container{{Name: "backup", Image: testapps.ApeCloudMySQLImage}},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			}
			Expect(testCtx.CreateObj(ctx, runningPod)).Should(Succeed())
			Expect(testapps.ChangeObjStatus(&testCtx, runningPod, func() {
				runningPod.Status.Phase = corev1.PodRunning
			})).Should(Succeed())
			Expect(k8sClient.Delete(ctx, targetPod)).Should(Succeed())
			Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(targetPod), &corev1.Pod{}, false)).Should(Succeed())

			By("resume reconciliation and expect the backup to keep running")
			Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
				delete(fetched.Annotations, dptypes.SkipReconciliationAnnotationKey)
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				g.Expect(fetched.Status.Actions).To(HaveLen(2))
				completedActionFound := false
				for _, actionStatus := range fetched.Status.Actions {
					if actionStatus.ObjectRef.Name == completedJobKey.Name {
						completedActionFound = true
						g.Expect(actionStatus.Phase).To(Equal(dpv1alpha1.ActionPhaseCompleted))
					} else {
						g.Expect(actionStatus.Phase).NotTo(Equal(dpv1alpha1.ActionPhaseCompleted))
					}
				}
				g.Expect(completedActionFound).To(BeTrue())
			})).Should(Succeed())

			By("complete the remaining job and expect the backup to complete")
			testdp.PatchK8sJobStatus(&testCtx, getJobKey(targets[1].Name), batchv1.JobComplete)
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
				for _, actionStatus := range fetched.Status.Actions {
					g.Expect(actionStatus.Phase).To(Equal(dpv1alpha1.ActionPhaseCompleted))
				}
			})).Should(Succeed())
		})

		It("waits for a running sibling before failing a multi-target backup", func() {
			By("Set backupMethod's targets")
			Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
				podSelector := &dpv1alpha1.PodSelector{
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
						},
					},
					Strategy: dpv1alpha1.PodSelectionStrategyAny,
				}
				backupPolicy.Spec.BackupMethods[0].Targets = []dpv1alpha1.BackupTarget{
					{Name: testdp.ComponentName + "-0", PodSelector: podSelector},
					{Name: testdp.ComponentName + "-1", PodSelector: podSelector},
				}
			})).Should(Succeed())
			targets := backupPolicy.Spec.BackupMethods[0].Targets
			backup := testdp.NewFakeBackup(&testCtx, nil)
			backupKey := client.ObjectKeyFromObject(backup)
			getJobKey := func(targetName string) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targetName)),
					Namespace: backup.Namespace,
				}
			}

			By("wait for both target jobs to be created")
			Eventually(testapps.CheckObjExists(&testCtx, getJobKey(targets[0].Name), &batchv1.Job{}, true)).Should(Succeed())
			Eventually(testapps.CheckObjExists(&testCtx, getJobKey(targets[1].Name), &batchv1.Job{}, true)).Should(Succeed())

			By("pause reconciliation")
			Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
				if fetched.Annotations == nil {
					fetched.Annotations = map[string]string{}
				}
				fetched.Annotations[dptypes.SkipReconciliationAnnotationKey] = "true"
			})).Should(Succeed())
			Consistently(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
			}), time.Second).Should(Succeed())

			failedJobKey := getJobKey(targets[0].Name)
			testdp.PatchK8sJobStatus(&testCtx, failedJobKey, batchv1.JobFailed)
			runningJobKey := getJobKey(targets[1].Name)
			runningJob := &batchv1.Job{}
			Expect(k8sClient.Get(ctx, runningJobKey, runningJob)).Should(Succeed())
			runningPod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{
					Name:      runningJob.Name + "-running",
					Namespace: runningJob.Namespace,
					Labels:    map[string]string{"job-name": runningJob.Name},
					OwnerReferences: []metav1.OwnerReference{*metav1.NewControllerRef(
						runningJob, batchv1.SchemeGroupVersion.WithKind(constant.JobKind))},
				},
				Spec: corev1.PodSpec{
					Containers:    []corev1.Container{{Name: "backup", Image: testapps.ApeCloudMySQLImage}},
					RestartPolicy: corev1.RestartPolicyNever,
				},
			}
			Expect(testCtx.CreateObj(ctx, runningPod)).Should(Succeed())
			Expect(testapps.ChangeObjStatus(&testCtx, runningPod, func() {
				runningPod.Status.Phase = corev1.PodRunning
			})).Should(Succeed())
			Expect(k8sClient.Delete(ctx, targetPod)).Should(Succeed())
			Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(targetPod), &corev1.Pod{}, false)).Should(Succeed())

			By("resume reconciliation and keep the aggregate backup running")
			Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(fetched *dpv1alpha1.Backup) {
				delete(fetched.Annotations, dptypes.SkipReconciliationAnnotationKey)
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				g.Expect(fetched.Status.Actions).To(HaveLen(2))
				phases := map[string]dpv1alpha1.ActionPhase{}
				for _, actionStatus := range fetched.Status.Actions {
					phases[actionStatus.ObjectRef.Name] = actionStatus.Phase
				}
				g.Expect(phases[failedJobKey.Name]).To(Equal(dpv1alpha1.ActionPhaseFailed))
				g.Expect(phases[runningJobKey.Name]).To(Equal(dpv1alpha1.ActionPhaseRunning))
			})).Should(Succeed())

			By("complete the sibling job and aggregate the backup as failed")
			testdp.PatchK8sJobStatus(&testCtx, runningJobKey, batchv1.JobComplete)
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				g.Expect(fetched.Status.Actions).To(HaveLen(2))
				phases := map[string]dpv1alpha1.ActionPhase{}
				for _, actionStatus := range fetched.Status.Actions {
					phases[actionStatus.ObjectRef.Name] = actionStatus.Phase
				}
				g.Expect(phases[failedJobKey.Name]).To(Equal(dpv1alpha1.ActionPhaseFailed))
				g.Expect(phases[runningJobKey.Name]).To(Equal(dpv1alpha1.ActionPhaseCompleted))
			})).Should(Succeed())
		})

		It("create a backup using fallbackLabelSelector", func() {
			podFactory := func(name string) *testapps.MockPodFactory {
				return testapps.NewPodFactory(testCtx.DefaultNamespace, name).
					AddAppInstanceLabel(testdp.ClusterName).
					AddAppComponentLabel(testdp.ComponentName).
					AddContainer(corev1.Container{Name: testdp.ContainerName, Image: testapps.ApeCloudMySQLImage})
			}
			podName := "fallback" + testdp.ClusterName + "-" + testdp.ComponentName
			By("mock a primary pod that is available ")
			pod0 := podFactory(podName + "-0").
				AddRoleLabel("primary").
				Create(&testCtx).GetObject()
			Expect(testapps.ChangeObjStatus(&testCtx, pod0, func() {
				pod0.Status.Phase = corev1.PodRunning
				testk8s.MockPodAvailable(pod0, metav1.Now())
			})).Should(Succeed())
			By("mock a secondary pod that is unavailable")
			pod1 := podFactory(podName + "-1").
				AddRoleLabel("secondary").
				Create(&testCtx).GetObject()
			Expect(testapps.ChangeObjStatus(&testCtx, pod1, func() {
				pod1.Status.Phase = corev1.PodFailed
				testk8s.MockPodIsFailed(context.Background(), testCtx, pod1)
			})).Should(Succeed())

			By("Set backupPolicy's target with fallbackLabelSelector")
			Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
				podSelector := &dpv1alpha1.PodSelector{
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
							constant.RoleLabelKey:           "secondary",
						},
					},
					FallbackLabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
							constant.RoleLabelKey:           "primary",
						},
					},
					Strategy: dpv1alpha1.PodSelectionStrategyAny,
				}
				backupPolicy.Spec.Target = &dpv1alpha1.BackupTarget{
					Name: testdp.ComponentName + "-0", PodSelector: podSelector,
				}
			})).Should(Succeed())

			By("check targets pod")
			target := backupPolicy.Spec.Target
			reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
			targetPods, err := GetTargetPods(reqCtx, k8sClient, nil, backupPolicy, target, dpv1alpha1.BackupTypeFull)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(targetPods).Should(HaveLen(1))
			Expect(targetPods[0].Name).Should(Equal(pod0.Name))

			By("create a backup")
			backup := testdp.NewFakeBackup(&testCtx, nil)
			getJobKey := func(targetName string) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targetName)),
					Namespace: backup.Namespace,
				}
			}
			By("mock backup jobs to completed and backup should be completed")
			testdp.PatchK8sJobStatus(&testCtx, getJobKey(target.Name), batchv1.JobComplete)
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
			})).Should(Succeed())
		})

		It("create a backup with backupMethod and specify the port by name", func() {
			By("Set backupMethod's targets with containerPort")
			Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
				podSelector := &dpv1alpha1.PodSelector{
					LabelSelector: &metav1.LabelSelector{
						MatchLabels: map[string]string{
							constant.AppInstanceLabelKey:    testdp.ClusterName,
							constant.KBAppComponentLabelKey: testdp.ComponentName,
						},
					},
					Strategy: dpv1alpha1.PodSelectionStrategyAny,
				}
				containerPort := &dpv1alpha1.ContainerPort{
					ContainerName: testdp.ContainerName + "-1",
					PortName:      testdp.PortName,
				}
				backupPolicy.Spec.BackupMethods[0].Target = &dpv1alpha1.BackupTarget{
					Name: testdp.ComponentName, PodSelector: podSelector, ContainerPort: containerPort,
				}
				backupPolicy.Spec.Target.ConnectionCredential = nil
			})).Should(Succeed())

			By("create a backup")
			backup := testdp.NewFakeBackup(&testCtx, nil)
			getJobKey := func(targetName string) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%s-0", dpbackup.BackupDataJobNamePrefix, targetName)),
					Namespace: backup.Namespace,
				}
			}

			getDPDBPortEnv := func(container *corev1.Container) corev1.EnvVar {
				for _, env := range container.Env {
					if env.Name == dptypes.DPDBPort {
						return env
					}
				}
				return corev1.EnvVar{}
			}

			By("check backup job's port env")
			Eventually(testapps.CheckObj(&testCtx, getJobKey(backupPolicy.Spec.BackupMethods[0].Target.Name), func(g Gomega, fetched *batchv1.Job) {
				// image should be expanded by env
				g.Expect(getDPDBPortEnv(&fetched.Spec.Template.Spec.Containers[0]).Value).Should(Equal(strconv.Itoa(testdp.PortNum)))
			})).Should(Succeed())
		})
		Context("creates backups with parameters", func() {
			BeforeEach(func() {
				By("set backup parameters and schema in acitionSet")
				testdp.MockActionSetWithSchema(&testCtx, actionSet)
			})
			It("should fail if parameters are invalid", func() {
				By("create a backup with invalid parameters")
				backup := testdp.NewFakeBackup(&testCtx, func(bp *dpv1alpha1.Backup) {
					bp.Spec.Parameters = testdp.InvalidParameters
				})
				By("check the backup")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())

			})
			It("should succeed if parameters are valid", func() {
				By("create a backup with parameters")
				backup := testdp.NewFakeBackup(&testCtx, func(bp *dpv1alpha1.Backup) {
					bp.Spec.Parameters = testdp.TestParameters
				})
				By("check the backup")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				})).Should(Succeed())

				By("check the backup job and env")
				getJobKey := func(index int) client.ObjectKey {
					return client.ObjectKey{
						Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%d", dpbackup.BackupDataJobNamePrefix, index)),
						Namespace: backup.Namespace,
					}
				}
				Eventually(testapps.CheckObj(&testCtx, getJobKey(0), func(g Gomega, job *batchv1.Job) {
					g.Expect(len(job.Spec.Template.Spec.Containers)).ShouldNot(BeZero())
					for _, c := range job.Spec.Template.Spec.Containers {
						count := 0
						for _, env := range c.Env {
							for _, param := range testdp.TestParameters {
								if param.Name == env.Name && param.Value == env.Value {
									count++
								}
							}
						}
						g.Expect(count).To(Equal(len(testdp.TestParameters)))
					}
				})).Should(Succeed())
			})
		})
		Context("creates a backup with encryption", func() {
			const (
				encryptionKeySecretName = "backup-encryption"
				keyName                 = "password"
			)

			getJobKey := func(backup *dpv1alpha1.Backup, index int) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, fmt.Sprintf("%s-%d", dpbackup.BackupDataJobNamePrefix, index)),
					Namespace: backup.Namespace,
				}
			}
			waitBackupCompleted := func(backup *dpv1alpha1.Backup) {
				testdp.PatchK8sJobStatus(&testCtx, getJobKey(backup, 0), batchv1.JobComplete)
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
				})).Should(Succeed())
			}
			checkEncrytionEnv := func(backup *dpv1alpha1.Backup) {
				Eventually(testapps.CheckObj(&testCtx, getJobKey(backup, 0), func(g Gomega, job *batchv1.Job) {
					g.Expect(len(job.Spec.Template.Spec.Containers)).ShouldNot(BeZero())
					expectedEnvs := []string{
						dptypes.DPDatasafedEncryptionAlgorithm,
						dptypes.DPDatasafedEncryptionPassPhrase,
					}
					for _, c := range job.Spec.Template.Spec.Containers {
						count := 0
						for _, env := range c.Env {
							if slices.Contains(expectedEnvs, env.Name) {
								count++
							}
						}
						g.Expect(count).To(BeEquivalentTo(len(expectedEnvs)))
					}
				})).Should(Succeed())
			}
			prepareEncryption := func() {
				By("set encryptionConfig")
				Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.EncryptionConfig = &dpv1alpha1.EncryptionConfig{
						Algorithm: "AES-256-CFB",
						PassPhraseSecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: encryptionKeySecretName,
							},
							Key: keyName,
						},
					}
				})).Should(Succeed())

				By("create the encryption key secret")
				secret := &corev1.Secret{
					ObjectMeta: metav1.ObjectMeta{
						Name:      encryptionKeySecretName,
						Namespace: testCtx.DefaultNamespace,
					},
					StringData: map[string]string{
						keyName: "whatever",
					},
				}
				testapps.CreateK8sResource(&testCtx, secret)
			}

			It("should fail if encryption key secret is not present", func() {
				By("set encryptionConfig")
				Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.EncryptionConfig = &dpv1alpha1.EncryptionConfig{
						Algorithm: "AES-256-CFB",
						PassPhraseSecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: encryptionKeySecretName,
							},
							Key: keyName,
						},
					}
				})).Should(Succeed())

				By("create a backup")
				backup := testdp.NewFakeBackup(&testCtx, nil)

				By("check the backup, and it should be failed")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			It("should run the backup with encryption envs", func() {
				By("set encryptionConfig and create the encryption key secret")
				prepareEncryption()

				By("create a backup")
				backup := testdp.NewFakeBackup(&testCtx, nil)

				By("check the backup")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Status.EncryptionConfig).ShouldNot(BeNil())
				})).Should(Succeed())

				By("check the backup job")
				checkEncrytionEnv(backup)
			})

			It("should inherit encryption config from parent backup", func() {
				By("set encryptionConfig and create the encryption key secret")
				prepareEncryption()

				By("create a backup")
				backup := testdp.NewFakeBackup(&testCtx, nil)

				By("check the backup")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Status.EncryptionConfig).ShouldNot(BeNil())
				})).Should(Succeed())

				By("check the backup job")
				checkEncrytionEnv(backup)

				By("mock backup completed")
				waitBackupCompleted(backup)
				testdp.PatchBackupStatus(&testCtx, client.ObjectKeyFromObject(backup), dpv1alpha1.BackupStatus{
					Phase:               dpv1alpha1.BackupPhaseCompleted,
					CompletionTimestamp: &metav1.Time{Time: time.Now().Add(-time.Hour * 24)},
					BackupRepoName:      testdp.BackupRepoName,
					Target: &dpv1alpha1.BackupStatusTarget{
						BackupTarget: dpv1alpha1.BackupTarget{
							PodSelector: &dpv1alpha1.PodSelector{
								Strategy: dpv1alpha1.PodSelectionStrategyAny,
							},
						},
					},
					EncryptionConfig: &dpv1alpha1.EncryptionConfig{
						Algorithm: "AES-256-CFB",
						PassPhraseSecretKeyRef: &corev1.SecretKeySelector{
							LocalObjectReference: corev1.LocalObjectReference{
								Name: encryptionKeySecretName,
							},
							Key: keyName,
						},
					},
				})

				By("clear encryptionConfig")
				Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(bp *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.EncryptionConfig = nil
				})).Should(Succeed())

				By("create incremental backup")
				incBackup := testdp.NewFakeBackup(&testCtx, func(bp *dpv1alpha1.Backup) {
					bp.Name = "test-incremental-backup"
					bp.Spec.BackupMethod = testdp.IncBackupMethodName
				})

				By("check incremental backup")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(incBackup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Status.EncryptionConfig).ShouldNot(BeNil())
				})).Should(Succeed())

				By("check the backup job")
				checkEncrytionEnv(incBackup)
			})
		})

		Context("deletes a backup", func() {
			var (
				backupKey types.NamespacedName
				backup    *dpv1alpha1.Backup
			)
			BeforeEach(func() {
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
				backup = testdp.NewFakeBackup(&testCtx, nil)
				backupKey = client.ObjectKeyFromObject(backup)

				By("waiting for backup status to be running")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				})).Should(Succeed())
			})

			It("should create a Job for deleting backup files", func() {
				By("deleting a backup object")
				testapps.DeleteObject(&testCtx, backupKey, &dpv1alpha1.Backup{})

				By("checking new created Job")
				jobKey := dpbackup.BuildDeleteBackupFilesJobKey(backup, false)
				job := &batchv1.Job{}
				Eventually(testapps.CheckObjExists(&testCtx, jobKey, job, true)).Should(Succeed())
				volumeName := "dp-backup-data"
				Eventually(testapps.CheckObj(&testCtx, jobKey, func(g Gomega, job *batchv1.Job) {
					Expect(job.Labels[constant.AppManagedByLabelKey]).Should(Equal(dptypes.AppName))
					Expect(job.Spec.Template.Spec.Volumes).
						Should(ContainElement(corev1.Volume{
							Name: volumeName,
							VolumeSource: corev1.VolumeSource{
								PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
									ClaimName: repoPVCName,
								},
							},
						}))
					Expect(job.Spec.Template.Spec.Containers[0].VolumeMounts).
						Should(ContainElement(corev1.VolumeMount{
							Name:      volumeName,
							MountPath: dpbackup.RepoVolumeMountPath,
						}))
					Expect(job.Spec.Template.Spec.ServiceAccountName).Should(Equal(viper.GetString(dptypes.CfgKeyWorkerServiceAccountName)))
				})).Should(Succeed())

				By("checking backup object, it should not be deleted")
				Eventually(testapps.CheckObjExists(&testCtx, backupKey,
					&dpv1alpha1.Backup{}, true)).Should(Succeed())

				By("mock job for deletion to failed, backup should not be deleted")
				testdp.ReplaceK8sJobStatus(&testCtx, jobKey, batchv1.JobFailed)
				Eventually(testapps.CheckObjExists(&testCtx, backupKey,
					&dpv1alpha1.Backup{}, true)).Should(Succeed())

				By("mock job for deletion to completed, backup should be deleted")
				testdp.ReplaceK8sJobStatus(&testCtx, jobKey, batchv1.JobComplete)

				By("check deletion backup file job completed")
				Eventually(testapps.CheckObj(&testCtx, jobKey, func(g Gomega, fetched *batchv1.Job) {
					_, finishedType, _ := dputils.IsJobFinished(fetched)
					g.Expect(finishedType).To(Equal(batchv1.JobComplete))
				})).Should(Succeed())

				By("check backup deleted")
				Eventually(testapps.CheckObjExists(&testCtx, backupKey,
					&dpv1alpha1.Backup{}, false)).Should(Succeed())

				// TODO: add delete backup test case with the pvc not exists
			})

			It("should not create worker resources when backup namespace is terminating", func() {
				nsName := "backup-delete-terminating"
				ns := &corev1.Namespace{
					ObjectMeta: metav1.ObjectMeta{
						Name: nsName,
					},
				}
				Expect(client.IgnoreAlreadyExists(testCtx.Cli.Create(testCtx.Ctx, ns))).Should(Succeed())

				finalizeNamespace := func() {
					Eventually(func(g Gomega) {
						current := &corev1.Namespace{}
						err := testCtx.Cli.Get(testCtx.Ctx, types.NamespacedName{Name: nsName}, current)
						if apierrors.IsNotFound(err) {
							return
						}
						g.Expect(err).ShouldNot(HaveOccurred())
						current.Spec.Finalizers = []corev1.FinalizerName{}
						clientGo, err := kubernetes.NewForConfig(testEnv.Config)
						g.Expect(err).ShouldNot(HaveOccurred())
						_, err = clientGo.CoreV1().Namespaces().Finalize(testCtx.Ctx, current, metav1.UpdateOptions{})
						g.Expect(err).ShouldNot(HaveOccurred())
					}).Should(Succeed())
				}
				DeferCleanup(finalizeNamespace)

				By("marking the namespace terminating")
				Expect(testCtx.Cli.Delete(testCtx.Ctx, ns)).Should(Succeed())
				Eventually(func(g Gomega) {
					current := &corev1.Namespace{}
					g.Expect(testCtx.Cli.Get(testCtx.Ctx, types.NamespacedName{Name: nsName}, current)).Should(Succeed())
					g.Expect(current.DeletionTimestamp.IsZero()).Should(BeFalse())
				}).Should(Succeed())

				reconciler := &BackupReconciler{Client: testCtx.Cli}
				_, err := reconciler.ensureWorkerServiceAccountForBackupDeletion(
					intctrlutil.RequestCtx{Ctx: testCtx.Ctx},
					nsName)
				Expect(err).Should(HaveOccurred())
				Expect(err.Error()).Should(ContainSubstring("is terminating; cannot create worker resources to delete backup files"))
			})
		})

		Context("creates a snapshot backup", func() {
			var (
				backupKey types.NamespacedName
				backup    *dpv1alpha1.Backup
				vsKey     client.ObjectKey
			)

			BeforeEach(func() {
				// mock VolumeSnapshotClass for volume snapshot
				testk8s.CreateVolumeSnapshotClass(&testCtx, testutil.DefaultCSIDriver)

				By("create a backup from backupPolicy " + testdp.BackupPolicyName)
				backup = testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupMethod = testdp.VSBackupMethodName
				})
				backupKey = client.ObjectKeyFromObject(backup)
				vsKey = client.ObjectKey{
					Name:      dputils.GetBackupVolumeSnapshotName(backup.Name, "data", 0),
					Namespace: backup.Namespace,
				}
			})

			It("should success after all volume snapshot ready", func() {
				By("patching volumesnapshot status to ready")
				testdp.PatchVolumeSnapshotStatus(&testCtx, vsKey, true)

				By("checking volume snapshot source is equal to pvc")
				Eventually(testapps.CheckObj(&testCtx, vsKey, func(g Gomega, fetched *vsv1.VolumeSnapshot) {
					g.Expect(*fetched.Spec.Source.PersistentVolumeClaimName).To(Equal(pvcName))
				})).Should(Succeed())
			})

			It("should fail if volumesnapshot reports error", func() {
				By("patching volumesnapshot status with error")
				Eventually(testapps.GetAndChangeObjStatus(&testCtx, vsKey, func(tmpVS *vsv1.VolumeSnapshot) {
					msg := "Failed to set default snapshot class with error: some error"
					vsError := vsv1.VolumeSnapshotError{
						Message: &msg,
					}
					snapStatus := vsv1.VolumeSnapshotStatus{Error: &vsError}
					tmpVS.Status = &snapStatus
				})).Should(Succeed())

				By("checking backup failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})
		})

		Context("creates a snapshot backup on error", func() {
			var backupKey types.NamespacedName

			BeforeEach(func() {
				By("By remove persistent pvc")
				// delete rest mocked objects
				inNS := client.InNamespace(testCtx.DefaultNamespace)
				ml := client.HasLabels{testCtx.TestObjLabelKey}
				testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx,
					generics.PersistentVolumeClaimSignature, true, inNS, ml)
			})

			It("should fail when disable volumesnapshot", func() {
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupMethod = testdp.VSBackupMethodName
				})
				backupKey = client.ObjectKeyFromObject(backup)

				By("check backup failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			It("should fail without pvc", func() {
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupMethod = testdp.VSBackupMethodName
				})
				backupKey = client.ObjectKeyFromObject(backup)

				By("check backup failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})
		})

		Context("create incremental backup", func() {
			const (
				incBackupName   = "inc-backup-"
				scheduleName    = "schedule"
				anotherRepoName = testdp.BackupRepoName + "-another"
			)
			var (
				fullBackup    *dpv1alpha1.Backup
				fullBackupKey types.NamespacedName
				now           = metav1.Now()
			)

			getJobKey := func(bp *dpv1alpha1.Backup) client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(bp, dpbackup.BackupDataJobNamePrefix+"-0"),
					Namespace: bp.Namespace,
				}
			}

			newFakeIncBackup := func(name, parentName string, scheduled bool) *dpv1alpha1.Backup {
				return testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Name = name
					backup.Spec.BackupMethod = testdp.IncBackupMethodName
					backup.Spec.ParentBackupName = parentName
					if scheduled {
						backup.Labels[dptypes.BackupScheduleLabelKey] = scheduleName
					}
				})
			}

			step := func() *metav1.Time {
				bak := now
				now = metav1.Time{Time: now.Add(time.Hour)}
				return &bak
			}

			mockBackupStatus := func(backup *dpv1alpha1.Backup, parentBackup, baseBackup, repoName string) {
				backupStatus := dpv1alpha1.BackupStatus{
					Phase:            dpv1alpha1.BackupPhaseCompleted,
					BackupRepoName:   repoName,
					ParentBackupName: parentBackup,
					BaseBackupName:   baseBackup,
					Target: &dpv1alpha1.BackupStatusTarget{
						BackupTarget: dpv1alpha1.BackupTarget{
							PodSelector: &dpv1alpha1.PodSelector{
								Strategy: dpv1alpha1.PodSelectionStrategyAny,
							},
						},
					},
					TimeRange: &dpv1alpha1.BackupTimeRange{
						Start: step(),
						End:   step(),
					},
				}
				testdp.PatchBackupStatus(&testCtx, client.ObjectKeyFromObject(backup), backupStatus)
			}

			checkBackupParentAndBase := func(backup *dpv1alpha1.Backup, parentBackup, baseBackup string) {
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.ParentBackupName).NotTo(HaveLen(0))
					g.Expect(fetched.Status.ParentBackupName).To(Equal(parentBackup))
					g.Expect(fetched.Status.BaseBackupName).NotTo(HaveLen(0))
					g.Expect(fetched.Status.BaseBackupName).To(Equal(baseBackup))
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
				})).Should(Succeed())
			}

			checkBackupCompleted := func(backup *dpv1alpha1.Backup) {
				testdp.PatchK8sJobStatus(&testCtx, getJobKey(backup), batchv1.JobComplete)
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
				})).Should(Succeed())
			}

			checkBackupDeleting := func(backup types.NamespacedName) {
				Eventually(testapps.CheckObj(&testCtx, backup, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseDeleting))
				})).Should(Succeed())
			}

			mockIncBackupAndComplete := func(scheduled bool, backupName, parentName, expectedParent, expectedBase string) types.NamespacedName {
				incBackup := newFakeIncBackup(backupName, parentName, scheduled)
				By("check backup parent and base")
				checkBackupParentAndBase(incBackup, expectedParent, expectedBase)
				By("check backup completed")
				checkBackupCompleted(incBackup)
				mockBackupStatus(incBackup, expectedParent, expectedBase, testdp.BackupRepoName)
				return client.ObjectKeyFromObject(incBackup)
			}

			BeforeEach(func() {
				By("creating a full backup from backupPolicy " + testdp.BackupPolicyName) //nolint:goconst
				fullBackup = testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Labels[dptypes.BackupScheduleLabelKey] = scheduleName
				})
				fullBackupKey = client.ObjectKeyFromObject(fullBackup)
			})

			It("creates an incremental backup based on a specific backup", func() {
				By(fmt.Sprintf("waiting for the full backup %s to complete", fullBackupKey.String()))
				checkBackupCompleted(fullBackup)
				mockBackupStatus(fullBackup, "", "", testdp.BackupRepoName)
				By(fmt.Sprintf("creating an incremental backup from the specific full backup %s", fullBackupKey.String()))
				incBackup1 := mockIncBackupAndComplete(false, incBackupName+"1", fullBackup.Name, fullBackup.Name, fullBackup.Name)
				By(fmt.Sprintf("creating an incremental backup from the specific incremental backup %s", incBackup1.String()))
				_ = mockIncBackupAndComplete(false, incBackupName+"2", incBackup1.Name, incBackup1.Name, fullBackup.Name)
			})

			It("creates an incremental backup without specific backup", func() {
				By(fmt.Sprintf("waiting for the full backup %s to complete", fullBackupKey.String()))
				checkBackupCompleted(fullBackup)
				mockBackupStatus(fullBackup, "", "", testdp.BackupRepoName)
				By(fmt.Sprintf("the parent of the incremental should be the latest full backup %s", fullBackupKey.String()))
				incBackup1 := mockIncBackupAndComplete(true, incBackupName+"1", "", fullBackup.Name, fullBackup.Name)
				By(fmt.Sprintf("the parent of the incremental should be the latest incremental backup %s", incBackup1.String()))
				incBackup2 := mockIncBackupAndComplete(false, incBackupName+"2", "", incBackup1.Name, fullBackup.Name)
				By(fmt.Sprintf("the parent of the incremental should be the latest incremental backup %s", incBackup2.String()))
				_ = mockIncBackupAndComplete(true, incBackupName+"3", "", incBackup2.Name, fullBackup.Name)
				By(fmt.Sprintf("creating a new full backup from backupPolicy %s", testdp.BackupPolicyName))
				fullBackup1 := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Name = "full-bakcup-1"
				})
				fullBackupKey1 := client.ObjectKeyFromObject(fullBackup1)
				By(fmt.Sprintf("waiting for the full backup %s to complete", fullBackupKey1.String()))
				checkBackupCompleted(fullBackup1)
				mockBackupStatus(fullBackup1, "", "", testdp.BackupRepoName)
				By(fmt.Sprintf("the parent of the incremental should be the latest full backup %s", fullBackupKey1.String()))
				_ = mockIncBackupAndComplete(true, incBackupName+"5", "", fullBackup1.Name, fullBackup1.Name)

			})

			It("creates an incremental backup without valid parent backups", func() {
				By(fmt.Sprintf("creating an incremental backup without specific parent backup %s", incBackupName+"1"))
				incBackup1 := newFakeIncBackup(incBackupName+"1", "", false)
				incBackupKey1 := client.ObjectKeyFromObject(incBackup1)
				By("check backup failed")
				Eventually(testapps.CheckObj(&testCtx, incBackupKey1, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			It("creates incremental backups when there are full backups having different backup repos", func() {
				By(fmt.Sprintf("waiting for the full backup %s with repo %s to complete", fullBackupKey.String(), testdp.BackupRepoName))
				checkBackupCompleted(fullBackup)
				mockBackupStatus(fullBackup, "", "", testdp.BackupRepoName)
				By(fmt.Sprintf("creating a unscheduled full backup from backupPolicy %s", testdp.BackupPolicyName))
				fullBackup1 := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Name = "full-bakcup-1"
				})
				fullBackupKey1 := client.ObjectKeyFromObject(fullBackup1)
				By(fmt.Sprintf("waiting for the full backup %s with repo %s to complete", fullBackupKey1.String(), anotherRepoName))
				checkBackupCompleted(fullBackup1)
				mockBackupStatus(fullBackup1, "", "", anotherRepoName)
				By(fmt.Sprintf("creating an incremental backup with a specific parent backup with different repo %s", incBackupName+"1"))
				incBackup1 := newFakeIncBackup(incBackupName+"1", fullBackup1.Name, false)
				incBackupKey1 := client.ObjectKeyFromObject(incBackup1)
				By("check backup failed")
				Eventually(testapps.CheckObj(&testCtx, incBackupKey1, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
				By(fmt.Sprintf("creating an incremental backup %s", incBackupName+"2"))
				_ = mockIncBackupAndComplete(true, incBackupName+"2", "", fullBackup.Name, fullBackup.Name)
			})

			It("deletes incremental backups", func() {
				By(fmt.Sprintf("waiting for the full backup %s to complete", fullBackupKey.String()))
				checkBackupCompleted(fullBackup)
				mockBackupStatus(fullBackup, "", "", testdp.BackupRepoName)
				By(fmt.Sprintf("creating an incremental backup %s", incBackupName+"1"))
				incBackup1 := mockIncBackupAndComplete(false, incBackupName+"1", fullBackup.Name, fullBackup.Name, fullBackup.Name)
				By(fmt.Sprintf("creating an incremental backup %s", incBackupName+"2"))
				incBackup2 := mockIncBackupAndComplete(false, incBackupName+"2", incBackup1.Name, incBackup1.Name, fullBackup.Name)
				By(fmt.Sprintf("creating an incremental backup %s", incBackupName+"3"))
				incBackup3 := mockIncBackupAndComplete(false, incBackupName+"3", "", incBackup2.Name, fullBackup.Name)
				By(fmt.Sprintf("deleting an incremental backup %s will delete its child backup", incBackupName+"2"))
				testapps.DeleteObject(&testCtx, incBackup2, &dpv1alpha1.Backup{})
				checkBackupDeleting(incBackup2)
				checkBackupDeleting(incBackup3)
				By(fmt.Sprintf("deleting a full backup %s will delete all related incremental backups", fullBackupKey.String()))
				testapps.DeleteObject(&testCtx, fullBackupKey, &dpv1alpha1.Backup{})
				checkBackupDeleting(fullBackupKey)
				checkBackupDeleting(incBackup1)
			})
		})

		It("delays backup job when Backup dataSource PVC restore is in progress", func() {
			By("creating an in-progress Backup dataSource PVC")
			pvc := &corev1.PersistentVolumeClaim{
				ObjectMeta: metav1.ObjectMeta{
					Name:      "restore-pvc",
					Namespace: testCtx.DefaultNamespace,
					Annotations: map[string]string{
						constant.RestoreSourceNamespaceAnnotationKey: testCtx.DefaultNamespace,
					},
				},
				Spec: corev1.PersistentVolumeClaimSpec{
					AccessModes: []corev1.PersistentVolumeAccessMode{corev1.ReadWriteOnce},
					DataSourceRef: &corev1.TypedObjectReference{
						APIGroup: pointer.String(dptypes.DataprotectionAPIGroup),
						Kind:     dptypes.BackupKind,
						Name:     testdp.BackupName,
					},
					Resources: corev1.VolumeResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceStorage: resource.MustParse("1Gi"),
						},
					},
				},
			}
			Expect(k8sClient.Create(ctx, pvc)).Should(Succeed())

			By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
			backup := testdp.NewFakeBackup(&testCtx, nil)
			backupKey := client.ObjectKeyFromObject(backup)

			By("check backup is delayed")
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
			})).Should(Succeed())

			jobKey := client.ObjectKey{
				Name:      dpbackup.GenerateBackupJobName(backup, dpbackup.BackupDataJobNamePrefix+"-0"),
				Namespace: backup.Namespace,
			}
			Eventually(testapps.CheckObjExists(&testCtx, jobKey, &batchv1.Job{}, false)).Should(Succeed())

			By("mark PVC restore completed")
			Eventually(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(pvc), func(pvc *corev1.PersistentVolumeClaim) {
				pvc.Status.Conditions = []corev1.PersistentVolumeClaimCondition{{
					Type:   corev1.PersistentVolumeClaimConditionType(kbappsv1.ConditionTypeRestore),
					Status: corev1.ConditionTrue,
					Reason: ReasonPopulatingSucceed,
				}}
			})).Should(Succeed())

			By("check job is created")
			Eventually(testapps.CheckObjExists(&testCtx, jobKey, &batchv1.Job{}, true)).Should(Succeed())
		})

		It("delays backup job when target Cluster restore is in progress", func() {
			By("patching the target cluster with a restore intent from another backup")
			clusterKey := types.NamespacedName{Namespace: testCtx.DefaultNamespace, Name: testdp.ClusterName}
			Eventually(testapps.GetAndChangeObj(&testCtx, clusterKey, func(cluster *kbappsv1.Cluster) {
				cluster.Spec.Restore = &kbappsv1.ClusterRestore{
					Source: kbappsv1.ClusterRestoreSource{
						APIGroup:  dptypes.DataprotectionAPIGroup,
						Kind:      dptypes.BackupKind,
						Name:      "source-backup",
						Namespace: testCtx.DefaultNamespace,
					},
				}
			})).Should(Succeed())

			By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
			backup := testdp.NewFakeBackup(&testCtx, nil)
			backupKey := client.ObjectKeyFromObject(backup)
			jobKey := client.ObjectKey{
				Name:      dpbackup.GenerateBackupJobName(backup, dpbackup.BackupDataJobNamePrefix+"-0"),
				Namespace: backup.Namespace,
			}

			By("check backup is delayed before restore condition completes")
			Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
				g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
			})).Should(Succeed())
			Eventually(testapps.CheckObjExists(&testCtx, jobKey, &batchv1.Job{}, false)).Should(Succeed())

			By("mark cluster restore completed")
			Eventually(testapps.GetAndChangeObjStatus(&testCtx, clusterKey, func(cluster *kbappsv1.Cluster) {
				cluster.Status.Conditions = []metav1.Condition{{
					Type:               kbappsv1.ConditionTypeRestore,
					Status:             metav1.ConditionTrue,
					Reason:             "RestoreCompleted",
					LastTransitionTime: metav1.Now(),
				}}
			})).Should(Succeed())

			By("check job is created")
			Eventually(testapps.CheckObjExists(&testCtx, jobKey, &batchv1.Job{}, true)).Should(Succeed())
		})

	})

	When("with exceptional settings", func() {
		var (
			backupPolicy *dpv1alpha1.BackupPolicy
		)

		Context("creates a backup with non-existent backup policy", func() {
			var backupKey types.NamespacedName
			BeforeEach(func() {
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
				backup := testdp.NewFakeBackup(&testCtx, nil)
				backupKey = client.ObjectKeyFromObject(backup)
			})
			It("should fail", func() {
				By("check backup status failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})
		})

		Context("creates a backup using non-existent backup method", func() {
			BeforeEach(func() {
				By("creating a backupPolicy without backup method")
				backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, nil)
			})

			It("should fail because of no-existent backup method", func() {
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupPolicyName = backupPolicy.Name
					backup.Spec.BackupMethod = "non-existent"
				})
				backupKey := client.ObjectKeyFromObject(backup)

				By("check backup status failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})
		})

		Context("creates a backup with invalid backup method", func() {
			BeforeEach(func() {
				backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, func(backupPolicy *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupMethods = append(backupPolicy.Spec.BackupMethods, dpv1alpha1.BackupMethod{
						Name:          "invalid",
						ActionSetName: "",
					})
				})
			})

			It("should fail because backup method doesn't specify snapshotVolumes with empty actionSet", func() {
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Spec.BackupPolicyName = backupPolicy.Name
					backup.Spec.BackupMethod = "invalid"
				})
				backupKey := client.ObjectKeyFromObject(backup)

				By("check backup status failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			It("should fail because of no-existing actionSet", func() {
				backup := testdp.NewFakeBackup(&testCtx, nil)
				backupKey := client.ObjectKeyFromObject(backup)

				By("check backup status failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			It("should fail because actionSet's backup type isn't Full", func() {
				actionSet := testdp.NewFakeActionSet(&testCtx, nil)
				actionSetKey := client.ObjectKeyFromObject(actionSet)
				Eventually(testapps.GetAndChangeObj(&testCtx, actionSetKey, func(fetched *dpv1alpha1.ActionSet) {
					fetched.Spec.BackupType = dpv1alpha1.BackupTypeIncremental
				}))

				backup := testdp.NewFakeBackup(&testCtx, nil)
				backupKey := client.ObjectKeyFromObject(backup)

				By("check backup status failed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})
		})

		Context("create continuous backup", func() {
			// envtest has no StatefulSet controller. Use the actual worker template and
			// owner so the backup controller can observe the same Pod as in a cluster.
			createArchivePod := func(sts *appsv1.StatefulSet) *corev1.Pod {
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
					Namespace: sts.Namespace, Name: sts.Name + "-0", Labels: sts.Spec.Template.Labels,
				}, Spec: *sts.Spec.Template.Spec.DeepCopy()}
				pod.Spec.NodeName = pod.Spec.NodeSelector[corev1.LabelHostname]
				pod.Spec.TerminationGracePeriodSeconds = pointer.Int64(0)
				Expect(controllerutil.SetControllerReference(sts, pod, k8sClient.Scheme())).To(Succeed())
				Expect(testCtx.CreateObj(ctx, pod)).To(Succeed())
				return pod
			}

			It("should fail when continuous backup don't have backupschedule label", func() {
				By("create actionset with continuous backuptype")
				actionSet := testdp.NewFakeActionSet(&testCtx, nil)
				actionSetKey := client.ObjectKeyFromObject(actionSet)
				Eventually(testapps.GetAndChangeObj(&testCtx, actionSetKey, func(fetched *dpv1alpha1.ActionSet) {
					fetched.Spec.BackupType = dpv1alpha1.BackupTypeContinuous
				})).Should(Succeed())
				By("create continuous backup without backupschedule label")
				backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, nil)
				backup := testdp.NewFakeBackup(&testCtx, func(bp *dpv1alpha1.Backup) {
					bp.ObjectMeta.Name = "continuousbackup"
					bp.Labels = map[string]string{}
				})
				backupKey := client.ObjectKeyFromObject(backup)
				By("check backup phase")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())
			})

			makeTarget := func(name, node, role, claim string, ports ...corev1.ContainerPort) *corev1.Pod {
				volume := corev1.Volume{Name: testdp.DataVolumeName, VolumeSource: corev1.VolumeSource{
					PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: claim},
				}}
				if claim == "" {
					volume.VolumeSource = corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}
				}
				pod := testapps.NewPodFactory(testCtx.DefaultNamespace, name).
					AddAppInstanceLabel(testdp.ClusterName).AddAppComponentLabel(testdp.ComponentName).
					AddAppManagedByLabel().AddRoleLabel(role).AddNodeName(node).AddVolume(volume).
					AddContainer(corev1.Container{Name: "db", Image: testapps.ApeCloudMySQLImage, Ports: ports}).
					Apply(func(p *corev1.Pod) { p.Spec.TerminationGracePeriodSeconds = pointer.Int64(0) }).
					Create(&testCtx).GetObject()
				Expect(testapps.ChangeObjStatus(&testCtx, pod, func() {
					pod.Status.Phase = corev1.PodRunning
					testk8s.MockPodAvailable(pod, metav1.Now())
				})).To(Succeed())
				return pod
			}

			startArchive := func(configure func(*dpv1alpha1.BackupPolicy), preBackup ...dpv1alpha1.ActionSpec) client.ObjectKey {
				testdp.NewFakeActionSet(&testCtx, func(as *dpv1alpha1.ActionSet) {
					as.Spec.BackupType = dpv1alpha1.BackupTypeContinuous
					as.Spec.Backup.PreBackup = preBackup
				})
				testdp.NewFakeStorageProvider(&testCtx, nil)
				testdp.NewFakeBackupRepo(&testCtx, nil)
				testdp.NewFakeBackupPolicy(&testCtx, configure)
				schedule := testdp.NewFakeBackupSchedule(&testCtx, func(s *dpv1alpha1.BackupSchedule) {
					s.Spec.Schedules[0].Enabled = pointer.Bool(true)
				})
				return client.ObjectKey{Namespace: testCtx.DefaultNamespace, Name: dpbackup.GenerateCRNameByBackupSchedule(schedule, testdp.BackupMethodName)}
			}

			failArchivePod := func(failedPod *corev1.Pod, remaining time.Duration) {
				Expect(testapps.ChangeObjStatus(&testCtx, failedPod, func() {
					failedPod.Status.ContainerStatuses = []corev1.ContainerStatus{{
						Name: dpbackup.BackupDataContainerName,
						State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
							Reason:  "CrashLoopBackOff",
							Message: "archive action failed",
						}},
					}}
					failedPod.Status.Conditions = []corev1.PodCondition{{
						Type:               corev1.ContainersReady,
						Status:             corev1.ConditionFalse,
						LastTransitionTime: metav1.NewTime(time.Now().Add(remaining - intctrlutil.PodContainerFailedTimeout)),
					}}
				})).Should(Succeed())
			}

			It("still fails when no target is available for a new continuous backup", func() {
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					bp.Spec.Target.PodSelector.MatchLabels[constant.RoleLabelKey] = "missing"
				})
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
					g.Expect(b.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(b.Status.FailureReason).To(ContainSubstring("failed to get target pods"))
					g.Expect(b.Status.StartTimestamp).To(BeNil())
				})).Should(Succeed())
			})

			It("does not wake a continuous backup without shared data claims on target role changes", func() {
				pod := makeTarget("db-0", "node-a", "primary", clusterInfo.TargetPVC)
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					bp.Spec.Target.PodSelector.MatchLabels[constant.RoleLabelKey] = "primary"
					bp.Spec.BackupMethods[0].TargetVolumes = nil
				})
				sts := &appsv1.StatefulSet{}
				Eventually(func() error { return k8sClient.Get(ctx, key, sts) }).Should(Succeed())
				createArchivePod(sts)
				running := testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
					g.Expect(b.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(b.Status.Actions).To(HaveLen(1))
					g.Expect(b.Status.Actions[0].Phase).To(Equal(dpv1alpha1.ActionPhaseRunning))
				})
				Eventually(running).Should(Succeed())
				Consistently(running, time.Second).Should(Succeed())
				Expect(testapps.ChangeObj(&testCtx, pod, func(p *corev1.Pod) {
					delete(p.Labels, constant.RoleLabelKey)
				})).To(Succeed())
				Consistently(running, time.Second).Should(Succeed())
			})

			archiveTargets := func(roles ...string) func(*dpv1alpha1.BackupPolicy) {
				return func(bp *dpv1alpha1.BackupPolicy) {
					for _, role := range roles {
						target := bp.Spec.Target.DeepCopy()
						target.Name = role
						target.PodSelector.MatchLabels[constant.RoleLabelKey] = role
						bp.Spec.BackupMethods[0].Targets = append(bp.Spec.BackupMethods[0].Targets, *target)
					}
				}
			}

			It("keeps a failed pre-backup job visible while another archive starts", func() {
				a := makeTarget("a-0", "node-a", "a", clusterInfo.TargetPVC)
				b := makeTarget("b-0", "node-b", "b", "data-"+testdp.ClusterName+"-"+testdp.ComponentName+"-1")
				key := startArchive(archiveTargets("a", "b"), dpv1alpha1.ActionSpec{Job: &dpv1alpha1.JobActionSpec{
					BaseJobActionSpec: dpv1alpha1.BaseJobActionSpec{Image: testapps.ApeCloudMySQLImage, Command: []string{"true"}},
				}})
				jobs := map[string]client.ObjectKey{}
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
					for _, act := range backup.Status.Actions {
						if act.ActionType == dpv1alpha1.ActionTypeJob && act.Phase == dpv1alpha1.ActionPhaseRunning {
							jobs[act.TargetPodName] = client.ObjectKey{Namespace: key.Namespace, Name: act.ObjectRef.Name}
						}
					}
					g.Expect(jobs).To(HaveLen(2))
				})).Should(Succeed())
				testdp.PatchK8sJobStatus(&testCtx, jobs[a.Name], batchv1.JobFailed)
				failed := testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(backup.Status.Actions).To(ContainElement(HaveField("Phase", dpv1alpha1.ActionPhaseFailed)))
				})
				Eventually(failed).Should(Succeed())
				Expect(k8sClient.Delete(ctx, a, client.GracePeriodSeconds(0))).To(Succeed())
				testdp.PatchK8sJobStatus(&testCtx, jobs[b.Name], batchv1.JobComplete)
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.Actions).To(ContainElement(SatisfyAll(
						HaveField("ActionType", dpv1alpha1.ActionTypeStatefulSet),
						HaveField("Phase", dpv1alpha1.ActionPhaseRunning),
						HaveField("TargetPodName", b.Name))))
				})).Should(Succeed())
				Consistently(failed, time.Second).Should(Succeed())
			})

			createWorkers := func(key client.ObjectKey) (*corev1.Pod, *corev1.Pod) {
				backup := &dpv1alpha1.Backup{}
				Eventually(func() error { return k8sClient.Get(ctx, key, backup) }).Should(Succeed())
				getWorker := func(role string) *corev1.Pod {
					stsKey := client.ObjectKey{Namespace: key.Namespace, Name: dpbackup.GenerateBackupStatefulSetName(backup, role, dpbackup.BackupDataJobNamePrefix)}
					sts := &appsv1.StatefulSet{}
					Eventually(func() error { return k8sClient.Get(ctx, stsKey, sts) }).Should(Succeed())
					return createArchivePod(sts)
				}
				return getWorker("a"), getWorker("b")
			}

			startTwoArchives := func(aFirst bool) (client.ObjectKey, *corev1.Pod, *corev1.Pod, *corev1.Pod, *corev1.Pod) {
				a := makeTarget("a-0", "node-a", "a", clusterInfo.TargetPVC)
				b := makeTarget("b-0", "node-b", "b", "data-"+testdp.ClusterName+"-"+testdp.ComponentName+"-1")
				roles := []string{"a", "b"}
				if !aFirst {
					slices.Reverse(roles)
				}
				key := startArchive(archiveTargets(roles...))
				workerA, workerB := createWorkers(key)
				return key, a, b, workerA, workerB
			}

			checkWorker := func(stsKey client.ObjectKey, replicas int32, pod *corev1.Pod) func(Gomega) {
				return testapps.CheckObj(&testCtx, stsKey, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).To(Equal(replicas))
					g.Expect(sts.Spec.Template.Spec.NodeSelector[corev1.LabelHostname]).To(Equal(pod.Spec.NodeName))
					g.Expect(sts.Spec.Template.Spec.Volumes).To(ContainElement(pod.Spec.Volumes[0]))
				})
			}

			DescribeTable("keeps the fallback until the preferred archive can be built", func(repoUnavailable bool) {
				port := corev1.ContainerPort{Name: "sql", ContainerPort: 5432}
				old := makeTarget("db-0", "node-a", "primary", clusterInfo.TargetPVC, port)
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					target := bp.Spec.Target
					target.ContainerPort = &dpv1alpha1.ContainerPort{ContainerName: "db", PortName: port.Name}
					sel := target.PodSelector
					sel.MatchLabels[constant.RoleLabelKey] = "standby"
					sel.FallbackLabelSelector = sel.LabelSelector.DeepCopy()
					sel.FallbackLabelSelector.MatchLabels[constant.RoleLabelKey] = "primary"
				})
				sts := &appsv1.StatefulSet{}
				Eventually(func() error { return k8sClient.Get(ctx, key, sts) }).Should(Succeed())
				worker := createArchivePod(sts)
				setRepo := func(name string) {
					Eventually(testapps.GetAndChangeObj(&testCtx, key, func(b *dpv1alpha1.Backup) {
						b.Labels[dataProtectionBackupRepoKey] = name
					})).Should(Succeed())
				}
				var next *corev1.Pod
				failure := "containerPort of targetPod is not found"
				if repoUnavailable {
					failure = "missing-repo"
					setRepo(failure)
					// Establish the outage before making a preferred Pod available.
					Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
						g.Expect(b.Status.FailureReason).To(ContainSubstring(failure))
					})).Should(Succeed())
					next = makeTarget("db-1", "node-b", "standby", "data-db-1", port)
				} else {
					next = makeTarget("db-1", "node-b", "standby", "data-db-1")
				}
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
					g.Expect(b.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(b.Status.FailureReason).To(ContainSubstring(failure))
					g.Expect(b.Status.Actions[0].TargetPodName).To(Equal(old.Name))
					g.Expect(b.Status.Actions[0].Phase).To(Equal(dpv1alpha1.ActionPhaseRunning))
				})).Should(Succeed())
				Consistently(checkWorker(key, 1, old), time.Second).Should(Succeed())

				By("switching only after the replacement is usable")
				if repoUnavailable {
					setRepo(testdp.BackupRepoName)
				} else {
					Expect(k8sClient.Delete(ctx, next, client.GracePeriodSeconds(0))).To(Succeed())
					next = makeTarget("db-1", "node-b", "standby", "data-db-1", port)
				}
				Eventually(checkWorker(key, 0, old)).Should(Succeed())
				Expect(k8sClient.Delete(ctx, worker, client.GracePeriodSeconds(0))).To(Succeed())
				Eventually(checkWorker(key, 1, next)).Should(Succeed())
			},
				Entry("missing named port", false),
				Entry("repository unavailable", true),
			)

			DescribeTable("resumes a shared archive with a missing mixed target", func(first, all bool) {
				roles := []string{"a", "b"}
				if !first {
					slices.Reverse(roles)
				}
				claim := ""
				if all {
					claim = clusterInfo.TargetPVC
				}
				a := makeTarget("a-0", "node-a", "a", claim)
				b := makeTarget("b-0", "node-b", "b", "data-b-0")
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					archiveTargets(roles...)(bp)
					for i := range bp.Spec.BackupMethods[0].Targets {
						target := &bp.Spec.BackupMethods[0].Targets[i]
						if all && target.Name == "a" {
							target.PodSelector.Strategy = dpv1alpha1.PodSelectionStrategyAll
						}
					}
				})
				_, worker := createWorkers(key)
				stsKey := client.ObjectKey{Namespace: key.Namespace, Name: metav1.GetControllerOf(worker).Name}
				Eventually(checkWorker(stsKey, 1, b)).Should(Succeed())
				Expect(k8sClient.Delete(ctx, a, client.GracePeriodSeconds(0))).To(Succeed())
				missing := testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(backup.Status.FailureReason).To(ContainSubstring("failed to get target pods"))
				})
				Eventually(missing).Should(Succeed())
				Expect(k8sClient.Delete(ctx, b, client.GracePeriodSeconds(0))).To(Succeed())
				Eventually(checkWorker(stsKey, 0, b)).Should(Succeed())
				Expect(k8sClient.Delete(ctx, worker, client.GracePeriodSeconds(0))).To(Succeed())
				next := makeTarget(b.Name, "node-c", "b", "data-b-0")
				Eventually(checkWorker(stsKey, 1, next)).Should(Succeed())
				Eventually(missing).Should(Succeed())
			},
				Entry("emptyDir first", true, false),
				Entry("emptyDir last", false, false),
				Entry("All first", true, true),
				Entry("All last", false, true),
			)

			DescribeTable("preserves running actions on a stale backup retry", func(aFirst, invalidPort bool) {
				key, a, _, _, _ := startTwoArchives(aFirst)
				scheduled := &dpv1alpha1.Backup{}
				Expect(k8sClient.Get(ctx, key, scheduled)).To(Succeed())

				// Drive the phase handlers on a separate Backup so the manager cannot
				// refresh the initial snapshot between the two Running reconciles.
				backup := testdp.NewFakeBackup(&testCtx, func(b *dpv1alpha1.Backup) {
					b.Name = "stale-" + string(scheduled.UID)
					b.Spec = scheduled.Spec
					b.Labels = scheduled.Labels
					b.Annotations = map[string]string{dptypes.SkipReconciliationAnnotationKey: "true"}
				})
				r := &BackupReconciler{Client: k8sClient, Scheme: k8sManager.GetScheme(), Recorder: k8sManager.GetEventRecorderFor("backup-controller")}
				req := intctrlutil.RequestCtx{Ctx: ctx, Req: ctrl.Request{NamespacedName: client.ObjectKeyFromObject(backup)}, Recorder: r.Recorder}
				read := func() *dpv1alpha1.Backup {
					current := &dpv1alpha1.Backup{}
					Expect(k8sClient.Get(ctx, req.Req.NamespacedName, current)).To(Succeed())
					return current
				}
				_, err := r.handleNewPhase(req, backup)
				Expect(err).NotTo(HaveOccurred())
				initial := read()
				Expect(initial.Status.Actions).To(ContainElement(HaveField("Phase", dpv1alpha1.ActionPhaseNew)))
				_, err = r.handleRunningPhase(req, initial.DeepCopy())
				Expect(err).NotTo(HaveOccurred())
				running := read()
				Expect(running.Status.Actions).To(HaveLen(2))
				Expect(running.Status.Actions).To(HaveEach(HaveField("Phase", dpv1alpha1.ActionPhaseRunning)))

				By("observing a target change before the Backup cache catches up")
				reason := "failed to get target pods"
				if invalidPort {
					// Building the second action fails after the first action has run.
					policyKey := client.ObjectKey{Namespace: key.Namespace, Name: scheduled.Spec.BackupPolicyName}
					Eventually(testapps.GetAndChangeObj(&testCtx, policyKey, func(bp *dpv1alpha1.BackupPolicy) {
						bp.Spec.BackupMethods[0].Targets[1].ContainerPort = &dpv1alpha1.ContainerPort{ContainerName: "db", PortName: "missing"}
					})).Should(Succeed())
					reason = "containerPort of targetPod is not found"
				} else {
					Expect(k8sClient.Delete(ctx, a, client.GracePeriodSeconds(0))).To(Succeed())
				}
				_, err = r.handleRunningPhase(req, initial)
				Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected a stale status conflict, got %v", err)
				current := read()
				Expect(current.Status.Actions).To(Equal(running.Status.Actions))

				By("retrying from the persisted status while the target is still unavailable")
				_, err = r.handleRunningPhase(req, current)
				Expect(err).To(MatchError(ContainSubstring(reason)))
				current = read()
				Expect(current.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
				Expect(current.Status.Actions).To(HaveLen(2))
				Expect(current.Status.Actions).To(HaveEach(HaveField("Phase", dpv1alpha1.ActionPhaseRunning)))
			},
				Entry("missing target first", true, false),
				Entry("missing target last", false, false),
				Entry("invalid port on the second target", false, true),
			)

			It("keeps a ready template target until the worker is observed", func() {
				current := makeTarget("db-1", "node-b", "primary", clusterInfo.TargetPVC)
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					bp.Spec.Target.PodSelector.MatchLabels[constant.RoleLabelKey] = "primary"
				})
				Eventually(checkWorker(key, 1, current)).Should(Succeed())

				By("making a lower-index peer eligible before the worker Pod is visible")
				peer := makeTarget("db-0", "node-a", "primary", "data-db-0")
				r := &BackupReconciler{Client: k8sClient, Scheme: k8sManager.GetScheme(), Recorder: k8sManager.GetEventRecorderFor("backup-controller")}
				Eventually(func() error {
					_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
					return err
				}).Should(Succeed())
				Consistently(checkWorker(key, 1, current), time.Second).Should(Succeed())

				By("reselecting if the template target loses its role")
				Expect(testapps.ChangeObj(&testCtx, current, func(p *corev1.Pod) {
					delete(p.Labels, constant.RoleLabelKey)
				})).To(Succeed())
				Eventually(checkWorker(key, 1, peer)).Should(Succeed())
			})

			DescribeTable("switches when the target loses readiness after its worker has failed", func(aFirst bool) {
				key, a, b, worker, _ := startTwoArchives(aFirst)
				next := makeTarget("a-1", "node-c", "a", "data-a-1")
				stsKey := client.ObjectKey{Namespace: key.Namespace, Name: metav1.GetControllerOf(worker).Name}
				checkActions := func(target string, phase dpv1alpha1.ActionPhase) func(Gomega) {
					return testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
						phases := map[string]dpv1alpha1.ActionPhase{}
						for _, act := range backup.Status.Actions {
							phases[act.TargetPodName] = act.Phase
						}
						g.Expect(phases[target]).To(Equal(phase))
						g.Expect(phases[b.Name]).To(Equal(dpv1alpha1.ActionPhaseRunning))
					})
				}
				Eventually(checkWorker(stsKey, 1, a)).Should(Succeed())
				failArchivePod(worker, -time.Second)
				failed := checkActions(a.Name, dpv1alpha1.ActionPhaseFailed)
				Eventually(failed).Should(Succeed())
				Consistently(failed, time.Second).Should(Succeed())
				Consistently(checkWorker(stsKey, 1, a), time.Second).Should(Succeed())

				By("only waking the failed target, independently of error retries")
				r := &BackupReconciler{Client: k8sClient}
				q := workqueue.NewRateLimitingQueue(workqueue.DefaultControllerRateLimiter())
				defer q.ShutDown()
				h := r.archiveTargetPodHandler()
				loseReadiness := func(pod *corev1.Pod) {
					notReady := pod.DeepCopy()
					notReady.Status.Conditions[0].Status = corev1.ConditionFalse
					h.Update(ctx, event.UpdateEvent{ObjectOld: pod, ObjectNew: notReady}, q)
				}
				loseReadiness(b)
				Expect(q.Len()).To(BeZero())
				loseReadiness(a)
				Expect(q.Len()).To(Equal(1))

				By("switching on readiness loss alone, without another worker event")
				Expect(testapps.ChangeObjStatus(&testCtx, a, func() {
					a.Status.Conditions[0].Status = corev1.ConditionFalse
				})).To(Succeed())
				Eventually(checkWorker(stsKey, 0, a), 5*time.Second).Should(Succeed())
				Expect(k8sClient.Delete(ctx, worker, client.GracePeriodSeconds(0))).To(Succeed())
				Eventually(checkWorker(stsKey, 1, next)).Should(Succeed())
				Eventually(checkActions(next.Name, dpv1alpha1.ActionPhaseRunning)).Should(Succeed())
			},
				Entry("failed worker first", true),
				Entry("failed worker last", false),
			)

			DescribeTable("rechecks the earliest archive failure despite a sibling failure", func(waitingFirst bool) {
				key, a, b, workerA, workerB := startTwoArchives(waitingFirst)

				nextA := makeTarget("a-1", "node-c", "a", "data-a-1")
				makeTarget("b-1", "node-d", "b", "data-b-1")
				for _, pod := range []*corev1.Pod{a, b} {
					Expect(testapps.ChangeObjStatus(&testCtx, pod, func() {
						pod.Status.Conditions[0].Status = corev1.ConditionFalse
					})).To(Succeed())
				}
				failArchivePod(workerB, intctrlutil.PodContainerFailedTimeout)
				failArchivePod(workerA, 4*time.Second)
				r := &BackupReconciler{
					Client: k8sClient, Scheme: k8sManager.GetScheme(),
					Recorder: k8sManager.GetEventRecorderFor("backup-controller"),
				}
				checkDeadline := func(worker *corev1.Pod) {
					Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(worker), worker)).To(Succeed())
					deadline := worker.Status.Conditions[0].LastTransitionTime.Add(intctrlutil.PodContainerFailedTimeout)
					Eventually(func(g Gomega) {
						start := time.Now()
						result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: key})
						g.Expect(err).NotTo(HaveOccurred())
						g.Expect(result.RequeueAfter).To(BeNumerically(">", 0))
						g.Expect(start.Add(result.RequeueAfter)).To(BeTemporally("<=", deadline))
						g.Expect(time.Now().Add(result.RequeueAfter)).To(BeTemporally(">=", deadline))
					}, 2*time.Second).Should(Succeed())
				}
				checkDeadline(workerA)
				By("keeping B's timeout after A times out")
				keyA := client.ObjectKey{Namespace: key.Namespace, Name: metav1.GetControllerOf(workerA).Name}
				Eventually(testapps.CheckObj(&testCtx, keyA, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).To(BeZero())
				}), 6*time.Second).Should(Succeed())
				checkDeadline(workerB)
				By("keeping B's timeout when A loses its replacement")
				Expect(k8sClient.Delete(ctx, nextA, client.GracePeriodSeconds(0))).To(Succeed())
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(backup.Status.FailureReason).To(ContainSubstring("failed to get target pods"))
				})).Should(Succeed())
				checkDeadline(workerB)
			},
				Entry("earlier deadline first", true),
				Entry("earlier deadline last", false),
			)

			DescribeTable("resumes an archive independently of a waiting sibling", func(waitingFirst, realFailure bool) {
				key, a, b, workerA, workerB := startTwoArchives(waitingFirst)
				checkStatus := func(phase dpv1alpha1.BackupPhase, phaseA dpv1alpha1.ActionPhase) func(Gomega) {
					return testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
						g.Expect(b.Status.Phase).To(Equal(phase))
						g.Expect(b.Status.Actions).To(HaveLen(2))
						phases := map[string]dpv1alpha1.ActionPhase{}
						for _, act := range b.Status.Actions {
							phases[act.ObjectRef.Name] = act.Phase
						}
						g.Expect(phases[metav1.GetControllerOf(workerA).Name]).To(Equal(phaseA))
						g.Expect(phases[metav1.GetControllerOf(workerB).Name]).To(Equal(dpv1alpha1.ActionPhaseRunning))
					})
				}
				healthy := checkStatus(dpv1alpha1.BackupPhaseRunning, dpv1alpha1.ActionPhaseRunning)
				Eventually(healthy).Should(Succeed())
				expected := checkStatus(dpv1alpha1.BackupPhaseFailed, dpv1alpha1.ActionPhaseRunning)
				if realFailure {
					By("recording an archive failure before its database is deleted")
					failArchivePod(workerA, -time.Second)
					expected = checkStatus(dpv1alpha1.BackupPhaseFailed, dpv1alpha1.ActionPhaseFailed)
					Eventually(expected).Should(Succeed())
					By("keeping the recorded failure while a replacement is ready and the old worker is exiting")
					replacement := makeTarget("a-1", "node-d", "a", "data-a-1")
					Expect(testapps.ChangeObj(&testCtx, a, func(p *corev1.Pod) {
						delete(p.Labels, constant.RoleLabelKey)
					})).To(Succeed())
					stsKey := client.ObjectKey{Namespace: key.Namespace, Name: metav1.GetControllerOf(workerA).Name}
					Eventually(testapps.CheckObj(&testCtx, stsKey, func(g Gomega, sts *appsv1.StatefulSet) {
						g.Expect(*sts.Spec.Replicas).To(BeZero())
					})).Should(Succeed())
					Consistently(expected, time.Second).Should(Succeed())
					Expect(k8sClient.Delete(ctx, replacement, client.GracePeriodSeconds(0))).To(Succeed())
				}
				release := func(target, worker *corev1.Pod) client.ObjectKey {
					stsKey := client.ObjectKey{Namespace: key.Namespace, Name: metav1.GetControllerOf(worker).Name}
					Expect(k8sClient.Delete(ctx, target, client.GracePeriodSeconds(0))).To(Succeed())
					Eventually(testapps.CheckObj(&testCtx, stsKey, func(g Gomega, sts *appsv1.StatefulSet) {
						g.Expect(*sts.Spec.Replicas).To(BeZero())
					})).Should(Succeed())
					Expect(k8sClient.Delete(ctx, worker, client.GracePeriodSeconds(0))).To(Succeed())
					return stsKey
				}
				By("keeping A paused while B moves to another node")
				keyA := release(a, workerA)
				keyB := release(b, workerB)
				makeTarget(b.Name, "node-c", "b", b.Spec.Volumes[0].PersistentVolumeClaim.ClaimName)
				Eventually(testapps.CheckObj(&testCtx, keyB, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).To(Equal(int32(1)))
					g.Expect(sts.Spec.Template.Spec.NodeSelector[corev1.LabelHostname]).To(Equal("node-c"))
				})).Should(Succeed())
				Eventually(expected).Should(Succeed())
				Consistently(expected, time.Second).Should(Succeed())
				Eventually(testapps.CheckObj(&testCtx, keyA, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).To(BeZero())
				})).Should(Succeed())
				makeTarget(a.Name, "node-a", "a", clusterInfo.TargetPVC)
				Eventually(testapps.CheckObj(&testCtx, keyA, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).To(Equal(int32(1)))
				})).Should(Succeed())
				Eventually(healthy).Should(Succeed())
			},
				Entry("waiting target first", true, false),
				Entry("waiting target last", false, false),
				Entry("a failed action stays failed until it resumes", true, true),
			)

			DescribeTable("checks archive failure on a NotReady target", func(fallbackReady, recovers bool) {
				old := makeTarget("db-0", "node-a", "standby", clusterInfo.TargetPVC)
				makePrimary := func() *corev1.Pod {
					return makeTarget("db-1", "node-b", "primary", "data-"+testdp.ClusterName+"-"+testdp.ComponentName+"-1")
				}
				var next *corev1.Pod
				if fallbackReady {
					next = makePrimary()
				}
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					selector := bp.Spec.Target.PodSelector
					selector.MatchLabels[constant.RoleLabelKey] = "standby"
					selector.FallbackLabelSelector = selector.LabelSelector.DeepCopy()
					selector.FallbackLabelSelector.MatchLabels[constant.RoleLabelKey] = "primary"
				})
				sts := &appsv1.StatefulSet{}
				Eventually(func() error { return k8sClient.Get(ctx, key, sts) }).Should(Succeed())
				worker := createArchivePod(sts)
				checkStatus := func(phase dpv1alpha1.BackupPhase, actionPhase dpv1alpha1.ActionPhase, pod string) func(Gomega) {
					return testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
						g.Expect(b.Status.Phase).To(Equal(phase))
						g.Expect(b.Status.Actions).To(HaveLen(1))
						g.Expect(b.Status.Actions[0].Phase).To(Equal(actionPhase))
						g.Expect(b.Status.Actions[0].TargetPodName).To(Equal(pod))
					})
				}
				Eventually(checkStatus(dpv1alpha1.BackupPhaseRunning, dpv1alpha1.ActionPhaseRunning, old.Name)).Should(Succeed())
				Eventually(checkWorker(key, 1, old)).Should(Succeed())
				Expect(testapps.ChangeObjStatus(&testCtx, old, func() {
					old.Status.Conditions[0].Status = corev1.ConditionFalse
				})).To(Succeed())
				Eventually(testapps.GetAndChangeObj(&testCtx, key, func(b *dpv1alpha1.Backup) {
					if b.Annotations == nil {
						b.Annotations = map[string]string{}
					}
					b.Annotations[constant.ReconcileAnnotationKey] = "1"
				})).Should(Succeed())
				Consistently(checkWorker(key, 1, old), time.Second).Should(Succeed())

				if fallbackReady {
					By("waiting for the failure deadline without another Pod update")
					failArchivePod(worker, 4*time.Second)
					Consistently(checkWorker(key, 1, old), time.Second).Should(Succeed())
					if recovers {
						Expect(testapps.ChangeObjStatus(&testCtx, worker, func() {
							worker.Status.ContainerStatuses = nil
							testk8s.MockPodAvailable(worker, metav1.Now())
						})).To(Succeed())
						Consistently(checkWorker(key, 1, old), 4*time.Second).Should(Succeed())
						Eventually(checkStatus(dpv1alpha1.BackupPhaseRunning, dpv1alpha1.ActionPhaseRunning, old.Name)).Should(Succeed())
						return
					}
				} else {
					failArchivePod(worker, -time.Second)
					Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, b *dpv1alpha1.Backup) {
						g.Expect(b.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
						g.Expect(b.Status.FailureReason).To(ContainSubstring("failed to get target pods"))
					})).Should(Succeed())
					Consistently(checkWorker(key, 1, old), time.Second).Should(Succeed())
					next = makePrimary()
				}
				Eventually(checkWorker(key, 0, old), 7*time.Second).Should(Succeed())
				Eventually(checkStatus(dpv1alpha1.BackupPhaseFailed, dpv1alpha1.ActionPhaseFailed, old.Name)).Should(Succeed())
				Consistently(checkWorker(key, 0, old), time.Second).Should(Succeed())
				Expect(k8sClient.Delete(ctx, worker, client.GracePeriodSeconds(0))).To(Succeed())
				Eventually(checkWorker(key, 1, next)).Should(Succeed())
				Eventually(checkStatus(dpv1alpha1.BackupPhaseRunning, dpv1alpha1.ActionPhaseRunning, next.Name)).Should(Succeed())
			},
				Entry("switches at the deadline without another event", true, false),
				Entry("keeps a worker that recovers before the deadline", true, true),
				Entry("switches when the fallback becomes ready after the worker fails", false, false),
			)

			const (
				recreate      = "recreate"
				switchover    = "switchover"
				preferPrimary = "preferPrimary"
			)
			DescribeTable("releases the old archive PVC", func(scenario string) {
				old := makeTarget("db-0", "node-a", "primary", clusterInfo.TargetPVC)
				var next *corev1.Pod
				if scenario != recreate {
					next = makeTarget("db-1", "node-b", "secondary", "data-"+testdp.ClusterName+"-"+testdp.ComponentName+"-1")
				}
				key := startArchive(func(bp *dpv1alpha1.BackupPolicy) {
					selector := bp.Spec.Target.PodSelector
					selector.MatchLabels[constant.RoleLabelKey] = "primary"
					if scenario == preferPrimary {
						selector.FallbackLabelSelector = selector.LabelSelector.DeepCopy()
						selector.MatchLabels[constant.RoleLabelKey] = "preferred"
					}
				})
				sts := &appsv1.StatefulSet{}
				Eventually(func() error { return k8sClient.Get(ctx, key, sts) }).Should(Succeed())
				Expect(sts.Spec.Template.Spec.NodeSelector[corev1.LabelHostname]).To(Equal("node-a"))

				worker := createArchivePod(sts)
				checkReplicas := func(count int32, node string) func(Gomega) {
					return testapps.CheckObj(&testCtx, key, func(g Gomega, current *appsv1.StatefulSet) {
						g.Expect(*current.Spec.Replicas).To(Equal(count))
						g.Expect(current.Spec.Template.Spec.NodeSelector[corev1.LabelHostname]).To(Equal(node))
					})
				}

				checkBackup := func(phase dpv1alpha1.BackupPhase) func(Gomega) {
					return testapps.CheckObj(&testCtx, key, func(g Gomega, backup *dpv1alpha1.Backup) {
						g.Expect(backup.Status.Phase).To(Equal(phase))
						if phase == dpv1alpha1.BackupPhaseFailed {
							g.Expect(backup.Status.FailureReason).To(ContainSubstring("failed to get target pods"))
						}
						g.Expect(backup.Status.Actions).To(HaveLen(1))
						g.Expect(backup.Status.Actions[0].Phase).To(Equal(dpv1alpha1.ActionPhaseRunning))
					})
				}
				Eventually(checkBackup(dpv1alpha1.BackupPhaseRunning)).Should(Succeed())
				if scenario == switchover {
					By("making another instance eligible at the same priority")
					Expect(testapps.ChangeObj(&testCtx, next, func(p *corev1.Pod) {
						p.Labels[constant.RoleLabelKey] = "primary"
					})).To(Succeed())
				}
				if scenario != preferPrimary {
					By("keeping the archive when its target is temporarily not ready")
					Expect(testapps.ChangeObjStatus(&testCtx, old, func() {
						old.Status.Conditions[0].Status = corev1.ConditionFalse
					})).To(Succeed())
					if scenario == recreate {
						By("preserving the existing no-target status on a separate backup reconcile")
						Eventually(testapps.GetAndChangeObj(&testCtx, key, func(b *dpv1alpha1.Backup) {
							if b.Annotations == nil {
								b.Annotations = map[string]string{}
							}
							b.Annotations[constant.ReconcileAnnotationKey] = "1"
						})).Should(Succeed())
						Eventually(checkBackup(dpv1alpha1.BackupPhaseFailed)).Should(Succeed())
					}
					Consistently(checkReplicas(1, "node-a"), time.Second).Should(Succeed())
					Expect(testapps.ChangeObjStatus(&testCtx, old, func() {
						testk8s.MockPodAvailable(old, metav1.Now())
					})).To(Succeed())
					Eventually(checkBackup(dpv1alpha1.BackupPhaseRunning)).Should(Succeed())
				}

				switch scenario {
				case recreate:
					By("deleting the only target without a ready replacement")
					Expect(k8sClient.Delete(ctx, old, client.GracePeriodSeconds(0))).To(Succeed())
				case switchover:
					By("removing the archive target's role")
					Expect(testapps.ChangeObj(&testCtx, old, func(p *corev1.Pod) {
						p.Labels[constant.RoleLabelKey] = "secondary"
					})).To(Succeed())
				case preferPrimary:
					By("making a preferred instance available without touching the fallback or its worker")
					Expect(testapps.ChangeObj(&testCtx, next, func(p *corev1.Pod) {
						p.Labels[constant.RoleLabelKey] = "preferred"
					})).To(Succeed())
				}
				Eventually(checkReplicas(0, "node-a")).Should(Succeed())
				Consistently(checkReplicas(0, "node-a"), time.Second).Should(Succeed())

				By("resuming with the new instance's data volume only after the old Pod is gone")
				Expect(k8sClient.Delete(ctx, worker, client.GracePeriodSeconds(0))).To(Succeed())
				if scenario == recreate {
					Eventually(checkBackup(dpv1alpha1.BackupPhaseFailed)).Should(Succeed())
					next = makeTarget("db-0", "node-b", "primary", clusterInfo.TargetPVC)
				}
				Eventually(checkReplicas(1, "node-b")).Should(Succeed())
				Eventually(checkBackup(dpv1alpha1.BackupPhaseRunning)).Should(Succeed())
				Expect(k8sClient.Get(ctx, key, sts)).To(Succeed())
				Expect(sts.Spec.Template.Spec.Volumes).To(ContainElement(next.Spec.Volumes[0]))
				if scenario != recreate {
					Expect(sts.Spec.Template.Spec.Volumes).NotTo(ContainElement(old.Spec.Volumes[0]))
				}
			},
				Entry("when the only target is recreated on a different node", recreate),
				Entry("before switching to another ready instance", switchover),
				Entry("when a preferred instance supersedes the fallback", preferPrimary),
			)

			It("continue reconcile when continuous backup is Failed after fixing the issue", func() {
				By("create actionset and backupRepo for continuous backup")
				actionSet := testdp.NewFakeActionSet(&testCtx, nil)
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(actionSet), func(fetched *dpv1alpha1.ActionSet) {
					fetched.Spec.BackupType = dpv1alpha1.BackupTypeContinuous
				})).Should(Succeed())
				_ = testdp.NewFakeStorageProvider(&testCtx, nil)
				backupRepo, repoPVCName := testdp.NewFakeBackupRepo(&testCtx, nil)

				By("create backupPolicy with non-exist backupRepo")
				backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, func(bp *dpv1alpha1.BackupPolicy) {
					bp.Spec.BackupRepoName = pointer.String("non-exist-repo")
				})

				By("create a backupSchedule and enable continuous backup")
				backupSchedule := testdp.NewFakeBackupSchedule(&testCtx, func(schedule *dpv1alpha1.BackupSchedule) {
					schedule.Spec.Schedules[0].Enabled = pointer.Bool(true)
				})

				By("expect backup phase to Failed")
				backupName := dpbackup.GenerateCRNameByBackupSchedule(backupSchedule, testdp.BackupMethodName)
				backupKey := client.ObjectKey{Name: backupName, Namespace: testCtx.DefaultNamespace}
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseFailed))
				})).Should(Succeed())

				By("use the correct backupRepo")
				Expect(testapps.ChangeObj(&testCtx, backupPolicy, func(policy *dpv1alpha1.BackupPolicy) {
					policy.Spec.BackupRepoName = pointer.String(backupRepo.Name)
				})).Should(Succeed())

				By("expect backup phase to Running")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Status.PersistentVolumeClaimName).Should(Equal(repoPVCName))
				})).Should(Succeed())

				backup := &dpv1alpha1.Backup{}
				Expect(k8sClient.Get(ctx, backupKey, backup)).Should(Succeed())
				stsKey := client.ObjectKey{
					Name:      dpbackup.GenerateBackupStatefulSetName(backup, "", dpbackup.BackupDataJobNamePrefix),
					Namespace: testCtx.DefaultNamespace,
				}
				Eventually(testapps.CheckObjExists(&testCtx, backupKey, &appsv1.StatefulSet{}, true)).Should(Succeed())

				By("waiting for a matching target after the role is removed")
				Expect(testapps.ChangeObj(&testCtx, clusterInfo.TargetPod, func(pod *corev1.Pod) {
					pod.Labels[constant.AppManagedByLabelKey] = constant.AppName
					delete(pod.Labels, constant.RoleLabelKey)
				})).Should(Succeed())

				By("expect the replicas of statefulSet is 0")
				Eventually(testapps.CheckObj(&testCtx, stsKey, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).Should(BeEquivalentTo(0))
				})).Should(Succeed())

				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseFailed))
					g.Expect(fetched.Status.FailureReason).To(ContainSubstring("failed to get target pods"))
				})).Should(Succeed())

				By("mock target pod exists")
				Expect(testapps.ChangeObj(&testCtx, clusterInfo.TargetPod, func(pod *corev1.Pod) {
					clusterInfo.TargetPod.Labels[constant.RoleLabelKey] = testapps.Leader
				})).Should(Succeed())

				By("expect the replicas of statefulSet is 1")
				Eventually(testapps.CheckObj(&testCtx, stsKey, func(g Gomega, sts *appsv1.StatefulSet) {
					g.Expect(*sts.Spec.Replicas).Should(BeEquivalentTo(1))
				})).Should(Succeed())
			})

			It("completes the continuous backup when the target cluster is deleted", func() {
				By("create actionset and backupRepo for continuous backup")
				actionSet := testdp.NewFakeActionSet(&testCtx, nil)
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(actionSet), func(fetched *dpv1alpha1.ActionSet) {
					fetched.Spec.BackupType = dpv1alpha1.BackupTypeContinuous
				})).Should(Succeed())
				_ = testdp.NewFakeStorageProvider(&testCtx, nil)
				_, _ = testdp.NewFakeBackupRepo(&testCtx, nil)
				backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, nil)

				By("create a backupSchedule and enable continuous backup")
				backupSchedule := testdp.NewFakeBackupSchedule(&testCtx, func(schedule *dpv1alpha1.BackupSchedule) {
					schedule.Spec.Schedules[0].Enabled = pointer.Bool(true)
				})
				backupName := dpbackup.GenerateCRNameByBackupSchedule(backupSchedule, testdp.BackupMethodName)
				backupKey := client.ObjectKey{Name: backupName, Namespace: testCtx.DefaultNamespace}
				backup := &dpv1alpha1.Backup{}
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
					backup = fetched.DeepCopy()
				})).Should(Succeed())
				stsKey := client.ObjectKey{
					Name:      dpbackup.GenerateBackupStatefulSetName(backup, "", dpbackup.BackupDataJobNamePrefix),
					Namespace: testCtx.DefaultNamespace,
				}
				Eventually(testapps.CheckObjExists(&testCtx, stsKey, &appsv1.StatefulSet{}, true)).Should(Succeed())

				cluster := &kbappsv1.Cluster{}
				clusterKey := client.ObjectKeyFromObject(clusterInfo.Cluster)
				Expect(k8sClient.Get(ctx, clusterKey, cluster)).Should(Succeed())
				defer func() {
					if err := k8sClient.Get(ctx, clusterKey, cluster); err == nil {
						cluster.Finalizers = nil
						_ = k8sClient.Update(ctx, cluster)
						_ = k8sClient.Delete(ctx, cluster)
					}
					schedule := &dpv1alpha1.BackupSchedule{}
					if err := k8sClient.Get(ctx, client.ObjectKeyFromObject(backupSchedule), schedule); err == nil {
						_ = k8sClient.Delete(ctx, schedule)
					}
				}()

				By("mark the target cluster as deleting with a non-WipeOut termination policy")
				// Use a non-WipeOut termination policy so that the backup is not deleted by
				// the ClusterBackupReconciler, and the continuous backup has to be completed
				// by the backup controller itself.
				Expect(testapps.ChangeObj(&testCtx, cluster, func(c *kbappsv1.Cluster) {
					c.Spec.TerminationPolicy = kbappsv1.Delete
					c.Finalizers = append(c.Finalizers, "test/block-deletion")
				})).Should(Succeed())

				By("wait for the backup to be stable, so that no pending reconcile is in the queue")
				Consistently(func(g Gomega) {
					fetched := &dpv1alpha1.Backup{}
					g.Expect(k8sClient.Get(ctx, backupKey, fetched)).Should(Succeed())
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
				}, 5*time.Second, 500*time.Millisecond).Should(Succeed())

				By("delete the target cluster")
				Expect(k8sClient.Delete(ctx, cluster)).Should(Succeed())
				Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, fetched *kbappsv1.Cluster) {
					g.Expect(fetched.DeletionTimestamp.IsZero()).Should(BeFalse())
				})).Should(Succeed())

				By("delete the business pod to simulate the cluster deleting the business pods")
				Expect(client.IgnoreNotFound(k8sClient.Delete(ctx, clusterInfo.TargetPod))).Should(Succeed())

				By("expect the continuous backup to be completed and its worker statefulSet deleted without a manual trigger")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseCompleted))
				}), 30*time.Second, 200*time.Millisecond).Should(Succeed())
				Eventually(testapps.CheckObjExists(&testCtx, stsKey, &appsv1.StatefulSet{}, false), 30*time.Second, 200*time.Millisecond).Should(Succeed())
			})
		})
	})

	When("with backup repo", func() {
		var (
			repoPVCName string
			sp          *dpv1alpha1.StorageProvider
			repo        *dpv1alpha1.BackupRepo
		)

		BeforeEach(func() {
			By("creating backup repo")
			sp = testdp.NewFakeStorageProvider(&testCtx, nil)
			repo, repoPVCName = testdp.NewFakeBackupRepo(&testCtx, nil)

			By("creating actionSet")
			_ = testdp.NewFakeActionSet(&testCtx, nil)
		})

		Context("explicitly specify backup repo", func() {
			It("should use the backup repo specified in the policy", func() {
				By("creating backup policy and backup")
				_ = testdp.NewFakeBackupPolicy(&testCtx, nil)
				backup := testdp.NewFakeBackup(&testCtx, nil)
				By("checking backup, it should use the PVC from the backup repo")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.PersistentVolumeClaimName).Should(BeEquivalentTo(repoPVCName))
				})).Should(Succeed())
			})

			It("should use the backup repo specified in the backup object", func() {
				By("creating a second backup repo")
				repo2, repoPVCName2 := testdp.NewFakeBackupRepo(&testCtx, func(repo *dpv1alpha1.BackupRepo) {
					repo.Name += "2"
				})
				By("creating backup policy and backup")
				_ = testdp.NewFakeBackupPolicy(&testCtx, func(backupPolicy *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupRepoName = &repo.Name
				})
				backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					if backup.Labels == nil {
						backup.Labels = map[string]string{}
					}
					backup.Labels[dataProtectionBackupRepoKey] = repo2.Name
				})
				By("checking backup, it should use the PVC from repo2")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.PersistentVolumeClaimName).Should(BeEquivalentTo(repoPVCName2))
				})).Should(Succeed())
			})
		})

		Context("default backup repo", func() {
			It("should use the default backup repo if it's not specified", func() {
				By("creating backup policy and backup")
				_ = testdp.NewFakeBackupPolicy(&testCtx, func(backupPolicy *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupRepoName = nil
				})
				backup := testdp.NewFakeBackup(&testCtx, nil)
				By("checking backup, it should use the PVC from the backup repo")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.PersistentVolumeClaimName).Should(BeEquivalentTo(repoPVCName))
				})).Should(Succeed())
			})

			It("should associate the default backup repo with the backup object", func() {
				By("creating backup policy and backup")
				_ = testdp.NewFakeBackupPolicy(&testCtx, func(backupPolicy *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupRepoName = nil
				})
				backup := testdp.NewFakeBackup(&testCtx, nil)
				By("checking backup labels")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Labels[dataProtectionBackupRepoKey]).Should(BeEquivalentTo(repo.Name))
				})).Should(Succeed())

				By("creating backup2")
				backup2 := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
					backup.Name += "2"
				})
				By("checking backup2 labels")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup2), func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.PersistentVolumeClaimName).Should(BeEquivalentTo(repoPVCName))
					g.Expect(backup.Labels[dataProtectionBackupRepoKey]).Should(BeEquivalentTo(repo.Name))
				})).Should(Succeed())
			})

			Context("multiple default backup repos", func() {
				var repoPVCName2 string
				BeforeEach(func() {
					By("creating a second backup repo")
					sp2 := testdp.NewFakeStorageProvider(&testCtx, func(sp *dpv1alpha1.StorageProvider) {
						sp.Name += "2"
					})
					_, repoPVCName2 = testdp.NewFakeBackupRepo(&testCtx, func(repo *dpv1alpha1.BackupRepo) {
						repo.Name += "2"
						repo.Spec.StorageProviderRef = sp2.Name
					})
					By("creating backup policy")
					_ = testdp.NewFakeBackupPolicy(&testCtx, func(backupPolicy *dpv1alpha1.BackupPolicy) {
						// set backupRepoName in backupPolicy to nil to make it use the default backup repo
						backupPolicy.Spec.BackupRepoName = nil
					})
				})

				It("should fail if there are multiple default backup repos", func() {
					By("creating backup")
					backup := testdp.NewFakeBackup(&testCtx, nil)
					By("checking backup, it should fail because there are multiple default backup repos")
					Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
						g.Expect(backup.Status.Phase).Should(BeEquivalentTo(dpv1alpha1.BackupPhaseFailed))
						g.Expect(backup.Status.FailureReason).Should(ContainSubstring("multiple default BackupRepo found"))
					})).Should(Succeed())
				})

				It("should only repos in ready status can be selected as the default backup repo", func() {
					By("making repo to failed status")
					Eventually(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(sp),
						func(fetched *dpv1alpha1.StorageProvider) {
							fetched.Status.Phase = dpv1alpha1.StorageProviderNotReady
							fetched.Status.Conditions = nil
						})).ShouldNot(HaveOccurred())
					Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(repo),
						func(g Gomega, repo *dpv1alpha1.BackupRepo) {
							g.Expect(repo.Status.Phase).Should(BeEquivalentTo(dpv1alpha1.BackupRepoFailed))
						})).Should(Succeed())
					By("creating backup")
					backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
						backup.Name = "second-backup"
					})
					By("checking backup, it should use the PVC from repo2")
					Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
						g.Expect(backup.Status.PersistentVolumeClaimName).Should(BeEquivalentTo(repoPVCName2))
					})).Should(Succeed())
				})
			})
		})

		Context("no backup repo available", func() {
			It("should throw error", func() {
				By("making the backup repo as non-default")
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(repo), func(repo *dpv1alpha1.BackupRepo) {
					delete(repo.Annotations, dptypes.DefaultBackupRepoAnnotationKey)
				})).Should(Succeed())
				By("creating backup")
				_ = testdp.NewFakeBackupPolicy(&testCtx, func(backupPolicy *dpv1alpha1.BackupPolicy) {
					backupPolicy.Spec.BackupRepoName = nil
				})
				backup := testdp.NewFakeBackup(&testCtx, nil)
				By("checking backup, it should fail because the backup repo are not available")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, backup *dpv1alpha1.Backup) {
					g.Expect(backup.Status.Phase).Should(BeEquivalentTo(dpv1alpha1.BackupPhaseFailed))
					g.Expect(backup.Status.FailureReason).Should(ContainSubstring("no default BackupRepo found"))
				})).Should(Succeed())
			})
		})
	})

	When("use kopia", func() {
		var (
			backupPolicy *dpv1alpha1.BackupPolicy
			repoPVCName  string
			cluster      *kbappsv1.Cluster
		)

		BeforeEach(func() {
			By("creating an actionSet")
			actionSet := testdp.NewFakeActionSet(&testCtx, nil)

			By("creating storage provider")
			_ = testdp.NewFakeStorageProvider(&testCtx, nil)

			By("creating backup repo")
			_, repoPVCName = testdp.NewFakeBackupRepo(&testCtx, nil)

			By("creating a backupPolicy from actionSet: " + actionSet.Name)
			backupPolicy = testdp.NewFakeBackupPolicy(&testCtx, nil)

			cluster = clusterInfo.Cluster
		})

		Context("wait for gemini to handle", func() {
			var (
				backupKey types.NamespacedName
				backup    *dpv1alpha1.Backup
			)

			getJobKey := func() client.ObjectKey {
				return client.ObjectKey{
					Name:      dpbackup.GenerateBackupJobName(backup, dpbackup.BackupDataJobNamePrefix+"-0"),
					Namespace: backup.Namespace,
				}
			}

			BeforeEach(func() {
				By("making the backupPolicy to use kopia")
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(backupPolicy),
					func(policy *dpv1alpha1.BackupPolicy) {
						policy.Spec.UseKopia = true
					})).Should(Succeed())
				By("creating a backup from backupPolicy " + testdp.BackupPolicyName)
				backup = testdp.NewFakeBackup(&testCtx, nil)
				backupKey = client.ObjectKeyFromObject(backup)
			})

			It("should continue to process after gemini acknowledged", func() {
				By("check backup status")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).Should(BeEmpty())
				})).Should(Succeed())

				By("simulate gemini processing")
				Eventually(testapps.GetAndChangeObj(&testCtx, backupKey, func(backup *dpv1alpha1.Backup) {
					if backup.Annotations == nil {
						backup.Annotations = map[string]string{}
					}
					backup.Annotations[dptypes.GeminiAcknowledgedAnnotationKey] = trueVal
				})).Should(Succeed())

				By("check backup status again")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.PersistentVolumeClaimName).Should(Equal(repoPVCName))
					g.Expect(fetched.Status.Path).Should(Equal(dpbackup.BuildBaseBackupPath(fetched, "", backupPolicy.Spec.PathPrefix)))
					g.Expect(fetched.Status.KopiaRepoPath).Should(Equal(dpbackup.BuildKopiaRepoPath(fetched, "", backupPolicy.Spec.PathPrefix)))
					g.Expect(fetched.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseRunning))
					g.Expect(fetched.Annotations[constant.EncryptedSystemAccountsAnnotationKey]).ShouldNot(BeEmpty())
				})).Should(Succeed())

				testdp.PatchK8sJobStatus(&testCtx, getJobKey(), batchv1.JobComplete)

				By("backup job should have completed")
				Eventually(testapps.CheckObj(&testCtx, getJobKey(), func(g Gomega, fetched *batchv1.Job) {
					_, finishedType, _ := dputils.IsJobFinished(fetched)
					g.Expect(fetched.Labels[constant.AppManagedByLabelKey]).Should(Equal(dptypes.AppName))
					g.Expect(finishedType).To(Equal(batchv1.JobComplete))
				})).Should(Succeed())

				By("backup should have completed")
				Eventually(testapps.CheckObj(&testCtx, backupKey, func(g Gomega, fetched *dpv1alpha1.Backup) {
					g.Expect(fetched.Status.Phase).To(Equal(dpv1alpha1.BackupPhaseCompleted))
					g.Expect(fetched.Labels[dptypes.ClusterUIDLabelKey]).Should(Equal(string(cluster.UID)))
					g.Expect(fetched.Labels[constant.AppInstanceLabelKey]).Should(Equal(testdp.ClusterName))
					g.Expect(fetched.Labels[constant.KBAppComponentLabelKey]).Should(Equal(testdp.ComponentName))
					g.Expect(fetched.Labels[constant.AppManagedByLabelKey]).Should(Equal(dptypes.AppName))
					g.Expect(fetched.Annotations[constant.ClusterSnapshotAnnotationKey]).ShouldNot(BeEmpty())
				})).Should(Succeed())

				By("backup job should be deleted after backup completed")
				Eventually(testapps.CheckObjExists(&testCtx, getJobKey(), &batchv1.Job{}, false)).Should(Succeed())
			})
		})
	})
})
