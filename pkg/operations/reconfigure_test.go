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

package operations

import (
	"context"
	"reflect"
	"strconv"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/pointer"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/generics"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testops "github.com/apecloud/kubeblocks/pkg/testutil/operations"
	testparameters "github.com/apecloud/kubeblocks/pkg/testutil/parameters"
)

var _ = Describe("Reconfigure OpsRequest", func() {
	var (
		randomStr   = testCtx.GetRandomStr()
		compDefName = "test-compdef-" + randomStr
		clusterName = "test-cluster-" + randomStr
	)

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")

		// delete cluster(and all dependent sub-resources), cluster definition
		testapps.ClearClusterResourcesWithRemoveFinalizerOption(&testCtx)

		// delete rest resources
		inNS := client.InNamespace(testCtx.DefaultNamespace)
		ml := client.HasLabels{testCtx.TestObjLabelKey}
		// namespaced
		testapps.ClearResources(&testCtx, generics.OpsRequestSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.ConfigMapSignature, inNS, ml)
		testapps.ClearResources(&testCtx, generics.ParametersDefinitionSignature, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.InstanceSetSignature, true, inNS, ml)
		testapps.ClearResourcesWithRemoveFinalizerOption(&testCtx, generics.ComponentParameterSignature, true, inNS)
	}

	BeforeEach(cleanEnv)

	AfterEach(cleanEnv)

	Context("Test Reconfigure", func() {
		It("Test Reconfigure OpsRequest", func() {
			By("init operations resources ")
			reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)
			testapps.MockInstanceSetComponent(&testCtx, clusterName, defaultCompName)

			By("prepare configuration metadata and component parameter")
			template := testparameters.NewComponentTemplateFactory("mysql-config", testCtx.DefaultNamespace).
				Create(&testCtx).
				GetObject()
			paramsDef := testparameters.NewParametersDefinitionFactory("mysql-params-" + randomStr).
				SetComponentDefinition(compDefName).
				SetTemplateName("mysql-config").
				Schema(`
parameter: {
  max_connections?: string
  gtid_mode?: string
}`).
				Create(&testCtx).
				GetObject()
			Expect(testapps.ChangeObjStatus(&testCtx, paramsDef, func() {
				paramsDef.Status.Phase = parametersv1alpha1.PDAvailablePhase
			})).Should(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, client.ObjectKey{Name: compDefName}, func(compDef *appsv1.ComponentDefinition) {
				compDef.Spec.ServiceVersion = "8.0.30"
				compDef.Spec.Configs = []appsv1.ComponentFileTemplate{
					{
						Name:            "mysql-config",
						Template:        template.Name,
						Namespace:       template.Namespace,
						VolumeName:      "mysql-config",
						ExternalManaged: pointer.Bool(true),
					},
				}
			})()).Should(Succeed())

			componentParameter := builder.NewComponentParameterBuilder(testCtx.DefaultNamespace, parameterscore.GenerateComponentConfigurationName(clusterName, defaultCompName)).
				AddLabelsInMap(constant.GetCompLabelsWithDef(clusterName, defaultCompName, compDefName)).
				SetClusterName(clusterName).
				SetCompName(defaultCompName).
				GetObject()
			// The ops suite does not run the ComponentParameter controller, so it uses a
			// prepared normalized config item skeleton as the starting point.
			componentParameter.Spec.ConfigItemDetails = []parametersv1alpha1.ConfigTemplateItemDetail{{
				Name: "mysql-config",
				ConfigSpec: &appsv1.ComponentFileTemplate{
					Name:            "mysql-config",
					Template:        template.Name,
					Namespace:       template.Namespace,
					VolumeName:      "mysql-config",
					ExternalManaged: pointer.Bool(true),
				},
			}}
			Expect(testCtx.CreateObj(ctx, componentParameter)).Should(Succeed())

			Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(componentParameter), func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Status.ObservedGeneration = cp.Generation
				cp.Status.Phase = parametersv1alpha1.CFinishedPhase
				cp.Status.ConfigurationItemStatus = []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
					Name:  cp.Spec.ConfigItemDetails[0].Name,
					Phase: parametersv1alpha1.CFinishedPhase,
				}}
			})()).Should(Succeed())

			configMap := &corev1.ConfigMap{}
			configMap.Name = parameterscore.GetComponentCfgName(clusterName, defaultCompName, "mysql-config")
			configMap.Namespace = testCtx.DefaultNamespace
			configMap.Labels = constant.GetCompLabels(clusterName, defaultCompName)
			configMap.Labels[constant.CMConfigurationTemplateNameLabelKey] = "mysql-config"
			configMap.Labels[constant.CMConfigurationTypeLabelKey] = constant.ConfigInstanceType
			configMap.Labels[constant.CMConfigurationSpecProviderLabelKey] = "mysql-config"
			configMap.Data = map[string]string{testparameters.MysqlConfigFile: template.Data[testparameters.MysqlConfigFile]}
			Expect(testCtx.CreateObj(ctx, configMap)).Should(Succeed())

			By("create a reconfigure OpsRequest")
			ops := testops.NewOpsRequestObj("start-ops-"+randomStr, testCtx.DefaultNamespace,
				clusterName, opsv1alpha1.ReconfiguringType)
			ops.Spec.Reconfigures = []opsv1alpha1.Reconfigure{
				{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
					Parameters: []opsv1alpha1.ParameterPair{
						{
							Key: "max_connections", Value: pointer.String("200"),
						},
					},
					Updates: []parametersv1alpha1.ParameterUpdate{
						{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "gtid_mode"},
					},
				},
			}
			opsRes.OpsRequest = testops.CreateOpsRequest(ctx, testCtx, ops)

			By("submit the parameter changes")
			Expect(opsutil.UpdateClusterOpsAnnotations(ctx, k8sClient, opsRes.Cluster, nil)).Should(Succeed())

			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsPendingPhase
			_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsCreatingPhase))
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsRunningPhase))
			Expect(testCtx.Cli.Get(ctx, client.ObjectKeyFromObject(opsRes.OpsRequest), opsRes.OpsRequest)).Should(Succeed())

			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(componentParameter), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
				g.Expect(cp.Spec.Desired).ShouldNot(BeNil())
				g.Expect(cp.Spec.Desired.Assignments).Should(HaveKeyWithValue("max_connections", pointer.String("200")))
				g.Expect(cp.Spec.Desired.Updates).Should(ContainElement(parametersv1alpha1.ParameterUpdate{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "gtid_mode"}))
			})).Should(Succeed())

			Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(componentParameter), func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Status.ObservedGeneration = cp.Generation
				cp.Status.Phase = parametersv1alpha1.CFinishedPhase
				cp.Status.ConfigurationItemStatus = []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
					Name:  cp.Spec.ConfigItemDetails[0].Name,
					Phase: parametersv1alpha1.CFinishedPhase,
				}}
			})()).Should(Succeed())
			Expect(testCtx.Cli.Get(ctx, client.ObjectKeyFromObject(opsRes.OpsRequest), opsRes.OpsRequest)).Should(Succeed())

			_, err = GetOpsManager().Reconcile(reqCtx, k8sClient, opsRes)
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsSucceedPhase))

			Expect(err).Should(BeNil())
		})

		for _, tc := range []struct {
			name, original, restored, reason string
		}{
			{"successful recovery", "ActionFailed", "None", "ParameterRollbackSucceeded"},
			{"failed recovery", "ActionFailed", "ActionFailed", "ParameterRollbackFailed"},
			{"unknown recovery", "ActionFailed", "OutcomeUnknown", "ParameterRollbackUnconfirmed"},
			{"unknown original", "OutcomeUnknown", "", "ParameterOutcomeUnknown"},
		} {
			It("reports "+tc.name+" for a reconfigure batch", func() {
				reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
				resource, _, _ := initOperationsResources(compDefName, clusterName)
				cp := builder.NewComponentParameterBuilder(testCtx.DefaultNamespace, parameterscore.GenerateComponentConfigurationName(clusterName, defaultCompName)).
					SetClusterName(clusterName).SetCompName(defaultCompName).GetObject()
				cp.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{"max_connections": ptr.To("200"), "general_log": ptr.To("0")},
					Updates: []parametersv1alpha1.ParameterUpdate{
						{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "expire_logs_days"},
						{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "sql_mode"},
					},
				}
				before := cp.Spec.Desired.DeepCopy()
				Expect(testCtx.CreateObj(ctx, cp)).To(Succeed())
				report := func(phase parametersv1alpha1.ParameterPhase, result string) {
					GinkgoHelper()
					Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(cp), func(cp *parametersv1alpha1.ComponentParameter) {
						rev := strconv.FormatInt(cp.Generation, 10)
						cp.Status.ObservedGeneration, cp.Status.Phase = cp.Generation, phase
						if phase == parametersv1alpha1.CUpgradingPhase {
							cp.Status.Phase = parametersv1alpha1.CRunningPhase
						}
						cp.Status.ConfigurationItemStatus = []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
							Name: "mysql-config", Phase: phase, UpdateRevision: rev,
							ReconcileDetail: &parametersv1alpha1.ReconcileDetail{CurrentRevision: rev, ExecResult: result},
						}}
					})()).To(Succeed())
				}
				report(parametersv1alpha1.CFinishedPhase, "None")
				ops := testops.NewOpsRequestObj("reload-"+randomStr, cp.Namespace, clusterName, opsv1alpha1.ReconfiguringType)
				ops.Spec.Reconfigures = []opsv1alpha1.Reconfigure{{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
					Parameters: []opsv1alpha1.ParameterPair{
						{Key: "max_connections", Value: ptr.To("300")}, {Key: "expire_logs_days", Value: ptr.To("1")},
					},
					Updates: []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "sql_mode"}},
				}}
				resource.OpsRequest = testops.CreateOpsRequest(ctx, testCtx, ops)
				Expect(opsutil.UpdateClusterOpsAnnotations(ctx, k8sClient, resource.Cluster, nil)).To(Succeed())
				resource.OpsRequest.Status.Phase = opsv1alpha1.OpsPendingPhase
				manager := GetOpsManager()
				_, err := manager.Do(reqCtx, k8sClient, resource)
				Expect(err).NotTo(HaveOccurred())
				_, err = manager.Do(reqCtx, k8sClient, resource)
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ops), resource.OpsRequest)).To(Succeed())
				Expect(resource.OpsRequest.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
				_, err = manager.Reconcile(reqCtx, k8sClient, resource)
				Expect(err).NotTo(HaveOccurred())
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("expire_logs_days", ptr.To("1")))
				Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("300")))
				failedGeneration := cp.Generation
				report(parametersv1alpha1.CFailedAndPausePhase, tc.original)
				reconcile := func() {
					GinkgoHelper()
					_, err := manager.Reconcile(reqCtx, k8sClient, resource)
					Expect(err).NotTo(HaveOccurred())
					Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(ops), resource.OpsRequest)).To(Succeed())
				}
				reconcile()
				Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
				if tc.original == "OutcomeUnknown" {
					Expect(cp.Generation).To(Equal(failedGeneration))
					Expect(cp.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("300")))
				} else {
					Expect(resource.OpsRequest.Status.Components[defaultCompName].Reason).To(Equal("ParameterActionFailed"))
					Expect(cp.Generation).To(Equal(failedGeneration))
					reconcile()
					Expect(k8sClient.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
					Expect(cp.Spec.Desired).To(Equal(before))
					Expect(cp.Generation).To(BeNumerically(">", failedGeneration))
					reconcile()
					Expect(resource.OpsRequest.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
					report(parametersv1alpha1.CUpgradingPhase, "Retry")
					reconcile()
					Expect(resource.OpsRequest.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
					if tc.restored == "None" {
						report(parametersv1alpha1.CFinishedPhase, tc.restored)
					} else {
						report(parametersv1alpha1.CFailedAndPausePhase, tc.restored)
					}
					reconcile()
				}
				Expect(resource.OpsRequest.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
				result := resource.OpsRequest.Status.Components[defaultCompName]
				Expect(result.Reason).To(Equal(tc.reason))
				Expect(result.Message).To(ContainSubstring("reload"))
			})
		}

		It("propagates ComponentParameter merge failure", func() {
			By("init operations resources ")
			reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
			opsRes, _, _ := initOperationsResources(compDefName, clusterName)

			componentParameter := builder.NewComponentParameterBuilder(testCtx.DefaultNamespace, parameterscore.GenerateComponentConfigurationName(clusterName, defaultCompName)).
				AddLabelsInMap(constant.GetCompLabelsWithDef(clusterName, defaultCompName, compDefName)).
				SetClusterName(clusterName).
				SetCompName(defaultCompName).
				GetObject()
			Expect(testCtx.CreateObj(ctx, componentParameter)).Should(Succeed())
			Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(componentParameter), func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Status.ObservedGeneration = cp.Generation
				cp.Status.Phase = parametersv1alpha1.CFinishedPhase
				cp.Status.ConfigurationItemStatus = []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
					Name: "mysql-config", Phase: parametersv1alpha1.CFinishedPhase,
				}}
			})()).Should(Succeed())

			By("create a reconfigure opsRequest")
			ops := testops.NewOpsRequestObj("failed-reconfigure-"+randomStr, testCtx.DefaultNamespace,
				clusterName, opsv1alpha1.ReconfiguringType)
			ops.Spec.Reconfigures = []opsv1alpha1.Reconfigure{
				{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: defaultCompName},
					Parameters: []opsv1alpha1.ParameterPair{
						{
							Key:   "maxmemory-samples",
							Value: pointer.String("0"),
						},
					},
				},
			}
			opsRes.OpsRequest = testops.CreateOpsRequest(ctx, testCtx, ops)

			By("write desired parameters through the ops path")
			Expect(opsutil.UpdateClusterOpsAnnotations(ctx, k8sClient, opsRes.Cluster, nil)).Should(Succeed())

			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsPendingPhase
			_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsCreatingPhase))
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(componentParameter), func(g Gomega, cp *parametersv1alpha1.ComponentParameter) {
				g.Expect(cp.Spec.Desired).ShouldNot(BeNil())
				g.Expect(cp.Spec.Desired.Assignments).Should(HaveKeyWithValue("maxmemory-samples", pointer.String("0")))
			})).Should(Succeed())

			By("surface the ComponentParameter failure back to the opsRequest")
			Expect(testapps.GetAndChangeObjStatus(&testCtx, client.ObjectKeyFromObject(componentParameter), func(cp *parametersv1alpha1.ComponentParameter) {
				cp.Status.ObservedGeneration = cp.Generation
				cp.Status.Phase = parametersv1alpha1.CMergeFailedPhase
				cp.Status.Message = "parameter maxmemory-samples value \"0\" is invalid"
				cp.Status.ConfigurationItemStatus = []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
					Name:  "mysql-config",
					Phase: parametersv1alpha1.CMergeFailedPhase,
				}}
			})()).Should(Succeed())
			Expect(testCtx.Cli.Get(ctx, client.ObjectKeyFromObject(opsRes.OpsRequest), opsRes.OpsRequest)).Should(Succeed())
			_, err = GetOpsManager().Reconcile(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testapps.CheckObj(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest), func(g Gomega, fetched *opsv1alpha1.OpsRequest) {
				g.Expect(fetched.Status.Phase).Should(Equal(opsv1alpha1.OpsFailedPhase))
				condition := meta.FindStatusCondition(fetched.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
				g.Expect(condition).ShouldNot(BeNil())
				g.Expect(condition.Message).Should(Equal(opsv1alpha1.NewFailedCondition(fetched, nil).Message))
				g.Expect(fetched.Status.Components[defaultCompName].Reason).To(Equal(opsv1alpha1.ReasonReconfigureFailed))
				g.Expect(fetched.Status.Components[defaultCompName].Message).To(ContainSubstring("maxmemory-samples"))
			})).Should(Succeed())
		})
	})
})

