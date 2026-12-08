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
	"fmt"
	"strconv"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	apiunstructured "k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	opscontroller "github.com/apecloud/kubeblocks/controllers/operations"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	"github.com/apecloud/kubeblocks/pkg/parameters/core"
	"github.com/apecloud/kubeblocks/pkg/parameters/unstructured"
	cfgutil "github.com/apecloud/kubeblocks/pkg/parameters/util"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testparameters "github.com/apecloud/kubeblocks/pkg/testutil/parameters"
)

func TestComponentParameterPhaseIncludesNewInstanceTemplate(t *testing.T) {
	compParam := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{Generation: 2},
		Spec: parametersv1alpha1.ComponentParameterSpec{
			Instances: []parametersv1alpha1.InstanceTemplateParameters{{Name: "canary"}},
		},
		Status: parametersv1alpha1.ComponentParameterStatus{
			Phase: parametersv1alpha1.CFinishedPhase,
			ConfigurationItemStatus: []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
				Name: "settings", Phase: parametersv1alpha1.CFinishedPhase,
			}},
		},
	}
	(&ComponentParameterReconciler{}).updateCompParamStatus(compParam, nil)
	if compParam.Status.Phase != parametersv1alpha1.CRunningPhase {
		t.Fatalf("expected Running before canary config is applied, got %s", compParam.Status.Phase)
	}
}

