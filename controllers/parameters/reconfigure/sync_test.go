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

package reconfigure

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/log"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/parameters/core"
)

var _ = ginkgo.Describe("syncPolicy test", func() {
	ginkgo.Context("sync policy", func() {
		var (
			rctx Context
		)

		ginkgo.BeforeEach(func() {
			configHash := "test-config-hash"
			rctx = Context{
				RequestCtx: intctrlutil.RequestCtx{
					Ctx: context.Background(),
					Log: log.FromContext(context.Background()),
				},
				Client: nil,
				ConfigTemplate: appsv1.ComponentFileTemplate{
					Name: cfgName,
				},
				ConfigHash: &configHash,
				Cluster: &appsv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-cluster",
						Namespace: "default",
					},
				},
				ClusterComponent: &appsv1.ClusterComponentSpec{
					Name:     "test-component",
					Replicas: 3,
					Configs: []appsv1.ClusterComponentConfig{
						{
							Name: ptr.To(cfgName),
						},
					},
				},
				ITS: &workloads.InstanceSet{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-instanceset",
						Namespace: "default",
					},
					Spec: workloads.InstanceSetSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{{
									Name: "config-manager",
									Ports: []corev1.ContainerPort{{
										Name:          "config-manager",
										ContainerPort: 9901,
									}},
								}},
							},
						},
					},
				},
				ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{
					Name: cfgName,
					FileFormatConfig: &parametersv1alpha1.FileFormatConfig{
						Format: parametersv1alpha1.RedisCfg,
					},
				},
				ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
					MergeReloadAndRestart:           ptr.To(false),
					ReloadStaticParamsBeforeRestart: ptr.To(true),
				},
				Patch: &core.ConfigPatchInfo{
					IsModify: true,
					UpdateConfig: map[string][]byte{
						cfgName: []byte(`{"a":"c b e f"}`),
					},
				},
			}
		})

		ginkgo.It("distinguishes a removal from setting an empty string in a synchronous template Exec", func() {
			rctx.ConfigTemplate.Reconfigure = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}
			rctx.ParametersDef.DynamicParameters = []string{"a", "b"}
			rctx.Patch.UpdateConfig[cfgName] = []byte(`{"a":null,"b":""}`)
			status, err := syncPolicy(rctx)
			Expect(err).ToNot(HaveOccurred())
			Expect(status.Status).To(Equal(StatusRetry))
			Expect(rctx.ClusterComponent.Configs[0].ReconfigureArgs).To(Equal([][]string{{"a"}, {"b", ""}}))
		})

		ginkgo.It("update cluster spec", func() {
			ginkgo.By("update cluster spec")
			status, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(BeEquivalentTo(StatusRetry))
			Expect(status.ExpectedCount).Should(BeEquivalentTo(3))
			Expect(status.SucceedCount).Should(BeEquivalentTo(0))

			Expect(*rctx.ClusterComponent.Configs[0].ConfigHash).Should(Equal(*rctx.getTargetConfigHash()))
			Expect(rctx.ClusterComponent.Configs[0].Variables).ShouldNot(HaveKey("a"))
		})

		ginkgo.It("status replicas - partially updated", func() {
			ginkgo.By("update cluster spec")
			status, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(BeEquivalentTo(StatusRetry))
			Expect(status.ExpectedCount).Should(BeEquivalentTo(3))
			Expect(status.SucceedCount).Should(BeEquivalentTo(0))

			ginkgo.By("mock the instance status")
			rctx.ITS.Status.InstanceStatus = []workloads.InstanceStatus{
				{
					PodName: "pod-0",
					Configs: []workloads.InstanceConfigStatus{
						{
							Name:       rctx.ConfigTemplate.Name,
							ConfigHash: rctx.getTargetConfigHash(),
						},
					},
				},
			}

			ginkgo.By("status check")
			status, err = syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(BeEquivalentTo(StatusRetry))
			Expect(status.ExpectedCount).Should(BeEquivalentTo(3))
			Expect(status.SucceedCount).Should(BeEquivalentTo(1))
		})

		ginkgo.It("status replicas - all", func() {
			ginkgo.By("update cluster spec")
			status, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(BeEquivalentTo(StatusRetry))
			Expect(status.ExpectedCount).Should(BeEquivalentTo(3))
			Expect(status.SucceedCount).Should(BeEquivalentTo(0))

			ginkgo.By("mock the instance status")
			rctx.ITS.Status.InstanceStatus = []workloads.InstanceStatus{
				{
					PodName: "pod-0",
					Configs: []workloads.InstanceConfigStatus{
						{
							Name:       rctx.ConfigTemplate.Name,
							ConfigHash: rctx.getTargetConfigHash(),
						},
					},
				},
				{
					PodName: "pod-1",
					Configs: []workloads.InstanceConfigStatus{
						{
							Name:       rctx.ConfigTemplate.Name,
							ConfigHash: rctx.getTargetConfigHash(),
						},
					},
				},
				{
					PodName: "pod-2",
					Configs: []workloads.InstanceConfigStatus{
						{
							Name:       rctx.ConfigTemplate.Name,
							ConfigHash: rctx.getTargetConfigHash(),
						},
					},
				},
			}

			ginkgo.By("status check")
			status, err = syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(BeEquivalentTo(StatusNone))
			Expect(status.ExpectedCount).Should(BeEquivalentTo(3))
			Expect(status.SucceedCount).Should(BeEquivalentTo(3))
		})
	})

	ginkgo.Context("reconfigure conditions", func() {
		var (
			rctx Context
		)

		ginkgo.BeforeEach(func() {
			configHash := "test-config-hash"
			rctx = Context{
				RequestCtx: intctrlutil.RequestCtx{
					Ctx: context.Background(),
					Log: log.FromContext(context.Background()),
				},
				Client: nil,
				ConfigTemplate: appsv1.ComponentFileTemplate{
					Name: cfgName,
				},
				ConfigHash: &configHash,
				Cluster: &appsv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-cluster",
						Namespace: "default",
					},
				},
				ClusterComponent: &appsv1.ClusterComponentSpec{
					Name:     "test-component",
					Replicas: 1,
					Configs: []appsv1.ClusterComponentConfig{
						{
							Name: ptr.To(cfgName),
						},
					},
				},
				ITS: &workloads.InstanceSet{
					ObjectMeta: metav1.ObjectMeta{
						Name:      "test-instanceset",
						Namespace: "default",
					},
					Spec: workloads.InstanceSetSpec{
						Template: corev1.PodTemplateSpec{
							Spec: corev1.PodSpec{
								Containers: []corev1.Container{{
									Name: "config-manager",
									Ports: []corev1.ContainerPort{{
										Name:          "config-manager",
										ContainerPort: 9901,
									}},
								}},
							},
						},
					},
				},
				ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{
					Name: cfgName,
					FileFormatConfig: &parametersv1alpha1.FileFormatConfig{
						Format: parametersv1alpha1.RedisCfg,
					},
				},
				ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
					MergeReloadAndRestart:           ptr.To(false),
					ReloadStaticParamsBeforeRestart: ptr.To(true),
					ReloadAction: &parametersv1alpha1.ReloadAction{
						ShellTrigger: &parametersv1alpha1.ShellTrigger{
							Command: []string{"bash", "-c", "reload"},
							Sync:    ptr.To(true),
						},
					},
				},
				Patch: &core.ConfigPatchInfo{
					IsModify: true,
					UpdateConfig: map[string][]byte{
						cfgName: []byte(`{"a":"c b e f"}`),
					},
				},
			}
		})

		ginkgo.It("set reconfigure when sync reload with shell trigger", func() {
			rctx.ParametersDef.DynamicParameters = []string{"a", "b"}
			rctx.Patch.UpdateConfig[cfgName] = []byte(`{"a":"c b e f","b":null}`)
			_, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeTrue())
			Expect(config.ReconfigureAction).ShouldNot(BeNil())
			Expect(config.ReconfigureAction.GRPC).ShouldNot(BeNil())
			Expect(config.ReconfigureAction.GRPC.Port).Should(Equal("9901"))
			Expect(config.ReconfigureAction.GRPC.Service).Should(Equal("proto.Reconfigure"))
			Expect(config.ReconfigureAction.GRPC.Method).Should(Equal("OnlineUpgradeParams"))
			Expect(config.ReconfigureAction.GRPC.Request).Should(HaveKeyWithValue("configSpec", cfgName))
			Expect(config.ReconfigureAction.GRPC.Request).Should(HaveKeyWithValue("configFile", cfgName))
			Expect(config.ReconfigureAction.GRPC.Request).Should(HaveKey("params"))
			params := map[string]string{}
			Expect(json.Unmarshal([]byte(config.ReconfigureAction.GRPC.Request["params"]), &params)).Should(Succeed())
			Expect(params).Should(HaveKeyWithValue("a", "c b e f"))
			Expect(params).ShouldNot(HaveKey("b"))
			Expect(config.ReconfigureAction.GRPC.Response.Status).Should(Equal("errMessage"))
			Expect(config.Restart).ShouldNot(BeNil())
			Expect(*config.Restart).Should(BeFalse())
		})

		ginkgo.It("use config manager port from workload template", func() {
			rctx.ITS.Spec.Template.Spec.Containers = []corev1.Container{{
				Name: "config-manager",
				Ports: []corev1.ContainerPort{{
					Name:          "config-manager",
					ContainerPort: 19901,
				}},
			}}
			_, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeTrue())
			Expect(config.ReconfigureAction).ShouldNot(BeNil())
			Expect(config.ReconfigureAction.GRPC).ShouldNot(BeNil())
			Expect(config.ReconfigureAction.GRPC.Port).Should(Equal("19901"))
		})

		ginkgo.It("fail when legacy config manager is not injected", func() {
			rctx.ITS.Spec.Template.Spec.Containers = nil
			status, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(Equal(StatusFailed))
			Expect(status.Reason).Should(ContainSubstring("config-manager"))
		})

		ginkgo.It("fail when legacy config manager port is not exposed", func() {
			rctx.ITS.Spec.Template.Spec.Containers = []corev1.Container{{
				Name: "config-manager",
			}}
			status, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			Expect(status.Status).Should(Equal(StatusFailed))
			Expect(status.Reason).Should(ContainSubstring("port"))
		})

		ginkgo.It("skip reconfigure when auto trigger", func() {
			rctx.ParametersDef.ReloadAction.AutoTrigger = &parametersv1alpha1.AutoTrigger{
				ProcessName: "mysqld",
			}
			_, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeFalse())
			Expect(config.ReconfigureAction).Should(BeNil())
		})

		ginkgo.It("skip reconfigure when no reload action", func() {
			rctx.ParametersDef.ReloadAction = nil
			_, err := syncPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeFalse())
			Expect(config.ReconfigureAction).Should(BeNil())
		})

		ginkgo.It("skip reconfigure when restart merged", func() {
			rctx.ParametersDef.MergeReloadAndRestart = ptr.To(true)
			_, err := syncNRestartPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeFalse())
			Expect(config.ReconfigureAction).Should(BeNil())
			Expect(config.Restart).ShouldNot(BeNil())
			Expect(*config.Restart).Should(BeTrue())
		})

		ginkgo.It("set reconfigure when reload before restart enabled", func() {
			rctx.ParametersDef.MergeReloadAndRestart = ptr.To(false)
			_, err := syncNRestartPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeTrue())
			Expect(config.ReconfigureAction).ShouldNot(BeNil())
			Expect(config.ReconfigureAction.GRPC).ShouldNot(BeNil())
			Expect(config.ReconfigureAction.GRPC.Port).Should(Equal("9901"))
			Expect(config.ReconfigureAction.GRPC.Service).Should(Equal("proto.Reconfigure"))
			Expect(config.ReconfigureAction.GRPC.Method).Should(Equal("OnlineUpgradeParams"))
			Expect(config.ReconfigureAction.GRPC.Request).Should(HaveKeyWithValue("configSpec", cfgName))
			Expect(config.ReconfigureAction.GRPC.Request).Should(HaveKeyWithValue("configFile", cfgName))
			Expect(config.ReconfigureAction.GRPC.Request).Should(HaveKey("params"))
			Expect(config.Restart).ShouldNot(BeNil())
			Expect(*config.Restart).Should(BeTrue())
		})

		ginkgo.It("skip reconfigure but keep restart when no reloadable params remain", func() {
			rctx.ParametersDef.StaticParameters = []string{"a"}
			rctx.ParametersDef.ReloadStaticParamsBeforeRestart = ptr.To(false)
			_, err := syncNRestartPolicy(rctx)
			Expect(err).Should(Succeed())
			config := rctx.ClusterComponent.Configs[0]
			Expect(config.Reconfigure).ShouldNot(BeNil())
			Expect(*config.Reconfigure).Should(BeFalse())
			Expect(config.ReconfigureAction).Should(BeNil())
			Expect(config.Restart).ShouldNot(BeNil())
			Expect(*config.Restart).Should(BeTrue())
		})
	})
})

