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
	"slices"
	"strings"
	"unicode/utf8"

	apiext "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"

	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/common"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
	"github.com/apecloud/kubeblocks/pkg/parameters/openapi"
)

// ParameterValidationErrors lists assignments rejected by the parameter schema.
type ParameterValidationErrors []parametersv1alpha1.ParameterValidationError

func (errs ParameterValidationErrors) Error() string {
	messages := make([]string, 0, len(errs))
	for _, err := range errs {
		messages = append(messages, err.Message)
	}
	return strings.Join(messages, "; ")
}

// ValidateComponentParameterAssignments validates parameter assignments when the component
// has ParametersDefinition JSON schema. Components without schema keep legacy behavior.
func ValidateComponentParameterAssignments(assignments parametersv1alpha1.ComponentParameters,
	paramsDefs []*parametersv1alpha1.ParametersDefinition) error {
	if !hasParameterSchema(paramsDefs) {
		return nil
	}
	var validationErrors ParameterValidationErrors
	for _, key := range slices.Sorted(maps.Keys(assignments)) {
		value := assignments[key]
		field := parameterscore.GetValidFieldName(key)
		paramSchema, ok := findParameterSchema(paramsDefs, field)
		if !ok {
			validationErrors = append(validationErrors, parametersv1alpha1.ParameterValidationError{
				Parameter: field,
				Reason:    parametersv1alpha1.ParameterValidationReasonUnknownParameter,
				Message:   validationMessage(fmt.Sprintf("parameter %s not found in parameters schema", field)),
			})
			continue
		}
		if value == nil {
			continue
		}
		schema := &apiext.JSONSchemaProps{
			Type: "object",
			Properties: map[string]apiext.JSONSchemaProps{
				field: paramSchema,
			},
		}
		typedValue, err := parameterscore.DecodeParameterValue(key, value, parameterscore.ValueTransformerFunc(func(text, name string) (any, error) {
			converted, err := common.ConvertStringToInterfaceBySchemaType(schema, map[string]string{name: text})
			return converted[name], err
		}))
		if err == nil {
			err = common.ValidateDataWithSchema(schema, map[string]any{field: typedValue})
		}
		if err != nil {
			validationErrors = append(validationErrors, parametersv1alpha1.ParameterValidationError{
				Parameter: field,
				Reason:    parametersv1alpha1.ParameterValidationReasonInvalidValue,
				Message:   validationMessage(fmt.Sprintf("parameter %s is invalid: %v", field, err)),
			})
		}
	}
	if len(validationErrors) > 0 {
		return validationErrors
	}
	return nil
}

// Limit each error message separately so the status can retain all parameter names and reasons.
func validationMessage(message string) string {
	const maxBytes = 1024
	const suffix = "..."
	if len(message) <= maxBytes {
		return message
	}
	end := maxBytes - len(suffix)
	for !utf8.RuneStart(message[end]) {
		end--
	}
	return message[:end] + suffix
}

func hasParameterSchema(paramsDefs []*parametersv1alpha1.ParametersDefinition) bool {
	for _, paramsDef := range paramsDefs {
		if paramsDef != nil && paramsDef.Spec.ParametersSchema != nil && paramsDef.Spec.ParametersSchema.SchemaInJSON != nil {
			return true
		}
	}
	return false
}

func findParameterSchema(paramsDefs []*parametersv1alpha1.ParametersDefinition, key string) (apiext.JSONSchemaProps, bool) {
	for _, paramsDef := range paramsDefs {
		if paramsDef == nil || paramsDef.Spec.ParametersSchema == nil || paramsDef.Spec.ParametersSchema.SchemaInJSON == nil {
			continue
		}
		specSchema, ok := paramsDef.Spec.ParametersSchema.SchemaInJSON.Properties[openapi.DefaultSchemaName]
		if !ok {
			continue
		}
		flattenedSchema := openapi.FlattenSchema(specSchema)
		if schema, ok := FindParameterSchema(flattenedSchema.Properties, key); ok {
			return schema, true
		}
	}
	return apiext.JSONSchemaProps{}, false
}
