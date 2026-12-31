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

package instanceset

import (
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	"github.com/apecloud/kubeblocks/pkg/controller/instancetemplate"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	workloadctrl "github.com/apecloud/kubeblocks/pkg/controller/workloads"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

func TestStatusConditionsRequireExpectedInstances(t *testing.T) {
	for _, tc := range []struct {
		name           string
		replicas       *int32
		ready, failed  []string
		named, healthy bool
	}{
		{name: "no instances", replicas: ptr.To[int32](2)},
		{name: "healthy subset", replicas: ptr.To[int32](2), ready: []string{"demo-0"}},
		{name: "wrong identity replaces a missing target", replicas: ptr.To[int32](2), ready: []string{"demo-0", "demo-2"}},
		{name: "old default identity cannot replace named target", replicas: ptr.To[int32](2), ready: []string{"demo-0", "demo-1"}, named: true},
		{name: "all targets healthy", replicas: ptr.To[int32](2), ready: []string{"demo-0", "demo-1"}, healthy: true},
		{name: "failed target", replicas: ptr.To[int32](1), failed: []string{"demo-0"}},
		{name: "failed extra does not block healthy target", replicas: ptr.To[int32](1), ready: []string{"demo-0"}, failed: []string{"demo-1"}, healthy: true},
		{name: "zero target with failed extra", replicas: ptr.To[int32](0), failed: []string{"demo-0"}, healthy: true},
		{name: "default target is one", ready: []string{"demo-0"}, healthy: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			its := &workloads.InstanceSet{
				ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Generation: 1},
				Spec: workloads.InstanceSetSpec{Replicas: tc.replicas,
					Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "db", Image: "db:v1"}}}}},
				Status: workloads.InstanceSetStatus{ObservedGeneration: 1},
			}
			if tc.named {
				its.Spec.Instances = []workloads.InstanceTemplate{{Name: "named", Replicas: ptr.To[int32](1)}}
			}
			tree := kubebuilderx.NewObjectTree()
			tree.SetRoot(its)
			for _, name := range append(append([]string(nil), tc.ready...), tc.failed...) {
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"}, Spec: *its.Spec.Template.Spec.DeepCopy()}
				pod.Status.Phase = corev1.PodFailed
				if slices.Contains(tc.ready, name) {
					pod.Status.Phase = corev1.PodRunning
					pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue, LastTransitionTime: metav1.Now()}}
					pod.Status.ContainerStatuses = []corev1.ContainerStatus{{Name: "db", Image: "db:v1", Ready: true}}
				}
				if err := tree.Add(pod); err != nil {
					t.Fatal(err)
				}
			}
			if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
				t.Fatal(err)
			}
			for _, kind := range []workloads.ConditionType{workloads.InstanceReady, workloads.InstanceAvailable} {
				condition := meta.FindStatusCondition(its.Status.Conditions, string(kind))
				want := metav1.ConditionFalse
				if tc.healthy {
					want = metav1.ConditionTrue
				}
				if condition == nil || condition.Status != want {
					t.Errorf("%s = %#v, want %s", kind, condition, want)
				}
			}
			if its.Status.Replicas != int32(len(tc.ready)+len(tc.failed)) || its.Status.ReadyReplicas != int32(len(tc.ready)) || its.Status.AvailableReplicas != int32(len(tc.ready)) {
				t.Errorf("runtime counts must retain extra instances: %#v", its.Status)
			}
			if meta.IsStatusConditionTrue(its.Status.Conditions, string(workloads.InstanceFailure)) != (len(tc.failed) > 0) {
				t.Error("failure reporting must retain extra instances")
			}
		})
	}
}

