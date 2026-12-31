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

package instance

import (
	"context"
	"reflect"
	"testing"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	workloadctrl "github.com/apecloud/kubeblocks/pkg/controller/workloads"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/kbagent"
)

func TestInstanceConfigUpdateRouting(t *testing.T) {
	for _, tc := range []struct {
		name                                        string
		changeSource, addMount, restart, injectedCM bool
		selector                                    kbappsv1.TargetPodSelector
		reconfigureErr                              error
	}{
		{name: "source switch", changeSource: true},
		{name: "added mount", addMount: true},
		{name: "reconfigure on the same mount"},
		{name: "reconfigure on the same mount before restart", restart: true},
		{name: "failed reconfigure action leaves hash absent", reconfigureErr: lifecycle.ErrActionFailed},
		{name: "Any targets this instance on reconfigure failure", selector: kbappsv1.AnyReplica, reconfigureErr: lifecycle.ErrActionFailed},
		{name: "injected old-only ConfigMap", injectedCM: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, pod, tree, spy := newInstanceConfigUpdateFixture(t)
			inst.Spec.Configs[0].ConfigHash = ptr.To("desired-hash")
			inst.Spec.Configs[0].Restart = ptr.To(tc.restart)
			inst.Spec.Configs[0].Reconfigure.Exec.TargetPodSelector = tc.selector
			spy.reconfigureErr = tc.reconfigureErr
			if tc.changeSource {
				inst.Spec.Template.Spec.Volumes[0].ConfigMap.Name = "desired-config"
				inst.Spec.Configs[0].Volume.ConfigMapName = "desired-config"
			}
			if tc.addMount {
				pod.Spec.Volumes = nil
				pod.Spec.Containers[0].VolumeMounts = nil
			}
			mountChanged := tc.changeSource || tc.addMount
			if tc.injectedCM {
				pod.Spec.Volumes = append(pod.Spec.Volumes, corev1.Volume{Name: "injected", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "injected-config"}}}})
			}
			origSupportResize := intctrlutil.SupportResizeSubResource
			intctrlutil.SupportResizeSubResource = func() (bool, error) { return false, nil }
			t.Cleanup(func() { intctrlutil.SupportResizeSubResource = origSupportResize })
			if _, err := NewUpdateReconciler().Reconcile(tree); err != nil {
				t.Fatal(err)
			}
			if !mountChanged {
				if len(spy.configs) != 0 {
					t.Fatal("action ran before invalidation")
				}
				if _, err := NewUpdateReconciler().Reconcile(tree); err != nil {
					t.Fatal(err)
				}
			}
			var wantCalls []string
			if !mountChanged {
				wantCalls = []string{"main"}
			}
			if !reflect.DeepEqual(spy.configs, wantCalls) {
				t.Fatalf("reconfigure calls = %v, want %v", spy.configs, wantCalls)
			}
			if tc.selector == kbappsv1.AnyReplica && (spy.opts == nil || spy.opts.TargetPodName != pod.Name) {
				t.Fatalf("expected Exec on %s, got options %+v", pod.Name, spy.opts)
			}
			pods := tree.List(&corev1.Pod{})
			if mountChanged || tc.restart {
				if len(pods) != 0 || spy.switchoverCalls != 1 {
					t.Fatalf("expected recreation, Pods=%d, switchover=%d", len(pods), spy.switchoverCalls)
				}
				if _, err := NewAlignmentReconciler().Reconcile(tree); err != nil {
					t.Fatalf("alignment Reconcile() error = %v", err)
				}
				pods = tree.List(&corev1.Pod{})
				if len(pods) != 1 {
					t.Fatalf("expected replacement Pod, got %d", len(pods))
				}
				if got := pods[0].(*corev1.Pod).Spec.Volumes[0].ConfigMap.Name; got != inst.Spec.Template.Spec.Volumes[0].ConfigMap.Name {
					t.Fatalf("replacement mounts %q, want desired ConfigMap", got)
				}
			} else if len(pods) != 1 || spy.switchoverCalls != 0 || pods[0].GetUID() != pod.UID {
				t.Fatalf("expected same Pod without switchover, Pods=%v, switchover=%d", pods, spy.switchoverCalls)
			}
			updated := pods[0].(*corev1.Pod)
			configs, err := workloadctrl.ConfigStatusFromPod(updated, nil, nil)
			if err != nil {
				t.Fatal(err)
			}
			if tc.reconfigureErr != nil {
				if len(configs) != 0 || len(inst.Status.Configs) != 1 || inst.Status.Configs[0].Reconfigure == nil {
					t.Fatalf("hashes after reconfigure failure %v, status %v", configs, inst.Status.Configs)
				}
			} else if len(configs) != 1 || ptr.Deref(configs[0].ConfigHash, "") != "desired-hash" {
				t.Fatalf("updated Pod configs = %#v", configs)
			}
			if tc.injectedCM && len(updated.Spec.Volumes) != 2 {
				t.Fatal("metadata update removed injected ConfigMap volume")
			}
		})
	}
}

