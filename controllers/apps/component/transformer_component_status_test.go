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

package component

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/uuid"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
)

var _ = Describe("component status transformer conditions", func() {
	const (
		compDefName = "test-compdef-status"
		clusterName = "test-cluster-status"
		compName    = "comp-status"
	)

	var (
		transCtx      *componentTransformContext
		transformer   *componentStatusTransformer
		comp          *appsv1.Component
		compDef       *appsv1.ComponentDefinition
		runningITS    *workloads.InstanceSet
		protoITS      *workloads.InstanceSet
		eventRecorder record.EventRecorder
	)

	newReadyITS := func(generation int64, replicas int32, roles []workloads.ReplicaRole) *workloads.InstanceSet {
		its := &workloads.InstanceSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:  testCtx.DefaultNamespace,
				Name:       constant.GenerateWorkloadNamePattern(clusterName, compName),
				Generation: generation,
				Annotations: map[string]string{
					constant.KubeBlocksGenerationKey: strconv.FormatInt(comp.Generation, 10),
				},
			},
			Spec: workloads.InstanceSetSpec{
				Replicas: ptr.To(replicas),
				Roles:    roles,
			},
			Status: workloads.InstanceSetStatus{
				ObservedGeneration: generation,
				Replicas:           replicas,
				ReadyReplicas:      replicas,
				UpdatedReplicas:    replicas,
				InitReplicas:       replicas,
				ReadyInitReplicas:  replicas,
			},
		}
		if len(roles) > 0 {
			for i := int32(0); i < replicas; i++ {
				its.Status.InstanceStatus = append(its.Status.InstanceStatus, workloads.InstanceStatus{
					PodName: "pod-" + strconv.Itoa(int(i)),
					Role:    roles[i%int32(len(roles))].Name,
				})
			}
		}
		return its
	}

	BeforeEach(func() {
		eventRecorder = record.NewFakeRecorder(100)

		compDef = &appsv1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{
				Name: compDefName,
			},
			Spec: appsv1.ComponentDefinitionSpec{},
		}

		comp = &appsv1.Component{
			ObjectMeta: metav1.ObjectMeta{
				Namespace:  testCtx.DefaultNamespace,
				Name:       constant.GenerateClusterComponentName(clusterName, compName),
				Generation: 1,
				Labels: map[string]string{
					constant.AppManagedByLabelKey:   constant.AppName,
					constant.AppInstanceLabelKey:    clusterName,
					constant.KBAppComponentLabelKey: compName,
				},
				Annotations: map[string]string{
					constant.KBAppClusterUIDKey: string(uuid.NewUUID()),
				},
			},
			Spec: appsv1.ComponentSpec{
				CompDef:  compDef.Name,
				Replicas: 3,
			},
			Status: appsv1.ComponentStatus{
				Phase: appsv1.RunningComponentPhase,
			},
		}

		runningITS = newReadyITS(1, 3, nil)
		protoITS = runningITS.DeepCopy()

		reader := &appsutil.MockReader{
			Objects: []client.Object{compDef, comp},
		}
		graphCli := model.NewGraphClient(reader)

		transCtx = &componentTransformContext{
			Context:       ctx,
			Client:        graphCli,
			EventRecorder: eventRecorder,
			Logger:        logger,
			CompDef:       compDef,
			Component:     comp,
			ComponentOrig: comp.DeepCopy(),
			SynthesizeComponent: &component.SynthesizedComponent{
				Namespace:   testCtx.DefaultNamespace,
				ClusterName: clusterName,
				Name:        compName,
			},
			RunningWorkload: runningITS,
			ProtoWorkload:   protoITS,
		}

		transformer = &componentStatusTransformer{}
		transformer.comp = comp
		transformer.runningITS = runningITS
		transformer.protoITS = protoITS
		transformer.synthesizeComp = transCtx.SynthesizeComponent
	})

	setExpectedRestoreVCT := func() {
		transCtx.SynthesizeComponent.Replicas = 1
		transCtx.SynthesizeComponent.VolumeClaimTemplates = []corev1.PersistentVolumeClaimTemplate{{
			ObjectMeta: metav1.ObjectMeta{
				Name: "data",
				Annotations: map[string]string{
					constant.RestoreSourceKindAnnotationKey: "ExampleSource",
				},
			},
		}}
	}

	setWorkloadRestoreCondition := func(status metav1.ConditionStatus) {
		runningITS.Status.Conditions = []metav1.Condition{{
			Type:    string(workloads.InstanceRestore),
			Status:  status,
			Reason:  workloads.ReasonRestoreRunning,
			Message: "workload restore status",
		}}
	}

	Context("role probe timeout", func() {
		BeforeEach(func() {
			runningITS.Spec.Roles = []workloads.ReplicaRole{{Name: "primary"}, {Name: "secondary"}}
			runningITS.Status.InstanceStatus = nil
			runningITS.Status.Conditions = []metav1.Condition{{
				Type: string(workloads.InstanceReady), Status: metav1.ConditionTrue,
				ObservedGeneration: runningITS.Generation, LastTransitionTime: metav1.NewTime(time.Now().Add(-2 * time.Minute)), Reason: workloads.ReasonReady,
			}}
		})

		DescribeTable("requires an updated and ready InstanceSet", func(mutate func(*workloads.InstanceSet), wantFailure bool) {
			if mutate != nil {
				mutate(runningITS)
			}
			failed, messages := transformer.hasFailedPod()
			Expect(failed).Should(Equal(wantFailure))
			if wantFailure {
				Expect(messages).ShouldNot(BeEmpty())
			}
		},
			Entry("stopped workload retains old ready condition", func(its *workloads.InstanceSet) {
				its.Status.Replicas = 0
				its.Status.ReadyReplicas = 0
				its.Status.UpdatedReplicas = 0
			}, false),
			Entry("workload has not observed start", func(its *workloads.InstanceSet) {
				its.Status.ObservedGeneration--
			}, false),
			Entry("workload belongs to previous component generation", func(its *workloads.InstanceSet) {
				its.Annotations[constant.KubeBlocksGenerationKey] = strconv.FormatInt(comp.Generation-1, 10)
			}, false),
			Entry("replicas have not finished updating", func(its *workloads.InstanceSet) {
				its.Status.UpdatedReplicas = 1
			}, false),
			Entry("ready condition is stale while pods are not ready", func(its *workloads.InstanceSet) {
				its.Status.ReadyReplicas = 1
			}, false),
			Entry("ready condition belongs to a previous generation", func(its *workloads.InstanceSet) {
				its.Generation++
				its.Status.ObservedGeneration = its.Generation
			}, false),
			Entry("ready condition is false", func(its *workloads.InstanceSet) {
				its.Status.Conditions[0].Status = metav1.ConditionFalse
			}, false),
			Entry("ready pods still have time to report roles", func(its *workloads.InstanceSet) {
				its.Status.Conditions[0].LastTransitionTime = metav1.Now()
			}, false),
			Entry("ready pods without roles time out", nil, true),
			Entry("role probe completed", func(its *workloads.InstanceSet) {
				its.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: "pod-0", Role: "primary"},
					{PodName: "pod-1", Role: "secondary"},
					{PodName: "pod-2", Role: "secondary"},
				}
			}, false),
			Entry("real instance failure is not hidden by pending update", func(its *workloads.InstanceSet) {
				its.Status.Replicas = 0
				its.Status.Conditions = append(its.Status.Conditions, metav1.Condition{
					Type: string(workloads.InstanceFailure), Status: metav1.ConditionTrue,
					Reason: "Failed", Message: "instance creation failed",
				})
			}, true),
		)

		DescribeTable("uses only InstanceSet observations", func(instanceAPI bool) {
			runningITS.Spec.EnableInstanceAPI = ptr.To(instanceAPI)
			runningITS.Status.Conditions[0].LastTransitionTime = metav1.Now()
			lowerResourceReads := 0
			transCtx.Client = fake.NewClientBuilder().WithScheme(model.GetScheme()).WithInterceptorFuncs(interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, object client.Object, opts ...client.GetOption) error {
					switch object.(type) {
					case *workloads.Instance, *corev1.Pod, *corev1.PersistentVolumeClaim:
						lowerResourceReads++
						return errors.New("Component must not read resources below InstanceSet")
					}
					return c.Get(ctx, key, object, opts...)
				},
				List: func(ctx context.Context, c client.WithWatch, objects client.ObjectList, opts ...client.ListOption) error {
					switch objects.(type) {
					case *workloads.InstanceList, *corev1.PodList, *corev1.PersistentVolumeClaimList:
						lowerResourceReads++
						return errors.New("Component must not list resources below InstanceSet")
					}
					return c.List(ctx, objects, opts...)
				},
			}).Build()
			Expect(transformer.reconcileStatus(transCtx)).Should(Succeed())
			Expect(comp.Status.Phase).Should(Equal(appsv1.UpdatingComponentPhase))
			Expect(comp.Status.Message).Should(BeEmpty())
			runningITS.Status.Conditions[0].LastTransitionTime = metav1.NewTime(time.Now().Add(-2 * time.Minute))
			Expect(transformer.reconcileStatus(transCtx)).Should(Succeed())
			Expect(comp.Status.Phase).Should(Equal(appsv1.FailedComponentPhase))
			Expect(comp.Status.Message).Should(HaveKeyWithValue("InstanceSet/"+runningITS.Name,
				"Role probe timeout, check whether the application is available"))
			Expect(lowerResourceReads).Should(BeZero())
		}, Entry("legacy InstanceSet", false), Entry("Instance API", true))
	})

	Context("reconcileRestoreCondition", func() {
		It("should be running while restore PVCs are not completed", func() {
			setExpectedRestoreVCT()
			setWorkloadRestoreCondition(metav1.ConditionUnknown)

			err := transformer.reconcileRestoreCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ConditionTypeRestore)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionUnknown))
			Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreRunning))
		})

		It("should complete when all restore PVCs are completed", func() {
			setExpectedRestoreVCT()
			setWorkloadRestoreCondition(metav1.ConditionTrue)

			err := transformer.reconcileRestoreCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ConditionTypeRestore)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreCompleted))
		})

		It("should wait for restore PVCs declared by instance templates", func() {
			replicas := int32(1)
			transCtx.SynthesizeComponent.Replicas = 2
			transCtx.SynthesizeComponent.VolumeClaimTemplates = []corev1.PersistentVolumeClaimTemplate{{
				ObjectMeta: metav1.ObjectMeta{
					Name: "data",
					Annotations: map[string]string{
						constant.RestoreSourceKindAnnotationKey: "ExampleSource",
					},
				},
			}}
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{
				Name:     "hot",
				Replicas: &replicas,
				VolumeClaimTemplates: []appsv1.PersistentVolumeClaimTemplate{{
					Name: "data",
					Annotations: map[string]string{
						constant.RestoreSourceKindAnnotationKey: "ExampleSource",
					},
				}, {
					Name: "log",
					Annotations: map[string]string{
						constant.RestoreSourceKindAnnotationKey: "ExampleSource",
					},
				}},
			}}
			err := transformer.reconcileRestoreCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ConditionTypeRestore)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionUnknown))
			Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreRunning))
		})

		It("should keep terminal restore condition", func() {
			comp.Status.Conditions = []metav1.Condition{{
				Type:               appsv1.ConditionTypeRestore,
				Status:             metav1.ConditionTrue,
				Reason:             workloads.ReasonRestoreCompleted,
				LastTransitionTime: metav1.Now(),
			}}
			transCtx.SynthesizeComponent.Replicas = 2
			transCtx.SynthesizeComponent.VolumeClaimTemplates = []corev1.PersistentVolumeClaimTemplate{{
				ObjectMeta: metav1.ObjectMeta{
					Name: "data",
					Annotations: map[string]string{
						constant.RestoreSourceKindAnnotationKey: "ExampleSource",
					},
				},
			}}
			setWorkloadRestoreCondition(metav1.ConditionFalse)

			err := transformer.reconcileRestoreCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ConditionTypeRestore)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreCompleted))
		})

		It("should fail when any restore PVC fails", func() {
			setExpectedRestoreVCT()
			setWorkloadRestoreCondition(metav1.ConditionFalse)

			err := transformer.reconcileRestoreCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ConditionTypeRestore)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreFailed))
		})
	})

	Context("reconcileHealthyCondition", func() {
		It("should be unhealthy when runningITS is nil", func() {
			transformer.runningITS = nil
			err := transformer.reconcileHealthyCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionHealthy)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).Should(Equal("WorkloadNotExist"))
		})

		It("should be unhealthy when instances are not ready", func() {
			runningITS.Status.ReadyReplicas = 1
			err := transformer.reconcileHealthyCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionHealthy)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).Should(Equal("WorkloadNotReady"))
		})

		It("should be unhealthy when role probe not done", func() {
			roles := []workloads.ReplicaRole{{Name: "leader"}, {Name: "follower"}}
			runningITS.Spec.Roles = roles
			// no instance status with roles -> role probe not done
			runningITS.Status.InstanceStatus = nil
			err := transformer.reconcileHealthyCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionHealthy)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).Should(Equal("RoleProbeNotDone"))
		})

		It("should be healthy when everything is ready (no roles)", func() {
			err := transformer.reconcileHealthyCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionHealthy)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("Healthy"))
		})

		It("should be healthy when everything is ready (with roles)", func() {
			roles := []workloads.ReplicaRole{{Name: "leader"}, {Name: "follower"}}
			its := newReadyITS(1, 3, roles)
			transformer.runningITS = its
			transCtx.RunningWorkload = its
			err := transformer.reconcileHealthyCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionHealthy)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("Healthy"))
		})
	})

	Context("reconcileProgressingCondition", func() {
		It("reports current reconfigure errors and clears them as the target changes or converges", func() {
			comp.UID = uuid.NewUUID()
			comp.Spec.Configs = []appsv1.ClusterComponentConfig{{
				Name: ptr.To("mysql-config"), ConfigHash: ptr.To("B"), Reconfigure: ptr.To(true),
			}}
			runningITS.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(comp, appsv1.GroupVersion.WithKind("Component"))}
			runningITS.Spec.Configs = []workloads.ConfigTemplate{{
				Name: "mysql-config", ConfigHash: ptr.To("B"), Reconfigure: &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reconfigure"}}},
			}}
			runningITS.Status.UpdatedReplicas = 1
			runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
				{PodName: "pod-0", Configs: []workloads.InstanceConfigStatus{{Name: "mysql-config"}}},
				{PodName: "pod-1", Configs: []workloads.InstanceConfigStatus{{Name: "mysql-config"}}},
				{PodName: "pod-2", Configs: []workloads.InstanceConfigStatus{{Name: "mysql-config", ConfigHash: ptr.To("B")}}},
			}
			check := func(status metav1.ConditionStatus, reason, message string) {
				dag := graph.NewDAG()
				transCtx.Client.(model.GraphClient).Root(dag, comp.DeepCopy(), comp, model.ActionStatusPtr())
				transCtx.ProtoWorkload = runningITS.DeepCopy()
				Expect(transformer.Transform(transCtx, dag)).To(Succeed())
				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
				Expect(cond).NotTo(BeNil())
				Expect(cond.ObservedGeneration).To(Equal(comp.Generation))
				Expect(cond.Status).To(Equal(status))
				Expect(cond.Reason).To(Equal(reason))
				if message != "" {
					Expect(cond.Message).To(Equal(message))
				} else {
					Expect(cond.Message).NotTo(ContainSubstring("mysql-config"))
				}
			}
			check(metav1.ConditionTrue, "WorkloadNotUpdated", "")
			runningITS.Status.InstanceStatus[0].Configs[0].Reconfigure = &workloads.ReconfigureStatus{
				ConfigHash: "B", Error: "timedOut", Message: "Timed out waiting for a response.",
			}
			check(metav1.ConditionTrue, "ReconfigureResultUnknown", "Pod pod-0, configuration mysql-config: Timed out waiting for a response.")
			runningITS.Status.InstanceStatus[0].Configs[0].Reconfigure.Message = ""
			check(metav1.ConditionTrue, "ReconfigureResultUnknown", "Pod pod-0, configuration mysql-config: Could not confirm the reconfigure result.")
			runningITS.Status.InstanceStatus[1].Configs[0].Reconfigure = &workloads.ReconfigureStatus{
				ConfigHash: "B", Error: "failed", Message: "Unknown system variable.",
			}
			check(metav1.ConditionTrue, "ReconfigureFailed", "Pod pod-1, configuration mysql-config: Unknown system variable.")
			Expect(comp.Status.Phase).To(Equal(appsv1.UpdatingComponentPhase))

			transCtx.RunningWorkload = nil
			check(metav1.ConditionTrue, "WorkloadNotUpdated", "")
			transCtx.RunningWorkload = runningITS
			check(metav1.ConditionTrue, "ReconfigureFailed", "Pod pod-1, configuration mysql-config: Unknown system variable.")

			By("switching back to A while the instance observations still describe B")
			comp.Generation++
			comp.Spec.Configs[0].ConfigHash = ptr.To("A")
			check(metav1.ConditionTrue, "WorkloadNotUpdated", "")
			runningITS.Annotations[constant.KubeBlocksGenerationKey] = "2"
			runningITS.Generation++
			runningITS.Spec.Configs[0].ConfigHash = ptr.To("A")
			check(metav1.ConditionTrue, "WorkloadNotUpdated", "")
			runningITS.Status.ObservedGeneration = runningITS.Generation
			runningITS.Status.UpdatedReplicas = 0
			check(metav1.ConditionTrue, "WorkloadNotUpdated", "")

			By("reporting a current error before the instance is up to date")
			runningITS.Status.InstanceStatus[0].Configs[0].Reconfigure = &workloads.ReconfigureStatus{
				ConfigHash: "A", Error: "unrecognizedError", Message: "Action failed to return a result.",
			}
			check(metav1.ConditionTrue, "ReconfigureResultUnknown", "Pod pod-0, configuration mysql-config: Action failed to return a result.")
			runningITS.Status.InstanceStatus[1].Configs[0].Reconfigure = &workloads.ReconfigureStatus{ConfigHash: "A", Error: "failed"}
			check(metav1.ConditionTrue, "ReconfigureFailed", "Pod pod-1, configuration mysql-config: Reconfigure action failed.")

			for i := range runningITS.Status.InstanceStatus {
				runningITS.Status.InstanceStatus[i].Configs[0] = workloads.InstanceConfigStatus{Name: "mysql-config", ConfigHash: ptr.To("A")}
				runningITS.Status.InstanceStatus[i].UpToDate = true
			}
			runningITS.Status.UpdatedReplicas = 3
			check(metav1.ConditionFalse, "Completed", "")
		})

		It("matches reconfigure errors against the instance template override or inherited configuration", func() {
			comp.UID = uuid.NewUUID()
			runningITS.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(comp, appsv1.GroupVersion.WithKind("Component"))}
			action := &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reconfigure"}}}
			runningITS.Spec.Configs = []workloads.ConfigTemplate{
				{Name: "main", ConfigHash: ptr.To("shared"), Reconfigure: action},
				{Name: "extra", ConfigHash: ptr.To("shared"), Reconfigure: action},
			}
			runningITS.Spec.Instances = []workloads.InstanceTemplate{{
				Name: "reader", Configs: []workloads.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("custom"), Reconfigure: action}},
			}}
			runningITS.Status.UpdatedReplicas = 2
			runningITS.Status.InstanceStatus = []workloads.InstanceStatus{{
				PodName: runningITS.Name + "-reader-0", TemplateName: ptr.To("reader"),
			}}
			check := func(name, hash, reason string) {
				runningITS.Status.InstanceStatus[0].Configs = []workloads.InstanceConfigStatus{{
					Name: name, Reconfigure: &workloads.ReconfigureStatus{ConfigHash: hash, Error: "failed"},
				}}
				Expect(transformer.reconcileProgressingCondition(transCtx)).To(Succeed())
				progress := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
				Expect(progress).NotTo(BeNil())
				Expect(progress.Reason).To(Equal(reason))
			}
			check("main", "shared", "WorkloadNotUpdated")
			check("main", "custom", "ReconfigureFailed")
			check("extra", "shared", "ReconfigureFailed")
			check("removed", "shared", "WorkloadNotUpdated")
			runningITS.Spec.Instances[0].Configs[0].Reconfigure = nil
			check("main", "custom", "WorkloadNotUpdated")
		})

		It("keeps the reconfigure diagnostic in Progressing when the Event needs truncation", func() {
			recorder := &capturingEventRecorder{}
			transCtx.EventRecorder = recorder
			comp.UID = uuid.NewUUID()
			runningITS.OwnerReferences = []metav1.OwnerReference{*metav1.NewControllerRef(comp, appsv1.GroupVersion.WithKind("Component"))}
			runningITS.Spec.Configs = []workloads.ConfigTemplate{{
				Name: "main", ConfigHash: ptr.To("B"), Reconfigure: &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reconfigure"}}},
			}}
			runningITS.Status.UpdatedReplicas = 2
			diagnostic := strings.Repeat("\u754c", 341)
			runningITS.Status.InstanceStatus = []workloads.InstanceStatus{{
				PodName: "pod-0", Configs: []workloads.InstanceConfigStatus{{
					Name: "main", Reconfigure: &workloads.ReconfigureStatus{ConfigHash: "B", Error: "unknown", Message: diagnostic},
				}},
			}}

			Expect(transformer.reconcileProgressingCondition(transCtx)).To(Succeed())
			progress := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(progress).NotTo(BeNil())
			Expect(progress.Message).To(Equal("Pod pod-0, configuration main: " + diagnostic))
			Expect(recorder.events).To(HaveLen(1))
			event := recorder.events[0]
			Expect(event.reason).To(Equal("ReconfigureResultUnknown"))
			Expect(event.message).To(HavePrefix("Pod pod-0, configuration main: \u754c"))
			Expect(utf8.ValidString(event.message)).To(BeTrue())
			Expect(len(event.message)).To(BeNumerically("<=", 1024))
		})

		It("should not be progressing when nothing is in progress", func() {
			err := transformer.reconcileProgressingCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).Should(Equal("Completed"))
		})

		It("should be progressing when workload generation not matching", func() {
			runningITS.Annotations[constant.KubeBlocksGenerationKey] = "999"
			err := transformer.reconcileProgressingCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("WorkloadNotUpdated"))
		})

		It("should be progressing when volume expansion is running", func() {
			runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
				{PodName: "pod-0", VolumeExpansion: true},
			}
			err := transformer.reconcileProgressingCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("VolumeExpansion"))
		})

		It("should be progressing when post-provision is not done", func() {
			transCtx.SynthesizeComponent.LifecycleActions = component.SynthesizedLifecycleActions{
				ComponentLifecycleActions: &appsv1.ComponentLifecycleActions{
					PostProvision: &appsv1.Action{
						Exec: &appsv1.ExecAction{
							Command: []string{"echo", "hello"},
						},
					},
				},
			}

			err := transformer.reconcileProgressingCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("PostProvision"))

			// set post-provision-done annotation
			comp.Annotations[kbCompPostProvisionDoneKey] = time.Now().Format(time.RFC3339Nano)
			err = transformer.reconcileProgressingCondition(transCtx)
			Expect(err).Should(BeNil())
			cond = meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
			Expect(cond.Reason).Should(Equal("Completed"))
		})

		It("should be progressing when scale out is running", func() {
			err := component.NewReplicasStatus(protoITS, []string{"pod-3"}, true, false)
			Expect(err).Should(BeNil())
			transformer.protoITS = protoITS

			err = transformer.reconcileProgressingCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionProgressing)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("ScaleOut"))

			// when scale out is done
			// TODO
		})
	})

	Context("reconcileAvailableCondition", func() {
		It("should be available when no available policy is defined", func() {
			comp.Status.Phase = appsv1.RunningComponentPhase
			err := transformer.reconcileAvailableCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
			Expect(cond).ShouldNot(BeNil())
			Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			Expect(cond.Reason).Should(Equal("Available"))
		})

		Context("WithPhases policy", func() {
			BeforeEach(func() {
				compDef.Spec.Available = &appsv1.ComponentAvailable{
					WithPhases: ptr.To("Running,Updating"),
				}
			})

			It("should be available when phase matches", func() {
				comp.Status.Phase = appsv1.RunningComponentPhase
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
				Expect(cond.Reason).Should(Equal("Available"))
			})

			It("should not be available when phase does not match", func() {
				comp.Status.Phase = appsv1.FailedComponentPhase
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).Should(Equal("PhaseCheckFail"))
			})

			It("should be unknown when phase is empty", func() {
				comp.Status.Phase = ""
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionUnknown))
			})
		})

		Context("WithRole policy", func() {
			BeforeEach(func() {
				compDef.Spec.Available = &appsv1.ComponentAvailable{
					WithRole: ptr.To("leader"),
				}
			})

			It("should be available when role is present", func() {
				runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: "pod-0", Role: "leader"},
					{PodName: "pod-1", Role: "follower"},
				}
				transCtx.RunningWorkload = runningITS
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
				Expect(cond.Reason).Should(Equal("Available"))
			})

			It("should not be available when role is not present", func() {
				runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: "pod-0", Role: "follower"},
				}
				transCtx.RunningWorkload = runningITS
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).Should(Equal("RoleCheckFail"))
			})

			It("should not be available when workload is nil", func() {
				transCtx.RunningWorkload = nil
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).Should(Equal("RoleCheckFail"))
			})
		})

		Context("WithPhases and WithRole combined policy", func() {
			BeforeEach(func() {
				compDef.Spec.Available = &appsv1.ComponentAvailable{
					WithPhases: ptr.To("Running"),
					WithRole:   ptr.To("leader"),
				}
			})

			It("should be available when both checks pass", func() {
				comp.Status.Phase = appsv1.RunningComponentPhase
				runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: "pod-0", Role: "leader"},
				}
				transCtx.RunningWorkload = runningITS
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
			})

			It("should not be available when phase check fails", func() {
				comp.Status.Phase = appsv1.FailedComponentPhase
				runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: "pod-0", Role: "leader"},
				}
				transCtx.RunningWorkload = runningITS
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).Should(Equal("PhaseCheckFail"))
			})

			It("should not be available when role check fails", func() {
				comp.Status.Phase = appsv1.RunningComponentPhase
				runningITS.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: "pod-0", Role: "follower"},
				}
				transCtx.RunningWorkload = runningITS
				err := transformer.reconcileAvailableCondition(transCtx)
				Expect(err).Should(BeNil())

				cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).Should(Equal("RoleCheckFail"))
			})
		})

		It("should skip setting condition when neither WithPhases nor WithRole is set", func() {
			compDef.Spec.Available = &appsv1.ComponentAvailable{}
			err := transformer.reconcileAvailableCondition(transCtx)
			Expect(err).Should(BeNil())

			cond := meta.FindStatusCondition(comp.Status.Conditions, appsv1.ComponentConditionAvailable)
			Expect(cond).Should(BeNil())
		})
	})
})
