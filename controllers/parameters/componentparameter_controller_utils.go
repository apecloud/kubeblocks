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
	"maps"
	"reflect"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/pointer"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/controllers/parameters/reconfigure"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	"github.com/apecloud/kubeblocks/pkg/controller/render"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
)

func reconcileConfigItemDetailsIntoSpec(ctx context.Context, cli client.Client, compParam *parametersv1alpha1.ComponentParameter, fetchTask *Task) (bool, error) {
	configDescs, paramsDefs, err := parameters.ResolveCmpdParametersDefs(ctx, cli, fetchTask.ComponentDefObj)
	if err != nil {
		return false, err
	}
	if !parameters.HasValidParameterTemplate(configDescs) {
		return false, nil
	}
	templates, err := resolveComponentTemplate(ctx, cli, fetchTask.ComponentDefObj)
	if err != nil {
		return false, err
	}
	configItemDetails, err := parameters.ClassifyParamsFromConfigTemplate(nil, fetchTask.ComponentDefObj, paramsDefs, templates, configDescs)
	if err != nil {
		return false, err
	}
	expected := compParam.DeepCopy()
	expected.Spec.ConfigItemDetails = configItemDetails
	merged := parameters.MergeComponentParameter(expected, compParam, func(dest, expected *parametersv1alpha1.ConfigTemplateItemDetail) {
		mergeMissingConfigFileParams(dest, expected)
		if dest.CustomTemplates == nil && expected.CustomTemplates != nil {
			dest.CustomTemplates = expected.CustomTemplates
		}
		dest.ConfigSpec = expected.ConfigSpec
	})
	if len(compParam.Spec.ConfigItemDetails) == 0 && len(merged.Spec.ConfigItemDetails) == 0 ||
		reflect.DeepEqual(compParam.Spec.ConfigItemDetails, merged.Spec.ConfigItemDetails) {
		return false, nil
	}
	patch := client.MergeFrom(compParam.DeepCopy())
	compParam.Spec.ConfigItemDetails = merged.Spec.ConfigItemDetails
	return true, cli.Patch(ctx, compParam, patch)
}

func mergeMissingConfigFileParams(dest, expected *parametersv1alpha1.ConfigTemplateItemDetail) {
	if len(expected.ConfigFileParams) == 0 {
		return
	}
	if dest.ConfigFileParams == nil {
		dest.ConfigFileParams = map[string]parametersv1alpha1.ParametersInFile{}
	}
	for file, params := range expected.ConfigFileParams {
		if _, ok := dest.ConfigFileParams[file]; ok {
			continue
		}
		dest.ConfigFileParams[file] = *params.DeepCopy()
	}
}

func reconcileParameterValuesIntoSpec(ctx context.Context, cli client.Client, compParam *parametersv1alpha1.ComponentParameter, fetchTask *Task) (bool, error) {
	specCopy := compParam.Spec.DeepCopy()
	configmaps, err := resolveComponentRefConfigMap(ctx, cli, compParam.Namespace, compParam.Spec.ClusterName, compParam.Spec.ComponentName)
	if err != nil {
		return false, err
	}
	configDescs, paramsDefs, err := parameters.ResolveCmpdParametersDefs(ctx, cli, fetchTask.ComponentDefObj)
	if err != nil {
		return false, err
	}
	initialParameters, err := classifyManagedParameterInputs(compParam.Spec.Initial, fetchTask.ComponentDefObj, configmaps, configDescs, paramsDefs)
	if err != nil {
		return false, err
	}

	// Rebuild managed overlays even when Desired has been removed.
	clearManagedParameterOverlays(specCopy)

	if _, err := applyParameterInputs(specCopy, compParam.Spec.Initial, initialParameters, false, ctx, cli, fetchTask, configmaps, configDescs, paramsDefs); err != nil {
		return false, err
	}
	if _, err := applyParameterInputs(specCopy, compParam.Spec.Desired, nil, true, ctx, cli, fetchTask, configmaps, configDescs, paramsDefs); err != nil {
		return false, err
	}

	if reflect.DeepEqual(compParam.Spec, *specCopy) {
		return false, nil
	}
	compParam.Spec = *specCopy
	return true, cli.Update(ctx, compParam)
}