func TestInstanceConfigMountUpdateRestrictions(t *testing.T) {
	for _, tc := range []struct {
		name    string
		mutate  func(*workloads.Instance, *corev1.Pod)
		blocked bool
	}{
		{name: "OnDelete", mutate: func(inst *workloads.Instance, _ *corev1.Pod) {
			inst.Spec.InstanceUpdateStrategyType = ptr.To(kbappsv1.OnDeleteStrategyType)
		}},
		{name: "not ready", mutate: func(_ *workloads.Instance, pod *corev1.Pod) { pod.Status.Conditions[0].Status = corev1.ConditionFalse }},
		{name: "strict update", blocked: true, mutate: func(inst *workloads.Instance, _ *corev1.Pod) {
			inst.Spec.PodUpdatePolicy = kbappsv1.StrictInPlacePodUpdatePolicyType
		}},
		{name: "strict upgrade", blocked: true, mutate: func(inst *workloads.Instance, _ *corev1.Pod) {
			inst.Spec.PodUpgradePolicy = kbappsv1.StrictInPlacePodUpdatePolicyType
			inst.Spec.Template.Spec.Containers[0].Image = "mysql:new"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, pod, tree, spy := newInstanceConfigUpdateFixture(t)
			inst.Spec.Template.Spec.Volumes[0].ConfigMap.Name = "desired-config"
			inst.Spec.Configs[0].Volume.ConfigMapName = "desired-config"
			inst.Spec.Configs[0].ConfigHash = ptr.To("desired-hash")
			tc.mutate(inst, pod)
			if _, err := NewUpdateReconciler().Reconcile(tree); err != nil {
				t.Fatalf("Reconcile() error = %v", err)
			}
			if len(tree.List(&corev1.Pod{})) != 1 || spy.switchoverCalls != 0 || len(spy.configs) != 0 {
				t.Fatalf("restriction allowed update, Pods=%d, switchover=%d, reconfigure calls=%v", len(tree.List(&corev1.Pod{})), spy.switchoverCalls, spy.configs)
			}
			if meta.IsStatusConditionTrue(inst.Status.Conditions, string(workloads.InstanceUpdateRestricted)) != tc.blocked {
				t.Fatalf("update restriction condition = %v, want blocked=%v", inst.Status.Conditions, tc.blocked)
			}
		})
	}
}