var _ = Describe("status reconciler test", func() {
	BeforeEach(func() {
		its = builder.NewInstanceSetBuilder(namespace, name).
			SetUID(uid).
			SetReplicas(3).
			SetSelectorMatchLabel(selectors).
			SetTemplate(template).
			SetVolumeClaimTemplates(volumeClaimTemplates...).
			SetMinReadySeconds(minReadySeconds).
			SetRoles(roles).
			GetObject()
		priorityMap = ComposeRolePriorityMap(its.Spec.Roles)
	})

	It("publishes absent desired instances after explicit flat ordinal transfer", func() {
		replicas, one := int32(2), int32(1)
		its = &workloads.InstanceSet{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Generation: 3},
			Spec: workloads.InstanceSetSpec{
				Replicas: &replicas, FlatInstanceOrdinal: true, Template: corev1.PodTemplateSpec{},
				Instances: []workloads.InstanceTemplate{
					{Name: "a", Replicas: &one, Ordinals: workloads.Ordinals{Discrete: []int32{1}}},
					{Name: "b", Replicas: &one, Ordinals: workloads.Ordinals{Discrete: []int32{0}}},
				},
			},
			Status: workloads.InstanceSetStatus{
				ObservedGeneration: 3,
				ReadyReplicas:      2,
				Conditions: []metav1.Condition{{
					Type:               string(workloads.InstanceReady),
					Status:             metav1.ConditionTrue,
					ObservedGeneration: 2,
				}},
				AssignedOrdinals: map[string]workloads.Ordinals{
					"a": {Discrete: []int32{0}}, "b": {Discrete: []int32{1}},
				},
				InstanceStatus: []workloads.InstanceStatus{{PodName: "demo-0"}, {PodName: "demo-1"}},
			},
		}
		tree := kubebuilderx.NewObjectTree()
		tree.SetRoot(its)

		result, err := NewStatusReconciler().Reconcile(tree)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(result).Should(Equal(kubebuilderx.Continue))
		Expect(its.Status.ReadyReplicas).Should(BeZero())
		Expect(its.Status.InstanceStatus).Should(HaveLen(2))
		for _, kind := range []workloads.ConditionType{workloads.InstanceReady, workloads.InstanceAvailable} {
			condition := meta.FindStatusCondition(its.Status.Conditions, string(kind))
			Expect(condition).ShouldNot(BeNil())
			Expect(condition.Status).Should(Equal(metav1.ConditionFalse))
		}
		for name, template := range map[string]string{"demo-0": "b", "demo-1": "a"} {
			status := its.FindInstanceStatus(name)
			Expect(status).ShouldNot(BeNil())
			Expect(status.TemplateName).Should(Equal(ptr.To(template)))
			Expect(status.DesiredState).Should(Equal(workloads.InstanceDesiredStateActive))
			Expect(status.CurrentState).Should(Equal(workloads.InstanceCurrentStateAbsent))
		}
	})

	It("uses the active flat allocation while the current Pod still carries the old template", func() {
		replicas := int32(1)
		its = &workloads.InstanceSet{
			ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default"},
			Spec: workloads.InstanceSetSpec{
				Replicas: &replicas, FlatInstanceOrdinal: true, Template: corev1.PodTemplateSpec{},
				Instances: []workloads.InstanceTemplate{{
					Name: "fast", Replicas: &replicas, Ordinals: workloads.Ordinals{Discrete: []int32{0}},
				}},
			},
			Status: workloads.InstanceSetStatus{
				AssignedOrdinals: map[string]workloads.Ordinals{"": {Discrete: []int32{0}}},
				UpdateRevisions:  map[string]string{"demo-0": "target"},
			},
		}
		tree := kubebuilderx.NewObjectTree()
		tree.SetRoot(its)
		pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: "demo-0", Labels: map[string]string{constant.KBAppInstanceTemplateLabelKey: ""},
		}}

		assignments, templateNames, err := instancetemplate.BuildAssignments(tree, its)
		Expect(err).ShouldNot(HaveOccurred())
		nameToTemplateMap, err := instancetemplate.BuildInstanceTemplateExtMap(its, tree)
		Expect(err).ShouldNot(HaveOccurred())
		Expect(setInstanceStatus(tree, its, []*corev1.Pod{pod}, assignments, templateNames, nameToTemplateMap)).Should(Succeed())
		status := its.FindInstanceStatus("demo-0")
		Expect(status).ShouldNot(BeNil())
		Expect(status.TemplateName).ShouldNot(BeNil())
		Expect(*status.TemplateName).Should(Equal("fast"))
		Expect(status.DesiredState).Should(Equal(workloads.InstanceDesiredStateActive))
	})

	Context("PreCondition & Reconcile", func() {
		reconcilePods := func(tree *kubebuilderx.ObjectTree) {
			By("fix meta")
			reconciler = NewFixMetaReconciler()
			res, err := reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Commit))

			By("update revisions")
			reconciler = NewRevisionUpdateReconciler()
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))

			By("assistant object")
			reconciler = NewAssistantObjectReconciler()
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))

			By("replicas alignment")
			reconciler = NewReplicasAlignmentReconciler()
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
		}

		makePodAvailableWithRevision := func(pod *corev1.Pod, revision string, updatePodAvailable bool) {
			pod.Labels[appsv1.ControllerRevisionHashLabelKey] = revision
			pod.Status.Phase = corev1.PodRunning
			condition := corev1.PodCondition{
				Type:               corev1.PodReady,
				Status:             corev1.ConditionTrue,
				LastTransitionTime: metav1.NewTime(time.Now()),
			}
			if updatePodAvailable {
				condition.LastTransitionTime = metav1.NewTime(time.Now().Add(-1 * minReadySeconds * time.Second))
			}
			pod.Status.Conditions = []corev1.PodCondition{condition}
			pod.Status.ContainerStatuses = nil
			for _, c := range pod.Spec.Containers {
				pod.Status.ContainerStatuses = append(pod.Status.ContainerStatuses, corev1.ContainerStatus{
					Name:  c.Name,
					Image: c.Image,
					State: corev1.ContainerState{
						Running: &corev1.ContainerStateRunning{
							StartedAt: metav1.NewTime(time.Now()),
						},
					},
				})
			}
		}

		It("defers runtime status until revision publication", func() {
			its.Generation = 2
			its.Status.ObservedGeneration = 1
			tree := kubebuilderx.NewObjectTree()
			tree.SetRoot(its)
			Expect(NewStatusReconciler().PreCondition(tree)).Should(Equal(kubebuilderx.ConditionSatisfied))
			_, err := NewStatusReconciler().Reconcile(tree)
			Expect(err).NotTo(HaveOccurred())
			Expect(its.Status.InstanceStatus).To(BeEmpty())
			Expect(its.Status.Conditions).To(BeEmpty())

			its.Status.ObservedGeneration = its.Generation
			Expect(NewStatusReconciler().PreCondition(tree)).Should(Equal(kubebuilderx.ConditionSatisfied))
		})

		It("should work well", func() {
			By("PreCondition")
			its.Generation = 1
			tree := kubebuilderx.NewObjectTree()
			tree.SetRoot(its)

			By("prepare current tree")
			replicas := int32(7)
			its.Spec.Replicas = &replicas
			its.Spec.PodManagementPolicy = appsv1.ParallelPodManagement
			nameHello := "hello"
			instanceHello := workloads.InstanceTemplate{
				Name: nameHello,
			}
			its.Spec.Instances = append(its.Spec.Instances, instanceHello)
			generateNameFoo := "foo"
			replicasFoo := int32(2)
			instanceFoo := workloads.InstanceTemplate{
				Name:     generateNameFoo,
				Replicas: &replicasFoo,
			}
			its.Spec.Instances = append(its.Spec.Instances, instanceFoo)

			// prepare for update
			reconcilePods(tree)

			By("all pods are not ready")
			reconciler = NewStatusReconciler()
			Expect(reconciler.PreCondition(tree)).Should(Equal(kubebuilderx.ConditionSatisfied))
			res, err := reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Status.Replicas).Should(BeEquivalentTo(0))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(0))
			for _, templateStatus := range its.Status.TemplatesStatus {
				Expect(templateStatus.Replicas).Should(BeEquivalentTo(0))
				Expect(templateStatus.ReadyReplicas).Should(BeEquivalentTo(0))
				Expect(templateStatus.AvailableReplicas).Should(BeEquivalentTo(0))
				Expect(templateStatus.UpdatedReplicas).Should(BeEquivalentTo(0))
				Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(0))
			}

			By("make all pods ready with old revision")
			pods := tree.List(&corev1.Pod{})
			currentRevisionMap := map[string]string{}
			oldRevision := "old-revision"
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				makePodAvailableWithRevision(pod, oldRevision, false)
				currentRevisionMap[pod.Name] = oldRevision
			}
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.ContinueWithRetryAfter(time.Second)))
			Expect(its.Status.Replicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(replicas))
			for _, templateStatus := range its.Status.TemplatesStatus {
				if templateStatus.Name == nameHello {
					Expect(templateStatus.Replicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.ReadyReplicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(1))
				}
				if templateStatus.Name == generateNameFoo {
					Expect(templateStatus.Replicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.ReadyReplicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(replicasFoo))
				}
				Expect(templateStatus.AvailableReplicas).Should(BeEquivalentTo(0))
				Expect(templateStatus.UpdatedReplicas).Should(BeEquivalentTo(0))
			}
			currentRevisions, _ := buildRevisions(currentRevisionMap)
			Expect(its.Status.CurrentRevisions).Should(Equal(currentRevisions))
			Expect(its.Status.Conditions[1].Type).Should(BeEquivalentTo(workloads.InstanceAvailable))
			Expect(its.Status.Conditions[1].Status).Should(BeEquivalentTo(corev1.ConditionFalse))

			By("make all pods available with latest revision")
			updateRevisions, err := GetRevisions(its.Status.UpdateRevisions)
			Expect(err).Should(BeNil())
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				makePodAvailableWithRevision(pod, updateRevisions[pod.Name], true)
			}
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Status.Replicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(replicas))
			for _, templateStatus := range its.Status.TemplatesStatus {
				if templateStatus.Name == nameHello {
					Expect(templateStatus.Replicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.ReadyReplicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.AvailableReplicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.UpdatedReplicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(1))
				}
				if templateStatus.Name == generateNameFoo {
					Expect(templateStatus.Replicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.ReadyReplicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.AvailableReplicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.UpdatedReplicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(replicasFoo))
				}
			}
			Expect(its.Status.CurrentRevisions).Should(Equal(its.Status.UpdateRevisions))
			Expect(its.Status.Conditions).Should(HaveLen(2))
			Expect(its.Status.Conditions[1].Type).Should(BeEquivalentTo(workloads.InstanceAvailable))
			Expect(its.Status.Conditions[1].Status).Should(BeEquivalentTo(corev1.ConditionTrue))

			By("make all pods not ready")
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				condition := intctrlutil.GetPodCondition(&pod.Status, corev1.PodReady)
				Expect(condition).ShouldNot(BeNil())
				condition.Status = corev1.ConditionFalse
			}
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Status.Replicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(replicas))
			for _, templateStatus := range its.Status.TemplatesStatus {
				if templateStatus.Name == nameHello {
					Expect(templateStatus.Replicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.UpdatedReplicas).Should(BeEquivalentTo(1))
					Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(1))
				}
				if templateStatus.Name == generateNameFoo {
					Expect(templateStatus.Replicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.UpdatedReplicas).Should(BeEquivalentTo(replicasFoo))
					Expect(templateStatus.CurrentReplicas).Should(BeEquivalentTo(replicasFoo))
				}
				Expect(templateStatus.ReadyReplicas).Should(BeEquivalentTo(0))
				Expect(templateStatus.AvailableReplicas).Should(BeEquivalentTo(0))
			}
			Expect(its.Status.CurrentRevisions).Should(Equal(its.Status.UpdateRevisions))

			By("make all pods failed")
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				pod.Status.Phase = corev1.PodFailed
			}
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Status.Conditions).Should(HaveLen(3))
			failureNames := []string{"bar-0", "bar-1", "bar-2", "bar-3", "bar-foo-0", "bar-foo-1", "bar-hello-0"}
			message, err := json.Marshal(failureNames)
			Expect(err).Should(BeNil())
			Expect(its.Status.Conditions[0].Type).Should(BeEquivalentTo(workloads.InstanceReady))
			Expect(its.Status.Conditions[0].Status).Should(BeEquivalentTo(metav1.ConditionFalse))
			Expect(its.Status.Conditions[0].Reason).Should(BeEquivalentTo(workloads.ReasonNotReady))
			Expect(its.Status.Conditions[0].Message).Should(BeEquivalentTo(message))
			Expect(its.Status.Conditions[2].Type).Should(BeEquivalentTo(workloads.InstanceFailure))
			Expect(its.Status.Conditions[2].Reason).Should(BeEquivalentTo(workloads.ReasonInstanceFailure))
			Expect(its.Status.Conditions[2].Message).Should(BeEquivalentTo(message))
		})

		It("updates image in-place", func() {
			tree := kubebuilderx.NewObjectTree()
			tree.SetRoot(its)
			its.Spec.PodManagementPolicy = appsv1.ParallelPodManagement
			reconcilePods(tree)
			reconciler = NewStatusReconciler()
			Expect(reconciler.PreCondition(tree)).Should(Equal(kubebuilderx.ConditionSatisfied))

			By("make all pods available")
			pods := tree.List(&corev1.Pod{})
			updateRevisions, err := GetRevisions(its.Status.UpdateRevisions)
			Expect(err).Should(BeNil())
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				makePodAvailableWithRevision(pod, updateRevisions[pod.Name], true)
			}
			res, err := reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			replicas := *its.Spec.Replicas
			Expect(its.Status.Replicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(replicas))

			By("update image")
			newImage := "bar-new"
			its.Spec.Template.Spec.Containers[0].Image = newImage
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				pod.Spec.Containers[0].Image = newImage
			}
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Status.Replicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(0))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.Conditions).Should(HaveLen(2))
			Expect(its.Status.Conditions[0].Type).Should(BeEquivalentTo(workloads.InstanceReady))
			Expect(its.Status.Conditions[0].Status).Should(BeEquivalentTo(corev1.ConditionFalse))

			By("make all containers of pod ready")
			for _, object := range pods {
				pod, ok := object.(*corev1.Pod)
				Expect(ok).Should(BeTrue())
				makePodAvailableWithRevision(pod, updateRevisions[pod.Name], true)
			}
			res, err = reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Status.Replicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.ReadyReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.AvailableReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.UpdatedReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.CurrentReplicas).Should(BeEquivalentTo(replicas))
			Expect(its.Status.Conditions).Should(HaveLen(2))
			Expect(its.Status.Conditions[0].Type).Should(BeEquivalentTo(workloads.InstanceReady))
			Expect(its.Status.Conditions[0].Status).Should(BeEquivalentTo(corev1.ConditionTrue))
		})

		It("updates nodeSelectorOnce Annotation", func() {
			tree := kubebuilderx.NewObjectTree()
			tree.SetRoot(its)
			reconcilePods(tree)

			name := "bar-0"
			nodeName := "foo"
			Expect(MergeNodeSelectorOnceAnnotation(its, map[string]string{name: nodeName})).To(Succeed())
			By("mock pod's nodeName")
			pods := tree.List(&corev1.Pod{})
			for _, podObj := range pods {
				pod := podObj.(*corev1.Pod)
				if pod.Name != name {
					continue
				}
				pod.Spec.NodeName = nodeName
				break
			}
			reconciler = NewStatusReconciler()
			res, err := reconciler.Reconcile(tree)
			Expect(err).Should(BeNil())
			Expect(res).Should(Equal(kubebuilderx.Continue))
			Expect(its.Annotations[constant.NodeSelectorOnceAnnotationKey]).To(BeEmpty())
		})
	})

	Context("setInstanceStatus function", func() {
		It("should work well", func() {
			its.Generation = 3
			its.Status.ObservedGeneration = 3
			pods := []*corev1.Pod{
				builder.NewPodBuilder(namespace, "bar-0").AddLabels(RoleLabelKey, "follower").GetObject(),
				builder.NewPodBuilder(namespace, "bar-1").AddLabels(RoleLabelKey, "leader").GetObject(),
				builder.NewPodBuilder(namespace, "bar-2").AddLabels(RoleLabelKey, "follower").GetObject(),
			}
			readyCondition := corev1.PodCondition{
				Type:               corev1.PodReady,
				Status:             corev1.ConditionTrue,
				LastTransitionTime: metav1.NewTime(time.Now().Add(-time.Hour)),
			}
			pods[0].Status.Conditions = append(pods[0].Status.Conditions, readyCondition)
			pods[1].Status.Conditions = append(pods[1].Status.Conditions, readyCondition)
			pods[0].Status.Phase = corev1.PodRunning
			pods[1].Status.Phase = corev1.PodRunning
			pods[2].Status.Phase = corev1.PodFailed
			for _, pod := range pods {
				pod.Labels[appsv1.ControllerRevisionHashLabelKey] = "current"
			}
			oldInstanceStatus := []workloads.InstanceStatus{
				{
					PodName: "bar-0",
					Role:    "leader",
				},
				{
					PodName: "bar-1",
					Role:    "follower",
				},
				{
					PodName: "bar-2",
					Role:    "follower",
				},
			}
			replicas := int32(3)
			its.Spec.Replicas = &replicas
			its.Status.InstanceStatus = oldInstanceStatus
			its.Status.UpdateRevisions = map[string]string{
				"bar-0": "target", "bar-1": "target", "bar-2": "target",
			}
			assignments, templateNames, err := instancetemplate.BuildAssignments(nil, its)
			Expect(err).ShouldNot(HaveOccurred())
			nameToTemplateMap, err := instancetemplate.BuildInstanceTemplateExtMap(its, nil)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(setInstanceStatus(nil, its, pods, assignments, templateNames, nameToTemplateMap)).Should(Succeed())

			Expect(its.Status.InstanceStatus).Should(HaveLen(3))
			Expect(its.Status.InstanceStatus[0].PodName).Should(Equal("bar-0"))
			Expect(its.Status.InstanceStatus[0].Role).Should(Equal("follower"))
			Expect(its.Status.InstanceStatus[0].DesiredState).Should(Equal(workloads.InstanceDesiredStateActive))
			Expect(its.Status.InstanceStatus[0].CurrentState).Should(Equal(workloads.InstanceCurrentStatePresent))
			Expect(its.Status.InstanceStatus[0].CurrentRevision).Should(Equal("current"))
			Expect(its.Status.InstanceStatus[0].UpdateRevision).Should(Equal("target"))
			Expect(its.Status.InstanceStatus[0].Ready).Should(BeTrue())
			Expect(its.Status.InstanceStatus[0].Available).Should(BeTrue())
			Expect(its.Status.InstanceStatus[0].TemplateName).ShouldNot(BeNil())
			Expect(*its.Status.InstanceStatus[0].TemplateName).Should(BeEmpty())
			Expect(its.Status.InstanceStatus[1].PodName).Should(Equal("bar-1"))
			Expect(its.Status.InstanceStatus[1].Role).Should(Equal("leader"))
			Expect(its.Status.InstanceStatus[2].PodName).Should(Equal("bar-2"))
			Expect(its.Status.InstanceStatus[2].Role).Should(Equal(""))
			Expect(its.Status.InstanceStatus[2].Failed).Should(BeTrue())
		})

		It("retains an offline identity and template while its Pod disappears", func() {
			replicas := int32(1)
			its.Spec.Replicas = &replicas
			its.Spec.OfflineInstances = []string{"bar-0"}
			defaultTemplate := ""
			its.Status.InstanceStatus = []workloads.InstanceStatus{{
				PodName:        "bar-0",
				TemplateName:   &defaultTemplate,
				DesiredState:   workloads.InstanceDesiredStateActive,
				CurrentState:   workloads.InstanceCurrentStatePresent,
				UpdateRevision: "stale-target",
				UpToDate:       true,
				Ready:          true,
				Available:      true,
				Failed:         true,
			}}
			pod := builder.NewPodBuilder(namespace, "bar-0").GetObject()

			assignments, templateNames, err := instancetemplate.BuildAssignments(nil, its)
			Expect(err).ShouldNot(HaveOccurred())
			nameToTemplateMap, err := instancetemplate.BuildInstanceTemplateExtMap(its, nil)
			Expect(err).ShouldNot(HaveOccurred())
			Expect(setInstanceStatus(nil, its, []*corev1.Pod{pod}, assignments, templateNames, nameToTemplateMap)).Should(Succeed())
			status := its.FindInstanceStatus("bar-0")
			Expect(status).ShouldNot(BeNil())
			Expect(status.DesiredState).Should(Equal(workloads.InstanceDesiredStateOffline))
			Expect(status.CurrentState).Should(Equal(workloads.InstanceCurrentStatePresent))
			Expect(status.UpdateRevision).Should(BeEmpty())
			Expect(status.UpToDate).Should(BeFalse())
			Expect(status.TemplateName).ShouldNot(BeNil())
			Expect(*status.TemplateName).Should(BeEmpty())

			pod.DeletionTimestamp = &metav1.Time{Time: metav1.Now().Time}
			Expect(setInstanceStatus(nil, its, []*corev1.Pod{pod}, assignments, templateNames, nameToTemplateMap)).Should(Succeed())
			Expect(its.FindInstanceStatus("bar-0").CurrentState).Should(Equal(workloads.InstanceCurrentStateTerminating))

			Expect(setInstanceStatus(nil, its, nil, assignments, templateNames, nameToTemplateMap)).Should(Succeed())
			status = its.FindInstanceStatus("bar-0")
			Expect(status).ShouldNot(BeNil())
			Expect(status.CurrentState).Should(Equal(workloads.InstanceCurrentStateAbsent))
			Expect(status.CurrentRevision).Should(BeEmpty())
			Expect(status.Ready).Should(BeFalse())
			Expect(status.Available).Should(BeFalse())
			Expect(status.Failed).Should(BeFalse())
			Expect(status.TemplateName).ShouldNot(BeNil())
			Expect(*status.TemplateName).Should(BeEmpty())
		})

		Context("restore condition", func() {
			BeforeEach(func() {
				its.Spec.VolumeClaimTemplates[0].Annotations = map[string]string{
					constant.RestoreSourceKindAnnotationKey: "ExampleSource",
				}
			})

			newRestorePVC := func(name string, status corev1.ConditionStatus) *corev1.PersistentVolumeClaim {
				pvc := builder.NewPVCBuilder(namespace, name).GetObject()
				pvc.Status.Conditions = []corev1.PersistentVolumeClaimCondition{{
					Type:    corev1.PersistentVolumeClaimConditionType(workloads.InstanceRestore),
					Status:  status,
					Reason:  "Restore",
					Message: "restore status",
				}}
				return pvc
			}

			It("should wait for expected restore PVCs to be created", func() {
				tree := kubebuilderx.NewObjectTree()
				tree.SetRoot(its)

				cond, err := buildRestoreCondition(tree, its)
				Expect(err).Should(BeNil())
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionUnknown))
				Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreRunning))
			})

			It("should complete when expected restore PVCs are completed", func() {
				replicas := int32(1)
				its.Spec.Replicas = &replicas
				tree := kubebuilderx.NewObjectTree()
				tree.SetRoot(its)
				pvcName := intctrlutil.ComposePVCName(its.Spec.VolumeClaimTemplates[0], its.Name, its.Name+"-0")
				Expect(tree.Add(newRestorePVC(pvcName, corev1.ConditionTrue))).Should(Succeed())

				cond, err := buildRestoreCondition(tree, its)
				Expect(err).Should(BeNil())
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionTrue))
				Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreCompleted))
			})

			It("should fail when any expected restore PVC fails", func() {
				replicas := int32(1)
				its.Spec.Replicas = &replicas
				tree := kubebuilderx.NewObjectTree()
				tree.SetRoot(its)
				pvcName := intctrlutil.ComposePVCName(its.Spec.VolumeClaimTemplates[0], its.Name, its.Name+"-0")
				Expect(tree.Add(newRestorePVC(pvcName, corev1.ConditionFalse))).Should(Succeed())

				cond, err := buildRestoreCondition(tree, its)
				Expect(err).Should(BeNil())
				Expect(cond).ShouldNot(BeNil())
				Expect(cond.Status).Should(Equal(metav1.ConditionFalse))
				Expect(cond.Reason).Should(Equal(workloads.ReasonRestoreFailed))
			})
		})
	})
})