func TestObserveTargetDiagnostics(t *testing.T) {
	g := NewWithT(t)
	action := &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}
	target := &appsv1.ClusterComponentConfig{ConfigHash: ptr.To("current"), Reconfigure: ptr.To(true),
		ReconfigureArgs: [][]string{{"option", "private-value"}}}
	ctx := Context{
		ConfigTemplate:   appsv1.ComponentFileTemplate{Name: "config", Reconfigure: action},
		ClusterComponent: &appsv1.ClusterComponentSpec{Replicas: 3},
		ITS:              &workloads.InstanceSet{},
	}
	ctx.ITS.Spec.Configs = []workloads.ConfigTemplate{{Name: "config", ConfigHash: target.ConfigHash,
		Reconfigure: action, ReconfigureArgs: target.ReconfigureArgs}}
	instance := func(pod, hash, code, message string) workloads.InstanceStatus {
		return workloads.InstanceStatus{PodName: pod, Configs: []workloads.InstanceConfigStatus{{
			Name: "config", Reconfigure: &workloads.ReconfigureStatus{
				ConfigHash: hash, Error: code, Message: message,
			},
		}}}
	}
	ctx.ITS.Status.InstanceStatus = []workloads.InstanceStatus{
		instance("db-2", "old", "unknown", "obsolete diagnostic"),
		instance("db-1", "current", "failed", " \n"),
		instance("db-0", "current", "failed", "option: unknown parameter"),
	}
	failed := ObserveTarget(ctx, target)
	g.Expect(failed.Status).To(Equal(parametersv1alpha1.ExecResultActionFailed))
	g.Expect(failed.Reason).To(Equal("reload failed on db-0: option: unknown parameter; db-1"))

	// An unrecognized error remains unconfirmed even when the message says "failed".
	ctx.ITS.Status.InstanceStatus[0] = instance("db-2", "current", "futureError", "  action failed\n")
	mixed := ObserveTarget(ctx, target)
	g.Expect(mixed.Status).To(Equal(parametersv1alpha1.ExecResultOutcomeUnknown))
	g.Expect(mixed.Reason).To(Equal("reload outcome unknown on db-2:   action failed\n, failed on db-0: option: unknown parameter; db-1"))

	ctx.ITS.Status.InstanceStatus[0] = instance("db-2", "current", "timedOut", "option: "+strings.Repeat("\u65ad\u5f00", 1000))
	mixed = ObserveTarget(ctx, target)
	g.Expect(mixed.Status).To(Equal(parametersv1alpha1.ExecResultOutcomeUnknown))
	g.Expect(mixed.Reason).To(ContainSubstring("db-2: option: \u65ad\u5f00"))
	g.Expect(mixed.Reason).To(HaveSuffix("..., failed on db-0: option: unknown parameter; db-1"))
	g.Expect(len(mixed.Reason)).To(BeNumerically("<=", 4096))
	g.Expect(utf8.ValidString(mixed.Reason)).To(BeTrue())

	// Two long addon diagnostics must not crowd out a third affected Pod.
	long := "option: " + strings.Repeat("\u62d2\u7edd", 168)
	ctx.ITS.Status.InstanceStatus = []workloads.InstanceStatus{
		instance("db-2", "current", "failed", "another: denied"),
		instance("db-1", "current", "failed", long),
		instance("db-0", "current", "failed", long),
	}
	group := ObserveTarget(ctx, target)
	g.Expect(group.Reason).To(ContainSubstring("db-0: option: \u62d2\u7edd"))
	g.Expect(group.Reason).To(ContainSubstring("db-1: option: \u62d2\u7edd"))
	g.Expect(group.Reason).To(ContainSubstring("db-2: another: denied"))
	g.Expect(utf8.ValidString(group.Reason)).To(BeTrue())

	ctx.ITS.Status.InstanceStatus = nil
	ctx.ClusterComponent.Replicas = 20
	for i := range 10 {
		ctx.ITS.Status.InstanceStatus = append(ctx.ITS.Status.InstanceStatus,
			instance(fmt.Sprintf("db-%d", i), "current", "failed", long),
			instance(fmt.Sprintf("db-%d", i+10), "current", "unknown", long))
	}
	large := ObserveTarget(ctx, target)
	g.Expect(large.Status).To(Equal(parametersv1alpha1.ExecResultOutcomeUnknown))
	g.Expect(large.Reason).To(ContainSubstring("db-10: option: \u62d2\u7edd"))
	g.Expect(large.Reason).To(ContainSubstring("db-0: option: \u62d2\u7edd"))
	g.Expect(len(large.Reason)).To(BeNumerically("<=", 4096))
	g.Expect(utf8.ValidString(large.Reason)).To(BeTrue())
}