func applyParameterInputs(spec *parametersv1alpha1.ComponentParameterSpec,
	inputs *parametersv1alpha1.ParameterInputs,
	initialParameters map[string]map[string]*parametersv1alpha1.ParametersInFile,
	override bool,
	ctx context.Context, cli client.Client, fetchTask *Task,
	configmaps map[string]*corev1.ConfigMap,
	configDescs []parametersv1alpha1.ComponentConfigDescription,
	paramsDefs []*parametersv1alpha1.ParametersDefinition) (sets.Set[string], error) {
	if inputs == nil {
		return nil, nil
	}
	if err := validateCustomTemplate(ctx, cli, inputs.Templates); err != nil {
		return nil, err
	}
	classifiedParameters, err := classifyManagedParameterInputs(inputs, fetchTask.ComponentDefObj, configmaps, configDescs, paramsDefs)
	if err != nil {
		return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "%s", err.Error())
	}
	names := sets.New[string]()
	for templateName, paramsInFile := range classifiedParameters {
		configDescriptions := parameters.GetComponentConfigDescriptions(configDescs, templateName)
		if len(configDescriptions) == 0 {
			return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "not found config description for template: %s", templateName)
		}
		item := parameters.GetConfigTemplateItem(spec, templateName)
		if item == nil {
			return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "not found config template item: %s", templateName)
		}
		patch := parameters.DerefMapValues(paramsInFile)
		initial := parameters.DerefMapValues(initialParameters[templateName])
		if _, err := parameters.DoMerge(resolveBaseData(configmaps[templateName], paramsInFile), patch, initial, paramsDefs, configDescriptions); err != nil {
			return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "%s", err.Error())
		}
		mergeItemParameters(item, patch)
		names.Insert(templateName)
	}
	for templateName, templateExtension := range inputs.Templates {
		item := parameters.GetConfigTemplateItem(spec, templateName)
		if item == nil {
			return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "not found config template item: %s", templateName)
		}
		if override || item.CustomTemplates == nil {
			item.CustomTemplates = templateExtension.DeepCopy()
		}
		names.Insert(templateName)
	}
	if err := applyUnmanagedParameterUpdates(spec, inputs.UnmanagedUpdates, override, configDescs, nil); err != nil {
		return nil, err
	}
	for _, update := range inputs.UnmanagedUpdates {
		if len(update.Updates) > 0 {
			names.Insert(update.Template)
		}
	}
	return names, nil
}

func instanceParameterItems(taskCtx *taskContext, resource *Task, instance *appsv1.InstanceTemplate,
	inputs *parametersv1alpha1.ParameterInputs) ([]parametersv1alpha1.ConfigTemplateItemDetail, *taskContext, error) {
	if inputs == nil {
		return nil, taskCtx, nil
	}
	cp := taskCtx.componentParameter
	configmaps, err := resolveComponentRefConfigMap(taskCtx.ctx, resource.Client, cp.Namespace, cp.Spec.ClusterName, cp.Spec.ComponentName)
	if err != nil {
		return nil, nil, err
	}
	spec := cp.Spec.DeepCopy()
	names, err := applyParameterInputs(spec, inputs, taskCtx.initialParameters, true,
		taskCtx.ctx, resource.Client, resource, configmaps, taskCtx.configDescs, taskCtx.paramsDefs)
	if err != nil {
		return nil, nil, err
	}
	items := make([]parametersv1alpha1.ConfigTemplateItemDetail, 0, len(names))
	for _, name := range sets.List(names) {
		item := parameters.GetConfigTemplateItem(spec, name)
		if item == nil || item.ConfigSpec == nil || !slices.ContainsFunc(taskCtx.component.FileTemplates, func(tpl component.SynthesizedFileTemplate) bool {
			return tpl.Config && tpl.Name == name && ptr.Deref(tpl.ExternalManaged, false) && tpl.VolumeName != ""
		}) {
			return nil, nil, fmt.Errorf("config %q must be an externally managed, mounted Component config", name)
		}
		shared := parameters.GetConfigTemplateItem(&cp.Spec, name)
		for file := range item.ConfigFileParams {
			if slices.ContainsFunc(inputs.UnmanagedUpdates, func(update parametersv1alpha1.UnmanagedParameterUpdate) bool {
				return update.Template == name && update.File == file && len(update.Updates) > 0
			}) {
				params := item.ConfigFileParams[file]
				params.UnmanagedUpdates = slices.Concat(shared.ConfigFileParams[file].UnmanagedUpdates, params.UnmanagedUpdates)
				item.ConfigFileParams[file] = params
			}
		}
		items = append(items, *item)
	}

	scopedCtx := *taskCtx
	if instance.Resources != nil || len(instance.VolumeClaimTemplates) > 0 ||
		(instance.ServiceVersion != "" && instance.ServiceVersion != taskCtx.component.ServiceVersion) {
		synthesizedComp := *taskCtx.component
		if instance.Resources != nil && len(synthesizedComp.PodSpec.Containers) > 0 {
			synthesizedComp.PodSpec = synthesizedComp.PodSpec.DeepCopy()
			resources := &synthesizedComp.PodSpec.Containers[0].Resources
			mergeInstanceResources(resources, instance.Resources)
			synthesizedComp.Resources = *resources
		}
		if len(instance.VolumeClaimTemplates) > 0 {
			claims := intctrlutil.ToCoreV1PVCTs(instance.VolumeClaimTemplates)
			synthesizedComp.VolumeClaimTemplates = slices.Clone(synthesizedComp.VolumeClaimTemplates)
			intctrlutil.MergeList(&claims, &synthesizedComp.VolumeClaimTemplates,
				func(claim corev1.PersistentVolumeClaimTemplate) func(corev1.PersistentVolumeClaimTemplate) bool {
					return func(existing corev1.PersistentVolumeClaimTemplate) bool {
						return existing.Name == claim.Name
					}
				})
		}
		vars := slices.Concat(resource.ComponentDefObj.Spec.Vars, taskCtx.component.SidecarVars)
		if len(vars) > 0 {
			instanceVars, err := component.ResolveInstanceTemplateVars(taskCtx.ctx, resource.Client, taskCtx.component, vars, instance)
			if err != nil {
				return nil, nil, err
			}
			synthesizedComp.TemplateVars = make(map[string]string, len(taskCtx.component.TemplateVars)+len(instanceVars))
			maps.Copy(synthesizedComp.TemplateVars, taskCtx.component.TemplateVars)
			maps.Copy(synthesizedComp.TemplateVars, instanceVars)
		}
		scopedCtx.component = &synthesizedComp
	}
	return items, &scopedCtx, nil
}

