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
	"k8s.io/apimachinery/pkg/api/meta"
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

	if err := t.precheck(transCtx); err != nil {
		return err
	}

	running, desired, err := t.prepareFileTemplateObjects(transCtx, dag)
	if err != nil {
		return err
	}

	// Finish rendering before adding ConfigMap writes because the controller can execute partial plans on build errors.
	err = t.handleTemplateObjectChanges(transCtx, dag, running, desired)

	t.addFileTemplateAssistantObjects(transCtx, desired)
	return err
}

func (t *componentFileTemplateTransformer) addFileTemplateAssistantObjects(transCtx *componentTransformContext, desired map[string]*corev1.ConfigMap) {
	synthesizedComp := transCtx.SynthesizeComponent
	for _, cm := range desired {
		component.AddInstanceAssistantObject(synthesizedComp, cm)
	}

	for _, tpl := range synthesizedComp.FileTemplates {
		if !isExternalManaged(tpl) {
			continue
		}
		namespace := tpl.Namespace
		if namespace == "" {
			namespace = synthesizedComp.Namespace
		}
		component.AddInstanceAssistantObject(synthesizedComp, &corev1.ConfigMap{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      tpl.Template,
			},
		})
	}
}

func (t *componentFileTemplateTransformer) precheck(transCtx *componentTransformContext) error {
	for _, tpl := range transCtx.SynthesizeComponent.FileTemplates {
		if len(tpl.Template) == 0 {
			return fmt.Errorf("config/script template has no template specified: %s", tpl.Name)
		}
	}
	return nil
}

func (t *componentFileTemplateTransformer) handleTemplateObjectChanges(transCtx *componentTransformContext,
	dag *graph.DAG, running, desired map[string]*corev1.ConfigMap) error {
	graphCli, _ := transCtx.Client.(model.GraphClient)
	toCreate, toDelete, toUpdate := mapDiff(running, desired)
	for name := range toCreate {
		graphCli.Create(dag, desired[name])
	}
	for name := range toUpdate {
		current, next := running[name], desired[name]
		if !reflect.DeepEqual(current.Data, next.Data) ||
			!reflect.DeepEqual(current.Labels, next.Labels) ||
			!reflect.DeepEqual(current.Annotations, next.Annotations) {
			graphCli.Update(dag, current, next)
		}
	}
	return t.deleteFileTemplateObjects(transCtx, dag, running, toDelete)
}

func (t *componentFileTemplateTransformer) deleteFileTemplateObjects(transCtx *componentTransformContext,
	dag *graph.DAG, running map[string]*corev1.ConfigMap, toDelete sets.Set[string]) error {
	if len(toDelete) == 0 {
		return nil
	}

	graphCli, _ := transCtx.Client.(model.GraphClient)
	synthesizedComp := transCtx.SynthesizeComponent
	retained := sets.New[string]()
	addPodConfigMapNames(retained, synthesizedComp.PodSpec)
	for _, configs := range synthesizedComp.InstanceConfigs {
		addConfigMapNamesFromBindings(retained, configs)
	}
	its := transCtx.RunningWorkload
	published := sets.New[string]()
	addInstanceSetConfigMapNames(published, its)
	pending := false
	for name := range toDelete {
		cm := running[name]
		templateName := cm.Labels[constant.KBAppInstanceTemplateLabelKey]
		switch {
		case templateName == "":
			graphCli.Delete(dag, cm)
		case retained.Has(name) || !model.IsOwnerOf(transCtx.Component, cm):
			continue
		case published.Has(name) || instanceTemplateConfigMapSwitchPending(its, templateName):
			pending = true
		default:
			graphCli.Delete(dag, cm)
		}
	}
	if pending {
		return intctrlutil.NewDelayedRequeueError(time.Second, "waiting for workload config changes before deleting ConfigMaps")
	}
	return nil
}

