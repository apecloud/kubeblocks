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

package parameters

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/go-logr/logr"
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/controllers/parameters/reconfigure"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/render"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/operations"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testparameters "github.com/apecloud/kubeblocks/pkg/testutil/parameters"
)

var _ = Describe("Reconfigure Controller", func() {
	BeforeEach(cleanEnv)

	AfterEach(cleanEnv)

	Context("reconfigure policy", func() {
		It("classifies reload action predicates", func() {
			Expect(isValidReloadPolicy(parametersv1alpha1.ReloadAction{})).Should(BeFalse())
			Expect(isValidReloadPolicy(parametersv1alpha1.ReloadAction{
				AutoTrigger: &parametersv1alpha1.AutoTrigger{ProcessName: "mysql"},
			})).Should(BeTrue())
			Expect(isValidReloadPolicy(parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{Command: []string{"reload"}},
			})).Should(BeTrue())

			Expect(isAutoReload(nil)).Should(BeFalse())
			Expect(isAutoReload(&parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{Command: []string{"reload"}},
			})).Should(BeFalse())
			Expect(isAutoReload(&parametersv1alpha1.ReloadAction{
				AutoTrigger: &parametersv1alpha1.AutoTrigger{ProcessName: "mysql"},
			})).Should(BeTrue())
		})

		It("enables sync shell triggers only for synchronous shell actions", func() {
			reconciler := &ReconfigureReconciler{}
			Expect(reconciler.enableSyncTrigger(nil)).Should(BeFalse())
			Expect(reconciler.enableSyncTrigger(&parametersv1alpha1.ReloadAction{
				AutoTrigger: &parametersv1alpha1.AutoTrigger{ProcessName: "mysql"},
			})).Should(BeFalse())
			Expect(reconciler.enableSyncTrigger(&parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{Command: []string{"reload"}},
			})).Should(BeFalse())
			Expect(reconciler.enableSyncTrigger(&parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{Command: []string{"reload"}, Sync: ptr.To(false)},
			})).Should(BeFalse())
			Expect(reconciler.enableSyncTrigger(&parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{Command: []string{"reload"}, Sync: ptr.To(true)},
			})).Should(BeTrue())
		})

		It("builds reload tasks with resolved config context", func() {
			configHashData := map[string]string{
				testparameters.MysqlConfigFile: "max_connections=100",
			}
			configMap := &corev1.ConfigMap{
				Data: configHashData,
			}
			configMap.Name = "reload-config"
			cluster := &appsv1.Cluster{}
			componentSpec := &appsv1.ClusterComponentSpec{Name: defaultCompName}
			comp := &appsv1.Component{}
			its := &workloads.InstanceSet{}
			templateSpec := &appsv1.ComponentFileTemplate{
				Name: configSpecName,
			}
			configDesc := &parametersv1alpha1.ComponentConfigDescription{
				Name: testparameters.MysqlConfigFile,
			}
			pd := &parametersv1alpha1.ParametersDefinition{
				Spec: parametersv1alpha1.ParametersDefinitionSpec{
					DynamicParameters: []string{"max_connections"},
				},
			}
			patch := &parameterscore.ConfigPatchInfo{
				UpdateConfig: map[string][]byte{
					testparameters.MysqlConfigFile: []byte(`{"max_connections":"200"}`),
				},
			}
			rctx := &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{
						ComponentName: defaultCompName,
					},
					ConfigMapObj:  configMap,
					ClusterObj:    cluster,
					ClusterComObj: componentSpec,
					ComponentObj:  comp,
				},
				its:       its,
				configMap: configMap,
			}

			task := (&ReconfigureReconciler{}).buildReloadTask(
				reconfigure.SyncDynamicReloadPolicy,
				templateSpec,
				rctx,
				pd,
				configDesc,
				patch,
			)

			Expect(task.Policy).Should(Equal(reconfigure.SyncDynamicReloadPolicy))
			Expect(task.Ctx.ConfigMapName).Should(Equal(configMap.Name))
			Expect(task.Ctx.ConfigTemplate).Should(Equal(*templateSpec))
			Expect(task.Ctx.ConfigHash).ShouldNot(BeNil())
			Expect(*task.Ctx.ConfigHash).Should(Equal(*computeTargetConfigHash(nil, configHashData)))
			Expect(task.Ctx.Cluster).Should(BeIdenticalTo(cluster))
			Expect(task.Ctx.ClusterComponent).Should(BeIdenticalTo(componentSpec))
			Expect(task.Ctx.Component).Should(BeIdenticalTo(comp))
			Expect(task.Ctx.ITS).Should(BeIdenticalTo(its))
			Expect(task.Ctx.ConfigDescription).Should(BeIdenticalTo(configDesc))
			Expect(task.Ctx.ParametersDef).Should(BeIdenticalTo(&pd.Spec))
			Expect(task.Ctx.Patch).Should(BeIdenticalTo(patch))
		})

		It("falls back to restart tasks when reload tasks are not applicable", func() {
			reconciler := &ReconfigureReconciler{}
			templateSpec := &appsv1.ComponentFileTemplate{Name: configSpecName}
			rctx := &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{},
				},
				configMap: &corev1.ConfigMap{
					Data: map[string]string{testparameters.MysqlConfigFile: "max_connections=100"},
				},
				configDescs: []parametersv1alpha1.ComponentConfigDescription{{
					Name: testparameters.MysqlConfigFile,
					FileFormatConfig: &parametersv1alpha1.FileFormatConfig{
						Format: parametersv1alpha1.Ini,
						FormatterAction: parametersv1alpha1.FormatterAction{
							IniConfig: &parametersv1alpha1.IniConfig{SectionName: "mysqld"},
						},
					},
				}},
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{},
			}

			tasks, err := reconciler.buildReconfigureTasks(templateSpec, rctx, nil, false)
			Expect(err).Should(Succeed())
			Expect(tasks).Should(HaveLen(1))
			Expect(tasks[0].Policy).Should(Equal(reconfigure.RestartPolicy))

			tasks, err = reconciler.buildReconfigureTasks(templateSpec, rctx, &parameterscore.ConfigPatchInfo{
				UpdateConfig: map[string][]byte{
					testparameters.MysqlConfigFile: []byte(`{"mysqld":{"max_connections":"200"}}`),
				},
			}, false)
			Expect(err).Should(Succeed())
			Expect(tasks).Should(HaveLen(1))
			Expect(tasks[0].Policy).Should(Equal(reconfigure.RestartPolicy))
		})

		It("builds dynamic reload tasks from supported config patches", func() {
			reconciler := &ReconfigureReconciler{}
			templateSpec := &appsv1.ComponentFileTemplate{
				Name: configSpecName,
				Reconfigure: &appsv1.Action{
					Exec: &appsv1.ExecAction{Command: []string{"reload"}},
				},
			}
			rctx := &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{},
				},
				configMap: &corev1.ConfigMap{
					Data: map[string]string{testparameters.MysqlConfigFile: "max_connections=100"},
				},
				configDescs: []parametersv1alpha1.ComponentConfigDescription{{
					Name: testparameters.MysqlConfigFile,
					FileFormatConfig: &parametersv1alpha1.FileFormatConfig{
						Format: parametersv1alpha1.Ini,
						FormatterAction: parametersv1alpha1.FormatterAction{
							IniConfig: &parametersv1alpha1.IniConfig{SectionName: "mysqld"},
						},
					},
				}},
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					testparameters.MysqlConfigFile: {
						Spec: parametersv1alpha1.ParametersDefinitionSpec{
							DynamicParameters: []string{"max_connections"},
						},
					},
				},
			}

			tasks, err := reconciler.buildReconfigureTasks(templateSpec, rctx, &parameterscore.ConfigPatchInfo{
				IsModify: true,
				UpdateConfig: map[string][]byte{
					testparameters.MysqlConfigFile: []byte(`{"mysqld":{"max_connections":"200"}}`),
				},
			}, false)
			Expect(err).Should(Succeed())
			Expect(tasks).Should(HaveLen(1))
			Expect(tasks[0].Policy).Should(Equal(reconfigure.SyncDynamicReloadPolicy))
			Expect(tasks[0].Ctx.ReloadParameters).To(HaveKeyWithValue("max_connections", HaveValue(Equal("200"))))
			Expect(tasks[0].Ctx.ConfigData).To(HaveKey(testparameters.MysqlConfigFile))

			By("honoring the addon restart policy when the only dynamic change is removal")
			patch := &parameterscore.ConfigPatchInfo{IsModify: true, UpdateConfig: map[string][]byte{
				testparameters.MysqlConfigFile: []byte(`{"mysqld":{"max_connections":null,"static_option":"ON"}}`),
			}}
			for _, merge := range []bool{true, false} {
				rctx.parametersDefs[testparameters.MysqlConfigFile].Spec.MergeReloadAndRestart = ptr.To(merge)
				tasks, err := reconciler.buildReconfigureTasks(templateSpec, rctx, patch, false)
				Expect(err).ToNot(HaveOccurred())
				Expect(tasks).To(HaveLen(1))
				tasks[0].Ctx.ClusterComponent = &appsv1.ClusterComponentSpec{Replicas: 1}
				_, err = tasks[0].Reconfigure()
				Expect(err).ToNot(HaveOccurred())
				target := tasks[0].Ctx.ClusterComponent.Configs[0]
				Expect(target.Restart).To(HaveValue(BeTrue()))
				if merge {
					Expect(target.ReconfigureArgs).To(BeEmpty())
				} else {
					Expect(target.ReconfigureArgs).To(Equal([][]string{{"max_connections"}}))
				}
			}

			By("restarting for a static deletion and forwarding it only when requested")
			patch.UpdateConfig[testparameters.MysqlConfigFile] = []byte(`{"mysqld":{"static_option":null}}`)
			pd := &rctx.parametersDefs[testparameters.MysqlConfigFile].Spec
			pd.MergeReloadAndRestart = nil
			for _, reloadStatic := range []bool{true, false} {
				pd.ReloadStaticParamsBeforeRestart = ptr.To(reloadStatic)
				tasks, err := reconciler.buildReconfigureTasks(templateSpec, rctx, patch, false)
				Expect(err).ToNot(HaveOccurred())
				Expect(tasks).To(HaveLen(1))
				tasks[0].Ctx.ClusterComponent = &appsv1.ClusterComponentSpec{Replicas: 1}
				_, err = tasks[0].Reconfigure()
				Expect(err).ToNot(HaveOccurred())
				target := tasks[0].Ctx.ClusterComponent.Configs[0]
				Expect(target.Restart).To(HaveValue(BeTrue()))
				Expect(target.Reconfigure).To(HaveValue(Equal(reloadStatic)))
				if reloadStatic {
					Expect(target.ReconfigureArgs).To(Equal([][]string{{"static_option"}}))
				} else {
					Expect(target.ReconfigureArgs).To(BeEmpty())
				}
			}

			By("rejecting conflicting changes explicitly supplied by two files")
			other := rctx.configDescs[0]
			other.Name = "extra.cnf"
			rctx.configDescs = append(rctx.configDescs, other)
			rctx.parametersDefs[other.Name] = rctx.parametersDefs[testparameters.MysqlConfigFile].DeepCopy()
			patch.UpdateConfig[testparameters.MysqlConfigFile] = []byte(`{"mysqld":{"max_connections":"100"}}`)
			for _, value := range []string{`"200"`, "null"} {
				patch.UpdateConfig[other.Name] = []byte(fmt.Sprintf(`{"mysqld":{"max_connections":%s}}`, value))
				_, err := reconciler.buildReconfigureTasks(templateSpec, rctx, patch, false)
				Expect(err).To(MatchError(ContainSubstring(`conflicting reload values for parameter "max_connections"`)))
			}
		})

		It("applies failed result options", func() {
			status := reconfigure.Status{
				Status:        reconfigure.StatusFailed,
				Reason:        "original",
				ExpectedCount: 2,
				SucceedCount:  1,
			}

			retryResult := reconciled(status, string(reconfigure.SyncDynamicReloadPolicy), parametersv1alpha1.CFailedPhase, withFailed(nil, true))
			Expect(retryResult.Retry).Should(BeTrue())
			Expect(retryResult.Failed).Should(BeFalse())
			Expect(retryResult.Message).Should(Equal("original"))

			pauseResult := reconciled(status, string(reconfigure.SyncDynamicReloadPolicy), parametersv1alpha1.CFailedAndPausePhase, withFailed(errors.New("reload failed"), false))
			Expect(pauseResult.Retry).Should(BeFalse())
			Expect(pauseResult.Failed).Should(BeTrue())
			Expect(pauseResult.Message).Should(Equal("reload failed"))
		})
	})

	It("publishes a dynamic removal and refreshes the paused result from InstanceSet status", func() {
		_, cluster, comp, _, its := mockReconcileResource(func(_ *corev1.ConfigMap, def *appsv1.ComponentDefinition) {
			Expect(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(def), func(d *appsv1.ComponentDefinition) {
				d.Spec.Configs[0].Reconfigure = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}
			})()).To(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, client.ObjectKey{Name: paramsDefName}, func(pd *parametersv1alpha1.ParametersDefinition) {
				pd.Spec.ReloadAction = nil
				pd.Spec.DynamicParameters = []string{"general_log"}
			})()).To(Succeed())
		})
		key := client.ObjectKey{Namespace: comp.Namespace, Name: parameterscore.GenerateComponentConfigurationName(cluster.Name, defaultCompName)}
		Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
			g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CFinishedPhase))
		})).Should(Succeed())
		Eventually(testapps.GetAndChangeObj(&testCtx, key, func(cp *parametersv1alpha1.ComponentParameter) {
			cp.Spec.Desired = &parametersv1alpha1.ParameterInputs{Updates: []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "general_log"}}}
		})).Should(Succeed())
		var target appsv1.ClusterComponentConfig
		Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(cluster), func(g Gomega, c *appsv1.Cluster) {
			target = c.Spec.ComponentSpecs[0].Configs[0]
			g.Expect(target.ReconfigureArgs).To(Equal([][]string{{"general_log"}}))
			g.Expect(target.Reconfigure).To(HaveValue(BeTrue()))
			g.Expect(target.Restart).To(HaveValue(BeFalse()))
		})).Should(Succeed())
		itsKey := client.ObjectKeyFromObject(its)
		Expect(testapps.GetAndChangeObj(&testCtx, itsKey, func(o *workloads.InstanceSet) {
			o.Spec.Configs = []workloads.ConfigTemplate{{
				Name: configSpecName, ConfigHash: target.ConfigHash, ReconfigureArgs: target.ReconfigureArgs, Parameters: target.Variables,
				Reconfigure: &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}},
			}}
		})()).To(Succeed())
		report := func(result workloads.ReconfigureResult, want, diagnostic string) {
			GinkgoHelper()
			Expect(testapps.GetAndChangeObjStatus(&testCtx, itsKey, func(o *workloads.InstanceSet) {
				o.Status.ObservedGeneration = o.Generation
				o.Status.Replicas = 1
				o.Status.InstanceStatus = []workloads.InstanceStatus{{
					PodName: its.Name + "-0",
					Configs: []workloads.InstanceConfigStatus{{
						Name:        configSpecName,
						Reconfigure: &workloads.ReconfigureStatus{ConfigHash: *target.ConfigHash, Result: result, Message: diagnostic},
					}},
				}}
			})()).To(Succeed())
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
				g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CFailedAndPausePhase))
				g.Expect(cp.Status.Message).To(ContainSubstring(its.Name + "-0"))
				g.Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
				item := cp.Status.ConfigurationItemStatus[0]
				g.Expect(item.Phase).To(Equal(parametersv1alpha1.CFailedAndPausePhase))
				g.Expect(item.UpdateRevision).To(Equal(fmt.Sprint(cp.Generation)))
				g.Expect(item.ReconcileDetail.CurrentRevision).To(Equal(item.UpdateRevision))
				g.Expect(item.ReconcileDetail.ExecResult).To(Equal(want))
				g.Expect(item.ReconcileDetail.ErrMessage).To(ContainSubstring(diagnostic))
				g.Expect(cp.Status.Message).To(Equal(item.ReconcileDetail.ErrMessage))
				g.Expect(configItemFailureMessage(&item, "")).To(Equal(item.ReconcileDetail.ErrMessage))
			})).Should(Succeed())
		}
		report(workloads.ReconfigureFailed, parametersv1alpha1.ExecResultActionFailed, "general_log: removal rejected")
		By("refreshing a diagnostic even when the execution result does not change")
		report(workloads.ReconfigureFailed, parametersv1alpha1.ExecResultActionFailed, "general_log: permission denied")
		report(workloads.ReconfigureUnknown, parametersv1alpha1.ExecResultOutcomeUnknown, "general_log: connection lost")

		By("clearing the override and applying the concrete template value")
		Eventually(testapps.GetAndChangeObj(&testCtx, key, func(cp *parametersv1alpha1.ComponentParameter) {
			cp.Spec.Desired = nil
		})).Should(Succeed())
		Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(cluster), func(g Gomega, c *appsv1.Cluster) {
			restored := c.Spec.ComponentSpecs[0].Configs[0]
			g.Expect(restored.ConfigHash).NotTo(Equal(target.ConfigHash))
			g.Expect(restored.ReconfigureArgs).To(Equal([][]string{{"general_log", "0"}}))
			g.Expect(restored.Restart).To(HaveValue(BeFalse()))
		})).Should(Succeed())
		Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
			g.Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
			g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CRunningPhase))
			g.Expect(cp.Status.Message).To(BeEmpty())
			if detail := cp.Status.ConfigurationItemStatus[0].ReconcileDetail; detail != nil {
				g.Expect(detail.ErrMessage).NotTo(ContainSubstring("general_log"))
			}
		})).Should(Succeed())
	})

	Context("reconfigure", func() {
		var (
			configmap                    *corev1.ConfigMap
			clusterObj                   *appsv1.Cluster
			synthesizedComp              *component.SynthesizedComponent
			clusterKey, compParameterKey types.NamespacedName
		)

		BeforeEach(func() {
			configmap, clusterObj, _, synthesizedComp, _ = mockReconcileResource()

			clusterKey = client.ObjectKeyFromObject(clusterObj)

			compParameterKey = types.NamespacedName{
				Namespace: synthesizedComp.Namespace,
				Name:      parameterscore.GenerateComponentConfigurationName(synthesizedComp.ClusterName, synthesizedComp.Name),
			}
			Eventually(testapps.CheckObj(&testCtx, compParameterKey, func(g Gomega, compParameter *parametersv1alpha1.ComponentParameter) {
				g.Expect(compParameter.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
				g.Expect(compParameter.Status.ObservedGeneration).Should(BeEquivalentTo(int64(2)))
			})).Should(Succeed())
		})

		It("compute config hash", func() {
			By("compute hash for initial configuration")
			initialHash := computeTargetConfigHash(nil, configmap.Data)
			Expect(initialHash).NotTo(BeNil())
			Expect(*initialHash).NotTo(BeEmpty())

			By("compute hash again for same data should give same result")
			sameHash := computeTargetConfigHash(nil, configmap.Data)
			Expect(sameHash).NotTo(BeNil())
			Expect(*sameHash).To(Equal(*initialHash))

			By("compute hash for different data should give different result")
			modifiedData := make(map[string]string)
			for k, v := range configmap.Data {
				modifiedData[k] = v
			}
			modifiedData["new_key"] = "new_value"
			differentHash := computeTargetConfigHash(nil, modifiedData)
			Expect(differentHash).NotTo(BeNil())
			Expect(*differentHash).NotTo(BeEmpty())
			Expect(*differentHash).NotTo(Equal(*initialHash))
		})

		It("submit changes to cluster", func() {
			By("submit changes through component parameter")
			Eventually(testapps.GetAndChangeObj(&testCtx, compParameterKey, func(compParameter *parametersv1alpha1.ComponentParameter) {
				compParameter.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"innodb_buffer_pool_size": ptr.To("1073741824"),
						"max_connections":         ptr.To("100"),
					},
				}
			})).Should(Succeed())

			expectedHash := waitRenderedConfigHash(
				testCtx.DefaultNamespace, synthesizedComp.ClusterName, synthesizedComp.Name, configSpecName,
				"innodb_buffer_pool_size=1073741824", "max_connections=100",
			)

			By("verify changes submit to cluster")
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				g.Expect(cluster.Spec.GetComponentByName(defaultCompName).Configs).Should(HaveLen(1))
				for _, comp := range cluster.Spec.ComponentSpecs {
					for _, config := range comp.Configs {
						g.Expect(config.Variables).Should(BeNil())
						g.Expect(config.ConfigHash).ShouldNot(BeNil())
						g.Expect(*config.ConfigHash).Should(Equal(expectedHash))
						g.Expect(config.Restart).ShouldNot(BeNil())
						g.Expect(*config.Restart).Should(BeTrue())
						g.Expect(config.Reconfigure).ShouldNot(BeNil())
						g.Expect(*config.Reconfigure).Should(BeFalse())
						g.Expect(config.ReconfigureAction).Should(BeNil())
					}
				}
			})).Should(Succeed())
		})

		It("restart", func() {
			By("mock parameters definition")
			pdKey := types.NamespacedName{
				Namespace: "",
				Name:      paramsDefName,
			}
			Expect(testapps.GetAndChangeObj(&testCtx, pdKey, func(pd *parametersv1alpha1.ParametersDefinition) {
				pd.Spec.ReloadAction = nil // restart
			})()).Should(Succeed())

			By("submit changes through component parameter")
			Eventually(testapps.GetAndChangeObj(&testCtx, compParameterKey, func(compParameter *parametersv1alpha1.ComponentParameter) {
				compParameter.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"innodb_buffer_pool_size": ptr.To("1073741824"),
						"max_connections":         ptr.To("100"),
					},
				}
			})).Should(Succeed())

			expectedHash := waitRenderedConfigHash(
				testCtx.DefaultNamespace, synthesizedComp.ClusterName, synthesizedComp.Name, configSpecName,
				"innodb_buffer_pool_size=1073741824", "max_connections=100",
			)

			By("verify changes submit to cluster")
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, cluster *appsv1.Cluster) {
				g.Expect(cluster.Spec.GetComponentByName(defaultCompName).Configs).Should(HaveLen(1))
				for _, comp := range cluster.Spec.ComponentSpecs {
					for _, config := range comp.Configs {
						g.Expect(config.Variables).Should(BeNil())
						g.Expect(config.ConfigHash).ShouldNot(BeNil())
						g.Expect(*config.ConfigHash).Should(Equal(expectedHash))
						g.Expect(config.Restart).ShouldNot(BeNil())
						g.Expect(*config.Restart).Should(BeTrue())
						g.Expect(config.Reconfigure).ShouldNot(BeNil())
						g.Expect(*config.Reconfigure).Should(BeFalse())
						g.Expect(config.ReconfigureAction).Should(BeNil())
					}
				}
			})).Should(Succeed())
		})

		It("keeps changed shard config targets and completion independent", func() {
			pdKey := client.ObjectKey{Name: paramsDefName}
			Expect(testapps.GetAndChangeObj(&testCtx, pdKey, func(pd *parametersv1alpha1.ParametersDefinition) {
				pd.Spec.ReloadAction = nil
				pd.Spec.DynamicParameters = []string{"max_connections"}
			})()).Should(Succeed())
			definition := &appsv1.ComponentDefinition{}
			Expect(k8sClient.Get(ctx, client.ObjectKey{Name: synthesizedComp.CompDefName}, definition)).Should(Succeed())
			configSpec := definition.Spec.Configs[0].DeepCopy()
			configSpec.Reconfigure = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}
			oldData, err := json.Marshal(map[string]string{testparameters.MysqlConfigFile: "[mysqld]\nmax_connections=100\n"})
			Expect(err).Should(Succeed())
			recorder := record.NewFakeRecorder(20)
			reconciler := &ReconfigureReconciler{Client: k8sClient, Recorder: recorder}
			reqCtx := intctrlutil.RequestCtx{Ctx: ctx, Log: logr.Discard(), Recorder: recorder}
			components := make([]*appsv1.Component, 2)
			sets := make([]*workloads.InstanceSet, 2)
			configMaps := make([]*corev1.ConfigMap, 2)
			hashes := make([]string, 2)
			checksums := make([]string, 2)
			for i := range components {
				name := fmt.Sprintf("%s-%c", shardingCompName, 'a'+i)
				fullName := constant.GenerateClusterComponentName(clusterObj.Name, name)
				components[i] = testapps.NewComponentFactory(clusterObj.Namespace, fullName, definition.Name).
					AddLabels(constant.KBAppShardingNameLabelKey, shardingCompName).
					SetReplicas(int32(i + 1)).Create(&testCtx).GetObject()
				sets[i] = mockCreateITSObject(clusterObj.Namespace, fullName, clusterObj.Name, name)
				configMaps[i] = testparameters.NewComponentTemplateFactory(
					parameterscore.GetComponentCfgName(clusterObj.Name, name, configSpecName), clusterObj.Namespace).
					AddLabels(constant.AppInstanceLabelKey, clusterObj.Name, constant.KBAppComponentLabelKey, name).
					AddAnnotations(constant.ConfigurationRevision, "2", constant.LastAppliedConfigAnnotationKey, string(oldData)).
					Create(&testCtx).GetObject()
				configMaps[i].Data = map[string]string{testparameters.MysqlConfigFile: fmt.Sprintf("[mysqld]\nmax_connections=%d\n", 200+i*100)}
				Expect(k8sClient.Update(ctx, configMaps[i])).Should(Succeed())
				hashes[i] = *computeTargetConfigHash(nil, configMaps[i].Data)
				rctx, err := initReconcileContext(reqCtx, k8sClient, configMaps[i])
				Expect(err).Should(Succeed())
				Expect(rctx.initRuntime()).Should(Succeed())
				_, err = reconciler.sync(rctx, configSpec, false)
				Expect(err).Should(Succeed())
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(components[i]), components[i])).Should(Succeed())
				Expect(components[i].Spec.Configs).Should(HaveLen(1))
				target := components[i].Spec.Configs[0]
				Expect(target.ConfigMap.Name).Should(Equal(configMaps[i].Name))
				Expect(target.ConfigHash).Should(HaveValue(Equal(hashes[i])))
				Expect(target.Restart).Should(HaveValue(BeFalse()))
				Expect(target.Reconfigure).Should(HaveValue(BeTrue()))
				Expect(target.ReconfigureAction).Should(BeNil())
				Expect(target.ReconfigureArgs).Should(Equal([][]string{{"max_connections", fmt.Sprint(200 + i*100)}}))
				Expect(target.Variables).Should(HaveKey("KB_CONFIG_FILES_UPDATED"))
				checksums[i] = target.Variables["KB_CONFIG_FILES_UPDATED"]
			}
			Expect(hashes[0]).ShouldNot(Equal(hashes[1]))
			Expect(checksums[0]).ShouldNot(Equal(checksums[1]))
			currentCluster := &appsv1.Cluster{}
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(clusterObj), currentCluster)).Should(Succeed())
			Expect(currentCluster.Spec).Should(Equal(clusterObj.Spec))

			observe := func(index int, observedHashes ...string) {
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(sets[index]), sets[index])).Should(Succeed())
				target := components[index].Spec.Configs[0]
				sets[index].Spec.Configs = []workloads.ConfigTemplate{{Name: configSpecName, ConfigHash: target.ConfigHash, Reconfigure: configSpec.Reconfigure, ReconfigureArgs: target.ReconfigureArgs, Parameters: target.Variables}}
				Expect(k8sClient.Update(ctx, sets[index])).Should(Succeed())
				sets[index].Status.ObservedGeneration = sets[index].Generation
				sets[index].Status.InstanceStatus = nil
				for ordinal, hash := range observedHashes {
					sets[index].Status.InstanceStatus = append(sets[index].Status.InstanceStatus, workloads.InstanceStatus{
						PodName:  fmt.Sprintf("%s-%d", sets[index].Name, ordinal),
						UpToDate: hash == hashes[index],
						Configs:  []workloads.InstanceConfigStatus{{Name: configSpecName, ConfigHash: ptr.To(hash)}},
					})
				}
				Expect(k8sClient.Status().Update(ctx, sets[index])).Should(Succeed())
			}
			reconcilePhase := func(index int, phase parametersv1alpha1.ParameterPhase, count int32) {
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(configMaps[index]), configMaps[index])).Should(Succeed())
				rctx, err := initReconcileContext(reqCtx, k8sClient, configMaps[index])
				Expect(err).Should(Succeed())
				Expect(rctx.initRuntime()).Should(Succeed())
				_, err = reconciler.sync(rctx, configSpec, false)
				Expect(err).Should(Succeed())
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(configMaps[index]), configMaps[index])).Should(Succeed())
				result := parseResult(configMaps[index].Annotations[parameterscore.GenerateRevisionPhaseKey("2")], "2")
				Expect(result.Phase).Should(Equal(phase))
				Expect(result.SucceedCount).Should(Equal(count))
				Expect(result.ExpectedCount).Should(Equal(components[index].Spec.Replicas))
			}
			observe(0, hashes[0])
			observe(1, hashes[0], hashes[1])
			reconcilePhase(0, parametersv1alpha1.CFinishedPhase, 1)
			reconcilePhase(1, parametersv1alpha1.CUpgradingPhase, 1)
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(configMaps[0]), configMaps[0])).Should(Succeed())
			Expect(parseResult(configMaps[0].Annotations[parameterscore.GenerateRevisionPhaseKey("2")], "2").Phase).
				Should(Equal(parametersv1alpha1.CFinishedPhase))
			observe(1, hashes[1], hashes[1])
			reconcilePhase(1, parametersv1alpha1.CFinishedPhase, 2)
		})
	})

	Context("restored configuration target recovery", func() {
		for _, tc := range []struct {
			name, restored string
			recover        bool
			conflict       bool
			newRevision    bool
			finished       bool
			stopped        bool
			noRuntime      bool
			unbound        bool
			foreign        bool
			foreignActual  bool
			currentActual  bool
			replicas       int32
		}{
			{name: "restored content", restored: "enabled=ON\n", recover: true},
			{name: "same name from different source semantic no-op", restored: "# other source\nenabled=ON\n", foreign: true},
			{name: "restored unbound source", restored: "enabled=ON\n", recover: true, unbound: true},
			{name: "ordinary component replica override", restored: "enabled=ON\n", recover: true, replicas: 2},
			{name: "completed ordinary target stale while actual component hash is current", restored: "enabled=ON\n", recover: true, finished: true, currentActual: true},
			{name: "unbound ordinary target from different actual source", restored: "# other source\nenabled=ON\n", foreignActual: true},
			{name: "restored semantics", restored: "# restored\nenabled=ON\n", recover: true},
			{name: "stable formatting change", restored: "# reformatted\nenabled=ON\n"},
			{name: "cluster conflict", restored: "enabled=ON\n", recover: true, conflict: true},
			{name: "newer revision", restored: "# restored\nenabled=ON\n", recover: true, newRevision: true},
			{name: "completed stopped configuration", restored: "enabled=ON\n", finished: true, stopped: true, noRuntime: true},
			{name: "completed unavailable configuration", restored: "enabled=ON\n", finished: true, noRuntime: true},
			{name: "completed stale configuration", restored: "enabled=ON\n", finished: true, recover: true},
		} {
			It(tc.name, func() {
				ctx := context.Background()
				scheme := runtime.NewScheme()
				for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme, workloads.AddToScheme, opsv1alpha1.AddToScheme} {
					Expect(add(scheme)).Should(Succeed())
				}
				const namespace, clusterName, componentName, configName = "default", "mysql", "mysql", "mysql-config"
				applied, err := json.Marshal(map[string]string{"my.cnf": "enabled=ON\n"})
				Expect(err).Should(Succeed())
				cm := &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{
						Name: parameterscore.GetComponentCfgName(clusterName, componentName, configName), Namespace: namespace,
						Labels: map[string]string{
							constant.AppInstanceLabelKey: clusterName, constant.KBAppComponentLabelKey: componentName,
							constant.CMConfigurationTemplateNameLabelKey: configName,
							constant.CMConfigurationTypeLabelKey:         constant.ConfigInstanceType,
							constant.CMConfigurationSpecProviderLabelKey: configName,
						},
						Annotations: map[string]string{constant.LastAppliedConfigAnnotationKey: string(applied), constant.ConfigurationRevision: "3"},
					},
					Data: map[string]string{"my.cnf": tc.restored},
				}
				failedHash := computeTargetConfigHash(nil, map[string]string{"my.cnf": "enabled=nonsense\n"})
				appliedHash := computeTargetConfigHash(nil, map[string]string{"my.cnf": "enabled=ON\n"})
				targetHash := appliedHash
				targetValue := "ON"
				if tc.recover {
					targetHash = failedHash
					targetValue = "nonsense"
				}
				cluster := &appsv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
					Spec: appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{
						Name: componentName, Replicas: 1,
						Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To(configName), ConfigHash: targetHash,
							Reconfigure: ptr.To(true), ReconfigureArgs: [][]string{{"enabled", targetValue}}}},
					}}},
				}
				otherConfig := appsv1.ClusterComponentConfig{Name: ptr.To("other"), ConfigHash: ptr.To("other-hash"),
					Reconfigure: ptr.To(true), ReconfigureArgs: [][]string{{"other", "value"}}}
				cluster.Spec.ComponentSpecs[0].Configs = append(cluster.Spec.ComponentSpecs[0].Configs, otherConfig)
				template := appsv1.ComponentFileTemplate{Name: configName, Template: "template", Namespace: namespace, ExternalManaged: ptr.To(true)}
				cp := &parametersv1alpha1.ComponentParameter{
					ObjectMeta: metav1.ObjectMeta{Name: parameterscore.GenerateComponentConfigurationName(clusterName, componentName), Namespace: namespace, Generation: 3, Finalizers: []string{constant.ConfigFinalizerName}},
					Spec: parametersv1alpha1.ComponentParameterSpec{ClusterName: clusterName, ComponentName: componentName,
						ConfigItemDetails: []parametersv1alpha1.ConfigTemplateItemDetail{{Name: configName, ConfigSpec: &template}}},
					Status: parametersv1alpha1.ComponentParameterStatus{ConfigurationItemStatus: []parametersv1alpha1.ConfigTemplateItemDetailStatus{{Name: configName, Phase: parametersv1alpha1.CRunningPhase, UpdateRevision: "3"}}},
				}
				item, err := json.Marshal(cp.Spec.ConfigItemDetails[0])
				Expect(err).Should(Succeed())
				cm.Annotations[constant.ConfigAppliedVersionAnnotationKey] = string(item)
				cm.Annotations[constant.ParametersAppliedComponentGenerationKey] = "1"
				component := &appsv1.Component{
					ObjectMeta: metav1.ObjectMeta{Name: constant.GenerateClusterComponentName(clusterName, componentName), Namespace: namespace, Generation: 1,
						Labels: constant.GetCompLabels(clusterName, componentName), Annotations: map[string]string{constant.KBAppClusterUIDKey: "cluster-uid"}},
					Spec: appsv1.ComponentSpec{CompDef: "mysql", Replicas: 1, Configs: []appsv1.ClusterComponentConfig{*cluster.Spec.ComponentSpecs[0].Configs[0].DeepCopy()}},
				}
				cluster.Spec.ComponentSpecs[0].Configs[0].Variables = map[string]string{"user-variable": "kept", "KB_CONFIG_FILES_UPDATED": "old-checksum"}
				component.Spec.Configs[0].ConfigMap = &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}
				if tc.foreign {
					cluster.Spec.ComponentSpecs[0].Configs[0].ConfigMap = &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "another-configmap"}}
				}
				if tc.foreignActual {
					component.Spec.Configs[0].ConfigMap.Name = "another-configmap"
				}
				if tc.currentActual {
					component.Spec.Configs[0].ConfigHash = appliedHash
				}
				if tc.unbound {
					component.Spec.Configs[0].ConfigMap = nil
				}
				if tc.replicas > 0 {
					component.Spec.Replicas = tc.replicas
				}
				component.Spec.Configs[0].Variables = map[string]string{"user-variable": "kept", "KB_CONFIG_FILES_UPDATED": "old-checksum"}
				definition := &appsv1.ComponentDefinition{
					ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
					Spec:       appsv1.ComponentDefinitionSpec{Configs: []appsv1.ComponentFileTemplate{template}},
					Status:     appsv1.ComponentDefinitionStatus{Phase: appsv1.AvailablePhase},
				}
				pd := &parametersv1alpha1.ParametersDefinition{
					ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
					Spec: parametersv1alpha1.ParametersDefinitionSpec{ComponentDef: "mysql", TemplateName: configName, FileName: "my.cnf",
						FileFormatConfig: &parametersv1alpha1.FileFormatConfig{Format: parametersv1alpha1.Ini}},
					Status: parametersv1alpha1.ParametersDefinitionStatus{Phase: parametersv1alpha1.PDAvailablePhase},
				}
				its := &workloads.InstanceSet{
					ObjectMeta: metav1.ObjectMeta{Name: constant.GenerateWorkloadNamePattern(clusterName, componentName), Namespace: namespace},
					Spec:       workloads.InstanceSetSpec{Replicas: ptr.To(int32(1)), Configs: []workloads.ConfigTemplate{{Name: configName, ConfigHash: targetHash}}},
					Status: workloads.InstanceSetStatus{InstanceStatus: []workloads.InstanceStatus{{
						Configs: []workloads.InstanceConfigStatus{{Name: configName, ConfigHash: appliedHash}},
					}}},
				}
				if tc.stopped {
					cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
					its.Spec.Stop = ptr.To(true)
				}
				if tc.noRuntime {
					its.Status.InstanceStatus = nil
				}
				if tc.finished {
					finished := unReconciled(parametersv1alpha1.CFinishedPhase, "", "already applied")
					finished.Revision = "3"
					data, err := json.Marshal(finished)
					Expect(err).Should(Succeed())
					cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")] = string(data)
					cp.Status.Phase = parametersv1alpha1.CFinishedPhase
					cp.Status.ObservedGeneration = cp.Generation
					cp.Status.ConfigurationItemStatus[0].Phase = parametersv1alpha1.CFinishedPhase
				}
				// A reset has already removed the override. Ops waits for the restored configuration to take effect.
				ops := &opsv1alpha1.OpsRequest{
					ObjectMeta: metav1.ObjectMeta{Name: "restore", Namespace: namespace},
					Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: clusterName, Type: opsv1alpha1.ReconfiguringType},
					Status: opsv1alpha1.OpsRequestStatus{
						Phase:      opsv1alpha1.OpsRunningPhase,
						Components: map[string]opsv1alpha1.OpsRequestComponentStatus{componentName: {Reason: "ReconfigureSubmitted"}},
						LastConfiguration: opsv1alpha1.LastConfiguration{
							Components: map[string]opsv1alpha1.LastComponentConfiguration{
								componentName: {Parameters: &opsv1alpha1.LastParameters{Assignments: map[string]*string{"enabled": ptr.To("nonsense")}}},
							},
						},
					},
				}
				ops.Spec.Reconfigures = []opsv1alpha1.Reconfigure{{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: componentName},
					Parameters:   []opsv1alpha1.ParameterPair{{Key: "enabled"}},
				}}
				tpl := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: template.Template, Namespace: namespace}, Data: cm.Data}
				cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cp, ops, its).
					WithObjects(cm, cluster, cp, component, definition, pd, its, ops, tpl).Build()
				reconciler := &ReconfigureReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(10)}
				originalComponent := component.DeepCopy()
				if tc.foreign || tc.foreignActual {
					originalCluster := cluster.DeepCopy()
					original := component.DeepCopy()
					_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(component), component)).Should(Succeed())
					Expect(component.Spec).Should(Equal(original.Spec))
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
					Expect(cluster.Spec).Should(Equal(originalCluster.Spec))
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
					Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
					return
				}
				if tc.noRuntime {
					originalSpec := cluster.DeepCopy().Spec
					for range 2 {
						result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
						Expect(err).Should(Succeed())
						Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
						status := parametersv1alpha1.ConfigTemplateItemDetailStatus{UpdateRevision: "3"}
						syncStatus(cm, &status, false)
						Expect(status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
						Expect(result.RequeueAfter).Should(BeZero())
						cpReconciler := &ComponentParameterReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(10)}
						_, err = cpReconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cp)})
						Expect(err).Should(Succeed())
						Expect(cli.Get(ctx, client.ObjectKeyFromObject(cp), cp)).Should(Succeed())
						Expect(cp.Status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
						Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
						Expect(cluster.Spec).Should(Equal(originalSpec))
						Expect(cm.Annotations).Should(HaveKeyWithValue(constant.LastAppliedConfigAnnotationKey, string(applied)))
					}
					return
				}
				if tc.conflict {
					conflicted := false
					reconciler.Client = interceptor.NewClient(cli, interceptor.Funcs{
						Update: func(ctx context.Context, underlying client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
							if _, ok := obj.(*appsv1.Cluster); ok && !conflicted {
								conflicted = true
								concurrent := &appsv1.Cluster{}
								if err := underlying.Get(ctx, client.ObjectKeyFromObject(obj), concurrent); err != nil {
									return err
								}
								if concurrent.Annotations == nil {
									concurrent.Annotations = map[string]string{}
								}
								concurrent.Annotations["concurrent"] = "kept"
								if err := underlying.Update(ctx, concurrent); err != nil {
									return err
								}
							}
							return underlying.Update(ctx, obj, opts...)
						},
					})
					result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
					Expect(conflicted).Should(BeTrue())
				}
				if tc.finished && tc.recover {
					result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
					Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").Phase).Should(Equal(parametersv1alpha1.CUpgradingPhase))
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
					Expect(cluster.Spec.ComponentSpecs[0].Configs[0].ConfigHash).Should(Equal(failedHash))
				}
				_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
				Expect(err).Should(Succeed())
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
				status := parametersv1alpha1.ConfigTemplateItemDetailStatus{UpdateRevision: "3"}
				syncStatus(cm, &status, false)
				Expect(status.Phase).ShouldNot(Equal(parametersv1alpha1.CFinishedPhase))
				Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").ExpectedCount).Should(Equal(cluster.Spec.ComponentSpecs[0].Replicas))
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(component), component)).Should(Succeed())
				Expect(component.Spec).Should(Equal(originalComponent.Spec))
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
				cfg := cluster.Spec.ComponentSpecs[0].Configs[0]
				Expect(cluster.Spec.ComponentSpecs[0].Configs[1]).Should(Equal(otherConfig))
				if tc.conflict {
					Expect(cluster.Annotations).Should(HaveKeyWithValue("concurrent", "kept"))
				}
				if tc.recover {
					Expect(cfg.ConfigHash).ShouldNot(Equal(failedHash))
				}
				Expect(cfg.ConfigHash).Should(Equal(computeTargetConfigHash(nil, cm.Data)))
				if !tc.recover {
					_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
					Expect(ptr.Deref(cluster.Spec.ComponentSpecs[0].Configs[0].Restart, false)).Should(BeFalse())
				}
				Expect(cfg.Restart).Should(HaveValue(BeFalse()))
				Expect(cfg.Reconfigure).Should(HaveValue(BeFalse()))
				Expect(cfg.ReconfigureArgs).Should(BeNil())
				Expect(cfg.ReconfigureAction).Should(BeNil())
				Expect(cfg.ConfigMap).Should(BeNil())
				Expect(cfg.Variables).Should(Equal(map[string]string{"user-variable": "kept"}))
				checkCompletion := func(finished bool) {
					GinkgoHelper()
					_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					cpReconciler := &ComponentParameterReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(10)}
					_, err = cpReconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cp)})
					Expect(err).Should(Succeed())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cp), cp)).Should(Succeed())
					Expect(cp.Status.Phase == parametersv1alpha1.CFinishedPhase).Should(Equal(finished))
					resource := &operations.OpsResource{Cluster: cluster, OpsRequest: ops, Recorder: record.NewFakeRecorder(10)}
					_, err = operations.GetOpsManager().Reconcile(intctrlutil.RequestCtx{Ctx: ctx}, cli, resource)
					Expect(err).Should(Succeed())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(ops), ops)).Should(Succeed())
					if finished {
						Expect(ops.Status.Phase).Should(Equal(opsv1alpha1.OpsSucceedPhase))
					} else {
						Expect(ops.Status.Phase).Should(Equal(opsv1alpha1.OpsRunningPhase))
					}
				}
				checkCompletion(false)
				its.Spec.Configs = []workloads.ConfigTemplate{{Name: configName, ConfigHash: cfg.ConfigHash}}
				Expect(cli.Update(ctx, its)).Should(Succeed())
				if tc.restored != "enabled=ON\n" {
					checkCompletion(false)
				}
				its.Status.InstanceStatus[0].Configs[0].ConfigHash = cfg.ConfigHash
				Expect(cli.Status().Update(ctx, its)).Should(Succeed())
				if tc.newRevision {
					changed := false
					reconciler.Client = interceptor.NewClient(cli, interceptor.Funcs{
						Patch: func(ctx context.Context, underlying client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
							if _, ok := obj.(*corev1.ConfigMap); ok && !changed {
								changed = true
								latest := &corev1.ConfigMap{}
								if err := underlying.Get(ctx, client.ObjectKeyFromObject(obj), latest); err != nil {
									return err
								}
								latest.Data["my.cnf"] = "enabled=OFF\n"
								latest.Annotations[constant.ConfigurationRevision] = "4"
								if err := underlying.Update(ctx, latest); err != nil {
									return err
								}
							}
							return underlying.Patch(ctx, obj, patch, opts...)
						},
					})
					result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
					Expect(changed).Should(BeTrue())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
					Expect(cm.Annotations).Should(HaveKeyWithValue(constant.LastAppliedConfigAnnotationKey, string(applied)))
					_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
					Expect(cluster.Spec.ComponentSpecs[0].Configs[0].ConfigHash).Should(Equal(computeTargetConfigHash(nil, cm.Data)))
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(component), component)).Should(Succeed())
					Expect(component.Spec).Should(Equal(originalComponent.Spec))
					return
				}
				checkCompletion(true)
			})
		}
	})

	Context("interrupted completed recovery", func() {
		for _, shard := range []bool{false, true} {
			owner := "Cluster"
			if shard {
				owner = "shard Component"
			}
			It("invalidates completion before publishing to "+owner+" and waits through retries", func() {
				ctx := context.Background()
				scheme := runtime.NewScheme()
				for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme, workloads.AddToScheme} {
					Expect(add(scheme)).Should(Succeed())
				}
				const namespace, clusterName, configName = "default", "mysql", "mysql-config"
				componentName := "mysql"
				if shard {
					componentName = "db-aaa"
				}
				data := map[string]string{"my.cnf": "enabled=ON\n"}
				applied, err := json.Marshal(data)
				Expect(err).Should(Succeed())
				failedHash := computeTargetConfigHash(nil, map[string]string{"my.cnf": "enabled=nonsense\n"})
				restoredHash := computeTargetConfigHash(nil, data)
				template := appsv1.ComponentFileTemplate{Name: configName, Template: "template", Namespace: namespace, ExternalManaged: ptr.To(true)}
				target := appsv1.ClusterComponentConfig{Name: ptr.To(configName), ConfigHash: failedHash,
					Restart: ptr.To(true), Reconfigure: ptr.To(true), ReconfigureArgs: [][]string{{"enabled", "nonsense"}}}
				spec := appsv1.ClusterComponentSpec{Name: componentName, ComponentDef: "mysql", Replicas: 2, Configs: []appsv1.ClusterComponentConfig{target}}
				cluster := &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace}}
				if shard {
					cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "db", Shards: 1, Template: spec}}
				} else {
					cluster.Spec.ComponentSpecs = []appsv1.ClusterComponentSpec{spec}
				}
				cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Name: parameterscore.GetComponentCfgName(clusterName, componentName, configName), Namespace: namespace,
					Labels:      constant.GetCompLabels(clusterName, componentName),
					Annotations: map[string]string{constant.LastAppliedConfigAnnotationKey: string(applied), constant.ConfigurationRevision: "3"}}, Data: data}
				cm.Labels[constant.CMConfigurationTemplateNameLabelKey] = template.Template
				cm.Labels[constant.CMConfigurationTypeLabelKey] = constant.ConfigInstanceType
				cm.Labels[constant.CMConfigurationSpecProviderLabelKey] = configName
				phaseKey := parameterscore.GenerateRevisionPhaseKey("3")
				finished, err := json.Marshal(unReconciled(parametersv1alpha1.CFinishedPhase, "3", "already applied"))
				Expect(err).Should(Succeed())
				cm.Annotations[phaseKey] = string(finished)
				component := &appsv1.Component{ObjectMeta: metav1.ObjectMeta{
					Name: constant.GenerateClusterComponentName(clusterName, componentName), Namespace: namespace,
					Labels: constant.GetCompLabels(clusterName, componentName)},
					Spec: appsv1.ComponentSpec{CompDef: "mysql", Replicas: 2, Configs: []appsv1.ClusterComponentConfig{*target.DeepCopy()}}}
				component.Spec.Configs[0].ConfigMap = &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}
				if shard {
					component.Labels[constant.KBAppShardingNameLabelKey] = "db"
				}
				definition := &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
					Spec:   appsv1.ComponentDefinitionSpec{Configs: []appsv1.ComponentFileTemplate{template}},
					Status: appsv1.ComponentDefinitionStatus{Phase: appsv1.AvailablePhase}}
				cp := &parametersv1alpha1.ComponentParameter{ObjectMeta: metav1.ObjectMeta{
					Name: parameterscore.GenerateComponentConfigurationName(clusterName, componentName), Namespace: namespace},
					Spec: parametersv1alpha1.ComponentParameterSpec{ClusterName: clusterName, ComponentName: componentName,
						ConfigItemDetails: []parametersv1alpha1.ConfigTemplateItemDetail{{Name: configName, ConfigSpec: &template}}}}
				its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: component.Name, Namespace: namespace},
					Spec: workloads.InstanceSetSpec{Replicas: ptr.To(int32(2)), Configs: []workloads.ConfigTemplate{{Name: configName, ConfigHash: failedHash}}}}
				for index := range 2 {
					its.Status.InstanceStatus = append(its.Status.InstanceStatus, workloads.InstanceStatus{PodName: fmt.Sprintf("%s-%d", component.Name, index),
						DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
						Configs: []workloads.InstanceConfigStatus{{Name: configName, ConfigHash: failedHash}}})
				}
				base := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(its).
					WithObjects(cluster, component, definition, cp, cm, its).Build()
				failPhase, failOwner, ownerWrites, runtimeReads := true, false, 0, 0
				cli := interceptor.NewClient(base, interceptor.Funcs{
					Get: func(ctx context.Context, underlying client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						if _, ok := obj.(*workloads.InstanceSet); ok {
							runtimeReads++
						}
						return underlying.Get(ctx, key, obj, opts...)
					},
					Update: func(ctx context.Context, underlying client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
						if _, ok := obj.(*appsv1.Cluster); ok || shard {
							ownerWrites++
							persisted := &corev1.ConfigMap{}
							Expect(underlying.Get(ctx, client.ObjectKeyFromObject(cm), persisted)).Should(Succeed())
							Expect(parseResult(persisted.Annotations[phaseKey], "3").Phase).Should(Equal(parametersv1alpha1.CUpgradingPhase), "invalidate Finished durably before any owner Update")
							if failOwner {
								failOwner = false
								return errors.New("injected owner update failure")
							}
						}
						return underlying.Update(ctx, obj, opts...)
					},
					Patch: func(ctx context.Context, underlying client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if _, ok := obj.(*corev1.ConfigMap); ok && failPhase {
							failPhase = false
							return errors.New("injected phase patch failure")
						}
						return underlying.Patch(ctx, obj, patch, opts...)
					},
				})
				newReconciler := func() *ReconfigureReconciler {
					return &ReconfigureReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(100)}
				}
				reconciler := newReconciler()
				reconcileWaiting := func() {
					GinkgoHelper()
					result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err != nil || result.Requeue || result.RequeueAfter > 0).Should(BeTrue())
				}
				checkState := func(hash *string, phase parametersv1alpha1.ParameterPhase) {
					GinkgoHelper()
					Expect(base.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
					Expect(parseResult(cm.Annotations[phaseKey], "3").Phase).Should(Equal(phase))
					Expect(cm.Annotations[constant.LastAppliedConfigAnnotationKey]).Should(Equal(string(applied)))
					if shard {
						Expect(base.Get(ctx, client.ObjectKeyFromObject(component), component)).Should(Succeed())
						Expect(component.Spec.Configs[0].ConfigHash).Should(Equal(hash))
					} else {
						Expect(base.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
						Expect(cluster.Spec.ComponentSpecs[0].Configs[0].ConfigHash).Should(Equal(hash))
					}
				}

				By("retrying a failed invalidation without publishing the target")
				reconcileWaiting()
				Expect(failPhase).Should(BeFalse())
				Expect(ownerWrites).Should(BeZero())
				checkState(failedHash, parametersv1alpha1.CFinishedPhase)
				By("persisting the reconciled Upgrading result before an owner write")
				reconcileWaiting()
				Expect(ownerWrites).Should(BeZero())
				checkState(failedHash, parametersv1alpha1.CUpgradingPhase)
				phase := parseResult(cm.Annotations[phaseKey], "3")
				Expect(phase.ExpectedCount).Should(Equal(int32(2)))
				Expect(phase.Policy).Should(Equal(string(reconfigure.NonePolicy)))
				Expect(phase.Message).Should(Equal("apply configuration changes"))
				By("resuming after restart and preserving Upgrading when owner submission fails")
				reconciler = newReconciler()
				failOwner = true
				reconcileWaiting()
				Expect(failOwner).Should(BeFalse())
				checkState(failedHash, parametersv1alpha1.CUpgradingPhase)
				By("keeping Upgrading durable if the post-owner phase patch fails")
				failPhase = true
				reconcileWaiting()
				Expect(failPhase).Should(BeFalse())
				checkState(restoredHash, parametersv1alpha1.CUpgradingPhase)
				By("loading runtime again after restart while the desired hash is stale")
				reconciler = newReconciler()
				runtimeReads = 0
				reconcileWaiting()
				Expect(runtimeReads).Should(BeNumerically(">", 0))
				checkState(restoredHash, parametersv1alpha1.CUpgradingPhase)
				By("waiting for the desired hash even when all observed hashes are current")
				for index := range its.Status.InstanceStatus {
					its.Status.InstanceStatus[index].Configs[0].ConfigHash = restoredHash
				}
				Expect(base.Status().Update(ctx, its)).Should(Succeed())
				reconcileWaiting()
				checkState(restoredHash, parametersv1alpha1.CUpgradingPhase)
				By("waiting for every actual instance after the desired hash propagates")
				its.Spec.Configs[0].ConfigHash = restoredHash
				Expect(base.Update(ctx, its)).Should(Succeed())
				its.Status.InstanceStatus[1].Configs[0].ConfigHash = failedHash
				Expect(base.Status().Update(ctx, its)).Should(Succeed())
				reconcileWaiting()
				checkState(restoredHash, parametersv1alpha1.CUpgradingPhase)
				Expect(parseResult(cm.Annotations[phaseKey], "3").SucceedCount).Should(Equal(int32(1)))
				its.Status.InstanceStatus[1].Configs[0].ConfigHash = restoredHash
				Expect(base.Status().Update(ctx, its)).Should(Succeed())
				result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
				Expect(err).Should(Succeed())
				Expect(result).Should(Equal(ctrl.Result{}))
				checkState(restoredHash, parametersv1alpha1.CFinishedPhase)
			})
		}
	})

	Context("unchanged shard configurations", func() {
		const namespace, clusterName, shardingName, configName = "default", "mysql", "db", "mysql-config"
		var (
			ctx        context.Context
			cli        client.Client
			cluster    *appsv1.Cluster
			configMaps []*corev1.ConfigMap
			sets       []*workloads.InstanceSet
			components []*appsv1.Component
			reconciler *ReconfigureReconciler
		)

		setPhase := func(cm *corev1.ConfigMap, phase parametersv1alpha1.ParameterPhase) {
			GinkgoHelper()
			result := unReconciled(phase, "", "existing configuration operation")
			result.Revision = "3"
			data, err := json.Marshal(result)
			Expect(err).Should(Succeed())
			cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")] = string(data)
		}

		BeforeEach(func() {
			ctx = context.Background()
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme, workloads.AddToScheme} {
				Expect(add(scheme)).Should(Succeed())
			}
			previous := map[string]string{"my.cnf": "enabled=ON\n"}
			applied, err := json.Marshal(previous)
			Expect(err).Should(Succeed())
			sharedHash := computeTargetConfigHash(nil, previous)
			template := appsv1.ComponentFileTemplate{Name: configName, Template: "template", Namespace: namespace, ExternalManaged: ptr.To(true)}
			cluster = &appsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
				Spec: appsv1.ClusterSpec{Shardings: []appsv1.ClusterSharding{{
					Name: shardingName, Shards: 2,
					Template: appsv1.ClusterComponentSpec{ComponentDef: "mysql", Replicas: 1,
						Configs: []appsv1.ClusterComponentConfig{
							{Name: ptr.To(configName), ConfigHash: sharedHash, Restart: ptr.To(false),
								Reconfigure: ptr.To(true), ReconfigureArgs: [][]string{{"enabled", "ON"}},
								Variables:         map[string]string{"user-variable": "kept", "KB_CONFIG_FILES_UPDATED": "/config/my.cnf:checksum"},
								ReconfigureAction: &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}},
							{Name: ptr.To("other"), ConfigHash: ptr.To("other-hash"), Restart: ptr.To(true)},
						}},
				}}},
			}
			definition := &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
				Spec:   appsv1.ComponentDefinitionSpec{Configs: []appsv1.ComponentFileTemplate{template}},
				Status: appsv1.ComponentDefinitionStatus{Phase: appsv1.AvailablePhase}}
			pd := &parametersv1alpha1.ParametersDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
				Spec: parametersv1alpha1.ParametersDefinitionSpec{ComponentDef: "mysql", TemplateName: configName, FileName: "my.cnf",
					FileFormatConfig: &parametersv1alpha1.FileFormatConfig{Format: parametersv1alpha1.Ini}},
				Status: parametersv1alpha1.ParametersDefinitionStatus{Phase: parametersv1alpha1.PDAvailablePhase}}
			source := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: template.Template, Namespace: namespace},
				Data: map[string]string{"my.cnf": "enabled=ON\n# {{ $.component.name }}\n"}}
			objects := []client.Object{cluster, definition, pd, source}
			configMaps, sets, components = nil, nil, nil
			for _, name := range []string{"db-aaa", "db-bbb"} {
				item := parametersv1alpha1.ConfigTemplateItemDetail{Name: configName, ConfigSpec: &template}
				itemData, err := json.Marshal(item)
				Expect(err).Should(Succeed())
				labels := constant.GetCompLabels(clusterName, name, map[string]string{constant.KBAppShardingNameLabelKey: shardingName})
				cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
					Name: parameterscore.GetComponentCfgName(clusterName, name, configName), Namespace: namespace,
					Labels: map[string]string{constant.AppInstanceLabelKey: clusterName, constant.KBAppComponentLabelKey: name,
						constant.KBAppShardingNameLabelKey: shardingName, constant.CMConfigurationTemplateNameLabelKey: configName,
						constant.CMConfigurationTypeLabelKey: constant.ConfigInstanceType, constant.CMConfigurationSpecProviderLabelKey: configName},
					Annotations: map[string]string{constant.LastAppliedConfigAnnotationKey: string(applied), constant.ConfigurationRevision: "3",
						constant.ConfigAppliedVersionAnnotationKey: string(itemData), constant.ParametersAppliedComponentGenerationKey: "1"}},
					Data: map[string]string{"my.cnf": "enabled=ON\n# " + name + "\n"}}
				setPhase(cm, parametersv1alpha1.CUpgradingPhase)
				cp := &parametersv1alpha1.ComponentParameter{ObjectMeta: metav1.ObjectMeta{
					Name: parameterscore.GenerateComponentConfigurationName(clusterName, name), Namespace: namespace, Generation: 3},
					Spec: parametersv1alpha1.ComponentParameterSpec{ClusterName: clusterName, ComponentName: name,
						ConfigItemDetails: []parametersv1alpha1.ConfigTemplateItemDetail{item}}}
				comp := &appsv1.Component{ObjectMeta: metav1.ObjectMeta{
					Name: constant.GenerateClusterComponentName(clusterName, name), Namespace: namespace, Generation: 1, Labels: labels,
					Annotations: map[string]string{constant.KBAppClusterUIDKey: "cluster-uid"}},
					Spec: appsv1.ComponentSpec{CompDef: "mysql", Replicas: 1, Configs: []appsv1.ClusterComponentConfig{
						{Name: ptr.To(configName), ConfigHash: sharedHash,
							ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}},
							Restart:                      ptr.To(true), Reconfigure: ptr.To(true), ReconfigureArgs: [][]string{{"enabled", "old"}}},
						{Name: ptr.To("other"), ConfigHash: ptr.To("other-hash"), Restart: ptr.To(true)},
					}}}
				its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{
					Name: constant.GenerateWorkloadNamePattern(clusterName, name), Namespace: namespace, Labels: labels},
					Spec: workloads.InstanceSetSpec{Replicas: ptr.To(int32(1)), Configs: []workloads.ConfigTemplate{{Name: configName, ConfigHash: sharedHash}}},
					Status: workloads.InstanceSetStatus{InstanceStatus: []workloads.InstanceStatus{{PodName: name + "-0",
						DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
						Configs: []workloads.InstanceConfigStatus{{Name: configName, ConfigHash: sharedHash}}}}}}
				objects = append(objects, cm, cp, comp, its)
				configMaps = append(configMaps, cm)
				sets = append(sets, its)
				components = append(components, comp)
			}
			cli = fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(sets[0], sets[1]).WithObjects(objects...).Build()
			reconciler = &ReconfigureReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(100)}
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
		})

		reconcileFinished := func(index int, original *appsv1.Cluster) {
			GinkgoHelper()
			cm := configMaps[index]
			result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
			Expect(err).Should(Succeed())
			if result.RequeueAfter > 0 {
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(components[index]), components[index])).Should(Succeed())
				target := components[index].Spec.Configs[0]
				Expect(target.ConfigHash).Should(Equal(computeTargetConfigHash(nil, cm.Data)))
				Expect(target.ConfigMap.Name).Should(Equal(cm.Name))
				Expect(target.Restart).Should(HaveValue(BeFalse()))
				Expect(target.Reconfigure).Should(HaveValue(BeFalse()))
				Expect(target.ReconfigureArgs).Should(BeNil())
				Expect(components[index].Spec.Configs[1].ConfigHash).Should(HaveValue(Equal("other-hash")))
				sets[index].Spec.Configs[0].ConfigHash = target.ConfigHash
				Expect(cli.Update(ctx, sets[index])).Should(Succeed())
				sets[index].Status.InstanceStatus[0].Configs[0].ConfigHash = target.ConfigHash
				Expect(cli.Status().Update(ctx, sets[index])).Should(Succeed())
				result, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
				Expect(err).Should(Succeed())
			}
			Expect(result).Should(Equal(ctrl.Result{}))
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
			status := parametersv1alpha1.ConfigTemplateItemDetailStatus{UpdateRevision: "3"}
			syncStatus(cm, &status, false)
			Expect(status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
			applied, err := json.Marshal(cm.Data)
			Expect(err).Should(Succeed())
			Expect(cm.Annotations).Should(HaveKeyWithValue(constant.LastAppliedConfigAnnotationKey, string(applied)))
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
			Expect(cluster.Spec).Should(Equal(original.Spec))
			Expect(cluster.ResourceVersion).Should(Equal(original.ResourceVersion))
		}

		It("recovers alternating semantic no-ops into independent shard targets", func() {
			original := cluster.DeepCopy()
			Expect(computeTargetConfigHash(nil, configMaps[0].Data)).ShouldNot(Equal(computeTargetConfigHash(nil, configMaps[1].Data)))
			reconcileFinished(0, original)
			reconcileFinished(1, original)
			for _, index := range []int{0, 1, 0, 1, 0, 1} {
				reconcileFinished(index, original)
			}
		})

		It("waits for the actual shard replica count", func() {
			original := cluster.DeepCopy()
			components[0].Spec.Replicas = 2
			Expect(cli.Update(ctx, components[0])).Should(Succeed())
			cm := configMaps[0]
			result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
			Expect(err).Should(Succeed())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
			Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").ExpectedCount).Should(Equal(int32(2)))
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(components[0]), components[0])).Should(Succeed())
			hash := components[0].Spec.Configs[0].ConfigHash
			sets[0].Spec.Configs[0].ConfigHash = hash
			Expect(cli.Update(ctx, sets[0])).Should(Succeed())
			sets[0].Status.InstanceStatus[0].Configs[0].ConfigHash = hash
			Expect(cli.Status().Update(ctx, sets[0])).Should(Succeed())
			result, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
			Expect(err).Should(Succeed())
			Expect(result.RequeueAfter).Should(BeNumerically(">", 0))
			sets[0].Status.InstanceStatus = append(sets[0].Status.InstanceStatus, *sets[0].Status.InstanceStatus[0].DeepCopy())
			Expect(cli.Status().Update(ctx, sets[0])).Should(Succeed())
			reconcileFinished(0, original)
		})

		It("preserves shards with different applied parameter values", func() {
			for index, value := range []string{"1", "2"} {
				cm := configMaps[index]
				baseline := map[string]string{"my.cnf": "server_id=" + value + "\nenabled=ON\n"}
				applied, err := json.Marshal(baseline)
				Expect(err).Should(Succeed())
				cm.Annotations[constant.LastAppliedConfigAnnotationKey] = string(applied)
				cm.Data["my.cnf"] = baseline["my.cnf"] + "# shard-specific formatting\n"
				Expect(cli.Update(ctx, cm)).Should(Succeed())
			}
			original := cluster.DeepCopy()
			reconcileFinished(0, original)
			reconcileFinished(1, original)
			for _, index := range []int{1, 0, 1, 0, 1, 0} {
				reconcileFinished(index, original)
			}
		})

		It("keeps completed shard configurations finished with absent and stopped runtimes", func() {
			for index, cm := range configMaps {
				applied, err := json.Marshal(cm.Data)
				Expect(err).Should(Succeed())
				cm.Annotations[constant.LastAppliedConfigAnnotationKey] = string(applied)
				setPhase(cm, parametersv1alpha1.CFinishedPhase)
				Expect(cli.Update(ctx, cm)).Should(Succeed())
				components[index].Spec.Configs[0].ConfigHash = computeTargetConfigHash(nil, cm.Data)
				Expect(cli.Update(ctx, components[index])).Should(Succeed())
				sets[index].Status.InstanceStatus = nil
				Expect(cli.Status().Update(ctx, sets[index])).Should(Succeed())
			}
			original := cluster.DeepCopy()
			for _, index := range []int{0, 1, 0, 1} {
				reconcileFinished(index, original)
			}
			cluster.Spec.Shardings[0].Template.Stop = ptr.To(true)
			Expect(cli.Update(ctx, cluster)).Should(Succeed())
			for _, its := range sets {
				its.Spec.Stop = ptr.To(true)
				Expect(cli.Update(ctx, its)).Should(Succeed())
			}
			original = cluster.DeepCopy()
			for _, index := range []int{1, 0, 1, 0} {
				reconcileFinished(index, original)
			}
		})

		It("preserves a sibling shard's pending parameter update when reconciling unchanged content", func() {
			configMaps[1].Data["my.cnf"] = "enabled=OFF\n# db-bbb\n"
			Expect(cli.Update(ctx, configMaps[1])).Should(Succeed())
			config := &components[1].Spec.Configs[0]
			config.ConfigHash = computeTargetConfigHash(nil, configMaps[1].Data)
			config.Restart = ptr.To(true)
			config.ReconfigureArgs = [][]string{{"enabled", "OFF"}}
			Expect(cli.Update(ctx, components[1])).Should(Succeed())
			sibling := components[1].DeepCopy()
			original := cluster.DeepCopy()
			for range 3 {
				reconcileFinished(0, original)
			}
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(configMaps[1]), configMaps[1])).Should(Succeed())
			status := parametersv1alpha1.ConfigTemplateItemDetailStatus{UpdateRevision: "3"}
			syncStatus(configMaps[1], &status, false)
			Expect(status.Phase).Should(Equal(parametersv1alpha1.CUpgradingPhase))
			Expect(cli.Get(ctx, client.ObjectKeyFromObject(components[1]), components[1])).Should(Succeed())
			Expect(components[1].Spec).Should(Equal(sibling.Spec))
		})

		for _, unavailable := range []string{"Cluster", "Component"} {
			for _, applied := range []bool{false, true} {
				It(fmt.Sprintf("retries initialized shard configuration without %s (applied=%t)", unavailable, applied), func() {
					cm := configMaps[0]
					if applied {
						cm.Data = map[string]string{"my.cnf": "enabled=ON\n"}
						Expect(cli.Update(ctx, cm)).Should(Succeed())
					}
					lastApplied := cm.Annotations[constant.LastAppliedConfigAnnotationKey]
					var missing client.Object = cluster.DeepCopy()
					if unavailable == "Component" {
						missing = components[0].DeepCopy()
					}
					Expect(cli.Delete(ctx, missing)).Should(Succeed())
					_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(HaveOccurred())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
					Expect(cm.Annotations[constant.LastAppliedConfigAnnotationKey]).Should(Equal(lastApplied))
					Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").Phase).
						Should(Equal(parametersv1alpha1.CUpgradingPhase))
					missing.SetResourceVersion("")
					Expect(cli.Create(ctx, missing)).Should(Succeed())
					_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
					Expect(err).Should(Succeed())
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(components[0]), components[0])).Should(Succeed())
					Expect(components[0].Spec.Configs[0].ConfigHash).Should(Equal(computeTargetConfigHash(nil, cm.Data)))
				})
			}
		}

		for _, dependency := range []string{"missing ComponentParameter", "nil ConfigSpec", "missing ComponentDefinition"} {
			It("context preparation dependencies: "+dependency, func() {
				cm := configMaps[0]
				applied, err := json.Marshal(cm.Data)
				Expect(err).Should(Succeed())
				cm.Annotations[constant.LastAppliedConfigAnnotationKey] = string(applied)
				if dependency == "nil ConfigSpec" {
					delete(cm.Annotations, parameterscore.GenerateRevisionPhaseKey("3"))
				}
				Expect(cli.Update(ctx, cm)).Should(Succeed())
				components[0].Spec.Configs[0].ConfigHash = ptr.To("stale-target")
				Expect(cli.Update(ctx, components[0])).Should(Succeed())
				cp := &parametersv1alpha1.ComponentParameter{ObjectMeta: metav1.ObjectMeta{
					Name: parameterscore.GenerateComponentConfigurationName(clusterName, "db-aaa"), Namespace: namespace}}
				switch dependency {
				case "missing ComponentParameter":
					Expect(cli.Delete(ctx, cp)).Should(Succeed())
				case "nil ConfigSpec":
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cp), cp)).Should(Succeed())
					cp.Spec.ConfigItemDetails[0].ConfigSpec = nil
					Expect(cli.Update(ctx, cp)).Should(Succeed())
				case "missing ComponentDefinition":
					Expect(cli.Delete(ctx, &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"}})).Should(Succeed())
				}
				var reads []string
				reconciler.Client = interceptor.NewClient(cli.(client.WithWatch), interceptor.Funcs{
					Get: func(ctx context.Context, underlying client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
						reads = append(reads, fmt.Sprintf("%T", obj))
						return underlying.Get(ctx, key, obj, opts...)
					},
					List: func(ctx context.Context, underlying client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						reads = append(reads, fmt.Sprintf("%T", list))
						return underlying.List(ctx, list, opts...)
					},
				})
				recorder := record.NewFakeRecorder(10)
				reconciler.Recorder = recorder
				result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
				expectedReads := []string{"*v1.ConfigMap", "*v1.Cluster", "*v1.Component", "*v1alpha1.ComponentParameter"}
				if dependency == "missing ComponentDefinition" {
					expectedReads = append(expectedReads, "*v1.ComponentDefinition")
				}
				Expect(reads).Should(Equal(expectedReads))
				if dependency == "nil ConfigSpec" {
					Expect(err).Should(Succeed())
					Expect(result).Should(Equal(ctrl.Result{}))
					Expect(recorder.Events).Should(Receive(Equal(corev1.EventTypeWarning + " " + reasonReconfigureFailed + " " + configurationNotRelatedComponentMessage)))
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
					Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").Phase).
						Should(Equal(parametersv1alpha1.CFinishedPhase))
					return
				}
				Expect(err).Should(HaveOccurred())
				Expect(err.Error()).Should(ContainSubstring("not found"))
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
				Expect(parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey("3")], "3").Phase).
					Should(Equal(parametersv1alpha1.CUpgradingPhase))
			})
		}

		for _, unavailable := range []string{"InstanceSet", "ComponentParameter", "ComponentDefinition"} {
			It("keeps applied shard configurations finished without "+unavailable, func() {
				for index, cm := range configMaps {
					applied, err := json.Marshal(cm.Data)
					Expect(err).Should(Succeed())
					cm.Annotations[constant.LastAppliedConfigAnnotationKey] = string(applied)
					setPhase(cm, parametersv1alpha1.CFinishedPhase)
					Expect(cli.Update(ctx, cm)).Should(Succeed())
					components[index].Spec.Configs[0].ConfigHash = computeTargetConfigHash(nil, cm.Data)
					Expect(cli.Update(ctx, components[index])).Should(Succeed())
				}
				original := cluster.DeepCopy()
				switch unavailable {
				case "InstanceSet":
					Expect(cli.Delete(ctx, sets[0])).Should(Succeed())
				case "ComponentParameter":
					cp := &parametersv1alpha1.ComponentParameter{ObjectMeta: metav1.ObjectMeta{
						Name: parameterscore.GenerateComponentConfigurationName(clusterName, "db-aaa"), Namespace: namespace}}
					Expect(cli.Delete(ctx, cp)).Should(Succeed())
				case "ComponentDefinition":
					definition := &appsv1.ComponentDefinition{}
					Expect(cli.Get(ctx, client.ObjectKey{Name: "mysql"}, definition)).Should(Succeed())
					definition.Status.Phase = appsv1.UnavailablePhase
					Expect(cli.Update(ctx, definition)).Should(Succeed())
				}
				for _, index := range []int{0, 1, 0, 1} {
					reconcileFinished(index, original)
				}
				components[0].Spec.Configs[0].ConfigHash = ptr.To("stale-target")
				Expect(cli.Update(ctx, components[0])).Should(Succeed())
				result, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(configMaps[0])})
				Expect(err != nil || result.RequeueAfter > 0).Should(BeTrue(), "stale targets must not use completed metadata to skip missing dependencies")
			})
		}
	})

	Context("applied configurations without an independent target", func() {
		for _, name := range []string{"absent target", "target without a hash", "target from a different source", "initial configuration"} {
			It("preserves applied metadata for "+name, func() {
				ctx := context.Background()
				scheme := runtime.NewScheme()
				for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme} {
					Expect(add(scheme)).Should(Succeed())
				}
				data := map[string]string{"my.cnf": "enabled=ON\n"}
				applied, err := json.Marshal(data)
				Expect(err).Should(Succeed())
				cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "mysql-config", Namespace: "default",
					Labels: map[string]string{constant.AppInstanceLabelKey: "mysql", constant.KBAppComponentLabelKey: "mysql",
						constant.CMConfigurationTemplateNameLabelKey: "mysql-config", constant.CMConfigurationTypeLabelKey: constant.ConfigInstanceType,
						constant.CMConfigurationSpecProviderLabelKey: "mysql-config", constant.CMInsConfigurationHashLabelKey: "previous-label"},
					Annotations: map[string]string{constant.LastAppliedConfigAnnotationKey: string(applied), constant.ConfigurationRevision: "3",
						constant.UpgradePolicyAnnotationKey: "keep-policy"}}, Data: data}
				cluster := &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "mysql", Namespace: "default"},
					Spec: appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: "mysql", Replicas: 1,
						Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("other"), ConfigHash: ptr.To("other-hash")}}}}}}
				component := &appsv1.Component{ObjectMeta: metav1.ObjectMeta{Name: "mysql-mysql", Namespace: "default"},
					Spec: appsv1.ComponentSpec{Replicas: 1, Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("other"), ConfigHash: ptr.To("other-hash")}}}}
				switch name {
				case "target without a hash":
					cluster.Spec.ComponentSpecs[0].Configs = append(cluster.Spec.ComponentSpecs[0].Configs, appsv1.ClusterComponentConfig{Name: ptr.To("mysql-config")})
				case "target from a different source":
					cluster.Spec.ComponentSpecs[0].Configs = append(cluster.Spec.ComponentSpecs[0].Configs, appsv1.ClusterComponentConfig{Name: ptr.To("mysql-config"),
						ConfigHash: ptr.To("unrelated-hash"), Restart: ptr.To(true),
						ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "another-configmap"}}}})
				case "initial configuration":
					delete(cm.Annotations, constant.LastAppliedConfigAnnotationKey)
				}
				labels := cm.DeepCopy().Labels
				if name == "initial configuration" {
					labels[constant.CMInsConfigurationHashLabelKey] = *computeTargetConfigHash(nil, cm.Data)
				}
				cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm, cluster, component).Build()
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
				original := cluster.DeepCopy()
				originalComponent := component.DeepCopy()
				if name == "initial configuration" {
					Expect(cli.Delete(ctx, component)).Should(Succeed())
				}
				r := &ReconfigureReconciler{Client: cli, Scheme: scheme, Recorder: record.NewFakeRecorder(10)}
				result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
				Expect(err).Should(Succeed())
				Expect(result).Should(Equal(ctrl.Result{}))
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).Should(Succeed())
				status := parametersv1alpha1.ConfigTemplateItemDetailStatus{UpdateRevision: "3"}
				syncStatus(cm, &status, false)
				Expect(status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
				Expect(cm.Labels).Should(Equal(labels))
				Expect(cm.Annotations).Should(HaveKeyWithValue(constant.LastAppliedConfigAnnotationKey, string(applied)))
				if name == "initial configuration" {
					Expect(cm.Annotations).ShouldNot(HaveKey(constant.UpgradePolicyAnnotationKey))
				} else {
					Expect(cm.Annotations).Should(HaveKeyWithValue(constant.UpgradePolicyAnnotationKey, "keep-policy"))
				}
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).Should(Succeed())
				Expect(cluster.Spec).Should(Equal(original.Spec))
				Expect(cluster.ResourceVersion).Should(Equal(original.ResourceVersion))
				if name != "initial configuration" {
					Expect(cli.Get(ctx, client.ObjectKeyFromObject(component), component)).Should(Succeed())
					Expect(component.Spec).Should(Equal(originalComponent.Spec))
				}
			})
		}
	})

	Context("phase", func() {
		// TODO: impl
	})
})