func mergeInstanceResources(resources, overrides *corev1.ResourceRequirements) {
	// The workload applies CPU and memory overrides to the first container.
	merge := func(dst *corev1.ResourceList, src corev1.ResourceList) {
		for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
			if quantity, ok := src[name]; ok {
				if *dst == nil {
					*dst = make(corev1.ResourceList)
				}
				(*dst)[name] = quantity.DeepCopy()
			}
		}
	}
	merge(&resources.Requests, overrides.Requests)
	merge(&resources.Limits, overrides.Limits)
}

func classifyManagedParameterInputs(inputs *parametersv1alpha1.ParameterInputs,
	compDef *appsv1.ComponentDefinition,
	configmaps map[string]*corev1.ConfigMap,
	configDescs []parametersv1alpha1.ComponentConfigDescription,
	paramsDefs []*parametersv1alpha1.ParametersDefinition) (map[string]map[string]*parametersv1alpha1.ParametersInFile, error) {
	managedInputs, err := normalizeManagedParameterInputs(inputs)
	if err != nil {
		return nil, err
	}
	return parameters.ClassifyComponentParameters(parametersv1alpha1.ComponentParameters(managedInputs),
		paramsDefs, compDef.Spec.Configs, configmaps, configDescs)
}

func normalizeManagedParameterInputs(inputs *parametersv1alpha1.ParameterInputs) (map[string]*string, error) {
	if inputs == nil {
		return nil, nil
	}
	if len(inputs.Assignments) == 0 && len(inputs.Updates) == 0 {
		return nil, nil
	}
	normalized := make(map[string]*string, len(inputs.Assignments)+len(inputs.Updates))
	maps.Copy(normalized, inputs.Assignments)
	for _, update := range inputs.Updates {
		switch update.Type {
		case parametersv1alpha1.ParameterUpdateSet:
			if update.Value == nil {
				return nil, fmt.Errorf("parameter update %q with type %q requires a value", update.Key, update.Type)
			}
		case parametersv1alpha1.ParameterUpdateRemove:
			update.Value = nil
		default:
			return nil, fmt.Errorf("unsupported parameter update type %q for key %q", update.Type, update.Key)
		}
		parameterscore.DeleteParameterField(normalized, update.Key)
		normalized[update.Key] = update.Value
	}
	return normalized, nil
}

func applyUnmanagedParameterUpdates(spec *parametersv1alpha1.ComponentParameterSpec,
	updates []parametersv1alpha1.UnmanagedParameterUpdate, override bool,
	configDescs []parametersv1alpha1.ComponentConfigDescription,
	_ []*parametersv1alpha1.ParametersDefinition) error {
	if len(updates) == 0 {
		return nil
	}
	for _, update := range updates {
		if len(update.Updates) == 0 {
			continue
		}
		item := parameters.GetConfigTemplateItem(spec, update.Template)
		if item == nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "not found config template item: %s", update.Template)
		}
		templateConfigDescs := parameters.GetComponentConfigDescriptions(configDescs, update.Template)
		if len(templateConfigDescs) == 0 {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "not found config description for template: %s", update.Template)
		}
		fileConfig := parameters.GetComponentConfigDescription(templateConfigDescs, update.File)
		if fileConfig == nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "not found config description for file: %s/%s", update.Template, update.File)
		}
		if err := validateUnmanagedSectionUpdates(update.Updates, fileConfig.FileFormatConfig); err != nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "%s", err.Error())
		}
		mergeUnmanagedFileUpdates(item, update.File, update.Updates, override)
	}
	return nil
}

