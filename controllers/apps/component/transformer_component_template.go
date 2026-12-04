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
	for _, instance := range synthesizedComp.Instances {
		if ptr.Deref(instance.Replicas, int32(1)) == 0 {
			continue
		}
		for _, config := range instance.Configs {
			if config.ConfigMap != nil && isInstanceConfigExternalManaged(synthesizedComp, config) {
				component.AddInstanceAssistantObject(synthesizedComp, &corev1.ConfigMap{
					ObjectMeta: metav1.ObjectMeta{Namespace: synthesizedComp.Namespace, Name: config.ConfigMap.Name},
				})
			}
		}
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
	toCreate, obsolete, toUpdate := mapDiff(running, desired)

	graphCli, _ := transCtx.Client.(model.GraphClient)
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
	return t.deleteFileTemplateObjects(transCtx, dag, running, obsolete)
}

func (t *componentFileTemplateTransformer) deleteFileTemplateObjects(transCtx *componentTransformContext,
	dag *graph.DAG, running map[string]*corev1.ConfigMap, obsolete sets.Set[string]) error {
	if len(obsolete) == 0 {
		return nil
	}

	retained, err := fileTemplateObjectsToKeep(transCtx, running, obsolete)

	graphCli, _ := transCtx.Client.(model.GraphClient)
	for name := range obsolete.Difference(retained) {
		graphCli.Delete(dag, running[name])
	}
	return err
}

func fileTemplateObjectsToKeep(transCtx *componentTransformContext,
	running map[string]*corev1.ConfigMap, obsolete sets.Set[string]) (sets.Set[string], error) {
	var (
		its       = transCtx.RunningWorkload
		published sets.Set[string]
		retained  = sets.New[string]()
	)

	if its != nil {
		published = instanceTemplateConfigReferences(its.Spec.Instances)
	}

	for name := range obsolete {
		obj := running[name]
		templateName := obj.Labels[constant.KBAppInstanceTemplateLabelKey]
		switch {
		case templateName == "":
			// Preserve the existing policy of deleting shared ConfigMaps as soon as they become obsolete.
			continue
		case published.Has(name) || configReleasePending(its, templateName):
			retained.Insert(name)
		}
	}

	if len(retained) > 0 {
		return retained, intctrlutil.NewDelayedRequeueError(time.Second, "waiting for workload config changes before deleting ConfigMaps")
	}
	return retained, nil
}

func instanceTemplateConfigReferences(instances []workloads.InstanceTemplate) sets.Set[string] {
	names := sets.New[string]()
	for _, instance := range instances {
		for _, config := range instance.Configs {
			if config.Volume != nil {
				names.Insert(config.Volume.ConfigMapName)
			}
		}
	}
	return names
}

func configReleasePending(its *workloads.InstanceSet, templateName string) bool {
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
		if templateName == "" || its.Spec.FlatInstanceOrdinal || status.TemplateName == nil || *status.TemplateName == templateName {
			return true
		}
	}
	return false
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

func (t *componentFileTemplateTransformer) prepareFileTemplateObjects(transCtx *componentTransformContext,
	dag *graph.DAG) (map[string]*corev1.ConfigMap, map[string]*corev1.ConfigMap, error) {
	fileTemplates, err := resolveSynthesizedFileTemplates(transCtx)
	if err != nil {
		return nil, nil, err
	}

	running, err := t.getFileTemplateObjects(transCtx, fileTemplates)
	if err != nil {
		return nil, nil, err
	}

	desired, err := t.buildFileTemplateObjects(transCtx, dag, fileTemplates)
	if err != nil {
		return nil, nil, err
	}

	t.buildPodVolumes(transCtx)

	t.buildConfigTemplates(transCtx, fileTemplates, running, desired)
	return running, desired, nil
}

func resolveSynthesizedFileTemplates(transCtx *componentTransformContext) (map[string][]component.SynthesizedFileTemplate, error) {
	synthesizedComp := transCtx.SynthesizeComponent
	fileTemplates := map[string][]component.SynthesizedFileTemplate{
		"": synthesizedComp.FileTemplates,
	}
	for i := range synthesizedComp.Instances {
		instance := &synthesizedComp.Instances[i]
		templates, err := component.BuildInstanceTemplateConfigs(synthesizedComp, instance)
		if err != nil {
			return nil, err
		}
		if ptr.Deref(instance.Replicas, int32(1)) == 0 || len(templates) == 0 {
			continue
		}
		for j := range templates {
			for _, declared := range transCtx.CompDef.Spec.Configs {
				if declared.Name == templates[j].Name && ptr.Deref(declared.RestartOnFileChange, false) {
					templates[j].RestartOnFileChange = declared.RestartOnFileChange
				}
			}
		}
		fileTemplates[instance.Name] = templates
	}
	return fileTemplates, nil
}

