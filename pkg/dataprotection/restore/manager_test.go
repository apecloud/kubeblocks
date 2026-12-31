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

package restore

import (
	"context"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/utils"
	"github.com/apecloud/kubeblocks/pkg/generics"
	"github.com/apecloud/kubeblocks/pkg/testutil"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testdp "github.com/apecloud/kubeblocks/pkg/testutil/dataprotection"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

func postReadyJobEnvValues(job *batchv1.Job, name string) []string {
	var values []string
	for i := range job.Spec.Template.Spec.Containers[0].Env {
		env := job.Spec.Template.Spec.Containers[0].Env[i]
		if env.Name == name {
			values = append(values, env.Value)
		}
	}
	return values
}

func TestRestoreManagerPostReadyTargetEnv(t *testing.T) {
	const (
		namespace     = "default"
		clusterName   = "target"
		componentName = "mysql"
	)
	scheme := runtime.NewScheme()
	require.NoError(t, appsv1.AddToScheme(scheme))
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: clusterName},
		Spec:       appsv1.ClusterSpec{Topology: "shared-nothing"},
	}
	component := &appsv1.Component{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: namespace,
			Name:      constant.GenerateClusterComponentName(clusterName, componentName),
		},
		Spec: appsv1.ComponentSpec{
			ServiceVersion: "3.3.2",
			Instances: []appsv1.InstanceTemplate{
				{Name: "canary", ServiceVersion: "3.4.0"},
				{Name: "inherited"},
			},
		},
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster, component).Build()
	manager := &RestoreManager{Restore: &dpv1alpha1.Restore{}}
	reqCtx := intctrlutil.RequestCtx{Ctx: context.Background()}

	tests := []struct {
		name             string
		instanceTemplate string
		wantVersion      string
	}{
		{name: "component default", wantVersion: "3.3.2"},
		{name: "instance override", instanceTemplate: "canary", wantVersion: "3.4.0"},
		{name: "instance inherits component", instanceTemplate: "inherited", wantVersion: "3.3.2"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      "target-mysql-0",
				Labels: map[string]string{
					constant.AppInstanceLabelKey:           clusterName,
					constant.KBAppComponentLabelKey:        componentName,
					constant.KBAppInstanceTemplateLabelKey: tt.instanceTemplate,
				},
			}}

			env, err := manager.postReadyTargetEnv(reqCtx, cli, pod)

			require.NoError(t, err)
			require.Equal(t, []corev1.EnvVar{
				{Name: dptypes.DPTargetClusterTopology, Value: "shared-nothing"},
				{Name: dptypes.DPTargetServiceVersion, Value: tt.wantVersion},
			}, env)
		})
	}

	env, err := manager.postReadyTargetEnv(reqCtx, cli, &corev1.Pod{})
	require.NoError(t, err)
	require.Empty(t, env, "non-KubeBlocks target Pods must keep their existing behavior")
}

func newPITRBackup(name string, backupType dpv1alpha1.BackupType, end time.Time) *dpv1alpha1.Backup {
	method := strings.ToLower(string(backupType))
	backup := testdp.NewBackupFactory("ns", name).
		SetBackupPolicyName("policy").
		SetBackupMethod(method).
		SetLabels(map[string]string{
			dptypes.BackupTypeLabelKey:   string(backupType),
			dptypes.BackupPolicyLabelKey: "policy",
		}).Get()
	backup.Status.Phase = dpv1alpha1.BackupPhaseCompleted
	backup.Status.CompletionTimestamp = &metav1.Time{Time: end}
	backup.Status.BackupMethod = &dpv1alpha1.BackupMethod{Name: method, ActionSetName: method}
	return backup
}

