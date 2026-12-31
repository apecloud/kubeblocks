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
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	testclocks "k8s.io/utils/clock/testing"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"context"
	"errors"
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	restfake "k8s.io/client-go/rest/fake"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	dprestore "github.com/apecloud/kubeblocks/pkg/dataprotection/restore"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	"github.com/apecloud/kubeblocks/pkg/generics"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testdp "github.com/apecloud/kubeblocks/pkg/testutil/dataprotection"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

var _ = Describe("Restore Controller test", func() {
	const namespace2 = "test2"

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		ml := client.HasLabels{testCtx.TestObjLabelKey}

		cleanNamespaced := func(namespace string) {
			// delete rest mocked objects
			inNS := client.InNamespace(namespace)

			// namespaced
			testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ClusterSignature, true, inNS, ml)
			testapps.ClearResources(&testCtx, generics.ComponentSignature, inNS, ml)
			testapps.ClearResources(&testCtx, generics.PodSignature, inNS, ml)
			testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupSignature, true, inNS)

			// wait all backup to be deleted, otherwise the controller maybe create
			// job to delete the backup between the ClearResources function delete
			// the job and get the job list, resulting the ClearResources panic.
			Eventually(testapps.List(&testCtx, generics.BackupSignature, inNS)).Should(HaveLen(0))

			testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.JobSignature, true, inNS)
			testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.RestoreSignature, true, inNS)
			testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeClaimSignature, true, inNS)
			testapps.ClearResources(&testCtx, generics.SecretSignature, inNS, ml)
		}

		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.BackupRepoSignature, true, ml)

		cleanNamespaced(testCtx.DefaultNamespace)
		cleanNamespaced(namespace2)

		// non-namespaced
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ActionSetSignature, true, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.StorageClassSignature, true, ml)
		testapps.ClearResources(&testCtx, generics.StorageProviderSignature, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeSignature, true, ml)
	}

	ensureNamespace := func(name string) {
		Eventually(func(g Gomega) {
			obj := &corev1.Namespace{}
			obj.Name = name
			err := testCtx.Cli.Get(testCtx.Ctx, client.ObjectKeyFromObject(obj), &corev1.Namespace{})
			if err == nil {
				return
			}
			g.Expect(client.IgnoreNotFound(err)).Should(Succeed())
			err = testCtx.Cli.Create(testCtx.Ctx, obj)
			g.Expect(err).Should(Succeed())
		}).Should(Succeed())
	}

	BeforeEach(func() {
		cleanEnv()
		ensureNamespace(namespace2)
	})

	AfterEach(func() {
		cleanEnv()
	})

	When("restore controller test", func() {
		var (
			repo        *dpv1alpha1.BackupRepo
			repoPVCName string
			actionSet   *dpv1alpha1.ActionSet
			nodeName    = "minikube"
		)

		BeforeEach(func() {
			By("creating an actionSet")
			actionSet = testdp.NewFakeActionSet(&testCtx, nil)

			By("creating storage provider")
			_ = testdp.NewFakeStorageProvider(&testCtx, nil)

			By("creating a backupRepo")
			repo, repoPVCName = testdp.NewFakeBackupRepo(&testCtx, nil)
		})

		initResourcesAndWaitRestore := func(
			mockBackupCompleted,
			useVolumeSnapshot bool,
			backupType dpv1alpha1.BackupType,
			expectRestorePhase dpv1alpha1.RestorePhase,
			change func(f *testdp.MockRestoreFactory),
			changeBackupStatus func(b *dpv1alpha1.Backup),
			backupNames ...string,
		) *dpv1alpha1.Restore {
			By("create a completed backup")
			backup := mockBackupForRestore(actionSet.Name, repo.Name, repoPVCName, mockBackupCompleted,
				useVolumeSnapshot, backupType, backupNames...)
			if changeBackupStatus != nil {
				Expect(testapps.ChangeObjStatus(&testCtx, backup, func() {
					changeBackupStatus(backup)
				})).Should(Succeed())
			}
			By("create restore ")
			schedulingSpec := dpv1alpha1.SchedulingSpec{
				NodeName: nodeName,
			}
			restoreFactory := testdp.NewRestoreFactory(testCtx.DefaultNamespace, testdp.RestoreName).
				SetBackup(backup.Name, testCtx.DefaultNamespace).
				SetSchedulingSpec(schedulingSpec)

			change(restoreFactory)

			restore := restoreFactory.Create(&testCtx).GetObject()

			By(fmt.Sprintf("wait for restore is %s", expectRestorePhase))
			restoreKey := client.ObjectKeyFromObject(restore)
			Eventually(testapps.CheckObj(&testCtx, restoreKey, func(g Gomega, r *dpv1alpha1.Restore) {
				g.Expect(r.Status.Phase).Should(Equal(expectRestorePhase))
			})).Should(Succeed())
			return restore
		}

		checkJobAndPVCSCount := func(restore *dpv1alpha1.Restore, jobReplicas, pvcReplicas, startingIndex int) {
			Eventually(testapps.List(&testCtx, generics.JobSignature,
				client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
				client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(jobReplicas))

			pvcMatchingLabels := client.MatchingLabels{constant.AppManagedByLabelKey: "restore"}
			Eventually(testapps.List(&testCtx, generics.PersistentVolumeClaimSignature, pvcMatchingLabels,
				client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(pvcReplicas))

			By(fmt.Sprintf("pvc index should greater than or equal to %d", startingIndex))
			pvcList := &corev1.PersistentVolumeClaimList{}
			Expect(k8sClient.List(ctx, pvcList, pvcMatchingLabels,
				client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
			for _, v := range pvcList.Items {
				indexStr := string(v.Name[len(v.Name)-1])
				index, _ := strconv.Atoi(indexStr)
				Expect(index >= startingIndex).Should(BeTrue())
			}
		}

		checkJobSA := func(restore *dpv1alpha1.Restore, saName string) {
			jobList := &batchv1.JobList{}
			Expect(k8sClient.List(ctx, jobList,
				client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
				client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
			for _, v := range jobList.Items {
				Expect(v.Spec.Template.Spec.ServiceAccountName).WithOffset(1).
					Should(Equal(saName))
			}
		}

		mockRestoreJobsCompleted := func(restore *dpv1alpha1.Restore) {
			jobList := &batchv1.JobList{}
			Expect(k8sClient.List(ctx, jobList,
				client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
				client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
			for _, v := range jobList.Items {
				testdp.PatchK8sJobStatus(&testCtx, client.ObjectKeyFromObject(&v), batchv1.JobComplete)
			}
		}

		mockAndCheckRestoreCompleted := func(restore *dpv1alpha1.Restore) {
			By("mock jobs are completed")
			mockRestoreJobsCompleted(restore)

			By("wait for restore is completed")
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(restore), func(g Gomega, r *dpv1alpha1.Restore) {
				g.Expect(r.Status.Phase).Should(Equal(dpv1alpha1.RestorePhaseCompleted))
			})).Should(Succeed())
		}

		testRestoreWithVolumeClaimsTemplate := func(replicas, startingIndex int) {
			restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
				func(f *testdp.MockRestoreFactory) {
					f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
						testdp.DataVolumeMountPath, "", int32(replicas), int32(startingIndex), nil)
					// Note: should ignore this policy when podSelectionStrategy is Any of the source target.
					f.SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
				}, nil)

			By("expect restore jobs and pvcs are created")
			checkJobAndPVCSCount(restore, replicas, replicas, startingIndex)

			checkJobSA(restore, viper.GetString(dptypes.CfgKeyWorkerServiceAccountName))

			By("mock jobs are completed and wait for restore is completed")
			mockAndCheckRestoreCompleted(restore)
		}
		checkJobParametersEnv := func(restore *dpv1alpha1.Restore) {

			By("check parameters env in restore jobs")
			jobList := &batchv1.JobList{}
			Expect(k8sClient.List(ctx, jobList,
				client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
				client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
			for _, job := range jobList.Items {
				Expect(len(job.Spec.Template.Spec.Containers)).ShouldNot(BeZero())
				for _, c := range job.Spec.Template.Spec.Containers {
					if c.Name != dprestore.Restore {
						continue
					}
					count := 0
					for _, env := range c.Env {
						for _, param := range testdp.TestParameters {
							if param.Name == env.Name && param.Value == env.Value {
								count++
							}
						}
					}
					Expect(count).To(Equal(len(testdp.TestParameters)))
				}
			}
		}
		Context("with restore fails", func() {
			It("test restore is Failed when backup is not completed", func() {
				By("expect for restore is Failed ")
				initResourcesAndWaitRestore(false, false, "", dpv1alpha1.RestorePhaseFailed,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", int32(3), int32(0), nil)
					}, nil)
			})

			It("test restore is failed when check failed in new action", func() {
				By("expect for restore is Failed")
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseFailed,
					func(f *testdp.MockRestoreFactory) {
						f.Get().Spec.Backup.Name = "wrongBackup"
					}, nil)
				By("check status.conditions")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(restore), func(g Gomega, r *dpv1alpha1.Restore) {
					val := meta.IsStatusConditionFalse(r.Status.Conditions, dprestore.ConditionTypeRestoreCheckBackupRepo)
					g.Expect(val).Should(BeTrue())
				})).Should(Succeed())
			})

			It("test restore is failed when validate failed in new action", func() {
				By("expect for restore is Failed")
				restore := initResourcesAndWaitRestore(false, false, "", dpv1alpha1.RestorePhaseFailed, func(f *testdp.MockRestoreFactory) {
					f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
						testdp.DataVolumeMountPath, "", int32(3), int32(0), nil)
				}, nil)
				By("check status.conditions")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(restore), func(g Gomega, r *dpv1alpha1.Restore) {
					val := meta.IsStatusConditionFalse(r.Status.Conditions, dprestore.ConditionTypeRestoreValidationPassed)
					g.Expect(val).Should(BeTrue())
				})).Should(Succeed())
			})

			It("fails the restore when the parallel recovery Jobs fail", func() {
				By("expect for restore is Failed ")
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", int32(3), int32(0), nil)
					}, nil)

				By("wait for all parallel Jobs and PVCs")
				checkJobAndPVCSCount(restore, 3, 3, 0)

				By("mock restore job is Failed")
				jobList := &batchv1.JobList{}
				Expect(k8sClient.List(ctx, jobList,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())

				for _, v := range jobList.Items {
					testdp.PatchK8sJobStatus(&testCtx, client.ObjectKeyFromObject(&v), batchv1.JobFailed)
				}

				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(restore), func(g Gomega, r *dpv1alpha1.Restore) {
					g.Expect(r.Status.Phase).Should(Equal(dpv1alpha1.RestorePhaseFailed))
				})).Should(Succeed())
			})
		})

		Context("test prepareData stage", func() {
			It("test volumeClaimsTemplate when startingIndex is 0", func() {
				testRestoreWithVolumeClaimsTemplate(3, 0)
			})

			It("test volumeClaimsTemplate when startingIndex is 1", func() {
				testRestoreWithVolumeClaimsTemplate(2, 1)
			})
			It("test restore parameters", func() {
				By("set schema and parameters in actionSet")
				testdp.MockActionSetWithSchema(&testCtx, actionSet)
				replicas := 3
				startingIndex := 0
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", int32(replicas), int32(startingIndex), nil)
						// Note: should ignore this policy when podSelectionStrategy is Any of the source target.
						f.SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
						f.SetParameters(testdp.TestParameters)
					}, nil)

				By("expect restore jobs and pvcs are created")
				checkJobAndPVCSCount(restore, replicas, replicas, startingIndex)
				By("expect parameters env in restore jobs")
				checkJobParametersEnv(restore)
			})
			It("rejects Serial before creating recovery Jobs or target PVCs", func() {
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseFailed,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimRestorePolicy(dpv1alpha1.VolumeClaimRestorePolicySerial)
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", 2, 1, nil)
					}, nil)
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(restore), restore)).Should(Succeed())
				condition := meta.FindStatusCondition(restore.Status.Conditions, dprestore.ConditionTypeRestoreValidationPassed)
				Expect(condition).ShouldNot(BeNil())
				Expect(condition.Message).Should(ContainSubstring("Serial is no longer supported"))
				checkJobAndPVCSCount(restore, 0, 0, 1)
			})

			It("test dataSourceRef", func() {
				initResourcesAndWaitRestore(true, true, "", dpv1alpha1.RestorePhaseAsDataSource,
					func(f *testdp.MockRestoreFactory) {
						f.SetDataSourceRef(testdp.DataVolumeName, testdp.DataVolumeMountPath)
					}, nil)
			})

			It("test when dataRestorePolicy is OneToOne", func() {
				startingIndex := 0
				restoredReplicas := 2
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", int32(restoredReplicas), int32(startingIndex), nil)
						f.SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
					}, func(b *dpv1alpha1.Backup) {
						b.Status.Target.PodSelector.Strategy = dpv1alpha1.PodSelectionStrategyAll
						b.Status.Target.SelectedTargetPods = []string{"pod-0", "pod-1"}
					})

				By("wait to create two jobs and pvcs")
				checkJobAndPVCSCount(restore, restoredReplicas, restoredReplicas, 0)

				jobList := &batchv1.JobList{}
				Expect(k8sClient.List(ctx, jobList,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
				for _, v := range jobList.Items {
					var checkBackupBasePathPass bool
					index := v.Name[strings.LastIndex(v.Name, "-")+1:]
					// checks if the backupBasePath exits
					for _, env := range v.Spec.Template.Spec.Containers[0].Env {
						if env.Name == dptypes.DPBackupBasePath && strings.Contains(env.Value, fmt.Sprintf("pod-%s", index)) {
							checkBackupBasePathPass = true
							break
						}
					}
					Expect(checkBackupBasePathPass).Should(BeTrue())
				}

				By("mock jobs are completed and wait for restore is completed")
				mockAndCheckRestoreCompleted(restore)
			})

			It("test when dataRestorePolicy is OneToMany and sourceTargetPod is pod-0", func() {
				startingIndex := 0
				restoredReplicas := 2
				sourcePodName := "pod-0"
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", int32(restoredReplicas), int32(startingIndex), nil)
						f.SetPrepareDataRequiredPolicy(dpv1alpha1.OneToManyRestorePolicy, sourcePodName)
					}, func(b *dpv1alpha1.Backup) {
						b.Status.Target.PodSelector.Strategy = dpv1alpha1.PodSelectionStrategyAll
						b.Status.Target.SelectedTargetPods = []string{sourcePodName, "pod-1"}
					})

				By("wait to create two jobs and pvcs")
				checkJobAndPVCSCount(restore, restoredReplicas, restoredReplicas, 0)
				jobList := &batchv1.JobList{}
				Expect(k8sClient.List(ctx, jobList,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
				for _, v := range jobList.Items {
					var checkBackupBasePathPass bool
					// checks if the backupBasePath exits
					for _, env := range v.Spec.Template.Spec.Containers[0].Env {
						if env.Name == dptypes.DPBackupBasePath && strings.Contains(env.Value, sourcePodName) {
							checkBackupBasePathPass = true
							break
						}
					}
					Expect(checkBackupBasePathPass).Should(BeTrue())
				}

				By("mock jobs are completed and wait for restore is completed")
				mockAndCheckRestoreCompleted(restore)
			})

		})

		Context("test postReady stage", func() {
			var _ *testdp.BackupClusterInfo
			BeforeEach(func() {
				By("fake a new cluster")
				_ = testdp.NewFakeCluster(&testCtx)
				testapps.NewComponentFactory(testCtx.DefaultNamespace,
					constant.GenerateClusterComponentName(testdp.ClusterName, testdp.ComponentName), "test-cmpd").
					SetServiceVersion("8.0.30").
					Create(&testCtx)
			})

			It("test post ready actions", func() {
				By("remove the prepareData stage for testing post ready actions")
				Expect(testapps.ChangeObj(&testCtx, actionSet, func(set *dpv1alpha1.ActionSet) {
					set.Spec.Restore.PrepareData = nil
				})).Should(Succeed())

				matchLabels := map[string]string{
					constant.AppInstanceLabelKey: testdp.ClusterName,
				}
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetConnectCredential(testdp.ClusterName).SetJobActionConfig(matchLabels).SetExecActionConfig(matchLabels)
					}, nil)

				By("wait for creating two exec jobs with the matchLabels")
				Eventually(testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(2))

				checkJobSA(restore, viper.GetString(dptypes.CfgKeyExecWorkerServiceAccountName))

				By("mock exec jobs are completed")
				mockRestoreJobsCompleted(restore)

				By("wait for creating a job of jobAction with the matchLabels, expect jobs count is 3(2+1)")
				Eventually(testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(3))

				By("mock jobs are completed and wait for restore is completed")
				mockAndCheckRestoreCompleted(restore)

				By("test deleting restore")
				Expect(k8sClient.Delete(ctx, restore)).Should(Succeed())
				Eventually(testapps.CheckObjExists(&testCtx, client.ObjectKeyFromObject(restore), restore, false)).Should(Succeed())
			})

			It("should complete an existing postReady job when target pod is no longer ready", func() {
				By("remove the prepareData stage for testing post ready actions")
				Expect(testapps.ChangeObj(&testCtx, actionSet, func(set *dpv1alpha1.ActionSet) {
					set.Spec.Restore.PrepareData = nil
				})).Should(Succeed())

				matchLabels := map[string]string{
					constant.AppInstanceLabelKey: testdp.ClusterName,
				}
				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetConnectCredential(testdp.ClusterName).SetJobActionConfig(matchLabels).SetExecActionConfig(matchLabels)
					}, nil)

				By("wait for creating two exec jobs with the matchLabels")
				Eventually(testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(2))

				By("mock exec jobs are completed")
				mockRestoreJobsCompleted(restore)

				By("wait for creating a job of jobAction with the matchLabels")
				Eventually(testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(3))

				By("make the target pods unavailable before the existing postReady job is observed as complete")
				podList := &corev1.PodList{}
				Expect(k8sClient.List(ctx, podList,
					client.MatchingLabels(matchLabels),
					client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
				Expect(podList.Items).ShouldNot(BeEmpty())
				for i := range podList.Items {
					pod := &podList.Items[i]
					Expect(testapps.ChangeObjStatus(&testCtx, pod, func() {
						pod.Status.Conditions = []corev1.PodCondition{{
							Type:               corev1.PodReady,
							Status:             corev1.ConditionFalse,
							LastTransitionTime: metav1.Now(),
						}}
					})).Should(Succeed())
				}

				By("expect the existing postReady job is tracked before rebuilding from unavailable target pods")
				Consistently(testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(3))

				By("mock all postReady jobs are completed")
				mockRestoreJobsCompleted(restore)

				By("wait for restore to complete from the existing job status")
				Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(restore), func(g Gomega, r *dpv1alpha1.Restore) {
					g.Expect(r.Status.Phase).Should(Equal(dpv1alpha1.RestorePhaseCompleted))
				})).Should(Succeed())
			})

			It("test jobAction env", func() {
				By("remove the prepareData stage for testing post ready actions")
				Expect(testapps.ChangeObj(&testCtx, actionSet, func(set *dpv1alpha1.ActionSet) {
					set.Spec.Restore.PrepareData = nil
				})).Should(Succeed())

				matchLabels := map[string]string{
					constant.AppInstanceLabelKey: testdp.ClusterName,
				}

				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetJobActionConfig(matchLabels).SetExecActionConfig(matchLabels)
					}, func(b *dpv1alpha1.Backup) {
						b.Status.Target.ConnectionCredential = nil
					})

				getJobKey := func(jobIndex int) client.ObjectKey {
					return client.ObjectKey{
						Name:      fmt.Sprintf("restore-post-ready-%s-%s-%d-%d", restore.UID[:8], restore.Spec.Backup.Name, 1, jobIndex),
						Namespace: restore.Namespace,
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
				By("wait for creating two exec jobs with the matchLabels")
				a := testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))
				Eventually(a).Should(HaveLen(2))

				checkJobSA(restore, viper.GetString(dptypes.CfgKeyExecWorkerServiceAccountName))

				By("mock exec jobs are completed")
				mockRestoreJobsCompleted(restore)

				By("wait for creating a job of jobAction with the matchLabels, expect jobs count is 3(2+1)")
				Eventually(testapps.List(&testCtx, generics.JobSignature,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(HaveLen(3))

				By("check backup job's port env")
				Eventually(testapps.CheckObj(&testCtx, getJobKey(0), func(g Gomega, fetched *batchv1.Job) {
					g.Expect(getDPDBPortEnv(&fetched.Spec.Template.Spec.Containers[0]).Value).Should(Equal(strconv.Itoa(testdp.PortNum)))
				})).Should(Succeed())

			})
			It("test parameters env", func() {
				By("set schema and parameters in actionSet")
				testdp.MockActionSetWithSchema(&testCtx, actionSet)
				By("remove the prepareData stage for testing post ready actions")
				Expect(testapps.ChangeObj(&testCtx, actionSet, func(set *dpv1alpha1.ActionSet) {
					set.Spec.Restore.PrepareData = nil
				})).Should(Succeed())

				matchLabels := map[string]string{
					constant.AppInstanceLabelKey: testdp.ClusterName,
				}

				restore := initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetJobActionConfig(matchLabels).SetExecActionConfig(matchLabels)
						f.SetParameters(testdp.TestParameters)
					}, func(b *dpv1alpha1.Backup) {
						b.Status.Target.ConnectionCredential = nil
					})
				By("expect parameters env in restore jobs")
				checkJobParametersEnv(restore)
			})
		})

		Context("test cross namespace", func() {
			It("should wait for preparation of backup repo", func() {
				By("creating a restore in a different namespace from backup")
				initResourcesAndWaitRestore(true, false, "", dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetNamespace(namespace2)
					}, nil)
			})
		})

		Context("test restore from incremental backup", func() {
			var (
				baseBackup       *dpv1alpha1.Backup
				parentBackupName string
				ancestorBackups  = []*dpv1alpha1.Backup{}
				cnt              = 0
				testClock        = testclocks.NewFakeClock(time.Now().Add(time.Hour))
			)

			genIncBackupName := func() string {
				cnt++
				return fmt.Sprintf("inc-backup-%d", cnt)
			}

			changeTimeRange := func(backup *dpv1alpha1.Backup) {
				backup.Status.TimeRange = &dpv1alpha1.BackupTimeRange{
					Start: &metav1.Time{},
					End:   &metav1.Time{},
				}
				// testClock is only used to mock timestamps in ascending order, Step() don't affect the real or logic time of test
				testClock.Step(time.Minute)
				backup.Status.TimeRange.Start.Time = testClock.Now()
				testClock.Step(time.Minute)
				backup.Status.TimeRange.End.Time = testClock.Now()
			}

			BeforeEach(func() {
				By("mock completed full backup and parent incremental backup")
				baseBackup = mockBackupForRestore(actionSet.Name, repo.Name, repoPVCName, true, false, dpv1alpha1.BackupTypeFull)
				Expect(testapps.ChangeObjStatus(&testCtx, baseBackup, func() { changeTimeRange(baseBackup) })).Should(Succeed())
				actionSet = testdp.NewFakeIncActionSet(&testCtx)
				parentBackupName = baseBackup.Name
				for i := 0; i < 3; i++ {
					backup := mockBackupForRestore(actionSet.Name, repo.Name, repoPVCName, true, false, dpv1alpha1.BackupTypeIncremental,
						genIncBackupName(), parentBackupName, baseBackup.Name)
					Expect(testapps.ChangeObjStatus(&testCtx, backup, func() { changeTimeRange(backup) })).Should(Succeed())
					ancestorBackups = append(ancestorBackups, backup)
					parentBackupName = backup.Name
				}
			})

			AfterEach(func() {
				ancestorBackups = []*dpv1alpha1.Backup{}
				cnt = 0
			})

			It("test restore from incremental backup", func() {
				replicas, startingIndex := 3, 0
				restore := initResourcesAndWaitRestore(true, false, dpv1alpha1.BackupTypeIncremental, dpv1alpha1.RestorePhaseRunning,
					func(f *testdp.MockRestoreFactory) {
						f.SetVolumeClaimsTemplate(testdp.MysqlTemplateName, testdp.DataVolumeName,
							testdp.DataVolumeMountPath, "", int32(replicas), int32(startingIndex), nil)
						f.SetPrepareDataRequiredPolicy(dpv1alpha1.OneToOneRestorePolicy, "")
					}, changeTimeRange, genIncBackupName(), parentBackupName, baseBackup.Name)

				By("wait for creating jobs and pvcs")
				checkJobAndPVCSCount(restore, replicas, replicas, 0)
				By("check job env")
				ancestorIncrementalBackupNames := []string{}
				for _, backup := range ancestorBackups {
					ancestorIncrementalBackupNames = append(ancestorIncrementalBackupNames, backup.Name)
				}
				expectedEnv := map[string]string{
					dptypes.DPAncestorIncrementalBackupNames: strings.Join(ancestorIncrementalBackupNames, ","),
					dptypes.DPBaseBackupName:                 baseBackup.Name,
				}
				jobList := &batchv1.JobList{}
				Expect(k8sClient.List(ctx, jobList,
					client.MatchingLabels{dprestore.DataProtectionRestoreLabelKey: restore.Name},
					client.InNamespace(testCtx.DefaultNamespace))).Should(Succeed())
				for _, job := range jobList.Items {
					cnt := 0
					for _, env := range job.Spec.Template.Spec.Containers[0].Env {
						if value, ok := expectedEnv[env.Name]; ok {
							Expect(env.Value).Should(Equal(value))
							cnt++
						}
					}
					Expect(cnt).To(Equal(len(expectedEnv)))
				}
				By("mock jobs are completed and wait for restore is completed")
				mockAndCheckRestoreCompleted(restore)
			})
		})
	})
})

