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
	"encoding/json"
	"fmt"
	"reflect"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/utils/pointer"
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

			By("create Start opsRequest")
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

			By("test start action and reconcile function")
			Expect(opsutil.UpdateClusterOpsAnnotations(ctx, k8sClient, opsRes.Cluster, nil)).Should(Succeed())

			opsRes.OpsRequest.Status.Phase = opsv1alpha1.OpsPendingPhase
			_, err := GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			Eventually(testops.GetOpsRequestPhase(&testCtx, client.ObjectKeyFromObject(opsRes.OpsRequest))).Should(Equal(opsv1alpha1.OpsCreatingPhase))
			// do start action
			_, err = GetOpsManager().Do(reqCtx, k8sClient, opsRes)
			Expect(err).ShouldNot(HaveOccurred())
			_, err = GetOpsManager().Reconcile(reqCtx, k8sClient, opsRes)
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
				g.Expect(condition.Message).Should(ContainSubstring("maxmemory-samples"))
			})).Should(Succeed())
			Expect(testCtx.Cli.Get(ctx, client.ObjectKeyFromObject(componentParameter), componentParameter)).Should(Succeed())
			Expect(componentParameter.Spec.Desired).Should(BeNil())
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
			cluster := &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"}}
			action := &reconfigureAction{}
			reconfigure := opsv1alpha1.Reconfigure{Parameters: tt.pairs, Updates: tt.updates}
			if err := validateReconfigure(reconfigure); err != nil {
				t.Fatal(err)
			}
			cluster.Spec.ComponentSpecs = []appsv1.ClusterComponentSpec{{Name: "component"}}
			reconfigure.ComponentName = "component"
			ops := testops.NewOpsRequestObj("reconfigure", "default", "cluster", opsv1alpha1.ReconfiguringType)
			ops.Spec.Reconfigures = []opsv1alpha1.Reconfigure{reconfigure}
			res := &OpsResource{Cluster: cluster, OpsRequest: ops}
			for range 2 {
				if err := action.Action(intctrlutil.RequestCtx{Ctx: context.Background()}, cli, res); err != nil {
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

type rollbackFixture struct {
	Gomega
	ctx    intctrlutil.RequestCtx
	cli    client.WithWatch
	action reconfigureAction
	res    OpsResource
}

func newRollbackFixture(t *testing.T, initial *parametersv1alpha1.ParameterInputs, names ...string) *rollbackFixture {
	t.Helper()
	f := &rollbackFixture{Gomega: NewWithT(t), ctx: intctrlutil.RequestCtx{Ctx: context.Background()}}
	scheme := runtime.NewScheme()
	f.Expect(opsv1alpha1.AddToScheme(scheme)).To(Succeed())
	f.Expect(parametersv1alpha1.AddToScheme(scheme)).To(Succeed())
	f.res.Cluster = &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "default"}}
	ops := testops.NewOpsRequestObj("g01", "default", "db", opsv1alpha1.ReconfiguringType)
	ops.Status.Phase = opsv1alpha1.OpsRunningPhase
	ops.Status.Extras = []map[string]string{{"other": "keep"}}
	f.res.OpsRequest = ops
	var objects []client.Object
	for _, name := range names {
		f.res.Cluster.Spec.ComponentSpecs = append(f.res.Cluster.Spec.ComponentSpecs, appsv1.ClusterComponentSpec{Name: name})
		ops.Spec.Reconfigures = append(ops.Spec.Reconfigures, opsv1alpha1.Reconfigure{
			ComponentOps: opsv1alpha1.ComponentOps{ComponentName: name},
			Parameters:   []opsv1alpha1.ParameterPair{{Key: "duration", Value: pointer.String("invalid")}},
		})
		cp := builder.NewComponentParameterBuilder("default", parameterscore.GenerateComponentConfigurationName("db", name)).GetObject()
		cp.Generation = 1
		cp.Spec.Desired = initial.DeepCopy()
		cp.Status.ObservedGeneration = 1
		cp.Status.Phase = parametersv1alpha1.CFinishedPhase
		objects = append(objects, cp)
	}
	f.cli = fake.NewClientBuilder().WithScheme(scheme).WithObjects(append(objects, ops)...).WithStatusSubresource(ops).Build()
	return f
}

