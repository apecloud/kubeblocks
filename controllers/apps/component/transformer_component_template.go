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
	"crypto/sha256"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"text/template"
	"time"

	"github.com/Masterminds/sprig/v3"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

const (
	kubeBlockFileTemplateLabelKey = "apps.kubeblocks.io/file-template"
)

type componentFileTemplateTransformer struct{}

var _ graph.Transformer = &componentFileTemplateTransformer{}

func (t *componentFileTemplateTransformer) Transform(ctx graph.TransformContext, dag *graph.DAG) error {
	transCtx, _ := ctx.(*componentTransformContext)
	if isCompDeleting(transCtx.ComponentOrig) {
		return nil
	}

	configMapsForCollection, err := t.reconcileFileTemplates(transCtx, dag)
	if err != nil {
		return err
	}
	return t.collectRetiredConfigMaps(transCtx, dag, configMapsForCollection)
}

func (t *componentFileTemplateTransformer) reconcileFileTemplates(transCtx *componentTransformContext, dag *graph.DAG) ([]*corev1.ConfigMap, error) {
	sharedRunning, sharedDesired, specializedObserved, err := t.prepareSharedFileTemplates(transCtx)
	if err != nil {
		return nil, err
	}
	specializedRunning, specializedDesired, err := t.prepareInstanceFileTemplateObjects(transCtx, dag, sharedRunning, sharedDesired)
	if err != nil {
		return nil, err
	}

	// Finish rendering before adding ConfigMap writes because the controller can execute partial plans on build errors.
	t.publishSharedFileTemplates(transCtx, dag, sharedRunning, sharedDesired)
	t.publishSpecializedConfigMaps(transCtx, dag, specializedRunning, specializedDesired)
	return specializedObserved, nil
}

func instanceFileTemplateVars(transCtx *componentTransformContext,
	dag *graph.DAG, instance *kbappsv1.InstanceTemplate) (map[string]string, error) {
	synth := transCtx.SynthesizeComponent
	resources := instance.Resources
	hasResourceOverrides := resources != nil && (len(resources.Requests) > 0 || len(resources.Limits) > 0)
	inheritsVersion := instance.ServiceVersion == "" || instance.ServiceVersion == synth.ServiceVersion
	if !hasResourceOverrides && len(instance.VolumeClaimTemplates) == 0 && inheritsVersion {
		return synth.TemplateVars, nil
	}

	graphCli, _ := transCtx.Client.(model.GraphClient)
	reader := &varsReader{transCtx.Client, graphCli, dag}
	vars := slices.Clone(transCtx.CompDef.Spec.Vars)
	vars = append(vars, synth.SidecarVars...)
	resolved, err := component.ResolveInstanceTemplateVars(transCtx.Context, reader, synth, vars, instance)
	if err != nil {
		return nil, err
	}
	templateVars := make(map[string]string, len(synth.TemplateVars)+len(resolved))
	maps.Copy(templateVars, synth.TemplateVars)
	maps.Copy(templateVars, resolved)
	return templateVars, nil
}