func mockBackupForRestore(
	actionSetName, repoName, backupPVCName string,
	mockBackupCompleted, useVolumeSnapshotBackup bool,
	backupType dpv1alpha1.BackupType,
	backupNames ...string,
) *dpv1alpha1.Backup {
	backup := testdp.NewFakeBackup(&testCtx, func(backup *dpv1alpha1.Backup) {
		if len(backupNames) > 0 {
			backup.Name = backupNames[0]
		}
		if backupType == dpv1alpha1.BackupTypeIncremental {
			if len(backupNames) > 1 {
				backup.Spec.ParentBackupName = backupNames[1]
			}
			backup.Spec.BackupMethod = testdp.IncBackupMethodName
		}
	})
	// wait for backup is failed by backup controller.
	// it will be failed if the backupPolicy is not created.
	Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(backup), func(g Gomega, tmpBackup *dpv1alpha1.Backup) {
		g.Expect(tmpBackup.Status.Phase).Should(Equal(dpv1alpha1.BackupPhaseFailed))
	})).Should(Succeed())

	if mockBackupCompleted {
		// then mock backup to completed
		Expect(testapps.ChangeObjStatus(&testCtx, backup, func() {
			backupMethodName := testdp.BackupMethodName
			if useVolumeSnapshotBackup {
				backupMethodName = testdp.VSBackupMethodName
				testdp.MockBackupVSStatusActions(backup)
			}
			if backupType == dpv1alpha1.BackupTypeIncremental {
				backupMethodName = testdp.IncBackupMethodName
				if len(backupNames) > 2 {
					backup.Status.ParentBackupName = backupNames[1]
					backup.Status.BaseBackupName = backupNames[2]
				}
			}
			backup.Status.Path = "/backup-data" + "/" + backup.Name
			backup.Status.Phase = dpv1alpha1.BackupPhaseCompleted
			backup.Status.BackupRepoName = repoName
			backup.Status.PersistentVolumeClaimName = backupPVCName
			testdp.MockBackupStatusTarget(backup, dpv1alpha1.PodSelectionStrategyAny)
			backup.Status.Target.ContainerPort = &dpv1alpha1.ContainerPort{
				ContainerName: testdp.ContainerName + "-1",
				PortName:      testdp.PortName,
			}
			testdp.MockBackupStatusMethod(backup, backupMethodName, testdp.DataVolumeName, actionSetName)
		})).Should(Succeed())
	}
	return backup
}

