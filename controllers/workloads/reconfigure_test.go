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

package workloads

import (
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/golang/mock/gomock"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/kbagent"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

func reloadAgentContainer() corev1.Container {
	return corev1.Container{Name: kbagent.ContainerName, Image: "agent:v1",
		Ports: []corev1.ContainerPort{{Name: kbagent.DefaultHTTPPortName, ContainerPort: 3501}}}
}

func TestReconfigureAppliedHash(t *testing.T) {
	for _, child := range []bool{false, true} {
		for _, policy := range []kbappsv1.PodUpdatePolicyType{kbappsv1.PreferInPlacePodUpdatePolicyType, kbappsv1.ReCreatePodUpdatePolicyType} {
			t.Run(fmt.Sprintf("InstanceAPI=%t/%s", child, policy), func(t *testing.T) {
				checkReconfigureAppliedHash(t, child, policy, false)
			})
		}
		t.Run(fmt.Sprintf("InstanceAPI=%t/reloadBeforeRestart", child), func(t *testing.T) {
			checkReconfigureAppliedHash(t, child, kbappsv1.PreferInPlacePodUpdatePolicyType, true)
		})
	}
}

func setReloadTarget(t *testing.T, cli client.Client, hash string) {
	t.Helper()
	mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
		set.Spec.Configs[0].ConfigHash = ptr.To(hash)
		set.Spec.Configs[0].ReconfigureArgs = [][]string{{"time_zone", hash}, {"sql_mode", hash}}
	})
}

func assertReloadHashWithdrawn(t *testing.T, cli client.Client, name string) {
	t.Helper()
	pod := &corev1.Pod{}
	if err := cli.Get(t.Context(), client.ObjectKey{Namespace: "default", Name: name}, pod); err != nil {
		t.Fatal(err)
	}
	var hashes map[string]string
	if err := json.Unmarshal([]byte(pod.Annotations[constant.CMInsConfigurationHashLabelKey]), &hashes); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(hashes, map[string]string{"other": "unchanged"}) {
		t.Fatalf("unexpected stored hashes on %s before Exec: %v", name, hashes)
	}
}

func assertReloadFailure(t *testing.T, configs []workloads.InstanceConfigStatus, want workloads.ReconfigureStatus) {
	t.Helper()
	if len(configs) != 2 || configs[0].Name != "main" || configs[0].ConfigHash != nil {
		t.Fatalf("unexpected configuration observations: %+v", configs)
	}
	if got := configs[0].Reconfigure; got == nil || *got != want {
		t.Fatalf("got reconfigure status %+v, want %+v", got, want)
	}
}