func (t *componentFileTemplateTransformer) prepareInstanceFileTemplateObjects(transCtx *componentTransformContext,
	dag *graph.DAG, baseRunning, baseDesired map[string]*corev1.ConfigMap) (map[string]*corev1.ConfigMap, map[string]*corev1.ConfigMap, error) {
	running, desired := make(map[string]*corev1.ConfigMap), make(map[string]*corev1.ConfigMap)
	synth := transCtx.SynthesizeComponent
	baseTemplates := make(map[string]component.SynthesizedFileTemplate)
	for _, tpl := range synth.FileTemplates {
		if tpl.Config {
			baseTemplates[tpl.Name] = tpl
		}
	}
	synth.InstanceConfigs = make(map[string][]workloads.ConfigTemplate)
	for i := range synth.Instances {
		instance := &synth.Instances[i]
		templates, err := component.InstanceFileTemplates(synth, instance)
		if err != nil {
			return nil, nil, err
		}
		if ptr.Deref(instance.Replicas, int32(1)) == 0 || len(templates) == 0 {
			continue
		}
		templateVars, err := instanceFileTemplateVars(transCtx, dag, instance)
		if err != nil {
			return nil, nil, err
		}
		for _, tpl := range templates {
			baseName := fileTemplateObjectName(synth, tpl.Name)
			base := baseDesired[baseName]
			baseTpl := baseTemplates[tpl.Name]
			variables := fileTemplateVariables(templateVars, tpl.Variables)
			var data map[string]string
			if base == nil || fileTemplateSource(tpl) != fileTemplateSource(baseTpl) ||
				!maps.Equal(variables, fileTemplateVariables(synth.TemplateVars, baseTpl.Variables)) {
				data, err = t.buildFileTemplateData(transCtx, tpl, variables)
				if err != nil {
					return nil, nil, fmt.Errorf("render instance template %s config %s: %w", instance.Name, tpl.Name, err)
				}
			} else {
				data = base.Data
			}
			sameData := base != nil && reflect.DeepEqual(base.Data, data)
			current, configObj := baseRunning[baseName], base
			if !sameData {
				current, configObj, err = t.prepareSpecializedConfigMap(transCtx, instance.Name, tpl, data)
				if err != nil {
					return nil, nil, err
				}
				desired[configObj.Name] = configObj
				if current != nil {
					running[configObj.Name] = current
				}
			}
			config := t.buildConfigTemplate(transCtx, tpl, current, configObj)
			if sameData {
				baseConfig, found := slices.BinarySearchFunc(synth.Configs, config.Name, func(config workloads.ConfigTemplate, name string) int {
					return strings.Compare(config.Name, name)
				})
				if found && reflect.DeepEqual(config, synth.Configs[baseConfig]) {
					continue
				}
				config.Volume = nil
			} else {
				if config.Volume == nil {
					return nil, nil, fmt.Errorf("instance template %s config %s has no ConfigMap volume %s", instance.Name, tpl.Name, tpl.VolumeName)
				}
				config.Volume = &workloads.ConfigVolumeBinding{ConfigMapName: configObj.Name}
			}
			synth.InstanceConfigs[instance.Name] = append(synth.InstanceConfigs[instance.Name], config)
		}
		slices.SortFunc(synth.InstanceConfigs[instance.Name], func(a, b workloads.ConfigTemplate) int {
			return strings.Compare(a.Name, b.Name)
		})
	}
	return running, desired, nil
}

func (t *componentFileTemplateTransformer) prepareSpecializedConfigMap(transCtx *componentTransformContext,
	instanceTemplateName string, tpl component.SynthesizedFileTemplate, data map[string]string) (*corev1.ConfigMap, *corev1.ConfigMap, error) {
	configHash := tpl.ConfigHash
	if configHash != nil {
		hash, err := intctrlutil.ComputeHash(struct {
			Version string
			Data    map[string]string
		}{*configHash, data})
		if err != nil {
			return nil, nil, err
		}
		configHash = &hash
	}
	name := instanceFileTemplateObjectName(transCtx.SynthesizeComponent, instanceTemplateName, tpl.Name)
	desired, err := t.buildFileTemplateObject(transCtx, name, data, configHash)
	if err != nil {
		return nil, nil, err
	}
	desired.Labels[constant.KBAppInstanceTemplateLabelKey] = instanceTemplateName
	current := &corev1.ConfigMap{}
	if err := transCtx.Client.Get(transCtx.Context, client.ObjectKeyFromObject(desired), current); err != nil {
		if !apierrors.IsNotFound(err) {
			return nil, nil, err
		}
		current = nil
	} else if !metav1.IsControlledBy(current, transCtx.Component) {
		return nil, nil, fmt.Errorf("the ConfigMap name for instance template %s config %s conflicts", instanceTemplateName, tpl.Name)
	}
	if current != nil {
		desired.ResourceVersion = current.ResourceVersion
	}
	return current, desired, nil
}