func TestValidateLegacyReloadActionSupport(t *testing.T) {
	newParamsDef := func(name string, withReload bool) *parametersv1alpha1.ParametersDefinition {
		pd := &parametersv1alpha1.ParametersDefinition{}
		pd.Name = name
		if withReload {
			pd.Spec.ReloadAction = &parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{
					Command: []string{"bash", "-c", "reload"},
				},
			}
		}
		return pd
	}
	newITS := func(containers ...corev1.Container) *workloads.InstanceSet {
		return &workloads.InstanceSet{
			Spec: workloads.InstanceSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: containers,
					},
				},
			},
		}
	}

	tests := []struct {
		name    string
		rctx    *reconcileContext
		patch   *parameterscore.ConfigPatchInfo
		wantErr string
	}{
		{
			name: "allow config without reload action",
			rctx: &reconcileContext{
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql", false),
				},
			},
			patch: &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
		},
		{
			name: "allow existing instance with legacy config manager",
			rctx: &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
				},
				its: newITS(corev1.Container{
					Name: "config-manager",
					Ports: []corev1.ContainerPort{{
						Name:          "config-manager",
						ContainerPort: 9901,
					}},
				}),
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params", true),
				},
			},
			patch: &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
		},
		{
			name: "reject new instance with legacy reload action",
			rctx: &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
				},
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params", true),
				},
			},
			patch:   &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
			wantErr: "legacy reloadAction requires an existing instanceSet with config-manager injected",
		},
		{
			name: "reject legacy config manager without port",
			rctx: &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
				},
				its: newITS(corev1.Container{
					Name: "config-manager",
				}),
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params", true),
				},
			},
			patch:   &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
			wantErr: "legacy config-manager container has no reachable port",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateLegacyReloadActionSupport(tt.rctx, tt.patch)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tt.wantErr, err.Error())
			}
		})
	}
}

