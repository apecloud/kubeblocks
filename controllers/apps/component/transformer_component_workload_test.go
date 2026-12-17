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

package component

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strings"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/golang/mock/gomock"
	k8sappsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	workloadctrl "github.com/apecloud/kubeblocks/controllers/workloads"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/kbagent"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	kbagentproto "github.com/apecloud/kubeblocks/pkg/kbagent/proto"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

func componentConfigFixture(t *testing.T) (*appsv1.Component, *component.SynthesizedComponent, *runtime.Scheme) {
	t.Helper()
	model.AddScheme(appsv1.AddToScheme)
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, appsv1.AddToScheme, workloads.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	comp := &appsv1.Component{ObjectMeta: metav1.ObjectMeta{Name: "db-mysql", Namespace: "default", UID: types.UID("current-component"), Labels: constant.GetCompLabels("db", "mysql")}}
	synthesizedComp := &component.SynthesizedComponent{
		Namespace: comp.Namespace, ClusterName: "db", Name: "mysql", FullCompName: comp.Name, Generation: "2", Replicas: 1,
		PodSpec:          &corev1.PodSpec{Containers: []corev1.Container{{Name: "db", Image: "db:old"}}, Volumes: []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "default-config"}}}}}},
		Configs:          []workloads.ConfigTemplate{{Name: "main", ConfigHash: ptr.To("default-hash"), Volume: &workloads.ConfigVolumeBinding{VolumeName: "config"}}},
		LifecycleActions: component.SynthesizedLifecycleActions{ComponentLifecycleActions: &appsv1.ComponentLifecycleActions{}},
	}
	return comp, synthesizedComp, scheme
}

func newInstanceTemplateConfigMap(comp *appsv1.Component, name string) *corev1.ConfigMap {
	labels := constant.GetCompLabels("db", "mysql")
	labels[kubeBlockFileTemplateLabelKey] = "true"
	labels[constant.KBAppInstanceTemplateLabelKey] = "canary"
	return &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: comp.Namespace, UID: types.UID(name + "-uid"), Labels: labels,
		OwnerReferences: []metav1.OwnerReference{{APIVersion: appsv1.GroupVersion.String(), Kind: "Component", Name: comp.Name, UID: comp.UID, Controller: ptr.To(true)}}}, Data: map[string]string{"config": "value"}}
}

func buildWorkloadConfigPlan(t *testing.T, cli client.Client, comp *appsv1.Component, synthesizedComp *component.SynthesizedComponent, running *workloads.InstanceSet, maps ...*corev1.ConfigMap) (*componentPlan, error) {
	t.Helper()
	graphCli := model.NewGraphClient(cli)
	dag := graph.NewDAG()
	graphCli.Root(dag, comp, comp, model.ActionStatusPtr())
	transCtx := &componentTransformContext{Context: context.Background(), Client: graphCli, Component: comp, ComponentOrig: comp.DeepCopy(), CompDef: &appsv1.ComponentDefinition{}, SynthesizeComponent: synthesizedComp, RunningWorkload: running}
	transformer := &componentFileTemplateTransformer{}
	runningConfigMaps, err := transformer.getFileTemplateObjects(transCtx, nil)
	if err != nil {
		t.Fatal(err)
	}
	desiredConfigMaps := make(map[string]*corev1.ConfigMap, len(maps))
	for _, cm := range maps {
		old := &corev1.ConfigMap{}
		if err := cli.Get(transCtx.Context, client.ObjectKeyFromObject(cm), old); apierrors.IsNotFound(err) {
			desiredConfigMaps[cm.Name] = cm
		} else if err != nil {
			t.Fatal(err)
		} else {
			runningConfigMaps[cm.Name] = old
			updated := old.DeepCopy()
			updated.Data = cm.Data
			updated.Annotations = cm.Annotations
			desiredConfigMaps[cm.Name] = updated
		}
	}
	builder := &componentPlanBuilder{cli: cli, transCtx: transCtx}
	plan := &componentPlan{dag: dag, transCtx: transCtx, walkFunc: func(v graph.Vertex) error {
		if _, ok := v.(*model.ObjectVertex).Obj.(*appsv1.Component); ok {
			return nil
		}
		return builder.defaultWalkFunc(v)
	}}
	configErr := transformer.handleTemplateObjectChanges(transCtx, dag, runningConfigMaps, desiredConfigMaps)
	transformer.addFileTemplateAssistantObjects(transCtx, desiredConfigMaps)
	if err := (&componentWorkloadTransformer{Client: cli}).Transform(transCtx, dag); err != nil {
		return plan, err
	}
	return plan, configErr
}

func TestConfigPublicationPrecedesWorkload(t *testing.T) {
	for _, update := range []bool{false, true} {
		for _, name := range []string{"shared config", "specialized config", "env"} {
			operation := "create"
			if update {
				operation = "update"
			}
			t.Run(operation+"/"+name, func(t *testing.T) {
				comp, synthesizedComp, scheme := componentConfigFixture(t)
				setTemplateNEnvVars(synthesizedComp, nil, nil)
				synthesizedComp.Instances = []appsv1.InstanceTemplate{{Name: "canary", Replicas: ptr.To(int32(1))}}
				synthesizedComp.InstanceConfigs = map[string][]workloads.ConfigTemplate{"canary": {{
					Name: "main", ConfigHash: ptr.To("special-hash"), Volume: &workloads.ConfigVolumeBinding{ConfigMapName: "special"},
				}}}
				maps := map[string]*corev1.ConfigMap{
					"shared config":      {ObjectMeta: metav1.ObjectMeta{Name: "default-config", Namespace: comp.Namespace}},
					"specialized config": newInstanceTemplateConfigMap(comp, "special"),
					"env": {ObjectMeta: metav1.ObjectMeta{
						Namespace: comp.Namespace,
						Name:      constant.GenerateClusterComponentEnvPattern(synthesizedComp.ClusterName, synthesizedComp.Name),
					}},
				}
				cm := maps[name]
				cm.Data = map[string]string{"value": "new"}
				var running *workloads.InstanceSet
				var objects []client.Object
				if update {
					var err error
					running, err = component.BuildInstanceSet(synthesizedComp, &appsv1.ComponentDefinition{})
					if err != nil {
						t.Fatal(err)
					}
					running.Spec.Instances[0].Configs = nil
					oldCM := cm.DeepCopy()
					oldCM.Data = map[string]string{"value": "old"}
					objects = append(objects, running, oldCM)
				}
				failure := errors.New("config map persistence failed")
				failMap := true
				workloadWrites := 0
				beforeWrite := func(ctx context.Context, c client.Client, obj client.Object) error {
					switch obj := obj.(type) {
					case *corev1.ConfigMap:
						if obj.Name == cm.Name && failMap {
							return failure
						}
					case *workloads.InstanceSet:
						workloadWrites++
						persisted := &corev1.ConfigMap{}
						if err := c.Get(ctx, client.ObjectKeyFromObject(cm), persisted); err != nil || !reflect.DeepEqual(persisted.Data, cm.Data) {
							t.Fatalf("workload written before ConfigMap %s was persisted: %v, %v", cm.Name, persisted.Data, err)
						}
					}
					return nil
				}
				base := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
				cli := interceptor.NewClient(base, interceptor.Funcs{
					Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
						if err := beforeWrite(ctx, c, obj); err != nil {
							return err
						}
						return c.Create(ctx, obj, opts...)
					},
					Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
						if err := beforeWrite(ctx, c, obj); err != nil {
							return err
						}
						return c.Update(ctx, obj, opts...)
					},
				})
				execute := func(plan *componentPlan) error {
					// Exercise the order that can publish the workload first without the dependency.
					return plan.dag.WalkReverseTopoOrder(plan.walkFunc, func(a, b graph.Vertex) bool {
						_, aWorkload := a.(*model.ObjectVertex).Obj.(*workloads.InstanceSet)
						_, bWorkload := b.(*model.ObjectVertex).Obj.(*workloads.InstanceSet)
						return aWorkload && !bWorkload
					})
				}
				plan, err := buildWorkloadConfigPlan(t, cli, comp, synthesizedComp, running, cm)
				if err != nil {
					t.Fatal(err)
				}
				if err := execute(plan); !errors.Is(err, failure) {
					t.Fatalf("expected ConfigMap write failure, got %v", err)
				}
				if workloadWrites != 0 {
					t.Fatal("workload written despite prerequisite failure")
				}

				failMap = false
				plan, err = buildWorkloadConfigPlan(t, cli, comp, synthesizedComp, running, cm)
				if err != nil {
					t.Fatal(err)
				}
				if err := execute(plan); err != nil {
					t.Fatal(err)
				}
				its := &workloads.InstanceSet{}
				if err := cli.Get(context.Background(), client.ObjectKeyFromObject(comp), its); err != nil {
					t.Fatal(err)
				}
				configs := its.Spec.Instances[0].Configs
				if len(configs) != 1 || configs[0].Volume == nil || configs[0].Volume.ConfigMapName != "special" ||
					ptr.Deref(configs[0].ConfigHash, "") != "special-hash" {
					t.Fatalf("workload did not publish the desired config: %v", configs)
				}
			})
		}
	}
}