func TestShouldBuildLegacyReconfigureAction(t *testing.T) {
	newContext := func() Context {
		return Context{
			ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
				MergeReloadAndRestart:           ptr.To(false),
				ReloadStaticParamsBeforeRestart: ptr.To(true),
				ReloadAction: &parametersv1alpha1.ReloadAction{
					ShellTrigger: &parametersv1alpha1.ShellTrigger{
						Command: []string{"bash", "-c", "reload"},
						Sync:    ptr.To(true),
					},
				},
			},
		}
	}

	tests := []struct {
		name    string
		ctx     Context
		params  parametersv1alpha1.ComponentParameters
		restart bool
		want    bool
	}{
		{name: "no updated params", ctx: newContext(), params: nil, want: false},
		{
			name: "auto trigger does not build grpc action",
			ctx: func() Context {
				ctx := newContext()
				ctx.ParametersDef.ReloadAction.AutoTrigger = &parametersv1alpha1.AutoTrigger{ProcessName: "mysqld"}
				ctx.ParametersDef.ReloadAction.ShellTrigger = nil
				return ctx
			}(),
			params: parametersv1alpha1.ComponentParameters{"a": ptr.To("b")},
			want:   false,
		},
		{
			name: "reload action without shell trigger does not build grpc action",
			ctx: func() Context {
				ctx := newContext()
				ctx.ParametersDef.ReloadAction.ShellTrigger = nil
				return ctx
			}(),
			params: parametersv1alpha1.ComponentParameters{"a": ptr.To("b")},
			want:   false,
		},
		{
			name: "sync shell trigger builds grpc action",
			ctx:  newContext(),
			params: parametersv1alpha1.ComponentParameters{
				"a": ptr.To("b"),
			},
			want: true,
		},
		{
			name: "merged restart skips grpc action",
			ctx: func() Context {
				ctx := newContext()
				ctx.ParametersDef.MergeReloadAndRestart = ptr.To(true)
				return ctx
			}(),
			params:  parametersv1alpha1.ComponentParameters{"a": ptr.To("b")},
			restart: true,
			want:    false,
		},
		{
			name: "reload before restart keeps grpc action",
			ctx:  newContext(),
			params: parametersv1alpha1.ComponentParameters{
				"a": ptr.To("b"),
			},
			restart: true,
			want:    true,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := shouldBuildLegacyReconfigureAction(tt.ctx, tt.params, tt.restart); got != tt.want {
				t.Fatalf("shouldBuildLegacyReconfigureAction() = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestApplyChangesToClusterLegacyReconfigure(t *testing.T) {
	newContext := func() Context {
		return Context{
			ConfigTemplate: appsv1.ComponentFileTemplate{Name: "my.cnf"},
			ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{
				Name: "my.cnf",
			},
			ConfigHash:       ptr.To("hash"),
			ClusterComponent: &appsv1.ClusterComponentSpec{},
			ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
				MergeReloadAndRestart: ptr.To(false),
				ReloadAction: &parametersv1alpha1.ReloadAction{
					ShellTrigger: &parametersv1alpha1.ShellTrigger{
						Command: []string{"bash", "-c", "reload"},
						Sync:    ptr.To(true),
					},
				},
			},
			ITS: &workloads.InstanceSet{
				Spec: workloads.InstanceSetSpec{
					Template: corev1.PodTemplateSpec{
						Spec: corev1.PodSpec{
							Containers: nil,
						},
					},
				},
			},
		}
	}

	t.Run("set grpc action when sync reload is required", func(t *testing.T) {
		ctx := newContext()
		ctx.ITS.Spec.Template.Spec.Containers = []corev1.Container{{
			Name: "config-manager",
			Ports: []corev1.ContainerPort{{
				Name:          "config-manager",
				ContainerPort: 19901,
			}},
		}}
		config := &appsv1.ClusterComponentConfig{Name: ptr.To("my.cnf")}
		applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"a": ptr.To("b")}, false)
		if config.Reconfigure == nil || !*config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be true")
		}
		if config.ReconfigureAction == nil || config.ReconfigureAction.GRPC == nil {
			t.Fatalf("expected grpc reconfigure action to be set")
		}
		if config.ReconfigureAction.GRPC.Port != "19901" {
			t.Fatalf("expected grpc port 19901, got %s", config.ReconfigureAction.GRPC.Port)
		}
		params := map[string]string{}
		if err := json.Unmarshal([]byte(config.ReconfigureAction.GRPC.Request["params"]), &params); err != nil {
			t.Fatalf("unmarshal params: %v", err)
		}
		if params["a"] != "b" {
			t.Fatalf("expected grpc params to include updated values, got %v", params)
		}
	})

	t.Run("clear grpc action when restart absorbs reload", func(t *testing.T) {
		ctx := newContext()
		ctx.ParametersDef.MergeReloadAndRestart = ptr.To(true)
		config := &appsv1.ClusterComponentConfig{Name: ptr.To("my.cnf")}
		applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"a": ptr.To("b")}, true)
		if config.Reconfigure == nil || *config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be false")
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected grpc reconfigure action to be nil")
		}
		if config.Restart == nil || !*config.Restart {
			t.Fatalf("expected restart to remain set")
		}
	})
}