func TestValidateLegacyReloadActionSupportWithClusterAnnotation(t *testing.T) {
	newParamsDef := func(name string, withReload bool) *parametersv1alpha1.ParametersDefinition {
		pd := &parametersv1alpha1.ParametersDefinition{}
		pd.Name = name
		if withReload {
			pd.Spec.ReloadAction = &parametersv1alpha1.ReloadAction{
				ShellTrigger: &parametersv1alpha1.ShellTrigger{
					Command: []string{"bash", "-c", "reload"},
				},
			}
		}
		return pd
	}
	newITS := func(containers ...corev1.Container) *workloads.InstanceSet {
		return &workloads.InstanceSet{
			Spec: workloads.InstanceSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: containers,
					},
				},
			},
		}
	}
	newCluster := func(annotationValue string) *appsv1.Cluster {
		cluster := &appsv1.Cluster{}
		if annotationValue == "" {
			return cluster
		}
		cluster.Annotations = map[string]string{
			constant.LegacyConfigManagerRequiredAnnotationKey: annotationValue,
		}
		return cluster
	}

	tests := []struct {
		name    string
		rctx    *reconcileContext
		patch   *parameterscore.ConfigPatchInfo
		wantErr string
	}{
		{
			name: "allow config without reload action",
			rctx: &reconcileContext{
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql", false),
				},
			},
			patch: &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
		},
		{
			name: "allow existing instance with legacy config manager and cluster marker",
			rctx: &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
					ClusterObj:  newCluster("true"),
				},
				its: newITS(corev1.Container{
					Name: "config-manager",
					Ports: []corev1.ContainerPort{{
						Name:          "config-manager",
						ContainerPort: 9901,
					}},
				}),
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params", true),
				},
			},
			patch: &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
		},
		{
			name: "reject when cluster annotation is not enabled",
			rctx: &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
					ClusterObj:  newCluster("false"),
				},
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params", true),
				},
			},
			patch:   &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
			wantErr: `cluster annotation "parameters.kubeblocks.io/legacy-config-manager-required" is not enabled`,
		},
		{
			name: "reject legacy config manager without port",
			rctx: &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
					ClusterObj:  newCluster("true"),
				},
				its: newITS(corev1.Container{
					Name: "config-manager",
				}),
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params", true),
				},
			},
			patch:   &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}},
			wantErr: "legacy config-manager container has no reachable port",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateLegacyReloadActionSupport(tt.rctx, tt.patch)
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tt.wantErr, err.Error())
			}
		})
	}
}