func TestStopPreservesPublishedComponentConfig(t *testing.T) {
	comp, synthesizedComp, scheme := componentConfigFixture(t)
	running, err := component.BuildInstanceSet(synthesizedComp, &appsv1.ComponentDefinition{})
	if err != nil {
		t.Fatal(err)
	}
	running = running.DeepCopy()
	synthesizedComp.Stop = ptr.To(true)
	synthesizedComp.Configs[0].ConfigHash = ptr.To("deferred-hash")
	synthesizedComp.PodSpec.Volumes[0].ConfigMap.Name = "deferred-map"
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(running).Build()
	plan, err := buildWorkloadConfigPlan(t, cli, comp, synthesizedComp, running)
	if err != nil {
		t.Fatal(err)
	}
	if err := plan.Execute(); err != nil {
		t.Fatal(err)
	}
	current := &workloads.InstanceSet{}
	if err := cli.Get(context.Background(), client.ObjectKeyFromObject(running), current); err != nil {
		t.Fatal(err)
	}
	if !ptr.Deref(current.Spec.Stop, false) || current.Spec.Template.Spec.Volumes[0].ConfigMap.Name != "default-config" || *current.Spec.Configs[0].ConfigHash != "default-hash" {
		t.Fatal("Stop did not preserve published config")
	}
}

func TestStartRestoresComponentAndInstanceTemplateConfigMounts(t *testing.T) {
	model.AddScheme(workloads.AddToScheme)
	for _, viaInstance := range []bool{false, true} {
		t.Run(map[bool]string{false: "direct Pod", true: "Instance"}[viaInstance], func(t *testing.T) {
			ctx := context.Background()
			comp, synthesizedComp, scheme := componentConfigFixture(t)
			if err := clientgoscheme.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			synthesizedComp.EnableInstanceAPI = ptr.To(viaInstance)
			synthesizedComp.PodManagementPolicy = ptr.To(k8sappsv1.ParallelPodManagement)
			synthesizedComp.PodSpec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/etc/db"}}
			synthesizedComp.Replicas = 2
			synthesizedComp.Instances = []appsv1.InstanceTemplate{{Name: "canary", Replicas: ptr.To(int32(1))}}
			shared := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "default-config", Namespace: comp.Namespace}, Data: map[string]string{"config": "shared"}}
			specialized := newInstanceTemplateConfigMap(comp, "specialized-config")
			specialized.Data["config"] = "canary"
			synthesizedComp.InstanceConfigs = map[string][]workloads.ConfigTemplate{"canary": {{
				Name: "main", ConfigHash: ptr.To("specialized-hash"), Volume: &workloads.ConfigVolumeBinding{ConfigMapName: specialized.Name},
			}}}
			running, err := component.BuildInstanceSet(synthesizedComp, &appsv1.ComponentDefinition{})
			if err != nil {
				t.Fatal(err)
			}
			running.UID = "running-its"
			running.Spec.Stop = ptr.To(true)
			cli := fake.NewClientBuilder().WithScheme(scheme).
				WithStatusSubresource(&workloads.InstanceSet{}, &workloads.Instance{}, &corev1.Pod{}).
				WithObjects(running, shared, specialized).Build()
			plan, err := buildWorkloadConfigPlan(t, cli, comp, synthesizedComp, running, shared, specialized)
			if err != nil {
				t.Fatal(err)
			}
			if err := plan.Execute(); err != nil {
				t.Fatal(err)
			}

			key := client.ObjectKeyFromObject(running)
			started := &workloads.InstanceSet{}
			if err := cli.Get(ctx, key, started); err != nil {
				t.Fatal(err)
			}
			if ptr.Deref(started.Spec.Stop, false) || !reflect.DeepEqual(started.Spec.Configs, running.Spec.Configs) ||
				!reflect.DeepEqual(started.Spec.Instances[0].Configs, running.Spec.Instances[0].Configs) {
				t.Fatal("Start did not retain the published configurations")
			}

			recorder := record.NewFakeRecorder(100)
			directController := &workloadctrl.InstanceSetReconciler{Client: cli, Scheme: scheme, Recorder: recorder}
			instanceSetController := &workloadctrl.InstanceSetReconciler2{Client: cli, Scheme: scheme, Recorder: recorder}
			instanceController := &workloadctrl.InstanceReconciler{Client: cli, Scheme: scheme, Recorder: recorder}
			for range 6 {
				request := ctrl.Request{NamespacedName: key}
				if !viaInstance {
					if _, err := directController.Reconcile(ctx, request); err != nil {
						t.Fatal(err)
					}
					continue
				}
				if _, err := instanceSetController.Reconcile(ctx, request); err != nil {
					t.Fatal(err)
				}
				instances := &workloads.InstanceList{}
				if err := cli.List(ctx, instances); err != nil {
					t.Fatal(err)
				}
				for _, instance := range instances.Items {
					if _, err := instanceController.Reconcile(ctx, ctrl.Request{NamespacedName: client.ObjectKeyFromObject(&instance)}); err != nil {
						t.Fatal(err)
					}
				}
			}

			for suffix, want := range map[string]*corev1.ConfigMap{"-0": shared, "-canary-0": specialized} {
				pod := &corev1.Pod{}
				if err := cli.Get(ctx, client.ObjectKey{Namespace: comp.Namespace, Name: running.Name + suffix}, pod); err != nil {
					t.Fatal(err)
				}
				var source string
				for _, volume := range pod.Spec.Volumes {
					if volume.Name == "config" && volume.ConfigMap != nil {
						source = volume.ConfigMap.Name
						break
					}
				}
				if source != want.Name {
					t.Fatalf("Pod %s mounts ConfigMap %q, want %q", pod.Name, source, want.Name)
				}
				mounted := &corev1.ConfigMap{}
				if err := cli.Get(ctx, client.ObjectKeyFromObject(want), mounted); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(mounted.Data, want.Data) {
					t.Fatalf("ConfigMap %s data = %v, want %v", mounted.Name, mounted.Data, want.Data)
				}
			}
		})
	}
}