func checkReconfigureAppliedHash(t *testing.T, child bool, policy kbappsv1.PodUpdatePolicyType, restart bool) {
	t.Helper()
	cli, reconcile := newReloadFixture(t, child, 1, true)
	mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
		set.Spec.PodUpdatePolicy = policy
		set.Spec.Configs[0].Restart = ptr.To(restart)
	})
	mock := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(mock, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	var calls []string
	var response proto.ActionResponse
	var transportErr error
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(ctx context.Context, req proto.ActionRequest) (proto.ActionResponse, error) {
		assertReloadHashWithdrawn(t, cli, "demo-0")
		if len(req.Arguments) != 2 || len(req.Arguments[0]) != 2 {
			t.Fatalf("unexpected arguments %v", req.Arguments)
		}
		calls = append(calls, req.Arguments[0][1])
		return response, transportErr
	}).AnyTimes()

	reconcile(4)
	markSetStopPodsReady(t, cli)
	reconcile(4)
	if len(calls) != 0 {
		t.Fatalf("startup reloads %v", calls)
	}
	response = proto.ActionResponse{Error: proto.Error2Type(proto.ErrFailed), Message: "sql_mode: rejected", Output: []byte("private output")}
	setReloadTarget(t, cli, "B")
	reconcile(6)
	status := readSetStop(t, cli).FindInstanceStatus("demo-0")
	if status == nil || !status.Ready || status.UpToDate {
		t.Fatalf("failure not published, calls=%v status=%+v", calls, status)
	}
	if len(calls) < 2 {
		t.Fatalf("expected a retry after failure, calls=%v", calls)
	}
	checkFailure := func(result workloads.ReconfigureResult, reason, message string) {
		t.Helper()
		want := workloads.ReconfigureStatus{ConfigHash: "B", Result: result, Reason: reason, Message: message}
		assertReloadFailure(t, readSetStop(t, cli).FindInstanceStatus("demo-0").Configs, want)
		if child {
			assertReloadFailure(t, listSetStopChildren(t, cli)[0].Status.Configs, want)
		}
	}
	checkFailure(workloads.ReconfigureFailed, "ActionFailed", response.Message)
	response = proto.ActionResponse{Error: proto.Error2Type(proto.ErrTimedOut), Message: "sql_mode: deadline exceeded"}
	reconcile(3)
	checkFailure(workloads.ReconfigureUnknown, "ActionTimedOut", response.Message)
	response.Message = ""
	reconcile(3)
	checkFailure(workloads.ReconfigureUnknown, "ActionTimedOut", "The reconfigure action timed out.")
	response.Message = "discarded response"
	transportErr = fmt.Errorf("private connection details")
	reconcile(3)
	checkFailure(workloads.ReconfigureUnknown, "ActionResultUnknown", "Could not confirm the reconfigure action result.")
	transportErr = nil
	for _, kind := range []error{proto.ErrInternalError, proto.ErrBadRequest, proto.ErrBusy, proto.ErrInProgress, proto.ErrResultNotFound} {
		response = proto.ActionResponse{Error: proto.Error2Type(kind), Message: "private agent details"}
		reconcile(3)
		checkFailure(workloads.ReconfigureUnknown, "ActionResultUnknown", "Could not confirm the reconfigure action result.")
	}
	response = proto.ActionResponse{Error: proto.Error2Type(proto.ErrUnknown), Message: "time_zone: connection failed"}
	reconcile(3)
	checkFailure(workloads.ReconfigureUnknown, "ActionResultUnknown", response.Message)
	setReloadTarget(t, cli, "A")
	response = proto.ActionResponse{Error: proto.Error2Type(proto.ErrPreconditionFailed), Message: "private file path"}
	reconcile(1)
	status = readSetStop(t, cli).FindInstanceStatus("demo-0")
	for _, config := range status.Configs {
		if config.Name == "main" {
			t.Fatalf("published stale result after target changed: %+v", config)
		}
	}
	reconcile(3)
	for _, config := range readSetStop(t, cli).FindInstanceStatus("demo-0").Configs {
		if config.Name == "main" {
			t.Fatalf("precondition wait published a result: %+v", config)
		}
	}
	beforeSuccess := len(calls)
	response = proto.ActionResponse{}
	reconcile(1)
	if deleted := len(listSetStopPods(t, cli)) == 0; deleted != (restart || policy == kbappsv1.ReCreatePodUpdatePolicyType) {
		t.Fatalf("Pod deletion after reload = %t for policy %s", deleted, policy)
	}
	reconcile(3)
	markSetStopPodsReady(t, cli)
	reconcile(4)
	status = readSetStop(t, cli).FindInstanceStatus("demo-0")
	if !status.UpToDate || len(status.Configs) != 2 || ptr.Deref(status.Configs[0].ConfigHash, "") != "A" || status.Configs[0].Reconfigure != nil || len(calls) != beforeSuccess+1 || calls[beforeSuccess] != "A" {
		t.Fatalf("returning to A did not converge, calls=%v status=%+v", calls, status)
	}
}

func TestReloadSelectedPod(t *testing.T) {
	for _, child := range []bool{false, true} {
		for _, selector := range []kbappsv1.TargetPodSelector{kbappsv1.RoleSelector, kbappsv1.OrdinalSelector} {
			t.Run(fmt.Sprintf("InstanceAPI=%t/%s", child, selector), func(t *testing.T) {
				checkSelectedReload(t, child, selector, "")
			})
		}
		for _, transition := range []string{"election", "switchover", "reelection"} {
			t.Run(fmt.Sprintf("InstanceAPI=%t/%s", child, transition), func(t *testing.T) {
				checkSelectedReload(t, child, kbappsv1.RoleSelector, transition)
			})
		}
	}
}

