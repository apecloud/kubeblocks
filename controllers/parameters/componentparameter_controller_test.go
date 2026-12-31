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
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	. "github.com/onsi/gomega/gstruct"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	opscontroller "github.com/apecloud/kubeblocks/controllers/operations"
	"github.com/apecloud/kubeblocks/pkg/constant"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	"github.com/apecloud/kubeblocks/pkg/parameters/core"
	"github.com/apecloud/kubeblocks/pkg/parameters/unstructured"
	cfgutil "github.com/apecloud/kubeblocks/pkg/parameters/util"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testparameters "github.com/apecloud/kubeblocks/pkg/testutil/parameters"
)

type componentParameterPatchClient struct {
	client.Client
	beforePatch func() error
	afterPatch  func() error
}

func (c componentParameterPatchClient) Patch(ctx context.Context, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
	_, parameter := obj.(*parametersv1alpha1.ComponentParameter)
	if parameter && c.beforePatch != nil {
		if err := c.beforePatch(); err != nil {
			return err
		}
	}
	if err := c.Client.Patch(ctx, obj, patch, opts...); err != nil {
		return err
	}
	if parameter && c.afterPatch != nil {
		return c.afterPatch()
	}
	return nil
}

var _ = Describe("ComponentParameter Controller", func() {
	BeforeEach(cleanEnv)

	AfterEach(cleanEnv)

	Context("reconcile", func() {
		It("should reconcile success", func() {
			_, _, _, _, itsObj := mockReconcileResource()

			By("wait for component parameter to be ready")
			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
				status := parameters.GetItemStatus(&cfg.Status, configSpecName)
				g.Expect(status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			By("update parameters")
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"max_connections": cfgutil.ToPointer("1000"),
						"gtid_mode":       cfgutil.ToPointer("ON"),
					},
				}
			})).Should(Succeed())

			By("check component parameter status is updated to Upgrading")
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				status := parameters.GetItemStatus(&cfg.Status, configSpecName)
				g.Expect(status).ShouldNot(BeNil())
				g.Expect(status.UpdateRevision).Should(Equal(strconv.FormatInt(cfg.Generation, 10)))
				g.Expect(status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CUpgradingPhase))
			})).Should(Succeed())

			By("mock the reconfigure done")
			mockReconfigureDone(itsObj.Namespace, itsObj.Name, configSpecName,
				waitRenderedConfigHash(
					testCtx.DefaultNamespace, clusterName, defaultCompName, configSpecName,
					"max_connections=1000", "gtid_mode=ON",
				))

			By("check component parameter status is updated to Finished")
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				status := parameters.GetItemStatus(&cfg.Status, configSpecName)
				g.Expect(status).ShouldNot(BeNil())
				g.Expect(status.UpdateRevision).Should(Equal(strconv.FormatInt(cfg.Generation, 10)))
				g.Expect(status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())
		})

		It("should rerender config when the component changes", func() {
			templateObj, clusterObj, compObj, _, _ := mockReconcileResource()

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			By("update the template to depend on the live component replicas")
			Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(templateObj), func(tpl *corev1.ConfigMap) {
				tpl.Data[testparameters.MysqlConfigFile] = strings.ReplaceAll(
					tpl.Data[testparameters.MysqlConfigFile],
					"server-id=1",
					"server-id={{ $.component.replicas }}",
				)
			})).Should(Succeed())

			By("update the cluster and component replicas without touching ComponentParameter spec")
			Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(clusterObj), func(cluster *appsv1.Cluster) {
				cluster.Spec.ComponentSpecs[0].Replicas = 2
			})).Should(Succeed())
			Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(compObj), func(comp *appsv1.Component) {
				comp.Spec.Replicas = 2
			})).Should(Succeed())

			configKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GetComponentCfgName(clusterName, defaultCompName, configSpecName),
			}
			Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cfg *corev1.ConfigMap) {
				g.Expect(cfg.Data[testparameters.MysqlConfigFile]).Should(ContainSubstring("server-id=2"))
				g.Expect(cfg.Annotations[constant.ParametersAppliedComponentGenerationKey]).ShouldNot(BeEmpty())
			})).Should(Succeed())
		})

		It("should project desired parameters into config item details", func() {
			_, _, _, _, _ = mockReconcileResource()

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			customTemplate := testparameters.NewComponentTemplateFactory("desired-template", testCtx.DefaultNamespace).
				AddConfigFile(testparameters.MysqlConfigFile, "max_connections=2000\n").
				Create(&testCtx).
				GetObject()

			By("update desired state instead of config item details directly")
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"max_connections": cfgutil.ToPointer("2000"),
					},
					Templates: map[string]parametersv1alpha1.ConfigTemplateExtension{
						configSpecName: {
							TemplateRef: customTemplate.Name,
							Namespace:   customTemplate.Namespace,
							Policy:      parametersv1alpha1.ReplacePolicy,
						},
					},
				}
			})).Should(Succeed())

			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				item := parameters.GetConfigTemplateItem(&cfg.Spec, configSpecName)
				g.Expect(item).ShouldNot(BeNil())
				g.Expect(item.CustomTemplates).ShouldNot(BeNil())
				g.Expect(item.CustomTemplates.TemplateRef).Should(Equal(customTemplate.Name))
				g.Expect(item.ConfigFileParams).Should(HaveKey("my.cnf"))
				g.Expect(item.ConfigFileParams["my.cnf"].Parameters).Should(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")))
			})).Should(Succeed())
		})

		It("reports initial parameter schema errors", func() {
			_, _, comp, _, _ := mockReconcileResourceWithInitial(&parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("0")},
			})
			cfgKey := client.ObjectKey{
				Namespace: comp.Namespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.ObservedGeneration).Should(Equal(cfg.Generation))
				g.Expect(cfg.Status.Phase).Should(Equal(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(cfg.Status.Validation).ShouldNot(BeNil())
				g.Expect(cfg.Status.Validation.ObservedGeneration).Should(Equal(cfg.Generation))
				g.Expect(cfg.Status.Validation.Errors).Should(ConsistOf(MatchFields(IgnoreExtras, Fields{
					"Parameter": Equal("max_connections"),
					"Reason":    Equal(parametersv1alpha1.ParameterValidationReasonInvalidValue),
				})))
			})).Should(Succeed())
		})

		It("reports all desired parameter schema errors and clears them after correction", func() {
			_, _, _, _, _ = mockReconcileResource()

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			By("setting both an unknown parameter and a value outside the schema")
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"gtid_mod":        cfgutil.ToPointer("0"),
						"max_connections": cfgutil.ToPointer("0"),
						"general_log":     cfgutil.ToPointer("1"),
					},
				}
			})).Should(Succeed())

			By("verify ComponentParameter fails closed instead of finishing the change")
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.ObservedGeneration).Should(Equal(cfg.Generation))
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(cfg.Status.Message).Should(And(ContainSubstring("gtid_mod"), ContainSubstring("max_connections")))
				g.Expect(cfg.Status.Validation).ShouldNot(BeNil())
				g.Expect(cfg.Status.Validation.ObservedGeneration).Should(Equal(cfg.Generation))
				g.Expect(cfg.Status.Validation.Errors).Should(ConsistOf(
					MatchFields(IgnoreExtras, Fields{
						"Parameter": Equal("gtid_mod"),
						"Reason":    Equal(parametersv1alpha1.ParameterValidationReasonUnknownParameter),
					}),
					MatchFields(IgnoreExtras, Fields{
						"Parameter": Equal("max_connections"),
						"Reason":    Equal(parametersv1alpha1.ParameterValidationReasonInvalidValue),
					}),
				))
			})).Should(Succeed())
			By("clearing the rejected override")
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = nil
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.ObservedGeneration).Should(Equal(cfg.Generation))
				g.Expect(cfg.Status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
				g.Expect(cfg.Status.Validation).Should(BeNil())
			})).Should(Succeed())
		})

		It("should apply desired updates per key over initial parameters in the same file", func() {
			_, _, comp, _, its := mockReconcileResourceWithInitial(&parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"gtid_mode": cfgutil.ToPointer("ON"), "general_log": cfgutil.ToPointer("1")},
			})
			parameterKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GenerateComponentConfigurationName(clusterName, defaultCompName)}
			configKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
			waitForConfig := func(gtidMode string, reportHost, generalLog any) {
				GinkgoHelper()
				var hash string
				Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
					config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
					g.Expect(err).ShouldNot(HaveOccurred())
					g.Expect(config.Get("mysqld.gtid_mode")).Should(Equal(gtidMode))
					for key, value := range map[string]any{"report_host": reportHost, "general_log": generalLog} {
						if value == nil {
							g.Expect(config.Get("mysqld."+key)).Should(BeNil(), key)
						} else {
							g.Expect(config.Get("mysqld."+key)).Should(Equal(value), key)
						}
					}
					configHash := computeTargetConfigHash(nil, cm.Data)
					g.Expect(configHash).ShouldNot(BeNil())
					hash = *configHash
				})).Should(Succeed())
				mockReconfigureDone(its.Namespace, its.Name, configSpecName, hash)
				Eventually(testapps.CheckObj(&testCtx, parameterKey, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
					g.Expect(cp.Status.ObservedGeneration).Should(Equal(cp.Generation))
					g.Expect(cp.Status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
				})).Should(Succeed())
			}
			waitForConfig("ON", nil, "1")

			By("updating only report_host and keeping the other initial values")
			Eventually(testapps.GetAndChangeObj(&testCtx, parameterKey, func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"report_host": cfgutil.ToPointer("my-host")}}
			})).Should(Succeed())
			waitForConfig("ON", "my-host", "1")

			By("setting one initial key and explicitly removing another")
			Eventually(testapps.GetAndChangeObj(&testCtx, parameterKey, func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Spec.Desired.Updates = []parametersv1alpha1.ParameterUpdate{
					{Type: parametersv1alpha1.ParameterUpdateSet, Key: "gtid_mode", Value: cfgutil.ToPointer("OFF")},
					{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "general_log"},
				}
			})).Should(Succeed())
			waitForConfig("OFF", "my-host", nil)

			By("withdrawing the gtid_mode update while keeping the other desired inputs")
			Eventually(testapps.GetAndChangeObj(&testCtx, parameterKey, func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Spec.Desired.Updates = []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "general_log"}}
			})).Should(Succeed())
			waitForConfig("ON", "my-host", nil)
		})

		It("should replace or remove an initial array without retaining its old value", func() {
			const file = "config.json"
			_, _, comp, _, its := mockReconcileResourceWithInitial(&parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"@hosts": cfgutil.ToPointer(`["initial"]`)},
			}, func(template *corev1.ConfigMap, compDef *appsv1.ComponentDefinition) {
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(template), func(cm *corev1.ConfigMap) {
					cm.Data = map[string]string{file: `{"hosts":["template"],"mode":"template"}`}
				})).Should(Succeed())
				definitionKey := client.ObjectKey{Name: paramsDefName}
				Eventually(testapps.GetAndChangeObj(&testCtx, definitionKey, func(def *parametersv1alpha1.ParametersDefinition) {
					def.Spec.ComponentDef = "unused-component-definition"
				})).Should(Succeed())
				jsonDefinition := testparameters.NewParametersDefinitionFactory("json-parameters").
					SetComponentDefinition(compDef.Name).
					SetTemplateName(configSpecName).
					SetConfigFile(file).
					SetFileFormatConfig(parametersv1alpha1.FileFormatConfig{Format: parametersv1alpha1.JSON}).
					Create(&testCtx).GetObject()
				Eventually(func(g Gomega) {
					_, definitions, err := parameters.ResolveCmpdParametersDefs(ctx, k8sClient, compDef)
					g.Expect(err).ShouldNot(HaveOccurred())
					g.Expect(definitions).Should(ConsistOf(HaveField("Name", jsonDefinition.Name)))
				}).Should(Succeed())
			})
			parameterKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GenerateComponentConfigurationName(clusterName, defaultCompName)}
			configKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
			waitForConfig := func(expected string) {
				GinkgoHelper()
				var hash *string
				Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
					g.Expect(cm.Data[file]).Should(MatchJSON(expected))
					hash = computeTargetConfigHash(nil, cm.Data)
					g.Expect(hash).ShouldNot(BeNil())
				})).Should(Succeed())
				mockReconfigureDone(its.Namespace, its.Name, configSpecName, *hash)
				Eventually(testapps.CheckObj(&testCtx, parameterKey, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
					g.Expect(cp.Status.ObservedGeneration).Should(Equal(cp.Generation))
					g.Expect(cp.Status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
				})).Should(Succeed())
			}
			waitForConfig(`{"hosts":["initial"],"mode":"template"}`)

			setDesired := func(mode string, updates ...parametersv1alpha1.ParameterUpdate) {
				GinkgoHelper()
				Eventually(testapps.GetAndChangeObj(&testCtx, parameterKey, func(cp *parametersv1alpha1.ComponentParameter) {
					cp.Spec.Desired = &parametersv1alpha1.ParameterInputs{
						Assignments: map[string]*string{"mode": cfgutil.ToPointer(mode)},
						Updates:     updates,
					}
				})).Should(Succeed())
			}
			By("removing the array through the unprefixed parameter name")
			setDesired("removed", parametersv1alpha1.ParameterUpdate{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "hosts"})
			waitForConfig(`{"mode":"removed"}`)

			By("setting the array to an empty array")
			setDesired("empty", parametersv1alpha1.ParameterUpdate{Type: parametersv1alpha1.ParameterUpdateSet, Key: "@hosts", Value: cfgutil.ToPointer(`[]`)})
			waitForConfig(`{"hosts":[],"mode":"empty"}`)

			By("withdrawing the array update while keeping other desired inputs")
			setDesired("restored")
			waitForConfig(`{"hosts":["initial"],"mode":"restored"}`)
		})

		DescribeTable("restores the baseline when clearing desired parameter updates",
			func(initial *parametersv1alpha1.ParameterInputs, baseline, override string) {
				_, cluster, comp, _, its := mockReconcileResourceWithInitial(initial)
				parameterKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GenerateComponentConfigurationName(clusterName, defaultCompName)}
				configKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
				waitFinished := func() {
					GinkgoHelper()
					Eventually(testapps.CheckObj(&testCtx, parameterKey, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
						g.Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
						g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CFinishedPhase))
					})).Should(Succeed())
				}
				waitForValue := func(value string) {
					GinkgoHelper()
					hash := waitRenderedConfigHash(comp.Namespace, clusterName, defaultCompName, configSpecName, "gtid_mode="+value)
					mockReconfigureDone(its.Namespace, its.Name, configSpecName, hash)
					waitFinished()
				}
				patchDesired := func(patch string) {
					GinkgoHelper()
					cp := &parametersv1alpha1.ComponentParameter{
						ObjectMeta: metav1.ObjectMeta{Namespace: parameterKey.Namespace, Name: parameterKey.Name},
					}
					Expect(k8sClient.Patch(ctx, cp, client.RawPatch(types.JSONPatchType, []byte(patch)))).To(Succeed())
				}
				writeDesired := func(desired string) {
					GinkgoHelper()
					patchDesired(`[{"op":"add","path":"/spec/desired","value":` + desired + `}]`)
				}
				waitFinished()

				for _, desired := range []string{`{"assignments":{}}`, `{}`, `{"assignments":{"gtid_mode":null}}`, `null`} {
					By("setting a runtime override and clearing it with " + desired)
					writeDesired(`{"assignments":{"gtid_mode":` + strconv.Quote(override) + `}}`)
					waitForValue(override)
					writeDesired(desired)
					waitForValue(baseline)
				}

				By("applying explicit Set and Remove with empty assignments")
				writeDesired(`{"assignments":{},"updates":[{"type":"Set","key":"gtid_mode","value":` + strconv.Quote(override) + `},{"type":"Set","key":"report_host","value":""},{"type":"Remove","key":"general_log"}]}`)
				waitForValue(override)
				Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
					config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(config.Get("mysqld.gtid_mode")).To(Equal(override))
					g.Expect(config.Get("mysqld.report_host")).To(Equal(""))
					g.Expect(config.Get("mysqld.general_log")).To(BeNil())
				})).Should(Succeed())

				By("deleting Desired and restoring parameters affected by Set and Remove")
				patchDesired(`[{"op":"remove","path":"/spec/desired"}]`)
				waitForValue(baseline)
				By("re-rendering after a component change without reapplying the withdrawn overrides")
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(cluster), func(obj *appsv1.Cluster) {
					obj.Spec.ComponentSpecs[0].Replicas = 2
				})).Should(Succeed())
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(comp), func(obj *appsv1.Component) {
					obj.Spec.Replicas = 2
				})).Should(Succeed())
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(comp), comp)).To(Succeed())
				Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
					g.Expect(cm.Annotations[constant.ParametersAppliedComponentGenerationKey]).To(Equal(strconv.FormatInt(comp.Generation, 10)))
					config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(config.Get("mysqld.gtid_mode")).To(Equal(baseline))
					g.Expect(config.Get("mysqld.report_host")).To(BeNil())
					g.Expect(config.Get("mysqld.general_log")).To(Equal("0"))
				})).Should(Succeed())
			},
			Entry("with a template value", (*parametersv1alpha1.ParameterInputs)(nil), "OFF", "ON"),
			Entry("with an initial value", &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"gtid_mode": cfgutil.ToPointer("ON")},
			}, "ON", "OFF"),
		)

		It("applies Set, Remove and Reset through Reconfiguring OpsRequests", func() {
			_, cluster, _, _, its := mockReconcileResourceWithInitial(&parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"gtid_mode": cfgutil.ToPointer("ON")},
			})
			clusterKey := client.ObjectKeyFromObject(cluster)
			Eventually(testapps.GetAndChangeObjStatus(&testCtx, clusterKey, func(cluster *appsv1.Cluster) {
				cluster.Status.Phase = appsv1.RunningClusterPhase
			})).Should(Succeed())
			configKey := client.ObjectKey{Namespace: cluster.Namespace, Name: core.GetComponentCfgName(cluster.Name, defaultCompName, configSpecName)}
			parameterKey := client.ObjectKey{Namespace: cluster.Namespace, Name: core.GenerateComponentConfigurationName(cluster.Name, defaultCompName)}
			reconciler := &opscontroller.OpsRequestReconciler{
				Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(100),
			}

			newRequest := func(name, changes string) client.ObjectKey {
				GinkgoHelper()
				var reconfigure map[string]any
				Expect(json.Unmarshal([]byte(changes), &reconfigure)).To(Succeed())
				reconfigure["componentName"] = defaultCompName
				request := &apiunstructured.Unstructured{Object: map[string]any{
					"apiVersion": opsv1alpha1.GroupVersion.String(),
					"kind":       "OpsRequest",
					"spec": map[string]any{
						"clusterName":  cluster.Name,
						"type":         string(opsv1alpha1.ReconfiguringType),
						"reconfigures": []any{reconfigure},
					},
				}}
				request.SetNamespace(cluster.Namespace)
				request.SetName(name)
				Expect(k8sClient.Create(ctx, request)).To(Succeed())
				key := client.ObjectKeyFromObject(request)
				DeferCleanup(func() {
					fetched := &opsv1alpha1.OpsRequest{}
					Expect(k8sClient.Get(ctx, key, fetched)).To(Succeed())
					fetched.Finalizers = nil
					Expect(k8sClient.Update(ctx, fetched)).To(Succeed())
					Expect(k8sClient.Delete(ctx, fetched)).To(Succeed())
				})
				return key
			}
			advance := func(key client.ObjectKey, phase opsv1alpha1.OpsPhase) {
				GinkgoHelper()
				Eventually(func(g Gomega) {
					_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
					g.Expect(err).NotTo(HaveOccurred())
					request := &opsv1alpha1.OpsRequest{}
					g.Expect(k8sClient.Get(ctx, key, request)).To(Succeed())
					g.Expect(request.Status.Phase).To(Equal(phase), "conditions: %v", request.Status.Conditions)
					if request.IsComplete() {
						// Drive the watch event that releases the completed request's queue entry.
						_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
						g.Expect(err).NotTo(HaveOccurred())
					}
					if phase == opsv1alpha1.OpsRunningPhase {
						g.Expect(request.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureSubmitted"))
					}
				}).Should(Succeed())
			}
			waitForValues := func(expected map[string]any) string {
				GinkgoHelper()
				var hash *string
				Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
					config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
					g.Expect(err).NotTo(HaveOccurred())
					for key, value := range expected {
						if value == nil {
							g.Expect(config.Get("mysqld."+key)).To(BeNil(), "parameter %s", key)
						} else {
							g.Expect(config.Get("mysqld."+key)).To(Equal(value), "parameter %s", key)
						}
					}
					hash = computeTargetConfigHash(nil, cm.Data)
					g.Expect(hash).NotTo(BeNil())
				})).Should(Succeed())
				return *hash
			}
			apply := func(name, changes string, expected map[string]any) {
				GinkgoHelper()
				key := newRequest(name, changes)
				advance(key, opsv1alpha1.OpsRunningPhase)
				hash := waitForValues(expected)
				advance(key, opsv1alpha1.OpsRunningPhase)
				mockReconfigureDone(its.Namespace, its.Name, configSpecName, hash)
				advance(key, opsv1alpha1.OpsSucceedPhase)
			}
			baseline := waitForValues(map[string]any{"gtid_mode": "ON", "general_log": "0", "report_host": nil})
			mockReconfigureDone(its.Namespace, its.Name, configSpecName, baseline)
			Eventually(testapps.CheckObj(&testCtx, parameterKey, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
				g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			By("setting values, including an empty string")
			apply("set-parameters", `{"parameters":[{"key":"gtid_mode","value":"OFF"},{"key":"general_log","value":"1"},{"key":"report_host","value":""}]}`,
				map[string]any{"gtid_mode": "OFF", "general_log": "1", "report_host": ""})

			By("removing a key with an updates-only request")
			apply("remove-parameter", `{"updates":[{"type":"Remove","key":"general_log"}]}`,
				map[string]any{"gtid_mode": "OFF", "general_log": nil, "report_host": ""})

			By("resetting to Initial and template values with null and omitted values")
			apply("reset-parameters", `{"parameters":[{"key":"gtid_mode","value":null},{"key":"general_log"}]}`,
				map[string]any{"gtid_mode": "ON", "general_log": "0", "report_host": ""})

			By("mixing Reset, Set and Remove and using the last explicit update")
			apply("mixed-parameters", `{"parameters":[{"key":"report_host"},{"key":"gtid_mode"}],"updates":[{"type":"Remove","key":"gtid_mode"},{"type":"Set","key":"gtid_mode","value":"OFF"},{"type":"Remove","key":"slow_query_log"}]}`,
				map[string]any{"gtid_mode": "OFF", "report_host": nil, "slow_query_log": nil, "general_log": "0"})

			By("succeeding without rewriting Desired when the reset parameter is already at its default")
			before := &parametersv1alpha1.ComponentParameter{}
			Expect(k8sClient.Get(ctx, parameterKey, before)).To(Succeed())
			key := newRequest("repeat-reset", `{"parameters":[{"key":"report_host","value":null}]}`)
			advance(key, opsv1alpha1.OpsSucceedPhase)

			By("rejecting Set without a value before applying other parameters in the request")
			key = newRequest("invalid-set", `{"parameters":[{"key":"gtid_mode"}],"updates":[{"type":"Set","key":"general_log"}]}`)
			advance(key, opsv1alpha1.OpsFailedPhase)
			after := &parametersv1alpha1.ComponentParameter{}
			Expect(k8sClient.Get(ctx, parameterKey, after)).To(Succeed())
			Expect(after.Spec.Desired).To(Equal(before.Spec.Desired))
			Expect(after.Generation).To(Equal(before.Generation))
			waitForValues(map[string]any{"gtid_mode": "OFF", "report_host": nil, "slow_query_log": nil, "general_log": "0"})
		})

		Context("Reconfiguring", func() {
			var (
				cluster    *appsv1.Cluster
				comp       *appsv1.Component
				cp         *parametersv1alpha1.ComponentParameter
				reconciler *opscontroller.OpsRequestReconciler
			)
			names := []string{defaultCompName, shardingCompName + "-0", shardingCompName + "-1"}
			parameterKey := func(name string) client.ObjectKey {
				return client.ObjectKey{Namespace: cluster.Namespace, Name: core.GenerateComponentConfigurationName(cluster.Name, name)}
			}
			waitConfig := func(name, entry string) string {
				GinkgoHelper()
				key := client.ObjectKey{Namespace: cluster.Namespace, Name: core.GetComponentCfgName(cluster.Name, name, configSpecName)}
				var hash string
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, cm *corev1.ConfigMap) {
					g.Expect(cm.Data[testparameters.MysqlConfigFile]).To(ContainSubstring(entry))
					configHash := computeTargetConfigHash(nil, cm.Data)
					g.Expect(configHash).NotTo(BeNil())
					hash = *configHash
				})).Should(Succeed())
				return hash
			}

			newRequest := func(name string, reconfigures ...opsv1alpha1.Reconfigure) client.ObjectKey {
				GinkgoHelper()
				request := &opsv1alpha1.OpsRequest{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cluster.Namespace},
					Spec: opsv1alpha1.OpsRequestSpec{
						ClusterName: cluster.Name, Type: opsv1alpha1.ReconfiguringType,
						SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{Reconfigures: reconfigures},
					},
				}
				Expect(k8sClient.Create(ctx, request)).To(Succeed())
				key := client.ObjectKeyFromObject(request)
				DeferCleanup(func() {
					Expect(k8sClient.Get(ctx, key, request)).To(Succeed())
					request.Finalizers = nil
					Expect(k8sClient.Update(ctx, request)).To(Succeed())
					Expect(k8sClient.Delete(ctx, request)).To(Succeed())
				})
				return key
			}
			advance := func(key client.ObjectKey, phase opsv1alpha1.OpsPhase) *opsv1alpha1.OpsRequest {
				GinkgoHelper()
				request := &opsv1alpha1.OpsRequest{}
				Eventually(func(g Gomega) {
					_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(k8sClient.Get(ctx, key, request)).To(Succeed())
					g.Expect(request.Status.Phase).To(Equal(phase), "conditions: %v", request.Status.Conditions)
					if request.IsComplete() {
						// Drive the watch event that releases the completed request's queue entry.
						_, err = reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
						g.Expect(err).NotTo(HaveOccurred())
					}
					if phase == opsv1alpha1.OpsRunningPhase {
						g.Expect(request.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureSubmitted"))
					}
				}).Should(Succeed())
				return request
			}
			set := func(component, parameter, value string) opsv1alpha1.Reconfigure {
				return opsv1alpha1.Reconfigure{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: component},
					Parameters:   []opsv1alpha1.ParameterPair{{Key: parameter, Value: cfgutil.ToPointer(value)}},
				}
			}
			ready := func(name string) {
				GinkgoHelper()
				hash := waitConfig(name, "general_log=0")
				mockReconfigureDone(cluster.Namespace, constant.GenerateClusterComponentName(cluster.Name, name), configSpecName, hash)
				Eventually(testapps.CheckObj(&testCtx, parameterKey(name), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
					g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CFinishedPhase))
				})).Should(Succeed())
			}

			BeforeEach(func() {
				_, cluster, comp, _, _ = mockReconcileResource()
				Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(cluster), func(cluster *appsv1.Cluster) {
					cluster.Status.Phase = appsv1.RunningClusterPhase
				})()).To(Succeed())

				cp = &parametersv1alpha1.ComponentParameter{}
				reconciler = &opscontroller.OpsRequestReconciler{
					Client: k8sClient, Scheme: k8sClient.Scheme(), Recorder: record.NewFakeRecorder(100),
				}
				ready(defaultCompName)
			})
			createShards := func() {
				GinkgoHelper()
				for _, name := range names[1:] {
					fullName := constant.GenerateClusterComponentName(cluster.Name, name)
					testapps.NewComponentFactory(cluster.Namespace, fullName, comp.Spec.CompDef).
						AddAnnotations(constant.KBAppClusterUIDKey, comp.Annotations[constant.KBAppClusterUIDKey]).
						AddAppManagedByLabel().
						AddLabels(constant.AppInstanceLabelKey, cluster.Name).
						AddLabels(constant.KBAppShardingNameLabelKey, shardingCompName).
						SetReplicas(1).
						Create(&testCtx)
					mockCreateITSObject(cluster.Namespace, fullName, cluster.Name, name)
				}

				for _, name := range names[1:] {
					ready(name)
				}
			}
			apply := func(parameter, value string) string {
				GinkgoHelper()
				key := newRequest("set-"+strings.ReplaceAll(parameter, "_", "-"), set(defaultCompName, parameter, value))
				advance(key, opsv1alpha1.OpsRunningPhase)
				hash := waitConfig(defaultCompName, parameter+"="+value)
				mockReconfigureDone(comp.Namespace, comp.Name, configSpecName, hash)
				advance(key, opsv1alpha1.OpsSucceedPhase)
				return hash
			}
			reset := func(name, parameter string) client.ObjectKey {
				return newRequest(name, opsv1alpha1.Reconfigure{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
					Parameters:   []opsv1alpha1.ParameterPair{{Key: parameter}},
				})
			}
			submitWithConcurrentChange := func(key client.ObjectKey, update func(*parametersv1alpha1.ComponentParameter), interrupt error) error {
				GinkgoHelper()
				advance(key, opsv1alpha1.OpsCreatingPhase)
				reconciler.Client = componentParameterPatchClient{
					Client: k8sClient,
					beforePatch: func() error {
						Expect(testapps.GetAndChangeObj(&testCtx, parameterKey(defaultCompName), update)()).To(Succeed())
						return interrupt
					},
				}
				_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
				reconciler.Client = k8sClient
				return err
			}
			interruptBeforeSubmit := func(key client.ObjectKey, update func(*parametersv1alpha1.ComponentParameter)) {
				GinkgoHelper()
				writeInterrupted := errors.New("interrupted before sending parameter patch")
				Expect(submitWithConcurrentChange(key, update, writeInterrupted)).To(MatchError(writeInterrupted))
			}
			conflictOnSubmit := func(key client.ObjectKey, value string) {
				GinkgoHelper()
				err := submitWithConcurrentChange(key, func(cp *parametersv1alpha1.ComponentParameter) {
					cp.Spec.Desired.Assignments["max_connections"] = cfgutil.ToPointer(value)
				}, nil)
				Expect(apierrors.IsConflict(err)).To(BeTrue(), "expected a parameter write conflict, got %v", err)
			}

			It("restores a prefixed key without changing a distinct parameter", func() {
				apply("max_connections", "2000")
				prefixed := newRequest("invalid-prefixed-key", set(defaultCompName, "@@max_connections", "1"))
				advance(prefixed, opsv1alpha1.OpsRunningPhase)

				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(And(
					HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")),
					HaveKeyWithValue("@@max_connections", cfgutil.ToPointer("1")),
				))
				rejected := advance(prefixed, opsv1alpha1.OpsFailedPhase)
				Expect(rejected.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureRejected"))
				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")))
				Expect(cp.Spec.Desired.Assignments).NotTo(HaveKey("@@max_connections"))
			})

			It("restores an ordinary component and both shards and accepts a subsequent change", func() {
				createShards()
				previousHash := apply("max_connections", "2000")
				invalid := set(defaultCompName, "max_connections", "0")
				invalid.Parameters = append(invalid.Parameters, opsv1alpha1.ParameterPair{
					Key:   "max_connectionz",
					Value: cfgutil.ToPointer("1"),
				})
				bad := newRequest("invalid-override", invalid, set(shardingCompName, "max_connections", "0"))
				running := advance(bad, opsv1alpha1.OpsRunningPhase)
				for _, name := range names[1:] {
					Expect(running.Status.Components[name].Reason).To(Equal("ReconfigureSubmitted"))
					cp := &parametersv1alpha1.ComponentParameter{}
					Expect(k8sClient.Get(ctx, parameterKey(name), cp)).To(Succeed())
					Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("0")))
				}
				result := advance(bad, opsv1alpha1.OpsFailedPhase)
				Expect(result.Status.Conditions).To(ContainElement(And(
					HaveField("Type", opsv1alpha1.ConditionTypeFailed),
					HaveField("Message", opsv1alpha1.NewFailedCondition(result, nil).Message),
				)))
				report := result.Status.Components[defaultCompName]
				Expect(report.Reason).To(Equal("ReconfigureRejected"))
				Expect(report.Message).To(And(ContainSubstring("max_connections"), ContainSubstring("max_connectionz")))
				Expect(waitConfig(defaultCompName, "max_connections=2000")).To(Equal(previousHash))
				for _, name := range names {
					cp := &parametersv1alpha1.ComponentParameter{}
					Expect(k8sClient.Get(ctx, parameterKey(name), cp)).To(Succeed())
					if name == defaultCompName {
						Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")))
						Expect(cp.Spec.Desired.Assignments).NotTo(HaveKey("max_connectionz"))
					} else {
						Expect(cp.Spec.Desired).To(BeNil())
						Expect(result.Status.Components[name].Reason).To(Equal("ReconfigureRejected"))
					}
				}

				By("successfully applying another parameter after the rejected request")
				apply("general_log", "1")
			})

			It("recovers a rejected submission after losing the write response", func() {
				apply("max_connections", "2000")
				key := newRequest("lost-response", set(defaultCompName, "max_connections", "0"))
				advance(key, opsv1alpha1.OpsCreatingPhase)
				lost := errors.New("lost parameter patch response")
				reconciler.Client = componentParameterPatchClient{
					Client:     k8sClient,
					afterPatch: func() error { return lost },
				}
				_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: key})
				reconciler.Client = k8sClient
				Expect(err).To(MatchError(lost))
				request := &opsv1alpha1.OpsRequest{}
				Expect(k8sClient.Get(ctx, key, request)).To(Succeed())
				Expect(request.Status.Components).NotTo(HaveKey(defaultCompName))
				cpKey := parameterKey(defaultCompName)
				Eventually(testapps.CheckObj(&testCtx, cpKey, func(g Gomega, current *parametersv1alpha1.ComponentParameter) {
					g.Expect(current.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("0")))
					g.Expect(current.Status.ObservedGeneration).To(Equal(current.Generation))
					g.Expect(current.Status.Validation).NotTo(BeNil())
				})).Should(Succeed())

				failed := advance(key, opsv1alpha1.OpsFailedPhase)
				Expect(failed.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureRejected"))
				Expect(k8sClient.Get(ctx, cpKey, cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")))
				apply("general_log", "1")
			})

			It("preserves partial matches and allows rejected keys to be reset one at a time", func() {
				originalHash := apply("general_log", "1")
				change := set(defaultCompName, "max_connectionz", "1")
				change.Parameters = append(change.Parameters, opsv1alpha1.ParameterPair{Key: "general_log", Value: cfgutil.ToPointer("0")})
				interrupted := newRequest("interrupted-before-write", change)
				interruptBeforeSubmit(interrupted, func(cp *parametersv1alpha1.ComponentParameter) {
					cp.Spec.Desired.Assignments["max_connectionz"] = cfgutil.ToPointer("1")
					cp.Spec.Desired.Assignments["max_connectionzz"] = cfgutil.ToPointer("1")
				})
				Eventually(testapps.CheckObj(&testCtx, parameterKey(defaultCompName), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
					g.Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
					g.Expect(cp.Status.Validation).NotTo(BeNil())
					g.Expect(cp.Status.Validation.Errors).To(ContainElement(HaveField("Parameter", "max_connectionz")))
				})).Should(Succeed())
				interruptedRequest := advance(interrupted, opsv1alpha1.OpsAbortedPhase)
				interruptedResult := interruptedRequest.Status.Components[defaultCompName]
				Expect(interruptedResult.Reason).To(Equal("ReconfigureAborted"))
				Expect(interruptedRequest.Status.LastConfiguration.Components[defaultCompName].Parameters.Assignments).To(HaveKeyWithValue("general_log", cfgutil.ToPointer("1")))

				By("rejecting an unrelated update before it writes new overrides")
				blocked := newRequest("blocked-by-existing-error", set(defaultCompName, "general_log", "0"))
				blockedResult := advance(blocked, opsv1alpha1.OpsFailedPhase).Status.Components[defaultCompName]
				Expect(blockedResult.Reason).To(Equal("ReconfigureBlocked"))
				Expect(blockedResult.Message).To(ContainSubstring("max_connectionz"))
				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(And(
					HaveKeyWithValue("max_connectionz", cfgutil.ToPointer("1")),
					HaveKeyWithValue("general_log", cfgutil.ToPointer("1")),
				))

				partial := advance(reset("clear-first-rejected-override", "max_connectionz"), opsv1alpha1.OpsFailedPhase)
				Expect(partial.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureFailed"))
				Expect(partial.Status.Components[defaultCompName].Message).To(ContainSubstring("max_connectionzz"))
				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).NotTo(HaveKey("max_connectionz"))
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connectionzz", cfgutil.ToPointer("1")))
				advance(reset("clear-remaining-rejected-override", "max_connectionzz"), opsv1alpha1.OpsSucceedPhase)
				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).NotTo(HaveKey("max_connectionzz"))
				Expect(cp.Status.Validation).To(BeNil())
				Expect(waitConfig(defaultCompName, "general_log=1")).To(Equal(originalHash))
			})

			It("retries an interrupted write after an unrelated edit", func() {
				apply("general_log", "1")
				retried := newRequest("interrupted-with-unrelated-change", set(defaultCompName, "max_connections", "3000"))
				interruptBeforeSubmit(retried, func(cp *parametersv1alpha1.ComponentParameter) {
					cp.Spec.Desired.Assignments["general_log"] = cfgutil.ToPointer("0")
				})
				advance(retried, opsv1alpha1.OpsRunningPhase)
				retriedHash := waitConfig(defaultCompName, "max_connections=3000")
				mockReconfigureDone(comp.Namespace, comp.Name, configSpecName, retriedHash)
				advance(retried, opsv1alpha1.OpsSucceedPhase)
				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", cfgutil.ToPointer("0")))
			})

			It("restores a rejected change while a shard has an unrelated error", func() {
				createShards()
				invalid := set(defaultCompName, "max_connections", "0")
				blockedShard, readyShard := names[1], names[2]
				multi := newRequest("invalid-with-blocked-shard", invalid, set(shardingCompName, "general_log", "1"))
				advance(multi, opsv1alpha1.OpsRunningPhase)
				Expect(testapps.GetAndChangeObj(&testCtx, parameterKey(blockedShard), func(cp *parametersv1alpha1.ComponentParameter) {
					cp.Spec.Desired.Assignments["max_connections"] = cfgutil.ToPointer("0")
				})()).To(Succeed())
				shardHash := waitConfig(readyShard, "general_log=1")
				mockReconfigureDone(cluster.Namespace, constant.GenerateClusterComponentName(cluster.Name, readyShard), configSpecName, shardHash)
				multiResult := advance(multi, opsv1alpha1.OpsFailedPhase)
				Expect(multiResult.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureRejected"))
				Expect(multiResult.Status.Components[defaultCompName].Message).To(ContainSubstring("max_connections"))
				Expect(multiResult.Status.Components[blockedShard].Reason).To(Equal("ReconfigureFailed"))
				Expect(multiResult.Status.Components[blockedShard].Message).To(ContainSubstring("max_connections"))
				Expect(multiResult.Status.Components[readyShard].Reason).To(Equal("ReconfigureSucceeded"))
				Expect(multiResult.Status.Components[readyShard].Message).To(BeEmpty())
				Expect(multiResult.Status.Conditions).To(ContainElement(And(
					HaveField("Type", opsv1alpha1.ConditionTypeFailed),
					HaveField("Message", opsv1alpha1.NewFailedCondition(multiResult, nil).Message),
				)))
				Expect(k8sClient.Get(ctx, parameterKey(blockedShard), cp)).To(Succeed())
				Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
				Expect(cp.Spec.Desired.Assignments).To(And(
					HaveKeyWithValue("general_log", cfgutil.ToPointer("1")),
					HaveKeyWithValue("max_connections", cfgutil.ToPointer("0")),
				))
			})

			It("restores the remaining target after a sharding is removed", func() {
				createShards()
				apply("max_connections", "2000")
				invalid := set(defaultCompName, "max_connections", "0")
				invalid.Parameters = append(invalid.Parameters, opsv1alpha1.ParameterPair{
					Key:   "max_connectionz",
					Value: cfgutil.ToPointer("1"),
				})
				removed := newRequest("invalid-with-removed-sharding", invalid, set(shardingCompName, "general_log", "1"))
				advance(removed, opsv1alpha1.OpsRunningPhase)
				Eventually(testapps.CheckObj(&testCtx, parameterKey(defaultCompName), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
					g.Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
					g.Expect(cp.Status.Validation).NotTo(BeNil())
				})).Should(Succeed())
				Expect(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(cluster), func(cluster *appsv1.Cluster) {
					cluster.Spec.Shardings = nil
				})()).To(Succeed())
				removedResult := advance(removed, opsv1alpha1.OpsFailedPhase)
				Expect(removedResult.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureRejected"))
				for _, name := range names[1:] {
					Expect(removedResult.Status.Components[name].Reason).To(Equal("ReconfigureAborted"))
					Expect(removedResult.Status.Components[name].Message).To(ContainSubstring("is no longer targeted"))
				}
				Expect(k8sClient.Get(ctx, parameterKey(defaultCompName), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")))
				Expect(cp.Spec.Desired.Assignments).NotTo(HaveKey("max_connectionz"))
			})

			It("releases the queue so a reset can clear an unrelated validation error", func() {
				waitConfig(defaultCompName, "general_log=0")
				head := newRequest("blocked-after-submit", set(defaultCompName, "general_log", "1"))
				advance(head, opsv1alpha1.OpsRunningPhase)
				cpKey := parameterKey(defaultCompName)
				Expect(k8sClient.Get(ctx, cpKey, cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", cfgutil.ToPointer("1")))
				Expect(testapps.GetAndChangeObj(&testCtx, cpKey, func(cp *parametersv1alpha1.ComponentParameter) {
					cp.Spec.Desired.Assignments["max_connections"] = cfgutil.ToPointer("0")
				})()).To(Succeed())
				Eventually(testapps.CheckObj(&testCtx, cpKey, func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
					g.Expect(cp.Status.ObservedGeneration).To(Equal(cp.Generation))
					g.Expect(cp.Status.Phase).To(Equal(parametersv1alpha1.CMergeFailedPhase))
					g.Expect(cp.Status.Validation).NotTo(BeNil())
					g.Expect(cp.Status.Validation.Errors).To(ConsistOf(HaveField("Parameter", "max_connections")))
				})).Should(Succeed())

				queuedReset := reset("reset-queued-behind-blocked-request", "max_connections")
				Eventually(func(g Gomega) {
					_, err := reconciler.Reconcile(ctx, ctrl.Request{NamespacedName: queuedReset})
					g.Expect(err).NotTo(HaveOccurred())
					currentCluster := &appsv1.Cluster{}
					g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cluster), currentCluster)).To(Succeed())
					queue, err := opsutil.GetOpsRequestSliceFromCluster(currentCluster)
					g.Expect(err).NotTo(HaveOccurred())
					g.Expect(queue).To(ConsistOf(
						And(HaveField("Name", head.Name), HaveField("InQueue", false)),
						And(HaveField("Name", queuedReset.Name), HaveField("InQueue", true)),
					))
				}).Should(Succeed())

				failed := advance(head, opsv1alpha1.OpsFailedPhase)
				Expect(failed.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureFailed"))
				Expect(failed.Status.Components[defaultCompName].Message).To(And(ContainSubstring("Submitted changes"), ContainSubstring("max_connections")))
				Expect(failed.Status.Conditions).To(ContainElement(And(
					HaveField("Type", opsv1alpha1.ConditionTypeFailed),
					HaveField("Message", opsv1alpha1.NewFailedCondition(failed, nil).Message),
				)))
				Expect(k8sClient.Get(ctx, cpKey, cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(And(
					HaveKeyWithValue("general_log", cfgutil.ToPointer("1")),
					HaveKeyWithValue("max_connections", cfgutil.ToPointer("0")),
				))

				advance(queuedReset, opsv1alpha1.OpsRunningPhase)
				resetHash := waitConfig(defaultCompName, "general_log=1")
				mockReconfigureDone(comp.Namespace, comp.Name, configSpecName, resetHash)
				advance(queuedReset, opsv1alpha1.OpsSucceedPhase)
				Expect(k8sClient.Get(ctx, cpKey, cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", cfgutil.ToPointer("1")))
				Expect(cp.Spec.Desired.Assignments).NotTo(HaveKey("max_connections"))
				Expect(cp.Status.Validation).To(BeNil())
				Expect(k8sClient.Get(ctx, head, failed)).To(Succeed())
				Expect(failed.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			})

			It("preserves a concurrent edit to the same key after a write conflict", func() {
				apply("max_connections", "2000")
				cpKey := parameterKey(defaultCompName)
				conflicting := newRequest("same-key-conflict", set(defaultCompName, "max_connections", "3000"))
				conflictOnSubmit(conflicting, "2500")
				conflictHash := waitConfig(defaultCompName, "max_connections=2500")
				mockReconfigureDone(comp.Namespace, comp.Name, configSpecName, conflictHash)
				conflictResult := advance(conflicting, opsv1alpha1.OpsAbortedPhase)
				Expect(conflictResult.Status.Components[defaultCompName].Reason).To(Equal("ReconfigureAborted"))
				Expect(k8sClient.Get(ctx, cpKey, cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2500")))
			})

			It("retries a write conflict after a change to a different key", func() {
				apply("general_log", "1")
				cpKey := parameterKey(defaultCompName)
				unrelated := newRequest("different-key-conflict", set(defaultCompName, "general_log", "0"))
				conflictOnSubmit(unrelated, "3000")
				advance(unrelated, opsv1alpha1.OpsRunningPhase)
				hash := waitConfig(defaultCompName, "general_log=0")
				mockReconfigureDone(comp.Namespace, comp.Name, configSpecName, hash)
				advance(unrelated, opsv1alpha1.OpsSucceedPhase)
				Expect(k8sClient.Get(ctx, cpKey, cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(And(
					HaveKeyWithValue("max_connections", cfgutil.ToPointer("3000")),
					HaveKeyWithValue("general_log", cfgutil.ToPointer("0")),
				))
			})
		})

		It("should let explicit desired remove override assignments", func() {
			_, _, comp, _, _ := mockReconcileResource()

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"max_connections": cfgutil.ToPointer("2000"),
					},
					Updates: []parametersv1alpha1.ParameterUpdate{{
						Type: parametersv1alpha1.ParameterUpdateRemove,
						Key:  "max_connections",
					}},
				}
			})).Should(Succeed())

			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				item := parameters.GetConfigTemplateItem(&cfg.Spec, configSpecName)
				g.Expect(item).ShouldNot(BeNil())
				g.Expect(item.ConfigFileParams).Should(HaveKey("my.cnf"))
				decoded := parameters.DecodeParameterOverlay(item.ConfigFileParams["my.cnf"].Parameters)
				g.Expect(decoded).Should(HaveKey("max_connections"))
				g.Expect(decoded["max_connections"]).Should(BeNil())
			})).Should(Succeed())

			configKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
			checkRemoval := func(g Gomega, cm *corev1.ConfigMap) {
				config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(config.Get("mysqld.max_connections")).Should(BeNil())
				g.Expect(config.Get("mysqld.gtid_mode")).Should(Equal("OFF"))
			}
			Eventually(testapps.CheckObj(&testCtx, configKey, checkRemoval)).Should(Succeed())

			Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(comp), func(obj *appsv1.Component) {
				obj.Spec.Replicas = 2
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
				g.Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(comp), comp)).Should(Succeed())
				g.Expect(comp.Spec.Replicas).Should(Equal(int32(2)))
				g.Expect(cm.Annotations[constant.ParametersAppliedComponentGenerationKey]).Should(Equal(strconv.FormatInt(comp.Generation, 10)))
				checkRemoval(g, cm)
			})).Should(Succeed())
		})

		It("should retain unmanaged updates and the custom template when deleting Desired", func() {
			mockReconcileResourceWithInitial(&parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("1000")},
			})
			customTemplate := testparameters.NewComponentTemplateFactory("reset-custom-template", testCtx.DefaultNamespace).
				AddConfigFile(testparameters.MysqlConfigFile, "[mysqld]\ngtid_mode=OFF\nreport_host=custom-template\n").
				Create(&testCtx).GetObject()

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"max_connections": cfgutil.ToPointer("2000"),
					},
					Templates: map[string]parametersv1alpha1.ConfigTemplateExtension{
						configSpecName: {TemplateRef: customTemplate.Name, Namespace: customTemplate.Namespace, Policy: parametersv1alpha1.ReplacePolicy},
					},
					UnmanagedUpdates: []parametersv1alpha1.UnmanagedParameterUpdate{{
						Template: configSpecName,
						File:     testparameters.MysqlConfigFile,
						Updates: []parametersv1alpha1.UnmanagedParameterSectionUpdate{{
							Section: cfgutil.ToPointer("mysqld"),
							Updates: []parametersv1alpha1.ParameterUpdate{
								{
									Type:  parametersv1alpha1.ParameterUpdateSet,
									Key:   "custom_local",
									Value: cfgutil.ToPointer("on"),
								},
								{
									Type: parametersv1alpha1.ParameterUpdateRemove,
									Key:  "gtid_mode",
								},
							},
						}},
					}},
				}
			})).Should(Succeed())

			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				item := parameters.GetConfigTemplateItem(&cfg.Spec, configSpecName)
				g.Expect(item).ShouldNot(BeNil())
				g.Expect(item.ConfigFileParams).Should(HaveKey(testparameters.MysqlConfigFile))
				fileParams := item.ConfigFileParams[testparameters.MysqlConfigFile]
				g.Expect(fileParams.UnmanagedUpdates).Should(HaveLen(1))
				g.Expect(fileParams.UnmanagedUpdates[0].Section).Should(Equal(cfgutil.ToPointer("mysqld")))
				g.Expect(fileParams.UnmanagedUpdates[0].Updates).Should(HaveLen(2))
				g.Expect(fileParams.Parameters).Should(HaveKeyWithValue("max_connections", cfgutil.ToPointer("2000")))
			})).Should(Succeed())
			configKey := client.ObjectKey{Namespace: testCtx.DefaultNamespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
			Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
				config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(config.Get("mysqld.gtid_mode")).Should(BeNil())
				g.Expect(config.Get("mysqld.custom_local")).Should(Equal("on"))
				g.Expect(config.Get("mysqld.max_connections")).Should(Equal("2000"))
				g.Expect(config.Get("mysqld.report_host")).Should(Equal("custom-template"))
			})).Should(Succeed())

			By("deleting Desired and restoring the initial managed value")
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = nil
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cm *corev1.ConfigMap) {
				config, err := unstructured.LoadConfig(testparameters.MysqlConfigFile, cm.Data[testparameters.MysqlConfigFile], parametersv1alpha1.Ini)
				g.Expect(err).ShouldNot(HaveOccurred())
				g.Expect(config.Get("mysqld.max_connections")).Should(Equal("1000"))
				g.Expect(config.Get("mysqld.gtid_mode")).Should(BeNil())
				g.Expect(config.Get("mysqld.custom_local")).Should(Equal("on"))
				g.Expect(config.Get("mysqld.report_host")).Should(Equal("custom-template"))
			})).Should(Succeed())
		})

		It("should render both new PD and legacy PCR files in mixed mode", func() {
			const legacyFile = "log.conf"
			mockReconcileResource(func(templateObj *corev1.ConfigMap, compDefObj *appsv1.ComponentDefinition) {
				By("prepare the legacy PCR compatibility resources before creating the Component")
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(templateObj), func(tpl *corev1.ConfigMap) {
					tpl.Data[legacyFile] = "slow_query_log=1\n"
				})).Should(Succeed())

				legacyPD := testparameters.NewParametersDefinitionFactory("legacy-log-params").
					SetConfigFile(legacyFile).
					Create(&testCtx).
					GetObject()
				Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(legacyPD), func(obj *parametersv1alpha1.ParametersDefinition) {
					obj.Status.Phase = parametersv1alpha1.PDAvailablePhase
				})()).Should(Succeed())

				pcr := &parametersv1alpha1.ParamConfigRenderer{
					ObjectMeta: metav1.ObjectMeta{Name: pdcrName + "-mixed"},
					Spec: parametersv1alpha1.ParamConfigRendererSpec{
						ComponentDef:   compDefObj.Name,
						ServiceVersion: "8.0.30",
						ParametersDefs: []string{legacyPD.Name},
						Configs: []parametersv1alpha1.ComponentConfigDescription{{
							Name:         legacyFile,
							TemplateName: configSpecName,
							FileFormatConfig: &parametersv1alpha1.FileFormatConfig{
								Format: parametersv1alpha1.Properties,
							},
						}},
					},
				}
				Expect(testCtx.CreateObj(testCtx.Ctx, pcr)).Should(Succeed())

				By("wait until the controller cache resolves both new and legacy parameter bindings")
				Eventually(func(g Gomega) {
					cachedTemplate := &corev1.ConfigMap{}
					g.Expect(testCtx.Cli.Get(testCtx.Ctx, client.ObjectKeyFromObject(templateObj), cachedTemplate)).Should(Succeed())
					g.Expect(cachedTemplate.Data).Should(HaveKeyWithValue(legacyFile, "slow_query_log=1\n"))

					cachedCompDef := &appsv1.ComponentDefinition{}
					g.Expect(testCtx.Cli.Get(testCtx.Ctx, client.ObjectKeyFromObject(compDefObj), cachedCompDef)).Should(Succeed())
					configDescs, paramsDefs, err := parameters.ResolveCmpdParametersDefs(testCtx.Ctx, testCtx.Cli, cachedCompDef)
					g.Expect(err).ShouldNot(HaveOccurred())
					g.Expect(configDescs).Should(HaveLen(2))
					g.Expect(paramsDefs).Should(HaveLen(2))
					g.Expect(configDescs).Should(ContainElement(HaveField("Name", legacyFile)))
					g.Expect(paramsDefs).Should(ContainElement(HaveField("Name", legacyPD.Name)))
				}).Should(Succeed())
			})

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
				g.Expect(parameters.GetConfigTemplateItem(&cfg.Spec, configSpecName)).ShouldNot(BeNil())
			})).Should(Succeed())

			configKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GetComponentCfgName(clusterName, defaultCompName, configSpecName),
			}
			Eventually(testapps.CheckObj(&testCtx, configKey, func(g Gomega, cfg *corev1.ConfigMap) {
				g.Expect(cfg.Data).Should(HaveKey(testparameters.MysqlConfigFile))
				g.Expect(cfg.Data).Should(HaveKeyWithValue(legacyFile, "slow_query_log=1\n"))
			})).Should(Succeed())
		})
	})
})