var _ = Describe("Component Workload Operations Test", func() {
	const (
		clusterName    = "test-cluster"
		compName       = "test-comp"
		kubeblocksName = "kubeblocks"
	)

	var (
		reader         *appsutil.MockReader
		graphCli       model.GraphClient
		dag            *graph.DAG
		comp           *appsv1.Component
		synthesizeComp *component.SynthesizedComponent
	)

	roles := []appsv1.ReplicaRole{
		{Name: "leader", UpdatePriority: 3},
		{Name: "follower", UpdatePriority: 2},
	}

	newDAG := func(graphCli model.GraphClient, comp *appsv1.Component) *graph.DAG {
		d := graph.NewDAG()
		graphCli.Root(d, comp, comp, model.ActionStatusPtr())
		return d
	}

	BeforeEach(func() {
		reader = &appsutil.MockReader{}
		comp = &appsv1.Component{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: testCtx.DefaultNamespace,
				Name:      constant.GenerateClusterComponentName(clusterName, compName),
				Labels: map[string]string{
					constant.AppManagedByLabelKey:   constant.AppName,
					constant.AppInstanceLabelKey:    clusterName,
					constant.KBAppComponentLabelKey: compName,
				},
			},
			Spec: appsv1.ComponentSpec{},
		}

		synthesizeComp = &component.SynthesizedComponent{
			Namespace:   testCtx.DefaultNamespace,
			ClusterName: clusterName,
			Name:        compName,
			Roles:       roles,
			LifecycleActions: component.SynthesizedLifecycleActions{
				ComponentLifecycleActions: &appsv1.ComponentLifecycleActions{
					MemberJoin: &appsv1.Action{
						Exec: &appsv1.ExecAction{
							Image: "test-image",
						},
					},
					MemberLeave: &appsv1.Action{
						Exec: &appsv1.ExecAction{
							Image: "test-image",
						},
					},
					Switchover: &appsv1.Action{
						Exec: &appsv1.ExecAction{
							Image: "test-image",
						},
					},
				},
			},
		}

		graphCli = model.NewGraphClient(reader)
		dag = newDAG(graphCli, comp)
	})

	Context("Start generation", func() {
		It("publishes the desired generation only after the deferred workload update", func() {
			comp.Generation = 2
			comp.Status.Phase = appsv1.StartingComponentPhase
			compDef := &appsv1.ComponentDefinition{}
			synthesizeComp.CompDefName = "db"
			synthesizeComp.ServiceVersion = "1.0.0"
			synthesizeComp.Generation = "1"
			synthesizeComp.Replicas = 1
			synthesizeComp.PodSpec = &corev1.PodSpec{
				Containers: []corev1.Container{{Name: "db", Image: "db:1"}},
			}
			synthesizeComp.LifecycleActions.ComponentLifecycleActions = &appsv1.ComponentLifecycleActions{}
			synthesizeComp.Instances = []appsv1.InstanceTemplate{{Name: "canary", Replicas: ptr.To(int32(1)), ServiceVersion: "1.0.0"}}
			synthesizeComp.InstanceImages = map[string]map[string]string{"canary": {"db": "db:1"}}
			stopped, err := component.BuildInstanceSet(synthesizeComp, compDef)
			Expect(err).ShouldNot(HaveOccurred())
			stopped.Spec.Stop = ptr.To(true)
			cli := fake.NewClientBuilder().WithScheme(k8sClient.Scheme()).WithObjects(stopped).Build()

			synthesizeComp.Generation = "2"
			synthesizeComp.Instances[0].ServiceVersion = "2.0.0"
			synthesizeComp.InstanceImages["canary"]["db"] = "db:2"
			publish := func() *workloads.InstanceSet {
				current := &workloads.InstanceSet{}
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(stopped), current)).Should(Succeed())
				graphCli := model.NewGraphClient(cli)
				dag := newDAG(graphCli, comp)
				transCtx := &componentTransformContext{
					Context:             ctx,
					Client:              graphCli,
					Logger:              logger,
					EventRecorder:       clusterRecorder,
					Component:           comp,
					ComponentOrig:       comp.DeepCopy(),
					CompDef:             compDef,
					SynthesizeComponent: synthesizeComp,
					RunningWorkload:     current,
				}
				Expect((&componentWorkloadTransformer{Client: cli}).Transform(transCtx, dag)).Should(Succeed())
				Expect(graphCli.IsAction(dag, current, model.ActionUpdatePtr())).Should(BeTrue())
				updated := graphCli.FindMatchedVertex(dag, current).(*model.ObjectVertex).Obj.(*workloads.InstanceSet)
				Expect(cli.Update(ctx, updated)).Should(Succeed())
				persisted := &workloads.InstanceSet{}
				Expect(cli.Get(ctx, client.ObjectKeyFromObject(current), persisted)).Should(Succeed())
				return persisted
			}

			started := publish()
			Expect(started.Spec.Stop).Should(BeNil())
			Expect(started.Spec.Instances[0].Images["db"]).Should(Equal("db:1"))
			Expect(started.Annotations[constant.KubeBlocksGenerationKey]).Should(Equal("1"))

			updated := publish()
			Expect(comp.Status.Phase).Should(Equal(appsv1.StartingComponentPhase))
			Expect(updated.Spec.Stop).Should(BeNil())
			Expect(updated.Spec.Instances[0].Images["db"]).Should(Equal("db:2"))
			Expect(updated.Annotations[constant.KubeBlocksGenerationKey]).Should(Equal("2"))
		})
	})

	Context("Data Replication Operations", func() {
		It("blocks scale-out when data actions have no source pod", func() {
			synthesizeComp.Replicas = 1
			synthesizeComp.LifecycleActions.DataDump = testapps.NewLifecycleAction("data-dump")
			synthesizeComp.LifecycleActions.DataLoad = testapps.NewLifecycleAction("data-load")

			runningITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"test-its", clusterName, compName).
				AddAppInstanceLabel(clusterName).
				AddAppComponentLabel(compName).
				AddAppManagedByLabel().
				SetReplicas(0).
				GetObject()
			protoITS := runningITS.DeepCopy()
			protoITS.Spec.Replicas = ptr.To(int32(1))

			transCtx := &componentTransformContext{
				Context:             ctx,
				Client:              graphCli,
				Logger:              logger,
				EventRecorder:       clusterRecorder,
				Component:           comp,
				SynthesizeComponent: synthesizeComp,
			}
			ops, err := newComponentWorkloadOps(transCtx, k8sClient, synthesizeComp,
				comp, runningITS, protoITS, dag)
			Expect(err).ShouldNot(HaveOccurred())

			Expect(ops.scaleOut()).Should(MatchError("no available pod to dump data"))
		})
	})

	Context("Member Leave Operations", func() {
		var (
			ops  *componentWorkloadOps
			pod0 *corev1.Pod
			pod1 *corev1.Pod
			pods []*corev1.Pod
		)

		BeforeEach(func() {
			pod0 = testapps.NewPodFactory(testCtx.DefaultNamespace, "test-pod-0").
				AddContainer(corev1.Container{
					Image: "test-image",
					Name:  "test-container",
				}).
				AddLabels(
					constant.AppManagedByLabelKey, kubeblocksName,
					constant.AppInstanceLabelKey, clusterName,
					constant.KBAppComponentLabelKey, compName,
				).
				GetObject()

			pod1 = testapps.NewPodFactory(testCtx.DefaultNamespace, "test-pod-1").
				AddContainer(corev1.Container{
					Image: "test-image",
					Name:  "test-container",
				}).
				AddLabels(
					constant.AppManagedByLabelKey, kubeblocksName,
					constant.AppInstanceLabelKey, clusterName,
					constant.KBAppComponentLabelKey, compName,
				).
				GetObject()

			pods = []*corev1.Pod{pod0, pod1}

			container := corev1.Container{
				Name:            "mock-container-name",
				Image:           testapps.ApeCloudMySQLImage,
				ImagePullPolicy: corev1.PullIfNotPresent,
			}

			mockITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"test-its", clusterName, compName).
				AddFinalizers([]string{constant.DBClusterFinalizerName}).
				AddContainer(container).
				AddAppInstanceLabel(clusterName).
				AddAppComponentLabel(compName).
				AddAppManagedByLabel().
				SetReplicas(2).
				SetRoles(roles).
				GetObject()

			ops = &componentWorkloadOps{
				transCtx: &componentTransformContext{
					Context:       ctx,
					Client:        graphCli,
					Logger:        logger,
					EventRecorder: clusterRecorder,
				},
				cli:            k8sClient,
				component:      comp,
				synthesizeComp: synthesizeComp,
				runningITS:     mockITS,
				protoITS:       mockITS.DeepCopy(),
				dag:            dag,
			}
		})

		It("should handle switchover for when scale in", func() {
			testapps.MockKBAgentClient(func(recorder *kbacli.MockClientMockRecorder) {
				recorder.Action(gomock.Any(), gomock.Any()).Times(2).DoAndReturn(func(ctx context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
					GinkgoWriter.Printf("ActionRequest: %#v\n", req)
					switch req.Action {
					case "switchover":
						Expect(req.Parameters["KB_SWITCHOVER_CURRENT_NAME"]).Should(Equal(pod1.Name))
					case "memberLeave":
						Expect(req.Parameters["KB_LEAVE_MEMBER_POD_NAME"]).Should(Equal(pod1.Name))
					}
					rsp := kbagentproto.ActionResponse{Message: "mock success"}
					return rsp, nil
				})
			})

			By("setting up leader pod")
			pod1.Labels[constant.RoleLabelKey] = "follower"
			pod1.Labels[constant.RoleLabelKey] = "leader"

			By("executing leave member for leader")
			Expect(ops.leaveMembers([]*corev1.Pod{pod1}, pods, lifecycle.Switchovers{})).Should(Succeed())
		})

		It("should emit events when member leave fails", func() {
			testapps.MockKBAgentClient(func(mockRecorder *kbacli.MockClientMockRecorder) {
				mockRecorder.Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
					if req.Action == "memberLeave" {
						return kbagentproto.ActionResponse{
							Error:   kbagentproto.Error2Type(kbagentproto.ErrTimedOut),
							Message: "member leave timed out",
						}, nil
					}
					return kbagentproto.ActionResponse{}, nil
				}).Times(2)
			})

			eventRecorder := &capturingEventRecorder{}
			ops.transCtx.Component = comp
			ops.transCtx.EventRecorder = eventRecorder

			Expect(ops.leaveMembers([]*corev1.Pod{pod1}, pods, lifecycle.Switchovers{})).ShouldNot(Succeed())
			Expect(eventRecorder.events).Should(HaveLen(1))
			for _, event := range eventRecorder.events {
				Expect(event.reason).Should(Equal(memberLeaveFailedEventReason))
				Expect(event.message).Should(ContainSubstring("pod " + pod1.Name))
			}
		})

		It("should emit events when member join fails", func() {
			testapps.MockKBAgentClient(func(mockRecorder *kbacli.MockClientMockRecorder) {
				mockRecorder.Action(gomock.Any(), gomock.Any()).Return(kbagentproto.ActionResponse{
					Error:   kbagentproto.Error2Type(kbagentproto.ErrFailed),
					Message: "member join failed",
				}, nil).Times(1)
			})

			eventRecorder := &capturingEventRecorder{}
			ops.transCtx.Component = comp
			ops.transCtx.EventRecorder = eventRecorder

			Expect(ops.joinMemberForPod(pod1, pods)).ShouldNot(Succeed())
			Expect(eventRecorder.events).Should(HaveLen(1))
			for _, event := range eventRecorder.events {
				Expect(event.reason).Should(Equal(memberJoinFailedEventReason))
				Expect(event.message).Should(ContainSubstring("pod " + pod1.Name))
			}
		})

		It("should emit a member action failure only when its fingerprint changes", func() {
			eventRecorder := &capturingEventRecorder{}
			ops.transCtx.Component = comp
			ops.transCtx.EventRecorder = eventRecorder
			actionErr := errors.New("member join failed")

			ops.reportMemberActionFailure(pod1, memberJoinFailureFingerprintAnnotationKey,
				memberJoinFailedEventReason, "memberJoin", actionErr)
			Expect(eventRecorder.events).Should(HaveLen(1))

			vertex := graphCli.FindMatchedVertex(dag, pod1)
			Expect(vertex).ShouldNot(BeNil())
			patchedPod := vertex.(*model.ObjectVertex).Obj.(*corev1.Pod)
			Expect(patchedPod.Annotations[memberJoinFailureFingerprintAnnotationKey]).ShouldNot(BeEmpty())

			ops.dag = newDAG(graphCli, comp)
			ops.reportMemberActionFailure(patchedPod, memberJoinFailureFingerprintAnnotationKey,
				memberJoinFailedEventReason, "memberJoin", actionErr)
			Expect(eventRecorder.events).Should(HaveLen(1))

			ops.reportMemberActionFailure(patchedPod, memberJoinFailureFingerprintAnnotationKey,
				memberJoinFailedEventReason, "memberJoin", errors.New("member join timed out"))
			Expect(eventRecorder.events).Should(HaveLen(2))
			changedVertex := graphCli.FindMatchedVertex(ops.dag, patchedPod)
			changedPod := changedVertex.(*model.ObjectVertex).Obj.(*corev1.Pod)

			ops.dag = newDAG(graphCli, comp)
			ops.clearMemberActionFailureFingerprint(changedPod, memberJoinFailureFingerprintAnnotationKey)
			clearedVertex := graphCli.FindMatchedVertex(ops.dag, changedPod)
			clearedPod := clearedVertex.(*model.ObjectVertex).Obj.(*corev1.Pod)
			Expect(clearedPod.Annotations).ShouldNot(HaveKey(memberJoinFailureFingerprintAnnotationKey))
		})

		It("should eliminate upgrade-only diff by preserving legacy config-manager", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers,
				corev1.Container{
					Name:  "config-manager",
					Image: "cm-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
				corev1.Container{
					Name:  "metrics",
					Image: "metrics-image",
				},
			)
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers, corev1.Container{
				Name:  "install-config-manager-tool",
				Image: "tools-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})

			newITS := oldITS.DeepCopy()
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "test-image",
				},
				{
					Name:  "metrics",
					Image: "metrics-image",
				},
			}
			newITS.Spec.Template.Spec.InitContainers = nil
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).Should(BeNil())
		})

		It("should not reintroduce legacy config-manager for workloads that never had it", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-no-legacy", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
				}).
				GetObject()

			newITS := oldITS.DeepCopy()
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "new-image",
				},
			}

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			Expect(merged.Spec.Template.Spec.Containers).Should(HaveLen(1))
			Expect(merged.Spec.Template.Spec.Containers[0].Name).Should(Equal("main"))
			Expect(merged.Spec.Template.Spec.Containers[0].Image).Should(Equal("new-image"))
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).Should(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).Should(BeNil())
			Expect(merged.Spec.Template.Spec.Volumes).Should(BeEmpty())
		})

		It("preserves adopted role-label recovery fields when the gate is disabled", func() {
			oldGate := viper.GetBool(constant.FeatureGateRoleLabelRecovery)
			defer viper.Set(constant.FeatureGateRoleLabelRecovery, oldGate)
			viper.Set(constant.FeatureGateRoleLabelRecovery, false)

			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-role-recovery", clusterName, compName).
				AddContainer(corev1.Container{
					Name: "kbagent",
					VolumeMounts: []corev1.VolumeMount{{
						Name: "kubeblocks-role-label", MountPath: "/etc/kubeblocks/pod-metadata", ReadOnly: true,
					}},
					Env: []corev1.EnvVar{{Name: "KB_AGENT_PROBE", Value: `[{"instance":"","action":"roleProbe","reportPeriodSeconds":15,"reportOnFileChange":["/etc/kubeblocks/pod-metadata"]}]`}},
				}).
				GetObject()
			oldITS.Spec.Template.Spec.Volumes = []corev1.Volume{{
				Name:         "kubeblocks-role-label",
				VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{Items: []corev1.DownwardAPIVolumeFile{{Path: "role", FieldRef: &corev1.ObjectFieldSelector{FieldPath: "metadata.labels['kubeblocks.io/role']"}}}}},
			}}
			newITS := oldITS.DeepCopy()
			newITS.Spec.Template.Spec.Volumes = nil
			newITS.Spec.Template.Spec.Containers[0].VolumeMounts = nil
			newITS.Spec.Template.Spec.Containers[0].Env[0].Value = `[{"instance":"","action":"roleProbe"}]`

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).Should(BeNil())
		})

		It("should preserve only the legacy config-manager resources that still exist on the live template", func() {
			// Some clusters may carry partially migrated legacy resources. The compatibility logic should
			// keep only what still exists on the live template instead of synthesizing a full legacy bundle.
			buildBaseITS := func(name string) *workloads.InstanceSet {
				its := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace, name, clusterName, compName).
					AddContainer(corev1.Container{
						Name:  "main",
						Image: "test-image",
					}).
					GetObject()
				its.Spec.Template.Spec.Containers = append(its.Spec.Template.Spec.Containers, corev1.Container{
					Name:  "config-manager",
					Image: "cm-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				})
				return its
			}

			tests := []struct {
				name            string
				oldITS          *workloads.InstanceSet
				wantInit        bool
				wantVolume      bool
				wantMainMount   bool
				wantConfigMount bool
			}{
				{
					name: "missing legacy init container",
					oldITS: func() *workloads.InstanceSet {
						its := buildBaseITS("old-its-no-legacy-init")
						its.Spec.Template.Spec.Volumes = append(its.Spec.Template.Spec.Volumes, corev1.Volume{
							Name: "kb-tools",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						})
						its.Spec.Template.Spec.Containers[0].VolumeMounts = append(its.Spec.Template.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{
							Name:      "kb-tools",
							MountPath: "/opt/kb-tools",
						})
						return its
					}(),
					wantInit:        false,
					wantVolume:      true,
					wantMainMount:   true,
					wantConfigMount: true,
				},
				{
					name: "missing legacy volume",
					oldITS: func() *workloads.InstanceSet {
						its := buildBaseITS("old-its-no-legacy-volume")
						its.Spec.Template.Spec.InitContainers = append(its.Spec.Template.Spec.InitContainers, corev1.Container{
							Name:  "install-config-manager-tool",
							Image: "tools-image",
							VolumeMounts: []corev1.VolumeMount{{
								Name:      "kb-tools",
								MountPath: "/opt/kb-tools",
							}},
						})
						its.Spec.Template.Spec.Containers[0].VolumeMounts = append(its.Spec.Template.Spec.Containers[0].VolumeMounts, corev1.VolumeMount{
							Name:      "kb-tools",
							MountPath: "/opt/kb-tools",
						})
						return its
					}(),
					wantInit:        true,
					wantVolume:      false,
					wantMainMount:   true,
					wantConfigMount: true,
				},
				{
					name: "missing business mount for legacy volume",
					oldITS: func() *workloads.InstanceSet {
						its := buildBaseITS("old-its-no-business-mount")
						its.Spec.Template.Spec.InitContainers = append(its.Spec.Template.Spec.InitContainers, corev1.Container{
							Name:  "install-config-manager-tool",
							Image: "tools-image",
							VolumeMounts: []corev1.VolumeMount{{
								Name:      "kb-tools",
								MountPath: "/opt/kb-tools",
							}},
						})
						its.Spec.Template.Spec.Volumes = append(its.Spec.Template.Spec.Volumes, corev1.Volume{
							Name: "kb-tools",
							VolumeSource: corev1.VolumeSource{
								EmptyDir: &corev1.EmptyDirVolumeSource{},
							},
						})
						return its
					}(),
					wantInit:        true,
					wantVolume:      true,
					wantMainMount:   false,
					wantConfigMount: true,
				},
			}

			for _, tt := range tests {
				By(tt.name)
				newITS := tt.oldITS.DeepCopy()
				newITS.Spec.Template.Spec.Containers = []corev1.Container{
					{
						Name:  "main",
						Image: "new-image",
					},
				}
				newITS.Spec.Template.Spec.InitContainers = nil
				newITS.Spec.Template.Spec.Volumes = nil

				merged, err := copyAndMergeITS(tt.oldITS, newITS, legacyConfigManagerPolicyKeep)

				Expect(err).Should(Succeed())
				Expect(merged).ShouldNot(BeNil())

				_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
				Expect(cfg).ShouldNot(BeNil())
				Expect(hasVolumeMount(cfg.VolumeMounts, "kb-tools")).Should(Equal(tt.wantConfigMount))

				_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
				if tt.wantInit {
					Expect(init).ShouldNot(BeNil())
				} else {
					Expect(init).Should(BeNil())
				}

				if tt.wantVolume {
					Expect(merged.Spec.Template.Spec.Volumes).ShouldNot(BeEmpty())
					Expect(hasVolumeByName(func() map[string]struct{} {
						names := map[string]struct{}{}
						for _, volume := range merged.Spec.Template.Spec.Volumes {
							names[volume.Name] = struct{}{}
						}
						return names
					}(), "kb-tools")).Should(BeTrue())
				} else {
					Expect(merged.Spec.Template.Spec.Volumes).Should(BeEmpty())
				}

				_, main := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "main")
				Expect(main).ShouldNot(BeNil())
				Expect(hasVolumeMount(main.VolumeMounts, "kb-tools")).Should(Equal(tt.wantMainMount))
			}
		})

		It("should keep legacy config-manager ordering during in-place business changes", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-order", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers,
				corev1.Container{
					Name:  "config-manager",
					Image: "cm-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
				corev1.Container{
					Name:  "exporter",
					Image: "exporter-image",
				},
			)
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers,
				corev1.Container{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-old"},
				},
				corev1.Container{
					Name:  "install-config-manager-tool",
					Image: "tools-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
			)
			oldITS.Spec.Template.Spec.Volumes = append(oldITS.Spec.Template.Spec.Volumes, corev1.Volume{
				Name: "kb-tools",
				VolumeSource: corev1.VolumeSource{
					EmptyDir: &corev1.EmptyDirVolumeSource{},
				},
			})

			newITS := oldITS.DeepCopy()
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "main-business-upgrade",
				},
				{
					Name:  "exporter",
					Image: "exporter-business-upgrade",
				},
			}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{
				{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-new"},
				},
			}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).ShouldNot(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).ShouldNot(BeNil())
			Expect(len(merged.Spec.Template.Spec.Volumes)).ShouldNot(BeZero())
			for _, c := range merged.Spec.Template.Spec.Containers {
				if c.Name == "main" {
					Expect(len(c.VolumeMounts)).Should(Equal(1))
					Expect(c.VolumeMounts[0].Name).Should(Equal("kb-tools"))
				}
			}
			Expect(merged.Spec.Template.Spec.Containers[0].Name).Should(Equal("main"))
			Expect(merged.Spec.Template.Spec.Containers[1].Name).Should(Equal("config-manager"))
			Expect(merged.Spec.Template.Spec.Containers[2].Name).Should(Equal("exporter"))
			Expect(merged.Spec.Template.Spec.InitContainers[0].Name).Should(Equal("business-init"))
			Expect(merged.Spec.Template.Spec.InitContainers[0].Command).Should(Equal([]string{"prepare-new"}))
			Expect(merged.Spec.Template.Spec.InitContainers[1].Name).Should(Equal("install-config-manager-tool"))
		})

		It("should drop legacy config-manager when business changes already recreate pods", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-recreate", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers, corev1.Container{
				Name:  "install-config-manager-tool",
				Image: "tools-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append([]corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-old"},
			}}, oldITS.Spec.Template.Spec.InitContainers...)

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "test-image",
				},
			}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyCleanup)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).Should(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).Should(BeNil())
			Expect(merged.Spec.Template.Spec.Volumes).Should(BeEmpty())
		})

		It("should clean legacy config-manager when component annotation allows cleanup on recreate rollout", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-recreate-false-annotation", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers,
				corev1.Container{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-old"},
				},
				corev1.Container{
					Name:  "install-config-manager-tool",
					Image: "tools-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
			)

			comp := &appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constant.LegacyConfigManagerRequiredAnnotationKey: "false",
					},
				},
			}

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{{
				Name:  "main",
				Image: "test-image",
			}}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerRequired(comp))

			Expect(err).Should(Succeed())
			Expect(legacyConfigManagerRequired(comp)).Should(Equal(legacyConfigManagerPolicyCleanup))
			Expect(merged).ShouldNot(BeNil())

			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).Should(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).Should(BeNil())
			Expect(hasVolumeByName(func() map[string]struct{} {
				names := map[string]struct{}{}
				for _, volume := range merged.Spec.Template.Spec.Volumes {
					names[volume.Name] = struct{}{}
				}
				return names
			}(), "kb-tools")).Should(BeFalse())
			_, main := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "main")
			Expect(main).ShouldNot(BeNil())
			Expect(hasVolumeMount(main.VolumeMounts, "kb-tools")).Should(BeFalse())
		})

		It("uses the new ConfigMap source while retaining the legacy config-manager", func() {
			configMount := corev1.VolumeMount{Name: "config", MountPath: "/etc/db"}
			configVolume := corev1.Volume{
				Name: "config",
				VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "old-config"},
				}},
			}
			legacyVolume := corev1.Volume{
				Name: "legacy-scripts",
				VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "legacy-scripts"},
				}},
			}
			legacyContainer := corev1.Container{
				Name: "config-manager", Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{configMount, {Name: "legacy-scripts", MountPath: "/opt/scripts"}},
			}
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace, "old-its-config-source", clusterName, compName).
				AddContainer(corev1.Container{Name: "main", Image: "test-image", VolumeMounts: []corev1.VolumeMount{configMount}}).
				AddContainer(legacyContainer).
				AddVolume(configVolume).
				AddVolume(legacyVolume).
				GetObject()
			oldITS.Spec.Configs = []workloads.ConfigTemplate{{Name: "server", ConfigHash: ptr.To("old-hash")}}
			desired := oldITS.DeepCopy()
			desired.Spec.Configs[0].ConfigHash = ptr.To("new-hash")
			newSpec := &desired.Spec.Template.Spec
			newSpec.Containers = newSpec.Containers[:1]
			newSpec.Volumes = newSpec.Volumes[:1]
			newSpec.Volumes[0].ConfigMap.Name = "new-config"

			merged, err := copyAndMergeITS(oldITS, desired, legacyConfigManagerPolicyKeep)
			Expect(err).To(Succeed())
			Expect(merged).NotTo(BeNil())
			Expect(merged.Spec.Template.Spec.Containers).To(ContainElement(legacyContainer))
			Expect(merged.Spec.Template.Spec.Volumes).To(Equal([]corev1.Volume{newSpec.Volumes[0], legacyVolume}))
		})

		It("should keep legacy config-manager when compatibility annotation is still required", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-annotation-required", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers,
				corev1.Container{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-old"},
				},
				corev1.Container{
					Name:  "install-config-manager-tool",
					Image: "tools-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
			)

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "test-image",
				},
			}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).ShouldNot(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).ShouldNot(BeNil())
			Expect(merged.Spec.Template.Spec.Volumes).Should(HaveLen(1))
			Expect(merged.Spec.Template.Spec.Volumes[0].Name).Should(Equal("kb-tools"))
		})

		It("should keep legacy config-manager when business changes stay in-place", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-inplace", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers, corev1.Container{
				Name:  "install-config-manager-tool",
				Image: "tools-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append([]corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-old"},
			}}, oldITS.Spec.Template.Spec.InitContainers...)

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "test-image",
				},
			}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).ShouldNot(BeNil())
			Expect(merged.Spec.Template.Spec.InitContainers[0].Name).Should(Equal("business-init"))
			Expect(merged.Spec.Template.Spec.InitContainers[0].Command).Should(Equal([]string{"prepare-new"}))
			Expect(merged.Spec.Template.Spec.InitContainers[1].Name).Should(Equal("install-config-manager-tool"))
		})

		It("should keep legacy config-manager when annotation is absent and rollout stays in-place", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-inplace-no-annotation", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers,
				corev1.Container{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-old"},
				},
				corev1.Container{
					Name:  "install-config-manager-tool",
					Image: "tools-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
			)

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{
				{
					Name:  "main",
					Image: "test-image",
				},
			}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).ShouldNot(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).ShouldNot(BeNil())
			Expect(merged.Spec.Template.Spec.Volumes).Should(HaveLen(1))
			Expect(merged.Spec.Template.Spec.Volumes[0].Name).Should(Equal("kb-tools"))
		})

		It("should keep legacy config-manager when annotation is absent and rollout recreates pods", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-recreate-no-annotation", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers,
				corev1.Container{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-old"},
				},
				corev1.Container{
					Name:  "install-config-manager-tool",
					Image: "tools-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
			)

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{{
				Name:  "main",
				Image: "test-image",
			}}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyKeep)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).ShouldNot(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).ShouldNot(BeNil())
			Expect(merged.Spec.Template.Spec.Volumes).Should(HaveLen(1))
		})

		It("should keep legacy config-manager when annotation is false but rollout stays in-place", func() {
			oldITS := testapps.NewInstanceSetFactory(testCtx.DefaultNamespace,
				"old-its-inplace-false-annotation", clusterName, compName).
				AddContainer(corev1.Container{
					Name:  "main",
					Image: "test-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				}).
				AddVolume(corev1.Volume{
					Name: "kb-tools",
					VolumeSource: corev1.VolumeSource{
						EmptyDir: &corev1.EmptyDirVolumeSource{},
					},
				}).
				GetObject()
			oldITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			oldITS.Spec.Template.Spec.Containers = append(oldITS.Spec.Template.Spec.Containers, corev1.Container{
				Name:  "config-manager",
				Image: "cm-image",
				VolumeMounts: []corev1.VolumeMount{{
					Name:      "kb-tools",
					MountPath: "/opt/kb-tools",
				}},
			})
			oldITS.Spec.Template.Spec.InitContainers = append(oldITS.Spec.Template.Spec.InitContainers,
				corev1.Container{
					Name:    "business-init",
					Image:   "init-image",
					Command: []string{"prepare-old"},
				},
				corev1.Container{
					Name:  "install-config-manager-tool",
					Image: "tools-image",
					VolumeMounts: []corev1.VolumeMount{{
						Name:      "kb-tools",
						MountPath: "/opt/kb-tools",
					}},
				},
			)

			newITS := oldITS.DeepCopy()
			newITS.Spec.PodUpgradePolicy = appsv1.PreferInPlacePodUpdatePolicyType
			newITS.Spec.Template.Spec.Containers = []corev1.Container{{
				Name:  "main",
				Image: "test-image",
			}}
			newITS.Spec.Template.Spec.InitContainers = []corev1.Container{{
				Name:    "business-init",
				Image:   "init-image",
				Command: []string{"prepare-new"},
			}}
			newITS.Spec.Template.Spec.Volumes = nil

			merged, err := copyAndMergeITS(oldITS, newITS, legacyConfigManagerPolicyCleanup)

			Expect(err).Should(Succeed())
			Expect(merged).ShouldNot(BeNil())
			_, cfg := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.Containers, "config-manager")
			Expect(cfg).ShouldNot(BeNil())
			_, init := intctrlutil.GetContainerByName(merged.Spec.Template.Spec.InitContainers, "install-config-manager-tool")
			Expect(init).ShouldNot(BeNil())
			Expect(merged.Spec.Template.Spec.Volumes).Should(HaveLen(1))
		})

		It("should resolve legacy config-manager policy conservatively when annotation is missing", func() {
			Expect(legacyConfigManagerRequired(nil)).Should(Equal(legacyConfigManagerPolicyKeep))
			Expect(legacyConfigManagerRequired(&appsv1.Component{})).Should(Equal(legacyConfigManagerPolicyKeep))
			Expect(legacyConfigManagerRequired(&appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constant.LegacyConfigManagerRequiredAnnotationKey: "true",
					},
				},
			})).Should(Equal(legacyConfigManagerPolicyKeep))
			Expect(legacyConfigManagerRequired(&appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constant.LegacyConfigManagerRequiredAnnotationKey: "false",
					},
				},
			})).Should(Equal(legacyConfigManagerPolicyCleanup))
			Expect(legacyConfigManagerRequired(&appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{
						constant.LegacyConfigManagerRequiredAnnotationKey: "",
					},
				},
			})).Should(Equal(legacyConfigManagerPolicyKeep))
		})
	})

	Context("workload helper edge cases", func() {
		It("detects pod resource and metadata-only template changes", func() {
			emptySpec := corev1.PodSpec{
				Containers: []corev1.Container{{Name: "main"}},
			}
			Expect(hasPodResourceChanges(emptySpec, emptySpec)).Should(BeFalse())

			resourceSpec := corev1.PodSpec{
				Containers: []corev1.Container{{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Limits: corev1.ResourceList{
							corev1.ResourceCPU: resource.MustParse("1"),
						},
					},
				}},
			}
			Expect(hasPodResourceChanges(emptySpec, resourceSpec)).Should(BeTrue())

			oldTemplate := corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{"app": "old"},
				},
				Spec: emptySpec,
			}
			newTemplate := *oldTemplate.DeepCopy()
			Expect(hasPodUpdateTemplateChanges(oldTemplate, newTemplate)).Should(BeFalse())

			newTemplate.Labels = map[string]string{"app": "new"}
			Expect(hasPodUpdateTemplateChanges(oldTemplate, newTemplate)).Should(BeTrue())

			newTemplate = *oldTemplate.DeepCopy()
			newTemplate.Annotations = map[string]string{"rollout": "yes"}
			Expect(hasPodUpdateTemplateChanges(oldTemplate, newTemplate)).Should(BeTrue())

			newTemplate = *oldTemplate.DeepCopy()
			deadline := int64(30)
			newTemplate.Spec.ActiveDeadlineSeconds = &deadline
			Expect(hasPodUpdateTemplateChanges(oldTemplate, newTemplate)).Should(BeTrue())

			newTemplate = *oldTemplate.DeepCopy()
			newTemplate.Spec.Tolerations = []corev1.Toleration{{Key: "dedicated", Value: "db"}}
			Expect(hasPodUpdateTemplateChanges(oldTemplate, newTemplate)).Should(BeTrue())
		})

		It("preserves legacy volume and mount order without synthesizing missing business entries", func() {
			oldVolumes := []corev1.Volume{
				{Name: "data"},
				{Name: "kb-tools"},
				{Name: "logs"},
			}
			newVolumes := []corev1.Volume{
				{Name: "logs"},
				{Name: "data"},
				{Name: "cache"},
			}
			mergedVolumes := preserveLegacyVolumeOrder(oldVolumes, newVolumes, map[string]struct{}{"kb-tools": {}})
			Expect([]string{mergedVolumes[0].Name, mergedVolumes[1].Name, mergedVolumes[2].Name, mergedVolumes[3].Name}).
				Should(Equal([]string{"data", "kb-tools", "logs", "cache"}))
			Expect(preserveLegacyVolumeOrder(oldVolumes, newVolumes, nil)).Should(Equal(newVolumes))

			oldMounts := []corev1.VolumeMount{
				{Name: "data", MountPath: "/data"},
				{Name: "kb-tools", MountPath: "/opt/kb-tools"},
				{Name: "logs", MountPath: "/logs"},
			}
			newMounts := []corev1.VolumeMount{
				{Name: "logs", MountPath: "/logs"},
				{Name: "cache", MountPath: "/cache"},
				{Name: "data", MountPath: "/data"},
			}
			mergedMounts := preserveLegacyVolumeMountOrder(oldMounts, newMounts, "kb-tools")
			Expect([]string{mergedMounts[0].Name, mergedMounts[1].Name, mergedMounts[2].Name, mergedMounts[3].Name}).
				Should(Equal([]string{"data", "kb-tools", "logs", "cache"}))
			Expect(volumeMountKey(corev1.VolumeMount{Name: "data", MountPath: "/data", SubPath: "main"})).
				Should(Equal("data|/data|main"))
			Expect(preserveLegacyVolumeMountOrder(oldMounts, append(newMounts, corev1.VolumeMount{Name: "kb-tools"}), "kb-tools")).
				Should(HaveLen(4))
			Expect(preserveLegacyVolumeMountOrder(newMounts, newMounts, "kb-tools")).Should(Equal(newMounts))
		})

		It("collects and restores container resource and volume mount helpers", func() {
			containers := []corev1.Container{
				{
					Name: "main",
					Resources: corev1.ResourceRequirements{
						Requests: corev1.ResourceList{
							corev1.ResourceMemory: resource.MustParse("128Mi"),
						},
					},
					VolumeMounts: []corev1.VolumeMount{{Name: "data"}},
				},
				{
					Name:         "sidecar",
					VolumeMounts: []corev1.VolumeMount{{Name: "logs"}},
				},
			}

			resources := getContainerResources(containers)
			Expect(resources).Should(HaveKey("main"))
			memory := resources["main"].Requests[corev1.ResourceMemory]
			Expect(memory.String()).Should(Equal("128Mi"))

			names := collectVolumeNamesFromContainers(&containers[0], nil, &containers[1])
			Expect(names).Should(HaveKey("data"))
			Expect(names).Should(HaveKey("logs"))
			Expect(hasVolumeMount(containers[0].VolumeMounts, "data")).Should(BeTrue())
			Expect(hasVolumeMount(containers[0].VolumeMounts, "logs")).Should(BeFalse())
		})

		It("decides legacy config-manager cleanup from concrete pod template change classes", func() {
			oldToolsImage := viper.GetString(constant.KBToolsImage)
			defer viper.Set(constant.KBToolsImage, oldToolsImage)
			viper.Set(constant.KBToolsImage, "docker.io/apecloud/kubeblocks-tools:1.0.0")

			baseTemplate := corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{
					Labels: map[string]string{"app": "mysql"},
				},
				Spec: corev1.PodSpec{
					Containers: []corev1.Container{{Name: "main", Image: "mysql:1"}},
				},
			}
			newInstanceSet := func() *workloads.InstanceSet {
				return &workloads.InstanceSet{
					Spec: workloads.InstanceSetSpec{
						Template:         *baseTemplate.DeepCopy(),
						PodUpgradePolicy: appsv1.PreferInPlacePodUpdatePolicyType,
						PodUpdatePolicy:  appsv1.PreferInPlacePodUpdatePolicyType,
					},
				}
			}

			oldITS := newInstanceSet()
			Expect(shouldCleanupLegacyConfigManager(oldITS, newInstanceSet())).Should(BeFalse())

			upgradeITS := newInstanceSet()
			upgradeITS.Spec.Template.Spec.Containers[0].Image = "mysql:2"
			Expect(shouldCleanupLegacyConfigManager(oldITS, upgradeITS)).Should(BeFalse())
			upgradeITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			Expect(shouldCleanupLegacyConfigManager(oldITS, upgradeITS)).Should(BeTrue())

			kbManagedITS := newInstanceSet()
			kbManagedITS.Spec.PodUpgradePolicy = appsv1.ReCreatePodUpdatePolicyType
			kbManagedITS.Spec.Template.Spec.InitContainers = []corev1.Container{
				{Name: "init-kbagent", Image: "docker.io/apecloud/kubeblocks-tools:1.0.0", Command: []string{"cp"}},
			}
			kbManagedITS.Spec.Template.Spec.Containers = append(kbManagedITS.Spec.Template.Spec.Containers,
				corev1.Container{Name: "kbagent", Image: "docker.io/apecloud/kubeblocks-tools:1.0.0", Command: []string{"/bin/kbagent"}})
			kbManagedUpgradeITS := kbManagedITS.DeepCopy()
			kbManagedUpgradeITS.Spec.Template.Spec.InitContainers[0].Image = "mirror.local/apecloud/kubeblocks-tools:1.1.0"
			kbManagedUpgradeITS.Spec.Template.Spec.Containers[1].Image = "mirror.local/apecloud/kubeblocks-tools:1.1.0"
			Expect(shouldCleanupLegacyConfigManager(kbManagedITS, kbManagedUpgradeITS)).Should(BeFalse())

			resourceITS := newInstanceSet()
			resourceITS.Spec.Template.Spec.Containers[0].Resources = corev1.ResourceRequirements{
				Limits: corev1.ResourceList{
					corev1.ResourceCPU: resource.MustParse("2"),
				},
			}
			Expect(shouldCleanupLegacyConfigManager(oldITS, resourceITS)).Should(BeTrue())

			updateITS := newInstanceSet()
			updateITS.Spec.Template.Labels = map[string]string{"app": "mysql", "rollout": "yes"}
			Expect(shouldCleanupLegacyConfigManager(oldITS, updateITS)).Should(BeFalse())
			updateITS.Spec.PodUpdatePolicy = appsv1.ReCreatePodUpdatePolicyType
			Expect(shouldCleanupLegacyConfigManager(oldITS, updateITS)).Should(BeTrue())
		})

		It("copies multi-cluster placement annotation to generated InstanceSet only when present", func() {
			transformer := &componentWorkloadTransformer{}
			its := &workloads.InstanceSet{}

			transformer.buildInstanceSetPlacementAnnotation(&appsv1.Component{}, its)
			Expect(its.Annotations).Should(BeNil())

			transformer.buildInstanceSetPlacementAnnotation(&appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{constant.KBAppMultiClusterPlacementKey: ""},
				},
			}, its)
			Expect(its.Annotations).Should(BeNil())

			transformer.buildInstanceSetPlacementAnnotation(&appsv1.Component{
				ObjectMeta: metav1.ObjectMeta{
					Annotations: map[string]string{constant.KBAppMultiClusterPlacementKey: "ctx-a,ctx-b"},
				},
			}, its)
			Expect(its.Annotations).Should(HaveKeyWithValue(constant.KBAppMultiClusterPlacementKey, "ctx-a,ctx-b"))
		})
	})
})