func TestContinuousRestoreBaseBackupSelection(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, dpv1alpha1.AddToScheme(scheme))
	builder := fake.NewClientBuilder().WithScheme(scheme)
	for _, backupType := range []dpv1alpha1.BackupType{dpv1alpha1.BackupTypeFull, dpv1alpha1.BackupTypeIncremental, dpv1alpha1.BackupTypeContinuous} {
		builder.WithObjects(&dpv1alpha1.ActionSet{
			ObjectMeta: metav1.ObjectMeta{Name: strings.ToLower(string(backupType))},
			Spec: dpv1alpha1.ActionSetSpec{
				BackupType: backupType,
				Restore:    &dpv1alpha1.RestoreActionSpec{PrepareData: &dpv1alpha1.JobActionSpec{}},
			},
		})
	}

	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	at := func(minutes int) time.Time { return start.Add(time.Duration(minutes) * time.Minute) }
	continuous := newPITRBackup("continuous", dpv1alpha1.BackupTypeContinuous, at(5))
	continuous.Status.StartTimestamp = &metav1.Time{Time: start}
	full := newPITRBackup("full", dpv1alpha1.BackupTypeFull, at(1))
	incremental := newPITRBackup("incremental", dpv1alpha1.BackupTypeIncremental, at(3))
	incremental.Status.TimeRange = &dpv1alpha1.BackupTimeRange{End: &metav1.Time{Time: at(2)}}
	incremental.Status.BaseBackupName = full.Name
	incremental.Status.ParentBackupName = full.Name
	incremental.Status.BackupMethod.CompatibleMethod = full.Spec.BackupMethod
	nextIncremental := newPITRBackup("incremental-2", dpv1alpha1.BackupTypeIncremental, at(5))
	nextIncremental.Status.BaseBackupName = full.Name
	nextIncremental.Status.ParentBackupName = incremental.Name
	nextIncremental.Status.BackupMethod.CompatibleMethod = full.Spec.BackupMethod
	failed := newPITRBackup("failed", dpv1alpha1.BackupTypeFull, at(3))
	failed.Status.Phase = dpv1alpha1.BackupPhaseFailed
	other := newPITRBackup("other", dpv1alpha1.BackupTypeFull, at(3))
	other.Spec.BackupPolicyName = "other"
	other.Labels[dptypes.BackupPolicyLabelKey] = "other"
	cli := builder.WithObjects(continuous, full, incremental, nextIncremental, failed, other,
		newPITRBackup("old", dpv1alpha1.BackupTypeFull, at(-1)),
		newPITRBackup("full-tied", dpv1alpha1.BackupTypeFull, at(2)),
		newPITRBackup("latest", dpv1alpha1.BackupTypeFull, at(4)),
		newPITRBackup("z-full", dpv1alpha1.BackupTypeFull, at(5)),
	).Build()

	for _, tt := range []struct {
		name   string
		minute int
		want   string
	}{
		{"no backup in range", 0, ""},
		{"full at restore time", 1, full.Name},
		{"incremental wins a tie by name", 2, incremental.Name},
		{"skip failed and unrelated backups", 3, incremental.Name},
		{"newer full backup", 4, "latest"},
		{"full wins a tie by name", 5, "z-full"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			restore := &dpv1alpha1.Restore{ObjectMeta: metav1.ObjectMeta{Namespace: continuous.Namespace, Name: "restore"}}
			restore.Spec.Backup = dpv1alpha1.BackupRef{Namespace: continuous.Namespace, Name: continuous.Name}
			restore.Spec.RestoreTime = at(tt.minute).Format(time.RFC3339)
			mgr := &RestoreManager{Restore: restore}
			err := ValidateAndInitRestoreMGR(intctrlutil.RequestCtx{Ctx: t.Context()}, cli, mgr)
			if tt.want == "" {
				require.True(t, intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal))
				require.Empty(t, mgr.PrepareDataBackupSets)
				return
			}
			require.NoError(t, err)
			require.Len(t, mgr.PrepareDataBackupSets, 2)
			require.Equal(t, tt.want, mgr.PrepareDataBackupSets[0].Backup.Name)
			require.Equal(t, tt.want, mgr.PrepareDataBackupSets[1].BaseBackup.Name)
			if tt.want == incremental.Name {
				require.Equal(t, full.Name, mgr.PrepareDataBackupSets[0].BaseBackup.Name)
			}
		})
	}
}

func BenchmarkPITRBaseBackupSelection(b *testing.B) {
	scheme := runtime.NewScheme()
	require.NoError(b, dpv1alpha1.AddToScheme(scheme))
	start := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	continuous := newPITRBackup("continuous", dpv1alpha1.BackupTypeContinuous, start.Add(72*time.Hour))
	continuous.Status.StartTimestamp = &metav1.Time{Time: start}
	for _, n := range []int{30, 750, 3000} {
		b.Run(strconv.Itoa(n), func(b *testing.B) {
			var full, incremental dpv1alpha1.BackupList
			for _, i := range rand.New(rand.NewSource(42)).Perm(n) {
				list, backupType := &incremental, dpv1alpha1.BackupTypeIncremental
				if i%25 == 0 {
					list, backupType = &full, dpv1alpha1.BackupTypeFull
				}
				backup := newPITRBackup(fmt.Sprintf("backup-%d", i), backupType, start.Add(time.Duration(i)*time.Minute))
				list.Items = append(list.Items, *backup)
			}
			// Copy the two cached lists without paying for the fake client's JSON round trip.
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
				&dpv1alpha1.ActionSet{ObjectMeta: metav1.ObjectMeta{Name: "full"}},
				&dpv1alpha1.ActionSet{ObjectMeta: metav1.ObjectMeta{Name: "incremental"}},
			).WithInterceptorFuncs(interceptor.Funcs{
				List: func(_ context.Context, _ client.WithWatch, obj client.ObjectList, opts ...client.ListOption) error {
					selector := (&client.ListOptions{}).ApplyOptions(opts).LabelSelector
					for _, list := range []*dpv1alpha1.BackupList{&full, &incremental} {
						if selector.Matches(labels.Set(list.Items[0].Labels)) {
							list.DeepCopyInto(obj.(*dpv1alpha1.BackupList))
							return nil
						}
					}
					return fmt.Errorf("unexpected backup selector %s", selector)
				},
			}).Build()
			reqCtx := intctrlutil.RequestCtx{Ctx: b.Context()}
			mgr := &RestoreManager{}
			restoreTime := metav1.NewTime(start.Add(time.Duration(n/2) * time.Minute))
			want := fmt.Sprintf("backup-%d", n/2)
			b.ReportAllocs()
			for b.Loop() {
				got, err := mgr.getBaseBackupActionSetForContinuous(reqCtx, cli, continuous, restoreTime)
				if err != nil || got.Backup.Name != want {
					b.Fatalf("expected %s, got %v, error %v", want, got, err)
				}
			}
		})
	}
}