func TestApplyChangesToClusterTemplateReconfigure(t *testing.T) {
	configHash := "test-config-hash"
	ctx := Context{
		ConfigTemplate: appsv1.ComponentFileTemplate{
			Name: "my.cnf",
			Reconfigure: &appsv1.Action{
				Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
			},
		},
		ConfigHash: &configHash,
		ClusterComponent: &appsv1.ClusterComponentSpec{
			Replicas: 1,
			Configs: []appsv1.ClusterComponentConfig{{
				Name: ptr.To("my.cnf"),
			}},
		},
		ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{
			Name: "my.cnf",
		},
		ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
			DynamicParameters: []string{"binlog_expire_logs_seconds"},
		},
		Patch: &core.ConfigPatchInfo{
			IsModify: true,
			UpdateConfig: map[string][]byte{
				"my.cnf": []byte(`{"binlog_expire_logs_seconds":"432000"}`),
			},
		},
	}

	status, err := syncPolicy(ctx)
	if err != nil {
		t.Fatalf("syncPolicy returned error: %v", err)
	}
	if status.Status != StatusRetry {
		t.Fatalf("expected status %q, got %q", StatusRetry, status.Status)
	}
	config := ctx.ClusterComponent.Configs[0]
	if config.Restart == nil || *config.Restart {
		t.Fatalf("expected restart to be false, got %v", config.Restart)
	}
	if config.Reconfigure == nil || !*config.Reconfigure {
		t.Fatalf("expected reconfigure intent to be true")
	}
	if config.ReconfigureAction != nil {
		t.Fatalf("expected template reconfigure to use default action instead of override")
	}
	if len(config.ReconfigureArgs) != 1 || len(config.ReconfigureArgs[0]) != 2 ||
		config.ReconfigureArgs[0][0] != "binlog_expire_logs_seconds" || config.ReconfigureArgs[0][1] != "432000" {
		t.Fatalf("unexpected reconfigure args: %v", config.ReconfigureArgs)
	}
	if _, ok := config.Variables["binlog_expire_logs_seconds"]; ok {
		t.Fatalf("expected updated params not to be written into variables, got %v", config.Variables)
	}
	if ctx.ConfigTemplate.Reconfigure == nil || ctx.ConfigTemplate.Reconfigure.Exec == nil {
		t.Fatalf("expected template reconfigure action to be propagated")
	}
	if got := ctx.ConfigTemplate.Reconfigure.Exec.Command; len(got) != 3 || got[2] != "reload" {
		t.Fatalf("unexpected reconfigure exec command: %v", got)
	}
}

