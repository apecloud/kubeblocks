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
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloadsv1 "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
)

func TestReconfigureOptions(t *testing.T) {
	args := [][]string{{"maxmemory", "1gb"}, {"timeout", "30"}}
	for _, tc := range []struct {
		name             string
		selector, legacy kbappsv1.TargetPodSelector
		args             [][]string
		want             *lifecycle.Options
	}{
		{"default", "", "", nil, nil},
		{"arguments only", "", "", args, &lifecycle.Options{Arguments: args}},
		{"all", kbappsv1.AllReplicas, "", args, &lifecycle.Options{TargetPodName: "demo-0", Arguments: args}},
		{"legacy all", "", kbappsv1.AllReplicas, nil, &lifecycle.Options{TargetPodName: "demo-0"}},
		{"role takes precedence", kbappsv1.RoleSelector, kbappsv1.AllReplicas, args, &lifecycle.Options{TargetPodName: "demo-0", Arguments: args}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			action := &kbappsv1.Action{TargetPodSelector: tc.selector, Exec: &kbappsv1.ExecAction{TargetPodSelector: tc.legacy}}
			got := reconfigureOptions(workloadsv1.ConfigTemplate{Reconfigure: action, ReconfigureArgs: tc.args}, "demo-0")
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("options %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestUntrackedActionRetainsSelector(t *testing.T) {
	config := workloadsv1.ConfigTemplate{Reconfigure: &kbappsv1.Action{TargetPodSelector: kbappsv1.AllReplicas}}
	if got := reconfigureOptions(config, ""); got != nil {
		t.Fatalf("unexpected options for an action without per-Pod targeting: %+v", got)
	}
}

func TestInvalidateRoleDelivery(t *testing.T) {
	action := &kbappsv1.Action{TargetPodSelector: kbappsv1.RoleSelector, MatchingKey: "primary",
		Exec: &kbappsv1.ExecAction{TargetPodSelector: kbappsv1.AllReplicas}}
	configs := []workloadsv1.ConfigTemplate{
		{Name: "reload", ConfigHash: ptr.To("B"), Reconfigure: action},
		{Name: "restart", ConfigHash: ptr.To("B"), Reconfigure: action, Restart: ptr.To(true)},
	}
	for _, tc := range []struct {
		from, to string
		policy   workloadsv1.PodUpdatePolicyType
		want     bool
	}{
		{"", "primary", "", false},
		{"primary", "primary", "", false},
		{"primary", "secondary", "", false},
		{"secondary", "learner", "", false},
		{"secondary", "primary", kbappsv1.ReCreatePodUpdatePolicyType, false},
		{"secondary", "primary", "", true},
		{"secondary", "", "", true},
	} {
		pod := &corev1.Pod{}
		if err := ConfigsToPod(configs, pod); err != nil {
			t.Fatal(err)
		}
		changed, err := InvalidateRoleDelivery(pod, configs, tc.from, tc.to, tc.policy)
		if err != nil || changed != tc.want {
			t.Fatalf("transition %+v: changed=%t err=%v", tc, changed, err)
		}
		pending, err := ConfigsToUpdate(configs, pod)
		if err != nil || (tc.want && (len(pending) != 1 || pending[0].Name != "reload")) || (!tc.want && len(pending) != 0) {
			t.Fatalf("transition %+v: pending=%v err=%v", tc, pending, err)
		}
	}
}

func TestReloadWithoutAgent(t *testing.T) {
	pod := &corev1.Pod{}
	pending := []workloadsv1.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("B"), Reconfigure: &kbappsv1.Action{Exec: &kbappsv1.ExecAction{}}}}
	var observed []workloadsv1.InstanceConfigStatus
	newAction := func(*kbappsv1.Action) (lifecycle.Lifecycle, error) {
		t.Fatal("unexpected call without an agent")
		return nil, nil
	}
	result, err := ReconcileConfigs(kubebuilderx.NewObjectTree(), pod, pending, false, &observed, newAction)
	if err != nil || result.RetryAfter <= 0 || len(observed) != 0 || len(pod.Annotations) != 0 {
		t.Fatalf("missing agent should wait, got %+v %v %+v", result, err, observed)
	}
}

func TestCurrentReloadError(t *testing.T) {
	desired := []workloadsv1.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("B"), Reconfigure: &kbappsv1.Action{Exec: &kbappsv1.ExecAction{}}}}
	var previous []workloadsv1.InstanceConfigStatus
	updateReloadError(&previous, desired[0], lifecycle.ErrActionFailed)
	if got := ConfigStatusWithErrors(desired, nil, previous); !reflect.DeepEqual(got, previous) {
		t.Fatalf("lost current error: %+v", got)
	}
	applied := []workloadsv1.InstanceConfigStatus{{Name: "main", ConfigHash: ptr.To("B")}}
	if got := ConfigStatusWithErrors(desired, applied, previous); !reflect.DeepEqual(got, applied) {
		t.Fatalf("stale error after success: %+v", got)
	}
	desired[0].ConfigHash = ptr.To("C")
	if got := ConfigStatusWithErrors(desired, nil, previous); len(got) != 0 {
		t.Fatalf("published B error for C: %+v", got)
	}
	if got := ConfigStatusForTarget(nil, previous); len(got) != 0 {
		t.Fatalf("retained removed target: %+v", got)
	}
}