func TestInstanceMixedConfigUpdateRouting(t *testing.T) {
	for _, tc := range []struct {
		name                            string
		switchedRestart, mountedRestart bool
		grpc                            bool
		updatePolicy, upgradePolicy     workloads.PodUpdatePolicyType
	}{
		{name: "gRPC reconfigure on unchanged mount", grpc: true, updatePolicy: kbappsv1.PreferInPlacePodUpdatePolicyType, upgradePolicy: kbappsv1.PreferInPlacePodUpdatePolicyType},
		{name: "reconfigure on unchanged mount", updatePolicy: kbappsv1.PreferInPlacePodUpdatePolicyType, upgradePolicy: kbappsv1.PreferInPlacePodUpdatePolicyType},
		{name: "switched config cannot select strict restart policy", switchedRestart: true, updatePolicy: kbappsv1.StrictInPlacePodUpdatePolicyType, upgradePolicy: kbappsv1.PreferInPlacePodUpdatePolicyType},
		{name: "mounted config restart precedes strict upgrade policy", mountedRestart: true, updatePolicy: kbappsv1.PreferInPlacePodUpdatePolicyType, upgradePolicy: kbappsv1.StrictInPlacePodUpdatePolicyType},
	} {
		t.Run(tc.name, func(t *testing.T) {
			inst, pod, tree, spy := newInstanceConfigUpdateFixture(t)
			volume := corev1.Volume{Name: "aux", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "aux-config"}}}}
			mount := corev1.VolumeMount{Name: "aux", MountPath: "/etc/aux"}
			inst.Spec.Template.Spec.Volumes = append(inst.Spec.Template.Spec.Volumes, volume)
			inst.Spec.Template.Spec.Containers[0].VolumeMounts = append(inst.Spec.Template.Spec.Containers[0].VolumeMounts, mount)
			pod.Spec.Volumes = append(pod.Spec.Volumes, volume)
			pod.Spec.Containers[0].VolumeMounts = append(pod.Spec.Containers[0].VolumeMounts, mount)
			action := inst.Spec.Configs[0].Reconfigure
			if tc.grpc {
				action = &kbappsv1.Action{GRPC: &kbappsv1.GRPCAction{Port: "50051", Service: "config", Method: "Reconfigure"}}
			}
			inst.Spec.Configs = append(inst.Spec.Configs, workloads.ConfigTemplate{
				Name: "aux", ConfigHash: ptr.To("old-aux"), Reconfigure: action, Parameters: map[string]string{"id": "aux"},
				Volume: &workloads.ConfigVolumeBinding{VolumeName: "aux", ConfigMapName: "aux-config"},
			})
			if err := workloadctrl.InitPodConfigHashes(inst.Spec.Configs, pod); err != nil {
				t.Fatal(err)
			}
			inst.Spec.Configs[0].ConfigHash = ptr.To("desired-main")
			inst.Spec.Configs[0].Restart = ptr.To(tc.switchedRestart)
			inst.Spec.Configs[0].Volume.ConfigMapName = "desired-config"
			inst.Spec.Configs[1].ConfigHash = ptr.To("desired-aux")
			inst.Spec.Configs[1].Restart = ptr.To(tc.mountedRestart)
			inst.Spec.Template.Spec.Volumes[0].ConfigMap.Name = "desired-config"
			inst.Spec.Template.Spec.Containers[0].Image = "mysql:new"
			inst.Spec.PodUpdatePolicy = tc.updatePolicy
			inst.Spec.PodUpgradePolicy = tc.upgradePolicy
			if _, err := NewUpdateReconciler().Reconcile(tree); err != nil {
				t.Fatal(err)
			}
			if !tc.grpc {
				current, err := tree.Get(pod)
				if err != nil || current == nil || len(spy.configs) != 0 || spy.switchoverCalls != 0 {
					t.Fatalf("expected only hash invalidation before Exec: calls=%v, err=%v", spy.configs, err)
				}
				hashes, err := workloadctrl.ConfigStatusFromPod(current.(*corev1.Pod), nil, nil)
				if err != nil || len(hashes) != 1 || hashes[0].Name != "main" || ptr.Deref(hashes[0].ConfigHash, "") != "old-hash" {
					t.Fatalf("expected only the mounted aux hash to be withdrawn: %v, %v", hashes, err)
				}
				if _, err := NewUpdateReconciler().Reconcile(tree); err != nil {
					t.Fatal(err)
				}
			}
			if !reflect.DeepEqual(spy.configs, []string{"aux"}) {
				t.Fatalf("reconfigure calls = %v, want only unchanged mount aux", spy.configs)
			}
			if len(tree.List(&corev1.Pod{})) != 0 || spy.switchoverCalls != 1 {
				t.Fatalf("expected recreation after aux action, Pods=%d, switchover=%d", len(tree.List(&corev1.Pod{})), spy.switchoverCalls)
			}
			if meta.IsStatusConditionTrue(inst.Status.Conditions, string(workloads.InstanceUpdateRestricted)) {
				t.Fatal("mixed update was blocked by the wrong policy")
			}
			if _, err := NewAlignmentReconciler().Reconcile(tree); err != nil {
				t.Fatal(err)
			}
			pods := tree.List(&corev1.Pod{})
			if len(pods) != 1 {
				t.Fatalf("expected replacement Pod, got %d", len(pods))
			}
			replacement := pods[0].(*corev1.Pod)
			if replacement.Spec.Volumes[0].ConfigMap.Name != "desired-config" || replacement.Spec.Volumes[1].ConfigMap.Name != "aux-config" {
				t.Fatalf("replacement mounts = %#v", replacement.Spec.Volumes)
			}
			if got := replacement.Annotations[constant.CMInsConfigurationHashLabelKey]; got != `{"aux":"desired-aux","main":"desired-main"}` {
				t.Fatalf("replacement hashes = %s, want both desired hashes", got)
			}
		})
	}
}

