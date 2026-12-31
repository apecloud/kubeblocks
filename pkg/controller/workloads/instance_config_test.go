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
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
)

func TestConfigStatusFromPod(t *testing.T) {
	pod := &corev1.Pod{}
	if got, err := ConfigStatusFromPod(pod, nil, nil); err != nil || got != nil {
		t.Fatalf("empty ConfigStatusFromPod() = %#v, %v; want nil, nil", got, err)
	}

	if err := InitPodConfigHashes([]workloadsv1.ConfigTemplate{
		{Name: "z-config", ConfigHash: ptr.To("z")},
		{Name: "a-config", ConfigHash: ptr.To("a")},
	}, pod); err != nil {
		t.Fatalf("InitPodConfigHashes() error = %v", err)
	}
	got, err := ConfigStatusFromPod(pod, nil, nil)
	if err != nil {
		t.Fatalf("ConfigStatusFromPod() error = %v", err)
	}
	want := []workloadsv1.InstanceConfigStatus{
		{Name: "a-config", ConfigHash: ptr.To("a")},
		{Name: "z-config", ConfigHash: ptr.To("z")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ConfigStatusFromPod() = %#v, want %#v", got, want)
	}

	pod.Annotations[constant.CMInsConfigurationHashLabelKey] = "not-json"
	if _, err := ConfigStatusFromPod(pod, nil, nil); err == nil {
		t.Fatal("expected invalid config hash annotation error")
	}
}

func TestConfigsRequireRestart(t *testing.T) {
	desired := []workloadsv1.ConfigTemplate{
		{Name: "restart-conf", ConfigHash: ptr.To("new"), Restart: ptr.To(true)},
		{Name: "dynamic-conf", ConfigHash: ptr.To("new"), Restart: ptr.To(false)},
	}
	pod := &corev1.Pod{}
	if err := InitPodConfigHashes([]workloadsv1.ConfigTemplate{
		{Name: "restart-conf", ConfigHash: ptr.To("old")},
		{Name: "dynamic-conf", ConfigHash: ptr.To("old")},
	}, pod); err != nil {
		t.Fatalf("InitPodConfigHashes() error = %v", err)
	}

	needRestart, names, err := ConfigsRequireRestart(desired, pod)
	if err != nil {
		t.Fatalf("ConfigsRequireRestart() error = %v", err)
	}
	if !needRestart || !reflect.DeepEqual(names, []string{"restart-conf"}) {
		t.Fatalf("ConfigsRequireRestart() = %v, %v; want true, [restart-conf]", needRestart, names)
	}

	pod.Annotations[constant.CMInsConfigurationHashLabelKey] = "not-json"
	if _, _, err := ConfigsRequireRestart(desired, pod); err == nil {
		t.Fatal("expected invalid config annotation error")
	}
}

func TestConfigsToUpdate(t *testing.T) {
	pod := &corev1.Pod{}
	if err := InitPodConfigHashes([]workloadsv1.ConfigTemplate{
		{Name: "empty", ConfigHash: ptr.To("")},
		{Name: "changed", ConfigHash: ptr.To("")},
	}, pod); err != nil {
		t.Fatal(err)
	}
	desired := []workloadsv1.ConfigTemplate{
		{Name: "empty"},
		{Name: "changed", ConfigHash: ptr.To("new")},
		{Name: "missing"},
	}
	got, err := ConfigsToUpdate(desired, pod)
	if err != nil || !reflect.DeepEqual(got, desired[1:]) {
		t.Fatalf("expected only changed and missing configurations, got %#v, %v", got, err)
	}
}

func TestReconfigureOptions(t *testing.T) {
	if opts := reconfigureOptions(workloadsv1.ConfigTemplate{}); opts != nil {
		t.Fatalf("unexpected options without arguments: %+v", opts)
	}
	args := [][]string{{"maxmemory", "1gb"}, {"timeout", "30"}}
	got := reconfigureOptions(workloadsv1.ConfigTemplate{ReconfigureArgs: args})
	if !reflect.DeepEqual(got, &lifecycle.Options{Arguments: args}) {
		t.Fatalf("expected only the configured arguments, got %+v", got)
	}
}

func TestReconfigureWithoutAgent(t *testing.T) {
	pod := &corev1.Pod{}
	pending := []workloadsv1.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("B"), Reconfigure: &kbappsv1.Action{Exec: &kbappsv1.ExecAction{}}}}
	var observed []workloadsv1.InstanceConfigStatus
	newLifecycle := func(*kbappsv1.Action) (lifecycle.Lifecycle, error) {
		t.Fatal("unexpected call without an agent")
		return nil, nil
	}
	result, err := ExecuteReconfigureActions(kubebuilderx.NewObjectTree(), pod, pending, false, &observed, newLifecycle)
	if err != nil || result.RetryAfter <= 0 || len(observed) != 0 || len(pod.Annotations) != 0 {
		t.Fatalf("missing agent should wait, got %+v %v %+v", result, err, observed)
	}
}

func TestCurrentReconfigureError(t *testing.T) {
	desired := []workloadsv1.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("B"), Reconfigure: &kbappsv1.Action{Exec: &kbappsv1.ExecAction{}}}}
	var previous []workloadsv1.InstanceConfigStatus
	updateReconfigureError(&previous, desired[0], lifecycle.ErrActionFailed)
	pod := &corev1.Pod{}
	if got, err := ConfigStatusFromPod(pod, desired, previous); err != nil || !reflect.DeepEqual(got, previous) {
		t.Fatalf("lost current error: %+v, %v", got, err)
	}
	if err := InitPodConfigHashes(desired, pod); err != nil {
		t.Fatal(err)
	}
	applied := []workloadsv1.InstanceConfigStatus{{Name: "main", ConfigHash: ptr.To("B")}}
	if got, err := ConfigStatusFromPod(pod, desired, previous); err != nil || !reflect.DeepEqual(got, applied) {
		t.Fatalf("stale error after success: %+v, %v", got, err)
	}
	desired[0].ConfigHash = ptr.To("C")
	if got, err := ConfigStatusFromPod(&corev1.Pod{}, desired, previous); err != nil || len(got) != 0 {
		t.Fatalf("published B error for C: %+v, %v", got, err)
	}
	inst := &workloadsv1.Instance{}
	inst.Status.Configs = previous
	if got := ConfigStatusFromInstance(inst, nil); len(got) != 0 {
		t.Fatalf("retained removed target: %+v", got)
	}
}
