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

package k8score

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	"github.com/apecloud/kubeblocks/pkg/controller/instanceset"
	"github.com/apecloud/kubeblocks/pkg/generics"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
)

var _ = Describe("Event Controller", func() {
	cleanEnv := func() {
		By("clean resources")

		testapps.ClearClusterResources(&testCtx)

		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}
		testapps.ClearResources(&testCtx, generics.EventSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.PodSignature, inNS, ml)
	}

	var eventSeq int

	createRoleChangedEvent := func(podName, role string, podUid types.UID) *corev1.Event {
		eventSeq++
		message, err := json.Marshal(proto.ProbeEvent{
			Probe:  "roleProbe",
			Code:   0,
			Output: []byte(role),
		})
		Expect(err).ShouldNot(HaveOccurred())
		objectRef := corev1.ObjectReference{
			APIVersion: "v1",
			Kind:       "Pod",
			Namespace:  testCtx.DefaultNamespace,
			Name:       podName,
			UID:        podUid,
			FieldPath:  proto.ProbeEventFieldPath,
		}
		eventName := fmt.Sprintf("%s.%d", podName, eventSeq)
		return builder.NewEventBuilder(testCtx.DefaultNamespace, eventName).
			SetInvolvedObject(objectRef).
			SetMessage(string(message)).
			SetReason("roleProbe").
			SetType(corev1.EventTypeNormal).
			SetEventTime(metav1.NewMicroTime(metav1.Now().Time)).
			SetReportingController(proto.ProbeEventReportingController).
			SetReportingInstance(podName).
			SetAction("mock-create-event-action").
			GetObject()
	}

	BeforeEach(cleanEnv)

	AfterEach(cleanEnv)

	Context("When receiving role probe event", func() {
		It("should leave role probe events for the workloads role event reconciler", func() {
			sndEvent := createRoleChangedEvent("pod-0", "leader", types.UID("pod-uid"))
			Expect(testCtx.CreateObj(ctx, sndEvent)).Should(Succeed())

			Consistently(func(g Gomega) {
				event := &corev1.Event{}
				g.Expect(k8sClient.Get(ctx, types.NamespacedName{
					Namespace: sndEvent.Namespace,
					Name:      sndEvent.Name,
				}, event)).Should(Succeed())
				g.Expect(event.Annotations).ShouldNot(HaveKey(eventHandledAnnotationKey))
			}).Should(Succeed())
		})
	})
})