func TestApplyChangesToClusterClearsHistoricalRestartFlag(t *testing.T) {
	configHash := "test-config-hash"
	ctx := Context{
		ConfigTemplate: appsv1.ComponentFileTemplate{
			Name: "my.cnf",
			Reconfigure: &appsv1.Action{
				Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
			},
		},
		ConfigHash: &configHash,
		ClusterComponent: &appsv1.ClusterComponentSpec{
			Replicas: 1,
		},
		ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{
			Name: "my.cnf",
		},
		ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
			DynamicParameters: []string{"binlog_expire_logs_seconds"},
		},
		Patch: &core.ConfigPatchInfo{
			IsModify: true,
			UpdateConfig: map[string][]byte{
				"my.cnf": []byte(`{"binlog_expire_logs_seconds":"259200"}`),
			},
		},
	}

	config := &appsv1.ClusterComponentConfig{
		Name:    ptr.To("my.cnf"),
		Restart: ptr.To(true),
	}

	applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"binlog_expire_logs_seconds": ptr.To("259200")}, false)

	if config.Restart == nil || *config.Restart {
		t.Fatalf("expected restart to be cleared to false, got %v", config.Restart)
	}
	if config.Reconfigure == nil || !*config.Reconfigure {
		t.Fatalf("expected reconfigure intent to stay true")
	}
	if config.ReconfigureAction != nil {
		t.Fatalf("expected no override action for template-level reconfigure")
	}
	if len(config.ReconfigureArgs) != 1 || config.ReconfigureArgs[0][0] != "binlog_expire_logs_seconds" || config.ReconfigureArgs[0][1] != "259200" {
		t.Fatalf("unexpected reconfigure args: %v", config.ReconfigureArgs)
	}
}