func TestReloadAmbiguousOrdinal(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("InstanceAPI=%t", child), func(t *testing.T) {
			cli, reconcile := newReloadFixture(t, child, 2, true)
			mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
				set.Spec.Instances = []workloads.InstanceTemplate{{Name: "a", Replicas: ptr.To[int32](1)}}
			})
			reconcile(4)
			markSetStopPodsReady(t, cli)
			reconcile(5)
			mock := kbacli.NewMockClient(gomock.NewController(t))
			kbacli.SetMockClient(mock, nil)
			t.Cleanup(kbacli.UnsetMockClient)
			mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
				cfg := &set.Spec.Configs[0]
				cfg.ConfigHash = ptr.To("B")
				cfg.Reconfigure.TargetPodSelector = kbappsv1.OrdinalSelector
				cfg.Reconfigure.MatchingKey = "0"
			})
			var err error
			if child {
				_, err = reconcileSetStopParent(cli)
			} else {
				r := &InstanceSetReconciler{Client: cli, Scheme: cli.Scheme(), Recorder: record.NewFakeRecorder(1000)}
				_, err = r.Reconcile(t.Context(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(readSetStop(t, cli))})
			}
			if err == nil || !strings.Contains(err.Error(), "ambiguous ordinal") {
				t.Fatalf("expected selector error for demo-0 and demo-a-0, got %v", err)
			}
			for _, inst := range listSetStopChildren(t, cli) {
				if ptr.Deref(inst.Spec.Configs[0].ConfigHash, "") != "A" {
					t.Fatalf("handed off ambiguous target to %s", inst.Name)
				}
			}
		})
	}
}

func setReloadPrimary(t *testing.T, cli client.Client, name string) {
	t.Helper()
	for _, pod := range listSetStopPods(t, cli) {
		pod.Labels[constant.RoleLabelKey] = "secondary"
		if pod.Name == name {
			pod.Labels[constant.RoleLabelKey] = "primary"
		}
		if err := cli.Update(t.Context(), &pod); err != nil {
			t.Fatal(err)
		}
	}
}

func waitForSecondaryDelivery(t *testing.T, cli client.Client, reconcile func(int), peer string, electionGap bool) {
	t.Helper()
	for range 16 {
		reconcile(1)
		if status := readSetStop(t, cli).FindInstanceStatus(peer); len(status.Configs) == 2 && ptr.Deref(status.Configs[0].ConfigHash, "") == "B" {
			break
		}
	}
	status := readSetStop(t, cli).FindInstanceStatus(peer)
	if !status.UpToDate || len(status.Configs) != 2 || ptr.Deref(status.Configs[0].ConfigHash, "") != "B" {
		t.Fatalf("expected delivery on secondary: %+v", status)
	}
	if electionGap {
		setReloadPrimary(t, cli, "")
		for range 4 {
			reconcile(1)
			observed := readSetStop(t, cli)
			applied := 0
			for _, inst := range observed.Status.InstanceStatus {
				for _, cfg := range inst.Configs {
					if cfg.Name == "main" && ptr.Deref(cfg.ConfigHash, "") == "B" {
						applied++
					}
				}
			}
			if applied == 2 || observed.Status.UpdatedReplicas == 2 {
				t.Fatalf("unexpected progress during election: %+v", observed.Status.InstanceStatus)
			}
		}
	}
}