func TestRestoreFailsWhenOneOfTheJobsHasFailed(t *testing.T) {
	const actionName = "postReady-0"
	for name, tt := range map[string]struct {
		recorded dpv1alpha1.RestoreActionStatus
		last     batchv1.JobConditionType
		expected dpv1alpha1.RestorePhase
	}{
		"all jobs completed":    {dpv1alpha1.RestoreActionCompleted, batchv1.JobComplete, dpv1alpha1.RestorePhaseCompleted},
		"only the first failed": {dpv1alpha1.RestoreActionFailed, batchv1.JobComplete, dpv1alpha1.RestorePhaseFailed},
		"only the last failed":  {dpv1alpha1.RestoreActionCompleted, batchv1.JobFailed, dpv1alpha1.RestorePhaseFailed},
	} {
		t.Run(name, func(t *testing.T) {
			actionSet := &dpv1alpha1.ActionSet{
				ObjectMeta: metav1.ObjectMeta{Name: "action-set"},
				Spec: dpv1alpha1.ActionSetSpec{BackupType: dpv1alpha1.BackupTypeFull, Restore: &dpv1alpha1.RestoreActionSpec{
					PostReady: []dpv1alpha1.ActionSpec{{Exec: &dpv1alpha1.ExecActionSpec{Command: []string{"load"}}}},
				}},
			}
			backup := &dpv1alpha1.Backup{
				ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "default"},
				Status: dpv1alpha1.BackupStatus{
					Phase:        dpv1alpha1.BackupPhaseCompleted,
					BackupMethod: &dpv1alpha1.BackupMethod{Name: "full", ActionSetName: actionSet.Name},
					Target: &dpv1alpha1.BackupStatusTarget{BackupTarget: dpv1alpha1.BackupTarget{
						PodSelector: &dpv1alpha1.PodSelector{Strategy: dpv1alpha1.PodSelectionStrategyAny},
					}},
				},
			}
			// one job for each target pod: the first one has finished in an earlier reconciliation, the last one finishes now.
			lastJob := &batchv1.Job{
				ObjectMeta: metav1.ObjectMeta{Name: "job-1", Namespace: "default",
					Labels: map[string]string{dprestore.DataProtectionRestoreLabelKey: "restore"}},
				Status: batchv1.JobStatus{Conditions: []batchv1.JobCondition{{Type: tt.last, Status: corev1.ConditionTrue, Message: "done"}}},
			}
			restore := &dpv1alpha1.Restore{
				ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: "default", UID: "restore-uid", Finalizers: []string{dptypes.DataProtectionFinalizerName}},
				Spec: dpv1alpha1.RestoreSpec{
					Backup:             dpv1alpha1.BackupRef{Name: backup.Name, Namespace: backup.Namespace},
					ServiceAccountName: "test-worker",
					ReadyConfig: &dpv1alpha1.ReadyConfig{ExecAction: &dpv1alpha1.ExecAction{Target: dpv1alpha1.ExecActionTarget{
						PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app": "db"}},
					}}},
				},
				Status: dpv1alpha1.RestoreStatus{
					Phase:          dpv1alpha1.RestorePhaseRunning,
					StartTimestamp: &metav1.Time{Time: time.Now()},
					Actions: dpv1alpha1.RestoreStatusActions{PostReady: []dpv1alpha1.RestoreStatusAction{
						{Name: actionName, BackupName: backup.Name, ObjectKey: dprestore.BuildJobKeyForActionStatus("job-0"), Status: tt.recorded},
						{Name: actionName, BackupName: backup.Name, ObjectKey: dprestore.BuildJobKeyForActionStatus(lastJob.Name), Status: dpv1alpha1.RestoreActionProcessing},
					}},
				},
			}
			scheme := policyTestScheme(t)
			cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(restore).
				WithObjects(actionSet, backup, lastJob, restore).Build()
			r := &RestoreReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(20)}
			_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(restore)})
			require.NoError(t, err)
			require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(restore), restore))
			require.Equal(t, tt.expected, restore.Status.Phase)
		})
	}
}

func policyTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, corev1.AddToScheme(scheme))
	require.NoError(t, batchv1.AddToScheme(scheme))
	require.NoError(t, dpv1alpha1.AddToScheme(scheme))
	return scheme
}

func TestRestoreFailedJobMessage(t *testing.T) {
	const collected = dptypes.LogCollectorOutput + ": original failure"
	for _, tc := range []struct {
		name    string
		stage   dpv1alpha1.RestoreStage
		overlap bool
		log     string
		want    string
	}{
		{"postReady concurrent collection", dpv1alpha1.PostReady, true, "original failure", collected},
		{"prepareData concurrent collection", dpv1alpha1.PrepareData, true, "original failure", collected},
		{"already collected", dpv1alpha1.PostReady, false, "original failure", collected},
		{"no logs", dpv1alpha1.PostReady, false, "", "BackoffLimitExceeded:retries exhausted"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			cli, restore, job := newFailedRestoreJob(t, tc.stage)
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(restore)}
			readAction := func() dpv1alpha1.RestoreStatusAction {
				require.NoError(t, cli.Get(ctx, req.NamespacedName, restore))
				actions := restore.Status.Actions.PostReady
				if tc.stage == dpv1alpha1.PrepareData {
					actions = restore.Status.Actions.PrepareData
				}
				require.Len(t, actions, 1)
				return actions[0]
			}
			collect := func() {
				httpClient := restfake.CreateHTTPClient(func(*http.Request) (*http.Response, error) {
					return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader(tc.log))}, nil
				})
				collector := LogCollectionReconciler{
					Client:     cli,
					RestConfig: &rest.Config{Host: "https://example.test", Transport: httpClient.Transport},
				}
				_, err := collector.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(job)})
				require.NoError(t, err)
				if tc.log != "" {
					require.Equal(t, collected, readAction().Message)
				}
			}
			r := RestoreReconciler{Client: cli, Scheme: cli.Scheme(), Recorder: record.NewFakeRecorder(20)}
			if tc.overlap {
				// Persist the log after Restore has been read, before the failed Job is processed.
				r.Client = interceptor.NewClient(cli, interceptor.Funcs{
					Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*dpv1alpha1.Backup); ok {
							collect()
						}
						return c.Get(ctx, key, obj, opts...)
					},
				})
				_, err := r.Reconcile(ctx, req)
				action := readAction()
				require.Equal(t, collected, action.Message)
				require.Equal(t, dpv1alpha1.RestoreActionProcessing, action.Status)
				require.Equal(t, dpv1alpha1.RestorePhaseRunning, restore.Status.Phase)
				require.True(t, apierrors.IsConflict(err), "expected a conflict, got %v", err)
				r.Client = cli
			} else {
				collect()
			}
			for range 2 {
				_, err := r.Reconcile(ctx, req)
				require.NoError(t, err)
				action := readAction()
				require.Equal(t, dpv1alpha1.RestorePhaseFailed, restore.Status.Phase)
				require.Equal(t, dpv1alpha1.RestoreActionFailed, action.Status)
				require.Equal(t, tc.want, action.Message)
			}
		})
	}
}