func TestNonBlockingSwitchoverBeforeScaleIn(t *testing.T) {
	t.Run("complete", func(t *testing.T) { testSwitchoverBeforeScaleIn(t, false) })
	t.Run("cancel", func(t *testing.T) { testSwitchoverBeforeScaleIn(t, true) })
}

func testSwitchoverBeforeScaleIn(t *testing.T, cancel bool) {
	ctx := context.Background()
	comp, synth, scheme := componentConfigFixture(t)
	synth.Replicas = 17
	synth.TemplateVars = map[string]string{"config": strings.Repeat("a", 16384)}
	synth.LifecycleActions.Switchover = &appsv1.Action{
		Exec: &appsv1.ExecAction{Command: []string{"switch"}}, NonBlocking: true,
		TargetPodSelector: appsv1.OrdinalSelector, MatchingKey: "0",
	}
	synth.LifecycleActions.MemberLeave = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"leave"}}}
	synth.LifecycleActions.MemberJoin = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"join"}}}
	def := &appsv1.ComponentDefinition{}
	its, err := component.BuildInstanceSet(synth, def)
	if err != nil {
		t.Fatal(err)
	}
	names, err := component.GetCurrentPodNamesByITS(its)
	if err != nil {
		t.Fatal(err)
	}
	if err := component.StatusReplicasStatus(its, names, true, false); err != nil {
		t.Fatal(err)
	}
	objects := []client.Object{comp, its}
	for _, name := range names {
		objects = append(objects, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{
			Name: name, UID: types.UID(name), Namespace: comp.Namespace, Labels: comp.Labels,
		}})
	}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(comp, its).WithObjects(objects...).Build()
	synth.Replicas = 1

	// All departing replicas select the same agent, which caches one call per action.
	agent := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(agent, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	active := ""
	completed := map[string]bool{}
	left := map[string]bool{}
	failLeave := true
	rejoined := false
	var replacement *corev1.Pod
	agent.EXPECT().Action(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
		response := func(err error) (kbagentproto.ActionResponse, error) {
			return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(err)}, nil
		}
		if req.Action == "memberJoin" {
			name := req.Parameters["KB_JOIN_MEMBER_POD_NAME"]
			if !cancel || !left[name] || rejoined || replacement == nil || !intctrlutil.IsPodReady(replacement) {
				t.Fatalf("unexpected memberJoin for %s", name)
			}
			rejoined = true
			return kbagentproto.ActionResponse{}, nil
		}
		if req.Action == "memberLeave" {
			name := req.Parameters["KB_LEAVE_MEMBER_POD_NAME"]
			if !completed[name] || left[name] {
				t.Fatalf("memberLeave before switchover finished for %s", name)
			}
			if failLeave {
				failLeave = false
				delete(completed, name)
				return response(kbagentproto.ErrFailed)
			}
			left[name] = true
			return kbagentproto.ActionResponse{}, nil
		}
		name := req.Parameters["KB_SWITCHOVER_CURRENT_NAME"]
		if req.Action != "switchover" || name == comp.Name+"-0" || completed[name] {
			t.Fatalf("unexpected request: %+v", req)
		}
		if req.Query {
			if active != name {
				return response(kbagentproto.ErrResultNotFound)
			}
			completed[name] = true
			active = ""
			return kbagentproto.ActionResponse{}, nil
		}
		if len(completed) != len(left) {
			t.Fatalf("next switchover before memberLeave: completed=%v left=%v", completed, left)
		}
		if active != "" {
			t.Fatalf("overlapping switchovers for %s and %s", active, name)
		}
		active = name
		return response(kbagentproto.ErrInProgress)
	})

	key := client.ObjectKeyFromObject(comp)
	for i := 0; i < 40; i++ {
		current := &appsv1.Component{}
		if err := cli.Get(ctx, key, current); err != nil {
			t.Fatal(err)
		}
		running := &workloads.InstanceSet{}
		if err := cli.Get(ctx, key, running); err != nil {
			t.Fatal(err)
		}
		if err := validation.ValidateAnnotationsSize(current.Annotations); err != nil {
			t.Fatal(err)
		}
		if cancel && len(left) > 0 {
			if synth.Replicas == 1 {
				// Replacing a Pod does not undo its departure from the group.
				for name := range left {
					pod := &corev1.Pod{}
					if err := cli.Get(ctx, client.ObjectKey{Namespace: comp.Namespace, Name: name}, pod); err != nil {
						t.Fatal(err)
					}
					if err := cli.Delete(ctx, pod); err != nil {
						t.Fatal(err)
					}
					pod.UID, pod.ResourceVersion = "replacement", ""
					if err := cli.Create(ctx, pod); err != nil {
						t.Fatal(err)
					}
					replacement = pod
				}
				synth.Replicas = int32(len(names))
			} else if !intctrlutil.IsPodReady(replacement) {
				// The first reconcile with the replacement must wait for readiness.
				replacement.Status.Conditions = []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}
				if err := cli.Status().Update(ctx, replacement); err != nil {
					t.Fatal(err)
				}
			}
			if *running.Spec.Replicas != synth.Replicas || len(left) != 1 {
				t.Fatalf("scale-in continued after cancellation: replicas=%d, left=%v", *running.Spec.Replicas, left)
			}
			if rejoined && len(current.Annotations) == 0 {
				return
			}
		}
		if *running.Spec.Replicas == 1 {
			if len(left) != len(names)-1 {
				t.Fatalf("premature scale-in: left=%v", left)
			}
			if len(current.Annotations) == 0 {
				return
			}
		}
		reconcileScaleIn(t, cli, synth, def, running)
	}
	t.Fatalf("scale-in did not converge: completed=%v, left=%v", completed, left)
}