func validateUnmanagedSectionUpdates(updates []parametersv1alpha1.UnmanagedParameterSectionUpdate, base *parametersv1alpha1.FileFormatConfig) error {
	for _, sectionUpdate := range updates {
		if sectionUpdate.Section != nil {
			if base == nil {
				return fmt.Errorf("section is not supported without file format configuration")
			}
			if base.Format != parametersv1alpha1.Ini {
				return fmt.Errorf("section is only supported for ini unmanaged updates")
			}
		}
		if len(sectionUpdate.Updates) == 0 {
			continue
		}
		if _, err := normalizeUnmanagedParameterUpdates(sectionUpdate.Updates); err != nil {
			return err
		}
	}
	return nil
}

func normalizeUnmanagedParameterUpdates(updates []parametersv1alpha1.ParameterUpdate) (map[string]*string, error) {
	normalized := make(map[string]*string, len(updates))
	for _, update := range updates {
		switch update.Type {
		case parametersv1alpha1.ParameterUpdateSet:
			if update.Value == nil {
				return nil, fmt.Errorf("unmanaged parameter update %q with type %q requires a value", update.Key, update.Type)
			}
			normalized[update.Key] = update.Value
		case parametersv1alpha1.ParameterUpdateRemove:
			normalized[update.Key] = nil
		default:
			return nil, fmt.Errorf("unsupported unmanaged parameter update type %q for key %q", update.Type, update.Key)
		}
	}
	return normalized, nil
}

func mergeUnmanagedFileUpdates(item *parametersv1alpha1.ConfigTemplateItemDetail, file string, updates []parametersv1alpha1.UnmanagedParameterSectionUpdate, override bool) {
	if item.ConfigFileParams == nil {
		item.ConfigFileParams = map[string]parametersv1alpha1.ParametersInFile{}
	}
	merged := item.ConfigFileParams[file]
	if len(merged.UnmanagedUpdates) != 0 && !override {
		return
	}
	merged.UnmanagedUpdates = slices.Clone(updates)
	item.ConfigFileParams[file] = merged
}

func instanceParameterConfigMapName(compParam *parametersv1alpha1.ComponentParameter, instance, config string) string {
	return parameterscore.GetComponentCfgName(compParam.Spec.ClusterName, compParam.Spec.ComponentName, instance+"-"+config)
}

func resolveComponentRefConfigMap(ctx context.Context, cli client.Client, namespace, clusterName, componentName string) (map[string]*corev1.ConfigMap, error) {
	configMapList := &corev1.ConfigMapList{}
	if err := cli.List(ctx, configMapList,
		client.InNamespace(namespace),
		client.MatchingLabels(constant.GetCompLabels(clusterName, componentName)),
		client.HasLabels([]string{
			constant.AppInstanceLabelKey,
			constant.KBAppComponentLabelKey,
			constant.CMConfigurationTemplateNameLabelKey,
			constant.CMConfigurationTypeLabelKey,
			constant.CMConfigurationSpecProviderLabelKey,
		}),
	); err != nil {
		return nil, err
	}
	configmaps := make(map[string]*corev1.ConfigMap, len(configMapList.Items))
	for i := range configMapList.Items {
		item := &configMapList.Items[i]
		if item.Labels[constant.KBAppInstanceTemplateLabelKey] == "" {
			configmaps[item.Labels[constant.CMConfigurationSpecProviderLabelKey]] = item
		}
	}
	return configmaps, nil
}

func hasManagedParameterOverlays(spec *parametersv1alpha1.ComponentParameterSpec) bool {
	for _, item := range spec.ConfigItemDetails {
		for _, file := range item.ConfigFileParams {
			if len(file.Parameters) > 0 {
				return true
			}
		}
	}
	return false
}

func clearManagedParameterOverlays(spec *parametersv1alpha1.ComponentParameterSpec) {
	for i := range spec.ConfigItemDetails {
		item := &spec.ConfigItemDetails[i]
		for file, params := range item.ConfigFileParams {
			if params.Content == nil && len(params.UnmanagedUpdates) == 0 {
				delete(item.ConfigFileParams, file)
				continue
			}
			params.Parameters = nil
			item.ConfigFileParams[file] = params
		}
		if len(item.ConfigFileParams) == 0 {
			item.ConfigFileParams = nil
		}
	}
}

func mergeItemParameters(item *parametersv1alpha1.ConfigTemplateItemDetail, updatedParameters map[string]parametersv1alpha1.ParametersInFile) {
	if item.ConfigFileParams == nil {
		item.ConfigFileParams = make(map[string]parametersv1alpha1.ParametersInFile, len(updatedParameters))
	}
	for key, parametersInFile := range updatedParameters {
		merged := item.ConfigFileParams[key]
		if parametersInFile.Content != nil {
			merged.Content = parametersInFile.Content
		}
		encoded := parameters.EncodeParameterOverlay(parametersInFile.Parameters)
		if merged.Parameters == nil {
			merged.Parameters = encoded
		} else {
			for key := range encoded {
				parameterscore.DeleteParameterField(merged.Parameters, key)
			}
			maps.Copy(merged.Parameters, encoded)
		}
		item.ConfigFileParams[key] = merged
	}
}