func instanceTemplateConfigMapSwitchPending(its *workloads.InstanceSet, templateName string) bool {
	if its == nil {
		return false
	}
	// The readiness condition is refreshed together with the instance observations.
	condition := meta.FindStatusCondition(its.Status.Conditions, string(workloads.InstanceReady))
	if condition == nil || condition.ObservedGeneration != its.Generation {
		return true
	}
	for _, status := range its.Status.InstanceStatus {
		if status.EffectiveDesiredState() != workloads.InstanceDesiredStateActive || status.UpToDate ||
			(status.CurrentRevision != "" && status.CurrentRevision == status.UpdateRevision) {
			continue
		}
		// With flat ordinals, an instance can keep its name when assigned to another template.
		if its.Spec.FlatInstanceOrdinal || status.TemplateName == nil || *status.TemplateName == templateName {
			return true
		}
	}
	return false
}

func addInstanceSetConfigMapNames(retained sets.Set[string], its *workloads.InstanceSet) {
	if its == nil {
		return
	}
	addPodConfigMapNames(retained, &its.Spec.Template.Spec)
	addInstanceTemplateConfigMapNames(retained, its.Spec.Instances)
	for _, ref := range its.Spec.InstanceAssistantObjects {
		if ref.Kind == "ConfigMap" && ref.Namespace == its.Namespace {
			retained.Insert(ref.Name)
		}
	}
}

func addInstanceTemplateConfigMapNames(retained sets.Set[string], instances []workloads.InstanceTemplate) {
	for _, instance := range instances {
		addConfigMapNamesFromBindings(retained, instance.Configs)
	}
}

func addConfigMapNamesFromBindings(retained sets.Set[string], configs []workloads.ConfigTemplate) {
	for _, config := range configs {
		if config.Volume != nil {
			retained.Insert(config.Volume.ConfigMapName)
		}
	}
}