func TestLegacyInstanceStatusTracksConfigAndPVCConvergence(t *testing.T) {
	t.Run("dynamic config", func(t *testing.T) {
		configs := []workloads.ConfigTemplate{{Name: "mysql", ConfigHash: ptr.To("old")}}
		its, tree, pods := newLegacyInstanceStatusFixture(t, configs)
		its.Generation++
		its.Spec.Configs[0].ConfigHash = ptr.To("new")
		if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
			t.Fatal(err)
		}
		assertLegacyUpToDate(t, its, "demo-0", false)
		assertLegacyUpToDate(t, its, "demo-1", false)

		for _, pod := range pods {
			if err := workloadctrl.ConfigsToPod(its.Spec.Configs, pod); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
			t.Fatal(err)
		}
		assertLegacyUpToDate(t, its, "demo-0", true)
		assertLegacyUpToDate(t, its, "demo-1", true)
	})

	t.Run("PVC expansion is scoped to one template", func(t *testing.T) {
		claim := corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: "data"},
			Spec: corev1.PersistentVolumeClaimSpec{Resources: corev1.VolumeResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceStorage: resource.MustParse("1Gi")},
			}},
		}
		its, tree, _ := newLegacyInstanceStatusFixture(t, nil)
		its.Spec.VolumeClaimTemplates = []corev1.PersistentVolumeClaim{claim}
		addLegacyPVCs(t, tree, its, resource.MustParse("1Gi"))
		if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
			t.Fatal(err)
		}

		its.Generation++
		expanded := claim.DeepCopy()
		expanded.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("2Gi")
		its.Spec.Instances[0].VolumeClaimTemplates = []corev1.PersistentVolumeClaim{*expanded}
		oldRevisions, _ := GetRevisions(its.Status.UpdateRevisions)
		if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
			t.Fatal(err)
		}
		newRevisions, _ := GetRevisions(its.Status.UpdateRevisions)
		if oldRevisions["demo-0"] != newRevisions["demo-0"] {
			t.Fatal("PVC expansion must remain outside the legacy Pod revision hash")
		}
		assertLegacyUpToDate(t, its, "demo-0", false)
		assertLegacyUpToDate(t, its, "demo-1", true)

		pvc := legacyPVCForInstance(tree, "demo-0")
		pvc.Spec.Resources.Requests[corev1.ResourceStorage] = resource.MustParse("2Gi")
		if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
			t.Fatal(err)
		}
		status := its.FindInstanceStatus("demo-0")
		if status.UpToDate || !status.VolumeExpansion {
			t.Fatalf("running expansion was not reflected: %#v", status)
		}

		pvc.Status.Capacity[corev1.ResourceStorage] = resource.MustParse("2Gi")
		if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
			t.Fatal(err)
		}
		status = its.FindInstanceStatus("demo-0")
		if !status.UpToDate || status.VolumeExpansion {
			t.Fatalf("completed expansion did not converge: %#v", status)
		}
		for _, missing := range []string{"PVC", "capacity"} {
			for _, previous := range []bool{false, true} {
				t.Run(fmt.Sprintf("missing %s preserves %t", missing, previous), func(t *testing.T) {
					desired := its.Spec.Instances[0].VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage]
					capacity := desired.DeepCopy()
					if !previous {
						capacity.Sub(resource.MustParse("1Gi"))
					}
					pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: capacity}
					if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
						t.Fatal(err)
					}
					if its.FindInstanceStatus("demo-0").UpToDate != previous {
						t.Fatalf("initial UpToDate = %t, want %t", its.FindInstanceStatus("demo-0").UpToDate, previous)
					}

					if missing == "PVC" {
						if err := tree.Delete(pvc); err != nil {
							t.Fatal(err)
						}
					} else {
						pvc.Status.Capacity = nil
					}
					if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
						t.Fatal(err)
					}
					if its.FindInstanceStatus("demo-0").UpToDate != previous {
						t.Errorf("missing %s changed UpToDate from %t to %t", missing, previous, its.FindInstanceStatus("demo-0").UpToDate)
					}

					its.Generation++
					desired.Add(resource.MustParse("1Gi"))
					its.Spec.Instances[0].VolumeClaimTemplates[0].Spec.Resources.Requests[corev1.ResourceStorage] = desired
					if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
						t.Fatal(err)
					}
					if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
						t.Fatal(err)
					}
					if its.FindInstanceStatus("demo-0").UpToDate {
						t.Error("the previous result must not confirm a new capacity target")
					}

					pvc.Spec.Resources.Requests[corev1.ResourceStorage] = desired
					pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: desired}
					if err := tree.Add(pvc); err != nil {
						t.Fatal(err)
					}
					if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
						t.Fatal(err)
					}
					if !its.FindInstanceStatus("demo-0").UpToDate {
						t.Error("observing the new capacity must restore convergence")
					}
				})
			}
		}

	})
}