func (f *rollbackFixture) apply() {
	f.Expect(f.action.SaveLastConfiguration(f.ctx, f.cli, &f.res)).To(Succeed())
	f.Expect(f.cli.Status().Update(f.ctx.Ctx, f.res.OpsRequest)).To(Succeed())
	f.Expect(f.action.Action(f.ctx, f.cli, &f.res)).To(Succeed())
}

func (f *rollbackFixture) component(name string) *parametersv1alpha1.ComponentParameter {
	cp, err := f.action.getRunningComponentParameter(f.ctx.Ctx, f.cli, "default", "db", name)
	f.Expect(err).NotTo(HaveOccurred())
	return cp
}

// The fake client does not advance generation or run the parameter controller.
func (f *rollbackFixture) observe(name string, generation int64, phase parametersv1alpha1.ParameterPhase) {
	cp := f.component(name)
	cp.Generation = generation
	cp.Status.ObservedGeneration = generation
	cp.Status.Phase = phase
	cp.Status.Message = fmt.Sprintf("%s: %s", name, phase)
	f.Expect(f.cli.Update(f.ctx.Ctx, cp)).To(Succeed())
}

func (f *rollbackFixture) reconcile(want opsv1alpha1.OpsPhase) error {
	// Each reconcile starts from the persisted request, including after a restart.
	ops := &opsv1alpha1.OpsRequest{}
	f.Expect(f.cli.Get(f.ctx.Ctx, client.ObjectKeyFromObject(f.res.OpsRequest), ops)).To(Succeed())
	f.res.OpsRequest = ops
	phase, _, err := f.action.ReconcileAction(f.ctx, f.cli, &f.res)
	f.Expect(phase).To(Equal(want))
	return err
}