func TestReconfigurePersistsSetRemoveAndReset(t *testing.T) {
	for _, tt := range []struct {
		name    string
		initial *parametersv1alpha1.ParameterInputs
		pairs   []opsv1alpha1.ParameterPair
		updates []parametersv1alpha1.ParameterUpdate
		want    *parametersv1alpha1.ParameterInputs
	}{
		{
			name:    "remove",
			updates: []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "mode"}},
			want:    &parametersv1alpha1.ParameterInputs{Updates: []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "mode"}}},
		}, {
			name: "set replaces remove",
			initial: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"keep": pointer.String("1")},
				Updates: []parametersv1alpha1.ParameterUpdate{
					{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "mode"},
					{Type: parametersv1alpha1.ParameterUpdateSet, Key: "mode", Value: pointer.String("old")},
					{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "other"},
				},
			},
			pairs: []opsv1alpha1.ParameterPair{{Key: "mode", Value: nil}, {Key: "mode", Value: pointer.String("new")}},
			want: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"keep": pointer.String("1"), "mode": pointer.String("new")},
				Updates:     []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "other"}},
			},
		}, {
			name: "set replaces an array assignment with a scalar",
			initial: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"@hosts": pointer.String(`["old"]`)},
			},
			pairs: []opsv1alpha1.ParameterPair{{Key: "hosts", Value: pointer.String("single")}},
			want: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"hosts": pointer.String("single")},
			},
		}, {
			name: "reset clears array assignment and explicit updates",
			initial: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"@hosts": pointer.String(`["old"]`), "keep": pointer.String("1")},
				Updates: []parametersv1alpha1.ParameterUpdate{
					{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "hosts"},
					{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "other"},
				},
			},
			pairs: []opsv1alpha1.ParameterPair{{Key: "hosts"}},
			want: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"keep": pointer.String("1")},
				Updates:     []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "other"}},
			},
		}, {
			name:  "reset without desired input",
			pairs: []opsv1alpha1.ParameterPair{{Key: "mode"}},
		}, {
			name:  "explicit updates override resets and preserve list order",
			pairs: []opsv1alpha1.ParameterPair{{Key: "hosts"}, {Key: "mode", Value: pointer.String("legacy")}},
			updates: []parametersv1alpha1.ParameterUpdate{
				{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "hosts"},
				{Type: parametersv1alpha1.ParameterUpdateSet, Key: "@hosts", Value: pointer.String(`[]`)},
				{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "mode"},
			},
			want: &parametersv1alpha1.ParameterInputs{
				Assignments: map[string]*string{"@hosts": pointer.String(`[]`)},
				Updates:     []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "mode"}},
			},
		},
	} {
		t.Run(tt.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := parametersv1alpha1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			cp := &parametersv1alpha1.ComponentParameter{
				ObjectMeta: metav1.ObjectMeta{Name: parameterscore.GenerateComponentConfigurationName("cluster", "component"), Namespace: "default"},
				Spec:       parametersv1alpha1.ComponentParameterSpec{ClusterName: "cluster", ComponentName: "component", Desired: tt.initial},
			}
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cp).Build()
			reconfigure := opsv1alpha1.Reconfigure{Parameters: tt.pairs, Updates: tt.updates}
			if err := validateReconfigure(reconfigure); err != nil {
				t.Fatal(err)
			}
			target := reconfigureParameterInputs(reconfigure)
			for range 2 {
				desired := target.applyTo(cp.Spec.Desired)
				if err := patchReconfigureDesired(context.Background(), cli, cp, desired); err != nil {
					t.Fatal(err)
				}
				if err := cli.Get(context.Background(), client.ObjectKeyFromObject(cp), cp); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(cp.Spec.Desired, tt.want) {
					t.Fatalf("persisted desired = %#v, want %#v", cp.Spec.Desired, tt.want)
				}
			}
		})
	}
}