func TestApplyChangesToClusterTemplateReconfigureArgs(t *testing.T) {
	ctx := Context{
		ConfigTemplate: appsv1.ComponentFileTemplate{
			Name:       "my.cnf",
			VolumeName: "config",
			Reconfigure: &appsv1.Action{
				Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
			},
		},
		ConfigHash: ptr.To("hash"),
		ConfigData: map[string]string{
			"my.cnf": "timeout=30\nmaxmemory=1gb\n",
		},
		ClusterComponent: &appsv1.ClusterComponentSpec{Replicas: 1},
		ITS: &workloads.InstanceSet{
			Spec: workloads.InstanceSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: []corev1.Container{{
							Name: "mysql",
							VolumeMounts: []corev1.VolumeMount{{
								Name:      "config",
								MountPath: "/etc/conf",
							}},
						}},
					},
				},
			},
		},
		ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{Name: "my.cnf"},
		ParametersDef:     &parametersv1alpha1.ParametersDefinitionSpec{},
	}
	config := &appsv1.ClusterComponentConfig{
		Name: ptr.To("my.cnf"),
		Variables: map[string]string{
			"template_var":            "kept",
			"KB_CONFIG_FILES_UPDATED": "stale",
		},
	}

	applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{
		"timeout":   ptr.To("30"),
		"maxmemory": ptr.To("1gb"),
	}, false)

	if config.Reconfigure == nil || !*config.Reconfigure {
		t.Fatalf("expected reconfigure intent to be true")
	}
	want := [][]string{{"maxmemory", "1gb"}, {"timeout", "30"}}
	if !reflect.DeepEqual(config.ReconfigureArgs, want) {
		t.Fatalf("expected sorted key-value args %v, got %v", want, config.ReconfigureArgs)
	}
	if config.Variables["template_var"] != "kept" {
		t.Fatalf("expected existing variables to be preserved, got %v", config.Variables)
	}
	if _, ok := config.Variables["timeout"]; ok {
		t.Fatalf("expected updated params not to be written into variables, got %v", config.Variables)
	}
	checksum := sha256.Sum256([]byte(ctx.ConfigData["my.cnf"]))
	expectedUpdated := fmt.Sprintf("/etc/conf/my.cnf:%x", checksum)
	if got := config.Variables["KB_CONFIG_FILES_UPDATED"]; got != expectedUpdated {
		t.Fatalf("expected updated file checksum %q, got %q", expectedUpdated, got)
	}
}