func instanceFileTemplateObjectName(synth *component.SynthesizedComponent, instance, config string) string {
	// Length prefixes distinguish names containing separators without relying on truncation.
	hash := sha256.Sum256([]byte(fmt.Sprintf("%d:%s%d:%s%d:%s", len(synth.FullCompName), synth.FullCompName,
		len(instance), instance, len(config), config)))
	prefix := strings.TrimRight(synth.FullCompName[:min(len(synth.FullCompName), 220)], ".-")
	return fmt.Sprintf("%s-itcfg-%x", prefix, hash[:10])
}

func (t *componentFileTemplateTransformer) collectRetiredConfigMaps(transCtx *componentTransformContext,
	dag *graph.DAG, observed []*corev1.ConfigMap) error {
	if len(observed) == 0 {
		return nil
	}

	synth := transCtx.SynthesizeComponent
	retained := sets.New[string]()
	retainPodConfigMaps(retained, synth.PodSpec)
	for _, configs := range synth.InstanceConfigs {
		retainConfigMapBindings(retained, configs)
	}
	candidates := make([]*corev1.ConfigMap, 0, len(observed))
	for _, cm := range observed {
		if !retained.Has(cm.Name) && metav1.IsControlledBy(cm, transCtx.Component) {
			candidates = append(candidates, cm)
		}
	}
	if len(candidates) == 0 {
		return nil
	}

	running := transCtx.RunningWorkload
	if running != nil && running.Status.ObservedGeneration != running.Generation {
		return specializedConfigMapCleanupWait("waiting for workload to observe the published configs")
	}
	retainInstanceSetConfigMaps(retained, running)
	namespace := client.InNamespace(transCtx.Component.Namespace)
	labels := client.MatchingLabels(constant.GetCompLabels(synth.ClusterName, synth.Name))
	instances := &workloads.InstanceList{}
	if err := transCtx.Client.List(transCtx.Context, instances, namespace, labels); err != nil {
		return configMapCollectionWait(err)
	}
	for _, instance := range instances.Items {
		retainPodConfigMaps(retained, &instance.Spec.Template.Spec)
		for _, assistant := range instance.Spec.InstanceAssistantObjects {
			if cm := assistant.ConfigMap; cm != nil && cm.Namespace == transCtx.Component.Namespace {
				retained.Insert(cm.Name)
			}
		}
	}
	pods := &corev1.PodList{}
	if err := transCtx.Client.List(transCtx.Context, pods, namespace, labels); err != nil {
		return configMapCollectionWait(err)
	}
	for _, pod := range pods.Items {
		retainPodConfigMaps(retained, &pod.Spec)
	}

	graphCli, _ := transCtx.Client.(model.GraphClient)
	for _, cm := range candidates {
		if !retained.Has(cm.Name) {
			graphCli.Delete(dag, cm)
		}
	}
	return specializedConfigMapCleanupWait("waiting for retired specialized ConfigMaps to be collected")
}

func specializedConfigMapCleanupWait(reason string) error {
	return intctrlutil.NewDelayedRequeueError(time.Second, reason)
}

func configMapCollectionWait(err error) error {
	return specializedConfigMapCleanupWait("waiting for complete ConfigMap reference observations: " + err.Error())
}

func retainInstanceSetConfigMaps(retained sets.Set[string], its *workloads.InstanceSet) {
	if its == nil {
		return
	}
	retainPodConfigMaps(retained, &its.Spec.Template.Spec)
	retainInstanceTemplateConfigMaps(retained, its.Spec.Instances)
}

func retainInstanceTemplateConfigMaps(retained sets.Set[string], instances []workloads.InstanceTemplate) {
	for _, instance := range instances {
		retainConfigMapBindings(retained, instance.Configs)
	}
}

