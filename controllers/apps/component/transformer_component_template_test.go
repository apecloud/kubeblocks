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
	"fmt"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

func TestInstanceTemplateConfigDeletionWaitsForReferences(t *testing.T) {
	for _, tc := range []struct {
		name string
		keep bool
		wait bool
	}{
		{name: "published config while stopped", keep: true, wait: true},
		{name: "active instance switching", keep: true, wait: true},
		{name: "active instance switched"},
		{name: "active instance switched with another update pending"},
		{name: "active absent instance switching", keep: true, wait: true},
		{name: "status from previous generation", keep: true, wait: true},
		{name: "flat name reassigned to default", keep: true, wait: true},
		{name: "unrelated default instance updating"},
		{name: "retiring instance present"},
		{name: "offline instance present"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			comp, synthesizedComp, scheme := componentConfigFixture(t)
			cm := newInstanceTemplateConfigMap(comp, "retired")
			cm.Finalizers = []string{constant.DBComponentFinalizerName}
			running, err := component.BuildInstanceSet(synthesizedComp, &appsv1.ComponentDefinition{})
			if err != nil {
				t.Fatal(err)
			}
			running.Generation = 2
			running.Status.ObservedGeneration = 2
			running.Status.Conditions = []metav1.Condition{{Type: string(workloads.InstanceReady), ObservedGeneration: 2}}
			status := workloads.InstanceStatus{
				PodName: running.Name + "-canary-0", TemplateName: ptr.To("canary"),
				DesiredState: workloads.InstanceDesiredStateActive, CurrentState: workloads.InstanceCurrentStatePresent,
				CurrentRevision: "old", UpdateRevision: "new",
			}
			switch tc.name {
			case "published config while stopped":
				synthesizedComp.Stop = ptr.To(true)
				running.Spec.Stop = ptr.To(true)
				running.Spec.Instances = []workloads.InstanceTemplate{{
					Name: "canary",
					Configs: []workloads.ConfigTemplate{{
						Name: "main", Volume: &workloads.ConfigVolumeBinding{ConfigMapName: cm.Name},
					}},
				}}
				running.Status.InstanceStatus = []workloads.InstanceStatus{{
					PodName: status.PodName, TemplateName: status.TemplateName,
					DesiredState: workloads.InstanceDesiredStateOffline, CurrentState: workloads.InstanceCurrentStateAbsent,
				}}
			case "active instance switching":
				running.Status.InstanceStatus = []workloads.InstanceStatus{status}
			case "active instance switched", "active instance switched with another update pending":
				status.CurrentRevision = status.UpdateRevision
				status.UpToDate = tc.name == "active instance switched"
				running.Status.InstanceStatus = []workloads.InstanceStatus{status}
			case "active absent instance switching":
				status.CurrentState, status.CurrentRevision = workloads.InstanceCurrentStateAbsent, ""
				running.Status.InstanceStatus = []workloads.InstanceStatus{status}
			case "status from previous generation":
				running.Status.Conditions[0].ObservedGeneration = 1
			case "flat name reassigned to default", "unrelated default instance updating":
				status.PodName, status.TemplateName = running.Name+"-0", ptr.To("")
				running.Status.InstanceStatus = []workloads.InstanceStatus{status}
				running.Spec.FlatInstanceOrdinal = tc.name == "flat name reassigned to default"
			case "retiring instance present":
				status.DesiredState = workloads.InstanceDesiredStateReleased
				running.Status.InstanceStatus = []workloads.InstanceStatus{status}
			case "offline instance present":
				status.DesiredState = workloads.InstanceDesiredStateOffline
				running.Status.InstanceStatus = []workloads.InstanceStatus{status}
			}
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm, running).Build()
			plan, err := buildWorkloadConfigPlan(t, cli, comp, synthesizedComp, running)
			if (tc.wait && !intctrlutil.IsDelayedRequeueError(err)) || (!tc.wait && err != nil) {
				t.Fatalf("expected delayed requeue=%t, got %v", tc.wait, err)
			}
			pending := &corev1.ConfigMap{}
			if err := cli.Get(context.Background(), client.ObjectKeyFromObject(cm), pending); err != nil || len(pending.Finalizers) != 1 {
				t.Fatalf("building the plan changed the ConfigMap or its finalizer: %v", err)
			}
			if err := plan.Execute(); err != nil {
				t.Fatal(err)
			}
			err = cli.Get(context.Background(), client.ObjectKeyFromObject(cm), &corev1.ConfigMap{})
			if tc.keep && err != nil {
				t.Fatalf("referenced ConfigMap deleted: %v", err)
			}
			if !tc.keep && !apierrors.IsNotFound(err) {
				t.Fatalf("unreferenced ConfigMap not deleted: %v", err)
			}
		})
	}
}