func TestRoleProbeSwitchover(t *testing.T) {
	for _, tc := range []struct {
		name              string
		demotionConflict  bool
		promotionConflict bool
		cleanupConflict   bool
		demoteBeforeRetry bool
		sameTime          bool
		tiedPrimary       bool
		pendingOldPrimary bool
		staleHolderList   bool
		observeOldFirst   bool
	}{
		{name: "promotion processed first"},
		{name: "equal report times", sameTime: true},
		{name: "promotion commits during demotion update", demotionConflict: true},
		{name: "promotion conflict preserves old holder", promotionConflict: true},
		{name: "restart resumes conflicted cleanup", cleanupConflict: true},
		{name: "cleanup replay stops after claimant demotes", cleanupConflict: true, demoteBeforeRetry: true},
		{name: "equal primary claims wait for demotion", tiedPrimary: true},
		{name: "old primary report still queued", pendingOldPrimary: true},
		{name: "overlapping claims converge when cached observations catch up", pendingOldPrimary: true, staleHolderList: true},
		{name: "newer claim converges when the older claim was observed and acknowledged first", staleHolderList: true, observeOldFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			if err := workloads.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			its := &workloads.InstanceSet{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "demo", UID: "demo"},
				Spec: workloads.InstanceSetSpec{Roles: []workloads.ReplicaRole{
					{Name: "primary", IsExclusive: true},
					{Name: "secondary"},
				}},
			}
			pod := func(name string) *corev1.Pod {
				return &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
					Namespace: its.Namespace,
					Name:      name,
					UID:       types.UID(name),
					OwnerReferences: []metav1.OwnerReference{
						*metav1.NewControllerRef(its, workloads.GroupVersion.WithKind(workloads.InstanceSetKind)),
					},
					Labels: map[string]string{
						constant.AppManagedByLabelKey:          constant.AppName,
						instanceset.WorkloadsManagedByLabelKey: workloads.InstanceSetKind,
						instanceset.WorkloadsInstanceLabelKey:  its.Name,
					},
				}}
			}
			oldPrimary, newPrimary := pod("demo-0"), pod("demo-1")
			start := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
			initialSecondaryTime := start
			demotionTime := start.Add(2 * time.Second)
			promotionTime := start.Add(3 * time.Second)
			if tc.sameTime {
				promotionTime = demotionTime
			}
			if tc.tiedPrimary {
				initialSecondaryTime = start.Add(-time.Second)
				promotionTime = start
			}
			event := func(name string, pod *corev1.Pod, role string, reportTime time.Time) *corev1.Event {
				payload, err := json.Marshal(proto.ProbeEvent{Probe: "roleProbe", Output: []byte(role)})
				if err != nil {
					t.Fatal(err)
				}
				return &corev1.Event{
					ObjectMeta: metav1.ObjectMeta{Namespace: pod.Namespace, Name: name},
					InvolvedObject: corev1.ObjectReference{
						APIVersion: "v1",
						Kind:       "Pod",
						Namespace:  pod.Namespace,
						Name:       pod.Name,
						UID:        pod.UID,
						FieldPath:  proto.ProbeEventFieldPath,
					},
					ReportingController: proto.ProbeEventReportingController,
					Reason:              "roleProbe",
					Message:             string(payload),
					EventTime:           metav1.NewMicroTime(reportTime),
					Count:               1,
				}
			}
			initialPrimary := event("initial-primary", oldPrimary, "primary", start)
			initialSecondary := event("initial-secondary", newPrimary, "secondary", initialSecondaryTime)
			demotion := event("demotion", oldPrimary, "secondary", demotionTime)
			promotion := event("promotion", newPrimary, "primary", promotionTime)

			request := func(obj client.Object) ctrl.Request {
				return ctrl.Request{NamespacedName: client.ObjectKeyFromObject(obj)}
			}
			reconciler := &EventReconciler{WorkloadsEnabled: true}
			reconcile := func(ev *corev1.Event) {
				t.Helper()
				for attempt := 0; attempt < 2; attempt++ {
					result, err := reconciler.Reconcile(ctx, request(ev))
					if err != nil {
						t.Fatalf("reconcile %s: %v", ev.Name, err)
					}
					if !result.Requeue && result.RequeueAfter == 0 {
						return
					}
				}
				t.Fatalf("%s did not settle after its role was observed", ev.Name)
			}
			promoteOnUpdate := false
			conflictOnPromotion := false
			conflictOnCleanup := false
			apiClient := fake.NewClientBuilder().WithScheme(scheme).
				WithObjects(its, oldPrimary, newPrimary, initialPrimary, initialSecondary, demotion, promotion).
				WithInterceptorFuncs(interceptor.Funcs{Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if p, ok := obj.(*corev1.Pod); ok {
						if p.Name == oldPrimary.Name && promoteOnUpdate {
							promoteOnUpdate = false
							reconcile(promotion)
						}
						if p.Name == newPrimary.Name && conflictOnPromotion ||
							p.Name == oldPrimary.Name && conflictOnCleanup {
							conflictOnPromotion = false
							conflictOnCleanup = false
							var current corev1.Pod
							if err := c.Get(ctx, client.ObjectKeyFromObject(p), &current); err != nil {
								t.Fatal(err)
							}
							current.Annotations["test.kubeblocks.io/concurrent-update"] = "true"
							if err := c.Update(ctx, &current); err != nil {
								t.Fatal(err)
							}
						}
					}
					return c.Update(ctx, obj, opts...)
				}}).Build()
			reconciler.Client = apiClient
			assertRole := func(pod *corev1.Pod, want string) {
				t.Helper()
				var stored corev1.Pod
				if err := apiClient.Get(ctx, client.ObjectKeyFromObject(pod), &stored); err != nil {
					t.Fatal(err)
				}
				if got := stored.Labels[constant.RoleLabelKey]; got != want {
					t.Fatalf("pod %s: role = %q, want %q", stored.Name, got, want)
				}
			}
			assertPending := func(ev *corev1.Event) {
				t.Helper()
				var stored corev1.Event
				if err := reconciler.Get(ctx, client.ObjectKeyFromObject(ev), &stored); err != nil {
					t.Fatal(err)
				}
				if reconciler.isEventHandled(&stored) {
					t.Fatalf("%s marked handled while waiting to retry", ev.Name)
				}
			}
			reconcile(initialSecondary)
			if tc.staleHolderList {
				// The cache still exposes the Pod observations from before either promotion.
				stalePods := make(map[client.ObjectKey]*corev1.Pod, 2)
				for _, p := range []*corev1.Pod{oldPrimary, newPrimary} {
					key := client.ObjectKeyFromObject(p)
					stored := &corev1.Pod{}
					if err := apiClient.Get(ctx, key, stored); err != nil {
						t.Fatal(err)
					}
					stalePods[key] = stored
				}
				reconciler.Client = interceptor.NewClient(apiClient, interceptor.Funcs{
					Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if p, ok := obj.(*corev1.Pod); ok {
							if stored := stalePods[key]; stored != nil {
								stored.DeepCopyInto(p)
								return nil
							}
						}
						return cli.Get(ctx, key, obj, opts...)
					},
					List: func(ctx context.Context, cli client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if err := cli.List(ctx, list, opts...); err != nil {
							return err
						}
						if pods, ok := list.(*corev1.PodList); ok {
							pods.Items = slices.DeleteFunc(pods.Items, func(p corev1.Pod) bool {
								return stalePods[client.ObjectKeyFromObject(&p)] != nil
							})
						}
						return nil
					},
				})
				for _, pending := range []*corev1.Event{promotion, initialPrimary} {
					result, err := reconciler.Reconcile(ctx, request(pending))
					if err != nil || !result.Requeue {
						t.Fatalf("%s: expected to wait for role observation, got %v, %v", pending.Name, result, err)
					}
					assertPending(pending)
				}
				assertRole(oldPrimary, "primary")
				assertRole(newPrimary, "primary")

				delete(stalePods, client.ObjectKeyFromObject(oldPrimary))
				if tc.observeOldFirst {
					reconcile(initialPrimary)
					assertPending(promotion)
					assertRole(oldPrimary, "primary")
					delete(stalePods, client.ObjectKeyFromObject(newPrimary))
					reconcile(promotion)
				} else {
					delete(stalePods, client.ObjectKeyFromObject(newPrimary))
					reconcile(initialPrimary)
					reconcile(promotion)
				}
				assertRole(oldPrimary, "")
				assertRole(newPrimary, "primary")
				return
			}
			if tc.pendingOldPrimary {
				reconcile(promotion)
				reconcile(initialPrimary)
				assertRole(newPrimary, "primary")
				assertRole(oldPrimary, "")
				return
			}
			reconcile(initialPrimary)
			assertRole(oldPrimary, "primary")
			assertRole(newPrimary, "secondary")
			if tc.tiedPrimary {
				res, err := reconciler.Reconcile(ctx, request(promotion))
				if err != nil || res.RequeueAfter <= 0 {
					t.Fatalf("tied promotion: expected delayed requeue, got %v, %v", res, err)
				}
				assertPending(promotion)
				assertRole(oldPrimary, "primary")
				assertRole(newPrimary, "secondary")
				reconcile(demotion)
				reconcile(promotion)
				assertRole(oldPrimary, "secondary")
				assertRole(newPrimary, "primary")
				return
			}
			// kbagent aggregates byte-identical output for the same Pod in one Event.
			var repeatedPrimary corev1.Event
			if err := reconciler.Get(ctx, client.ObjectKeyFromObject(initialPrimary), &repeatedPrimary); err != nil {
				t.Fatal(err)
			}
			repeatedPrimary.Count++
			repeatedPrimary.EventTime = metav1.NewMicroTime(start.Add(time.Second))
			if err := reconciler.Update(ctx, &repeatedPrimary); err != nil {
				t.Fatal(err)
			}
			switch {
			case tc.demotionConflict:
				promoteOnUpdate = true
				if _, err := reconciler.Reconcile(ctx, request(demotion)); !apierrors.IsConflict(err) {
					t.Fatalf("first demotion update: expected conflict, got %v", err)
				}
				assertPending(demotion)
			case tc.promotionConflict:
				conflictOnPromotion = true
				if _, err := reconciler.Reconcile(ctx, request(promotion)); !apierrors.IsConflict(err) {
					t.Fatalf("first promotion update: expected conflict, got %v", err)
				}
				assertPending(promotion)
				assertRole(oldPrimary, "primary")
				assertRole(newPrimary, "secondary")
				reconciler = &EventReconciler{Client: apiClient, WorkloadsEnabled: true}
				reconcile(promotion)
			case tc.cleanupConflict:
				res, err := reconciler.Reconcile(ctx, request(promotion))
				if err != nil || !res.Requeue {
					t.Fatalf("first promotion update: expected to wait for role observation, got %v, %v", res, err)
				}
				assertPending(promotion)
				conflictOnCleanup = true
				if _, err := reconciler.Reconcile(ctx, request(promotion)); !apierrors.IsConflict(err) {
					t.Fatalf("first cleanup update: expected conflict, got %v", err)
				}
				assertPending(promotion)
				assertRole(oldPrimary, "primary")
				assertRole(newPrimary, "primary")
				reconciler = &EventReconciler{Client: apiClient, WorkloadsEnabled: true}
				if tc.demoteBeforeRetry {
					var laterSecondary corev1.Event
					if err := apiClient.Get(ctx, client.ObjectKeyFromObject(initialSecondary), &laterSecondary); err != nil {
						t.Fatal(err)
					}
					laterSecondary.Count++
					laterSecondary.EventTime = metav1.NewMicroTime(promotionTime.Add(time.Second))
					if err := apiClient.Update(ctx, &laterSecondary); err != nil {
						t.Fatal(err)
					}
					reconcile(&laterSecondary)
					reconcile(promotion)
					assertRole(oldPrimary, "primary")
					assertRole(newPrimary, "secondary")
					return
				}
				reconcile(promotion)
			default:
				reconcile(promotion)
			}
			assertRole(newPrimary, "primary")
			reconcile(&repeatedPrimary)
			assertRole(oldPrimary, "")
			assertRole(newPrimary, "primary")

			reconcile(demotion)
			assertRole(oldPrimary, "secondary")
			assertRole(newPrimary, "primary")
		})
	}
}