func retainConfigMapBindings(retained sets.Set[string], configs []workloads.ConfigTemplate) {
	for _, config := range configs {
		if config.Volume != nil {
			retained.Insert(config.Volume.ConfigMapName)
		}
	}
}

func retainPodConfigMaps(retained sets.Set[string], spec *corev1.PodSpec) {
	for _, volume := range spec.Volumes {
		if volume.ConfigMap != nil {
			retained.Insert(volume.ConfigMap.Name)
		}
		if volume.Projected != nil {
			for _, source := range volume.Projected.Sources {
				if source.ConfigMap != nil {
					retained.Insert(source.ConfigMap.Name)
				}
			}
		}
	}
}

func (t *componentFileTemplateTransformer) instanceAssistantObject(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, protoObjs map[string]*corev1.ConfigMap) client.Object {
	if isExternalManaged(tpl) {
		if len(tpl.Template) == 0 {
			return nil
		}
		namespace := tpl.Namespace
		if len(namespace) == 0 {
			namespace = transCtx.SynthesizeComponent.Namespace
		}
		return &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      tpl.Template,
			},
		}
	}
	return protoObjs[fileTemplateObjectName(transCtx.SynthesizeComponent, tpl.Name)]
}

func (t *componentFileTemplateTransformer) precheck(transCtx *componentTransformContext) error {
	for _, tpl := range transCtx.SynthesizeComponent.FileTemplates {
		if len(tpl.Template) == 0 {
			return fmt.Errorf("config/script template has no template specified: %s", tpl.Name)
		}
	}
	return nil
}

func (t *componentFileTemplateTransformer) publishSharedFileTemplates(transCtx *componentTransformContext,
	dag *graph.DAG, running, desired map[string]*corev1.ConfigMap) {
	graphCli, _ := transCtx.Client.(model.GraphClient)
	toCreate, toDelete, toUpdate := mapDiff(running, desired)
	for name := range toCreate {
		graphCli.Create(dag, desired[name])
	}
	for name := range toDelete {
		graphCli.Delete(dag, running[name])
	}
	for name := range toUpdate {
		updateFileTemplateObject(graphCli, dag, running[name], desired[name])
	}
	synth := transCtx.SynthesizeComponent
	for _, tpl := range synth.FileTemplates {
		if obj := t.instanceAssistantObject(transCtx, tpl, desired); obj != nil {
			component.AddInstanceAssistantObject(synth, obj)
		}
	}
}

func (t *componentFileTemplateTransformer) publishSpecializedConfigMaps(transCtx *componentTransformContext,
	dag *graph.DAG, running, desired map[string]*corev1.ConfigMap) {
	graphCli, _ := transCtx.Client.(model.GraphClient)
	for name, cm := range desired {
		if current := running[name]; current != nil {
			updateFileTemplateObject(graphCli, dag, current, cm)
		} else {
			graphCli.Create(dag, cm)
		}
		component.AddInstanceAssistantObject(transCtx.SynthesizeComponent, cm)
	}
}

func updateFileTemplateObject(graphCli model.GraphClient, dag *graph.DAG, current, desired *corev1.ConfigMap) {
	if !reflect.DeepEqual(current.Data, desired.Data) ||
		!reflect.DeepEqual(current.Labels, desired.Labels) ||
		!reflect.DeepEqual(current.Annotations, desired.Annotations) {
		graphCli.Update(dag, current, desired)
	}
}

func (t *componentFileTemplateTransformer) buildPodVolumes(transCtx *componentTransformContext) {
	var (
		synthesizedComp = transCtx.SynthesizeComponent
	)
	if synthesizedComp.PodSpec.Volumes == nil {
		synthesizedComp.PodSpec.Volumes = []corev1.Volume{}
	}
	for _, tpl := range synthesizedComp.FileTemplates {
		objName := fileTemplateObjectName(transCtx.SynthesizeComponent, tpl.Name)
		// If the file template is managed by external, the volume mount object should be the external object.
		if isExternalManaged(tpl) {
			objName = tpl.Template
		}
		createFn := func(_ string) corev1.Volume {
			return t.newVolume(tpl, objName)
		}
		synthesizedComp.PodSpec.Volumes =
			intctrlutil.CreateVolumeIfNotExist(synthesizedComp.PodSpec.Volumes, tpl.VolumeName, createFn)
	}
}