func TestInstanceTemplateConfigDeletionWaitDoesNotBlockPublication(t *testing.T) {
	comp, synthesizedComp, scheme := componentConfigFixture(t)
	cm := newInstanceTemplateConfigMap(comp, "retired")
	removedShared := newInstanceTemplateConfigMap(comp, "removed-shared")
	delete(removedShared.Labels, constant.KBAppInstanceTemplateLabelKey)
	running, err := component.BuildInstanceSet(synthesizedComp, &appsv1.ComponentDefinition{})
	if err != nil {
		t.Fatal(err)
	}
	synthesizedComp.PodSpec.Containers[0].Resources.Requests = corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("1")}
	running.Generation = 2
	running.Status.ObservedGeneration = 2
	running.Status.Conditions = []metav1.Condition{{Type: string(workloads.InstanceReady), ObservedGeneration: 1}}
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm, removedShared, running).Build()
	plan, err := buildWorkloadConfigPlan(t, cli, comp, synthesizedComp, running)
	if !intctrlutil.IsDelayedRequeueError(err) {
		t.Fatalf("expected retry: %v", err)
	}
	if err := plan.Execute(); err != nil {
		t.Fatal(err)
	}
	current := &workloads.InstanceSet{}
	if err := cli.Get(context.Background(), client.ObjectKeyFromObject(running), current); err != nil {
		t.Fatal(err)
	}
	if current.Spec.Template.Spec.Containers[0].Resources.Requests.Cpu().String() != "1" {
		t.Fatal("waiting to delete the ConfigMap blocked normal publication")
	}
	if err := cli.Get(context.Background(), client.ObjectKeyFromObject(cm), &corev1.ConfigMap{}); err != nil {
		t.Fatalf("ConfigMap deleted without complete reference observations: %v", err)
	}
	if err := cli.Get(context.Background(), client.ObjectKeyFromObject(removedShared), &corev1.ConfigMap{}); !apierrors.IsNotFound(err) {
		t.Fatalf("waiting for specialized ConfigMap references blocked shared ConfigMap deletion: %v", err)
	}
}