func TestValidateLegacyReloadActionSupportWithUnknownClusterAnnotation(t *testing.T) {
	newParamsDef := func(name string) *parametersv1alpha1.ParametersDefinition {
		pd := &parametersv1alpha1.ParametersDefinition{}
		pd.Name = name
		pd.Spec.ReloadAction = &parametersv1alpha1.ReloadAction{
			ShellTrigger: &parametersv1alpha1.ShellTrigger{
				Command: []string{"bash", "-c", "reload"},
			},
		}
		return pd
	}
	newITS := func(containers ...corev1.Container) *workloads.InstanceSet {
		return &workloads.InstanceSet{
			Spec: workloads.InstanceSetSpec{
				Template: corev1.PodTemplateSpec{
					Spec: corev1.PodSpec{
						Containers: containers,
					},
				},
			},
		}
	}

	tests := []struct {
		name    string
		its     *workloads.InstanceSet
		wantErr string
	}{
		{
			name: "allow existing runtime during upgrade race when annotation is missing",
			its: newITS(corev1.Container{
				Name: "config-manager",
				Ports: []corev1.ContainerPort{{
					Name:          "config-manager",
					ContainerPort: 9901,
				}},
			}),
		},
		{
			name:    "reject when annotation is missing and runtime is absent",
			wantErr: "legacy reloadAction requires an existing instanceSet with config-manager injected",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rctx := &reconcileContext{
				ResourceFetcher: parameters.ResourceFetcher[reconcileContext]{
					ResourceCtx: &render.ResourceCtx{ComponentName: "mysql"},
					ClusterObj:  &appsv1.Cluster{},
				},
				its: tt.its,
				parametersDefs: map[string]*parametersv1alpha1.ParametersDefinition{
					"my.cnf": newParamsDef("mysql-params"),
				},
			}
			err := validateLegacyReloadActionSupport(rctx, &parameterscore.ConfigPatchInfo{UpdateConfig: map[string][]byte{"my.cnf": []byte(`{}`)}})
			if tt.wantErr == "" {
				if err != nil {
					t.Fatalf("expected no error, got %v", err)
				}
				return
			}
			if err == nil {
				t.Fatalf("expected error containing %q, got nil", tt.wantErr)
			}
			if !strings.Contains(err.Error(), tt.wantErr) {
				t.Fatalf("expected error containing %q, got %q", tt.wantErr, err.Error())
			}
		})
	}
}