func (t *componentFileTemplateTransformer) newVolume(tpl component.SynthesizedFileTemplate, objName string) corev1.Volume {
	vol := corev1.Volume{
		Name: tpl.VolumeName,
		VolumeSource: corev1.VolumeSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{
					Name: objName,
				},
				DefaultMode: tpl.DefaultMode,
			},
		},
	}
	if vol.VolumeSource.ConfigMap.DefaultMode == nil {
		vol.VolumeSource.ConfigMap.DefaultMode = ptr.To[int32](0444)
	}
	return vol
}

func (t *componentFileTemplateTransformer) prepareSharedFileTemplates(transCtx *componentTransformContext) (
	running, desired map[string]*corev1.ConfigMap, specialized []*corev1.ConfigMap, err error) {
	if err := t.precheck(transCtx); err != nil {
		return nil, nil, nil, err
	}

	running, err = t.getFileTemplateObjects(transCtx)
	if err != nil {
		return nil, nil, nil, err
	}

	desired, err = t.buildFileTemplateObjects(transCtx)
	if err != nil {
		return nil, nil, nil, err
	}

	// Keep existing shared ConfigMaps even if they inherited the label from the ComponentDefinition.
	for name, cm := range running {
		if cm.Labels[constant.KBAppInstanceTemplateLabelKey] != "" && desired[name] == nil {
			specialized = append(specialized, cm)
			delete(running, name)
		}
	}

	synth := transCtx.SynthesizeComponent
	for _, tpl := range synth.FileTemplates {
		name := fileTemplateObjectName(synth, tpl.Name)
		if current := running[name]; current != nil && !model.IsOwnerOf(transCtx.Component, current) {
			return nil, nil, nil, fmt.Errorf("the CM object name for file template %s conflicts", tpl.Name)
		}
	}

	t.buildPodVolumes(transCtx)
	for _, tpl := range synth.FileTemplates {
		if tpl.Config {
			name := fileTemplateObjectName(synth, tpl.Name)
			synth.Configs = append(synth.Configs, t.buildConfigTemplate(transCtx, tpl, running[name], desired[name]))
		}
	}
	slices.SortFunc(synth.Configs, func(a, b workloads.ConfigTemplate) int {
		return strings.Compare(a.Name, b.Name)
	})

	return running, desired, specialized, nil
}