var _ = Describe("file templates transformer test", func() {
	const (
		compDefName = "test-compdef"
		clusterName = "test-cluster"
		compName    = "comp"
	)

	var (
		reader                  *appsutil.MockReader
		dag                     *graph.DAG
		transCtx                *componentTransformContext
		transformer             *componentFileTemplateTransformer
		logConfCM, serverConfCM *corev1.ConfigMap

		newDAG = func(graphCli model.GraphClient, comp *appsv1.Component) *graph.DAG {
			d := graph.NewDAG()
			graphCli.Root(d, comp, comp, model.ActionStatusPtr())
			return d
		}
	)

	BeforeEach(func() {
		transformer = &componentFileTemplateTransformer{}
		compDef := &appsv1.ComponentDefinition{
			ObjectMeta: metav1.ObjectMeta{
				Name: compDefName,
			},
			Spec: appsv1.ComponentDefinitionSpec{},
		}
		comp := &appsv1.Component{
			ObjectMeta: metav1.ObjectMeta{
				UID:       "current-component",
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
		its := &workloads.InstanceSet{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: testCtx.DefaultNamespace,
				Name:      fmt.Sprintf("%s-%s", clusterName, compName),
			},
		}

		logConfCM = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: testCtx.DefaultNamespace,
				Name:      "logConf",
			},
			Data: map[string]string{},
		}
		serverConfCM = &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: testCtx.DefaultNamespace,
				Name:      "serverConf",
			},
			Data: map[string]string{},
		}

		reader = &appsutil.MockReader{
			Objects: []client.Object{its, logConfCM, serverConfCM},
		}

		graphCli := model.NewGraphClient(reader)
		dag = newDAG(graphCli, comp)

		transCtx = &componentTransformContext{
			Context:       ctx,
			Client:        graphCli,
			EventRecorder: nil,
			Logger:        logger,
			CompDef:       compDef,
			Component:     comp,
			ComponentOrig: comp.DeepCopy(),
			SynthesizeComponent: &component.SynthesizedComponent{
				Namespace:    testCtx.DefaultNamespace,
				ClusterName:  clusterName,
				Name:         compName,
				FullCompName: fmt.Sprintf("%s-%s", clusterName, compName),
				Annotations: map[string]string{
					constant.KBAppMultiClusterPlacementKey: "member-1",
				},
				EnableInstanceAPI: ptr.To(true),
				PodSpec: &corev1.PodSpec{
					Containers: []corev1.Container{
						{
							Name: "app",
						},
					},
				},
				FileTemplates: []component.SynthesizedFileTemplate{
					{
						ComponentFileTemplate: appsv1.ComponentFileTemplate{
							Name:       "logConf",
							Template:   logConfCM.Name,
							Namespace:  logConfCM.Namespace,
							VolumeName: "logConf",
						},
					},
					{
						ComponentFileTemplate: appsv1.ComponentFileTemplate{
							Name:       "serverConf",
							Template:   serverConfCM.Name,
							Namespace:  serverConfCM.Namespace,
							VolumeName: "serverConf",
						},
					},
				},
			},
		}
	})

	checkConfigTemplateExtension := func(tplName string) bool {
		for _, config := range transCtx.SynthesizeComponent.FileTemplates {
			if config.Name == tplName && isExternalManaged(config) {
				return true
			}
		}
		return false
	}

	checkTemplateObjects := func(tpls []string) {
		graphCli := transCtx.Client.(model.GraphClient)
		objs := graphCli.FindAll(dag, &corev1.ConfigMap{})

		mobjs := make(map[string]client.Object)
		for i, obj := range objs {
			mobjs[obj.GetName()] = objs[i]
		}

		for _, tpl := range tpls {
			objName := fileTemplateObjectName(transCtx.SynthesizeComponent, tpl, "")
			if !checkConfigTemplateExtension(tpl) {
				Expect(mobjs).Should(HaveKey(objName))
			}
		}
	}

	checkTemplateObject := func(tplName string, f func(configMap *corev1.ConfigMap)) {
		graphCli := transCtx.Client.(model.GraphClient)
		objs := graphCli.FindAll(dag, &corev1.ConfigMap{})

		mobjs := make(map[string]client.Object)
		for i, obj := range objs {
			mobjs[obj.GetName()] = objs[i]
		}

		objName := fileTemplateObjectName(transCtx.SynthesizeComponent, tplName, "")
		Expect(mobjs).Should(HaveKey(objName))
		if f != nil {
			f(mobjs[objName].(*corev1.ConfigMap))
		}
	}

	newVolume := func(tplName string) corev1.Volume {
		return corev1.Volume{
			Name: tplName,
			VolumeSource: corev1.VolumeSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{
					LocalObjectReference: corev1.LocalObjectReference{
						Name: fileTemplateObjectName(transCtx.SynthesizeComponent, tplName, ""),
					},
					DefaultMode: ptr.To[int32](0444),
				},
			},
		}
	}

	checkVolumes := func(tpls []string) {
		podSpec := transCtx.SynthesizeComponent.PodSpec
		for _, tpl := range tpls {
			if !checkConfigTemplateExtension(tpl) {
				Expect(podSpec.Volumes).Should(ContainElement(newVolume(tpl)))
			}
		}
	}

	checkAssistantObject := func(kind, namespace, name string) {
		Expect(transCtx.SynthesizeComponent.InstanceAssistantObjects).Should(ContainElement(corev1.ObjectReference{
			Kind:      kind,
			Namespace: namespace,
			Name:      name,
		}))
	}

	// checkEnvWithAction := func(action string) {
	//	podSpec := transCtx.SynthesizeComponent.PodSpec
	//	for _, c := range podSpec.Containers {
	//		found := false
	//		for _, e := range c.Env {
	//			if strings.Contains(e.Value, action) {
	//				found = true
	//				break
	//			}
	//		}
	//		Expect(found).Should(BeTrue())
	//	}
	// }

	instanceTemplateConfigMaps := func() []*corev1.ConfigMap {
		var configs []*corev1.ConfigMap
		for _, obj := range transCtx.Client.(model.GraphClient).FindAll(dag, &corev1.ConfigMap{}) {
			cm := obj.(*corev1.ConfigMap)
			if cm.Labels[kubeBlockFileTemplateLabelKey] == "true" && cm.Labels[constant.KBAppInstanceTemplateLabelKey] != "" {
				configs = append(configs, cm)
			}
		}
		return configs
	}

	Context("provision", func() {
		It("uses the same resolved variable for the Component file and environment", func() {
			transCtx.CompDef.Spec.Vars = []appsv1.EnvVar{{Name: "TOKEN", Expression: ptr.To("{{ randAlphaNum 64 }}")}}
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			logConfCM.Data["server.conf"] = "{{ .TOKEN }}"

			Expect((&componentVarsTransformer{}).Transform(transCtx, dag)).To(Succeed())
			Expect(transformer.Transform(transCtx, dag)).To(Succeed())

			graphCli := transCtx.Client.(model.GraphClient)
			envMap := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{
				Namespace: transCtx.Component.Namespace,
				Name:      constant.GenerateClusterComponentEnvPattern(clusterName, compName),
			}}
			vertex := graphCli.FindMatchedVertex(dag, envMap)
			Expect(vertex).NotTo(BeNil())
			envValue := vertex.(*model.ObjectVertex).Obj.(*corev1.ConfigMap).Data["TOKEN"]
			Expect(envValue).To(HaveLen(64))
			checkTemplateObject("logConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Data["server.conf"]).To(Equal(envValue))
			})
		})

		It("reuses the Component render for an InstanceTemplate with no overrides", func() {
			transCtx.CompDef.Spec.Vars = []appsv1.EnvVar{{Name: "TOKEN", Expression: ptr.To("{{ randAlphaNum 64 }}")}}
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			logConfCM.Data["server.conf"] = "{{ .TOKEN }}/{{ randAlphaNum 64 }}"
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{
				{Name: "same"},
				{Name: "empty-resources", Resources: &corev1.ResourceRequirements{}},
			}

			Expect((&componentVarsTransformer{}).Transform(transCtx, dag)).To(Succeed())
			Expect(transformer.Transform(transCtx, dag)).To(Succeed())

			checkTemplateObject("logConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Data["server.conf"]).To(HaveLen(129))
			})
			Expect(instanceTemplateConfigMaps()).To(BeEmpty())
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["same"]).To(BeEmpty())
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["empty-resources"]).To(BeEmpty())
		})

		It("uses InstanceTemplate vars only for explicitly overridden configs", func() {
			required := ptr.To(appsv1.VarRequired)
			transCtx.CompDef.Spec.Vars = []appsv1.EnvVar{
				{Name: "MEMORY", ValueFrom: &appsv1.VarSource{ResourceVarRef: &appsv1.ResourceVarSelector{ResourceVars: appsv1.ResourceVars{Memory: required}}}},
				{Name: "VERSION", ValueFrom: &appsv1.VarSource{ComponentVarRef: &appsv1.ComponentVarSelector{ComponentVars: appsv1.ComponentVars{ServiceVersion: required}}}},
			}
			transCtx.SynthesizeComponent.SidecarVars = []appsv1.EnvVar{{Name: "SIDECAR", Value: "sidecar"}}
			transCtx.Component.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}
			transCtx.Component.Spec.ServiceVersion = "1.0"
			reader.Objects = append(reader.Objects, transCtx.Component)
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			transCtx.SynthesizeComponent.FileTemplates[1].Config = true
			overridden := appsv1.InstanceTemplate{
				Name: "large", ServiceVersion: "2.0",
				Resources: &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi")}},
				Configs:   []appsv1.ClusterComponentConfig{{Name: ptr.To("logConf")}},
			}
			inherited := overridden
			inherited.Name, inherited.Configs = "inherited", nil
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{overridden, inherited}

			logConfCM.Data["server.conf"] = "previous"
			shared, err := transformer.buildFileTemplateObject(transCtx, transCtx.SynthesizeComponent.FileTemplates[0], nil, "")
			Expect(err).NotTo(HaveOccurred())
			logConfCM.Data["server.conf"] = "{{.MEMORY}}/{{.VERSION}}/{{.SIDECAR}}"
			serverConfCM.Data["server.conf"] = "{{.MEMORY}}/{{.VERSION}}"
			transCtx.SynthesizeComponent.StaticLabels = map[string]string{constant.KBAppInstanceTemplateLabelKey: "inherited"}
			shared.Labels[constant.KBAppInstanceTemplateLabelKey] = "inherited"
			reader.Objects = append(reader.Objects, shared)

			Expect((&componentVarsTransformer{}).Transform(transCtx, dag)).To(Succeed())
			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			checkTemplateObject("logConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Data["server.conf"]).To(Equal("2147483648/1.0/sidecar"))
				Expect(obj.Labels).NotTo(HaveKey(constant.KBAppInstanceTemplateLabelKey))
				Expect(transCtx.Client.(model.GraphClient).IsAction(dag, obj, model.ActionUpdatePtr())).To(BeTrue())
			})
			Expect(instanceTemplateConfigMaps()).To(HaveLen(1))
			obj := instanceTemplateConfigMaps()[0]
			Expect(obj.Data["server.conf"]).To(Equal("8589934592/2.0/sidecar"))
			Expect(obj.Labels[constant.KBAppInstanceTemplateLabelKey]).To(Equal("large"))
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["large"]).To(HaveLen(1))
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["large"][0].Volume).To(Equal(&workloads.ConfigVolumeBinding{ConfigMapName: obj.Name}))
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["inherited"]).To(BeEmpty())
			checkTemplateObject("serverConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Data["server.conf"]).To(Equal("2147483648/1.0"))
			})
			Expect(transCtx.SynthesizeComponent.Configs[0].Volume).To(Equal(&workloads.ConfigVolumeBinding{VolumeName: "logConf"}))
			Expect(transCtx.SynthesizeComponent.PodSpec.Volumes).To(ContainElement(newVolume("logConf")))
			Expect(transCtx.SynthesizeComponent.TemplateVars["MEMORY"]).To(Equal("2147483648"))
		})

		It("exposes external scoped sources through the existing workload assistant references", func() {
			tpl := &transCtx.SynthesizeComponent.FileTemplates[0]
			tpl.Config = true
			tpl.RestartOnFileChange = ptr.To(true)
			transCtx.CompDef.Spec.Configs = []appsv1.ComponentFileTemplate{{Name: tpl.Name, RestartOnFileChange: ptr.To(true)}}
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{
				Name: "hot", Resources: &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi")}},
				Configs: []appsv1.ClusterComponentConfig{{
					Name: ptr.To(tpl.Name), ExternalManaged: ptr.To(true), Restart: ptr.To(false), ConfigHash: ptr.To("external-hash"),
					ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: "external-source"}}},
				}},
			}}
			transCtx.CompDef.Spec.Vars = []appsv1.EnvVar{{Name: "UNUSED", Expression: ptr.To("{{ .missing }}")}}
			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			Expect(instanceTemplateConfigMaps()).To(BeEmpty())
			config := transCtx.SynthesizeComponent.InstanceConfigs["hot"][0]
			Expect(config.ConfigHash).To(Equal(ptr.To("external-hash")))
			Expect(config.Volume.ConfigMapName).To(Equal("external-source"))
			Expect(config.Restart).To(Equal(ptr.To(true)))
			checkAssistantObject("ConfigMap", transCtx.Component.Namespace, "external-source")
		})

		It("exposes rendered ConfigMaps through the existing workload assistant references", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			transCtx.SynthesizeComponent.FileTemplates[0].Variables = map[string]string{"PORT": "1000"}
			logConfCM.Data["server.conf"] = "port={{.PORT}}"
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{
				Name: "canary",
				Configs: []appsv1.ClusterComponentConfig{{
					Name: ptr.To("logConf"), Variables: map[string]string{"PORT": "2000"},
				}},
			}}

			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			baseName := fileTemplateObjectName(transCtx.SynthesizeComponent, "logConf", "")
			Expect(instanceTemplateConfigMaps()).To(HaveLen(1))
			specialized := instanceTemplateConfigMaps()[0]
			Expect(specialized.Name).To(Equal(transCtx.SynthesizeComponent.FullCompName + "-canary-logConf"))
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["canary"][0].Volume.ConfigMapName).To(Equal(specialized.Name))
			checkAssistantObject("ConfigMap", transCtx.Component.Namespace, baseName)
			checkAssistantObject("ConfigMap", transCtx.Component.Namespace, specialized.Name)
		})

		It("uses explicit file variables over the InstanceTemplate vars", func() {
			transCtx.CompDef.Spec.Vars = []appsv1.EnvVar{{
				Name: "MEMORY", ValueFrom: &appsv1.VarSource{ResourceVarRef: &appsv1.ResourceVarSelector{
					ResourceVars: appsv1.ResourceVars{Memory: ptr.To(appsv1.VarRequired)},
				}},
			}}
			transCtx.Component.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("2Gi")}
			reader.Objects = append(reader.Objects, transCtx.Component)
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			logConfCM.Data["server.conf"] = "{{ .MEMORY }}"
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{
				Name:      "large",
				Resources: &corev1.ResourceRequirements{Requests: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("8Gi")}},
				Configs: []appsv1.ClusterComponentConfig{{
					Name: ptr.To("logConf"), Variables: map[string]string{"MEMORY": "2147483648"},
				}},
			}}

			Expect((&componentVarsTransformer{}).Transform(transCtx, dag)).To(Succeed())
			Expect(transformer.Transform(transCtx, dag)).To(Succeed())

			Expect(instanceTemplateConfigMaps()).To(HaveLen(1))
			obj := instanceTemplateConfigMaps()[0]
			Expect(obj.Data["server.conf"]).To(Equal("2147483648"))
			config := transCtx.SynthesizeComponent.InstanceConfigs["large"][0]
			Expect(config.Parameters).To(HaveKeyWithValue("MEMORY", "2147483648"))
			Expect(config.Volume.ConfigMapName).To(Equal(obj.Name))
		})

		It("inherits variables and accepts a named template source override", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			transCtx.SynthesizeComponent.FileTemplates[0].Variables = map[string]string{"PORT": "1000", "MODE": "normal"}
			logConfCM.Data["server.conf"] = "{{.PORT}}/{{.MODE}}"
			alternate := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: transCtx.Component.Namespace, Name: "alternate"}, Data: map[string]string{"server.conf": "alternate/{{.PORT}}/{{.MODE}}"}}
			reader.Objects = append(reader.Objects, alternate)
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{Name: "large", Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("logConf"), ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: alternate.Name}}}, Variables: map[string]string{"PORT": "2000"}}}}}

			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			Expect(instanceTemplateConfigMaps()).To(HaveLen(1))
			specialized := instanceTemplateConfigMaps()[0]
			Expect(specialized.Data["server.conf"]).To(Equal("alternate/2000/normal"))
			Expect(specialized.Name).To(Equal(transCtx.SynthesizeComponent.FullCompName + "-large-logConf"))
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["large"][0].Parameters).To(HaveKeyWithValue("MODE", "normal"))
			checkAssistantObject("ConfigMap", specialized.Namespace, specialized.Name)
			Expect(transCtx.SynthesizeComponent.InstanceAssistantObjects).NotTo(ContainElement(corev1.ObjectReference{
				Kind: "ConfigMap", Namespace: alternate.Namespace, Name: alternate.Name,
			}))
		})

		It("retains the declared override and action parameters for identical rendered content", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			transCtx.SynthesizeComponent.FileTemplates[0].Variables = map[string]string{"PORT": "1000"}
			logConfCM.Data["server.conf"] = "constant"
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{
				{Name: "same"},
				{Name: "different", Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("logConf"), Variables: map[string]string{"PORT": "2000"}}}},
				{Name: "disabled", Replicas: ptr.To(int32(0)), Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("logConf"), Variables: map[string]string{"PORT": "3000"}}}},
			}

			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			Expect(instanceTemplateConfigMaps()).To(HaveLen(1))
			obj := instanceTemplateConfigMaps()[0]
			Expect(obj.Data["server.conf"]).To(Equal("constant"))
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["same"]).To(BeEmpty())
			Expect(transCtx.SynthesizeComponent.InstanceConfigs["disabled"]).To(BeEmpty())
			config := transCtx.SynthesizeComponent.InstanceConfigs["different"][0]
			Expect(config.Parameters).To(HaveKeyWithValue("PORT", "2000"))
			Expect(config.Volume.ConfigMapName).To(Equal(obj.Name))
		})

		It("validates every rendered template before scheduling ConfigMap changes", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			logConfCM.Data["server.conf"] = "valid"
			invalid := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: transCtx.Component.Namespace, Name: "invalid"}, Data: map[string]string{"server.conf": "{{.MISSING}}"}}
			reader.Objects = append(reader.Objects, invalid)
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{
				{Name: "first", Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("logConf")}}},
				{Name: "second", Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("logConf"), ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: invalid.Name}}}}}},
			}

			Expect(transformer.Transform(transCtx, dag)).NotTo(Succeed())
			Expect(transCtx.Client.(model.GraphClient).FindAll(dag, &corev1.ConfigMap{})).To(BeEmpty())
		})

		It("rejects an undefined config for an inactive InstanceTemplate", func() {
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{
				Name: "inactive", Replicas: ptr.To(int32(0)),
				Configs: []appsv1.ClusterComponentConfig{{Name: ptr.To("unknown")}},
			}}
			Expect(transformer.Transform(transCtx, dag)).To(MatchError(ContainSubstring("instance template inactive: config template unknown is not defined")))
			Expect(transCtx.Client.(model.GraphClient).FindAll(dag, &corev1.ConfigMap{})).To(BeEmpty())
		})

		It("rejects duplicate desired ConfigMap names", func() {
			synthesizedComp := transCtx.SynthesizeComponent
			synthesizedComp.FileTemplates[0].Config = true
			synthesizedComp.FileTemplates[0].Name = "log-conf"
			synthesizedComp.FileTemplates[0].VolumeName = "log-conf"
			synthesizedComp.FileTemplates[0].Variables = map[string]string{"LEVEL": "info"}
			logConfCM.Data["log.conf"] = "{{.LEVEL}}"
			synthesizedComp.Instances = []appsv1.InstanceTemplate{{
				Name: "canary",
				Configs: []appsv1.ClusterComponentConfig{{
					Name: ptr.To("log-conf"), Variables: map[string]string{"LEVEL": "debug"},
				}},
			}}

			synthesizedComp.FileTemplates[1].Name = "canary-log-conf"
			synthesizedComp.FileTemplates[1].VolumeName = "server-conf"
			serverConfCM.Data["server.conf"] = "shared-server"

			Expect(transformer.Transform(transCtx, dag)).To(MatchError(ContainSubstring(fmt.Sprintf("ConfigMap name %q", synthesizedComp.FullCompName+"-canary-log-conf"))))
			Expect(transCtx.Client.(model.GraphClient).FindAll(dag, &corev1.ConfigMap{})).To(BeEmpty())
		})

		It("passes file changes when updating a specialized config", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			transCtx.SynthesizeComponent.FileTemplates[0].Reconfigure = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"reload"}}}
			transCtx.SynthesizeComponent.FileTemplates[0].Variables = map[string]string{"PORT": "1000"}
			transCtx.SynthesizeComponent.TemplateVars = map[string]string{"MODE": "standard"}
			transCtx.SynthesizeComponent.PodSpec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "logConf", MountPath: "/etc/server"}}
			logConfCM.Data["server.conf"] = "port={{.PORT}}\nmode={{.MODE}}"
			logConfCM.Data["old.conf"] = "old"
			transCtx.SynthesizeComponent.Instances = []appsv1.InstanceTemplate{{
				Name: "large",
				Configs: []appsv1.ClusterComponentConfig{{
					Name: ptr.To("logConf"), Variables: map[string]string{"PORT": "2000"},
				}},
			}}
			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			Expect(instanceTemplateConfigMaps()).To(HaveLen(1))
			running := instanceTemplateConfigMaps()[0].DeepCopy()
			reader.Objects = append(reader.Objects, running)
			dag = newDAG(transCtx.Client.(model.GraphClient), transCtx.Component)
			transCtx.SynthesizeComponent.Configs = nil
			transCtx.SynthesizeComponent.Instances[0].Configs[0].Variables["PORT"] = "3000"
			delete(logConfCM.Data, "old.conf")
			logConfCM.Data["new.conf"] = "new"

			Expect(transformer.Transform(transCtx, dag)).To(Succeed())
			config := transCtx.SynthesizeComponent.InstanceConfigs["large"][0]
			Expect(instanceTemplateConfigMaps()).To(ConsistOf(HaveField("Data", HaveKeyWithValue("server.conf", "port=3000\nmode=standard"))))
			Expect(config.Volume.ConfigMapName).To(Equal(running.Name))
			Expect(config.Parameters).To(HaveKeyWithValue("PORT", "3000"))
			Expect(config.Parameters).NotTo(HaveKey("MODE"))
			Expect(config.Parameters).To(HaveKeyWithValue("KB_CONFIG_FILES_CREATED", "new.conf"))
			Expect(config.Parameters).To(HaveKeyWithValue("KB_CONFIG_FILES_REMOVED", "old.conf"))
			Expect(config.Parameters).To(HaveKeyWithValue("KB_CONFIG_FILES_UPDATED", HavePrefix("/etc/server/server.conf:")))
		})

		It("ok", func() {
			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			checkVolumes([]string{"logConf", "serverConf"})
			checkTemplateObjects([]string{"logConf", "serverConf"})
		})

		It("variables - w/o", func() {
			logConfCM.Data["level"] = "{{- if (index $ \"LOG_LEVEL\") }}\n\t{{- .LOG_LEVEL }}\n{{- else }}\n\t{{- \"info\" }}\n{{- end }}"

			Expect(transformer.Transform(transCtx, dag)).Should(BeNil())

			checkVolumes([]string{"logConf", "serverConf"})
			checkTemplateObjects([]string{"logConf", "serverConf"})
			checkTemplateObject("logConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Data).Should(HaveKeyWithValue("level", "info"))
			})

		})

		It("variables - w/", func() {
			logConfCM.Data["level"] = "{{- if (index $ \"LOG_LEVEL\") }}\n\t{{- .LOG_LEVEL }}\n{{- else }}\n\t{{- \"info\" }}\n{{- end }}"
			transCtx.SynthesizeComponent.FileTemplates[0].Variables = map[string]string{
				"LOG_LEVEL": "debug",
			}

			Expect(transformer.Transform(transCtx, dag)).Should(BeNil())

			checkVolumes([]string{"logConf", "serverConf"})
			checkTemplateObjects([]string{"logConf", "serverConf"})
			checkTemplateObject("logConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Data).Should(HaveKeyWithValue("level", "debug"))
			})
		})

		It("keeps empty template file content empty", func() {
			logConfCM.Data["member_leave.sh"] = "member_leave"
			logConfCM.Data["role_probe.sh"] = "role_probe"
			logConfCM.Data["switchover.sh"] = ""

			Expect(transformer.Transform(transCtx, dag)).Should(BeNil())

			checkTemplateObject("logConf", func(obj *corev1.ConfigMap) {
				Expect(obj.Labels).Should(HaveKeyWithValue(kubeBlockFileTemplateLabelKey, "true"))
				Expect(obj.Data).Should(HaveKeyWithValue("member_leave.sh", "member_leave"))
				Expect(obj.Data).Should(HaveKeyWithValue("role_probe.sh", "role_probe"))
				Expect(obj.Data).Should(HaveKeyWithValue("switchover.sh", ""))
			})
		})

		It("udf reconfigure", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureRequired = ptr.To(true)
			transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureAction = &appsv1.Action{
				Exec: &appsv1.ExecAction{
					Command: []string{"echo", "reconfigure"},
				},
			}

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			checkVolumes([]string{"logConf", "serverConf"})
			checkTemplateObjects([]string{"logConf", "serverConf"})
			// checkEnvWithAction(component.UDFReconfigureActionName(transCtx.SynthesizeComponent.FileTemplates[0]))
		})

		It("reconfigure args", func() {
			transCtx.SynthesizeComponent.FileTemplates[0].Config = true
			transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureRequired = ptr.To(true)
			transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureAction = &appsv1.Action{
				HTTP: &appsv1.HTTPAction{
					Port: "8080",
					Path: "/reload",
				},
			}
			transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureArgs = [][]string{{"maxmemory", "1gb"}, {"timeout", "30"}}

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			Expect(transCtx.SynthesizeComponent.Configs).Should(HaveLen(1))
			Expect(transCtx.SynthesizeComponent.Configs[0].Name).Should(Equal("logConf"))
			Expect(transCtx.SynthesizeComponent.Configs[0].ReconfigureActionName).Should(Equal(component.UserReconfigureActionName(transCtx.SynthesizeComponent.FileTemplates[0])))
			Expect(transCtx.SynthesizeComponent.Configs[0].Reconfigure).Should(Equal(transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureAction))
			Expect(transCtx.SynthesizeComponent.Configs[0].ReconfigureArgs).Should(Equal(transCtx.SynthesizeComponent.FileTemplates[0].ReconfigureArgs))
		})

		It("external managed", func() {
			serverConfCM.Name = "external-server-conf"
			transCtx.SynthesizeComponent.FileTemplates[1].Template = serverConfCM.Name
			transCtx.SynthesizeComponent.FileTemplates[1].ReconfigureRequired = ptr.To(true)
			transCtx.SynthesizeComponent.FileTemplates[1].ReconfigureAction = &appsv1.Action{
				Exec: &appsv1.ExecAction{
					Command: []string{"echo", "reconfigure"},
				},
			}
			transCtx.SynthesizeComponent.FileTemplates[1].ExternalManaged = ptr.To(true)

			err := transformer.Transform(transCtx, dag)
			Expect(err).Should(BeNil())

			checkVolumes([]string{"logConf", "serverConf"})
			checkTemplateObjects([]string{"logConf", "serverConf"})
			Expect(transCtx.SynthesizeComponent.PodSpec.Volumes).To(ContainElement(And(
				HaveField("Name", "serverConf"),
				HaveField("ConfigMap", HaveValue(HaveField("Name", serverConfCM.Name))),
			)))
			checkAssistantObject("ConfigMap", serverConfCM.Namespace, serverConfCM.Name)
			// checkEnvWithAction(component.UDFReconfigureActionName(transCtx.SynthesizeComponent.FileTemplates[1]))
		})

		It("external managed - w/o template", func() {
			transCtx.SynthesizeComponent.FileTemplates[1].Template = ""
			transCtx.SynthesizeComponent.FileTemplates[1].Namespace = ""
			transCtx.SynthesizeComponent.FileTemplates[1].Reconfigure = nil
			transCtx.SynthesizeComponent.FileTemplates[1].ExternalManaged = ptr.To(true)

			err := transformer.Transform(transCtx, dag)
			Expect(err).ShouldNot(BeNil())
			Expect(err.Error()).Should(ContainSubstring("config/script template has no template specified"))
		})
	})
})