func newFailedRestoreJob(t *testing.T, stage dpv1alpha1.RestoreStage) (client.WithWatch, *dpv1alpha1.Restore, *batchv1.Job) {
	t.Helper()
	scheme := policyTestScheme(t)
	backup := &dpv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "default"}}
	backup.Status.Phase = dpv1alpha1.BackupPhaseCompleted
	testdp.MockBackupStatusTarget(backup, dpv1alpha1.PodSelectionStrategyAny)
	testdp.MockBackupStatusMethod(backup, "method", "data", "actions")
	as := &dpv1alpha1.ActionSet{ObjectMeta: metav1.ObjectMeta{Name: "actions"}}
	as.Spec.BackupType = dpv1alpha1.BackupTypeFull
	jobAction := &dpv1alpha1.JobActionSpec{
		BaseJobActionSpec: dpv1alpha1.BaseJobActionSpec{Image: "test", Command: []string{"restore"}},
	}
	factory := testdp.NewRestoreFactory(backup.Namespace, "restore").SetBackup(backup.Name, backup.Namespace).
		SetUID("restore-uid").AddFinalizers([]string{dptypes.DataProtectionFinalizerName})
	restore := factory.Get()
	actions := &restore.Status.Actions.PostReady
	if stage == dpv1alpha1.PrepareData {
		factory.AddVolumeClaim("data", "data", "/data", "test")
		as.Spec.Restore = &dpv1alpha1.RestoreActionSpec{PrepareData: jobAction}
		actions = &restore.Status.Actions.PrepareData
	} else {
		factory.SetJobActionConfig(map[string]string{"app": "target"})
		as.Spec.Restore = &dpv1alpha1.RestoreActionSpec{PostReady: []dpv1alpha1.ActionSpec{{Job: jobAction}}}
	}
	restore.Spec.ServiceAccountName = "worker"
	restore.Status.Phase = dpv1alpha1.RestorePhaseRunning
	restore.Status.StartTimestamp = ptr.To(metav1.Now())
	job := &batchv1.Job{ObjectMeta: metav1.ObjectMeta{
		Name: "task", Namespace: restore.Namespace, UID: "job-uid",
		Labels: dprestore.BuildRestoreLabels(restore.Name),
	}}
	require.NoError(t, ctrl.SetControllerReference(restore, job, scheme))
	job.Spec.Template.Spec.Containers = []corev1.Container{{Name: "restore", Image: "test"}}
	job.Status.Conditions = []batchv1.JobCondition{{
		Type: batchv1.JobFailed, Status: corev1.ConditionTrue, Reason: "BackoffLimitExceeded", Message: "retries exhausted",
	}}
	dprestore.SetRestoreStatusAction(actions, dpv1alpha1.RestoreStatusAction{
		Name: string(stage) + "-0", BackupName: backup.Name, ObjectKey: dprestore.BuildJobKeyForActionStatus(job.Name),
		Status: dpv1alpha1.RestoreActionProcessing,
	})
	pod := testapps.NewPodFactory(job.Namespace, "task-pod").AddLabels("job-name", job.Name).
		AddContainer(job.Spec.Template.Spec.Containers[0]).
		SetOwnerReferences("batch/v1", constant.JobKind, job).Get()
	pod.Status.Phase = corev1.PodFailed
	cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(restore).
		WithObjects(backup, as, restore, job, pod).Build()
	return cli, restore, job
}