type instanceConfigUpdateSpy struct {
	lifecycle.Lifecycle
	configs         []string
	opts            *lifecycle.Options
	switchoverCalls int
	reconfigureErr  error
}

func (s *instanceConfigUpdateSpy) Reconfigure(_ context.Context, _ client.Reader, opts *lifecycle.Options, parameters map[string]string) error {
	s.opts = opts
	s.configs = append(s.configs, parameters["id"])
	return s.reconfigureErr
}

func (s *instanceConfigUpdateSpy) Switchover(_ context.Context, _ client.Reader, _ *lifecycle.Options, _ string) error {
	s.switchoverCalls++
	return nil
}

func newInstanceConfigUpdateFixture(t *testing.T) (*workloads.Instance, *corev1.Pod, *kubebuilderx.ObjectTree, *instanceConfigUpdateSpy) {
	t.Helper()
	inst := builder.NewInstanceBuilder("default", "mysql-0").
		SetPodTemplate(corev1.PodTemplateSpec{Spec: corev1.PodSpec{
			Containers: []corev1.Container{
				{Name: "mysql", Image: "mysql:8.4", VolumeMounts: []corev1.VolumeMount{{Name: "config", MountPath: "/etc/mysql"}}},
				{Name: kbagent.ContainerName, Image: "agent:v1", Ports: []corev1.ContainerPort{{Name: kbagent.DefaultHTTPPortName, ContainerPort: 3501}}},
			},
			Volumes: []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "old-config"}}}}},
		}}).
		SetConfigs([]workloads.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("old-hash"), Reconfigure: &kbappsv1.Action{Exec: &kbappsv1.ExecAction{Command: []string{"reconfigure"}}}, Parameters: map[string]string{"id": "main"}, Volume: &workloads.ConfigVolumeBinding{VolumeName: "config", ConfigMapName: "old-config"}}}).
		SetPodUpdatePolicy(kbappsv1.PreferInPlacePodUpdatePolicyType).
		SetPodUpgradePolicy(kbappsv1.PreferInPlacePodUpdatePolicyType).
		GetObject()
	inst.Spec.LifecycleActions = &workloads.LifecycleActions{Switchover: &kbappsv1.Action{}}
	pod, err := buildInstancePod(inst, "revision")
	if err != nil {
		t.Fatal(err)
	}
	inst.Status.UpdateRevision = "revision"
	pod.UID = "old-pod"
	pod.Status.PodIP = "127.0.0.1"
	pod.Status.Phase = corev1.PodRunning
	pod.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
	tree := kubebuilderx.NewObjectTree()
	tree.SetRoot(inst)
	if err := tree.Add(pod); err != nil {
		t.Fatal(err)
	}
	spy := &instanceConfigUpdateSpy{}
	original := newLifecycleAction
	newLifecycleAction = func(_ *workloads.Instance, _ []*corev1.Pod, _ *corev1.Pod) (lifecycle.Lifecycle, error) {
		return spy, nil
	}
	t.Cleanup(func() { newLifecycleAction = original })
	return inst, pod, tree, spy
}