func resolveBaseData(configmap *corev1.ConfigMap, updatedParameters map[string]*parametersv1alpha1.ParametersInFile) map[string]string {
	baseData := make(map[string]string, len(updatedParameters))
	for key := range updatedParameters {
		if configmap != nil {
			baseData[key] = configmap.Data[key]
			continue
		}
		baseData[key] = ""
	}
	return baseData
}

type Task struct {
	parameters.ResourceFetcher[Task]

	Status *parametersv1alpha1.ConfigTemplateItemDetailStatus
	Name   string

	Do func(resource *Task, taskCtx *taskContext, revision string) error
}

type taskContext struct {
	componentParameter *parametersv1alpha1.ComponentParameter
	configDescs        []parametersv1alpha1.ComponentConfigDescription
	ctx                context.Context
	component          *component.SynthesizedComponent
	paramsDefs         []*parametersv1alpha1.ParametersDefinition
	initialParameters  map[string]map[string]*parametersv1alpha1.ParametersInFile
}

func newTaskContext(ctx context.Context, cli client.Client, componentParameter *parametersv1alpha1.ComponentParameter, fetchTask *Task) (*taskContext, error) {
	// build synthesized component for the component
	cmpd := fetchTask.ComponentDefObj
	synthesizedComp, err := component.BuildSynthesizedComponent(ctx, cli, cmpd, fetchTask.ComponentObj)
	if err == nil {
		err = buildTemplateVars(ctx, cli, fetchTask.ComponentDefObj, synthesizedComp)
	}
	if err != nil {
		return nil, err
	}

	configDescs, paramsDefs, err := parameters.ResolveCmpdParametersDefs(ctx, cli, cmpd)
	if err != nil {
		return nil, err
	}
	initialParameters, err := resolveInitialManagedParameters(ctx, cli, componentParameter, cmpd, configDescs, paramsDefs)
	if err != nil {
		return nil, err
	}

	return &taskContext{ctx: ctx,
		componentParameter: componentParameter,
		configDescs:        configDescs,
		component:          synthesizedComp,
		paramsDefs:         paramsDefs,
		initialParameters:  initialParameters,
	}, nil
}

func resolveInitialManagedParameters(ctx context.Context, cli client.Client,
	componentParameter *parametersv1alpha1.ComponentParameter,
	compDef *appsv1.ComponentDefinition,
	configDescs []parametersv1alpha1.ComponentConfigDescription,
	paramsDefs []*parametersv1alpha1.ParametersDefinition) (map[string]map[string]*parametersv1alpha1.ParametersInFile, error) {
	initial := componentParameter.Spec.Initial
	if initial == nil || (len(initial.Assignments) == 0 && len(initial.Updates) == 0) {
		return nil, nil
	}
	configmaps, err := resolveComponentRefConfigMap(ctx, cli, componentParameter.Namespace, componentParameter.Spec.ClusterName, componentParameter.Spec.ComponentName)
	if err != nil {
		return nil, err
	}
	return classifyManagedParameterInputs(initial, compDef, configmaps, configDescs, paramsDefs)
}

func buildTemplateVars(ctx context.Context, cli client.Reader,
	compDef *appsv1.ComponentDefinition, synthesizedComp *component.SynthesizedComponent) error {
	if compDef != nil && len(compDef.Spec.Vars) > 0 {
		templateVars, _, err := component.ResolveTemplateNEnvVars(ctx, cli, synthesizedComp, compDef.Spec.Vars)
		if err != nil {
			return err
		}
		synthesizedComp.TemplateVars = templateVars
	}
	return nil
}

func generateReconcileTasks(reqCtx intctrlutil.RequestCtx,
	componentParameter *parametersv1alpha1.ComponentParameter, compGeneration int64) []Task {
	tasks := make([]Task, 0, len(componentParameter.Spec.ConfigItemDetails))
	for _, item := range componentParameter.Spec.ConfigItemDetails {
		if status := fromItemStatus(reqCtx, &componentParameter.Status, item, componentParameter.GetGeneration()); status != nil {
			tasks = append(tasks, newTask(item, status, compGeneration))
		}
	}
	return tasks
}