func TestBuildPrepareDataJobsWithoutBackupRepo(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, batchv1.AddToScheme(scheme))
	require.NoError(t, dpv1alpha1.AddToScheme(scheme))
	for _, useVolumeSnapshot := range []bool{true, false} {
		t.Run(fmt.Sprintf("useVolumeSnapshot=%t", useVolumeSnapshot), func(t *testing.T) {
			target := &dpv1alpha1.BackupStatusTarget{BackupTarget: dpv1alpha1.BackupTarget{
				PodSelector: &dpv1alpha1.PodSelector{Strategy: dpv1alpha1.PodSelectionStrategyAny},
			}}
			backupSet := BackupActionSet{
				UseVolumeSnapshot: useVolumeSnapshot,
				Backup: &dpv1alpha1.Backup{
					ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "default"},
					Status: dpv1alpha1.BackupStatus{
						Target: target,
						BackupMethod: &dpv1alpha1.BackupMethod{
							SnapshotVolumes: &useVolumeSnapshot,
							TargetVolumes: &dpv1alpha1.TargetVolumeInfo{
								VolumeMounts: []corev1.VolumeMount{{Name: "data", MountPath: "/data"}},
							},
						},
					},
				},
				ActionSet: &dpv1alpha1.ActionSet{Spec: dpv1alpha1.ActionSetSpec{
					Restore: &dpv1alpha1.RestoreActionSpec{PrepareData: &dpv1alpha1.JobActionSpec{
						BaseJobActionSpec: dpv1alpha1.BaseJobActionSpec{Image: "tools", Command: []string{"prepare"}},
					}},
				}},
			}
			restore := &dpv1alpha1.Restore{
				ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: "default", UID: "restore-uid"},
				Spec: dpv1alpha1.RestoreSpec{PrepareDataConfig: &dpv1alpha1.PrepareDataConfig{
					RestoreVolumeClaims: []dpv1alpha1.RestoreVolumeClaim{{
						ObjectMeta:   metav1.ObjectMeta{Name: "data-restored"},
						VolumeConfig: dpv1alpha1.VolumeConfig{VolumeSource: "data"},
					}},
				}},
			}
			cli := fake.NewClientBuilder().WithScheme(scheme).Build()
			manager := NewRestoreManager(restore, record.NewFakeRecorder(1), scheme, cli)

			jobs, err := manager.BuildPrepareDataJobs(intctrlutil.RequestCtx{Ctx: context.Background()}, cli, backupSet, target, "prepare")

			if !useVolumeSnapshot {
				require.True(t, intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal))
				require.ErrorContains(t, err, "has no backup repository")
				return
			}
			require.NoError(t, err)
			require.Len(t, jobs, 1)
			podSpec := jobs[0].Spec.Template.Spec
			require.Equal(t, []string{"prepare"}, podSpec.Containers[0].Command)
			for _, volume := range podSpec.Volumes {
				require.NotEqual(t, "dp-backup-data", volume.Name)
				require.NotEqual(t, "dp-datasafed-config", volume.Name)
			}
			require.Equal(t, "data-restored", podSpec.Volumes[0].PersistentVolumeClaim.ClaimName)
		})
	}
}