func addPodConfigMapNames(retained sets.Set[string], spec *corev1.PodSpec) {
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

func (t *componentFileTemplateTransformer) buildPodVolumes(transCtx *componentTransformContext) {
	var (
		synthesizedComp = transCtx.SynthesizeComponent
	)
	if synthesizedComp.PodSpec.Volumes == nil {
		synthesizedComp.PodSpec.Volumes = []corev1.Volume{}
	}
	for _, tpl := range synthesizedComp.FileTemplates {
		objName := fileTemplateObjectName(transCtx.SynthesizeComponent, tpl.Name, "")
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

type fileTemplateSet struct {
	instanceTemplateName string
	templates            []component.SynthesizedFileTemplate
	templateVars         map[string]string
}

func (t *componentFileTemplateTransformer) prepareFileTemplateObjects(transCtx *componentTransformContext,
	dag *graph.DAG) (map[string]*corev1.ConfigMap, map[string]*corev1.ConfigMap, error) {
	templateSets, err := resolveFileTemplates(transCtx, dag)
	if err != nil {
		return nil, nil, err
	}

	running, err := t.getFileTemplateObjects(transCtx, templateSets)
	if err != nil {
		return nil, nil, err
	}

	desired, err := t.buildFileTemplateObjects(transCtx, templateSets, running)
	if err != nil {
		return nil, nil, err
	}

	t.buildPodVolumes(transCtx)

	if err := t.buildConfigTemplates(transCtx, templateSets, running, desired); err != nil {
		return nil, nil, err
	}
	return running, desired, nil
}

func resolveFileTemplates(transCtx *componentTransformContext, dag *graph.DAG) ([]fileTemplateSet, error) {
	synthesizedComp := transCtx.SynthesizeComponent
	templateSets := []fileTemplateSet{{
		templates:    synthesizedComp.FileTemplates,
		templateVars: synthesizedComp.TemplateVars,
	}}
	for i := range synthesizedComp.Instances {
		instance := &synthesizedComp.Instances[i]
		templates, err := component.BuildInstanceTemplateConfigOverrides(synthesizedComp, instance)
		if err != nil {
			return nil, err
		}
		if ptr.Deref(instance.Replicas, int32(1)) == 0 || len(templates) == 0 {
			continue
		}
		templateVars, err := resolveInstanceTemplateVars(transCtx, dag, instance)
		if err != nil {
			return nil, err
		}
		templateSets = append(templateSets, fileTemplateSet{
			instanceTemplateName: instance.Name,
			templates:            templates,
			templateVars:         templateVars,
		})
	}
	return templateSets, nil
}

func resolveInstanceTemplateVars(transCtx *componentTransformContext,
	dag *graph.DAG, instance *kbappsv1.InstanceTemplate) (map[string]string, error) {
	synthesizedComp := transCtx.SynthesizeComponent
	resources := instance.Resources
	hasResourceOverrides := resources != nil && (len(resources.Requests) > 0 || len(resources.Limits) > 0)
	inheritsVersion := instance.ServiceVersion == "" || instance.ServiceVersion == synthesizedComp.ServiceVersion
	if !hasResourceOverrides && len(instance.VolumeClaimTemplates) == 0 && inheritsVersion {
		return synthesizedComp.TemplateVars, nil
	}

	graphCli, _ := transCtx.Client.(model.GraphClient)
	reader := &varsReader{transCtx.Client, graphCli, dag}
	vars := slices.Clone(transCtx.CompDef.Spec.Vars)
	vars = append(vars, synthesizedComp.SidecarVars...)
	resolved, err := component.ResolveInstanceTemplateVars(transCtx.Context, reader, synthesizedComp, vars, instance)
	if err != nil {
		return nil, err
	}
	templateVars := make(map[string]string, len(synthesizedComp.TemplateVars)+len(resolved))
	maps.Copy(templateVars, synthesizedComp.TemplateVars)
	maps.Copy(templateVars, resolved)
	return templateVars, nil
}

func (t *componentFileTemplateTransformer) getFileTemplateObjects(transCtx *componentTransformContext,
	templateSets []fileTemplateSet) (map[string]*corev1.ConfigMap, error) {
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
	for _, templateSet := range templateSets {
		for _, tpl := range templateSet.templates {
			name := fileTemplateObjectName(synthesizedComp, tpl.Name, templateSet.instanceTemplateName)
			if templateSet.instanceTemplateName != "" {
				// Check the expected name even if the ConfigMap is absent from the labeled list.
				obj := &corev1.ConfigMap{}
				key := client.ObjectKey{Namespace: synthesizedComp.Namespace, Name: name}
				if err := transCtx.Client.Get(transCtx.Context, key, obj); err != nil {
					if !apierrors.IsNotFound(err) {
						return nil, err
					}
					delete(objs, name)
				} else {
					objs[name] = obj
				}
			}
			if current := objs[name]; current != nil && !model.IsOwnerOf(transCtx.Component, current) {
				return nil, fmt.Errorf("the ConfigMap %q for file template %s conflicts with an existing object", name, tpl.Name)
			}
		}
	}
	return objs, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateObjects(transCtx *componentTransformContext,
	templateSets []fileTemplateSet, running map[string]*corev1.ConfigMap) (map[string]*corev1.ConfigMap, error) {
	objs := make(map[string]*corev1.ConfigMap)
	for _, templateSet := range templateSets {
		instanceTemplateName := templateSet.instanceTemplateName
		for _, tpl := range templateSet.templates {
			// If the file template is managed by external, the CM object has been rendered and created by the external manager.
			if isExternalManaged(tpl) {
				continue
			}
			obj, err := t.buildFileTemplateObject(transCtx, tpl, templateSet.templateVars, instanceTemplateName)
			if err != nil {
				return nil, fmt.Errorf("build ConfigMap for file template %s: %w", tpl.Name, err)
			}
			if _, exists := objs[obj.Name]; exists && instanceTemplateName != "" {
				return nil, fmt.Errorf("instance template %s config %s: ConfigMap name %q is already used by another file template", instanceTemplateName, tpl.Name, obj.Name)
			}
			if current := running[obj.Name]; instanceTemplateName != "" && current != nil {
				obj.ResourceVersion = current.ResourceVersion
			}
			objs[obj.Name] = obj
		}
	}
	return objs, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateObject(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, templateVars map[string]string, instanceTemplateName string) (*corev1.ConfigMap, error) {
	var (
		compDef         = transCtx.CompDef
		synthesizedComp = transCtx.SynthesizeComponent
	)

	variables := mergeFileTemplateVariables(templateVars, tpl.Variables)
	data, err := t.buildFileTemplateData(transCtx, tpl, variables)
	if err != nil {
		return nil, err
	}

	configHash := tpl.ConfigHash
	if configHash == nil || instanceTemplateName != "" {
		hash, err := intctrlutil.ComputeHash(data)
		if err != nil {
			return nil, err
		}
		configHash = &hash
	}

	name := fileTemplateObjectName(synthesizedComp, tpl.Name, instanceTemplateName)
	obj := builder.NewConfigMapBuilder(synthesizedComp.Namespace, name).
		AddLabelsInMap(synthesizedComp.StaticLabels).
		AddLabelsInMap(constant.GetCompLabelsWithDef(synthesizedComp.ClusterName, synthesizedComp.Name, compDef.Name)).
		AddLabels(kubeBlockFileTemplateLabelKey, "true").
		AddAnnotationsInMap(synthesizedComp.StaticAnnotations).
		AddAnnotations(constant.CMInsConfigurationHashLabelKey, *configHash).
		SetData(data).
		GetObject()
	if instanceTemplateName == "" {
		delete(obj.Labels, constant.KBAppInstanceTemplateLabelKey)
	} else {
		obj.Labels[constant.KBAppInstanceTemplateLabelKey] = instanceTemplateName
	}
	if err := setCompOwnershipNFinalizer(transCtx.Component, obj); err != nil {
		return nil, err
	}
	return obj, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateData(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, variables map[string]any) (map[string]string, error) {
	cm := &corev1.ConfigMap{}
	if err := transCtx.Client.Get(transCtx.Context, fileTemplateSourceKey(tpl), cm); err != nil {
		return nil, err
	}
	return renderFileTemplateData(tpl.Name, cm.Data, variables)
}

func fileTemplateSourceKey(tpl component.SynthesizedFileTemplate) types.NamespacedName {
	namespace := tpl.Namespace
	if namespace == "" {
		namespace = "default"
	}
	return types.NamespacedName{Namespace: namespace, Name: tpl.Template}
}

func mergeFileTemplateVariables(templateVars, configVars map[string]string) map[string]any {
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

func fileTemplateObjectName(synthesizedComp *component.SynthesizedComponent, tplName, instanceTemplateName string) string {
	if instanceTemplateName != "" {
		return fmt.Sprintf("%s-%s-%s", synthesizedComp.FullCompName, instanceTemplateName, tplName)
	}
	return fmt.Sprintf("%s-%s", synthesizedComp.FullCompName, tplName)
}

func isExternalManaged(tpl component.SynthesizedFileTemplate) bool {
	return ptr.Deref(tpl.ExternalManaged, false)
}

func (t *componentFileTemplateTransformer) buildConfigTemplates(transCtx *componentTransformContext,
	templateSets []fileTemplateSet, running, desired map[string]*corev1.ConfigMap) error {
	synthesizedComp := transCtx.SynthesizeComponent
	synthesizedComp.InstanceConfigs = make(map[string][]workloads.ConfigTemplate)
	for _, templateSet := range templateSets {
		instanceTemplateName := templateSet.instanceTemplateName
		configs := synthesizedComp.InstanceConfigs[instanceTemplateName]
		if instanceTemplateName == "" {
			configs = synthesizedComp.Configs
		}
		for _, tpl := range templateSet.templates {
			if !tpl.Config {
				continue
			}
			name := fileTemplateObjectName(synthesizedComp, tpl.Name, instanceTemplateName)
			config := t.buildConfigTemplate(transCtx, tpl, running[name], desired[name])
			if instanceTemplateName != "" {
				if config.Volume == nil {
					return fmt.Errorf("instance template %s config %s has no ConfigMap volume %s", instanceTemplateName, tpl.Name, tpl.VolumeName)
				}
				config.Volume = &workloads.ConfigVolumeBinding{ConfigMapName: name}
			}
			configs = append(configs, config)
		}
		slices.SortFunc(configs, func(a, b workloads.ConfigTemplate) int {
			return strings.Compare(a.Name, b.Name)
		})
		if instanceTemplateName == "" {
			synthesizedComp.Configs = configs
		} else {
			synthesizedComp.InstanceConfigs[instanceTemplateName] = configs
		}
	}
	return nil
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
