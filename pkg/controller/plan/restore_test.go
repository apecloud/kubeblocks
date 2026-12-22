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

package plan

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	"github.com/apecloud/kubeblocks/pkg/generics"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testdp "github.com/apecloud/kubeblocks/pkg/testutil/dataprotection"
)

func TestBuildPrepareDataRestorePreservesBackupNamespace(t *testing.T) {
	manager := NewRestoreManager(context.Background(), nil, &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "target", Namespace: "target", UID: "12345678"},
	}, nil, nil, 1, 0)
	comp := &component.SynthesizedComponent{
		Name: "mysql",
		VolumeClaimTemplates: []corev1.PersistentVolumeClaimTemplate{{
			ObjectMeta: metav1.ObjectMeta{Name: "data"},
		}},
	}
	backup := &dpv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "source"},
		Status: dpv1alpha1.BackupStatus{BackupMethod: &dpv1alpha1.BackupMethod{
			TargetVolumes: &dpv1alpha1.TargetVolumeInfo{Volumes: []string{"data"}},
		}},
	}

	restore, err := manager.BuildPrepareDataRestore(comp, backup, nil)
	if err != nil {
		t.Fatalf("BuildPrepareDataRestore() error = %v", err)
	}
	if restore.Spec.Backup.Namespace != backup.Namespace {
		t.Fatalf("backup namespace = %q, want %q", restore.Spec.Backup.Namespace, backup.Namespace)
	}
}