func TestNeedRestartAllowsTemplateReconfigure(t *testing.T) {
	patch := &parameterscore.ConfigPatchInfo{
		UpdateConfig: map[string][]byte{
			"my.cnf": []byte(`{"mysqld":{"binlog_expire_logs_seconds":432000}}`),
		},
	}
	paramsDefs := map[string]*parametersv1alpha1.ParametersDefinition{
		"my.cnf": {
			Spec: parametersv1alpha1.ParametersDefinitionSpec{},
		},
	}
	configSpec := &appsv1.ComponentFileTemplate{
		Name: "mysql-replication-config",
		Reconfigure: &appsv1.Action{
			Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
		},
	}

	if got := needRestart(paramsDefs, patch, configSpec); got {
		t.Fatalf("expected template reconfigure action to avoid forced restart")
	}
}

func TestResolveReconfigurePolicyUsesTemplateReconfigureForDynamicUpdate(t *testing.T) {
	r := &ReconfigureReconciler{}
	pd := &parametersv1alpha1.ParametersDefinitionSpec{
		DynamicParameters: []string{"binlog_expire_logs_seconds"},
	}
	configSpec := &appsv1.ComponentFileTemplate{
		Name: "mysql-replication-config",
		Reconfigure: &appsv1.Action{
			Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
		},
	}

	policy, err := r.resolveReconfigurePolicy(
		`{"mysqld":{"binlog_expire_logs_seconds":432000}}`,
		&parametersv1alpha1.FileFormatConfig{
			Format: parametersv1alpha1.Ini,
			FormatterAction: parametersv1alpha1.FormatterAction{
				IniConfig: &parametersv1alpha1.IniConfig{
					SectionName: "mysqld",
				},
			},
		},
		pd,
		configSpec,
	)
	if err != nil {
		t.Fatalf("resolveReconfigurePolicy returned error: %v", err)
	}
	if policy != reconfigure.SyncDynamicReloadPolicy {
		t.Fatalf("expected %q, got %q", reconfigure.SyncDynamicReloadPolicy, policy)
	}
}

