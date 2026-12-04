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
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strconv"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/controllers/parameters/reconfigure"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
)

func instanceParameterConfigMapName(compParam *parametersv1alpha1.ComponentParameter, instance, config string) string {
	return parameterscore.GetComponentCfgName(compParam.Spec.ClusterName, compParam.Spec.ComponentName, instance+"-"+config)
}

func parameterInstanceStatus(compParam *parametersv1alpha1.ComponentParameter, name string) *parametersv1alpha1.InstanceTemplateParameterStatus {
	index := slices.IndexFunc(compParam.Status.Instances, func(item parametersv1alpha1.InstanceTemplateParameterStatus) bool {
		return item.Name == name
	})
	if index == -1 {
		return nil
	}
	return &compParam.Status.Instances[index]
}

func (r *ComponentParameterReconciler) reconcileInstanceParameters(taskCtx *taskContext, resource *Task) (bool, error) {
	ctx := taskCtx.ctx
	compParam := taskCtx.componentParameter
	original := compParam.DeepCopy()
	for _, instance := range compParam.Spec.Instances {
		if parameterInstanceStatus(compParam, instance.Name) == nil {
			compParam.Status.Instances = append(compParam.Status.Instances, parametersv1alpha1.InstanceTemplateParameterStatus{
				Name: instance.Name, Phase: parametersv1alpha1.CPendingPhase,
			})
		}
	}
	// A status entry survives withdrawal or interruption after publishing the scoped ConfigMap.
	if len(compParam.Status.Instances) != len(original.Status.Instances) {
		r.updateCompParamStatus(&compParam.Status, nil, compParam.Generation)
		return true, r.Client.Status().Patch(ctx, compParam, client.MergeFrom(original))
	}

	cms := &corev1.ConfigMapList{}
	if err := r.List(ctx, cms, client.InNamespace(compParam.Namespace),
		client.MatchingLabels(constant.GetCompLabels(compParam.Spec.ClusterName, compParam.Spec.ComponentName)),
		client.HasLabels{constant.KBAppInstanceTemplateLabelKey, constant.CMConfigurationSpecProviderLabelKey}); err != nil {
		return false, err
	}
	owned := map[string]*corev1.ConfigMap{}
	for i := range cms.Items {
		cm := &cms.Items[i]
		if model.IsOwnerOf(compParam, cm) {
			owned[cm.Name] = cm
		}
	}

	its := &workloads.InstanceSet{}
	key := client.ObjectKey{Namespace: compParam.Namespace, Name: constant.GenerateWorkloadNamePattern(compParam.Spec.ClusterName, compParam.Spec.ComponentName)}
	if err := r.Get(ctx, key, its); err != nil {
		if !apierrors.IsNotFound(err) {
			return false, err
		}
		its = nil
	}

	cluster := resource.ClusterObj.DeepCopy()
	componentSpec := cluster.Spec.GetComponentByName(compParam.Spec.ComponentName)
	retained, requested := sets.New[string](), sets.New[string]()
	wait := false
	for _, override := range compParam.Spec.Instances {
		requested.Insert(override.Name)
		status := parameterInstanceStatus(compParam, override.Name)
		if componentSpec == nil {
			setInstanceParameterStatus(status, compParam.Generation, parametersv1alpha1.CMergeFailedPhase, "InvalidTarget",
				"instance template parameters require a component declared in spec.componentSpecs")
			continue
		}
		index := slices.IndexFunc(componentSpec.Instances, func(instance appsv1.InstanceTemplate) bool { return instance.Name == override.Name })
		if index == -1 {
			setInstanceParameterStatus(status, compParam.Generation, parametersv1alpha1.CMergeFailedPhase, "InvalidTarget",
				fmt.Sprintf("instance template %q is not defined for this component", override.Name))
			continue
		}
		instance := &componentSpec.Instances[index]
		items, scopedCtx, err := instanceParameterItems(taskCtx, resource, instance, override.Desired)
		if err != nil {
			if apierrors.IsNotFound(err) || apierrors.IsTimeout(err) {
				setInstanceParameterStatus(status, compParam.Generation, parametersv1alpha1.CRunningPhase, "DependencyNotReady", err.Error())
				wait = true
			} else {
				setInstanceParameterStatus(status, compParam.Generation, parametersv1alpha1.CMergeFailedPhase, "InvalidInput", err.Error())
			}
			for name, cm := range owned {
				if cm.Labels[constant.KBAppInstanceTemplateLabelKey] == override.Name {
					retained.Insert(name)
				}
			}
			continue
		}

		setInstanceParameterStatus(status, compParam.Generation, parametersv1alpha1.CFinishedPhase, "ValidInputs", "")
		for _, item := range items {
			retained.Insert(instanceParameterConfigMapName(compParam, instance.Name, item.Name))
			itemStatus := reconcileInstanceParameterConfig(scopedCtx, resource, its, instance, item, owned, status.ConfigurationItemStatus)
			upsertInstanceParameterConfigStatus(status, itemStatus)
			if parameters.IsFailedPhase(itemStatus.Phase) {
				status.Phase = itemStatus.Phase
			} else if !parameters.IsParameterFinished(itemStatus.Phase) {
				wait = true
				if !parameters.IsFailedPhase(status.Phase) {
					status.Phase = parametersv1alpha1.CRunningPhase
				}
			}
		}
	}

	for name, cm := range owned {
		if retained.Has(name) {
			continue
		}
		scope := cm.Labels[constant.KBAppInstanceTemplateLabelKey]
		config := cm.Labels[constant.CMConfigurationSpecProviderLabelKey]
		if componentSpec != nil {
			for i := range componentSpec.Instances {
				instance := &componentSpec.Instances[i]
				if instance.Name == scope {
					instance.Configs = slices.DeleteFunc(instance.Configs, func(cfg appsv1.ClusterComponentConfig) bool {
						return ptr.Deref(cfg.Name, "") == config && cfg.ConfigMap != nil && cfg.ConfigMap.Name == name
					})
					break
				}
			}
		}
		instances := resource.ComponentObj.Spec.Instances
		targetExists := slices.ContainsFunc(instances, func(instance appsv1.InstanceTemplate) bool { return instance.Name == scope })
		if componentReferencesParameterConfig(instances, scope, name) || instanceConfigInUse(its, scope, name, targetExists) {
			wait = true
			requested.Insert(scope)
			if status := parameterInstanceStatus(compParam, scope); status != nil && !parameters.IsFailedPhase(status.Phase) {
				status.Phase = parametersv1alpha1.CRunningPhase
			}
			retained.Insert(name)
			continue
		}
		if err := removeConfigRelatedFinalizer(ctx, r.Client, []corev1.ConfigMap{*cm}); err != nil {
			return false, err
		}
		if err := client.IgnoreNotFound(r.Delete(ctx, cm)); err != nil {
			return false, err
		}
	}
	if !reflect.DeepEqual(cluster.Spec, resource.ClusterObj.Spec) {
		if err := r.Update(ctx, cluster); err != nil {
			return false, err
		}
		wait = true
	}
	compParam.Status.Instances = slices.DeleteFunc(compParam.Status.Instances, func(status parametersv1alpha1.InstanceTemplateParameterStatus) bool {
		return !requested.Has(status.Name)
	})
	for i := range compParam.Status.Instances {
		status := &compParam.Status.Instances[i]
		status.ConfigurationItemStatus = slices.DeleteFunc(status.ConfigurationItemStatus, func(config parametersv1alpha1.ConfigTemplateItemDetailStatus) bool {
			return !retained.Has(instanceParameterConfigMapName(compParam, status.Name, config.Name))
		})
	}
	r.updateCompParamStatus(&compParam.Status, nil, compParam.Generation)
	if reflect.DeepEqual(compParam.Status, original.Status) {
		return wait, nil
	}
	return wait, r.Client.Status().Patch(ctx, compParam, client.MergeFrom(original))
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
		vars := slices.Concat(resource.ComponentDefObj.Spec.Vars, taskCtx.component.SidecarVars)
		if len(vars) > 0 {
			instanceVars, err := component.ResolveInstanceTemplateVars(taskCtx.ctx, resource.Client, taskCtx.component, vars, instance)
			if err != nil {
				return nil, nil, err
			}
			scopedComp := *taskCtx.component
			scopedComp.TemplateVars = make(map[string]string, len(taskCtx.component.TemplateVars)+len(instanceVars))
			maps.Copy(scopedComp.TemplateVars, taskCtx.component.TemplateVars)
			maps.Copy(scopedComp.TemplateVars, instanceVars)
			scopedCtx.component = &scopedComp
		}
	}
	return items, &scopedCtx, nil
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

