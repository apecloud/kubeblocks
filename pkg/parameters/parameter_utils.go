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
	"regexp"
	"slices"
	"strings"

	corev1 "k8s.io/api/core/v1"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/generics"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
	"github.com/apecloud/kubeblocks/pkg/parameters/openapi"
)

func MergeManagedParameterInputs(inputs *parametersv1alpha1.ParameterInputs, patch map[string]*string, resetKeys ...string) *parametersv1alpha1.ParameterInputs {
	if inputs == nil && len(resetKeys) > 0 && len(patch) == 0 {
		return nil
	}
	merged := inputs.DeepCopy()
	if merged == nil {
		merged = &parametersv1alpha1.ParameterInputs{}
	}
	keys := make([]string, 0, len(patch))
	updatedFields := make(map[string]struct{}, len(patch)+len(resetKeys))
	for key := range patch {
		keys = append(keys, key)
		updatedFields[parameterscore.GetValidFieldName(key)] = struct{}{}
		parameterscore.DeleteParameterField(merged.Assignments, key)
	}
	for _, key := range resetKeys {
		updatedFields[parameterscore.GetValidFieldName(key)] = struct{}{}
		parameterscore.DeleteParameterField(merged.Assignments, key)
	}
	updates := merged.Updates[:0]
	for _, update := range merged.Updates {
		if _, touched := updatedFields[parameterscore.GetValidFieldName(update.Key)]; !touched {
			updates = append(updates, update)
		}
	}
	merged.Updates = updates
	slices.Sort(keys)
	for _, key := range keys {
		value := patch[key]
		if value == nil {
			merged.Updates = append(merged.Updates, parametersv1alpha1.ParameterUpdate{Type: parametersv1alpha1.ParameterUpdateRemove, Key: key})
			continue
		}
		if merged.Assignments == nil {
			merged.Assignments = make(map[string]*string)
		}
		copied := *value
		merged.Assignments[key] = &copied
	}
	return merged
}

// SelectManagedParameterInputs copies assignments and ordered updates for the given
// logical field names, preserving the original spelling of each key.
func SelectManagedParameterInputs(inputs *parametersv1alpha1.ParameterInputs, fields map[string]bool) *parametersv1alpha1.ParameterInputs {
	selected := &parametersv1alpha1.ParameterInputs{}
	if inputs == nil || len(fields) == 0 {
		return selected
	}
	for key, value := range inputs.Assignments {
		if fields[parameterscore.GetValidFieldName(key)] {
			copyAssignment(selected, key, value)
		}
	}
	for _, update := range inputs.Updates {
		if fields[parameterscore.GetValidFieldName(update.Key)] {
			selected.Updates = append(selected.Updates, *update.DeepCopy())
		}
	}
	return selected
}

// GroupManagedParameterInputs groups assignments and ordered updates by logical field name.
func GroupManagedParameterInputs(inputs *parametersv1alpha1.ParameterInputs) map[string]parametersv1alpha1.ParameterInputs {
	grouped := make(map[string]parametersv1alpha1.ParameterInputs)
	if inputs == nil {
		return grouped
	}
	for key, value := range inputs.Assignments {
		field := parameterscore.GetValidFieldName(key)
		entry := grouped[field]
		copyAssignment(&entry, key, value)
		grouped[field] = entry
	}
	for _, update := range inputs.Updates {
		field := parameterscore.GetValidFieldName(update.Key)
		entry := grouped[field]
		entry.Updates = append(entry.Updates, *update.DeepCopy())
		grouped[field] = entry
	}
	return grouped
}

func copyAssignment(inputs *parametersv1alpha1.ParameterInputs, key string, value *string) {
	if inputs.Assignments == nil {
		inputs.Assignments = make(map[string]*string)
	}
	if value != nil {
		copied := *value
		value = &copied
	}
	inputs.Assignments[key] = value
}