func TestApplyChangesToClusterTemplateReconfigureWithRestartSemantics(t *testing.T) {
	baseContext := func() Context {
		configHash := "test-config-hash"
		return Context{
			ConfigTemplate: appsv1.ComponentFileTemplate{
				Name: "my.cnf",
				Reconfigure: &appsv1.Action{
					Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
				},
			},
			ConfigHash: &configHash,
			ClusterComponent: &appsv1.ClusterComponentSpec{
				Replicas: 1,
				Configs: []appsv1.ClusterComponentConfig{{
					Name: ptr.To("my.cnf"),
				}},
			},
			ConfigDescription: &parametersv1alpha1.ComponentConfigDescription{
				Name: "my.cnf",
			},
		}
	}

	t.Run("restart-only with template action does not propagate reconfigure", func(t *testing.T) {
		ctx := baseContext()
		ctx.ParametersDef = &parametersv1alpha1.ParametersDefinitionSpec{}
		config := &ctx.ClusterComponent.Configs[0]

		applyChanges(ctx, config, nil, true)

		if config.Reconfigure == nil || *config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be false for restart-only path")
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected reconfigure action to be nil for restart-only path")
		}
		if config.Restart == nil || !*config.Restart {
			t.Fatalf("expected restart to remain true")
		}
	})

	t.Run("static reload-before-restart propagates template action", func(t *testing.T) {
		ctx := baseContext()
		ctx.ParametersDef = &parametersv1alpha1.ParametersDefinitionSpec{
			ReloadStaticParamsBeforeRestart: ptr.To(true),
		}
		config := &ctx.ClusterComponent.Configs[0]

		applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"performance_schema": ptr.To("ON")}, true)

		if config.Reconfigure == nil || !*config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be true for reload-before-restart")
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected template reconfigure to use default action")
		}
		if len(config.ReconfigureArgs) != 1 || config.ReconfigureArgs[0][0] != "performance_schema" || config.ReconfigureArgs[0][1] != "ON" {
			t.Fatalf("unexpected reconfigure args: %v", config.ReconfigureArgs)
		}
		if config.Restart == nil || !*config.Restart {
			t.Fatalf("expected restart to remain true")
		}
	})

	t.Run("mixed split update propagates template action", func(t *testing.T) {
		ctx := baseContext()
		ctx.ParametersDef = &parametersv1alpha1.ParametersDefinitionSpec{
			DynamicParameters:     []string{"binlog_expire_logs_seconds"},
			MergeReloadAndRestart: ptr.To(false),
		}
		config := &ctx.ClusterComponent.Configs[0]

		applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"binlog_expire_logs_seconds": ptr.To("432000")}, true)

		if config.Reconfigure == nil || !*config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be true for split mixed update")
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected template reconfigure to use default action")
		}
		if len(config.ReconfigureArgs) != 1 || config.ReconfigureArgs[0][0] != "binlog_expire_logs_seconds" || config.ReconfigureArgs[0][1] != "432000" {
			t.Fatalf("unexpected reconfigure args: %v", config.ReconfigureArgs)
		}
		if config.Restart == nil || !*config.Restart {
			t.Fatalf("expected restart to remain true")
		}
	})

	t.Run("mixed merged update clears template action", func(t *testing.T) {
		ctx := baseContext()
		ctx.ParametersDef = &parametersv1alpha1.ParametersDefinitionSpec{
			DynamicParameters:     []string{"binlog_expire_logs_seconds"},
			MergeReloadAndRestart: ptr.To(true),
		}
		config := &ctx.ClusterComponent.Configs[0]

		applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"binlog_expire_logs_seconds": ptr.To("432000")}, true)

		if config.Reconfigure == nil || *config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be false when restart absorbs mixed update")
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected reconfigure action to be nil when restart absorbs mixed update")
		}
		if config.Restart == nil || !*config.Restart {
			t.Fatalf("expected restart to remain true")
		}
	})
}

func TestApplyChangesToClusterTemplateReconfigureWithNonExecAction(t *testing.T) {
	newContext := func() Context {
		return Context{
			ConfigTemplate: appsv1.ComponentFileTemplate{
				Name: "my.cnf",
				Reconfigure: &appsv1.Action{
					HTTP: &appsv1.HTTPAction{Port: "8080", Path: "/reload"},
				},
			},
			ConfigHash:       ptr.To("hash"),
			ClusterComponent: &appsv1.ClusterComponentSpec{Replicas: 1},
			ParametersDef: &parametersv1alpha1.ParametersDefinitionSpec{
				DynamicParameters: []string{"maxmemory"},
			},
		}
	}

	t.Run("rejects direct reload", func(t *testing.T) {
		originalHash := "old-hash"
		ctx := newContext()
		config := &appsv1.ClusterComponentConfig{
			Name:       ptr.To("my.cnf"),
			ConfigHash: ptr.To(originalHash),
		}

		status := applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"maxmemory": ptr.To("1gb")}, false)

		if status.Status != StatusFailed {
			t.Fatalf("expected status %q, got %q", StatusFailed, status.Status)
		}
		if status.Reason != "parameter update reconfigure currently supports only exec actions" {
			t.Fatalf("unexpected status reason: %s", status.Reason)
		}
		if config.ConfigHash == nil || *config.ConfigHash != originalHash {
			t.Fatalf("expected config hash to stay unchanged, got %v", config.ConfigHash)
		}
		if config.Reconfigure != nil {
			t.Fatalf("expected reconfigure intent not to be written, got %v", config.Reconfigure)
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected reconfigure action to stay nil")
		}
		if config.ReconfigureArgs != nil {
			t.Fatalf("expected reconfigure args not to be written, got %v", config.ReconfigureArgs)
		}
	})

	t.Run("rejects reload-before-restart", func(t *testing.T) {
		ctx := newContext()
		ctx.ParametersDef.ReloadStaticParamsBeforeRestart = ptr.To(true)
		config := &appsv1.ClusterComponentConfig{Name: ptr.To("my.cnf")}

		status := applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"maxmemory": ptr.To("1gb")}, true)

		if status.Status != StatusFailed {
			t.Fatalf("expected status %q, got %q", StatusFailed, status.Status)
		}
		if config.Reconfigure != nil {
			t.Fatalf("expected reconfigure intent not to be written, got %v", config.Reconfigure)
		}
		if config.ReconfigureArgs != nil {
			t.Fatalf("expected reconfigure args not to be written, got %v", config.ReconfigureArgs)
		}
	})

	t.Run("allows restart to absorb reload", func(t *testing.T) {
		ctx := newContext()
		ctx.ParametersDef.MergeReloadAndRestart = ptr.To(true)
		config := &appsv1.ClusterComponentConfig{Name: ptr.To("my.cnf")}

		status := applyChanges(ctx, config, parametersv1alpha1.ComponentParameters{"maxmemory": ptr.To("1gb")}, true)

		if status.Status != StatusRetry {
			t.Fatalf("expected status %q, got %q", StatusRetry, status.Status)
		}
		if config.Reconfigure == nil || *config.Reconfigure {
			t.Fatalf("expected reconfigure intent to be false when restart absorbs reload")
		}
		if config.ReconfigureAction != nil {
			t.Fatalf("expected reconfigure action to stay nil")
		}
		if config.ReconfigureArgs != nil {
			t.Fatalf("expected reconfigure args not to be written, got %v", config.ReconfigureArgs)
		}
		if config.Restart == nil || !*config.Restart {
			t.Fatalf("expected restart to remain true")
		}
	})
}