func reconcileScaleIn(t *testing.T, cli client.Client, synth *component.SynthesizedComponent, def *appsv1.ComponentDefinition, running *workloads.InstanceSet) {
	t.Helper()
	ctx, key := context.Background(), client.ObjectKeyFromObject(running)
	b := newComponentPlanBuilder(intctrlutil.RequestCtx{Ctx: ctx, Req: ctrl.Request{NamespacedName: key}, Recorder: record.NewFakeRecorder(20)}, cli).(*componentPlanBuilder)
	if err := b.Init(); err != nil {
		t.Fatal(err)
	}
	b.transCtx.RunningWorkload = running
	b.transCtx.SynthesizeComponent = synth
	b.transCtx.CompDef = def
	plan, buildErr := b.AddTransformer(&componentWorkloadTransformer{Client: cli}).Build()
	if buildErr != nil && !intctrlutil.IsRequeueError(buildErr) {
		t.Fatal(buildErr)
	}
	if err := plan.Execute(); err != nil {
		t.Fatal(err)
	}
}

func TestScaleInWithChangingMembers(t *testing.T) {
	for _, tc := range []struct {
		name                                          string
		missing, transfer, external, delayed, pending bool
		clearOldRole                                  bool
		promoteOnQuery                                string
		retainedFrom                                  string
	}{
		{name: "promotion without memberLeave"},
		{name: "transfer between departing members", transfer: true},
		{name: "transfer with delayed role labels", transfer: true, delayed: true},
		{name: "transfer with delayed labels and pending query", transfer: true, delayed: true, pending: true},
		{name: "promotion after transfer to retained member", external: true},
		{name: "transfer observed while the next member is pending", external: true, delayed: true, promoteOnQuery: "-3"},
		{name: "promotion while transfer to retained member is pending", external: true, promoteOnQuery: "-2"},
		{name: "promotion with another poll before transfer completes", external: true, promoteOnQuery: "-2", pending: true},
		{name: "promotion with old role cleared during query", external: true, promoteOnQuery: "-2", pending: true, clearOldRole: true},
		{name: "promotion with old role cleared after query", external: true, clearOldRole: true},
		{name: "first member transfers to retained member", retainedFrom: "-1"},
		{name: "transfer to retained member", retainedFrom: "-3"},
		{name: "transfer to retained member while query pending", retainedFrom: "-3", delayed: true},
		{name: "blocking with missing member", missing: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			missing, retained := tc.missing, tc.retainedFrom != ""
			ctx := context.Background()
			comp, synth, scheme := componentConfigFixture(t)
			synth.Replicas = 3
			if retained || (tc.external && !tc.clearOldRole) {
				synth.Replicas = 4
			}
			synth.LifecycleActions.Switchover = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"switch"}}, NonBlocking: !missing}
			if missing {
				synth.LifecycleActions.MemberLeave = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"leave"}}}
			}
			def := &appsv1.ComponentDefinition{}
			its, err := component.BuildInstanceSet(synth, def)
			if err != nil {
				t.Fatal(err)
			}
			names, err := component.GetCurrentPodNamesByITS(its)
			if err != nil {
				t.Fatal(err)
			}
			if err := component.StatusReplicasStatus(its, names, false, false); err != nil {
				t.Fatal(err)
			}
			primary := comp.Name + "-0"
			switch {
			case tc.transfer:
				primary = comp.Name + "-1"
			case retained:
				primary = comp.Name + tc.retainedFrom
			case tc.external:
				primary = comp.Name + "-2"
			}
			// List order can change between starting a query and observing a promotion.
			cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(comp, its).WithObjects(comp, its).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						err := c.List(ctx, list, opts...)
						if pods, ok := list.(*corev1.PodList); ok && tc.promoteOnQuery != "" && primary == comp.Name+"-1" {
							slices.Reverse(pods.Items)
						}
						return err
					},
				}).Build()
			observed := primary
			for _, name := range names {
				if missing && name == comp.Name+"-2" {
					continue
				}
				pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: comp.Namespace, UID: types.UID(name), Labels: constant.GetCompLabels("db", "mysql")}}
				pod.Labels[constant.RoleLabelKey] = "secondary"
				if name == primary {
					pod.Labels[constant.RoleLabelKey] = "primary"
				}
				if err := cli.Create(ctx, pod); err != nil {
					t.Fatal(err)
				}
			}
			synth.Replicas = 1
			agent := kbacli.NewMockClient(gomock.NewController(t))
			kbacli.SetMockClient(agent, nil)
			t.Cleanup(kbacli.UnsetMockClient)
			delayQuery := retained && tc.delayed
			var first string
			var leaves, executes int
			completed := map[string]bool{}
			switched := map[string]bool{}
			agent.EXPECT().Action(gomock.Any(), gomock.Any()).AnyTimes().DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
				name := req.Parameters["KB_SWITCHOVER_CURRENT_NAME"]
				switch {
				case req.Action == "memberLeave":
					leaves++
				case req.Query:
					if delayQuery && (tc.transfer || req.Parameters["KB_SWITCHOVER_ROLE"] == "primary") {
						delayQuery = false
						return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
					}
					if tc.promoteOnQuery != "" && name == comp.Name+tc.promoteOnQuery && primary == comp.Name+"-0" && !switched[comp.Name+"-1"] {
						primary = comp.Name + "-1"
						delayQuery = tc.pending
						return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
					}
					completed[name] = true
				default:
					if executes == 0 {
						first = name
					}
					executes++
					if tc.transfer {
						delayQuery = tc.pending
					}
					if req.Parameters["KB_SWITCHOVER_ROLE"] == "primary" {
						if name != primary {
							t.Fatalf("unexpected primary %s, want %s", name, primary)
						}
						switched[name] = true
						if tc.external || retained {
							primary = comp.Name + "-0"
						}
						if tc.transfer {
							primary = comp.Name + "-1"
							if name == primary {
								primary = comp.Name + "-2"
							}
						}
					}
					if tc.external && tc.promoteOnQuery == "" && name == comp.Name+"-3" {
						// The former secondary takes over after leadership left the batch.
						primary = comp.Name + "-1"
					}
					if !missing {
						delete(completed, name)
						return kbagentproto.ActionResponse{Error: kbagentproto.Error2Type(kbagentproto.ErrInProgress)}, nil
					}
				}
				return kbagentproto.ActionResponse{}, nil
			})
			for range 12 {
				reconcileScaleIn(t, cli, synth, def, its)
				if err := cli.Get(ctx, client.ObjectKeyFromObject(comp), its); err != nil {
					t.Fatal(err)
				}
				if missing {
					if executes != 1 || leaves != 1 || *its.Spec.Replicas != 3 {
						t.Fatalf("executes=%d leaves=%d replicas=%d", executes, leaves, *its.Spec.Replicas)
					}
					return
				}
				if *its.Spec.Replicas == 1 {
					if retained && executes != len(names)-1 {
						t.Fatalf("expected one execute per departing member, got %d", executes)
					}
					if len(completed) != len(names)-1 {
						t.Fatalf("scaled in before all switchovers finished: %v", completed)
					}
					if len(switched) == 0 || (tc.external && !switched[comp.Name+"-1"]) {
						t.Fatal("removed a newly promoted member without switching it")
					}
					return
				}
				if tc.delayed && (tc.transfer || (tc.external && !completed[comp.Name+"-2"])) && observed != primary {
					observed = primary
					continue
				}
				if tc.clearOldRole && tc.promoteOnQuery == "" && completed[comp.Name+"-2"] && !switched[comp.Name+"-1"] {
					primary = comp.Name + "-1"
				}
				if !retained && !tc.external && !tc.transfer && executes == 2 {
					primary = first
				}
				for _, name := range names {
					pod := &corev1.Pod{}
					if err := cli.Get(ctx, client.ObjectKey{Namespace: comp.Namespace, Name: name}, pod); err != nil {
						t.Fatal(err)
					}
					pod.Labels[constant.RoleLabelKey] = "secondary"
					if name == primary {
						pod.Labels[constant.RoleLabelKey] = "primary"
					}
					// Exclusive-role cleanup precedes the old primary's next role probe.
					if tc.clearOldRole && name == comp.Name+"-2" && (delayQuery || primary == comp.Name+"-0") {
						delete(pod.Labels, constant.RoleLabelKey)
					}
					if err := cli.Update(ctx, pod); err != nil {
						t.Fatal(err)
					}
				}
			}
			t.Fatal("scale-in did not finish")
		})
	}
}

