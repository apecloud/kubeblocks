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

package backup

import (
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"github.com/stretchr/testify/require"
	v1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/pointer"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	ctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	dperrors "github.com/apecloud/kubeblocks/pkg/dataprotection/errors"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	"github.com/apecloud/kubeblocks/pkg/generics"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testdp "github.com/apecloud/kubeblocks/pkg/testutil/dataprotection"
)

func TestSchedulerReconcileReconfigureOpsStates(t *testing.T) {
	scheme := runtime.NewScheme()
	require.NoError(t, opsv1alpha1.AddToScheme(scheme))
	schedule := &dpv1alpha1.BackupSchedule{ObjectMeta: v1.ObjectMeta{Name: "schedule", Namespace: "ns"}}
	for _, tc := range []struct {
		phase   opsv1alpha1.OpsPhase
		wantErr ctrlutil.ErrorType
	}{
		{opsv1alpha1.OpsRunningPhase, ctrlutil.ErrorTypeRequeue},
		{opsv1alpha1.OpsSucceedPhase, ""},
		{opsv1alpha1.OpsFailedPhase, dperrors.ErrorTypeReconfigureFailed},
		{opsv1alpha1.OpsAbortedPhase, dperrors.ErrorTypeReconfigureFailed},
		{opsv1alpha1.OpsCancelledPhase, dperrors.ErrorTypeReconfigureFailed},
	} {
		t.Run(string(tc.phase), func(t *testing.T) {
			ops := &opsv1alpha1.OpsRequest{
				ObjectMeta: v1.ObjectMeta{
					Name:      "schedule-enable-1",
					Namespace: schedule.Namespace,
					Labels:    map[string]string{dptypes.BackupScheduleLabelKey: schedule.Name},
				},
				Status: opsv1alpha1.OpsRequestStatus{Phase: tc.phase},
			}
			s := &Scheduler{
				RequestCtx: ctrlutil.RequestCtx{Ctx: t.Context()},
				Client:     fake.NewClientBuilder().WithScheme(scheme).WithObjects(ops).Build(),
			}
			err := s.reconcileReconfigure(schedule)
			if tc.wantErr == "" {
				require.NoError(t, err)
				return
			}
			require.True(t, ctrlutil.IsTargetError(err, tc.wantErr), "got %v, want %s", err, tc.wantErr)
			if tc.wantErr == dperrors.ErrorTypeReconfigureFailed {
				require.ErrorContains(t, err, ops.Name)
				require.ErrorContains(t, err, string(tc.phase))
			}
		})
	}
}