var _ = Describe("Initial immutable parameters", func() {
	BeforeEach(cleanEnv)
	AfterEach(cleanEnv)

	initialInputs := func() *parametersv1alpha1.ParameterInputs {
		return &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("1000")},
		}
	}
	parameterKey := func() client.ObjectKey {
		return client.ObjectKey{
			Namespace: testCtx.DefaultNamespace,
			Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
		}
	}
	configKey := func() client.ObjectKey {
		return client.ObjectKey{
			Namespace: testCtx.DefaultNamespace,
			Name:      core.GetComponentCfgName(clusterName, defaultCompName, configSpecName),
		}
	}
	createInitial := func() (*appsv1.Component, string) {
		_, _, comp, _, its := mockReconcileResourceWithInitial(initialInputs(), func(_ *corev1.ConfigMap, _ *appsv1.ComponentDefinition) {
			key := client.ObjectKey{Name: paramsDefName}
			Eventually(testapps.GetAndChangeObj(&testCtx, key, func(pd *parametersv1alpha1.ParametersDefinition) {
				pd.Spec.ImmutableParameters = []string{"max_connections"}
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, pd *parametersv1alpha1.ParametersDefinition) {
				g.Expect(pd.Spec.ImmutableParameters).Should(ConsistOf("max_connections"))
			})).Should(Succeed())
		})
		Eventually(testapps.CheckObj(&testCtx, parameterKey(), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
			g.Expect(cp.Spec.Initial).Should(Equal(initialInputs()))
			g.Expect(cp.Status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
		})).Should(Succeed())
		waitRenderedConfigHash(comp.Namespace, clusterName, defaultCompName, configSpecName, "max_connections=1000")
		return comp, its.Name
	}

	It("accepts an initial immutable value and preserves it across rerender and ConfigMap recreation", func() {
		comp, _ := createInitial()
		By("rerender the same initial inputs for successive component generations")
		for _, replicas := range []int32{2, 3} {
			Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(comp), func(obj *appsv1.Component) {
				obj.Spec.Replicas = replicas
			})).Should(Succeed())
			Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(comp), comp)).Should(Succeed())
			generation := strconv.FormatInt(comp.Generation, 10)
			Eventually(testapps.CheckObj(&testCtx, configKey(), func(g Gomega, cm *corev1.ConfigMap) {
				g.Expect(cm.Annotations[constant.ParametersAppliedComponentGenerationKey]).Should(Equal(generation))
				g.Expect(cm.Data[testparameters.MysqlConfigFile]).Should(ContainSubstring("max_connections=1000"))
			})).Should(Succeed())
		}

		By("recreate a deleted managed ConfigMap with the same initial immutable value")
		cm := &corev1.ConfigMap{}
		Expect(k8sClient.Get(ctx, configKey(), cm)).Should(Succeed())
		oldUID := cm.UID
		Expect(k8sClient.Delete(ctx, cm)).Should(Succeed())
		By("complete ConfigMap removal to exercise recovery from a missing rendered resource")
		Eventually(testapps.GetAndChangeObj(&testCtx, configKey(), func(deleting *corev1.ConfigMap) {
			deleting.Finalizers = nil
		})).Should(Succeed())
		Eventually(testapps.CheckObj(&testCtx, configKey(), func(g Gomega, recreated *corev1.ConfigMap) {
			g.Expect(recreated.UID).ShouldNot(Equal(oldUID))
			g.Expect(recreated.Data[testparameters.MysqlConfigFile]).Should(ContainSubstring("max_connections=1000"))
		})).Should(Succeed())
	})

	It("preserves initial immutable values when desired updates another parameter in the same file", func() {
		comp, itsName := createInitial()
		for _, value := range []string{"ON", "OFF"} {
			Eventually(testapps.GetAndChangeObj(&testCtx, parameterKey(), func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{"gtid_mode": cfgutil.ToPointer(value)},
				}
			})).Should(Succeed())
			hash := waitRenderedConfigHash(comp.Namespace, clusterName, defaultCompName, configSpecName,
				"max_connections=1000", "gtid_mode="+value)
			mockReconfigureDone(comp.Namespace, itsName, configSpecName, hash)
			Eventually(testapps.CheckObj(&testCtx, parameterKey(), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
				g.Expect(cp.Status.ObservedGeneration).Should(Equal(cp.Generation))
				g.Expect(cp.Status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())
		}
	})

	It("rejects desired set, remove, and same-value writes to an initial immutable parameter", func() {
		createInitial()
		for _, desired := range []*parametersv1alpha1.ParameterInputs{
			{Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("2000")}},
			{Updates: []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "max_connections"}}},
			{Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("1000")}},
		} {
			Eventually(testapps.GetAndChangeObj(&testCtx, parameterKey(), func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Spec.Desired = desired
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, parameterKey(), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
				g.Expect(cp.Status.ObservedGeneration).Should(Equal(cp.Generation))
				g.Expect(cp.Status.Phase).Should(Equal(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(cp.Status.Message).Should(ContainSubstring("max_connections"))
				g.Expect(cp.Status.Message).Should(ContainSubstring("immutable"))
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, configKey(), func(g Gomega, cm *corev1.ConfigMap) {
				g.Expect(cm.Data[testparameters.MysqlConfigFile]).Should(ContainSubstring("max_connections=1000"))
				g.Expect(cm.Data[testparameters.MysqlConfigFile]).ShouldNot(ContainSubstring("max_connections=2000"))
			})).Should(Succeed())
		}
	})

	It("rejects adding, changing, or removing Initial after ComponentParameter creation at the API", func() {
		for _, tc := range []struct {
			name    string
			initial *parametersv1alpha1.ParameterInputs
			next    *parametersv1alpha1.ParameterInputs
		}{
			{name: "add", next: initialInputs()},
			{name: "add-empty", next: &parametersv1alpha1.ParameterInputs{}},
			{name: "change", initial: initialInputs(), next: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("2000")},
			}},
			{name: "remove", initial: initialInputs()},
			{name: "clear", initial: initialInputs(), next: &parametersv1alpha1.ParameterInputs{}},
		} {
			cp := &parametersv1alpha1.ComponentParameter{
				ObjectMeta: metav1.ObjectMeta{Name: "initial-validation-" + tc.name, Namespace: testCtx.DefaultNamespace},
				Spec: parametersv1alpha1.ComponentParameterSpec{
					ComponentName: "unbound-component", Initial: tc.initial,
				},
			}
			Expect(k8sClient.Create(ctx, cp)).Should(Succeed())
			patch, err := json.Marshal([]map[string]any{{"op": "add", "path": "/spec/initial", "value": tc.next}})
			Expect(err).ShouldNot(HaveOccurred())
			err = k8sClient.Patch(ctx, cp, client.RawPatch(types.JSONPatchType, patch))
			Expect(apierrors.IsInvalid(err)).Should(BeTrue(), "Initial %s must be rejected by API validation, got: %v", tc.name, err)
		}
	})
})