func TestReconfigureRollback(t *testing.T) {
	t.Run("failed request restores nil and the next request succeeds", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a")
		f.apply()
		f.observe("a", 2, parametersv1alpha1.CMergeFailedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsFailedPhase)).To(HaveOccurred())
		f.Expect(f.component("a").Spec.Desired).To(BeNil())
		g02 := testops.NewOpsRequestObj("g02", "default", "db", opsv1alpha1.ReconfiguringType)
		g02.Spec.Reconfigures = []opsv1alpha1.Reconfigure{{ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "a"}, Parameters: []opsv1alpha1.ParameterPair{{Key: "connections", Value: pointer.String("220")}}}}
		f.Expect(f.cli.Create(f.ctx.Ctx, g02)).To(Succeed())
		f.res.OpsRequest = g02
		f.apply()
		f.Expect(f.component("a").Spec.Desired.Assignments).To(Equal(map[string]*string{"connections": pointer.String("220")}))
		f.observe("a", 4, parametersv1alpha1.CFinishedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsSucceedPhase)).To(Succeed())
	})
	t.Run("repeated component restores original fields and update order", func(t *testing.T) {
		initial := &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"duration": pointer.String("1"), "@hosts": pointer.String("[]"), "keep": pointer.String("10")},
			Updates: []parametersv1alpha1.ParameterUpdate{
				{Key: "hosts", Type: parametersv1alpha1.ParameterUpdateRemove},
				{Key: "untouched", Type: parametersv1alpha1.ParameterUpdateRemove},
				{Key: "@hosts", Type: parametersv1alpha1.ParameterUpdateSet, Value: pointer.String("[]")},
			},
			Templates:        map[string]parametersv1alpha1.ConfigTemplateExtension{"mysql": {}},
			UnmanagedUpdates: []parametersv1alpha1.UnmanagedParameterUpdate{{Template: "mysql", File: "my.cnf"}},
		}
		f := newRollbackFixture(t, initial, "a")
		ops := f.res.OpsRequest
		ops.Spec.Reconfigures = append(ops.Spec.Reconfigures, opsv1alpha1.Reconfigure{
			ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "a"}, Parameters: []opsv1alpha1.ParameterPair{
				{Key: "hosts"}, {Key: "duration", Value: pointer.String("also invalid")},
			},
		})
		f.Expect(f.cli.Update(f.ctx.Ctx, ops)).To(Succeed())
		f.apply()
		f.Expect(ops.Status.Extras).To(HaveLen(2))
		raw := ops.Status.Extras[1]["reconfigure.kubeblocks.io/desired-baseline"]
		var bases map[string]struct {
			Generation  int64
			TouchedKeys []string
		}
		f.Expect(json.Unmarshal([]byte(raw), &bases)).To(Succeed())
		f.Expect(bases["a"].Generation).To(Equal(int64(1)))
		f.Expect(bases["a"].TouchedKeys).To(Equal([]string{"duration", "hosts"}))
		f.Expect(raw).NotTo(ContainSubstring("untouched"))
		f.Expect(raw).NotTo(ContainSubstring("keep"))
		saved := ops.DeepCopy().Status.Extras
		f.Expect(f.action.SaveLastConfiguration(f.ctx, f.cli, &f.res)).To(Succeed())
		f.Expect(ops.Status.Extras).To(Equal(saved))
		f.observe("a", 3, parametersv1alpha1.CMergeFailedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsFailedPhase)).To(HaveOccurred())
		f.Expect(f.component("a").Spec.Desired).To(Equal(initial))
		f.Expect(f.res.OpsRequest.Status.Extras).To(ContainElement(map[string]string{"other": "keep"}))
	})
	t.Run("concurrent writes to the same and unrelated keys survive", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a")
		ops := f.res.OpsRequest
		ops.Spec.Reconfigures[0].Parameters = append(ops.Spec.Reconfigures[0].Parameters, opsv1alpha1.ParameterPair{Key: "hosts", Value: pointer.String("bad")})
		f.Expect(f.cli.Update(f.ctx.Ctx, ops)).To(Succeed())
		f.apply()
		cp := f.component("a")
		delete(cp.Spec.Desired.Assignments, "hosts")
		cp.Spec.Desired.Assignments["@hosts"] = pointer.String("[]")
		cp.Spec.Desired.Assignments["new"] = pointer.String("42")
		f.Expect(f.cli.Update(f.ctx.Ctx, cp)).To(Succeed())
		f.observe("a", 3, parametersv1alpha1.CMergeFailedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsFailedPhase)).To(HaveOccurred())
		f.Expect(f.component("a").Spec.Desired.Assignments).To(Equal(map[string]*string{"@hosts": pointer.String("[]"), "new": pointer.String("42")}))
	})
	t.Run("failed intent write leaves desired available for retry", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a")
		f.apply()
		f.observe("a", 2, parametersv1alpha1.CMergeFailedPhase)
		cli := f.cli
		f.cli = interceptor.NewClient(cli, interceptor.Funcs{
			SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
				return apierrors.NewServiceUnavailable("status unavailable")
			},
		})
		f.Expect(apierrors.IsServiceUnavailable(f.reconcile(""))).To(BeTrue())
		f.Expect(f.component("a").Spec.Desired.Assignments).To(HaveKey("duration"))
		f.cli = cli
		f.Expect(f.reconcile(opsv1alpha1.OpsFailedPhase)).To(HaveOccurred())
		f.Expect(f.component("a").Spec.Desired).To(BeNil())
	})
	t.Run("conflict retries and interrupted completion retains original failure", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a")
		f.apply()
		f.observe("a", 2, parametersv1alpha1.CMergeFailedPhase)
		cli := f.cli
		f.cli = interceptor.NewClient(cli, interceptor.Funcs{
			Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
				data, err := patch.Data(obj)
				f.Expect(err).NotTo(HaveOccurred())
				f.Expect(string(data)).To(ContainSubstring(`"resourceVersion"`))
				return apierrors.NewConflict(schema.GroupResource{Resource: "componentparameters"}, obj.GetName(), fmt.Errorf("stale version"))
			},
		})
		f.Expect(apierrors.IsConflict(f.reconcile(""))).To(BeTrue())
		stored := &opsv1alpha1.OpsRequest{}
		f.Expect(cli.Get(f.ctx.Ctx, client.ObjectKeyFromObject(f.res.OpsRequest), stored)).To(Succeed())
		f.Expect(stored.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
		f.Expect(stored.Status.Extras).To(ContainElement(HaveKey("reconfigure.kubeblocks.io/rollback-intent")))
		f.cli = cli
		first := f.reconcile(opsv1alpha1.OpsFailedPhase)
		f.Expect(first.Error()).To(ContainSubstring("a: MergeFailed"))
		f.Expect(f.component("a").Spec.Desired).To(BeNil())
		f.observe("a", 3, parametersv1alpha1.CFinishedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsFailedPhase)).To(MatchError(first.Error()))
	})
	t.Run("a net no-op needs no generation advance", func(t *testing.T) {
		f := newRollbackFixture(t, &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"duration": pointer.String("1")}}, "a")
		ops := f.res.OpsRequest
		reset := opsv1alpha1.Reconfigure{ComponentOps: ops.Spec.Reconfigures[0].ComponentOps,
			Updates: []parametersv1alpha1.ParameterUpdate{{Type: parametersv1alpha1.ParameterUpdateRemove, Key: "duration"}}}
		ops.Spec.Reconfigures[0].Parameters[0].Value = pointer.String("1")
		ops.Spec.Reconfigures = append([]opsv1alpha1.Reconfigure{reset}, ops.Spec.Reconfigures...)
		f.Expect(f.cli.Update(f.ctx.Ctx, ops)).To(Succeed())
		f.apply()
		f.Expect(f.reconcile(opsv1alpha1.OpsSucceedPhase)).To(Succeed())
	})
	t.Run("all components must be current before aggregating failures", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a", "b")
		f.apply()
		f.observe("a", 2, parametersv1alpha1.CMergeFailedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsRunningPhase)).To(Succeed())
		f.Expect(f.component("a").Spec.Desired).NotTo(BeNil())
		f.observe("a", 2, parametersv1alpha1.CFailedAndPausePhase)
		f.observe("b", 2, parametersv1alpha1.CMergeFailedPhase)
		err := f.reconcile(opsv1alpha1.OpsFailedPhase)
		f.Expect(err.Error()).To(ContainSubstring("a: FailedAndPause"))
		f.Expect(err.Error()).To(ContainSubstring("b: MergeFailed"))
		f.Expect(f.component("a").Spec.Desired).NotTo(BeNil())
		f.Expect(f.component("b").Spec.Desired).To(BeNil())
	})
	t.Run("invalid later target leaves earlier component clean", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a")
		ops := f.res.OpsRequest
		missing := ops.Spec.Reconfigures[0]
		missing.ComponentName = "missing"
		ops.Spec.Reconfigures = append(ops.Spec.Reconfigures, missing)
		f.Expect(f.action.Action(f.ctx, f.cli, &f.res)).To(HaveOccurred())
		f.Expect(f.component("a").Spec.Desired).To(BeNil())
	})
	t.Run("in-flight request without baseline retains desired", func(t *testing.T) {
		f := newRollbackFixture(t, nil, "a")
		f.Expect(f.action.Action(f.ctx, f.cli, &f.res)).To(Succeed())
		f.observe("a", 2, parametersv1alpha1.CMergeFailedPhase)
		f.Expect(f.reconcile(opsv1alpha1.OpsFailedPhase)).To(HaveOccurred())
		f.Expect(f.component("a").Spec.Desired.Assignments).To(HaveKeyWithValue("duration", pointer.String("invalid")))
	})
}