func serialRestore() *dpv1alpha1.Restore {
	return &dpv1alpha1.Restore{
		ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: "default", UID: "restore-uid", Finalizers: []string{dptypes.DataProtectionFinalizerName}},
		Spec: dpv1alpha1.RestoreSpec{Backup: dpv1alpha1.BackupRef{Name: "backup", Namespace: "default"}, PrepareDataConfig: &dpv1alpha1.PrepareDataConfig{
			VolumeClaimRestorePolicy: dpv1alpha1.VolumeClaimRestorePolicySerial,
		}},
	}
}

func TestRestoreRejectsSerialBeforePreparingDependencies(t *testing.T) {
	for _, dataSource := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct", true: "dataSource"}[dataSource], func(t *testing.T) {
			restore := serialRestore()
			if dataSource {
				restore.Spec.PrepareDataConfig.DataSourceRef = &dpv1alpha1.VolumeConfig{VolumeSource: "data"}
			}
			scheme := policyTestScheme(t)
			cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(restore).WithObjects(restore).Build()
			r := &RestoreReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(20)}
			_, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(restore)})
			require.NoError(t, err)
			require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(restore), restore))
			require.Equal(t, dpv1alpha1.RestorePhaseFailed, restore.Status.Phase)
			condition := meta.FindStatusCondition(restore.Status.Conditions, dprestore.ConditionTypeRestoreValidationPassed)
			require.NotNil(t, condition)
			require.Contains(t, condition.Message, "Serial is no longer supported")
			jobs := &batchv1.JobList{}
			require.NoError(t, cli.List(context.Background(), jobs))
			require.Empty(t, jobs.Items)
			pvcs := &corev1.PersistentVolumeClaimList{}
			require.NoError(t, cli.List(context.Background(), pvcs))
			require.Empty(t, pvcs.Items)
		})
	}
}