func TestResolveReconfigurePolicyUsesTemplateReconfigureForStaticReloadBeforeRestart(t *testing.T) {
	r := &ReconfigureReconciler{}
	pd := &parametersv1alpha1.ParametersDefinitionSpec{
		ReloadStaticParamsBeforeRestart: ptr.To(true),
	}
	configSpec := &appsv1.ComponentFileTemplate{
		Name: "mysql-replication-config",
		Reconfigure: &appsv1.Action{
			Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
		},
	}

	policy, err := r.resolveReconfigurePolicy(
		`{"mysqld":{"performance_schema":"ON"}}`,
		&parametersv1alpha1.FileFormatConfig{
			Format: parametersv1alpha1.Ini,
			FormatterAction: parametersv1alpha1.FormatterAction{
				IniConfig: &parametersv1alpha1.IniConfig{
					SectionName: "mysqld",
				},
			},
		},
		pd,
		configSpec,
	)
	if err != nil {
		t.Fatalf("resolveReconfigurePolicy returned error: %v", err)
	}
	if policy != reconfigure.DynamicReloadAndRestartPolicy {
		t.Fatalf("expected %q, got %q", reconfigure.DynamicReloadAndRestartPolicy, policy)
	}
}

func TestResolveReconfigurePolicyUsesTemplateReconfigureForSplitMixedUpdate(t *testing.T) {
	r := &ReconfigureReconciler{}
	pd := &parametersv1alpha1.ParametersDefinitionSpec{
		DynamicParameters:     []string{"binlog_expire_logs_seconds"},
		MergeReloadAndRestart: ptr.To(false),
	}
	configSpec := &appsv1.ComponentFileTemplate{
		Name: "mysql-replication-config",
		Reconfigure: &appsv1.Action{
			Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
		},
	}

	policy, err := r.resolveReconfigurePolicy(
		`{"mysqld":{"binlog_expire_logs_seconds":"432000","performance_schema":"ON"}}`,
		&parametersv1alpha1.FileFormatConfig{
			Format: parametersv1alpha1.Ini,
			FormatterAction: parametersv1alpha1.FormatterAction{
				IniConfig: &parametersv1alpha1.IniConfig{
					SectionName: "mysqld",
				},
			},
		},
		pd,
		configSpec,
	)
	if err != nil {
		t.Fatalf("resolveReconfigurePolicy returned error: %v", err)
	}
	if policy != reconfigure.DynamicReloadAndRestartPolicy {
		t.Fatalf("expected %q, got %q", reconfigure.DynamicReloadAndRestartPolicy, policy)
	}
}