var _ = Describe("RestoreManager Test", func() {

	cleanEnv := func() {
		By("clean resources")
		// delete rest mocked objects
		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}

		// namespaced
		testapps.ClearResources(&testCtx, generics.PodSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.ClusterSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.ComponentSignature, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupSignature, true, inNS)

		// wait all backup to be deleted, otherwise the controller maybe create
		// job to delete the backup between the ClearResources function delete
		// the job and get the job list, resulting the ClearResources panic.
		Eventually(testapps.List(&testCtx, generics.BackupSignature, inNS)).Should(HaveLen(0))

		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.JobSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.RestoreSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeClaimSignature, true, inNS)

		// non-namespaced
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ActionSetSignature, true, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupRepoSignature, true, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.StorageClassSignature, true, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeSignature, true, ml)
	}

	BeforeEach(func() {
		cleanEnv()
	})

	AfterEach(func() {
		cleanEnv()
	})

	Context("with restore manager functions", func() {
		var (
			actionSet    *dpv1alpha1.ActionSet
			nodeName     = "minikube"
			replicas     = 2
			instanceName = "test"
		)

		BeforeEach(func() {
			By("create backup repo")
			repo := testdp.NewBackupRepoFactory("", testdp.BackupRepoName).
				SetStorageProviderRef(testdp.StorageProviderName).
				Create(&testCtx).GetObject()
			Expect(testapps.ChangeObjStatus(&testCtx, repo, func() {
				repo.Status.BackupPVCName = testdp.BackupPVCName
			})).Should(Succeed())

			By("create actionSet")
			actionSet = testapps.CreateCustomizedObj(&testCtx, "backup/actionset.yaml",
				&dpv1alpha1.ActionSet{}, testapps.WithName(testdp.ActionSetName))

		})

		mockBackupForRestore := func(
			testCtx *testutil.TestContext, actionSetName, backupPVCName string,
			mockBackupCompleted, useVolumeSnapshotBackup bool,
			backupType dpv1alpha1.BackupType,
			startTime, endTime string,
			backupName string,
		) *dpv1alpha1.Backup {
			backup := testdp.NewFakeBackup(testCtx, func(backup *dpv1alpha1.Backup) {
				if backup.Labels == nil {
					backup.Labels = make(map[string]string)
				}
				backup.Labels[dptypes.BackupTypeLabelKey] = string(backupType)
				backup.Labels[dptypes.BackupPolicyLabelKey] = testdp.BackupPolicyName
				if backupName != "" {
					backup.Name = backupName
				}
			})
			if mockBackupCompleted {
				// then mock backup to completed
				backupMethodName := testdp.BackupMethodName
				if useVolumeSnapshotBackup {
					backupMethodName = testdp.VSBackupMethodName
				}
				Expect(testapps.ChangeObjStatus(testCtx, backup, func() {
					var end *metav1.Time
					if endTime != "" {
						endTime, _ := time.Parse(time.RFC3339, endTime)
						end = &metav1.Time{Time: endTime}
					}
					var start *metav1.Time
					if startTime != "" {
						startTime, _ := time.Parse(time.RFC3339, startTime)
						start = &metav1.Time{Time: startTime}
					}
					backup.Status.Phase = dpv1alpha1.BackupPhaseCompleted
					backup.Status.BackupRepoName = testdp.BackupRepoName
					backup.Status.PersistentVolumeClaimName = backupPVCName
					testdp.MockBackupStatusTarget(backup, dpv1alpha1.PodSelectionStrategyAny)
					if useVolumeSnapshotBackup {
						testdp.MockBackupVSStatusActions(backup)
					}
					backup.Status.TimeRange = &dpv1alpha1.BackupTimeRange{
						TimeZone: "+08:00",
						Start:    start,
						End:      end,
					}
					testdp.MockBackupStatusMethod(backup, backupMethodName, testdp.DataVolumeName, actionSetName)
				})).Should(Succeed())
			}
			return backup
		}

		initResources := func(reqCtx intctrlutil.RequestCtx, _ int, useVolumeSnapshot bool, change func(f *testdp.MockRestoreFactory)) (*RestoreManager, *BackupActionSet) {
			By("create a completed backup")
			backup := mockBackupForRestore(&testCtx, actionSet.Name, testdp.BackupPVCName, true, useVolumeSnapshot, dpv1alpha1.BackupTypeFull, "", "2023-01-01T10:00:00Z", "")

			schedulingSpec := dpv1alpha1.SchedulingSpec{
				NodeName: nodeName,
			}

			By("create restore")
			restoreFactory := testdp.NewRestoreFactory(testCtx.DefaultNamespace, testdp.RestoreName).
				SetBackup(backup.Name, testCtx.DefaultNamespace).
				SetSchedulingSpec(schedulingSpec)

			change(restoreFactory)

			restore := restoreFactory.Create(&testCtx).Get()

			By("create restore manager")
			restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
			backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, backup.Name, testCtx.DefaultNamespace)
			Expect(err).ShouldNot(HaveOccurred())
			return restoreMGR, backupSet
		}

		checkPVC := func(startingIndex int, useVolumeSnapshot bool, managedBy string) {
			By("expect for pvcs are created")
			pvcMatchingLabels := client.MatchingLabels{constant.AppManagedByLabelKey: managedBy}
			Eventually(testapps.List(&testCtx, generics.PersistentVolumeClaimSignature, pvcMatchingLabels,
				client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(replicas))

			By(fmt.Sprintf("pvc index should greater than or equal to %d and dataSource can not be nil", startingIndex))
			pvcList := &corev1.PersistentVolumeClaimList{}
			Expect(k8sClient.List(ctx, pvcList, pvcMatchingLabels,
				client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
			for _, v := range pvcList.Items {
				parts := strings.Split(v.Name, "-")
				indexStr := parts[len(parts)-1]
				index, _ := strconv.Atoi(indexStr)
				Expect(index >= startingIndex).Should(BeTrue())
				if useVolumeSnapshot {
					Expect(v.Spec.DataSource).ShouldNot(BeNil())
				}
			}
		}

		getReqCtx := func() intctrlutil.RequestCtx {
			return intctrlutil.RequestCtx{
				Ctx: ctx,
				Req: ctrl.Request{
					NamespacedName: types.NamespacedName{
						Namespace: testCtx.DefaultNamespace,
					},
				},
			}
		}

		ensureNamespace := func(name string) {
			ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
			err := k8sClient.Create(ctx, ns)
			if err != nil {
				Expect(apierrors.IsAlreadyExists(err)).Should(BeTrue())
			}
		}

		newRestoreJob := func(namespace, name string, labels map[string]string) *batchv1.Job {
			return &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{
					Namespace: namespace,
					Name:      name,
					Labels:    labels,
				},
				Spec: batchv1.JobSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							RestartPolicy: corev1.RestartPolicyNever,
							Containers: []corev1.Container{{
								Name:  Restore,
								Image: "busybox",
							}},
						},
					},
				},
			}
		}

		checkVolumes := func(job *batchv1.Job, volumeName string, exist bool) {
			var volumeExist bool
			for _, v := range job.Spec.Template.Spec.Volumes {
				if v.Name == volumeName {
					volumeExist = true
					break
				}
			}
			Expect(volumeExist).Should(Equal(exist))
		}

		It("test with RestorePVCFromSnapshot function", func() {
			reqCtx := getReqCtx()
			startingIndex := 3
			templateName := "az-a"
			cmpName := "mysql"
			useVolumeSnapshot := true
			restoreMGR, backupSet := initResources(reqCtx, startingIndex, useVolumeSnapshot, func(f *testdp.MockRestoreFactory) {
				f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
					testdp.DataVolumeMountPath, "", int32(replicas), int32(startingIndex), map[string]string{
						constant.AppInstanceLabelKey:           instanceName,
						constant.KBAppComponentLabelKey:        cmpName,
						constant.KBAppInstanceTemplateLabelKey: templateName,
					}).
					SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
			})
			backupSet.Backup.Status.Target.PodSelector.Strategy = dpv1alpha1.PodSelectionStrategyAll
			backupSet.Backup.Status.Target.PodSelector.MatchLabels[constant.AppInstanceLabelKey] = "source"
			backupSet.Backup.Status.Target.PodSelector.MatchLabels[constant.KBAppComponentLabelKey] = cmpName
			backupSet.Backup.Status.Target.SelectedTargetPods = []string{"source-mysql-az-a-4", "source-mysql-az-a-3"}
			backupSet.Backup.Status.Actions = []dpv1alpha1.ActionStatus{
				{
					TargetPodName: "source-mysql-az-a-4",
					VolumeSnapshots: []dpv1alpha1.VolumeSnapshotStatus{{
						Name:       "snapshot-4",
						VolumeName: testdp.DataVolumeName,
					}},
				},
				{
					TargetPodName: "source-mysql-az-a-3",
					VolumeSnapshots: []dpv1alpha1.VolumeSnapshotStatus{{
						Name:       "snapshot-3",
						VolumeName: testdp.DataVolumeName,
					}},
				},
			}

			By("test RestorePVCFromSnapshot function")
			target := utils.GetBackupStatusTarget(backupSet.Backup, restoreMGR.Restore.Spec.Backup.SourceTargetName)
			Expect(restoreMGR.RestorePVCFromSnapshot(reqCtx, k8sClient, *backupSet, target)).Should(Succeed())

			checkPVC(startingIndex, useVolumeSnapshot, constant.AppName)
			for i := 0; i < replicas; i++ {
				pvc := &corev1.PersistentVolumeClaim{}
				Expect(k8sClient.Get(ctx, client.ObjectKey{
					Namespace: testCtx.DefaultNamespace,
					Name:      fmt.Sprintf("%s-%d", testdp.MysqlTemplateName, startingIndex+i),
				}, pvc)).Should(Succeed())
				Expect(pvc.Spec.DataSource).ShouldNot(BeNil())
				Expect(pvc.Spec.DataSource.Name).Should(Equal(fmt.Sprintf("snapshot-%d", startingIndex+i)))
			}
		})

		It("test with BuildPrepareDataJobs function and Parallel volumeRestorePolicy", func() {
			reqCtx := getReqCtx()
			startingIndex := 3
			cmpName := "mysql"
			restoreMGR, backupSet := initResources(reqCtx, startingIndex, false, func(f *testdp.MockRestoreFactory) {
				f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
					testdp.DataVolumeMountPath, "", int32(replicas), int32(startingIndex), map[string]string{
						constant.AppInstanceLabelKey:    instanceName,
						constant.KBAppComponentLabelKey: cmpName,
					}).SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
			})
			backupSet.Backup.Status.Path = "/repo/test/backup"
			backupSet.Backup.Status.Target.PodSelector.Strategy = dpv1alpha1.PodSelectionStrategyAll
			backupSet.Backup.Status.Target.PodSelector.MatchLabels[constant.AppInstanceLabelKey] = "source"
			backupSet.Backup.Status.Target.PodSelector.MatchLabels[constant.KBAppComponentLabelKey] = cmpName
			backupSet.Backup.Status.Target.SelectedTargetPods = []string{"source-mysql-4", "source-mysql-3"}

			By(fmt.Sprintf("test BuildPrepareDataJobs function, expect for %d jobs", replicas))
			actionSetName := "preparedata-0"
			target := utils.GetBackupStatusTarget(backupSet.Backup, restoreMGR.Restore.Spec.Backup.SourceTargetName)
			jobs, err := restoreMGR.BuildPrepareDataJobs(reqCtx, k8sClient, *backupSet, target, actionSetName)
			Expect(err).ShouldNot(HaveOccurred())
			// job contains the pvc's label
			Expect(jobs[0].Spec.Template.Labels[constant.AppInstanceLabelKey]).Should(Equal(instanceName))
			Expect(len(jobs)).Should(Equal(replicas))
			// image should be expanded by env
			Expect(jobs[0].Spec.Template.Spec.Containers[0].Image).Should(ContainSubstring(testdp.ImageTag))
			for i := 0; i < replicas; i++ {
				env := utils.CovertEnvToMap(jobs[i].Spec.Template.Spec.Containers[0].Env)
				Expect(env[dptypes.DPTargetRelativePath]).Should(Equal(fmt.Sprintf("source-mysql-%d", startingIndex+i)))
			}

			checkPVC(startingIndex, false, constant.AppName)
		})

		It("test with BuildPrepareDataJobs function with InstanceTemplates claims", func() {
			reqCtx := getReqCtx()
			startingIndex := 300
			templateName := "abc"
			cmpName := "mysql"
			restoreMGR, backupSet := initResources(reqCtx, startingIndex, false, func(f *testdp.MockRestoreFactory) {
				f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
					testdp.DataVolumeMountPath, "", int32(replicas), int32(startingIndex), map[string]string{
						constant.AppInstanceLabelKey:           instanceName,
						constant.KBAppComponentLabelKey:        cmpName,
						constant.KBAppInstanceTemplateLabelKey: templateName,
					}).SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
			})
			backupSet.Backup.Status.Path = "/repo/test/backup"
			backupSet.Backup.Status.Target.PodSelector.Strategy = dpv1alpha1.PodSelectionStrategyAll
			backupSet.Backup.Status.Target.PodSelector.MatchLabels[constant.AppInstanceLabelKey] = "source"
			backupSet.Backup.Status.Target.PodSelector.MatchLabels[constant.KBAppComponentLabelKey] = cmpName
			backupSet.Backup.Status.Target.SelectedTargetPods = []string{
				"source-mysql-other-301",
				"source-mysql-abc-301",
				"source-mysql-other-300",
				"source-mysql-abc-300",
			}
			By(fmt.Sprintf("test BuildPrepareDataJobs function, expect job label pod name contains template '%s' and ordinal correct", templateName))
			actionSetName := "preparedata-0"
			target := utils.GetBackupStatusTarget(backupSet.Backup, restoreMGR.Restore.Spec.Backup.SourceTargetName)
			jobs, err := restoreMGR.BuildPrepareDataJobs(reqCtx, k8sClient, *backupSet, target, actionSetName)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(len(jobs)).Should(Equal(replicas))
			// job label contains pod name and ordinal match
			for i := 0; i < replicas; i++ {
				Expect(jobs[i].Spec.Template.Labels[constant.KBAppPodNameLabelKey]).Should(Equal(fmt.Sprintf("%s-%s-%s-%d", instanceName, cmpName, templateName, startingIndex+i)))
				env := utils.CovertEnvToMap(jobs[i].Spec.Template.Spec.Containers[0].Env)
				Expect(env[dptypes.DPTargetRelativePath]).Should(Equal(fmt.Sprintf("source-mysql-%s-%d", templateName, startingIndex+i)))
			}

			checkPVC(startingIndex, false, constant.AppName)
		})

		It("should select the labeled controller-namespace action job instead of an unrelated same-name restore-namespace job", func() {
			controllerNamespace := "kb-system-existing-action"
			viper.Set(constant.CfgKeyCtrlrMgrNS, controllerNamespace)
			DeferCleanup(func() {
				viper.Set(constant.CfgKeyCtrlrMgrNS, "")
			})
			ensureNamespace(controllerNamespace)

			reqCtx := getReqCtx()
			restoreMGR, backupSet := initResources(reqCtx, 0, false, func(f *testdp.MockRestoreFactory) {})
			actionName := "postready-0"
			jobName := "restore-postready-existing"
			restoreMGR.Restore.Status.Actions.PostReady = []dpv1alpha1.RestoreStatusAction{{
				Name:       actionName,
				ObjectKey:  BuildJobKeyForActionStatus(jobName),
				BackupName: backupSet.Backup.Name,
				Status:     dpv1alpha1.RestoreActionProcessing,
			}}

			By("create an unrelated same-name job in the Restore namespace")
			Expect(k8sClient.Create(ctx, newRestoreJob(testCtx.DefaultNamespace, jobName, map[string]string{
				DataProtectionRestoreLabelKey: "another-restore",
			}))).Should(Succeed())

			By("create the real recorded exec job in the controller namespace")
			Expect(k8sClient.Create(ctx, newRestoreJob(controllerNamespace, jobName, map[string]string{
				DataProtectionRestoreLabelKey:          restoreMGR.Restore.Name,
				DataProtectionRestoreNamespaceLabelKey: restoreMGR.Restore.Namespace,
			}))).Should(Succeed())

			jobs, err := restoreMGR.GetExistingActionJobs(reqCtx, k8sClient, dpv1alpha1.PostReady, backupSet.Backup.Name, actionName)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(jobs).Should(HaveLen(1))
			Expect(jobs[0].Namespace).Should(Equal(controllerNamespace))
			Expect(jobs[0].Name).Should(Equal(jobName))
		})

		It("should not use a controller-namespace action job without the Restore namespace label", func() {
			controllerNamespace := "kb-system-wrong-restore-ns"
			viper.Set(constant.CfgKeyCtrlrMgrNS, controllerNamespace)
			DeferCleanup(func() {
				viper.Set(constant.CfgKeyCtrlrMgrNS, "")
			})
			ensureNamespace(controllerNamespace)

			reqCtx := getReqCtx()
			restoreMGR, backupSet := initResources(reqCtx, 0, false, func(f *testdp.MockRestoreFactory) {})
			actionName := "postready-0"
			jobName := "restore-postready-existing"
			restoreMGR.Restore.Status.Actions.PostReady = []dpv1alpha1.RestoreStatusAction{{
				Name:       actionName,
				ObjectKey:  BuildJobKeyForActionStatus(jobName),
				BackupName: backupSet.Backup.Name,
				Status:     dpv1alpha1.RestoreActionProcessing,
			}}

			By("create a same-name controller-namespace job that belongs to a different Restore namespace")
			Expect(k8sClient.Create(ctx, newRestoreJob(controllerNamespace, jobName, map[string]string{
				DataProtectionRestoreLabelKey:          restoreMGR.Restore.Name,
				DataProtectionRestoreNamespaceLabelKey: "another-namespace",
			}))).Should(Succeed())

			jobs, err := restoreMGR.GetExistingActionJobs(reqCtx, k8sClient, dpv1alpha1.PostReady, backupSet.Backup.Name, actionName)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(jobs).Should(BeNil())
		})

		It("should reject an existing same-name job with non-matching Restore labels during create-if-exists", func() {
			reqCtx := getReqCtx()
			restoreMGR, _ := initResources(reqCtx, 0, false, func(f *testdp.MockRestoreFactory) {})
			jobName := "restore-postready-existing"

			By("create an unrelated same-name job in the desired namespace")
			Expect(k8sClient.Create(ctx, newRestoreJob(testCtx.DefaultNamespace, jobName, map[string]string{
				DataProtectionRestoreLabelKey: "another-restore",
			}))).Should(Succeed())

			By("try to create the desired restore job with the same name")
			desiredJob := newRestoreJob(testCtx.DefaultNamespace, jobName, map[string]string{
				DataProtectionRestoreLabelKey: restoreMGR.Restore.Name,
			})
			jobs, err := restoreMGR.CreateJobsIfNotExist(reqCtx, k8sClient, restoreMGR.Restore, []*batchv1.Job{desiredJob})
			Expect(err).Should(MatchError(ContainSubstring("restore job name collision")))
			Expect(jobs).Should(BeNil())
		})

		testPostReady := func(existVolume bool) {
			kbNamespace := "kb-system"
			execWorkerServiceAccountName := "dp-exec-worker"
			viper.Set(constant.CfgKeyCtrlrMgrNS, kbNamespace)
			viper.Set(dptypes.CfgKeyExecWorkerServiceAccountName, execWorkerServiceAccountName)
			reqCtx := getReqCtx()
			matchLabels := map[string]string{
				constant.AppInstanceLabelKey: testdp.ClusterName,
			}
			restoreMGR, backupSet := initResources(reqCtx, 0, false, func(f *testdp.MockRestoreFactory) {
				f.SetConnectCredential(testdp.ClusterName).SetJobActionConfig(matchLabels).SetExecActionConfig(matchLabels)
			})
			restoreMGR.Restore.Spec.Env = append(restoreMGR.Restore.Spec.Env,
				corev1.EnvVar{Name: dptypes.DPTargetClusterTopology, Value: "spoofed-topology"},
				corev1.EnvVar{Name: dptypes.DPTargetServiceVersion, Value: "spoofed-version"})

			By("create cluster to restore")
			clusterInfo := testdp.NewFakeCluster(&testCtx)
			Expect(testapps.ChangeObj(&testCtx, clusterInfo.Cluster, func(cluster *appsv1.Cluster) {
				cluster.Spec.Topology = "shared-nothing"
			})).Should(Succeed())
			testapps.NewComponentFactory(testCtx.DefaultNamespace,
				constant.GenerateClusterComponentName(testdp.ClusterName, testdp.ComponentName), "test-cmpd").
				SetServiceVersion("3.3.2").
				AddInstances(appsv1.InstanceTemplate{Name: "canary", ServiceVersion: "3.4.0"}).
				Create(&testCtx)
			Expect(testapps.ChangeObj(&testCtx, clusterInfo.TargetPod, func(pod *corev1.Pod) {
				pod.Labels[constant.KBAppInstanceTemplateLabelKey] = "canary"
			})).Should(Succeed())

			By("test with execAction and expect for creating 2 exec job")
			target := utils.GetBackupStatusTarget(backupSet.Backup, restoreMGR.Restore.Spec.Backup.SourceTargetName)
			// step 0 is the execAction in actionSet
			jobs, err := restoreMGR.BuildPostReadyActionJobs(reqCtx, k8sClient, *backupSet, target, 0)
			Expect(err).ShouldNot(HaveOccurred())
			// the count of exec jobs should equal to the pods count of cluster
			Expect(len(jobs)).Should(Equal(2))
			Expect(jobs[0].Namespace).Should(Equal(kbNamespace))
			Expect(jobs[0].Spec.Template.Spec.ServiceAccountName).Should(Equal(execWorkerServiceAccountName))

			By("test with jobAction and expect for creating 1 job")
			// step 0 is the execAction in actionSet
			jobs, err = restoreMGR.BuildPostReadyActionJobs(reqCtx, k8sClient, *backupSet, target, 1)
			Expect(err).ShouldNot(HaveOccurred())
			// count of job should equal to 1
			Expect(len(jobs)).Should(Equal(1))
			Expect(postReadyJobEnvValues(jobs[0], dptypes.DPTargetClusterTopology)).Should(Equal([]string{"shared-nothing"}))
			Expect(postReadyJobEnvValues(jobs[0], dptypes.DPTargetServiceVersion)).Should(Equal([]string{"3.4.0"}))
			// test timeZone transform
			var backupStopTimeEnv string
			for _, v := range jobs[0].Spec.Template.Spec.Containers[0].Env {
				if v.Name == dptypes.DPBackupStopTime {
					backupStopTimeEnv = v.Value
					break
				}
			}
			Expect(backupStopTimeEnv).Should(Equal("2023-01-01 18:00:00"))
			checkVolumes(jobs[0], testdp.DataVolumeName, existVolume)
		}

		It("test with BuildPostReadyActionJobs function and run target pod node", func() {
			testPostReady(true)
		})

		It("test with BuildPostReadyActionJobs function and no need to run target pod node", func() {
			Expect(testapps.ChangeObj(&testCtx, actionSet, func(set *dpv1alpha1.ActionSet) {
				runTargetPodNode := false
				actionSet.Spec.Restore.PostReady[1].Job.RunOnTargetPodNode = &runTargetPodNode
			})).Should(Succeed())
			testPostReady(false)
		})

		Context("BuildContinuousRestoreManager", func() {
			const (
				continuousBackupStartTime = "2023-01-01T09:00:00Z"
				continuousBackupEndTime   = "2023-01-01T12:00:00Z"
			)

			createContinuousBackupAndRestore := func(restoreTime string) (*dpv1alpha1.Backup, *dpv1alpha1.Restore) {
				continuousBackup := mockBackupForRestore(
					&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeContinuous,
					continuousBackupStartTime, continuousBackupEndTime, "test-backup-continuous",
				)

				schedulingSpec := dpv1alpha1.SchedulingSpec{
					NodeName: nodeName,
				}

				restore := testdp.NewRestoreFactory(testCtx.DefaultNamespace, testdp.RestoreName).
					SetBackup(continuousBackup.Name, testCtx.DefaultNamespace).
					SetSchedulingSpec(schedulingSpec).
					Create(&testCtx).
					SetRestoreTime(restoreTime).
					Get()
				return continuousBackup, restore
			}

			It("returns a fatal error when the base Backup has no status.backupMethod", func() {
				baseBackup := mockBackupForRestore(
					&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeFull,
					"", "2023-01-01T10:00:00Z", "",
				)
				Expect(testapps.ChangeObjStatus(&testCtx, baseBackup, func() {
					baseBackup.Status.BackupMethod = nil
				})).Should(Succeed())

				continuousBackup, restore := createContinuousBackupAndRestore("2023-01-01T11:30:00Z")
				reqCtx := getReqCtx()
				restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
				backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
				Expect(err).ShouldNot(HaveOccurred())

				err = restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)
				Expect(err).Should(MatchError(ContainSubstring("status.backupMethod")))
				Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeFatal)).Should(BeTrue())
			})

			It("respects UnifyFullAndContinuousRestore annotation", func() {
				By("create a completed backup")
				_ = mockBackupForRestore(&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeFull, "", "2023-01-01T10:00:00Z", "")

				continuousBackup, restore := createContinuousBackupAndRestore("2023-01-01T11:30:00Z")

				By("create restore manager")
				reqCtx := getReqCtx()
				restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
				backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
				Expect(err).ShouldNot(HaveOccurred())

				Expect(restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)).Should(Succeed())
				Expect(restoreMGR.PostReadyBackupSets).Should(HaveLen(2))

				By("set UnifyFullAndContinuousRestore annotation")
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(actionSet), func(actionset *dpv1alpha1.ActionSet) {
					if actionset.Annotations == nil {
						actionset.Annotations = make(map[string]string)
					}
					actionset.Annotations[constant.SkipBaseBackupRestoreInPitrAnnotationKey] = "true"
				})).Should(Succeed())

				By("check length of backupsets")
				restoreMGR = NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
				backupSet, err = restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
				Expect(err).ShouldNot(HaveOccurred())

				Expect(restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)).Should(Succeed())
				Expect(restoreMGR.PostReadyBackupSets).Should(HaveLen(1))

			})

			When("restoreTime is at boundary values", func() {
				It("should fail when restoreTime equals backup start time", func() {
					_ = mockBackupForRestore(&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeFull, "", "2023-01-01T09:00:00Z", "")
					continuousBackup, restore := createContinuousBackupAndRestore(continuousBackupStartTime)

					reqCtx := getReqCtx()
					restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
					backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
					Expect(err).ShouldNot(HaveOccurred())

					_ = restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)
					Expect(restoreMGR.PostReadyBackupSets).Should(HaveLen(2))
				})

				It("should fail when restoreTime equals backup end time", func() {
					_ = mockBackupForRestore(&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeFull, "", "2023-01-01T10:00:00Z", "")
					continuousBackup, restore := createContinuousBackupAndRestore(continuousBackupEndTime)

					reqCtx := getReqCtx()
					restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
					backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
					Expect(err).ShouldNot(HaveOccurred())

					_ = restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)
					Expect(restoreMGR.PostReadyBackupSets).Should(HaveLen(2))
				})

				It("should failed when restoreTime is before backup start time", func() {
					_ = mockBackupForRestore(&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeFull, "", "2023-01-01T10:00:00Z", "")
					continuousBackup, restore := createContinuousBackupAndRestore("2023-01-01T08:00:00Z")

					reqCtx := getReqCtx()
					restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
					backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
					Expect(err).ShouldNot(HaveOccurred())

					err = restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)
					Expect(err).Should(HaveOccurred())
				})

				It("should failed when restoreTime is after backup end time", func() {
					_ = mockBackupForRestore(&testCtx, actionSet.Name, testdp.BackupPVCName, true, false, dpv1alpha1.BackupTypeFull, "", "2023-01-01T10:00:00Z", "")
					continuousBackup, restore := createContinuousBackupAndRestore("2023-01-01T13:00:00Z")

					reqCtx := getReqCtx()
					restoreMGR := NewRestoreManager(restore, recorder, k8sClient.Scheme(), k8sClient)
					backupSet, err := restoreMGR.GetBackupActionSetByNamespaced(reqCtx, k8sClient, continuousBackup.Name, testCtx.DefaultNamespace)
					Expect(err).ShouldNot(HaveOccurred())

					err = restoreMGR.BuildContinuousRestoreManager(reqCtx, k8sClient, *backupSet)
					Expect(err).Should(HaveOccurred())
				})
			})
		})
	})

})