func TestReconfigureRestoresConfirmedChangesAfterRollbackConflict(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{opsv1alpha1.AddToScheme, parametersv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
		Spec:       appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: "mysql"}}},
	}
	ops := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "reconfigure", Namespace: cluster.Namespace},
		Spec: opsv1alpha1.OpsRequestSpec{
			ClusterName: cluster.Name,
			Type:        opsv1alpha1.ReconfiguringType,
			SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{
				Reconfigures: []opsv1alpha1.Reconfigure{{
					ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "mysql"},
					Parameters: []opsv1alpha1.ParameterPair{
						{Key: "max_connections", Value: ptr.To("0")},
						{Key: "general_log", Value: ptr.To("1")},
					},
				}},
			},
		},
		Status: opsv1alpha1.OpsRequestStatus{
			Phase:      opsv1alpha1.OpsRunningPhase,
			Components: map[string]opsv1alpha1.OpsRequestComponentStatus{"mysql": {Reason: reconfigureSubmitted}},
			LastConfiguration: opsv1alpha1.LastConfiguration{
				Components: map[string]opsv1alpha1.LastComponentConfiguration{"mysql": {Parameters: &opsv1alpha1.LastParameters{
					Assignments: map[string]*string{
						"max_connections": ptr.To("500"), "general_log": ptr.To("0"),
					},
				}}},
			},
		},
	}
	cp := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name:      parameterscore.GenerateComponentConfigurationName(cluster.Name, "mysql"),
			Namespace: cluster.Namespace, Generation: 11,
		},
		Spec: parametersv1alpha1.ComponentParameterSpec{Desired: &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": ptr.To("0"), "general_log": ptr.To("2")},
		}},
		Status: parametersv1alpha1.ComponentParameterStatus{
			ObservedGeneration: 11,
			Phase:              parametersv1alpha1.CMergeFailedPhase,
			Validation: &parametersv1alpha1.ParameterValidationStatus{
				ObservedGeneration: 11,
				Errors: []parametersv1alpha1.ParameterValidationError{{
					Parameter: "max_connections", Reason: parametersv1alpha1.ParameterValidationReasonInvalidValue, Message: "max_connections is invalid: " + strings.Repeat("\u754c", 15000),
				}},
			},
		},
	}
	t.Run("a reset stays applied when validation rejects the same key", func(t *testing.T) {
		reset := ops.DeepCopy()
		reset.Spec.Reconfigures[0].Parameters = []opsv1alpha1.ParameterPair{{Key: "max_connections"}}
		afterReset := cp.DeepCopy()
		afterReset.Status.Message = "max_connections must be positive"
		afterReset.Spec.Initial = &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": ptr.To("0")},
		}
		delete(afterReset.Spec.Desired.Assignments, "max_connections")
		cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(reset, afterReset).WithStatusSubresource(reset, afterReset).Build()
		resource := &OpsResource{OpsRequest: reset, Cluster: cluster}
		phase, _, err := (&reconfigureAction{}).ReconcileAction(intctrlutil.RequestCtx{Ctx: ctx}, cli, resource)
		if phase != opsv1alpha1.OpsFailedPhase || err != nil {
			t.Fatalf("phase = %q, error = %v", phase, err)
		}
		result := reset.Status.Components["mysql"]
		if result.Reason != opsv1alpha1.ReasonReconfigureFailed || result.Message != afterReset.Status.Message {
			t.Fatalf("unexpected reset result: %s", result.Reason)
		}
		if err := cli.Get(ctx, client.ObjectKeyFromObject(afterReset), afterReset); err != nil {
			t.Fatal(err)
		}
		if _, restored := afterReset.Spec.Desired.Assignments["max_connections"]; restored {
			t.Fatal("the reset override was restored")
		}
	})

	var wroteConcurrently bool
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ops, cp).WithStatusSubresource(ops, cp).
		WithInterceptorFuncs(interceptor.Funcs{Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if !wroteConcurrently {
				wroteConcurrently = true
				latest := &parametersv1alpha1.ComponentParameter{}
				if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), latest); err != nil {
					return err
				}
				latest.Spec.Desired.Assignments["report_host"] = ptr.To("external")
				latest.Generation++
				if err := cli.Update(ctx, latest); err != nil {
					return err
				}
			}
			return cli.Patch(ctx, obj, patch, opts...)
		}}).Build()
	resource := &OpsResource{OpsRequest: ops, Cluster: cluster}
	reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
	if phase, _, err := (&reconfigureAction{}).ReconcileAction(reqCtx, cli, resource); err != nil || phase != opsv1alpha1.OpsRunningPhase {
		t.Fatalf("record rejection: phase = %q, error = %v", phase, err)
	}
	if err := cli.Status().Update(ctx, ops); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&reconfigureAction{}).ReconcileAction(reqCtx, cli, resource); !apierrors.IsConflict(err) {
		t.Fatalf("rollback error = %v, want conflict", err)
	}
	restarted := &opsv1alpha1.OpsRequest{}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(ops), restarted); err != nil {
		t.Fatal(err)
	}
	resource.OpsRequest = restarted
	rejected := restarted.Status.Components["mysql"]
	phase, _, err := (&reconfigureAction{}).ReconcileAction(reqCtx, cli, resource)
	if phase != opsv1alpha1.OpsRunningPhase || err != nil {
		t.Fatalf("phase before current validation = %q, error = %v", phase, err)
	}
	if rejected.Reason != reconfigureRejected || !reflect.DeepEqual(restarted.Status.Components["mysql"], rejected) {
		t.Fatal("waiting for current validation must preserve the recorded rejection")
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	if actual := ptr.Deref(cp.Spec.Desired.Assignments["max_connections"], ""); actual != "0" {
		t.Fatalf("max_connections = %q before current validation, want rejected value 0", actual)
	}
	cp.Status.ObservedGeneration = cp.Generation
	cp.Status.Validation.ObservedGeneration = cp.Generation
	if err := cli.Status().Update(ctx, cp); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		restarted := &opsv1alpha1.OpsRequest{}
		if err := cli.Get(ctx, client.ObjectKeyFromObject(ops), restarted); err != nil {
			t.Fatal(err)
		}
		resource.OpsRequest = restarted
		phase, _, err := (&reconfigureAction{}).ReconcileAction(reqCtx, cli, resource)
		if phase != opsv1alpha1.OpsFailedPhase || err != nil {
			t.Fatalf("phase = %q, error = %v", phase, err)
		}
		result := restarted.Status.Components["mysql"]
		if result.Reason != reconfigureRejected || !strings.Contains(result.Message, "max_connections is invalid") {
			t.Fatalf("unexpected rollback result: %s", result.Reason)
		}
		if len(result.Message) > 32768 {
			t.Fatal("reconfiguration diagnosis exceeds the status message limit")
		}
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	for key, expected := range map[string]string{"max_connections": "500", "general_log": "2", "report_host": "external"} {
		if actual := ptr.Deref(cp.Spec.Desired.Assignments[key], ""); actual != expected {
			t.Errorf("parameter %s = %q, want %q", key, actual, expected)
		}
	}
}