func TestResolveReconfigurePolicyKeepsStaticOnlyUpdateAsRestartWhenMergeIsDisabled(t *testing.T) {
	r := &ReconfigureReconciler{}
	pd := &parametersv1alpha1.ParametersDefinitionSpec{
		DynamicParameters:     []string{"binlog_expire_logs_seconds"},
		MergeReloadAndRestart: ptr.To(false),
	}
	configSpec := &appsv1.ComponentFileTemplate{
		Name: "mysql-replication-config",
		Reconfigure: &appsv1.Action{
			Exec: &appsv1.ExecAction{Command: []string{"bash", "-c", "reload"}},
		},
	}

	policy, err := r.resolveReconfigurePolicy(
		`{"mysqld":{"table_open_cache_instances":"8"}}`,
		&parametersv1alpha1.FileFormatConfig{
			Format: parametersv1alpha1.Ini,
			FormatterAction: parametersv1alpha1.FormatterAction{
				IniConfig: &parametersv1alpha1.IniConfig{
					SectionName: "mysqld",
				},
			},
		},
		pd,
		configSpec,
	)
	if err != nil {
		t.Fatalf("resolveReconfigurePolicy returned error: %v", err)
	}
	if policy != reconfigure.RestartPolicy {
		t.Fatalf("expected %q, got %q", reconfigure.RestartPolicy, policy)
	}
}

func TestSkippedReload(t *testing.T) {
	for _, shard := range []bool{false, true} {
		t.Run(fmt.Sprintf("shard=%t", shard), func(t *testing.T) {
			g := NewWithT(t)
			ctx := context.Background()
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme, workloads.AddToScheme} {
				g.Expect(add(scheme)).To(Succeed())
			}
			const name, file = "mysql-config", "my.cnf"
			short := "mysql"
			if shard {
				short = "mysql-aaa"
			}
			meta := func(n string) metav1.ObjectMeta {
				return metav1.ObjectMeta{Name: n, Namespace: "default", Labels: constant.GetCompLabels("db", short)}
			}
			template := appsv1.ComponentFileTemplate{Name: name, Template: "template", Namespace: "default", ExternalManaged: ptr.To(true),
				Reconfigure: &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}}
			def := &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
				Spec:   appsv1.ComponentDefinitionSpec{Configs: []appsv1.ComponentFileTemplate{template}},
				Status: appsv1.ComponentDefinitionStatus{Phase: appsv1.AvailablePhase}}
			pd := &parametersv1alpha1.ParametersDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
				Spec: parametersv1alpha1.ParametersDefinitionSpec{ComponentDef: def.Name, TemplateName: name, FileName: file,
					DynamicParameters: []string{"connect_timeout", "expire_logs_days"},
					FileFormatConfig: &parametersv1alpha1.FileFormatConfig{Format: parametersv1alpha1.Ini,
						FormatterAction: parametersv1alpha1.FormatterAction{IniConfig: &parametersv1alpha1.IniConfig{SectionName: "mysqld"}}}},
				Status: parametersv1alpha1.ParametersDefinitionStatus{Phase: parametersv1alpha1.PDAvailablePhase}}
			cp := &parametersv1alpha1.ComponentParameter{ObjectMeta: meta(parameterscore.GenerateComponentConfigurationName("db", short)),
				Spec: parametersv1alpha1.ComponentParameterSpec{ClusterName: "db", ComponentName: short,
					ConfigItemDetails: []parametersv1alpha1.ConfigTemplateItemDetail{{Name: name, ConfigSpec: &template}}}}
			cp.Generation, cp.Finalizers = 38, []string{constant.ConfigFinalizerName}
			cp.Status.ConfigurationItemStatus = []parametersv1alpha1.ConfigTemplateItemDetailStatus{{Name: name, Phase: parametersv1alpha1.CMergedPhase, UpdateRevision: "38", LastDoneRevision: "34"}}
			cm := &corev1.ConfigMap{ObjectMeta: meta(parameterscore.GetComponentCfgName("db", short, name)), Data: map[string]string{file: "[mysqld]\nconnect_timeout=19\n"}}
			cm.Labels[constant.CMConfigurationTypeLabelKey] = constant.ConfigInstanceType
			g.Expect(updateConfigLabels(cm, cp.Spec.ConfigItemDetails[0], 1, "38")).To(Succeed())
			asJSON := func(v any) string {
				b, err := json.Marshal(v)
				g.Expect(err).NotTo(HaveOccurred())
				return string(b)
			}
			cm.Annotations[constant.LastAppliedConfigAnnotationKey] = asJSON(cm.Data)
			cm.Annotations[parameterscore.GenerateRevisionPhaseKey("34")] = asJSON(parameters.Result{Phase: parametersv1alpha1.CFinishedPhase, Revision: "34", ExecResult: reconfigure.StatusNone})
			key := parameterscore.GenerateRevisionPhaseKey("38")
			old := appsv1.ClusterComponentConfig{Name: ptr.To(name), ConfigHash: ptr.To("failed"), Reconfigure: ptr.To(true),
				ReconfigureArgs: [][]string{{"connect_timeout", "30"}, {"expire_logs_days", "1"}}}
			spec := appsv1.ClusterComponentSpec{Name: short, ComponentDef: def.Name, Replicas: 2, Configs: []appsv1.ClusterComponentConfig{old}}
			cluster := &appsv1.Cluster{ObjectMeta: meta("db")}
			comp := &appsv1.Component{ObjectMeta: meta("db-" + short), Spec: appsv1.ComponentSpec{CompDef: def.Name, Replicas: 2, Configs: []appsv1.ClusterComponentConfig{old}}}
			comp.Generation = 1
			comp.Annotations = map[string]string{constant.KBAppClusterUIDKey: "uid"}
			comp.Spec.Configs[0].ConfigMap = &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}
			if shard {
				cluster.Spec.Shardings = []appsv1.ClusterSharding{{Name: "mysql", Shards: 1, Template: spec}}
				comp.Labels[constant.KBAppShardingNameLabelKey] = "mysql"
			} else {
				cluster.Spec.ComponentSpecs = []appsv1.ClusterComponentSpec{spec}
			}
			its := &workloads.InstanceSet{ObjectMeta: meta(comp.Name), Spec: workloads.InstanceSetSpec{Replicas: ptr.To(int32(2))}}
			tpl := &corev1.ConfigMap{ObjectMeta: meta(template.Template), Data: cm.Data}
			cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cp).WithObjects(cluster, comp, def, pd, cp, cm, its, tpl).Build()
			rec := record.NewFakeRecorder(20)
			checkCP := func(phase parametersv1alpha1.ParameterPhase, done string) {
				t.Helper()
				r := &ComponentParameterReconciler{Client: cli, Scheme: scheme, Recorder: rec}
				_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cp)})
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
				g.Expect(cp.Status.Phase).To(Equal(phase))
				g.Expect(cp.Status.ConfigurationItemStatus[0].LastDoneRevision).To(Equal(done))
			}
			// Publish the skip immediately before the owner update. CP can see
			// either target before Reconfigure retries its conflicting phase patch.
			var restored appsv1.ClusterComponentConfig
			writes := 0
			owner := interceptor.NewClient(cli, interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					writes++
					g.Expect(writes).To(Equal(1))
					switch v := obj.(type) {
					case *appsv1.Cluster:
						g.Expect(shard).To(BeFalse())
						restored = v.Spec.ComponentSpecs[0].Configs[0]
					case *appsv1.Component:
						g.Expect(shard).To(BeTrue())
						restored = v.Spec.Configs[0]
					}
					g.Expect(c.Get(ctx, client.ObjectKeyFromObject(cm), cm)).To(Succeed())
					cm.Annotations[key] = asJSON(unReconciled(parametersv1alpha1.CFinishedPhase, "38", configurationNoChangedMessage))
					g.Expect(c.Update(ctx, cm)).To(Succeed())
					checkCP(parametersv1alpha1.CRunningPhase, "34")
					return c.Update(ctx, obj, opts...)
				},
			})
			req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)}
			r := &ReconfigureReconciler{Client: owner, Scheme: scheme, Recorder: rec}
			_, err := r.Reconcile(ctx, req)
			g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected a stale CM status patch, got %v", err)
			g.Expect(restored.ConfigHash).To(Equal(computeTargetConfigHash(nil, cm.Data)))
			g.Expect(restored.ReconfigureArgs).To(Equal([][]string{{"connect_timeout", "19"}, {"expire_logs_days"}}))
			checkCP(parametersv1alpha1.CRunningPhase, "34")
			run := func() parameters.Result {
				t.Helper()
				_, err := r.Reconcile(ctx, req)
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).To(Succeed())
				return parseResult(cm.Annotations[key], "38")
			}
			g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
			// A previously consumed skip must not survive a corrected Retry.
			cp.Status.ConfigurationItemStatus[0].LastDoneRevision = "38"
			g.Expect(cli.Status().Update(ctx, cp)).To(Succeed())
			// Apps can advance the Component generation before CP sees the retry.
			g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(comp), comp)).To(Succeed())
			comp.Generation++
			g.Expect(cli.Update(ctx, comp)).To(Succeed())
			checkCP(parametersv1alpha1.CRunningPhase, "34")
			its.Spec.Configs = []workloads.ConfigTemplate{{Name: name, ConfigHash: restored.ConfigHash, Reconfigure: template.Reconfigure, ReconfigureArgs: restored.ReconfigureArgs}}
			its.Status.InstanceStatus = []workloads.InstanceStatus{
				{PodName: comp.Name + "-0", Configs: []workloads.InstanceConfigStatus{{Name: name,
					Reconfigure: &workloads.ReconfigureStatus{ConfigHash: *old.ConfigHash, Result: workloads.ReconfigureFailed}}}},
				{PodName: comp.Name + "-1", Configs: []workloads.InstanceConfigStatus{{Name: name, ConfigHash: restored.ConfigHash}}},
			}
			g.Expect(cli.Update(ctx, its)).To(Succeed())
			pending := run()
			g.Expect(pending.Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
			g.Expect(pending.SucceedCount).To(BeZero())
			checkCP(parametersv1alpha1.CRunningPhase, "34")
			// A pruned success cannot be reconstructed from a failed or pending revision.
			delete(cm.Annotations, parameterscore.GenerateRevisionPhaseKey("34"))
			g.Expect(cli.Update(ctx, cm)).To(Succeed())
			cp.Status.ConfigurationItemStatus[0].LastDoneRevision = "38"
			g.Expect(cli.Status().Update(ctx, cp)).To(Succeed())
			checkCP(parametersv1alpha1.CRunningPhase, "")
			// The second instance still reports the original hash without confirming the restore.
			its.Status.InstanceStatus[0].Configs[0] = workloads.InstanceConfigStatus{Name: name, ConfigHash: restored.ConfigHash}
			its.Status.InstanceStatus[0].UpToDate = true
			g.Expect(cli.Update(ctx, its)).To(Succeed())
			pending = run()
			g.Expect(pending.Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
			g.Expect(pending.SucceedCount).To(Equal(int32(1)))
			checkCP(parametersv1alpha1.CRunningPhase, "")
			its.Status.InstanceStatus[1].UpToDate = true
			g.Expect(cli.Update(ctx, its)).To(Succeed())
			g.Expect(run().ExecResult).To(Equal(reconfigure.StatusNone))
			checkCP(parametersv1alpha1.CFinishedPhase, "38")
			g.Expect(cp.Status.ConfigurationItemStatus[0].ReconcileDetail.Policy).To(Equal(string(reconfigure.NonePolicy)))
			g.Expect(run().ExecResult).To(Equal(reconfigure.StatusNone))
			g.Expect(writes).To(Equal(1))
		})
	}
}

type reloadFeedbackCase struct {
	name                  string
	editBoth, editOther   bool
	restoreObservation    string
	restart, reloadStatic bool
	absentStatic          bool
	mandatoryRestart      bool
	staticListOnly        bool
}

func TestTemplateReloadFeedback(t *testing.T) {
	for _, tc := range []reloadFeedbackCase{
		{name: "single file"},
		{name: "template requires restart", mandatoryRestart: true},
		{name: "unrelated static exclusion list", staticListOnly: true, restoreObservation: "pending"},
		{name: "both files", editBoth: true, restoreObservation: "failed"},
		{name: "restore pending instance results", restoreObservation: "pending"},
		{name: "restore pending spec propagation", restoreObservation: "lagging"},
		{name: "restore already applied", restoreObservation: "applied"},
		{name: "restore alongside another file", editOther: true},
		{name: "reload before restart", restart: true},
		{name: "restore static value before restart", restart: true, reloadStatic: true},
		{name: "remove static value before restart", restart: true, reloadStatic: true, absentStatic: true},
		{name: "remove static value alongside another file", restart: true, reloadStatic: true, absentStatic: true, editOther: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.check(t)
		})
	}
}