func (t *componentFileTemplateTransformer) getFileTemplateObjects(transCtx *componentTransformContext,
	fileTemplates map[string][]component.SynthesizedFileTemplate) (map[string]*corev1.ConfigMap, error) {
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
	for instanceTemplateName, templates := range fileTemplates {
		for _, tpl := range templates {
			name := fileTemplateObjectName(synthesizedComp, tpl.Name, instanceTemplateName)
			if obj := objs[name]; obj != nil && !model.IsOwnerOf(transCtx.Component, obj) {
				return nil, fmt.Errorf("the ConfigMap %q for file template %s conflicts with an existing object", name, tpl.Name)
			}
		}
	}
	return objs, nil
}

func (t *componentFileTemplateTransformer) buildFileTemplateObjects(transCtx *componentTransformContext, dag *graph.DAG,
	fileTemplates map[string][]component.SynthesizedFileTemplate) (map[string]*corev1.ConfigMap, error) {
	synthesizedComp := transCtx.SynthesizeComponent
	instancesByName := make(map[string]*kbappsv1.InstanceTemplate, len(synthesizedComp.Instances))
	for i := range synthesizedComp.Instances {
		instance := &synthesizedComp.Instances[i]
		instancesByName[instance.Name] = instance
	}
	objs := make(map[string]*corev1.ConfigMap)
	for _, instanceTemplateName := range slices.Sorted(maps.Keys(fileTemplates)) {
		templateVars := synthesizedComp.TemplateVars
		if instanceTemplateName != "" && slices.ContainsFunc(fileTemplates[instanceTemplateName], func(tpl component.SynthesizedFileTemplate) bool {
			return !isExternalManaged(tpl)
		}) {
			var err error
			templateVars, err = resolveInstanceTemplateVars(transCtx, dag, instancesByName[instanceTemplateName])
			if err != nil {
				return nil, err
			}
		}
		for _, tpl := range fileTemplates[instanceTemplateName] {
			// If the file template is managed by external, the CM object has been rendered and created by the external manager.
			if isExternalManaged(tpl) {
				continue
			}
			obj, err := t.buildFileTemplateObject(transCtx, tpl, templateVars, instanceTemplateName)
			if err != nil {
				return nil, fmt.Errorf("build ConfigMap for file template %s: %w", tpl.Name, err)
			}
			if _, exists := objs[obj.Name]; exists && instanceTemplateName != "" {
				return nil, fmt.Errorf("instance template %s config %s: ConfigMap name %q is already used by another file template", instanceTemplateName, tpl.Name, obj.Name)
			}
			objs[obj.Name] = obj
		}
	}
	return objs, nil
}

func resolveInstanceTemplateVars(transCtx *componentTransformContext,
	dag *graph.DAG, instance *kbappsv1.InstanceTemplate) (map[string]string, error) {
	synthesizedComp := transCtx.SynthesizeComponent
	componentVars := synthesizedComp.TemplateVars
	if !requiresInstanceVarResolution(instance, synthesizedComp.ServiceVersion) {
		return componentVars, nil
	}

	definedVars := slices.Concat(transCtx.CompDef.Spec.Vars, synthesizedComp.SidecarVars)

	graphCli, _ := transCtx.Client.(model.GraphClient)
	reader := &varsReader{transCtx.Client, graphCli, dag}
	instanceVars, err := component.ResolveInstanceTemplateVars(transCtx.Context, reader, synthesizedComp, definedVars, instance)
	if err != nil {
		return nil, err
	}

	templateVars := make(map[string]string, len(componentVars)+len(instanceVars))
	maps.Copy(templateVars, componentVars)
	maps.Copy(templateVars, instanceVars)
	return templateVars, nil
}

// requiresInstanceVarResolution checks whether resource, volume claim template,
// or service version overrides affect references to the current Component.
// Instances that inherit these inputs reuse the resolved vars and skip expression evaluation.
func requiresInstanceVarResolution(instance *kbappsv1.InstanceTemplate, componentServiceVersion string) bool {
	resources := instance.Resources
	hasResourceOverrides := resources != nil && (len(resources.Requests) > 0 || len(resources.Limits) > 0)
	hasVersionOverride := instance.ServiceVersion != "" && instance.ServiceVersion != componentServiceVersion
	return hasResourceOverrides || len(instance.VolumeClaimTemplates) > 0 || hasVersionOverride
}