func checkSelectedReload(t *testing.T, child bool, selector kbappsv1.TargetPodSelector, transition string) {
	t.Helper()
	cli, reconcile := newReloadFixture(t, child, 2, true)
	if transition != "" {
		mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
			set.Spec.Roles = []workloads.ReplicaRole{{Name: "primary", UpdatePriority: 2}, {Name: "secondary", UpdatePriority: 1}}
			set.Spec.MemberUpdateStrategy = ptr.To(workloads.SerialUpdateStrategy)
		})
	}
	reconcile(4)
	markSetStopPodsReady(t, cli)
	target, peer := "demo-0", "demo-1"
	if transition == "election" {
		setReloadPrimary(t, cli, "")
	} else {
		setReloadPrimary(t, cli, target)
	}
	reconcile(5)

	mock := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(mock, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	args := [][]string{{"time_zone"}, {"sql_mode", ""}}
	calls := 0
	response := proto.ActionResponse{Error: proto.Error2Type(proto.ErrFailed), Message: "time_zone: cannot remove the override"}
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req proto.ActionRequest) (proto.ActionResponse, error) {
		if !reflect.DeepEqual(req.Arguments, args) {
			t.Fatalf("got arguments %#v, want %#v", req.Arguments, args)
		}
		assertReloadHashWithdrawn(t, cli, target)
		calls++
		return response, nil
	}).AnyTimes()
	mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
		cfg := &set.Spec.Configs[0]
		cfg.ConfigHash = ptr.To("B")
		cfg.ReconfigureArgs = args
		cfg.ReconfigureActionName = "reconfigure-cmpd-main"
		cfg.Reconfigure.TargetPodSelector = ""
		cfg.Reconfigure.Exec.TargetPodSelector = kbappsv1.RoleSelector
		cfg.Reconfigure.Exec.MatchingKey = "primary"
		if selector == kbappsv1.OrdinalSelector {
			cfg.Reconfigure.TargetPodSelector = selector
			cfg.Reconfigure.MatchingKey = "0"
			cfg.Reconfigure.Exec.MatchingKey = "secondary"
		}
	})
	switch transition {
	case "election":
		reconcile(8)
		for _, status := range readSetStop(t, cli).Status.InstanceStatus {
			if calls != 0 || len(status.Configs) != 2 || status.Configs[0].Reconfigure != nil || ptr.Deref(status.Configs[0].ConfigHash, "") != "A" {
				t.Fatalf("updated without a primary, calls=%d status=%+v", calls, status)
			}
		}
		setReloadPrimary(t, cli, target)
	case "switchover", "reelection":
		waitForSecondaryDelivery(t, cli, reconcile, peer, transition == "reelection")
		if calls != 0 {
			t.Fatalf("expected switchover before any Exec, got %d calls", calls)
		}
		target, peer = peer, target
		setReloadPrimary(t, cli, target)
	}
	reconcile(12)
	set := readSetStop(t, cli)
	selected := set.FindInstanceStatus(target)
	other := set.FindInstanceStatus(peer)
	if calls < 2 {
		t.Fatalf("expected retries on selected Pod, calls=%d", calls)
	}
	assertReloadFailure(t, selected.Configs, workloads.ReconfigureStatus{
		ConfigHash: "B", Result: workloads.ReconfigureFailed, Reason: "ActionFailed", Message: response.Message,
	})
	if len(other.Configs) != 2 || other.Configs[0].Reconfigure != nil || ptr.Deref(other.Configs[0].ConfigHash, "") != "B" {
		t.Fatalf("unselected Pod should only receive the configuration: %+v", other)
	}
	before := calls
	response = proto.ActionResponse{}
	reconcile(8)
	set = readSetStop(t, cli)
	if calls != before+1 || set.Status.UpdatedReplicas != 2 || set.FindInstanceStatus(target).Configs[0].Reconfigure != nil {
		t.Fatalf("expected a single successful retry, calls=%d, status=%+v", calls-before, set.Status)
	}
}

func TestReloadActionMessage(t *testing.T) {
	for _, child := range []bool{false, true} {
		for _, tc := range []struct{ action, message, want string }{
			{"reconfigure-user-main", "reload refused", "reload refused"},
			{"backup", "private command output", "The reconfigure action failed."},
			{"reconfigure-custom", "private stderr", "The reconfigure action failed."},
			{"reconfigure-cmpd-other", "unrelated diagnostic", "The reconfigure action failed."},
		} {
			t.Run(fmt.Sprintf("InstanceAPI=%t/%s", child, tc.action), func(t *testing.T) {
				cli, reconcile := newReloadFixture(t, child, 1, true)
				reconcile(4)
				markSetStopPodsReady(t, cli)
				reconcile(4)
				mock := kbacli.NewMockClient(gomock.NewController(t))
				kbacli.SetMockClient(mock, nil)
				t.Cleanup(kbacli.UnsetMockClient)
				mock.EXPECT().Action(gomock.Any(), gomock.Any()).Return(proto.ActionResponse{
					Error: proto.Error2Type(proto.ErrFailed), Message: tc.message,
				}, nil).AnyTimes()
				mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
					set.Spec.Configs[0].ConfigHash = ptr.To("B")
					set.Spec.Configs[0].ReconfigureActionName = tc.action
				})
				reconcile(6)
				want := workloads.ReconfigureStatus{ConfigHash: "B", Result: workloads.ReconfigureFailed, Reason: "ActionFailed", Message: tc.want}
				assertReloadFailure(t, readSetStop(t, cli).FindInstanceStatus("demo-0").Configs, want)
				if child {
					assertReloadFailure(t, listSetStopChildren(t, cli)[0].Status.Configs, want)
				}
			})
		}
	}
}