func TestReconfigureSubmissionPreconditions(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{opsv1alpha1.AddToScheme, parametersv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
		Spec:       appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: "db"}, {Name: "mysql"}}},
	}
	ops := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "reconfigure", Namespace: cluster.Namespace},
		Spec: opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.ReconfiguringType, SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{
			Reconfigures: []opsv1alpha1.Reconfigure{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "mysql"},
				Parameters: []opsv1alpha1.ParameterPair{
					{Key: "max_connections", Value: ptr.To("600")},
					{Key: "general_log", Value: ptr.To("1")},
				},
			}, {
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
				Parameters:   []opsv1alpha1.ParameterPair{{Key: "general_log", Value: ptr.To("1")}},
			}},
		}},
	}
	cp := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name:      parameterscore.GenerateComponentConfigurationName(cluster.Name, "mysql"),
			Namespace: cluster.Namespace, Generation: 2,
		},
		Spec: parametersv1alpha1.ComponentParameterSpec{Desired: &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": ptr.To("0")},
		}},
		Status: parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: 1, Phase: parametersv1alpha1.CFinishedPhase},
	}
	db := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name: parameterscore.GenerateComponentConfigurationName(cluster.Name, "db"), Namespace: cluster.Namespace, Generation: 1,
		},
		Status: parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: 1, Phase: parametersv1alpha1.CFinishedPhase},
	}
	before := cp.Spec.Desired.DeepCopy()
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ops, cp, db).WithStatusSubresource(ops, cp).Build()
	resource := &OpsResource{OpsRequest: ops, Cluster: cluster, Recorder: record.NewFakeRecorder(10)}
	reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
	action := &reconfigureAction{}
	start := func(t *testing.T, resource *OpsResource) {
		t.Helper()
		if err := patchOpsRequestToCreating(reqCtx, cli, resource, action); err != nil {
			t.Fatal(err)
		}
	}
	start(t, resource)
	if err := action.Action(reqCtx, cli, resource); !intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting) {
		t.Fatalf("expected to wait for current settings, got %v", err)
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(db), db); err != nil {
		t.Fatal(err)
	}
	if db.Spec.Desired != nil {
		t.Fatalf("submitted db before all targets were observed: %#v", db.Spec.Desired)
	}

	// A previous write may already be visible, or another writer may have changed the key.
	// Neither result should be recorded while mysql is still waiting.
	for _, value := range []string{"0", "1"} {
		db.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"general_log": ptr.To(value)}}
		if err := cli.Update(ctx, db); err != nil {
			t.Fatal(err)
		}
		previous := ops.Status.DeepCopy()
		if err := action.Action(reqCtx, cli, resource); !intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting) {
			t.Fatalf("general_log=%s: expected to wait, got %v", value, err)
		}
		if !reflect.DeepEqual(*previous, ops.Status) {
			t.Fatalf("general_log=%s: waiting changed component results: %#v", value, ops.Status.Components)
		}
	}

	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	cp.Status.ObservedGeneration = cp.Generation
	cp.Status.Phase = parametersv1alpha1.CMergeFailedPhase
	cp.Status.Message = "max_connections is invalid"
	cp.Status.Validation = &parametersv1alpha1.ParameterValidationStatus{
		ObservedGeneration: cp.Generation,
		Errors: []parametersv1alpha1.ParameterValidationError{{
			Parameter: "max_connections", Reason: parametersv1alpha1.ParameterValidationReasonInvalidValue, Message: "max_connections is invalid",
		}},
	}
	if err := cli.Status().Update(ctx, cp); err != nil {
		t.Fatal(err)
	}

	if err := action.Action(reqCtx, cli, resource); err != nil {
		t.Fatal(err)
	}
	if got := ops.Status.Components["db"].Reason; got != reconfigureSubmitted {
		t.Fatalf("db submission after waiting: got %q, want %q", got, reconfigureSubmitted)
	}
	if result := ops.Status.Components["mysql"]; result.Reason != reconfigureBlocked || !strings.Contains(result.Message, cp.Status.Message) {
		t.Fatalf("unexpected submission result: %+v", result)
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cp.Spec.Desired, before) {
		t.Fatalf("blocked submission changed desired: got %#v, want %#v", cp.Spec.Desired, before)
	}

	cp.Status.Validation = nil
	if err := cli.Status().Update(ctx, cp); err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name  string
		value *string
	}{
		{name: "block-set-on-merge-failure", value: ptr.To("600")},
		{name: "allow-reset-on-merge-failure"},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := &opsv1alpha1.OpsRequest{
				ObjectMeta: metav1.ObjectMeta{Name: test.name, Namespace: cluster.Namespace},
				Spec: opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.ReconfiguringType, SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{
					Reconfigures: []opsv1alpha1.Reconfigure{{
						ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "mysql"},
						Parameters:   []opsv1alpha1.ParameterPair{{Key: "max_connections", Value: test.value}},
					}},
				}},
			}
			if err := cli.Create(ctx, request); err != nil {
				t.Fatal(err)
			}
			resource := &OpsResource{OpsRequest: request, Cluster: cluster, Recorder: record.NewFakeRecorder(10)}
			start(t, resource)
			if err := action.Action(reqCtx, cli, resource); err != nil {
				t.Fatal(err)
			}
			if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
				t.Fatal(err)
			}
			if test.value == nil {
				if desired := cp.Spec.Desired; desired != nil && (len(desired.Assignments) != 0 || len(desired.Updates) != 0) {
					t.Fatalf("reset retained desired overrides: %#v", desired)
				}
				return
			}
			if result := request.Status.Components["mysql"]; result.Reason != reconfigureBlocked || !strings.Contains(result.Message, cp.Status.Message) {
				t.Fatalf("unexpected submission result: %+v", result)
			}
			if !reflect.DeepEqual(cp.Spec.Desired, before) {
				t.Fatalf("blocked submission changed desired: got %#v, want %#v", cp.Spec.Desired, before)
			}
		})
	}
}