func TestLegacyAllocationChangesStayInDesiredAndCurrentState(t *testing.T) {
	its, tree, _ := newLegacyDefaultInstanceStatusFixture(t, 2)

	its.Generation++
	its.Spec.Replicas = ptr.To[int32](3)
	if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	added := its.FindInstanceStatus("demo-2")
	if added == nil || added.DesiredState != workloads.InstanceDesiredStateActive || added.CurrentState != workloads.InstanceCurrentStateAbsent || added.UpToDate {
		t.Fatalf("added identity was not expressed by desired/current state: %#v", added)
	}

	its.Generation++
	its.Spec.Replicas = ptr.To[int32](1)
	if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	released := its.FindInstanceStatus("demo-1")
	if released == nil || released.DesiredState != workloads.InstanceDesiredStateReleased || released.CurrentState != workloads.InstanceCurrentStatePresent || released.UpToDate {
		t.Fatalf("removed identity was not expressed as Released/Present: %#v", released)
	}

	its.Generation++
	its.Spec.OfflineInstances = []string{"demo-0"}
	if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	offline := its.FindInstanceStatus("demo-0")
	if offline == nil || offline.DesiredState != workloads.InstanceDesiredStateOffline || offline.CurrentState != workloads.InstanceCurrentStatePresent || offline.UpToDate {
		t.Fatalf("offline identity was not expressed as Offline/Present: %#v", offline)
	}
}