// ReplaceManagedParameterInputs replaces the given logical fields with their entries
// from replacement. Fields absent from replacement are cleared. Other inputs are preserved.
func ReplaceManagedParameterInputs(inputs, replacement *parametersv1alpha1.ParameterInputs, fields map[string]bool) *parametersv1alpha1.ParameterInputs {
	result := inputs.DeepCopy()
	if len(fields) == 0 {
		return result
	}
	if result == nil {
		result = &parametersv1alpha1.ParameterInputs{}
	}
	maps.DeleteFunc(result.Assignments, func(key string, _ *string) bool {
		return fields[parameterscore.GetValidFieldName(key)]
	})
	result.Updates = slices.DeleteFunc(result.Updates, func(update parametersv1alpha1.ParameterUpdate) bool {
		return fields[parameterscore.GetValidFieldName(update.Key)]
	})

	selected := SelectManagedParameterInputs(replacement, fields)
	if result.Assignments == nil {
		result.Assignments = selected.Assignments
	} else {
		maps.Copy(result.Assignments, selected.Assignments)
	}
	result.Updates = append(result.Updates, selected.Updates...)
	if len(result.Assignments) == 0 && len(result.Updates) == 0 &&
		len(result.Templates) == 0 && len(result.UnmanagedUpdates) == 0 {
		return nil
	}
	return result
}

func ClassifyParamsFromConfigTemplate(params parametersv1alpha1.ComponentParameters,
	cmpd *appsv1.ComponentDefinition,
	paramsDefs []*parametersv1alpha1.ParametersDefinition,
	tpls map[string]*corev1.ConfigMap,
	configs []parametersv1alpha1.ComponentConfigDescription) ([]parametersv1alpha1.ConfigTemplateItemDetail, error) {
	var itemDetails []parametersv1alpha1.ConfigTemplateItemDetail

	classifyParams, err := ClassifyComponentParameters(params, paramsDefs, cmpd.Spec.Configs, tpls, configs)
	if err != nil {
		return nil, err
	}
	if !HasValidParameterTemplate(configs) {
		return nil, nil
	}
	for _, template := range ResolveParameterTemplate(cmpd.Spec, configs) {
		itemDetails = append(itemDetails, generateConfigTemplateItem(classifyParams, template))
	}
	return itemDetails, nil
}

func ResolveParameterTemplate(cmpd appsv1.ComponentDefinitionSpec, configs []parametersv1alpha1.ComponentConfigDescription) []appsv1.ComponentFileTemplate {
	var templates []appsv1.ComponentFileTemplate

	tpls := generics.Map(configs, func(e parametersv1alpha1.ComponentConfigDescription) string {
		return e.TemplateName
	})

	for _, config := range cmpd.Configs {
		if config.ExternalManaged == nil || !*config.ExternalManaged {
			continue
		}

		if slices.Contains(tpls, config.Name) {
			templates = append(templates, config)
		}
	}
	return templates
}

func generateConfigTemplateItem(configParams map[string]map[string]*parametersv1alpha1.ParametersInFile, template appsv1.ComponentFileTemplate) parametersv1alpha1.ConfigTemplateItemDetail {
	itemDetail := parametersv1alpha1.ConfigTemplateItemDetail{
		Name:       template.Name,
		ConfigSpec: template.DeepCopy(),
	}

	if tls, ok := configParams[template.Name]; ok {
		itemDetail.ConfigFileParams = DerefMapValues(tls)
	}
	return itemDetail
}

func ClassifyComponentParameters(parameters parametersv1alpha1.ComponentParameters,
	parametersDefs []*parametersv1alpha1.ParametersDefinition,
	templates []appsv1.ComponentFileTemplate,
	tpls map[string]*corev1.ConfigMap,
	configs []parametersv1alpha1.ComponentConfigDescription) (map[string]map[string]*parametersv1alpha1.ParametersInFile, error) {
	if len(parameters) == 0 || !HasValidParameterTemplate(configs) {
		return nil, nil
	}
	if !hasValidParametersDefinition(parametersDefs) {
		return transformDefaultParameters(parameters, configs)
	}
	if err := ValidateComponentParameterAssignments(parameters, parametersDefs); err != nil {
		return nil, err
	}

	classifyParams := make(map[string]map[string]*parametersv1alpha1.ParametersInFile, len(templates))
	parametersMap, err := resolveSchemaFromParametersDefinition(parametersDefs, templates, tpls)
	if err != nil {
		return nil, err
	}
	for paramKey, paramValue := range parameters {
		if err = updateConfigParameter(paramKey, paramValue, parametersMap, classifyParams); err != nil {
			return nil, err
		}
	}
	return classifyParams, nil
}

func FindParameterSchema[T any](parametersMap map[string]T, paramKey string) (T, bool) {
	genMatchRegex := func(key string) string {
		key = strings.ReplaceAll(key, ".", `\.`)
		key = strings.ReplaceAll(key, "*", `.*`)
		return "^" + key + "$"
	}
	if meta, ok := parametersMap[paramKey]; ok {
		return meta, true
	}
	for param, meta := range parametersMap {
		if strings.Contains(param, openapi.SchemaMapFieldKeyName) {
			if matched, _ := regexp.MatchString(genMatchRegex(param), paramKey); matched {
				return meta, true
			}
		}
	}
	var zero T
	return zero, false
}