func TestInstanceParameterConfigWithdrawalWaitsForReferences(t *testing.T) {
	model.AddScheme(parametersv1alpha1.AddToScheme)
	for _, deleting := range []bool{false, true} {
		t.Run(map[bool]string{false: "withdraw override", true: "delete ComponentParameter"}[deleting], func(t *testing.T) {
			ctx := context.Background()
			compParam := &parametersv1alpha1.ComponentParameter{
				ObjectMeta: metav1.ObjectMeta{Namespace: "default", Name: "db-mysql", UID: "parameter-uid", Finalizers: []string{constant.ConfigFinalizerName}},
				Spec:       parametersv1alpha1.ComponentParameterSpec{ClusterName: "db", ComponentName: "mysql"},
				Status: parametersv1alpha1.ComponentParameterStatus{
					Instances: []parametersv1alpha1.InstanceTemplateParameterStatus{{Name: "canary"}},
				},
			}
			if deleting {
				compParam.Spec.Instances = []parametersv1alpha1.InstanceTemplateParameters{{Name: "canary"}}
			}
			cmName := instanceParameterConfigMapName(compParam, "canary", "settings")
			binding := appsv1.ClusterComponentConfig{
				Name: cfgutil.ToPointer("settings"),
				ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cmName}},
				},
			}
			cluster := &appsv1.Cluster{
				ObjectMeta: metav1.ObjectMeta{Namespace: compParam.Namespace, Name: compParam.Spec.ClusterName},
				Spec: appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{
					Name:      compParam.Spec.ComponentName,
					Instances: []appsv1.InstanceTemplate{{Name: "canary", Configs: []appsv1.ClusterComponentConfig{binding}}},
				}}},
			}
			comp := &appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{Namespace: compParam.Namespace, Name: compParam.Name},
				Spec:       appsv1.ComponentSpec{Instances: []appsv1.InstanceTemplate{{Name: "canary"}}},
			}
			its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Namespace: comp.Namespace, Name: comp.Name, Generation: 2}}
			its.Spec.Instances = []workloads.InstanceTemplate{{Name: "canary"}}
			its.Status.Conditions = []metav1.Condition{{Type: string(workloads.InstanceReady), ObservedGeneration: its.Generation}}
			its.Status.InstanceStatus = []workloads.InstanceStatus{{
				TemplateName: cfgutil.ToPointer("canary"), DesiredState: workloads.InstanceDesiredStateActive,
				CurrentState: workloads.InstanceCurrentStatePresent, UpToDate: true,
			}}
			labels := constant.GetCompLabels(compParam.Spec.ClusterName, compParam.Spec.ComponentName)
			labels[constant.KBAppInstanceTemplateLabelKey] = "canary"
			labels[constant.CMConfigurationSpecProviderLabelKey] = "settings"
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Namespace: compParam.Namespace, Name: cmName,
				Labels: labels,
				OwnerReferences: []metav1.OwnerReference{{
					APIVersion: parametersv1alpha1.GroupVersion.String(), Kind: "ComponentParameter", Name: compParam.Name, UID: compParam.UID,
				}},
				Finalizers: []string{constant.ConfigFinalizerName},
			}}
			scheme := runtime.NewScheme()
			for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, workloads.AddToScheme, parametersv1alpha1.AddToScheme} {
				if err := add(scheme); err != nil {
					t.Fatal(err)
				}
			}
			conflict := true
			cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(compParam, its).
				WithObjects(compParam, cluster, comp, its, cm).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, cli client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					if _, updatingCluster := obj.(*appsv1.Cluster); updatingCluster && conflict {
						conflict = false
						return apierrors.NewConflict(schema.GroupResource{Group: appsv1.GroupVersion.Group, Resource: "clusters"}, obj.GetName(), fmt.Errorf("concurrent Cluster update"))
					}
					return cli.Update(ctx, obj, opts...)
				},
			}).Build()
			if deleting {
				if err := cli.Delete(ctx, compParam); err != nil {
					t.Fatal(err)
				}
			}

			r := &ComponentParameterReconciler{Client: cli}
			var reconcile func() (bool, error)
			if deleting {
				reconcile = func() (bool, error) {
					result, err := r.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(compParam)})
					return result.Requeue || result.RequeueAfter > 0, err
				}
			} else {
				reconcile = func() (bool, error) {
					for _, obj := range []client.Object{compParam, cluster, comp} {
						if err := cli.Get(ctx, client.ObjectKeyFromObject(obj), obj); err != nil {
							return false, err
						}
					}
					resource := &Task{ResourceFetcher: parameters.ResourceFetcher[Task]{ClusterObj: cluster, ComponentObj: comp}}
					return r.reconcileInstanceParameters(&taskContext{ctx: ctx, componentParameter: compParam}, resource, false)
				}
			}
			checkRetained := func() {
				t.Helper()
				if err := cli.Get(ctx, client.ObjectKeyFromObject(cm), cm); err != nil {
					t.Fatalf("scoped ConfigMap was released early: %v", err)
				}
				if len(cm.Finalizers) == 0 {
					t.Fatal("ConfigMap finalizer was cleared before consumers released it")
				}
				if err := cli.Get(ctx, client.ObjectKeyFromObject(compParam), compParam); err != nil {
					t.Fatalf("ComponentParameter was deleted before its configuration: %v", err)
				}
			}
			waitForRelease := func() {
				t.Helper()
				if pending, err := reconcile(); !pending || err != nil {
					t.Fatalf("expected cleanup to wait: pending=%t, err=%v", pending, err)
				}
				checkRetained()
			}

			if pending, err := reconcile(); conflict || (!pending && !apierrors.IsConflict(err)) {
				t.Fatalf("expected retry after an injected Cluster conflict: pending=%t, err=%v", pending, err)
			}
			checkRetained()
			if err := cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil {
				t.Fatal(err)
			}
			if len(cluster.Spec.ComponentSpecs[0].Instances[0].Configs) != 1 {
				t.Fatal("a failed update changed the persisted Cluster binding")
			}

			// Apps can still consume the old binding while the Cluster update is pending.
			comp.Spec.Instances[0].Configs = []appsv1.ClusterComponentConfig{binding}
			if err := cli.Update(ctx, comp); err != nil {
				t.Fatal(err)
			}
			waitForRelease()
			if err := cli.Get(ctx, client.ObjectKeyFromObject(cluster), cluster); err != nil {
				t.Fatal(err)
			}
			if len(cluster.Spec.ComponentSpecs[0].Instances[0].Configs) != 0 {
				t.Fatal("the committed Cluster still references the withdrawn ConfigMap")
			}
			waitForRelease()

			its.Spec.Instances[0].Configs = []workloads.ConfigTemplate{{Name: "settings", Volume: &workloads.ConfigVolumeBinding{ConfigMapName: cmName}}}
			if err := cli.Update(ctx, its); err != nil {
				t.Fatal(err)
			}
			comp.Spec.Instances[0].Configs = nil
			if err := cli.Update(ctx, comp); err != nil {
				t.Fatal(err)
			}
			waitForRelease()

			its.Spec.Instances[0].Configs = nil
			its.Generation++
			if err := cli.Update(ctx, its); err != nil {
				t.Fatal(err)
			}
			waitForRelease()

			its.Status.Conditions[0].ObservedGeneration = its.Generation
			its.Status.InstanceStatus[0].UpToDate = false
			its.Status.InstanceStatus[0].CurrentRevision = "old"
			its.Status.InstanceStatus[0].UpdateRevision = "new"
			if err := cli.Status().Update(ctx, its); err != nil {
				t.Fatal(err)
			}
			waitForRelease()

			its.Status.InstanceStatus[0].UpToDate = true
			its.Status.InstanceStatus[0].CurrentRevision = "new"
			if err := cli.Status().Update(ctx, its); err != nil {
				t.Fatal(err)
			}
			if pending, err := reconcile(); pending || err != nil {
				t.Fatalf("expected cleanup to finish: pending=%t, err=%v", pending, err)
			}
			if err := cli.Get(ctx, client.ObjectKeyFromObject(cm), cm); !apierrors.IsNotFound(err) {
				t.Fatalf("expected scoped ConfigMap to be deleted after release, got %v", err)
			}
			if deleting {
				if err := cli.Get(ctx, client.ObjectKeyFromObject(compParam), compParam); !apierrors.IsNotFound(err) {
					t.Fatalf("expected ComponentParameter to be deleted after release, got %v", err)
				}
			}
		})
	}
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

		It("renders parameters using the instance template resources", func() {
			_, cluster, comp, _, _ := mockReconcileResource(func(cm *corev1.ConfigMap, _ *appsv1.ComponentDefinition) {
				Eventually(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(cm), func(obj *corev1.ConfigMap) {
					obj.Data[testparameters.MysqlConfigFile] = strings.NewReplacer(
						"server-id=1", "server-id={{ getContainerMemory (index $.podSpec.containers 0) }}",
						"log-bin=master-bin", "log-bin=master-bin-{{ $.component.resources.limits.memory }}",
						"innodb-buffer-pool-size=512M", "innodb-buffer-pool-size={{ getContainerRequestMemory (index $.podSpec.containers 0) }}",
					).Replace(obj.Data[testparameters.MysqlConfigFile])
				})).Should(Succeed())
			})
			sharedResources := corev1.ResourceRequirements{
				Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("512Mi")},
				Limits:   corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("1Gi")},
			}
			namedResources := corev1.ResourceRequirements{Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}}
			instances := []appsv1.InstanceTemplate{{Name: "canary", Resources: &namedResources}}
			Expect(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(cluster), func(obj *appsv1.Cluster) {
				obj.Spec.ComponentSpecs[0].Replicas = 2
				obj.Spec.ComponentSpecs[0].Resources = sharedResources
				obj.Spec.ComponentSpecs[0].Instances = instances
			})()).Should(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, client.ObjectKeyFromObject(comp), func(obj *appsv1.Component) {
				obj.Spec.Replicas = 2
				obj.Spec.Resources = sharedResources
				obj.Spec.Instances = instances
			})()).Should(Succeed())
			sharedKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
			Eventually(testapps.CheckObj(&testCtx, sharedKey, func(g Gomega, cm *corev1.ConfigMap) {
				content := cm.Data[testparameters.MysqlConfigFile]
				g.Expect(content).Should(ContainSubstring("server-id=1073741824"))
				g.Expect(content).Should(ContainSubstring("log-bin=master-bin-1Gi"))
				g.Expect(content).Should(ContainSubstring("innodb-buffer-pool-size=536870912"))
			})).Should(Succeed())
			cpKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GenerateComponentConfigurationName(clusterName, defaultCompName)}
			cp := &parametersv1alpha1.ComponentParameter{}
			Expect(k8sClient.Get(testCtx.Ctx, cpKey, cp)).Should(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, cpKey, func(obj *parametersv1alpha1.ComponentParameter) {
				obj.Spec.Instances = []parametersv1alpha1.InstanceTemplateParameters{{
					Name:    "canary",
					Desired: &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"max_connections": cfgutil.ToPointer("1200")}},
				}}
			})()).Should(Succeed())
			key := client.ObjectKey{Namespace: comp.Namespace, Name: instanceParameterConfigMapName(cp, "canary", configSpecName)}
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, cm *corev1.ConfigMap) {
				content := cm.Data[testparameters.MysqlConfigFile]
				g.Expect(content).Should(ContainSubstring("max_connections=1200"))
				g.Expect(content).Should(ContainSubstring("server-id=2147483648"))
				g.Expect(content).Should(ContainSubstring("log-bin=master-bin-2Gi"))
				g.Expect(content).Should(ContainSubstring("innodb-buffer-pool-size=536870912"))
			})).Should(Succeed())
		})

		It("applies and withdraws parameters for a named instance template", func() {
			_, cluster, comp, _, its := mockReconcileResource()
			clusterKey := client.ObjectKeyFromObject(cluster)
			compKey := client.ObjectKeyFromObject(comp)
			itsKey := client.ObjectKeyFromObject(its)
			const scope = "canary"
			instances := []appsv1.InstanceTemplate{{Name: scope, Replicas: cfgutil.ToPointer(int32(1))}}
			Expect(testapps.GetAndChangeObj(&testCtx, clusterKey, func(obj *appsv1.Cluster) {
				obj.Spec.ComponentSpecs[0].Replicas = 2
				obj.Spec.ComponentSpecs[0].Instances = instances
			})()).Should(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, compKey, func(obj *appsv1.Component) {
				obj.Labels[constant.KBAppComponentLabelKey] = defaultCompName
				obj.Spec.Replicas = 2
				obj.Spec.Instances = instances
			})()).Should(Succeed())
			key := client.ObjectKey{Namespace: comp.Namespace, Name: core.GenerateComponentConfigurationName(clusterName, defaultCompName)}
			cp := &parametersv1alpha1.ComponentParameter{}
			Eventually(func() error { return testCtx.Cli.Get(testCtx.Ctx, key, cp) }).Should(Succeed())
			cmName := instanceParameterConfigMapName(cp, scope, configSpecName)
			cmKey := client.ObjectKey{Namespace: comp.Namespace, Name: cmName}
			sharedKey := client.ObjectKey{Namespace: comp.Namespace, Name: core.GetComponentCfgName(clusterName, defaultCompName, configSpecName)}
			var sharedData string
			Eventually(testapps.CheckObj(&testCtx, sharedKey, func(g Gomega, cm *corev1.ConfigMap) {
				sharedData = cm.Data[testparameters.MysqlConfigFile]
				g.Expect(sharedData).ShouldNot(BeEmpty())
			})).Should(Succeed())

			observeMount := func(hash *string, configPublished, upToDate bool) {
				Expect(testapps.GetAndChangeObj(&testCtx, itsKey, func(obj *workloads.InstanceSet) {
					obj.Spec.Replicas = cfgutil.ToPointer(int32(2))
					obj.Spec.Instances = []workloads.InstanceTemplate{{Name: scope, Replicas: cfgutil.ToPointer(int32(1))}}
					if configPublished {
						obj.Spec.Instances[0].Configs = []workloads.ConfigTemplate{{
							Name: configSpecName, Volume: &workloads.ConfigVolumeBinding{ConfigMapName: cmName}, ConfigHash: hash,
						}}
					}
				})()).Should(Succeed())
				Expect(testapps.GetAndChangeObjStatus(&testCtx, itsKey, func(obj *workloads.InstanceSet) {
					obj.Status.Replicas = 2
					obj.Status.Conditions = []metav1.Condition{{
						Type: string(workloads.InstanceReady), Status: metav1.ConditionTrue, Reason: "Ready",
						ObservedGeneration: obj.Generation, LastTransitionTime: metav1.Now(),
					}}
					obj.Status.InstanceStatus = []workloads.InstanceStatus{
						{PodName: obj.Name + "-0", TemplateName: cfgutil.ToPointer(""), UpToDate: true},
						{PodName: obj.Name + "-" + scope + "-0", TemplateName: cfgutil.ToPointer(scope), UpToDate: upToDate,
							Configs: []workloads.InstanceConfigStatus{{Name: configSpecName, ConfigHash: hash}}},
					}
				})()).Should(Succeed())
			}
			viewKey := client.ObjectKey{Namespace: comp.Namespace, Name: "canary-submission"}
			for _, value := range []string{"1000", "1200"} {
				if value == "1000" {
					Expect(testapps.GetAndChangeObj(&testCtx, key, func(obj *parametersv1alpha1.ComponentParameter) {
						obj.Spec.Instances = []parametersv1alpha1.InstanceTemplateParameters{{
							Name: scope, Desired: &parametersv1alpha1.ParameterInputs{
								Assignments: map[string]*string{"max_connections": cfgutil.ToPointer(value)},
							},
						}}
					})()).Should(Succeed())
				} else {
					view := &parametersv1alpha1.ParameterView{
						ObjectMeta: metav1.ObjectMeta{
							Namespace: viewKey.Namespace,
							Name:      viewKey.Name,
							Labels:    map[string]string{testCtx.TestObjLabelKey: "true"},
						},
						Spec: parametersv1alpha1.ParameterViewSpec{
							ParameterRef:         corev1.LocalObjectReference{Name: key.Name},
							InstanceTemplateName: scope,
							TemplateName:         configSpecName,
							FileName:             testparameters.MysqlConfigFile,
							Mode:                 parametersv1alpha1.ParameterViewReadWriteMode,
						},
					}
					Expect(k8sClient.Create(testCtx.Ctx, view)).Should(Succeed())
					Eventually(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
						g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.ParameterViewSyncedPhase))
						g.Expect(obj.Spec.Content.Text).Should(ContainSubstring("max_connections=1000"))
					})).Should(Succeed())
					Expect(testapps.GetAndChangeObj(&testCtx, viewKey, func(obj *parametersv1alpha1.ParameterView) {
						obj.Spec.Content.Text = strings.Replace(obj.Spec.Content.Text, "max_connections=1000", "max_connections="+value, 1)
					})()).Should(Succeed())
				}
				var target appsv1.ClusterComponentConfig
				var hash string
				Eventually(testapps.CheckObj(&testCtx, cmKey, func(g Gomega, cm *corev1.ConfigMap) {
					g.Expect(cm.Data[testparameters.MysqlConfigFile]).Should(ContainSubstring("max_connections=" + value))
					hash = cm.Labels[constant.CMInsConfigurationHashLabelKey]
					g.Expect(hash).ShouldNot(BeEmpty())
				})).Should(Succeed())
				Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, obj *appsv1.Cluster) {
					configs := obj.Spec.ComponentSpecs[0].Instances[0].Configs
					g.Expect(configs).Should(HaveLen(1))
					target = configs[0]
					g.Expect(target.ConfigMap).ShouldNot(BeNil())
					g.Expect(target.ConfigMap.Name).Should(Equal(cmName))
					g.Expect(target.ConfigHash).Should(Equal(cfgutil.ToPointer(hash)))
				})).Should(Succeed())
				Eventually(testapps.CheckObj(&testCtx, sharedKey, func(g Gomega, cm *corev1.ConfigMap) {
					g.Expect(cm.Data[testparameters.MysqlConfigFile]).Should(Equal(sharedData))
				})).Should(Succeed())
				Expect(testapps.GetAndChangeObj(&testCtx, compKey, func(obj *appsv1.Component) {
					obj.Spec.Instances[0].Configs = []appsv1.ClusterComponentConfig{target}
				})()).Should(Succeed())
				observeMount(target.ConfigHash, true, false)
				Consistently(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
					status := findConfigItemStatus(parameterInstanceStatus(obj, scope).ConfigurationItemStatus, configSpecName)
					if status != nil {
						g.Expect(status.Phase).ShouldNot(Equal(parametersv1alpha1.CFinishedPhase))
					}
				})).Should(Succeed())
				observeMount(target.ConfigHash, true, true)
				Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
					status := findConfigItemStatus(parameterInstanceStatus(obj, scope).ConfigurationItemStatus, configSpecName)
					g.Expect(status).ShouldNot(BeNil())
					g.Expect(status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
				})).Should(Succeed())
			}

			var applied parametersv1alpha1.ParameterViewSubmission
			Eventually(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.ParameterViewSyncedPhase))
				g.Expect(obj.Status.Submissions).Should(HaveLen(1))
				g.Expect(obj.Status.Submissions[0].Result.Phase).Should(Equal(parametersv1alpha1.ParameterViewSubmissionSucceededPhase))
				applied = obj.Status.Submissions[0]
			})).Should(Succeed())

			Expect(testapps.GetAndChangeObj(&testCtx, key, func(obj *parametersv1alpha1.ComponentParameter) {
				obj.Spec.Instances[0].Desired.Assignments["unknown_parameter"] = cfgutil.ToPointer("1")
			})()).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
				status := parameterInstanceStatus(obj, scope)
				g.Expect(status).ShouldNot(BeNil())
				valid := meta.FindStatusCondition(status.Conditions, "Valid")
				g.Expect(valid).ShouldNot(BeNil())
				g.Expect(valid.ObservedGeneration).Should(Equal(obj.Generation))
				g.Expect(valid.Status).Should(Equal(metav1.ConditionFalse))
				g.Expect(valid.Message).Should(ContainSubstring("unknown_parameter"))
				g.Expect(obj.Status.ObservedGeneration).Should(Equal(obj.Generation))
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(parameters.GetItemStatus(&obj.Status, configSpecName).Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			Expect(testapps.GetAndChangeObj(&testCtx, key, func(obj *parametersv1alpha1.ComponentParameter) {
				obj.Spec.Instances = nil
			})()).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, obj *appsv1.Cluster) {
				g.Expect(obj.Spec.ComponentSpecs[0].Instances[0].Configs).Should(BeEmpty())
			})).Should(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, compKey, func(obj *appsv1.Component) {
				obj.Spec.Instances[0].Configs = nil
			})()).Should(Succeed())
			observeMount(nil, false, false)
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
				scopeStatus := parameterInstanceStatus(obj, scope)
				g.Expect(scopeStatus).ShouldNot(BeNil())
				status := findConfigItemStatus(scopeStatus.ConfigurationItemStatus, configSpecName)
				g.Expect(status).ShouldNot(BeNil())
				g.Expect(status.Phase).Should(Equal(parametersv1alpha1.CRunningPhase))
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.CRunningPhase))
			})).Should(Succeed())
			Consistently(testapps.CheckObjExists(&testCtx, cmKey, &corev1.ConfigMap{}, true)).Should(Succeed())

			By("rejecting a shared edit while the named config is being withdrawn")
			Expect(testapps.GetAndChangeObj(&testCtx, key, func(obj *parametersv1alpha1.ComponentParameter) {
				obj.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{"unknown_shared": cfgutil.ToPointer("1")},
				}
			})()).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(obj.Status.Message).Should(ContainSubstring("unknown_shared"))
			})).Should(Succeed())

			By("continuing the withdrawal after a shared template passes validation but fails rendering")
			badTemplate := testparameters.NewComponentTemplateFactory("bad-shared-template", comp.Namespace).
				AddConfigFile(testparameters.MysqlConfigFile, "{{ undefinedSharedFunction }}").
				Create(&testCtx).GetObject()
			Expect(testapps.GetAndChangeObj(&testCtx, key, func(obj *parametersv1alpha1.ComponentParameter) {
				obj.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Templates: map[string]parametersv1alpha1.ConfigTemplateExtension{
						configSpecName: {
							TemplateRef: badTemplate.Name,
							Namespace:   badTemplate.Namespace,
							Policy:      parametersv1alpha1.ReplacePolicy,
						},
					},
				}
			})()).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(obj.Status.Message).Should(ContainSubstring("undefinedSharedFunction"))
			})).Should(Succeed())
			Expect(k8sClient.Get(testCtx.Ctx, cmKey, &corev1.ConfigMap{})).Should(Succeed())

			observeMount(nil, false, true)
			Eventually(testapps.CheckObjExists(&testCtx, cmKey, &corev1.ConfigMap{}, false)).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
				g.Expect(obj.Status.Instances).Should(BeEmpty())
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(obj.Status.Message).Should(ContainSubstring("undefinedSharedFunction"))
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.ParameterViewSyncedPhase))
				g.Expect(obj.Spec.Content.Text).Should(Equal(sharedData))
				g.Expect(obj.Status.Submissions).Should(Equal([]parametersv1alpha1.ParameterViewSubmission{applied}))
			})).Should(Succeed())
		})

		It("keeps the pending result of a superseded named submission", func() {
			_, cluster, comp, _, its := mockReconcileResource()
			clusterKey := client.ObjectKeyFromObject(cluster)
			compKey := client.ObjectKeyFromObject(comp)
			itsKey := client.ObjectKeyFromObject(its)
			const scope = "canary"
			instances := []appsv1.InstanceTemplate{{Name: scope, Replicas: cfgutil.ToPointer(int32(1))}}
			Expect(testapps.GetAndChangeObj(&testCtx, clusterKey, func(obj *appsv1.Cluster) {
				obj.Spec.ComponentSpecs[0].Replicas = 2
				obj.Spec.ComponentSpecs[0].Instances = instances
			})()).Should(Succeed())
			Expect(testapps.GetAndChangeObj(&testCtx, compKey, func(obj *appsv1.Component) {
				obj.Labels[constant.KBAppComponentLabelKey] = defaultCompName
				obj.Spec.Replicas = 2
				obj.Spec.Instances = instances
			})()).Should(Succeed())
			key := client.ObjectKey{Namespace: comp.Namespace, Name: core.GenerateComponentConfigurationName(clusterName, defaultCompName)}
			cp := &parametersv1alpha1.ComponentParameter{}
			Eventually(func() error { return testCtx.Cli.Get(testCtx.Ctx, key, cp) }).Should(Succeed())
			cmName := instanceParameterConfigMapName(cp, scope, configSpecName)
			cmKey := client.ObjectKey{Namespace: comp.Namespace, Name: cmName}
			view := &parametersv1alpha1.ParameterView{
				ObjectMeta: metav1.ObjectMeta{
					Name: "canary-superseded-submission", Namespace: comp.Namespace,
					Labels: map[string]string{testCtx.TestObjLabelKey: "true"},
				},
				Spec: parametersv1alpha1.ParameterViewSpec{
					ParameterRef: corev1.LocalObjectReference{Name: key.Name},
					TemplateName: configSpecName, FileName: testparameters.MysqlConfigFile,
					InstanceTemplateName: scope, Mode: parametersv1alpha1.ParameterViewReadWriteMode,
				},
			}
			Expect(k8sClient.Create(testCtx.Ctx, view)).Should(Succeed())
			viewKey := client.ObjectKeyFromObject(view)
			Eventually(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.ParameterViewSyncedPhase), obj.Status.Message)
				g.Expect(obj.Spec.Content.Text).ShouldNot(ContainSubstring("max_connections=1200"))
			})).Should(Succeed())
			publishConfig := func(value string) appsv1.ClusterComponentConfig {
				var hash string
				Eventually(testapps.CheckObj(&testCtx, cmKey, func(g Gomega, cm *corev1.ConfigMap) {
					g.Expect(cm.Data[testparameters.MysqlConfigFile]).Should(ContainSubstring("max_connections=" + value))
					hash = cm.Labels[constant.CMInsConfigurationHashLabelKey]
					g.Expect(hash).ShouldNot(BeEmpty())
				})).Should(Succeed())
				var target appsv1.ClusterComponentConfig
				Eventually(testapps.CheckObj(&testCtx, clusterKey, func(g Gomega, obj *appsv1.Cluster) {
					configs := obj.Spec.ComponentSpecs[0].Instances[0].Configs
					g.Expect(configs).Should(HaveLen(1))
					target = configs[0]
					g.Expect(target.ConfigHash).Should(Equal(cfgutil.ToPointer(hash)))
				})).Should(Succeed())
				Expect(testapps.GetAndChangeObj(&testCtx, compKey, func(obj *appsv1.Component) {
					obj.Spec.Instances[0].Configs = []appsv1.ClusterComponentConfig{target}
				})()).Should(Succeed())
				return target
			}

			By("submitting 1200 while the workload still uses the shared config")
			Expect(testapps.GetAndChangeObj(&testCtx, viewKey, func(obj *parametersv1alpha1.ParameterView) {
				obj.Spec.Content.Text = strings.Replace(obj.Spec.Content.Text, "gtid_mode=OFF", "gtid_mode=OFF\nmax_connections=1200", 1)
			})()).Should(Succeed())
			publishConfig("1200")

			Eventually(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.ParameterViewSyncedPhase), obj.Status.Message)
				g.Expect(obj.Status.Submissions).Should(HaveLen(1))
				g.Expect(obj.Status.Submissions[0].Result.Phase).Should(Equal(parametersv1alpha1.ParameterViewSubmissionProcessingPhase))
				g.Expect(obj.Spec.Content.Text).Should(ContainSubstring("max_connections=1200"))
			})).Should(Succeed())

			By("replacing the pending 1200 with 1300 through ComponentParameter before applying either")
			Eventually(testapps.GetAndChangeObj(&testCtx, key, func(obj *parametersv1alpha1.ComponentParameter) {
				obj.Spec.Instances[0].Desired.Assignments = map[string]*string{"max_connections": cfgutil.ToPointer("1300")}
			})).Should(Succeed())
			target := publishConfig("1300")
			Expect(testapps.GetAndChangeObj(&testCtx, itsKey, func(obj *workloads.InstanceSet) {
				obj.Spec.Replicas = cfgutil.ToPointer(int32(2))
				obj.Spec.Instances = []workloads.InstanceTemplate{{
					Name: scope,
					Configs: []workloads.ConfigTemplate{{
						Name: configSpecName, ConfigHash: target.ConfigHash,
						Volume: &workloads.ConfigVolumeBinding{ConfigMapName: cmName, VolumeName: configVolumeName},
					}},
				}}
			})()).Should(Succeed())
			Expect(testapps.GetAndChangeObjStatus(&testCtx, itsKey, func(obj *workloads.InstanceSet) {
				obj.Status.Replicas = 2
				obj.Status.Conditions = []metav1.Condition{{
					Type: string(workloads.InstanceReady), Status: metav1.ConditionTrue, Reason: "Ready",
					ObservedGeneration: obj.Generation, LastTransitionTime: metav1.Now(),
				}}
				obj.Status.InstanceStatus = []workloads.InstanceStatus{
					{PodName: obj.Name + "-0", TemplateName: cfgutil.ToPointer(""), UpToDate: true},
					{PodName: obj.Name + "-" + scope + "-0", TemplateName: cfgutil.ToPointer(scope), UpToDate: true,
						Configs: []workloads.InstanceConfigStatus{{Name: configSpecName, ConfigHash: target.ConfigHash}}},
				}
			})()).Should(Succeed())

			Eventually(testapps.CheckObj(&testCtx, key, func(g Gomega, obj *parametersv1alpha1.ComponentParameter) {
				status := findConfigItemStatus(parameterInstanceStatus(obj, scope).ConfigurationItemStatus, configSpecName)
				g.Expect(status).ShouldNot(BeNil())
				g.Expect(status.Phase).Should(Equal(parametersv1alpha1.CFinishedPhase))
				g.Expect(obj.Spec.Instances[0].Desired.Assignments["max_connections"]).Should(Equal(cfgutil.ToPointer("1300")))
			})).Should(Succeed())
			Eventually(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
				g.Expect(obj.Status.Phase).Should(Equal(parametersv1alpha1.ParameterViewSyncedPhase), obj.Status.Message)
				g.Expect(obj.Spec.Content.Text).Should(ContainSubstring("max_connections=1300"))
			})).Should(Succeed())
			Consistently(testapps.CheckObj(&testCtx, viewKey, func(g Gomega, obj *parametersv1alpha1.ParameterView) {
				g.Expect(obj.Status.Submissions).Should(HaveLen(1))
				g.Expect(obj.Status.Submissions[0].Result.Phase).Should(Equal(parametersv1alpha1.ParameterViewSubmissionProcessingPhase))
			}), "2s", "50ms").Should(Succeed())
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

		It("should fail when desired parameters violate ParametersDefinition schema", func() {
			_, _, _, _, _ = mockReconcileResource()

			cfgKey := client.ObjectKey{
				Namespace: testCtx.DefaultNamespace,
				Name:      core.GenerateComponentConfigurationName(clusterName, defaultCompName),
			}
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CFinishedPhase))
			})).Should(Succeed())

			By("write an invalid desired parameter directly to ComponentParameter")
			Eventually(testapps.GetAndChangeObj(&testCtx, cfgKey, func(cfg *parametersv1alpha1.ComponentParameter) {
				cfg.Spec.Desired = &parametersv1alpha1.ParameterInputs{
					Assignments: map[string]*string{
						"max_connections": cfgutil.ToPointer("0"),
					},
				}
			})).Should(Succeed())

			By("verify ComponentParameter fails closed instead of finishing the change")
			Eventually(testapps.CheckObj(&testCtx, cfgKey, func(g Gomega, cfg *parametersv1alpha1.ComponentParameter) {
				g.Expect(cfg.Status.ObservedGeneration).Should(Equal(cfg.Generation))
				g.Expect(cfg.Status.Phase).Should(BeEquivalentTo(parametersv1alpha1.CMergeFailedPhase))
				g.Expect(cfg.Status.Message).Should(ContainSubstring("max_connections"))
				g.Expect(cfg.Status.Message).Should(ContainSubstring("invalid"))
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
		Spec: parametersv1alpha1.ComponentParameterSpec{ClusterName: clusterName, ComponentName: defaultCompName},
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
	_, err := reconciler.Reconcile(ctx, req)
	if !apierrors.IsNotFound(err) {
		t.Errorf("expected missing referenced Service to return a retryable NotFound error, got %v", err)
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