func newLegacyInstanceStatusFixture(t *testing.T, configs []workloads.ConfigTemplate) (*workloads.InstanceSet, *kubebuilderx.ObjectTree, map[string]*corev1.Pod) {
	t.Helper()
	its := legacyInstanceStatusSet(2)
	its.Spec.Configs = configs
	tree := kubebuilderx.NewObjectTree()
	tree.SetRoot(its)
	if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	templates, err := instancetemplate.BuildInstanceTemplateExtMap(its, tree)
	if err != nil {
		t.Fatal(err)
	}
	pods := make(map[string]*corev1.Pod, len(templates))
	for name, template := range templates {
		pod, err := buildInstancePodByTemplate(name, template, its, "")
		if err != nil {
			t.Fatal(err)
		}
		pod.Status.Phase = corev1.PodRunning
		if err := tree.Add(pod); err != nil {
			t.Fatal(err)
		}
		pods[name] = pod
	}
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	assertLegacyUpToDate(t, its, "demo-0", true)
	assertLegacyUpToDate(t, its, "demo-1", true)
	return its, tree, pods
}

func newLegacyDefaultInstanceStatusFixture(t *testing.T, replicas int32) (*workloads.InstanceSet, *kubebuilderx.ObjectTree, map[string]*corev1.Pod) {
	t.Helper()
	its := legacyInstanceStatusSet(replicas)
	its.Spec.FlatInstanceOrdinal = false
	its.Spec.Instances = nil
	return newLegacyInstanceStatusFixtureFromSet(t, its)
}