var _ = Describe("Restore", func() {
	const backupName = "test-backup-job"
	const sourceCluster = "source-cluster"

	var (
		randomStr   = testCtx.GetRandomStr()
		clusterName string

		now       = metav1.Now()
		startTime = metav1.Time{Time: now.Add(-time.Hour * 2)}
	)

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		// delete cluster(and all dependent sub-resources), cluster definition
		testapps.ClearClusterResources(&testCtx)
		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}

		deletionPropagation := metav1.DeletePropagationBackground
		deletionGracePeriodSeconds := int64(0)
		opts := client.DeleteAllOfOptions{
			DeleteOptions: client.DeleteOptions{
				GracePeriodSeconds: &deletionGracePeriodSeconds,
				PropagationPolicy:  &deletionPropagation,
			},
		}
		testapps.ClearResources(&testCtx, generics.PodSignature, inNS, ml, &opts)
		testapps.ClearResources(&testCtx, generics.BackupSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.BackupPolicySignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.RestoreSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.ComponentSignature, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ComponentDefinitionSignature, true, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.PersistentVolumeClaimSignature, true, inNS, ml)
		//
		// non-namespaced
		testapps.ClearResources(&testCtx, generics.BackupPolicyTemplateSignature, ml)
	}

	BeforeEach(func() {
		cleanEnv()
		clusterName = "cluster-" + randomStr
	})

	AfterEach(cleanEnv)

	Context("Cluster Restore", func() {
		const (
			compDefName     = "test-compdef"
			defaultCompName = "mysql"
			topologyKey     = "testTopologyKey"
			labelKey        = "testNodeLabelKey"
			labelValue      = "testLabelValue"
		)

		var (
			compDef                 *appsv1.ComponentDefinition
			cluster                 *appsv1.Cluster
			synthesizedComponent    *component.SynthesizedComponent
			compObj                 *appsv1.Component
			pvc                     *corev1.PersistentVolumeClaim
			backup                  *dpv1alpha1.Backup
			fullBackupActionSet     *dpv1alpha1.ActionSet
			fullBackupActionSetName string
		)

		JustBeforeEach(func() {
			By("By creating backup policyTemplate ")
			compDef = testapps.NewComponentDefinitionFactory(compDefName).
				SetDefaultSpec().
				Create(&testCtx).GetObject()

			testdp.NewBackupPolicyTemplateFactory("backup-policy-template").
				SetCompDefs(compDef.Name).
				WithRandomName().
				AddBackupMethod(testdp.BackupMethodName, false, fullBackupActionSetName).
				SetBackupMethodVolumeMounts(testapps.DataVolumeName, "/data").Create(&testCtx).Get()

			pvcSpec := testapps.NewPVCSpec("1Gi")
			cluster = testapps.NewClusterFactory(testCtx.DefaultNamespace, clusterName, "").
				AddComponent(defaultCompName, compDefName).
				SetReplicas(3).
				AddVolumeClaimTemplate(testapps.DataVolumeName, pvcSpec).
				Create(&testCtx).GetObject()

			By("By mocking a pvc")
			pvc = testapps.NewPersistentVolumeClaimFactory(
				testCtx.DefaultNamespace, "data-"+clusterName+"-"+defaultCompName+"-0", clusterName, defaultCompName, "data").
				SetStorage("1Gi").
				Create(&testCtx).GetObject()

			By("By mocking a pod")
			volume := corev1.Volume{Name: pvc.Name, VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}}}
			_ = testapps.NewPodFactory(testCtx.DefaultNamespace, clusterName+"-"+defaultCompName+"-0").
				AddAppInstanceLabel(clusterName).
				AddAppComponentLabel(defaultCompName).
				AddAppManagedByLabel().
				AddVolume(volume).
				AddContainer(corev1.Container{Name: testapps.DefaultMySQLContainerName, Image: testapps.ApeCloudMySQLImage}).
				AddNodeName("fake-node-name").
				Create(&testCtx).GetObject()

			By("create actionset of full backup")
			fullBackupActionSet = testapps.CreateCustomizedObj(&testCtx, "backup/actionset.yaml", &dpv1alpha1.ActionSet{}, testapps.RandomizedObjName())
			fullBackupActionSetName = fullBackupActionSet.Name

			synthesizedComponent = &component.SynthesizedComponent{
				PodSpec:              &compDef.Spec.Runtime,
				VolumeClaimTemplates: intctrlutil.ToCoreV1PVCTs(cluster.Spec.ComponentSpecs[0].VolumeClaimTemplates),
				Name:                 defaultCompName,
				Replicas:             1,
				Roles: []appsv1.ReplicaRole{
					{
						Name:           "leader",
						UpdatePriority: 2,
					},
					{
						Name:           "follower",
						UpdatePriority: 1,
					},
				},
			}
			By("create component object")
			compObj = testapps.NewComponentFactory(testCtx.DefaultNamespace, cluster.Name+"-"+synthesizedComponent.Name, "").
				AddAnnotations(constant.KBAppClusterUIDKey, string(cluster.UID)).
				AddLabels(constant.AppInstanceLabelKey, cluster.Name).
				SetReplicas(1).
				Create(&testCtx).
				GetObject()

			By("By creating remote pvc: ")
			remotePVC := testapps.NewPersistentVolumeClaimFactory(
				testCtx.DefaultNamespace, "remote-pvc", clusterName, defaultCompName, "log").
				SetStorage("1Gi").
				Create(&testCtx).GetObject()

			By("By creating base backup: ")
			backupLabels := map[string]string{
				constant.AppInstanceLabelKey:    sourceCluster,
				constant.KBAppComponentLabelKey: defaultCompName,
			}
			backup = testdp.NewBackupFactory(testCtx.DefaultNamespace, backupName).
				WithRandomName().SetLabels(backupLabels).
				SetBackupPolicyName("test-fake").
				SetBackupMethod(testdp.VSBackupMethodName).
				Create(&testCtx).GetObject()
			baseStartTime := &startTime
			baseStopTime := &now
			backup.Status = dpv1alpha1.BackupStatus{
				Phase:                     dpv1alpha1.BackupPhaseCompleted,
				StartTimestamp:            baseStartTime,
				CompletionTimestamp:       baseStopTime,
				PersistentVolumeClaimName: remotePVC.Name,
			}
			testdp.MockBackupStatusMethod(backup, testdp.VSBackupMethodName, testapps.DataVolumeName, testdp.ActionSetName)
			patchBackupStatus(backup.Status, client.ObjectKeyFromObject(backup))
		})

		setRestoreAnnotation := func() {
			By("restore from backup")
			restoreFromBackup := fmt.Sprintf(`{"%s": {"name":"%s"}}`, defaultCompName, backup.Name)
			Expect(testapps.ChangeObj(&testCtx, cluster, func(tmpCluster *appsv1.Cluster) {
				tmpCluster.Annotations = map[string]string{
					constant.RestoreFromBackupAnnotationKey: restoreFromBackup,
				}
			})).Should(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
		}

		It("Test restore", func() {
			setRestoreAnnotation()
			restoreMGR := NewRestoreManager(ctx, k8sClient, cluster, scheme.Scheme, nil, 3, 0)
			err := restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting)).Should(BeTrue())

			By("mock restore of prepareData stage to Completed")
			restoreMeta := restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PrepareData, "")
			namedspace := types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}
			Expect(testapps.GetAndChangeObjStatus(&testCtx, namedspace, func(restore *dpv1alpha1.Restore) {
				restore.Status.Phase = dpv1alpha1.RestorePhaseCompleted
			})()).ShouldNot(HaveOccurred())

			By("mock component and cluster phase to Running")
			Expect(testapps.ChangeObjStatus(&testCtx, cluster, func() {
				cluster.Status.Phase = appsv1.RunningClusterPhase
				cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
					defaultCompName: {
						Phase: appsv1.RunningComponentPhase,
					},
				}
			})).Should(Succeed())
			Expect(testapps.ChangeObjStatus(&testCtx, compObj, func() {
				compObj.Status.Phase = appsv1.RunningComponentPhase
			})).Should(Succeed())

			By("wait for postReady restore created and mock it to Completed")
			restoreMGR.Cluster = cluster
			_ = restoreMGR.DoRestore(synthesizedComponent, compObj, true)

			// check if restore CR of postReady stage is created.
			restoreMeta = restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PostReady, "")
			namedspace = types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}
			Eventually(testapps.CheckObjExists(&testCtx, namedspace,
				&dpv1alpha1.Restore{}, true)).Should(Succeed())
			// set restore to Completed
			Expect(testapps.GetAndChangeObjStatus(&testCtx, namedspace, func(restore *dpv1alpha1.Restore) {
				restore.Status.Phase = dpv1alpha1.RestorePhaseCompleted
			})()).ShouldNot(HaveOccurred())

			By("clean up annotations after cluster running")
			_ = restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(cluster), func(g Gomega, tmpCluster *appsv1.Cluster) {
				g.Expect(tmpCluster.Annotations[constant.RestoreFromBackupAnnotationKey]).Should(BeEmpty())
			})).Should(Succeed())
		})

		When("the original Restore names exceed the label length limit", func() {
			var prepare, post, shortPrepare, shortPost string

			BeforeEach(func() {
				clusterName = "restore-" + strings.Repeat("a", 26) + testCtx.GetRandomStr()
			})

			JustBeforeEach(func() {
				setRestoreAnnotation()
				Expect(testapps.ChangeObjStatus(&testCtx, compObj, func() {
					compObj.Status.Phase = appsv1.RunningComponentPhase
				})).Should(Succeed())
				prefix := fmt.Sprintf("%s-%s-%s-", cluster.Name, defaultCompName, cluster.UID[:8])
				prepare, post = prefix+"preparedata", prefix+"postready"
				shortPrepare = constant.ShortenRestoreName(prepare, string(cluster.UID))
				shortPost = constant.ShortenRestoreName(post, string(cluster.UID))
				DeferCleanup(func() {
					testapps.ClearResources(&testCtx, generics.RestoreSignature, client.InNamespace(cluster.Namespace),
						client.MatchingLabels{constant.AppInstanceLabelKey: cluster.Name})
				})
			})

			createLegacy := func(name string, phase dpv1alpha1.RestorePhase) {
				restore := testdp.NewRestoreFactory(cluster.Namespace, name).
					SetBackup(backup.Name, backup.Namespace).
					SetOwnerReferences(appsv1.GroupVersion.String(), "Component", compObj).
					AddLabelsInMap(constant.GetCompLabels(cluster.Name, defaultCompName)).
					Create(&testCtx).GetObject()
				Expect(testapps.ChangeObjStatus(&testCtx, restore, func() {
					restore.Status.Phase = phase
				})).Should(Succeed())
			}

			reconcile := func() error {
				mgr := NewRestoreManager(ctx, k8sClient, cluster, scheme.Scheme, nil, 3, 0)
				return mgr.DoRestore(synthesizedComponent, compObj, true)
			}

			checkRetries := func(wantErr intctrlutil.ErrorType, wantNames ...string) {
				for range 2 {
					err := reconcile()
					Expect(intctrlutil.IsTargetError(err, wantErr)).Should(BeTrue(), "unexpected result: %v", err)
				}
				list := &dpv1alpha1.RestoreList{}
				Expect(k8sClient.List(ctx, list, client.InNamespace(cluster.Namespace),
					client.MatchingLabels{constant.AppInstanceLabelKey: cluster.Name})).Should(Succeed())
				var names []string
				for _, r := range list.Items {
					names = append(names, r.Name)
					if r.Name == shortPost {
						Expect(r.Spec.ReadyConfig).NotTo(BeNil())
					}
				}
				Expect(names).To(ConsistOf(wantNames))
			}

			It("creates distinct short names for both new stages", func() {
				Expect(intctrlutil.IsTargetError(reconcile(), intctrlutil.ErrorTypeNeedWaiting)).Should(BeTrue())
				for _, name := range []string{shortPrepare, shortPost} {
					Expect(validation.IsValidLabelValue(name)).To(BeEmpty())
					Expect(name).To(ContainSubstring("-" + string(cluster.UID[:8]) + "-"))
				}
				Expect(shortPrepare).NotTo(Equal(shortPost))
				key := client.ObjectKey{Namespace: cluster.Namespace, Name: shortPrepare}
				Eventually(testapps.GetAndChangeObjStatus(&testCtx, key, func(r *dpv1alpha1.Restore) {
					Expect(r.Spec.PrepareDataConfig).NotTo(BeNil())
					r.Status.Phase = dpv1alpha1.RestorePhaseCompleted
				})).Should(Succeed())
				checkRetries(intctrlutil.ErrorTypeNeedWaiting, shortPrepare, shortPost)
			})

			It("only shortens a new postReady after a completed prepareData", func() {
				createLegacy(prepare, dpv1alpha1.RestorePhaseCompleted)
				checkRetries(intctrlutil.ErrorTypeNeedWaiting, prepare, shortPost)
			})

			DescribeTable("preserves an existing prepareData", func(phase dpv1alpha1.RestorePhase, wantErr intctrlutil.ErrorType) {
				createLegacy(prepare, phase)
				checkRetries(wantErr, prepare)
			},
				Entry("while running", dpv1alpha1.RestorePhaseRunning, intctrlutil.ErrorTypeNeedWaiting),
				Entry("after failure", dpv1alpha1.RestorePhaseFailed, intctrlutil.ErrorTypeRestoreFailed),
			)

			It("keeps waiting for an existing postReady", func() {
				createLegacy(prepare, dpv1alpha1.RestorePhaseCompleted)
				createLegacy(post, dpv1alpha1.RestorePhaseRunning)
				checkRetries(intctrlutil.ErrorTypeNeedWaiting, prepare, post)
			})
		})

		It("creates prepareData from the base backup when annotation restore references a continuous backup", func() {
			continuousActionSetName := "continuous-actionset-" + randomStr
			continuousActionSet := testapps.CreateCustomizedObj(&testCtx, "backup/actionset.yaml",
				&dpv1alpha1.ActionSet{}, testapps.WithName(continuousActionSetName), func(actionSet *dpv1alpha1.ActionSet) {
					actionSet.Spec.BackupType = dpv1alpha1.BackupTypeContinuous
				})
			Expect(continuousActionSet.Name).Should(Equal(continuousActionSetName))

			baseStatus := backup.Status
			baseStatus.BackupMethod.ActionSetName = fullBackupActionSetName
			baseStatus.TimeRange = &dpv1alpha1.BackupTimeRange{
				Start: baseStatus.StartTimestamp,
				End:   baseStatus.CompletionTimestamp,
			}
			patchBackupStatus(baseStatus, client.ObjectKeyFromObject(backup))
			Expect(testapps.ChangeObj(&testCtx, backup, func(baseBackup *dpv1alpha1.Backup) {
				baseBackup.Labels[dptypes.BackupTypeLabelKey] = string(dpv1alpha1.BackupTypeFull)
				baseBackup.Labels[dptypes.BackupPolicyLabelKey] = testdp.BackupPolicyName
			})).Should(Succeed())

			restoreTime := now.Add(time.Minute * 30)
			continuousBackupName := "continuous-backup-" + randomStr
			continuousBackup := testdp.NewBackupFactory(testCtx.DefaultNamespace, continuousBackupName).
				SetLabels(map[string]string{
					constant.AppInstanceLabelKey:    sourceCluster,
					constant.KBAppComponentLabelKey: defaultCompName,
					dptypes.BackupTypeLabelKey:      string(dpv1alpha1.BackupTypeContinuous),
					dptypes.BackupPolicyLabelKey:    testdp.BackupPolicyName,
				}).
				SetBackupPolicyName(testdp.BackupPolicyName).
				SetBackupMethod(testdp.ContinuousMethodName).
				Create(&testCtx).GetObject()
			continuousStart := &metav1.Time{Time: now.Time}
			continuousStop := &metav1.Time{Time: now.Add(time.Hour)}
			continuousStatus := dpv1alpha1.BackupStatus{
				Phase:               dpv1alpha1.BackupPhaseCompleted,
				StartTimestamp:      continuousStart,
				CompletionTimestamp: continuousStop,
				TimeRange: &dpv1alpha1.BackupTimeRange{
					Start: continuousStart,
					End:   continuousStop,
				},
				BackupMethod: &dpv1alpha1.BackupMethod{
					Name:          testdp.ContinuousMethodName,
					ActionSetName: continuousActionSetName,
				},
			}
			patchBackupStatus(continuousStatus, client.ObjectKeyFromObject(continuousBackup))

			By("restore from a continuous backup annotation")
			restoreFromBackup := fmt.Sprintf(`{"%s": {"name":"%s", "restoreTime":"%s"}}`,
				defaultCompName, continuousBackup.Name, restoreTime.UTC().Format(time.RFC3339))
			Expect(testapps.ChangeObj(&testCtx, cluster, func(tmpCluster *appsv1.Cluster) {
				tmpCluster.Annotations = map[string]string{
					constant.RestoreFromBackupAnnotationKey: restoreFromBackup,
				}
			})).Should(Succeed())

			restoreMGR := NewRestoreManager(ctx, k8sClient, cluster, scheme.Scheme, nil, 3, 0)
			err := restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting)).Should(BeTrue())

			By("checking prepareData is created from the resolved base backup")
			restoreMeta := restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PrepareData, "")
			Eventually(testapps.CheckObj(&testCtx, types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}, func(g Gomega, restore *dpv1alpha1.Restore) {
				g.Expect(restore.Spec.Backup.Name).Should(Equal(backup.Name))
			})).Should(Succeed())

			By("checking postReady still replays from the continuous backup")
			Expect(testapps.GetAndChangeObjStatus(&testCtx, types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}, func(restore *dpv1alpha1.Restore) {
				restore.Status.Phase = dpv1alpha1.RestorePhaseCompleted
			})()).Should(Succeed())
			Expect(testapps.ChangeObjStatus(&testCtx, cluster, func() {
				cluster.Status.Phase = appsv1.RunningClusterPhase
				cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
					defaultCompName: {
						Phase: appsv1.RunningComponentPhase,
					},
				}
			})).Should(Succeed())
			Expect(testapps.ChangeObjStatus(&testCtx, compObj, func() {
				compObj.Status.Phase = appsv1.RunningComponentPhase
			})).Should(Succeed())

			_ = restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			restoreMeta = restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PostReady, "")
			Eventually(testapps.CheckObj(&testCtx, types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}, func(g Gomega, restore *dpv1alpha1.Restore) {
				g.Expect(restore.Spec.Backup.Name).Should(Equal(continuousBackup.Name))
			})).Should(Succeed())
		})
	})
	Context("Cluster InstanceTemplate ranges Restore", func() {
		const (
			compDefName     = "test-compdef-1"
			defaultCompName = "mysql"
			topologyKey     = "testTopologyKey"
			labelKey        = "testNodeLabelKey"
			labelValue      = "testLabelValue"
			istLabelKey     = "testISTLabelKey"
			istLabelValue   = "testISTLabelValue"
		)

		var (
			compDef                 *appsv1.ComponentDefinition
			cluster                 *appsv1.Cluster
			synthesizedComponent    *component.SynthesizedComponent
			compObj                 *appsv1.Component
			pvc                     *corev1.PersistentVolumeClaim
			backup                  *dpv1alpha1.Backup
			fullBackupActionSet     *dpv1alpha1.ActionSet
			fullBackupActionSetName string
			startIndex              int32 = 10
		)

		BeforeEach(func() {
			By("By creating backup policyTemplate ")
			compDef = testapps.NewComponentDefinitionFactory(compDefName).
				SetDefaultSpec().
				Create(&testCtx).GetObject()

			testdp.NewBackupPolicyTemplateFactory("backup-policy-template").
				SetCompDefs(compDef.Name).
				WithRandomName().
				AddBackupMethod(testdp.BackupMethodName, false, fullBackupActionSetName).
				SetBackupMethodVolumeMounts(testapps.DataVolumeName, "/data").Create(&testCtx).Get()

			pvcSpec := testapps.NewPVCSpec("1Gi")
			cluster = testapps.NewClusterFactory(testCtx.DefaultNamespace, clusterName, "").
				AddMultipleTemplateComponentRange(defaultCompName, compDefName).
				SetReplicas(3).
				AddVolumeClaimTemplate(testapps.DataVolumeName, pvcSpec).
				Create(&testCtx).GetObject()

			By("By mocking a pvc")
			pvc = testapps.NewPersistentVolumeClaimFactory(
				testCtx.DefaultNamespace, "data-"+clusterName+"-"+defaultCompName+"-0", clusterName, defaultCompName, "data").
				SetStorage("1Gi").
				Create(&testCtx).GetObject()

			By("By mocking a pod")
			volume := corev1.Volume{Name: pvc.Name, VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: pvc.Name}}}
			_ = testapps.NewPodFactory(testCtx.DefaultNamespace, clusterName+"-"+defaultCompName+"-0").
				AddAppInstanceLabel(clusterName).
				AddAppComponentLabel(defaultCompName).
				AddAppManagedByLabel().
				AddVolume(volume).
				AddContainer(corev1.Container{Name: testapps.DefaultMySQLContainerName, Image: testapps.ApeCloudMySQLImage}).
				AddNodeName("fake-node-name").
				Create(&testCtx).GetObject()

			By("create actionset of full backup")
			fullBackupActionSet = testapps.CreateCustomizedObj(&testCtx, "backup/actionset.yaml", &dpv1alpha1.ActionSet{}, testapps.RandomizedObjName())
			fullBackupActionSetName = fullBackupActionSet.Name
			podSpec := &compDef.Spec.Runtime
			podSpec.Affinity = &corev1.Affinity{
				NodeAffinity: &corev1.NodeAffinity{
					RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
						NodeSelectorTerms: []corev1.NodeSelectorTerm{
							{
								MatchExpressions: []corev1.NodeSelectorRequirement{
									{
										Key:      labelKey,
										Operator: corev1.NodeSelectorOpIn,
										Values:   []string{labelValue},
									},
								},
							},
						},
					},
				},
			}
			synthesizedComponent = &component.SynthesizedComponent{
				PodSpec:              podSpec,
				VolumeClaimTemplates: intctrlutil.ToCoreV1PVCTs(cluster.Spec.ComponentSpecs[0].VolumeClaimTemplates),
				Name:                 defaultCompName,
				Replicas:             3,
				Roles: []appsv1.ReplicaRole{
					{
						Name:           "leader",
						UpdatePriority: 2,
					},
					{
						Name:           "follower",
						UpdatePriority: 1,
					},
				},
				Instances: []appsv1.InstanceTemplate{{
					Name:     "foo",
					Replicas: func() *int32 { replicas := int32(1); return &replicas }(),
					SchedulingPolicy: &appsv1.SchedulingPolicy{
						Affinity: &corev1.Affinity{
							NodeAffinity: &corev1.NodeAffinity{
								RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{
									NodeSelectorTerms: []corev1.NodeSelectorTerm{
										{
											MatchExpressions: []corev1.NodeSelectorRequirement{
												{
													Key:      istLabelKey,
													Operator: corev1.NodeSelectorOpIn,
													Values:   []string{istLabelValue},
												},
											},
										},
									},
								},
							},
						},
					},
					Ordinals: appsv1.Ordinals{
						Ranges: []appsv1.Range{
							{Start: startIndex, End: 20},
						},
					},
				}},
			}
			By("create component object")
			compObj = testapps.NewComponentFactory(testCtx.DefaultNamespace, cluster.Name+"-"+synthesizedComponent.Name, "").
				AddAnnotations(constant.KBAppClusterUIDKey, string(cluster.UID)).
				AddLabels(constant.AppInstanceLabelKey, cluster.Name).
				SetReplicas(1).
				Create(&testCtx).
				GetObject()

			By("By creating remote pvc: ")
			remotePVC := testapps.NewPersistentVolumeClaimFactory(
				testCtx.DefaultNamespace, "remote-pvc", clusterName, defaultCompName, "log").
				SetStorage("1Gi").
				Create(&testCtx).GetObject()

			By("By creating base backup: ")
			backupLabels := map[string]string{
				constant.AppInstanceLabelKey:    sourceCluster,
				constant.KBAppComponentLabelKey: defaultCompName,
			}
			backup = testdp.NewBackupFactory(testCtx.DefaultNamespace, backupName).
				WithRandomName().SetLabels(backupLabels).
				SetBackupPolicyName("test-fake").
				SetBackupMethod(testdp.VSBackupMethodName).
				Create(&testCtx).GetObject()
			baseStartTime := &startTime
			baseStopTime := &now
			backup.Status = dpv1alpha1.BackupStatus{
				Phase:                     dpv1alpha1.BackupPhaseCompleted,
				StartTimestamp:            baseStartTime,
				CompletionTimestamp:       baseStopTime,
				PersistentVolumeClaimName: remotePVC.Name,
			}
			testdp.MockBackupStatusMethod(backup, testdp.VSBackupMethodName, testapps.DataVolumeName, testdp.ActionSetName)
			patchBackupStatus(backup.Status, client.ObjectKeyFromObject(backup))
		})

		It("rejects Serial in the Cluster restore annotation before creating Restores", func() {
			restoreFromBackup := fmt.Sprintf(`{"%s":{"name":"%s","volumeRestorePolicy":"Serial"}}`, defaultCompName, backup.Name)
			Expect(testapps.ChangeObj(&testCtx, cluster, func(tmpCluster *appsv1.Cluster) {
				tmpCluster.Annotations = map[string]string{constant.RestoreFromBackupAnnotationKey: restoreFromBackup}
			})).Should(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
			restoreMGR := NewRestoreManager(ctx, k8sClient, cluster, scheme.Scheme, nil, 3, 0)
			err := restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeRestoreFailed)).To(BeTrue())
			Expect(err.Error()).To(ContainSubstring("Serial is no longer supported"))
			restores := &dpv1alpha1.RestoreList{}
			Expect(k8sClient.List(ctx, restores, client.InNamespace(cluster.Namespace))).To(Succeed())
			for i := range restores.Items {
				Expect(metav1.IsControlledBy(&restores.Items[i], compObj)).To(BeFalse())
			}
		})

		It("Test restore Parallel", func() {
			By("restore from backup")
			restoreFromBackup := fmt.Sprintf(`{"%s": {"name":"%s","volumeRestorePolicy":"%s"}}`, defaultCompName, backup.Name, dpv1alpha1.VolumeClaimRestorePolicyParallel)
			Expect(testapps.ChangeObj(&testCtx, cluster, func(tmpCluster *appsv1.Cluster) {
				tmpCluster.Annotations = map[string]string{
					constant.RestoreFromBackupAnnotationKey: restoreFromBackup,
				}
			})).Should(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
			restoreMGR := NewRestoreManager(ctx, k8sClient, cluster, scheme.Scheme, nil, 3, 0)

			By("restore from template parallel")
			err := restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting)).Should(BeTrue())
			Expect(strings.Contains(err.Error(), ";")).Should(BeTrue())

			By("verify template restore")
			restore := &dpv1alpha1.Restore{}
			restoreMeta := restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PrepareData, "foo")
			namedspace := types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}
			Expect(k8sClient.Get(ctx, namedspace, restore)).Should(Succeed())
			Expect(restore.Spec.PrepareDataConfig.RestoreVolumeClaimsTemplate.StartingIndex).Should(Equal(startIndex))
			Expect(restore.Spec.PrepareDataConfig.RestoreVolumeClaimsTemplate.Replicas).Should(Equal(int32(1)))
			Expect(restore.Spec.PrepareDataConfig.SchedulingSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Key).Should(Equal(istLabelKey))
			Expect(restore.Spec.PrepareDataConfig.SchedulingSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values[0]).Should(Equal(istLabelValue))

			By("verify default restore")
			defaultMeta := restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PrepareData, "")
			defaultNs := types.NamespacedName{Name: defaultMeta.Name, Namespace: defaultMeta.Namespace}
			defaultRestore := &dpv1alpha1.Restore{}
			Expect(k8sClient.Get(ctx, defaultNs, defaultRestore)).Should(Succeed())
			Expect(defaultRestore.Spec.PrepareDataConfig.RestoreVolumeClaimsTemplate.StartingIndex).Should(Equal(int32(0)))
			Expect(defaultRestore.Spec.PrepareDataConfig.RestoreVolumeClaimsTemplate.Replicas).Should(Equal(int32(2)))
			Expect(defaultRestore.Spec.PrepareDataConfig.SchedulingSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Key).Should(Equal(labelKey))
			Expect(defaultRestore.Spec.PrepareDataConfig.SchedulingSpec.Affinity.NodeAffinity.RequiredDuringSchedulingIgnoredDuringExecution.NodeSelectorTerms[0].MatchExpressions[0].Values[0]).Should(Equal(labelValue))

			By("mock template restore of prepareData stage to Completed")
			Expect(testapps.GetAndChangeObjStatus(&testCtx, namedspace, func(restore *dpv1alpha1.Restore) {
				restore.Status.Phase = dpv1alpha1.RestorePhaseCompleted
			})()).ShouldNot(HaveOccurred())

			By("restore remains default")
			err = restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Expect(intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting)).Should(BeTrue())
			// only one restore waiting and one err msg
			Expect(strings.Contains(err.Error(), ";")).Should(BeFalse())

			By("mock default restore of prepareData stage to Completed")
			Expect(testapps.GetAndChangeObjStatus(&testCtx, defaultNs, func(restore *dpv1alpha1.Restore) {
				restore.Status.Phase = dpv1alpha1.RestorePhaseCompleted
			})()).ShouldNot(HaveOccurred())

			By("mock component and cluster phase to Running")
			Expect(testapps.ChangeObjStatus(&testCtx, cluster, func() {
				cluster.Status.Phase = appsv1.RunningClusterPhase
				cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{
					defaultCompName: {
						Phase: appsv1.RunningComponentPhase,
					},
				}
			})).Should(Succeed())
			Expect(testapps.ChangeObjStatus(&testCtx, compObj, func() {
				compObj.Status.Phase = appsv1.RunningComponentPhase
			})).Should(Succeed())

			By("wait for postReady restore created and mock it to Completed")
			restoreMGR.Cluster = cluster
			_ = restoreMGR.DoRestore(synthesizedComponent, compObj, true)

			// check if restore CR of postReady stage is created.
			restoreMeta = restoreMGR.GetRestoreObjectMeta(synthesizedComponent, dpv1alpha1.PostReady, "")
			namedspace = types.NamespacedName{Name: restoreMeta.Name, Namespace: restoreMeta.Namespace}
			Eventually(testapps.CheckObjExists(&testCtx, namedspace,
				&dpv1alpha1.Restore{}, true)).Should(Succeed())
			// set restore to Completed
			Expect(testapps.GetAndChangeObjStatus(&testCtx, namedspace, func(restore *dpv1alpha1.Restore) {
				restore.Status.Phase = dpv1alpha1.RestorePhaseCompleted
			})()).ShouldNot(HaveOccurred())

			By("clean up annotations after cluster running")
			_ = restoreMGR.DoRestore(synthesizedComponent, compObj, true)
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(cluster), func(g Gomega, tmpCluster *appsv1.Cluster) {
				g.Expect(tmpCluster.Annotations[constant.RestoreFromBackupAnnotationKey]).Should(BeEmpty())
			})).Should(Succeed())
		})
	})
})

func patchBackupStatus(status dpv1alpha1.BackupStatus, key types.NamespacedName) {
	Eventually(testapps.GetAndChangeObjStatus(&testCtx, key, func(fetched *dpv1alpha1.Backup) {
		fetched.Status = status
	})).Should(Succeed())
}