func TestTemplateReconfigureArguments(t *testing.T) {
	const action = "reconfigure-user-main"
	for _, child := range []bool{false, true} {
		for _, tc := range []struct {
			name string
			args [][]string
		}{
			{"remove", [][]string{{"expire_logs_days"}}},
			{"mixed", [][]string{{"time_zone", "+08:00"}, {"expire_logs_days"}, {"sql_mode", ""}}},
			{"noArguments", nil},
		} {
			t.Run(fmt.Sprintf("InstanceAPI=%t/%s", child, tc.name), func(t *testing.T) {
				cli, reconcile := newReloadFixture(t, child, 1, true)
				reconcile(4)
				markSetStopPodsReady(t, cli)
				reconcile(4)

				mock := kbacli.NewMockClient(gomock.NewController(t))
				kbacli.SetMockClient(mock, nil)
				t.Cleanup(kbacli.UnsetMockClient)
				outcomes := []error{proto.ErrFailed, proto.ErrTimedOut, nil}
				mock.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req proto.ActionRequest) (proto.ActionResponse, error) {
					if req.Action != lifecycle.UDFActionName(action) || !reflect.DeepEqual(req.Arguments, tc.args) {
						t.Fatalf("got action %q with arguments %#v, want template action with %#v", req.Action, req.Arguments, tc.args)
					}
					err := outcomes[0]
					outcomes = outcomes[1:]
					return proto.ActionResponse{Error: proto.Error2Type(err)}, nil
				}).Times(len(outcomes))
				mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
					cfg := &set.Spec.Configs[0]
					cfg.ConfigHash = ptr.To("B")
					cfg.ReconfigureActionName = action
					cfg.ReconfigureArgs = tc.args
				})
				reconcile(8)
				status := readSetStop(t, cli).FindInstanceStatus("demo-0")
				if status == nil || !status.UpToDate || len(status.Configs) != 2 || ptr.Deref(status.Configs[0].ConfigHash, "") != "B" || status.Configs[0].Reconfigure != nil {
					t.Fatalf("template reload did not converge after retry: %+v", status)
				}
			})
		}
	}
}

func TestReloadTargetChangeBeforeParentObservesFailure(t *testing.T) {
	for _, lost := range []bool{false, true} {
		t.Run(fmt.Sprintf("lostFailureStatus=%t", lost), func(t *testing.T) {
			checkTargetChangeBeforeParentObservation(t, lost)
		})
	}
}

func checkTargetChangeBeforeParentObservation(t *testing.T, lost bool) {
	t.Helper()
	cli, reconcile := newReloadFixture(t, true, 1, true)
	reconcile(4)
	markSetStopPodsReady(t, cli)
	reconcile(4)

	mock := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(mock, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).Return(proto.ActionResponse{Error: proto.Error2Type(proto.ErrFailed)}, nil).Times(1)
	setReloadTarget(t, cli, "B")
	if _, err := reconcileSetStopParent(cli); err != nil {
		t.Fatal(err)
	}
	// Let the Instance invalidate A and fail B without a parent status pass.
	inst := listSetStopChildren(t, cli)[0]
	child := &InstanceReconciler{Client: cli, Scheme: cli.Scheme(), Recorder: record.NewFakeRecorder(1000)}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&inst)}
	if _, err := child.Reconcile(context.Background(), req); err != nil {
		t.Fatal(err)
	}
	observed := listSetStopChildren(t, cli)[0].Status.Configs
	if len(observed) != 1 || observed[0].Name != "other" {
		t.Fatalf("child still advertises invalidated A: %+v", observed)
	}
	if lost {
		faulty := &failStopStatusClient{Client: cli, remaining: 1}
		child.Client = faulty
		if _, err := child.Reconcile(context.Background(), req); err == nil || faulty.remaining != 0 {
			t.Fatalf("expected injected failure saving the action result, got %v", err)
		}
	} else {
		if _, err := child.Reconcile(context.Background(), req); err != nil {
			t.Fatal(err)
		}
		observed = listSetStopChildren(t, cli)[0].Status.Configs
		if len(observed) != 2 || observed[0].Reconfigure == nil || observed[0].Reconfigure.Result != workloads.ReconfigureFailed {
			t.Fatalf("child did not observe failed B: %+v", observed)
		}
	}

	setReloadTarget(t, cli, "A")
	if _, err := reconcileSetStopParent(cli); err != nil {
		t.Fatal(err)
	}
	set := readSetStop(t, cli)
	status := set.FindInstanceStatus(inst.Name)
	if set.Status.ObservedGeneration != set.Generation || status == nil || len(status.Configs) != 1 || status.Configs[0].Name != "other" {
		t.Fatalf("new target must expose neither old A nor failed B: %+v", status)
	}
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).Return(proto.ActionResponse{}, nil).Times(1)
	reconcile(5)
	status = readSetStop(t, cli).FindInstanceStatus(inst.Name)
	if !status.UpToDate || len(status.Configs) != 2 || ptr.Deref(status.Configs[0].ConfigHash, "") != "A" {
		t.Fatalf("A did not converge after the new action: %+v", status)
	}
}