func (tc reloadFeedbackCase) check(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()
	const clusterName, componentName, name, file = "db", "mysql", "config", "my.cnf"
	template := appsv1.ComponentFileTemplate{Name: name, Template: "template", VolumeName: "config", ExternalManaged: ptr.To(true),
		Reconfigure: &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}}
	if tc.mandatoryRestart {
		template.RestartOnFileChange = ptr.To(true)
	}
	def := &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
		Spec:   appsv1.ComponentDefinitionSpec{Configs: []appsv1.ComponentFileTemplate{template}},
		Status: appsv1.ComponentDefinitionStatus{Phase: appsv1.AvailablePhase}}
	pd := &parametersv1alpha1.ParametersDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
		Spec: parametersv1alpha1.ParametersDefinitionSpec{ComponentDef: def.Name, TemplateName: name, FileName: file,
			DynamicParameters: []string{"connect_timeout", "expire_logs_days", "sql_mode"},
			FileFormatConfig: &parametersv1alpha1.FileFormatConfig{Format: parametersv1alpha1.Ini,
				FormatterAction: parametersv1alpha1.FormatterAction{IniConfig: &parametersv1alpha1.IniConfig{SectionName: "mysqld"}}}},
		Status: parametersv1alpha1.ParametersDefinitionStatus{Phase: parametersv1alpha1.PDAvailablePhase}}
	meta := func(n string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: n, Namespace: "default", Labels: constant.GetCompLabels(clusterName, componentName)}
	}
	cp := &parametersv1alpha1.ComponentParameter{ObjectMeta: meta(parameterscore.GenerateComponentConfigurationName(clusterName, componentName)),
		Spec: parametersv1alpha1.ComponentParameterSpec{ClusterName: clusterName, ComponentName: componentName,
			ConfigItemDetails: []parametersv1alpha1.ConfigTemplateItemDetail{{Name: name, ConfigSpec: &template}}}}
	cm := &corev1.ConfigMap{ObjectMeta: meta(parameterscore.GetComponentCfgName(clusterName, componentName, name))}
	cm.Labels[constant.CMConfigurationTemplateNameLabelKey] = template.Template
	cm.Labels[constant.CMConfigurationTypeLabelKey] = constant.ConfigInstanceType
	cm.Labels[constant.CMConfigurationSpecProviderLabelKey] = name
	initial := map[string]string{file: "[mysqld]\nconnect_timeout=10\nsql_mode=STRICT\n"}
	const extra = "extra.cnf"
	if tc.editOther || tc.restoreObservation != "" {
		initial[extra] = "[mysqld]\nmax_connections=20\n"
	}
	if tc.restart {
		if !tc.absentStatic {
			initial[file] += "static_option=OFF\n"
		}
		pd.Spec.MergeReloadAndRestart = ptr.To(false)
		pd.Spec.ReloadStaticParamsBeforeRestart = ptr.To(tc.reloadStatic)
	}
	applied, err := json.Marshal(initial)
	g.Expect(err).NotTo(HaveOccurred())
	cm.Annotations = map[string]string{constant.ConfigurationRevision: "2", constant.LastAppliedConfigAnnotationKey: string(applied)}
	cm.Data = map[string]string{file: "[mysqld]\nconnect_timeout=20\nexpire_logs_days=1\nsql_mode=\n"}
	cluster := &appsv1.Cluster{ObjectMeta: meta(clusterName), Spec: appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: componentName, ComponentDef: def.Name, Replicas: 2}}}}
	comp := &appsv1.Component{ObjectMeta: meta(constant.GenerateClusterComponentName(clusterName, componentName)), Spec: appsv1.ComponentSpec{CompDef: def.Name, Replicas: 2}}
	its := &workloads.InstanceSet{ObjectMeta: meta(constant.GenerateWorkloadNamePattern(clusterName, componentName)), Spec: workloads.InstanceSetSpec{Replicas: ptr.To(int32(2))}}
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme, workloads.AddToScheme} {
		g.Expect(add(scheme)).To(Succeed())
	}
	its.Spec.Template.Spec.Containers = []corev1.Container{{Name: "mysql", VolumeMounts: []corev1.VolumeMount{{Name: "config", MountPath: "/etc/mysql"}}}}
	builder := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster, comp, cp, cm, def, pd, its)
	if tc.editOther || tc.restoreObservation != "" {
		other := pd.DeepCopy()
		other.Name = "extra"
		other.Spec.FileName = extra
		other.Spec.DynamicParameters = []string{"max_connections"}
		if tc.staticListOnly {
			other.Spec.DynamicParameters = nil
			other.Spec.StaticParameters = []string{"port"}
		}
		builder.WithObjects(other)
		cm.Data[extra] = initial[extra]
		if tc.editBoth {
			cm.Data[extra] = "[mysqld]\nmax_connections=30\n"
		}
	}
	if tc.restart {
		cm.Data[file] += "static_option=ON\n"
	}
	cli := builder.Build()
	r := &ReconfigureReconciler{Client: cli, Recorder: record.NewFakeRecorder(20)}
	run := func() parameters.Result {
		t.Helper()
		_, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(cm)})
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(cm), cm)).To(Succeed())
		g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
		rev := cm.Annotations[constant.ConfigurationRevision]
		return parseResult(cm.Annotations[parameterscore.GenerateRevisionPhaseKey(rev)], rev)
	}
	target := func() appsv1.ClusterComponentConfig { return cluster.Spec.ComponentSpecs[0].Configs[0] }
	propagate := func() {
		cfg := target()
		if tc.mandatoryRestart {
			// Apps preserves the template's mandatory restart.
			cfg.Restart = ptr.To(true)
		}
		its.Spec.Configs = []workloads.ConfigTemplate{{Name: name, ConfigHash: cfg.ConfigHash, Restart: cfg.Restart, Parameters: cfg.Variables, ReconfigureArgs: cfg.ReconfigureArgs, Reconfigure: template.Reconfigure}}
		its.Status.ObservedGeneration = its.Generation
		g.Expect(cli.Update(ctx, its)).To(Succeed())
	}
	g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
	checkTarget := func(args [][]string, otherValue string) {
		t.Helper()
		checksum := func(key string) string {
			return fmt.Sprintf("/etc/mysql/%s:%x", key, sha256.Sum256([]byte(cm.Data[key])))
		}
		sums := checksum(file)
		if otherValue != "" {
			args = [][]string{args[0], args[1], {"max_connections", otherValue}, args[2]}
			sums = checksum(extra) + "," + sums
		}
		if tc.reloadStatic {
			arg := []string{"static_option", "ON"}
			if cm.Annotations[constant.ConfigurationRevision] == "3" {
				arg[1] = "OFF"
				if tc.absentStatic {
					arg = arg[:1]
				}
			}
			args = append(args, arg)
		}
		g.Expect(target().ReconfigureArgs).To(Equal(args))
		g.Expect(target().Variables["KB_CONFIG_FILES_UPDATED"]).To(Equal(sums))
		g.Expect(target().Restart).To(HaveValue(Equal(tc.restart)))
	}
	otherValue := ""
	if tc.editBoth {
		otherValue = "30"
	}
	checkTarget([][]string{{"connect_timeout", "20"}, {"expire_logs_days", "1"}, {"sql_mode", ""}}, otherValue)
	failedHash := target().ConfigHash
	its.Status.InstanceStatus = []workloads.InstanceStatus{
		{PodName: "db-mysql-0", UpToDate: true, Configs: []workloads.InstanceConfigStatus{{Name: name, ConfigHash: failedHash}}},
		{PodName: "db-mysql-1", Configs: []workloads.InstanceConfigStatus{{Name: name, Reconfigure: &workloads.ReconfigureStatus{ConfigHash: *failedHash, Result: workloads.ReconfigureFailed}}}},
	}
	propagate()
	if tc.restart || tc.mandatoryRestart {
		its.Spec.Configs[0].Restart = ptr.To(false)
		g.Expect(cli.Update(ctx, its)).To(Succeed())
		g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
		propagate()
	}
	if tc.editBoth {
		its.Spec.Configs[0].ReconfigureArgs = target().ReconfigureArgs[:1]
		g.Expect(cli.Update(ctx, its)).To(Succeed())
		g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
		propagate()
		its.Spec.Configs[0].Parameters = nil
		g.Expect(cli.Update(ctx, its)).To(Succeed())
		g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
		propagate()
	}
	failed := run()
	g.Expect(failed.Phase).To(Equal(parametersv1alpha1.CFailedAndPausePhase))
	g.Expect(failed.ExecResult).To(Equal("ActionFailed"))
	g.Expect(failed.SucceedCount).To(Equal(int32(1)))
	g.Expect(cm.Annotations[constant.DisableUpgradeInsConfigurationAnnotationKey]).NotTo(Equal("true"))
	g.Expect(cm.Annotations[constant.LastAppliedConfigAnnotationKey]).To(Equal(string(applied)))
	its.Status.InstanceStatus[0].UpToDate = false
	its.Status.InstanceStatus[0].Configs[0] = workloads.InstanceConfigStatus{Name: name, Reconfigure: &workloads.ReconfigureStatus{ConfigHash: *failedHash, Result: workloads.ReconfigureUnknown}}
	g.Expect(cli.Update(ctx, its)).To(Succeed())
	unknown := run()
	g.Expect(unknown.ExecResult).To(Equal("OutcomeUnknown"))
	g.Expect(unknown.Message).To(ContainSubstring("db-mysql-0"))
	g.Expect(unknown.Message).To(ContainSubstring("db-mysql-1"))
	stale := &parametersv1alpha1.ConfigTemplateItemDetailStatus{UpdateRevision: "1", Phase: parametersv1alpha1.CFinishedPhase}
	syncStatus(cm, stale, true)
	g.Expect(stale.Phase).To(Equal(parametersv1alpha1.CFailedAndPausePhase))
	g.Expect(stale.ReconcileDetail.ExecResult).To(Equal("OutcomeUnknown"))
	g.Expect(stale.UpdateRevision).To(Equal("2"))
	g.Expect(stale.ReconcileDetail.CurrentRevision).To(Equal(stale.UpdateRevision))
	cm.Data = initial
	if tc.restart && !tc.reloadStatic {
		// A new static value still requires restart after the dynamic keys are restored.
		cm.Data[file] = strings.ReplaceAll(initial[file], "static_option=OFF", "static_option=NEW")
	}
	if tc.editOther {
		cm.Data[extra] = "[mysqld]\nmax_connections=30\n"
		otherValue = "30"
	} else if tc.editBoth {
		otherValue = "20"
	}
	cm.Annotations[constant.ConfigurationRevision] = "3"
	g.Expect(cli.Update(ctx, cm)).To(Succeed())
	g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
	checkTarget([][]string{{"connect_timeout", "10"}, {"expire_logs_days"}, {"sql_mode", "STRICT"}}, otherValue)
	if tc.restoreObservation != "" {
		// The restore has the last-applied hash. Only a fully observed target
		// lets a later update to extra.cnf omit the keys from my.cnf.
		applied := workloads.InstanceConfigStatus{Name: name, ConfigHash: target().ConfigHash}
		switch tc.restoreObservation {
		case "failed":
			its.Status.InstanceStatus[0].Configs[0] = applied
			its.Status.InstanceStatus[1].Configs[0] = workloads.InstanceConfigStatus{Name: name, Reconfigure: &workloads.ReconfigureStatus{
				ConfigHash: *target().ConfigHash, Result: workloads.ReconfigureFailed,
			}}
			propagate()
			g.Expect(run().ExecResult).To(Equal("ActionFailed"))
		case "pending":
			its.Status.InstanceStatus[0].Configs[0] = applied
			its.Status.InstanceStatus[1].Configs[0] = workloads.InstanceConfigStatus{Name: name}
			propagate()
			g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
		case "lagging", "applied":
			for i := range its.Status.InstanceStatus {
				its.Status.InstanceStatus[i].UpToDate = true
				its.Status.InstanceStatus[i].Configs[0] = applied
			}
			if tc.restoreObservation == "applied" {
				propagate()
				g.Expect(run().Phase).To(Equal(parametersv1alpha1.CFinishedPhase))
			} else {
				// Old instance hashes alone cannot confirm the current action.
				g.Expect(cli.Update(ctx, its)).To(Succeed())
			}
		}
		cm.Data[extra] = "[mysqld]\nmax_connections=40\n"
		cm.Annotations[constant.ConfigurationRevision] = "4"
		g.Expect(cli.Update(ctx, cm)).To(Succeed())
		g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
		if tc.restoreObservation == "applied" {
			g.Expect(target().ReconfigureArgs).To(Equal([][]string{{"max_connections", "40"}}))
			g.Expect(target().Variables["KB_CONFIG_FILES_UPDATED"]).To(Equal(fmt.Sprintf("/etc/mysql/%s:%x", extra, sha256.Sum256([]byte(cm.Data[extra])))))
		} else {
			checkTarget([][]string{{"connect_timeout", "10"}, {"expire_logs_days"}, {"sql_mode", "STRICT"}}, "40")
		}
	}
	version := cluster.ResourceVersion
	g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
	g.Expect(cluster.ResourceVersion).To(Equal(version))
	for i := range its.Status.InstanceStatus {
		its.Status.InstanceStatus[i].UpToDate = true
		its.Status.InstanceStatus[i].Configs[0] = workloads.InstanceConfigStatus{Name: name, ConfigHash: target().ConfigHash}
	}
	// Old instance hashes cannot complete the new target before its arguments arrive.
	g.Expect(cli.Update(ctx, its)).To(Succeed())
	g.Expect(run().Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
	if tc.restart || tc.mandatoryRestart {
		// Only the replacement publishes the matching hash for a restart target.
		its.Status.InstanceStatus[1].UpToDate = false
		its.Status.InstanceStatus[1].Configs[0].ConfigHash = nil
		propagate()
		waiting := run()
		g.Expect(waiting.Phase).To(Equal(parametersv1alpha1.CUpgradingPhase))
		g.Expect(waiting.SucceedCount).To(Equal(int32(1)))
		its.Status.InstanceStatus[1].UpToDate = true
		its.Status.InstanceStatus[1].Configs[0].ConfigHash = target().ConfigHash
	}
	propagate()
	g.Expect(run().Phase).To(Equal(parametersv1alpha1.CFinishedPhase))
	g.Expect(cluster.ResourceVersion).To(Equal(version))
}