func updateConfigParameter(paramKey string,
	paramValue *string,
	parametersMap map[string]*ParameterMeta,
	classifyParams map[string]map[string]*parametersv1alpha1.ParametersInFile,
) error {
	deRefParamInTemplate := func(name string) map[string]*parametersv1alpha1.ParametersInFile {
		if _, ok := classifyParams[name]; !ok {
			classifyParams[name] = make(map[string]*parametersv1alpha1.ParametersInFile)
		}
		return classifyParams[name]
	}
	deRefParamInFile := func(templateName, fileName string) *parametersv1alpha1.ParametersInFile {
		v := deRefParamInTemplate(templateName)
		if _, ok := v[fileName]; !ok {
			v[fileName] = &parametersv1alpha1.ParametersInFile{
				Parameters: make(map[string]*string),
			}
		}
		return v[fileName]
	}

	field := parameterscore.GetValidFieldName(paramKey)
	parameterMeta, ok := FindParameterSchema(parametersMap, field)
	if !ok {
		return fmt.Errorf("parameter %s not found in parameters schema", field)
	}
	deRefParamInFile(parameterMeta.ConfigTemplateName, parameterMeta.FileName).Parameters[paramKey] = paramValue
	return nil
}

func resolveSchemaFromParametersDefinition(parametersDefs []*parametersv1alpha1.ParametersDefinition,
	templates []appsv1.ComponentFileTemplate,
	tpls map[string]*corev1.ConfigMap) (map[string]*ParameterMeta, error) {
	paramMeta := make(map[string]*ParameterMeta)
	mergeParams := func(params map[string]*ParameterMeta) {
		for key, meta := range params {
			paramMeta[key] = meta
		}
	}
	for _, parameterDef := range parametersDefs {
		configSpec := resolveConfigSpecFromParametersDefinition(templates, parameterDef, tpls)
		if configSpec == nil {
			return nil, fmt.Errorf("config template not found for parameters definition %s", parameterDef.Name)
		}
		mergeParams(ResolveConfigParameterSchema(parameterDef, configSpec))
	}
	return paramMeta, nil
}

func hasValidParametersDefinition(defs []*parametersv1alpha1.ParametersDefinition) bool {
	match := func(def *parametersv1alpha1.ParametersDefinition) bool {
		return def.Spec.ParametersSchema != nil
	}
	return generics.CountFunc(defs, match) != 0
}

func transformDefaultParameters(
	parameters parametersv1alpha1.ComponentParameters,
	configs []parametersv1alpha1.ComponentConfigDescription) (map[string]map[string]*parametersv1alpha1.ParametersInFile, error) {

	match := func(config parametersv1alpha1.ComponentConfigDescription) bool {
		return config.TemplateName != "" && config.FileFormatConfig != nil
	}
	filteredConfigs := generics.FindFunc(configs, match)
	if len(filteredConfigs) == 0 {
		return nil, fmt.Errorf("the component does not support parameters reconfigure")
	}
	config := filteredConfigs[0]
	return map[string]map[string]*parametersv1alpha1.ParametersInFile{
		config.TemplateName: {
			config.Name: &parametersv1alpha1.ParametersInFile{
				Parameters: parameters,
			}},
	}, nil
}

func resolveConfigSpecFromParametersDefinition(templates []appsv1.ComponentFileTemplate,
	paramDef *parametersv1alpha1.ParametersDefinition,
	tpls map[string]*corev1.ConfigMap) *appsv1.ComponentFileTemplate {
	if paramDef != nil && paramDef.Spec.TemplateName != "" {
		for i, item := range templates {
			if item.Name == paramDef.Spec.TemplateName {
				return &templates[i]
			}
		}
	}
	for i, item := range templates {
		tpl, ok := tpls[item.Name]
		if !ok {
			continue
		}
		if _, ok = tpl.Data[paramDef.Spec.FileName]; ok {
			return &templates[i]
		}
	}
	return nil
}

func DerefMapValues(m map[string]*parametersv1alpha1.ParametersInFile) map[string]parametersv1alpha1.ParametersInFile {
	if len(m) == 0 {
		return nil
	}

	newMap := make(map[string]parametersv1alpha1.ParametersInFile, len(m))
	for key, inFile := range m {
		newMap[key] = *inFile
	}
	return newMap
}