var _ = Describe("Scheduler Test", func() {
	buildScheduler := func() *Scheduler {
		return &Scheduler{
			RequestCtx: ctrlutil.RequestCtx{
				Log:      logger,
				Ctx:      testCtx.Ctx,
				Recorder: recorder,
			},
			Client: testCtx.Cli,
		}
	}

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		// delete rest mocked objects
		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}
		testapps.ClearResources(&testCtx, generics.ClusterSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.PodSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.StorageClassSignature, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeSignature, true, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeClaimSignature, true, ml, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupPolicySignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupScheduleSignature, true, inNS)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ActionSetSignature, true, ml)
	}

	BeforeEach(func() {
		cleanEnv()
	})

	AfterEach(func() {
		cleanEnv()
	})

	When("with default settings", func() {
		var (
			backupPolicy   *dpv1alpha1.BackupPolicy
			backupSchedule *dpv1alpha1.BackupSchedule
			actionSet      *dpv1alpha1.ActionSet
			scheduler      *Scheduler
			cluster        *appsv1.Cluster
		)

		BeforeEach(func() {
			By("creating an actionSet")
			actionSet = testapps.CreateCustomizedObj(&testCtx, "backup/actionset.yaml",
				&dpv1alpha1.ActionSet{}, testapps.WithName(testdp.ActionSetName))
			clusterInfo := testdp.NewFakeCluster(&testCtx)
			cluster = clusterInfo.Cluster
			backupPolicy = testdp.NewBackupPolicyFactory(testCtx.DefaultNamespace, testdp.BackupPolicyName).
				SetBackupRepoName(testdp.BackupRepoName).
				SetPathPrefix(testdp.BackupPathPrefix).
				SetTarget(constant.AppInstanceLabelKey, testdp.ClusterName,
					constant.KBAppComponentLabelKey, testdp.ComponentName,
					constant.RoleLabelKey, constant.Leader).
				AddBackupMethod(testdp.BackupMethodName, false, actionSet.Name).
				AddBackupMethod(testdp.VSBackupMethodName, true, "").
				Create(&testCtx).GetObject()
			backupSchedule = testdp.NewFakeBackupSchedule(&testCtx, func(schedule *dpv1alpha1.BackupSchedule) {
				schedule.OwnerReferences = []v1.OwnerReference{
					{
						APIVersion: appsv1.APIVersion,
						Kind:       "Cluster",
						Name:       cluster.Name,
						UID:        cluster.UID,
					},
				}
			})

			scheduler = buildScheduler()
		})

		Context("test Schedule", func() {
			It("should schedule", func() {
				scheduler.BackupSchedule = backupSchedule
				scheduler.BackupPolicy = backupPolicy
				Expect(scheduler.Schedule()).Should(Succeed())
			})

			It("schedule should fail if invalid backup policy", func() {
				scheduler.BackupSchedule = backupSchedule
				scheduler.BackupPolicy = backupPolicy
				for i := range scheduler.BackupPolicy.Spec.BackupMethods {
					scheduler.BackupPolicy.Spec.BackupMethods[i].Name = "not-exist"
				}
				Expect(scheduler.Schedule()).ShouldNot(Succeed())
			})

			It("test schedule for continuous backup", func() {
				By("set actionSet type to Continuous")
				Expect(testapps.ChangeObj(&testCtx, actionSet, func(as *dpv1alpha1.ActionSet) {
					actionSet.Spec.BackupType = dpv1alpha1.BackupTypeContinuous
				})).Should(Succeed())

				By("enable backupMethod and do scheduling")
				Expect(testapps.ChangeObj(&testCtx, backupSchedule, func(schedule *dpv1alpha1.BackupSchedule) {
					for i, v := range backupSchedule.Spec.Schedules {
						if v.BackupMethod == testdp.BackupMethodName {
							backupSchedule.Spec.Schedules[i].Enabled = pointer.Bool(true)
							break
						}
					}
				})).Should(Succeed())

				scheduler.BackupPolicy = backupPolicy
				scheduler.BackupSchedule = backupSchedule
				Expect(scheduler.Schedule()).Should(Succeed())

				By("check the continuous backup created")
				backupName := GenerateCRNameByBackupSchedule(backupSchedule, testdp.BackupMethodName)
				Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKey{Name: backupName, Namespace: testCtx.DefaultNamespace},
					&dpv1alpha1.Backup{}, true)).Should(Succeed())

				By("re-create backupSchedule and enable the method")
				Expect(k8sClient.Delete(ctx, backupSchedule)).Should(Succeed())
				backupSchedule = testdp.NewFakeBackupSchedule(&testCtx, func(schedule *dpv1alpha1.BackupSchedule) {
					schedule.OwnerReferences = []v1.OwnerReference{
						{
							APIVersion: appsv1.APIVersion,
							Kind:       "Cluster",
							Name:       cluster.Name,
							UID:        cluster.UID,
						},
					}
					for i, v := range backupSchedule.Spec.Schedules {
						if v.BackupMethod == testdp.BackupMethodName {
							backupSchedule.Spec.Schedules[i].Enabled = pointer.Bool(true)
							break
						}
					}
				})
				By("Expect only one continuous backup to exist")
				scheduler.BackupSchedule = backupSchedule
				Expect(scheduler.Schedule()).Should(Succeed())
				Eventually(testapps.List(&testCtx, generics.BackupSignature, client.MatchingLabels{
					dptypes.BackupTypeLabelKey:     string(dpv1alpha1.BackupTypeContinuous),
					dptypes.BackupScheduleLabelKey: backupSchedule.Name,
				}, client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(1))
			})
		})
	})
})