func fromItemStatus(ctx intctrlutil.RequestCtx, status *parametersv1alpha1.ComponentParameterStatus, item parametersv1alpha1.ConfigTemplateItemDetail, generation int64) *parametersv1alpha1.ConfigTemplateItemDetailStatus {
	if item.ConfigSpec == nil {
		ctx.Log.V(1).WithName(item.Name).Info(fmt.Sprintf("configuration is creating and pass: %s", item.Name))
		return nil
	}
	itemStatus := parameters.GetItemStatus(status, item.Name)
	if itemStatus == nil || itemStatus.Phase == "" {
		ctx.Log.WithName(item.Name).Info(fmt.Sprintf("ComponentParameters cr is creating: %v", item))
		status.ConfigurationItemStatus = append(status.ConfigurationItemStatus, parametersv1alpha1.ConfigTemplateItemDetailStatus{
			Name:           item.Name,
			Phase:          parametersv1alpha1.CInitPhase,
			UpdateRevision: strconv.FormatInt(generation, 10),
		})
		itemStatus = parameters.GetItemStatus(status, item.Name)
	}
	if !isReconcileStatus(itemStatus.Phase) {
		ctx.Log.V(1).WithName(item.Name).Info(fmt.Sprintf("configuration cr is creating or deleting and pass: %v", itemStatus))
		return nil
	}
	return itemStatus
}

func isReconcileStatus(phase parametersv1alpha1.ParameterPhase) bool {
	return phase != "" &&
		phase != parametersv1alpha1.CCreatingPhase &&
		phase != parametersv1alpha1.CDeletingPhase
}

func newTask(item parametersv1alpha1.ConfigTemplateItemDetail,
	status *parametersv1alpha1.ConfigTemplateItemDetailStatus, compGeneration int64) Task {
	return Task{
		Name: item.Name,
		Do: func(resource *Task, taskCtx *taskContext, revision string) error {
			if item.ConfigSpec == nil {
				return parameterscore.MakeError("not found config spec: %s", item.Name)
			}
			if err := resource.ConfigMap(item.Name).Complete(); err != nil {
				if apierrors.IsNotFound(err) {
					return syncImpl(taskCtx, resource, item, status, revision, nil)
				}
				return err
			}
			// Do reconcile for config template
			configMap := resource.ConfigMapObj
			switch parameters.GetUpdatedParametersReconciledPhase(configMap, item, status, compGeneration) {
			default:
				return syncStatus(configMap, status)
			case parametersv1alpha1.CInitPhase,
				parametersv1alpha1.CPendingPhase,
				parametersv1alpha1.CMergeFailedPhase:
				return syncImpl(taskCtx, resource, item, status, revision, configMap)
			case parametersv1alpha1.CCreatingPhase:
				return nil
			}
		},
		Status: status,
	}
}

func syncImpl(taskCtx *taskContext,
	fetcher *Task,
	item parametersv1alpha1.ConfigTemplateItemDetail,
	status *parametersv1alpha1.ConfigTemplateItemDetailStatus,
	revision string,
	configMap *corev1.ConfigMap) (err error) {
	if parameters.IsApplyUpdatedParameters(configMap, item, fetcher.ComponentObj.Generation) {
		return syncStatus(configMap, status)
	}

	failStatus := func(err error) error {
		status.Message = pointer.String(err.Error())
		status.Phase = parametersv1alpha1.CMergeFailedPhase
		return err
	}

	updatedConfig, err := renderParameterConfig(taskCtx, fetcher, item)
	if err != nil {
		return failStatus(err)
	}
	if err = mergeAndApplyConfig(fetcher.ResourceCtx, updatedConfig, configMap, fetcher.ComponentParameterObj, item, fetcher.ComponentObj.Generation, revision); err != nil {
		return failStatus(err)
	}

	status.Message = nil
	status.Phase = parametersv1alpha1.CMergedPhase
	status.UpdateRevision = revision
	return nil
}