func TestRestoreFromVolumeSnapshotReportsPVCErrors(t *testing.T) {
	newObjects := func() (*dpv1alpha1.Backup, *dpv1alpha1.Restore) {
		backup := &dpv1alpha1.Backup{
			ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "default"},
			Status: dpv1alpha1.BackupStatus{
				Phase:        dpv1alpha1.BackupPhaseCompleted,
				BackupMethod: &dpv1alpha1.BackupMethod{Name: "snapshot", SnapshotVolumes: ptr.To(true)},
				Target: &dpv1alpha1.BackupStatusTarget{BackupTarget: dpv1alpha1.BackupTarget{
					PodSelector: &dpv1alpha1.PodSelector{Strategy: dpv1alpha1.PodSelectionStrategyAny},
				}},
				Actions: []dpv1alpha1.ActionStatus{{
					VolumeSnapshots: []dpv1alpha1.VolumeSnapshotStatus{{Name: "snapshot-data", VolumeName: "data"}},
				}},
			},
		}
		restore := &dpv1alpha1.Restore{
			ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: "default", UID: "restore-uid", Finalizers: []string{dptypes.DataProtectionFinalizerName}},
			Spec: dpv1alpha1.RestoreSpec{
				Backup:             dpv1alpha1.BackupRef{Name: backup.Name, Namespace: backup.Namespace},
				ServiceAccountName: "test-worker",
				PrepareDataConfig: &dpv1alpha1.PrepareDataConfig{RestoreVolumeClaims: []dpv1alpha1.RestoreVolumeClaim{{
					ObjectMeta:   metav1.ObjectMeta{Name: "data-0"},
					VolumeConfig: dpv1alpha1.VolumeConfig{VolumeSource: "data"},
				}}},
			},
			Status: dpv1alpha1.RestoreStatus{Phase: dpv1alpha1.RestorePhaseRunning, StartTimestamp: &metav1.Time{Time: time.Now()}},
		}
		return backup, restore
	}
	// reconcile twice, since the first pass only records the status and drops a retryable error.
	reconcile := func(t *testing.T, backup *dpv1alpha1.Backup, restore *dpv1alpha1.Restore, createPVCErr error) error {
		scheme := policyTestScheme(t)
		cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(restore).WithObjects(backup, restore).
			WithInterceptorFuncs(interceptor.Funcs{
				Create: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
					if _, ok := obj.(*corev1.PersistentVolumeClaim); ok && createPVCErr != nil {
						return createPVCErr
					}
					return cli.Create(ctx, obj, opts...)
				},
			}).Build()
		r := &RestoreReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(20)}
		var err error
		for range 2 {
			_, err = r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(restore)})
		}
		require.NoError(t, cli.Get(context.Background(), client.ObjectKeyFromObject(restore), restore))
		return err
	}

	t.Run("fail the restore when the backup has no snapshot", func(t *testing.T) {
		backup, restore := newObjects()
		backup.Status.Actions = nil
		require.NoError(t, reconcile(t, backup, restore, nil))
		require.Equal(t, dpv1alpha1.RestorePhaseFailed, restore.Status.Phase)
		condition := meta.FindStatusCondition(restore.Status.Conditions, dprestore.ConditionTypeRestorePreparedData)
		require.NotNil(t, condition)
		require.Equal(t, dprestore.ReasonFailed, condition.Reason)
		require.Contains(t, condition.Message, "can not found the volumeSnapshot")
	})

	t.Run("retry when the PVC creation is rejected", func(t *testing.T) {
		backup, restore := newObjects()
		createPVCErr := errors.New("exceeded quota")
		require.ErrorIs(t, reconcile(t, backup, restore, createPVCErr), createPVCErr)
		require.Equal(t, dpv1alpha1.RestorePhaseRunning, restore.Status.Phase)
	})
}