func newLegacyInstanceStatusFixtureFromSet(t *testing.T, its *workloads.InstanceSet) (*workloads.InstanceSet, *kubebuilderx.ObjectTree, map[string]*corev1.Pod) {
	t.Helper()
	tree := kubebuilderx.NewObjectTree()
	tree.SetRoot(its)
	if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	templates, err := instancetemplate.BuildInstanceTemplateExtMap(its, tree)
	if err != nil {
		t.Fatal(err)
	}
	pods := make(map[string]*corev1.Pod, len(templates))
	for name, template := range templates {
		pod, err := buildInstancePodByTemplate(name, template, its, "")
		if err != nil {
			t.Fatal(err)
		}
		pod.Status.Phase = corev1.PodRunning
		if err := tree.Add(pod); err != nil {
			t.Fatal(err)
		}
		pods[name] = pod
	}
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	return its, tree, pods
}

func legacyInstanceStatusSet(replicas int32) *workloads.InstanceSet {
	one := int32(1)
	return &workloads.InstanceSet{
		ObjectMeta: metav1.ObjectMeta{Name: "demo", Namespace: "default", Generation: 1},
		Spec: workloads.InstanceSetSpec{
			Replicas:            ptr.To(replicas),
			FlatInstanceOrdinal: true,
			Selector:            &metav1.LabelSelector{MatchLabels: map[string]string{"app": "demo"}},
			Template: corev1.PodTemplateSpec{Spec: corev1.PodSpec{Containers: []corev1.Container{{
				Name: "db", Image: "mysql:old",
			}}}},
			Instances: []workloads.InstanceTemplate{
				{Name: "a", Replicas: &one, Ordinals: workloads.Ordinals{Discrete: []int32{0}}},
				{Name: "b", Replicas: &one, Ordinals: workloads.Ordinals{Discrete: []int32{1}}},
			},
		},
	}
}