func setInstanceParameterStatus(status *parametersv1alpha1.InstanceTemplateParameterStatus, generation int64,
	phase parametersv1alpha1.ParameterPhase, reason, message string) {
	status.Phase, status.Message = phase, message
	valid := metav1.ConditionTrue
	if parameters.IsFailedPhase(phase) {
		valid = metav1.ConditionFalse
	} else if reason == "DependencyNotReady" {
		valid = metav1.ConditionUnknown
	}
	meta.SetStatusCondition(&status.Conditions, metav1.Condition{
		Type: "Valid", Status: valid, ObservedGeneration: generation, Reason: reason, Message: message,
	})
}

func upsertInstanceParameterConfigStatus(status *parametersv1alpha1.InstanceTemplateParameterStatus,
	config parametersv1alpha1.ConfigTemplateItemDetailStatus) {
	existing := findConfigItemStatus(status.ConfigurationItemStatus, config.Name)
	if existing == nil {
		status.ConfigurationItemStatus = append(status.ConfigurationItemStatus, config)
		return
	}
	*existing = config
}

func componentReferencesParameterConfig(instances []appsv1.InstanceTemplate, scope, name string) bool {
	for _, instance := range instances {
		if instance.Name == scope {
			return slices.ContainsFunc(instance.Configs, func(config appsv1.ClusterComponentConfig) bool {
				return config.ConfigMap != nil && config.ConfigMap.Name == name
			})
		}
	}
	return false
}

func instanceConfigInUse(its *workloads.InstanceSet, instanceName, configMapName string, targetExists bool) bool {
	if its == nil {
		return false
	}
	for _, instance := range its.Spec.Instances {
		for _, config := range instance.Configs {
			if config.Volume != nil && config.Volume.ConfigMapName == configMapName {
				return true
			}
		}
	}
	if !targetExists && !its.Spec.FlatInstanceOrdinal {
		return false
	}
	condition := meta.FindStatusCondition(its.Status.Conditions, string(workloads.InstanceReady))
	if condition == nil || condition.ObservedGeneration != its.Generation {
		return true
	}
	for _, instance := range its.Status.InstanceStatus {
		if instance.EffectiveDesiredState() == workloads.InstanceDesiredStateActive &&
			(its.Spec.FlatInstanceOrdinal || instance.TemplateName == nil || *instance.TemplateName == instanceName) &&
			!instance.UpToDate && (instance.CurrentRevision == "" || instance.CurrentRevision != instance.UpdateRevision) {
			return true
		}
	}
	return false
}