func TestSubmitConfigurationTarget(t *testing.T) {
	for _, shard := range []bool{false, true} {
		t.Run(fmt.Sprintf("shard=%t", shard), func(t *testing.T) {
			ctx := Context{
				ConfigTemplate: appsv1.ComponentFileTemplate{Name: "config"}, ConfigMapName: "current-source", ConfigHash: ptr.To("new-hash"),
				ClusterComponent: &appsv1.ClusterComponentSpec{Replicas: 9},
				Component:        &appsv1.Component{Spec: appsv1.ComponentSpec{Replicas: 2}},
			}
			if shard {
				ctx.Component.Labels = map[string]string{constant.KBAppShardingNameLabelKey: "shard"}
			}
			status, err := submit(ctx, nil, true)
			if err != nil || status.Status != StatusRetry {
				t.Fatalf("submit failed: status=%#v err=%v", status, err)
			}
			configs, replicas := ctx.ClusterComponent.Configs, int32(9)
			if shard {
				configs, replicas = ctx.Component.Spec.Configs, 2
				if len(ctx.ClusterComponent.Configs) != 0 {
					t.Fatal("shard updated shared template")
				}
			} else if len(ctx.Component.Spec.Configs) != 0 {
				t.Fatal("ordinary component bypassed Cluster")
			}
			if len(configs) != 1 || ptr.Deref(configs[0].ConfigHash, "") != "new-hash" || status.ExpectedCount != replicas {
				t.Fatalf("incorrect configuration target: configs=%#v status=%#v", configs, status)
			}
			if shard && (configs[0].ConfigMap == nil || configs[0].ConfigMap.Name != "current-source") {
				t.Fatal("shard ConfigMap source is missing")
			}
			if !shard && configs[0].ConfigMap != nil {
				t.Fatal("ordinary submit populated ConfigMap source on Cluster")
			}
		})
	}
}

func TestSubmitRejectsChangedConfigurationSource(t *testing.T) {
	for _, shard := range []bool{false, true} {
		for _, parentChanged := range []bool{false, true} {
			t.Run(fmt.Sprintf("shard=%t parentChanged=%t", shard, parentChanged), func(t *testing.T) {
				ctx := Context{
					ConfigTemplate: appsv1.ComponentFileTemplate{Name: "config"}, ConfigMapName: "old-source", ConfigHash: ptr.To("old-task-hash"),
					ClusterComponent: &appsv1.ClusterComponentSpec{Replicas: 9},
					Component:        &appsv1.Component{Spec: appsv1.ComponentSpec{Replicas: 2}},
				}
				if shard {
					ctx.Component.Labels = map[string]string{constant.KBAppShardingNameLabelKey: "shard"}
				}
				config := appsv1.ClusterComponentConfig{Name: ptr.To("config"), ConfigHash: ptr.To("new-source-hash"),
					ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "new-source"}}},
				}
				if shard && !parentChanged {
					config.ConfigHash = ctx.ConfigHash
				}
				if parentChanged {
					ctx.ClusterComponent.Configs = []appsv1.ClusterComponentConfig{config}
				} else {
					ctx.Component.Spec.Configs = []appsv1.ClusterComponentConfig{config}
				}
				beforeParent, beforeComponent := ctx.ClusterComponent.DeepCopy(), ctx.Component.DeepCopy()
				status, err := submit(ctx, nil, true)
				if err == nil || status.Status != StatusFailedAndRetry {
					t.Fatalf("old ConfigMap task accepted changed source: status=%#v err=%v", status, err)
				}
				if !reflect.DeepEqual(ctx.ClusterComponent, beforeParent) || !reflect.DeepEqual(ctx.Component, beforeComponent) {
					t.Fatal("source rejection mutated configuration target")
				}
			})
		}
	}
}