func addLegacyPVCs(t *testing.T, tree *kubebuilderx.ObjectTree, its *workloads.InstanceSet, capacity resource.Quantity) {
	t.Helper()
	templates, err := instancetemplate.BuildInstanceTemplateExtMap(its, tree)
	if err != nil {
		t.Fatal(err)
	}
	for name, template := range templates {
		for _, claim := range template.VolumeClaimTemplates {
			pvc := claim.DeepCopy()
			pvc.Name = intctrlutil.ComposePVCName(claim, its.Name, name)
			pvc.Namespace = its.Namespace
			pvc.Labels = map[string]string{constant.KBAppPodNameLabelKey: name}
			pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: capacity.DeepCopy()}
			if err := tree.Add(pvc); err != nil {
				t.Fatal(err)
			}
		}
	}
}

func legacyPVCForInstance(tree *kubebuilderx.ObjectTree, name string) *corev1.PersistentVolumeClaim {
	for _, obj := range tree.List(&corev1.PersistentVolumeClaim{}) {
		pvc := obj.(*corev1.PersistentVolumeClaim)
		if pvc.Labels[constant.KBAppPodNameLabelKey] == name {
			return pvc
		}
	}
	return nil
}

func assertLegacyUpToDate(t *testing.T, its *workloads.InstanceSet, name string, want bool) {
	t.Helper()
	status := its.FindInstanceStatus(name)
	if status == nil || status.UpToDate != want {
		t.Fatalf("instance %s UpToDate = %#v, want %v", name, status, want)
	}
}