func (t *componentFileTemplateTransformer) getFileTemplateObjects(transCtx *componentTransformContext) (map[string]*corev1.ConfigMap, error) {
	var (
		synthesizedComp = transCtx.SynthesizeComponent
	)
	labels := constant.GetCompLabels(synthesizedComp.ClusterName, synthesizedComp.Name)
	labels[kubeBlockFileTemplateLabelKey] = "true"
	opts := []client.ListOption{
		client.MatchingLabels(labels),
		client.InNamespace(synthesizedComp.Namespace),
	}

	cmList := &corev1.ConfigMapList{}
	if err := transCtx.Client.List(transCtx.Context, cmList, opts...); err != nil {
		return nil, err
	}

	objs := make(map[string]*corev1.ConfigMap)
	for i, obj := range cmList.Items {
		objs[obj.Name] = &cmList.Items[i]
	}
	return objs, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateObjects(transCtx *componentTransformContext) (map[string]*corev1.ConfigMap, error) {
	synth := transCtx.SynthesizeComponent
	objs := make(map[string]*corev1.ConfigMap)
	for _, tpl := range synth.FileTemplates {
		// If the file template is managed by external, the CM object has been rendered and created by the external manager.
		if isExternalManaged(tpl) {
			continue
		}

		data, err := t.buildFileTemplateData(transCtx, tpl, fileTemplateVariables(synth.TemplateVars, tpl.Variables))
		if err != nil {
			return nil, err
		}
		obj, err := t.buildFileTemplateObject(transCtx, fileTemplateObjectName(synth, tpl.Name), data, tpl.ConfigHash)
		if err != nil {
			return nil, err
		}
		objs[obj.Name] = obj
	}
	return objs, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateObject(transCtx *componentTransformContext,
	name string, data map[string]string, configHash *string) (*corev1.ConfigMap, error) {
	var (
		compDef         = transCtx.CompDef
		synthesizedComp = transCtx.SynthesizeComponent
	)

	if configHash == nil {
		hash, err := intctrlutil.ComputeHash(data)
		if err != nil {
			return nil, err
		}
		configHash = &hash
	}

	obj := builder.NewConfigMapBuilder(synthesizedComp.Namespace, name).
		AddLabelsInMap(synthesizedComp.StaticLabels).
		AddLabelsInMap(constant.GetCompLabelsWithDef(synthesizedComp.ClusterName, synthesizedComp.Name, compDef.Name)).
		AddLabels(kubeBlockFileTemplateLabelKey, "true").
		AddAnnotationsInMap(synthesizedComp.StaticAnnotations).
		AddAnnotations(constant.CMInsConfigurationHashLabelKey, *configHash).
		SetData(data).
		GetObject()
	delete(obj.Labels, constant.KBAppInstanceTemplateLabelKey)
	if err := setCompOwnershipNFinalizer(transCtx.Component, obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateData(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, variables map[string]any) (map[string]string, error) {
	cm := &corev1.ConfigMap{}
	if err := transCtx.Client.Get(transCtx.Context, fileTemplateSource(tpl), cm); err != nil {
		return nil, err
	}
	return renderFileTemplateData(tpl.Name, cm.Data, variables)
}

func fileTemplateSource(tpl component.SynthesizedFileTemplate) types.NamespacedName {
	namespace := tpl.Namespace
	if namespace == "" {
		namespace = "default"
	}
	return types.NamespacedName{Namespace: namespace, Name: tpl.Template}
}

func fileTemplateVariables(templateVars, configVars map[string]string) map[string]any {
	variables := make(map[string]any)
	for k, v := range templateVars {
		variables[k] = v
	}
	for k, v := range configVars {
		variables[k] = v // override
	}
	return variables
}

func renderFileTemplateData(name string, data map[string]string, variables map[string]any) (map[string]string, error) {
	rendered := make(map[string]string)
	tpl := template.New(name).Option("missingkey=error").Funcs(sprig.TxtFuncMap())
	for key, val := range data {
		ptpl, err := tpl.Clone()
		if err != nil {
			return nil, err
		}
		ptpl, err = ptpl.Parse(val)
		if err != nil {
			return nil, err
		}
		var buf strings.Builder
		if err = ptpl.Execute(&buf, variables); err != nil {
			return nil, err
		}
		rendered[key] = buf.String()
	}
	return rendered, nil
}

func fileTemplateObjectName(synthesizedComp *component.SynthesizedComponent, tplName string) string {
	return fmt.Sprintf("%s-%s", synthesizedComp.FullCompName, tplName)
}

func isExternalManaged(tpl component.SynthesizedFileTemplate) bool {
	return ptr.Deref(tpl.ExternalManaged, false)
}

func (t *componentFileTemplateTransformer) buildConfigTemplate(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, current, desired *corev1.ConfigMap) workloads.ConfigTemplate {
	config := workloads.ConfigTemplate{
		Name:            tpl.Name,
		Volume:          t.configVolumeBinding(transCtx, tpl),
		Restart:         tpl.RestartOnFileChange,
		Parameters:      tpl.Variables,
		ReconfigureArgs: tpl.ReconfigureArgs,
	}
	if action := transCtx.SynthesizeComponent.LifecycleActions.ComponentLifecycleActions; action != nil {
		config.Reconfigure = action.Reconfigure
	}
	switch {
	case !ptr.Deref(tpl.ReconfigureRequired, true):
		config.Reconfigure = nil
	case ptr.Deref(tpl.ReconfigureRequired, false) && tpl.ReconfigureAction != nil:
		config.Reconfigure = tpl.ReconfigureAction
		config.ReconfigureActionName = component.UserReconfigureActionName(tpl)
	case tpl.Reconfigure != nil:
		config.Reconfigure = tpl.Reconfigure
		config.ReconfigureActionName = component.CMPDReconfigureActionName(tpl)
	}
	if isExternalManaged(tpl) {
		config.ConfigHash = tpl.ConfigHash
	}
	if desired != nil {
		if hash, ok := desired.Annotations[constant.CMInsConfigurationHashLabelKey]; ok {
			config.ConfigHash = &hash
		}
		if current != nil && !reflect.DeepEqual(current.Data, desired.Data) {
			changes := t.fileTemplateChanges(transCtx, tpl.Name, current.Data, desired.Data)
			config.Parameters = lifecycle.FileTemplateChanges(changes.Created, changes.Removed, changes.Updated)
			maps.Copy(config.Parameters, tpl.Variables)
		}
	}
	return config
}

func (t *componentFileTemplateTransformer) configVolumeBinding(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate) *workloads.ConfigVolumeBinding {
	if isExternalManaged(tpl) {
		return nil
	}
	for _, volume := range transCtx.SynthesizeComponent.PodSpec.Volumes {
		if volume.Name == tpl.VolumeName && volume.ConfigMap != nil {
			return &workloads.ConfigVolumeBinding{VolumeName: volume.Name}
		}
	}
	return nil
}

func (t *componentFileTemplateTransformer) fileTemplateChanges(transCtx *componentTransformContext,
	tplName string, rData, pData map[string]string) fileTemplateChanges {
	var (
		items = make([][]string, 3)
	)

	toAdd, toDelete, toUpdate := mapDiff(rData, pData)

	items[0], items[1] = sets.List(toAdd), sets.List(toDelete)
	for item := range toUpdate {
		if !reflect.DeepEqual(rData[item], pData[item]) {
			absPath := t.absoluteFilePath(transCtx, tplName, item)
			if len(absPath) > 0 {
				checksum := sha256.Sum256([]byte(pData[item]))
				items[2] = append(items[2], fmt.Sprintf("%s:%x", absPath, checksum))
			}
		}
	}

	for i := range items {
		slices.Sort(items[i])
	}

	return fileTemplateChanges{
		Created: strings.Join(items[0], ","),
		Removed: strings.Join(items[1], ","),
		Updated: strings.Join(items[2], ","),
	}
}

func (t *componentFileTemplateTransformer) absoluteFilePath(transCtx *componentTransformContext, tpl, file string) string {
	var (
		synthesizedComp = transCtx.SynthesizeComponent
	)

	var volName, mountPath string
	for _, fileTpl := range synthesizedComp.FileTemplates {
		if fileTpl.Name == tpl {
			volName = fileTpl.VolumeName
			break
		}
	}
	if volName == "" {
		return "" // has no volumes specified
	}

	for _, container := range synthesizedComp.PodSpec.Containers {
		for _, mount := range container.VolumeMounts {
			if mount.Name == volName {
				mountPath = mount.MountPath
				break
			}
		}
		if mountPath != "" {
			break
		}
	}
	if mountPath == "" {
		return "" // the template is not mounted, ignore it
	}

	return filepath.Join(mountPath, file)
}

type fileTemplateChanges struct {
	Created string `json:"created,omitempty"`
	Removed string `json:"removed,omitempty"`
	Updated string `json:"updated,omitempty"`
}