func TestScaleInWithBlockingReplacement(t *testing.T) {
	t.Run("same name", func(t *testing.T) { testScaleInWithBlockingReplacement(t, false) })
	t.Run("new role holder", func(t *testing.T) { testScaleInWithBlockingReplacement(t, true) })
}

func testScaleInWithBlockingReplacement(t *testing.T, failover bool) {
	ctx := context.Background()
	comp, synth, scheme := componentConfigFixture(t)
	synth.Replicas = 3
	synth.LifecycleActions.Switchover = &appsv1.Action{
		Exec:              &appsv1.ExecAction{Command: []string{"switch"}},
		TargetPodSelector: appsv1.RoleSelector, MatchingKey: "primary",
	}
	synth.LifecycleActions.MemberLeave = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"leave"}}}
	def := &appsv1.ComponentDefinition{}
	its, err := component.BuildInstanceSet(synth, def)
	if err != nil {
		t.Fatal(err)
	}
	source := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: comp.Name + "-2", Namespace: comp.Namespace, UID: "source", Labels: constant.GetCompLabels("db", "mysql")}}
	source.Labels[constant.RoleLabelKey] = "secondary"
	peer := source.DeepCopy()
	peer.Name, peer.UID = comp.Name+"-1", "peer"
	target := source.DeepCopy()
	target.Name, target.UID = comp.Name+"-0", "original"
	target.Labels[constant.RoleLabelKey] = "primary"
	if err := component.StatusReplicasStatus(its, []string{target.Name, peer.Name, source.Name}, false, false); err != nil {
		t.Fatal(err)
	}
	agentContainer := func(async bool) corev1.Container {
		env, err := kbagent.BuildEnv4Server([]kbagentproto.Action{{Name: "switchover", NonBlocking: async}}, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		return corev1.Container{Name: kbagent.ContainerName, Image: "agent", Env: env}
	}
	target.Spec.Containers = []corev1.Container{agentContainer(true)}
	peer.Spec.Containers = []corev1.Container{agentContainer(false)}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(comp, its).WithObjects(comp, its, source, target, peer).Build()
	synth.Replicas = 2
	agent := kbacli.NewMockClient(gomock.NewController(t))
	kbacli.SetMockClient(agent, nil)
	t.Cleanup(kbacli.UnsetMockClient)
	// The old agent may never have received Execute. Its blocking replacement
	// must execute the action before the source leaves.
	agent.EXPECT().Action(gomock.Any(), gomock.Any()).Return(kbagentproto.ActionResponse{}, context.DeadlineExceeded)
	reconcileScaleIn(t, cli, synth, def, its)
	if err := cli.Delete(ctx, target); err != nil {
		t.Fatal(err)
	}
	if failover {
		if err := cli.Get(ctx, client.ObjectKeyFromObject(peer), peer); err != nil {
			t.Fatal(err)
		}
		peer.Labels[constant.RoleLabelKey] = "primary"
		if err := cli.Update(ctx, peer); err != nil {
			t.Fatal(err)
		}
	} else {
		target.UID, target.ResourceVersion = "replacement", ""
		target.Spec.Containers[0] = agentContainer(false)
		if err := cli.Create(ctx, target); err != nil {
			t.Fatal(err)
		}
	}
	for _, action := range []string{"switchover", "memberLeave"} {
		agent.EXPECT().Action(gomock.Any(), gomock.Any()).DoAndReturn(func(_ context.Context, req kbagentproto.ActionRequest) (kbagentproto.ActionResponse, error) {
			if req.Query || req.Action != action {
				t.Fatalf("expected %s Execute, got %+v", action, req)
			}
			return kbagentproto.ActionResponse{}, nil
		})
	}
	for range 3 {
		reconcileScaleIn(t, cli, synth, def, its)
		if err := cli.Get(ctx, client.ObjectKeyFromObject(comp), its); err != nil {
			t.Fatal(err)
		}
		if *its.Spec.Replicas == synth.Replicas {
			return
		}
	}
	t.Fatal("scale-in did not finish")
}