func (t *componentFileTemplateTransformer) buildFileTemplateObject(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, templateVars map[string]string, instanceTemplateName string) (*corev1.ConfigMap, error) {
	var (
		compDef         = transCtx.CompDef
		synthesizedComp = transCtx.SynthesizeComponent
	)

	data, err := t.buildFileTemplateData(transCtx, tpl, templateVars)
	if err != nil {
		return nil, err
	}

	configHash := tpl.ConfigHash
	if configHash == nil {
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
	tpl component.SynthesizedFileTemplate, templateVars map[string]string) (map[string]string, error) {
	namespace := tpl.Namespace
	if namespace == "" {
		namespace = "default"
	}
	key := types.NamespacedName{
		Namespace: namespace,
		Name:      tpl.Template,
	}

	cm := &corev1.ConfigMap{}
	if err := transCtx.Client.Get(transCtx.Context, key, cm); err != nil {
		return nil, err
	}
	return renderFileTemplateData(tpl, cm.Data, templateVars)
}

func renderFileTemplateData(fileTemplate component.SynthesizedFileTemplate,
	data, templateVars map[string]string) (map[string]string, error) {
	variables := make(map[string]any)
	for k, v := range templateVars {
		variables[k] = v
	}
	for k, v := range fileTemplate.Variables {
		variables[k] = v // override
	}

	rendered := make(map[string]string)
	tpl := template.New(fileTemplate.Name).Option("missingkey=error").Funcs(sprig.TxtFuncMap())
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

func isInstanceConfigExternalManaged(synthesizedComp *component.SynthesizedComponent, config kbappsv1.ClusterComponentConfig) bool {
	if config.ExternalManaged != nil {
		return *config.ExternalManaged
	}
	return slices.ContainsFunc(synthesizedComp.FileTemplates, func(tpl component.SynthesizedFileTemplate) bool {
		return tpl.Config && ptr.Deref(config.Name, "") == tpl.Name && isExternalManaged(tpl)
	})
}

func (t *componentFileTemplateTransformer) buildConfigTemplates(transCtx *componentTransformContext,
	fileTemplates map[string][]component.SynthesizedFileTemplate, running, desired map[string]*corev1.ConfigMap) {
	synthesizedComp := transCtx.SynthesizeComponent
	synthesizedComp.InstanceConfigs = make(map[string][]workloads.ConfigTemplate)
	for instanceTemplateName, templates := range fileTemplates {
		var configs []workloads.ConfigTemplate
		if instanceTemplateName == "" {
			configs = synthesizedComp.Configs
		}
		for _, tpl := range templates {
			if !tpl.Config {
				continue
			}
			name := fileTemplateObjectName(synthesizedComp, tpl.Name, instanceTemplateName)
			config := t.buildConfigTemplate(transCtx, tpl, running[name], desired[name])
			if instanceTemplateName == "" {
				config.Volume = t.configVolumeBinding(transCtx, tpl)
			} else {
				if isExternalManaged(tpl) {
					name = tpl.Template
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
}

func (t *componentFileTemplateTransformer) configVolumeBinding(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate) *workloads.ConfigVolumeBinding {
	if isExternalManaged(tpl) && !scopedConfigBindingRequired(transCtx, tpl.Name) {
		return nil
	}
	for _, volume := range transCtx.SynthesizeComponent.PodSpec.Volumes {
		if volume.Name == tpl.VolumeName && volume.ConfigMap != nil {
			return &workloads.ConfigVolumeBinding{VolumeName: volume.Name}
		}
	}
	return nil
}

func scopedConfigBindingRequired(transCtx *componentTransformContext, name string) bool {
	for _, instance := range transCtx.SynthesizeComponent.Instances {
		if ptr.Deref(instance.Replicas, int32(1)) == 0 {
			continue
		}
		if slices.ContainsFunc(instance.Configs, func(config kbappsv1.ClusterComponentConfig) bool {
			return ptr.Deref(config.Name, "") == name
		}) {
			return true
		}
	}
	its := transCtx.RunningWorkload
	if its == nil || !slices.ContainsFunc(its.Spec.Configs, func(config workloads.ConfigTemplate) bool {
		return config.Name == name && config.Volume != nil
	}) {
		return false
	}
	for _, instance := range its.Spec.Instances {
		if slices.ContainsFunc(instance.Configs, func(config workloads.ConfigTemplate) bool {
			return config.Name == name && config.Volume != nil
		}) {
			return true
		}
	}
	// Keep the association while instances replace scoped sources with the shared source,
	// so workload reconciliation does not reload files that are still mounted from the old source.
	return configReleasePending(its, "")
}

func (t *componentFileTemplateTransformer) buildConfigTemplate(transCtx *componentTransformContext,
	tpl component.SynthesizedFileTemplate, current, desired *corev1.ConfigMap) workloads.ConfigTemplate {
	config := workloads.ConfigTemplate{
		Name:            tpl.Name,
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

func (t *componentFileTemplateTransformer) fileTemplateChanges(transCtx *componentTransformContext,
	tplName string, current, desired map[string]string) fileTemplateChanges {
	created, removed, common := mapDiff(current, desired)
	var updated []string
	for name := range common {
		if current[name] == desired[name] {
			continue
		}
		path := t.absoluteFilePath(transCtx, tplName, name)
		if path == "" {
			continue
		}
		checksum := sha256.Sum256([]byte(desired[name]))
		updated = append(updated, fmt.Sprintf("%s:%x", path, checksum))
	}
	slices.Sort(updated)

	return fileTemplateChanges{
		Created: strings.Join(sets.List(created), ","),
		Removed: strings.Join(sets.List(removed), ","),
		Updated: strings.Join(updated, ","),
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