func newReloadFixture(t *testing.T, child bool, replicas int32, agent bool) (client.Client, func(int)) {
	t.Helper()
	original := intctrlutil.SupportResizeSubResource
	intctrlutil.SupportResizeSubResource = func() (bool, error) { return false, nil }
	t.Cleanup(func() { intctrlutil.SupportResizeSubResource = original })
	its := setStopFixture()
	its.Spec.EnableInstanceAPI = ptr.To(child)
	its.Spec.Replicas = ptr.To(replicas)
	its.Spec.VolumeClaimTemplates = nil
	if agent {
		its.Spec.Template.Spec.Containers = append(its.Spec.Template.Spec.Containers, reloadAgentContainer())
	}
	its.Spec.Configs = []workloads.ConfigTemplate{
		{Name: "main", ConfigHash: ptr.To("A"), Reconfigure: &kbappsv1.Action{Exec: &kbappsv1.ExecAction{Command: []string{"reload"}}, TargetPodSelector: kbappsv1.AllReplicas}},
		{Name: "other", ConfigHash: ptr.To("unchanged")},
	}
	cli := newSetStopClient(t, its)
	reconcile := func(n int) {
		t.Helper()
		if child {
			reconcileSetStop(t, cli, n)
			return
		}
		for range n {
			r := &InstanceSetReconciler{Client: cli, Scheme: cli.Scheme(), Recorder: record.NewFakeRecorder(1000)}
			if _, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(its)}); err != nil {
				t.Fatal(err)
			}
		}
	}

	return cli, reconcile
}

func TestDirectReloadAllTargetsOnlyAdmittedPod(t *testing.T) {
	cli, reconcile := newReloadFixture(t, false, 2, true)
	reconcile(4)
	markSetStopPodsReady(t, cli)
	reconcile(4)
	mock := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(mock, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).Return(proto.ActionResponse{}, nil).Times(1)
	ret := proto.ActionResponse{Error: proto.Error2Type(proto.ErrFailed)}
	retries := 0
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(context.Context, proto.ActionRequest) (proto.ActionResponse, error) {
		retries++
		return ret, nil
	}).AnyTimes()
	mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
		set.Spec.Configs[0].ConfigHash = ptr.To("B")
	})
	reconcile(8)
	var applied, failed int
	for _, status := range readSetStop(t, cli).Status.InstanceStatus {
		for _, config := range status.Configs {
			if config.Name != "main" {
				continue
			}
			if ptr.Deref(config.ConfigHash, "") == "B" && config.Reconfigure == nil {
				applied++
			}
			if config.ConfigHash == nil && config.Reconfigure != nil && config.Reconfigure.Result == workloads.ReconfigureFailed {
				failed++
			}
		}
	}
	if applied != 1 || failed != 1 {
		t.Fatalf("applied %d, failed %d, want one each", applied, failed)
	}
	ret = proto.ActionResponse{}
	retries = 0
	reconcile(4)
	if retries != 1 {
		t.Fatalf("successful retry should only reload the remaining Pod once, got %d", retries)
	}
	for _, status := range readSetStop(t, cli).Status.InstanceStatus {
		if !status.UpToDate || len(status.Configs) != 2 || ptr.Deref(status.Configs[0].ConfigHash, "") != "B" || status.Configs[0].Reconfigure != nil {
			t.Fatalf("retry did not clear the error and publish B: %+v", status)
		}
	}
}