func TestDirectConfigOverridesCreationAndConvergence(t *testing.T) {
	for _, layout := range []string{"named", "compressed flat"} {
		t.Run(layout, func(t *testing.T) {
			its, tree, pods, member := newDirectConfigFixture(t, layout)
			specific := pods[member]
			if specific.Spec.Volumes[0].ConfigMap.Name != "main-a" || specific.Spec.Volumes[1].ConfigMap.Name != "aux-a" {
				t.Fatal("member bindings were not expanded on creation")
			}
			if pods["demo-0"].Spec.Volumes[0].ConfigMap.Name != "main" {
				t.Fatal("default member binding changed")
			}
			desired, err := instancetemplate.BuildInstanceTemplateExtMap(its, tree)
			if err != nil {
				t.Fatal(err)
			}
			hashes, err := workloadctrl.ConfigsFromPod(specific)
			if err != nil {
				t.Fatal(err)
			}
			if len(hashes) != 2 || *hashes[0].ConfigHash != "aux-old" || *hashes[1].ConfigHash != "main-old" {
				t.Fatalf("wrong initial hashes: %#v", hashes)
			}
			if getPodRevision(specific) == getPodRevision(pods["demo-0"]) {
				t.Fatal("different mounted source was omitted from initial revision")
			}
			for name, pod := range pods {
				policy, _, _, err := getPodUpdatePolicy(its, pod, desired[name])
				if err != nil || policy != noOpsPolicy {
					t.Fatalf("fresh member %s needs update: %v %v", name, policy, err)
				}
			}
			mutateDirectTemplate(t, its, tree, func(tpl *workloads.InstanceTemplate) { tpl.Configs[0].ConfigHash = ptr.To("main-new") })
			oldRevision := getPodRevision(specific)
			its.Generation++
			runDirectReconciler(t, NewRevisionUpdateReconciler(), tree)
			if its.FindInstanceStatus(member).UpToDate {
				t.Fatal("member hash change did not invalidate convergence")
			}
			if !its.FindInstanceStatus("demo-0").UpToDate {
				t.Fatal("override invalidated the default member")
			}
			revisions, err := GetRevisions(its.Status.UpdateRevisions)
			if err != nil {
				t.Fatal(err)
			}
			if revisions[member] != oldRevision {
				t.Fatal("same-mount dynamic hash changed the Pod revision")
			}
			desired, err = instancetemplate.BuildInstanceTemplateExtMap(its, tree)
			if err != nil {
				t.Fatal(err)
			}
			if err := workloadctrl.ConfigsToPod(desired[member].Configs, specific); err != nil {
				t.Fatal(err)
			}
			runDirectReconciler(t, NewStatusReconciler(), tree)
			if !its.FindInstanceStatus(member).UpToDate || !its.FindInstanceStatus("demo-0").UpToDate {
				t.Fatal("effective hashes did not converge per member")
			}
		})
	}
}

func TestConfigObservationWaitsForPresent(t *testing.T) {
	its, tree, _ := newLegacyInstanceStatusFixture(t, []workloads.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("A")}})
	// The replacement is in the tree, but the last parent status still
	// describes the terminating Pod. Only a full status pass can publish Present.
	status := its.FindInstanceStatus("demo-0")
	status.CurrentState = workloads.InstanceCurrentStateTerminating
	status.UpToDate = false
	status.Configs = nil
	its.Generation++
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if _, err := NewRevisionUpdateReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if got := its.FindInstanceStatus("demo-0"); got.CurrentState != workloads.InstanceCurrentStateTerminating || len(got.Configs) != 0 {
		t.Fatalf("replacement hashes exposed on terminating status: %+v", got)
	}
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if got := its.FindInstanceStatus("demo-0"); got.CurrentState != workloads.InstanceCurrentStatePresent || len(got.Configs) != 1 {
		t.Fatalf("missing replacement observation: %+v", got)
	}
}

func TestConfigObservationBeforeRevisionUpdate(t *testing.T) {
	its, tree, pods := newLegacyInstanceStatusFixture(t, []workloads.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("A")}})
	// The runtime withdrew its applied hash before the parent observed the change.
	delete(pods["demo-0"].Annotations, constant.CMInsConfigurationHashLabelKey)
	its.Generation++
	its.Spec.Configs[0].ConfigHash = ptr.To("B")
	before := its.Status.DeepCopy()
	before.InstanceStatus[0].Configs = nil
	if _, err := NewStatusReconciler().Reconcile(tree); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before, &its.Status) {
		t.Fatalf("expected only the withdrawn hash to change before revision publication: %+v", its.Status)
	}
}
