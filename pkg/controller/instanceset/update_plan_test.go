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
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	apps "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
)

var _ = Describe("update plan test.", func() {
	BeforeEach(func() {
		its = builder.NewInstanceSetBuilder(namespace, name).SetRoles(roles).GetObject()
		its.Status.UpdateRevision = newRevisionStr
	})

	Context("plan build&Execute", func() {
		var pod0, pod1, pod2, pod3, pod4, pod5, pod6 *corev1.Pod

		resetPods := func() {
			pod0 = builder.NewPodBuilder(namespace, getPodName(name, 0)).
				AddLabels(RoleLabelKey, "follower").
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()

			pod1 = builder.NewPodBuilder(namespace, getPodName(name, 1)).
				AddLabels(RoleLabelKey, "logger").
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()

			pod2 = builder.NewPodBuilder(namespace, getPodName(name, 2)).
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()

			pod3 = builder.NewPodBuilder(namespace, getPodName(name, 3)).
				AddLabels(RoleLabelKey, "learner").
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()

			pod4 = builder.NewPodBuilder(namespace, getPodName(name, 4)).
				AddLabels(RoleLabelKey, "candidate").
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()

			pod5 = builder.NewPodBuilder(namespace, getPodName(name, 5)).
				AddLabels(RoleLabelKey, "leader").
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()

			pod6 = builder.NewPodBuilder(namespace, getPodName(name, 6)).
				AddLabels(RoleLabelKey, "learner").
				AddLabels(apps.StatefulSetRevisionLabel, oldRevisionStr).
				GetObject()
		}

		buildPodList := func() []corev1.Pod {
			return []corev1.Pod{*pod0, *pod1, *pod2, *pod3, *pod4, *pod5, *pod6}
		}

		toPodList := func(pods []*corev1.Pod) []corev1.Pod {
			var list []corev1.Pod
			for _, pod := range pods {
				list = append(list, *pod)
			}
			return list
		}

		equalPodList := func(podList1, podList2 []corev1.Pod) bool {
			set1 := sets.New[string]()
			set2 := sets.New[string]()
			for _, pod := range podList1 {
				set1.Insert(pod.Name)
			}
			for _, pod := range podList2 {
				set2.Insert(pod.Name)
			}
			return set1.Equal(set2)
		}

		checkPlan := func(expectedPlan [][]*corev1.Pod, roleful bool) {
			for i, expectedPods := range expectedPlan {
				if i > 0 {
					makePodUpdateReady(newRevisionStr, roleful, expectedPlan[i-1]...)
				}
				pods := buildPodList()
				plan := newUpdatePlan(*its, pods)
				podUpdateList, err := plan.Execute()
				Expect(err).Should(BeNil())
				podList := toPodList(podUpdateList)
				expectedPodList := toPodList(expectedPods)
				Expect(equalPodList(podList, expectedPodList)).Should(BeTrue())
			}
		}

		BeforeEach(func() {
			resetPods()
		})

		It("should work well in a serial plan", func() {
			By("build a serial plan")
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.SerialUpdateStrategy)
			expectedPlan := [][]*corev1.Pod{
				{pod4},
				{pod2},
				{pod6},
				{pod3},
				{pod1},
				{pod0},
				{pod5},
			}
			checkPlan(expectedPlan, true)
		})

		It("should work well in a serial plan when pod has no role", func() {
			By("build a serial plan")
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.SerialUpdateStrategy)
			expectedPlan := [][]*corev1.Pod{
				{pod4},
				{pod2},
				{pod6},
				{pod3},
				{pod1},
				{pod0},
				{pod5},
			}
			checkPlan(expectedPlan, false)
		})

		It("should work well in a parallel plan", func() {
			By("build a parallel plan")
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.ParallelUpdateStrategy)
			expectedPlan := [][]*corev1.Pod{
				{pod0, pod1, pod2, pod3, pod4, pod5, pod6},
			}
			checkPlan(expectedPlan, true)
		})

		It("should work well in a best effort parallel", func() {
			By("build a best effort parallel plan")
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.BestEffortParallelUpdateStrategy)
			expectedPlan := [][]*corev1.Pod{
				{pod2, pod3, pod4, pod6, pod1},
				{pod0},
				{pod5},
			}
			checkPlan(expectedPlan, true)
		})

		It("should preserve best effort parallel layers with mixed-case roles", func() {
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.BestEffortParallelUpdateStrategy)
			its.Spec.Roles = []workloads.ReplicaRole{
				{Name: "Follower", ParticipatesInQuorum: true, UpdatePriority: 1},
				{Name: "Leader", ParticipatesInQuorum: true, UpdatePriority: 2},
			}
			for _, pod := range []*corev1.Pod{pod0, pod3, pod6} {
				pod.Labels[RoleLabelKey] = "Follower"
			}
			pod5.Labels[RoleLabelKey] = "Leader"

			expectedPlan := [][]*corev1.Pod{
				{pod4, pod2, pod1},
				{pod6},
				{pod3, pod0},
				{pod5},
			}
			checkPlan(expectedPlan, true)
		})

		It("splits priorities within best effort batches and preserves both follower halves", func() {
			its.Spec.Roles = []workloads.ReplicaRole{
				{Name: "Observer", UpdatePriority: 1},
				{Name: "Learner", UpdatePriority: 2},
				{Name: "Logger", ParticipatesInQuorum: true, UpdatePriority: 3},
				{Name: "Follower", ParticipatesInQuorum: true, UpdatePriority: 4},
				{Name: "Voter", ParticipatesInQuorum: true, UpdatePriority: 4},
				{Name: "Leader", ParticipatesInQuorum: true, UpdatePriority: 5},
			}
			pod2.Labels[RoleLabelKey] = "observer"
			pod4.Labels[RoleLabelKey] = "voter"
			pod6.Labels[RoleLabelKey] = "follower"
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.OrderedParallelUpdateStrategy)
			checkPlan([][]*corev1.Pod{
				{pod2}, {pod3}, {pod1}, {pod6}, {pod4, pod0}, {pod5}, {},
			}, true)
		})

		It("should work well with role-less and heterogeneous pods", func() {
			By("build a serial plan with role-less and heterogeneous pods")
			its.Spec.MemberUpdateStrategy = ptr.To(workloads.SerialUpdateStrategy)
			its.Spec.Roles = nil
			for _, pod := range []*corev1.Pod{pod0, pod1, pod2, pod3, pod4, pod5, pod6} {
				labels := pod.Labels
				if len(labels) == 0 {
					continue
				}
				delete(labels, RoleLabelKey)
				pod.Labels = labels
			}
			expectedPlan := [][]*corev1.Pod{
				{pod6},
				{pod5},
				{pod4},
				{pod3},
				{pod2},
				{pod1},
				{pod0},
			}
			checkPlan(expectedPlan, false)
		})
	})
})