func reconcileInstanceParameterConfig(taskCtx *taskContext, resource *Task, its *workloads.InstanceSet,
	instance *appsv1.InstanceTemplate, item parametersv1alpha1.ConfigTemplateItemDetail, owned map[string]*corev1.ConfigMap,
	previous []parametersv1alpha1.ConfigTemplateItemDetailStatus) parametersv1alpha1.ConfigTemplateItemDetailStatus {
	cp := taskCtx.componentParameter
	result := parametersv1alpha1.ConfigTemplateItemDetailStatus{
		Name: item.Name, Phase: parametersv1alpha1.CRunningPhase, UpdateRevision: strconv.FormatInt(cp.Generation, 10),
	}
	if prior := findConfigItemStatus(previous, item.Name); prior != nil {
		result.LastDoneRevision = prior.LastDoneRevision
	}
	fail := func(err error) parametersv1alpha1.ConfigTemplateItemDetailStatus {
		result.Phase = parametersv1alpha1.CMergeFailedPhase
		if apierrors.IsNotFound(err) || apierrors.IsConflict(err) || apierrors.IsTimeout(err) {
			result.Phase = parametersv1alpha1.CRunningPhase
		}
		result.Message = ptr.To(err.Error())
		return result
	}
	name := instanceParameterConfigMapName(cp, instance.Name, item.Name)
	observed := owned[name]
	if observed != nil && (observed.Labels[constant.KBAppInstanceTemplateLabelKey] != instance.Name ||
		observed.Labels[constant.CMConfigurationSpecProviderLabelKey] != item.Name) {
		return fail(fmt.Errorf("configuration map %q belongs to another configuration", name))
	}
	index := slices.IndexFunc(instance.Configs, func(config appsv1.ClusterComponentConfig) bool { return ptr.Deref(config.Name, "") == item.Name })
	if index != -1 {
		source := instance.Configs[index].ConfigMap
		if source == nil || source.Name != name {
			return fail(fmt.Errorf("instance template %q defines a source for config %q", instance.Name, item.Name))
		}
	}
	if !parameters.IsApplyUpdatedParameters(observed, item, resource.ComponentObj.Generation) {
		rendered, err := renderParameterConfig(taskCtx, resource, item)
		if err != nil {
			return fail(err)
		}
		rendered.Name = name
		rendered.Labels[constant.KBAppInstanceTemplateLabelKey] = instance.Name
		if err := mergeAndApplyConfig(resource.ResourceCtx, rendered, observed, cp, item, resource.ComponentObj.Generation, result.UpdateRevision); err != nil {
			return fail(err)
		}
		observed = &corev1.ConfigMap{}
		if err := resource.Client.Get(taskCtx.ctx, client.ObjectKey{Namespace: cp.Namespace, Name: name}, observed); err != nil {
			return result
		}
		owned[name] = observed
	}
	hash := computeTargetConfigHash(nil, observed.Data)
	if index == -1 {
		instance.Configs = append(instance.Configs, appsv1.ClusterComponentConfig{
			Name: ptr.To(item.Name), ExternalManaged: ptr.To(true), ConfigHash: hash,
			ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{
				ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: name}},
			},
		})
		return result
	}

	if revision := observed.Annotations[constant.ConfigurationRevision]; revision != "" {
		result.UpdateRevision = revision
	}
	lastDoneRevision := result.LastDoneRevision
	if err := syncStatus(observed, &result); err != nil {
		return fail(err)
	}
	result.LastDoneRevision = lastDoneRevision
	if parameters.IsFailedPhase(result.Phase) {
		return result
	}
	if ptr.Deref(instance.Replicas, 1) == 0 && ptr.Equal(instance.Configs[index].ConfigHash, hash) {
		result.Phase = parametersv1alpha1.CFinishedPhase
		result.LastDoneRevision = result.UpdateRevision
		return result
	}
	apply := reconfigure.ConfigTargetStatus(reconfigure.Context{
		InstanceTemplateName: instance.Name, ConfigTemplate: *item.ConfigSpec, ConfigMapName: name, ConfigHash: hash, ITS: its,
	})
	if apply.Status == reconfigure.StatusNone && parameters.IsParameterFinished(result.Phase) {
		result.LastDoneRevision = result.UpdateRevision
		return result
	}
	result.Phase = parametersv1alpha1.CRunningPhase
	return result
}

func renderParameterConfig(taskCtx *taskContext, fetcher *Task, item parametersv1alpha1.ConfigTemplateItemDetail) (*corev1.ConfigMap, error) {
	reconcileCtx := &render.ReconcileCtx{
		ResourceCtx:          fetcher.ResourceCtx,
		Cluster:              fetcher.ClusterObj,
		Component:            fetcher.ComponentObj,
		SynthesizedComponent: taskCtx.component,
		PodSpec:              taskCtx.component.PodSpec,
	}
	base, err := parameters.RerenderParametersTemplate(reconcileCtx, item, taskCtx.configDescs, taskCtx.paramsDefs)
	if err != nil || len(item.ConfigFileParams) == 0 {
		return base, err
	}
	initial := parameters.DerefMapValues(taskCtx.initialParameters[item.Name])
	return parameters.ApplyParameters(item, base, initial, taskCtx.configDescs, taskCtx.paramsDefs)
}

func mergeAndApplyConfig(resourceCtx *render.ResourceCtx, expected, running *corev1.ConfigMap, owner client.Object,
	item parametersv1alpha1.ConfigTemplateItemDetail, compGeneration int64, revision string) error {
	fn := updateReconcileObject(item, owner, compGeneration, revision)
	switch {
	case expected == nil: // not update
		return update(resourceCtx.Context, resourceCtx.Client, running, running, fn)
	case running == nil: // cm been deleted
		return create(resourceCtx.Context, resourceCtx.Client, expected, fn)
	default:
		return update(resourceCtx.Context, resourceCtx.Client, running, running, mergedConfigmap(expected, fn))
	}
}

func mergedConfigmap(expected *corev1.ConfigMap, setter func(*corev1.ConfigMap) error) func(*corev1.ConfigMap) error {
	return func(cmObj *corev1.ConfigMap) error {
		cmObj.Data = expected.Data
		cmObj.Labels = intctrlutil.MergeMetadataMaps(expected.Labels, cmObj.Labels)
		cmObj.Annotations = intctrlutil.MergeMetadataMaps(expected.Annotations, cmObj.Annotations)
		return setter(cmObj)
	}
}