func TestReloadDoesNotBlockAgentUpgrade(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("InstanceAPI=%t", child), func(t *testing.T) {
			cli, reconcile := newReloadFixture(t, child, 1, false)
			reconcile(4)
			markSetStopPodsReady(t, cli)
			reconcile(4)
			mock := kbacli.NewMockClient(gomock.NewController(t))
			kbacli.SetMockClient(mock, nil)
			t.Cleanup(kbacli.UnsetMockClient)
			mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
				set.Spec.Configs[0].ConfigHash = ptr.To("B")
			})
			reconcile(5)
			status := readSetStop(t, cli).FindInstanceStatus("demo-0")
			if status == nil || status.UpToDate || len(status.Configs) != 1 || status.Configs[0].Name != "other" {
				t.Fatalf("reload without an agent reported completion: %+v", status)
			}
			mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
				set.Spec.Template.Spec.Containers = append(set.Spec.Template.Spec.Containers, reloadAgentContainer())
			})
			reconcile(6)
			pods := listSetStopPods(t, cli)
			if len(pods) != 1 || len(pods[0].Spec.Containers) != 2 {
				t.Fatalf("Pod not replaced to install agent")
			}
			markSetStopPodsReady(t, cli)
			reconcile(4)
			status = readSetStop(t, cli).FindInstanceStatus("demo-0")
			if status == nil || !status.UpToDate || len(status.Configs) != 2 || ptr.Deref(status.Configs[0].ConfigHash, "") != "B" {
				t.Fatalf("replacement did not apply configuration: %+v", status)
			}
		})
	}
}

func TestReloadRetryBeforeRestartClearsOnlySuccessfulAction(t *testing.T) {
	for _, child := range []bool{false, true} {
		t.Run(fmt.Sprintf("InstanceAPI=%t", child), func(t *testing.T) {
			cli, reconcile := newReloadFixture(t, child, 1, true)
			reconcile(4)
			markSetStopPodsReady(t, cli)
			reconcile(4)
			mock := kbacli.NewMockClient(gomock.NewController(t))
			kbacli.SetMockClient(mock, nil)
			t.Cleanup(kbacli.UnsetMockClient)
			failing := "main"
			mock.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req proto.ActionRequest) (proto.ActionResponse, error) {
				if req.Arguments[0][0] == failing {
					return proto.ActionResponse{Error: proto.Error2Type(proto.ErrFailed), Message: "rejected " + failing}, nil
				}
				return proto.ActionResponse{}, nil
			}).AnyTimes()
			mutateSetStop(t, cli, func(set *workloads.InstanceSet) {
				for i := range set.Spec.Configs {
					cfg := &set.Spec.Configs[i]
					cfg.Restart = ptr.To(true)
					cfg.ConfigHash = ptr.To("B")
					cfg.Reconfigure = set.Spec.Configs[0].Reconfigure.DeepCopy()
					cfg.ReconfigureArgs = [][]string{{cfg.Name}}
				}
			})
			for _, failing = range []string{"main", "other"} {
				reconcile(6)
				st := readSetStop(t, cli).FindInstanceStatus("demo-0")
				if st.UpToDate || len(st.Configs) != 1 || st.Configs[0].Name != failing || st.Configs[0].ConfigHash != nil ||
					st.Configs[0].Reconfigure == nil || st.Configs[0].Reconfigure.Message != "rejected "+failing {
					t.Fatalf("expected only the current failure on %s, got %+v", failing, st.Configs)
				}
			}
			failing = ""
			reconcile(1)
			if len(listSetStopPods(t, cli)) != 0 {
				t.Fatal("expected replacement after both actions succeeded")
			}
			reconcile(3)
			markSetStopPodsReady(t, cli)
			reconcile(4)
			st := readSetStop(t, cli).FindInstanceStatus("demo-0")
			if !st.UpToDate || len(st.Configs) != 2 {
				t.Fatalf("did not converge after restart: %+v", st)
			}
			for _, cfg := range st.Configs {
				if cfg.Reconfigure != nil || ptr.Deref(cfg.ConfigHash, "") != "B" {
					t.Fatalf("unexpected configuration after restart: %+v", cfg)
				}
			}
		})
	}
}