func TestComponentParameterReconcileRetriesMissingService(t *testing.T) {
	const namespace = "service-retry"
	template := testparameters.NewComponentTemplateFactory(configSpecName, namespace).
		AddConfigFile(testparameters.MysqlConfigFile, "[mysqld]\netcd_host={{ $.component.serviceReferences.etcd.spec.host.value }}\n").
		GetObject()
	compDef := testapps.NewComponentDefinitionFactory(compDefName).
		SetDefaultSpec().
		AddConfigTemplate(configSpecName, template.Name, namespace, configVolumeName, true).
		AddServiceRef("etcd", "etcd", "3.5").
		GetObject()
	compDef.Status.Phase = appsv1.AvailablePhase
	paramsDef := testparameters.NewParametersDefinitionFactory(paramsDefName).
		SetComponentDefinition(compDef.Name).
		SetTemplateName(configSpecName).
		Schema(mockSchemaData()).
		GetObject()
	paramsDef.Status.Phase = parametersv1alpha1.PDAvailablePhase
	serviceRef := appsv1.ServiceRef{
		Name: "etcd",
		ClusterServiceSelector: &appsv1.ServiceRefClusterSelector{
			Cluster: "etcd",
			Service: &appsv1.ServiceRefServiceSelector{Service: "client", Port: "client"},
		},
	}
	cluster := testapps.NewClusterFactory(namespace, clusterName, "").
		AddComponent(defaultCompName, compDef.Name).
		SetReplicas(1).
		SetServiceRefs([]appsv1.ServiceRef{serviceRef}).
		GetObject()
	comp := testapps.NewComponentFactory(namespace, constant.GenerateClusterComponentName(clusterName, defaultCompName), compDef.Name).
		AddLabels(constant.AppInstanceLabelKey, clusterName).
		AddAnnotations(constant.KBAppClusterUIDKey, "cluster-uid").
		SetReplicas(1).
		GetObject()
	comp.Spec.ServiceRefs = []appsv1.ServiceRef{serviceRef}
	compParam := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name:       core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			Namespace:  namespace,
			UID:        "parameter-uid",
			Generation: 1,
		},
		Spec: parametersv1alpha1.ComponentParameterSpec{
			ClusterName:   clusterName,
			ComponentName: defaultCompName,
			Desired: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"unknown_parameter": cfgutil.ToPointer("1")},
			},
		},
	}
	reconciler := newComponentParameterRetryReconciler(t, template, compDef, paramsDef, cluster, comp, compParam)
	ctx := context.Background()
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(compParam)}
	if _, err := reconciler.Reconcile(ctx, req); err != nil {
		t.Fatalf("initialize config items: %v", err)
	}
	if err := reconciler.Get(ctx, req.NamespacedName, compParam); err != nil {
		t.Fatal(err)
	}
	if len(compParam.Spec.ConfigItemDetails) != 1 {
		t.Fatalf("expected initialized config item, got %#v", compParam.Spec.ConfigItemDetails)
	}
	if _, err := reconciler.Reconcile(ctx, req); err != nil {
		t.Fatalf("validate desired parameters: %v", err)
	}
	if err := reconciler.Get(ctx, req.NamespacedName, compParam); err != nil {
		t.Fatal(err)
	}
	observedGeneration := compParam.Status.ObservedGeneration
	if validation := compParam.Status.Validation; validation == nil || validation.ObservedGeneration != observedGeneration {
		t.Fatalf("expected schema errors for generation %d, got %#v", observedGeneration, validation)
	}

	compParam.Spec.Desired = nil
	compParam.Generation++
	if err := reconciler.Update(ctx, compParam); err != nil {
		t.Fatal(err)
	}
	_, err := reconciler.Reconcile(ctx, req)
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected missing referenced Service to return a retryable NotFound error, got %v", err)
	}
	if err := reconciler.Get(ctx, req.NamespacedName, compParam); err != nil {
		t.Fatal(err)
	}
	if status := compParam.Status; status.ObservedGeneration != observedGeneration ||
		status.Validation == nil || status.Validation.ObservedGeneration != observedGeneration {
		t.Fatalf("expected schema errors to remain with the previous observed generation, got %#v", status)
	}
	configKey := client.ObjectKey{Namespace: namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
	if err := reconciler.Get(ctx, configKey, &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Fatalf("expected no rendered config before the referenced Service exists, got %v", err)
	}
	service := &corev1.Service{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: constant.GenerateClusterServiceName("etcd", "client")},
		Spec:       corev1.ServiceSpec{Ports: []corev1.ServicePort{{Name: "client", Port: 2379}}},
	}
	if err := reconciler.Create(ctx, service); err != nil {
		t.Fatal(err)
	}
	if _, err := reconciler.Reconcile(ctx, req); err != nil {
		t.Fatalf("retry after referenced Service creation: %v", err)
	}
	if err := reconciler.Get(ctx, req.NamespacedName, compParam); err != nil {
		t.Fatal(err)
	}
	if status := compParam.Status; status.ObservedGeneration != compParam.Generation || status.Validation != nil {
		t.Fatalf("expected published generation %d with cleared diagnostics, got %#v", compParam.Generation, status)
	}
	rendered := &corev1.ConfigMap{}
	if err := reconciler.Get(ctx, configKey, rendered); err != nil {
		t.Fatalf("get rendered config after retry: %v", err)
	}
	if got, want := rendered.Data[testparameters.MysqlConfigFile], "[mysqld]\netcd_host=etcd-client\n"; got != want {
		t.Fatalf("rendered config = %q, want %q", got, want)
	}
}

func TestComponentParameterReconcileMissingTarget(t *testing.T) {
	reconciler := newComponentParameterRetryReconciler(t)
	result, err := reconciler.Reconcile(context.Background(), ctrl.Request{
		NamespacedName: client.ObjectKey{Namespace: "service-retry", Name: "deleted-component-parameter"},
	})
	if err != nil || result != (ctrl.Result{}) {
		t.Fatalf("missing ComponentParameter should not retry, got result %v and error %v", result, err)
	}
}

func newComponentParameterRetryReconciler(t *testing.T, objects ...client.Object) *ComponentParameterReconciler {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, addToScheme := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, parametersv1alpha1.AddToScheme} {
		if err := addToScheme(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).
		WithStatusSubresource(&parametersv1alpha1.ComponentParameter{}).
		WithObjects(objects...).Build()
	return &ComponentParameterReconciler{Client: cli, Scheme: scheme}
}