func update(ctx context.Context, cli client.Client, expected, origin *corev1.ConfigMap, setter func(*corev1.ConfigMap) error) error {
	objectDeep := expected.DeepCopy()
	if err := setter(objectDeep); err != nil {
		return err
	}
	if reflect.DeepEqual(objectDeep.Data, origin.Data) &&
		reflect.DeepEqual(objectDeep.Annotations, origin.Annotations) &&
		reflect.DeepEqual(objectDeep.Labels, origin.Labels) &&
		reflect.DeepEqual(objectDeep.Finalizers, origin.Finalizers) &&
		reflect.DeepEqual(objectDeep.OwnerReferences, origin.OwnerReferences) {
		return nil
	}
	return cli.Patch(ctx, objectDeep, client.MergeFrom(origin))
}

func create(ctx context.Context, cli client.Client, expected *corev1.ConfigMap, setter func(*corev1.ConfigMap) error) error {
	if err := setter(expected); err != nil {
		return err
	}
	return cli.Create(ctx, expected)
}

func updateReconcileObject(item parametersv1alpha1.ConfigTemplateItemDetail,
	owner client.Object, compGeneration int64, revision string) func(*corev1.ConfigMap) error {
	return func(cmObj *corev1.ConfigMap) error {
		if !controllerutil.ContainsFinalizer(cmObj, constant.ConfigFinalizerName) {
			controllerutil.AddFinalizer(cmObj, constant.ConfigFinalizerName)
		}
		if !model.IsOwnerOf(owner, cmObj) {
			if err := intctrlutil.SetControllerReference(owner, cmObj); err != nil {
				return err
			}
		}
		return updateConfigLabels(cmObj, item, compGeneration, revision)
	}
}

func updateConfigLabels(obj *corev1.ConfigMap,
	item parametersv1alpha1.ConfigTemplateItemDetail, compGeneration int64, revision string) error {
	if obj.Annotations == nil {
		obj.Annotations = make(map[string]string)
	}
	b, err := json.Marshal(&item)
	if err != nil {
		return err
	}
	obj.Annotations[constant.ConfigAppliedVersionAnnotationKey] = string(b)
	obj.Annotations[constant.ParametersAppliedComponentGenerationKey] = strconv.FormatInt(compGeneration, 10)
	obj.Annotations[constant.ConfigurationRevision] = revision

	if obj.Labels == nil {
		obj.Labels = make(map[string]string)
	}
	hash, _ := intctrlutil.ComputeHash(obj.Data)
	obj.Labels[constant.CMInsConfigurationHashLabelKey] = hash
	obj.Labels[constant.CMConfigurationSpecProviderLabelKey] = item.Name
	obj.Labels[constant.CMConfigurationTemplateNameLabelKey] = item.ConfigSpec.Template
	return nil
}

func syncStatus(configMap *corev1.ConfigMap, status *parametersv1alpha1.ConfigTemplateItemDetailStatus) (err error) {
	annotations := configMap.GetAnnotations()
	// status.CurrentRevision = GetCurrentRevision(annotations)
	revisions := retrieveRevision(annotations)
	if len(revisions) == 0 {
		return
	}

	for i := 0; i < len(revisions); i++ {
		updateRevision(revisions[i], status)
		updateLastDoneRevision(revisions[i], status)
	}

	return
}

func updateLastDoneRevision(revision configurationRevision, status *parametersv1alpha1.ConfigTemplateItemDetailStatus) {
	if revision.phase == parametersv1alpha1.CFinishedPhase {
		status.LastDoneRevision = strconv.FormatInt(revision.revision, 10)
	}
}

func updateRevision(revision configurationRevision, status *parametersv1alpha1.ConfigTemplateItemDetailStatus) {
	if revision.strRevision == status.UpdateRevision {
		status.Phase = revision.phase
		status.ReconcileDetail = &parametersv1alpha1.ReconcileDetail{
			CurrentRevision: revision.strRevision,
			Policy:          revision.result.Policy,
			SucceedCount:    revision.result.SucceedCount,
			ExpectedCount:   revision.result.ExpectedCount,
			ExecResult:      revision.result.ExecResult,
			ErrMessage:      revision.result.Message,
		}
	}
}

func prepareReconcileTask(reqCtx intctrlutil.RequestCtx, cli client.Client, componentParameter *parametersv1alpha1.ComponentParameter) (*Task, error) {
	fetcherTask := &Task{}
	err := fetcherTask.Init(&render.ResourceCtx{
		Context:       reqCtx.Ctx,
		Client:        cli,
		Namespace:     componentParameter.Namespace,
		ClusterName:   componentParameter.Spec.ClusterName,
		ComponentName: componentParameter.Spec.ComponentName,
	}, fetcherTask).Cluster().
		Component().
		ComponentDefinition().
		ComponentSpec().
		Complete()
	fetcherTask.ComponentParameterObj = componentParameter
	return fetcherTask, err
}
