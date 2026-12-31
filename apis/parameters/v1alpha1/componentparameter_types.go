/*
Copyright (C) 2022-2026 ApeCloud Co., Ltd

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package v1alpha1

import (
	"encoding/json"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
)

// +genclient
// +k8s:openapi-gen=true
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:resource:categories={kubeblocks,parameters},shortName=cmpp
// +kubebuilder:printcolumn:name="CLUSTER",type="string",JSONPath=".spec.clusterName",description="cluster name"
// +kubebuilder:printcolumn:name="COMPONENT",type="string",JSONPath=".spec.componentName",description="component name"
// +kubebuilder:printcolumn:name="STATUS",type="string",JSONPath=".status.phase",description="config status phase."
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"

// ComponentParameter is the Schema for the componentparameters API
type ComponentParameter struct {
	metav1.TypeMeta   `json:",inline"`
	metav1.ObjectMeta `json:"metadata,omitempty"`

	Spec   ComponentParameterSpec   `json:"spec,omitempty"`
	Status ComponentParameterStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// ComponentParameterList contains a list of ComponentParameter
type ComponentParameterList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []ComponentParameter `json:"items"`
}

func init() {
	SchemeBuilder.Register(&ComponentParameter{}, &ComponentParameterList{})
}

// ComponentParameterSpec defines the desired and execution state of ComponentParameter.
// +kubebuilder:validation:XValidation:rule="has(self.initial) == has(oldSelf.initial) && (!has(self.initial) || self.initial == oldSelf.initial)",message="spec.initial cannot be changed after creation"
type ComponentParameterSpec struct {
	// INSERT ADDITIONAL SPEC FIELDS - desired state of cluster
	// Important: Run "make" to regenerate code after modifying this file

	// Specifies the name of the Cluster that this configuration is associated with.
	//
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="forbidden to update spec.clusterRef"
	// +optional
	ClusterName string `json:"clusterName,omitempty"`

	// Represents the name of the Component that this configuration pertains to.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:XValidation:rule="self == oldSelf",message="forbidden to update spec.clusterRef"
	ComponentName string `json:"componentName"`

	// ConfigItemDetails is the internal execution model derived and maintained by the controller.
	//
	// It corresponds to configuration templates, resolved files, and effective
	// parameter/template overlays used by the reconcile pipeline.
	//
	// +optional
	// +patchMergeKey=name
	// +patchStrategy=merge,retainKeys
	// +listType=map
	// +listMapKey=name
	ConfigItemDetails []ConfigTemplateItemDetail `json:"configItemDetails,omitempty"`

	// Initial provides the initial parameter inputs used when the managed runtime configuration is created.
	// It can only be supplied at creation and cannot be changed or removed afterward.
	// Managed assignments and updates may specify immutable parameters.
	//
	// +optional
	Initial *ParameterInputs `json:"initial,omitempty"`

	// Desired provides the current desired parameter inputs.
	//
	// To restore a parameter's initial setting or template default, remove its assignment and any updates for that parameter from Desired.
	//
	// +optional
	Desired *ParameterInputs `json:"desired,omitempty"`

	// Instances overrides parameters for all replicas of each named InstanceTemplate.
	// Use overrides with mounted configs managed by Parameters on non-sharded Components.
	// Each override takes precedence over the corresponding Component setting.
	// Removing an override restores the Component setting.
	//
	// +optional
	// +patchMergeKey=name
	// +patchStrategy=merge,retainKeys
	// +listType=map
	// +listMapKey=name
	Instances []InstanceTemplateParameters `json:"instances,omitempty"`
}

// InstanceTemplateParameters provides parameter overrides for one InstanceTemplate.
type InstanceTemplateParameters struct {
	// Name is the name of an InstanceTemplate in the associated Component.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=54
	// +kubebuilder:validation:Pattern:=`^[a-z0-9]([a-z0-9\.\-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Desired sets or removes parameters for this InstanceTemplate.
	// To inherit a Component setting, omit the assignment and any updates for that parameter.
	// A null assignment has the same effect as an omitted assignment.
	// A Remove update deletes the parameter from the effective config.
	//
	// +optional
	Desired *ParameterInputs `json:"desired,omitempty"`
}

// Deprecated: It is retained for API compatibility with existing ComponentParameter objects.
//
// Payload holds the payload data. This field is optional and can contain any type of data.
// Not included in the JSON representation of the object.
type Payload map[string]json.RawMessage

// ConfigTemplateItemDetail corresponds to settings of a configuration template (a ConfigMap).
type ConfigTemplateItemDetail struct {
	// Defines the unique identifier of the configuration template.
	//
	// It must be a string of maximum 63 characters, and can only include lowercase alphanumeric characters,
	// hyphens, and periods.
	// The name must start and end with an alphanumeric character.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern:=`^[a-z0-9]([a-z0-9\.\-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Deprecated: retained for API compatibility only.
	//
	// +kubebuilder:deprecatedversion:warning="This field has been deprecated since 1.2.0"
	// +kubebuilder:validation:Schemaless
	// +kubebuilder:pruning:PreserveUnknownFields
	// +kubebuilder:validation:Type=object
	// +optional
	Payload Payload `json:"payload,omitempty"`

	// Specifies the name of the configuration template (a ConfigMap), ConfigConstraint, and other miscellaneous options.
	//
	// The configuration template is a ConfigMap that contains multiple configuration files.
	// Each configuration file is stored as a key-value pair within the ConfigMap.
	//
	// ConfigConstraint allows defining constraints and validation rules for configuration parameters.
	// It ensures that the configuration adheres to certain requirements and limitations.
	//
	// +optional
	ConfigSpec *appsv1.ComponentFileTemplate `json:"configSpec,omitempty"`

	// Specifies the user-defined configuration template.
	//
	// When provided, the `importTemplateRef` overrides the default configuration template
	// specified in `configSpec.templateRef`.
	// This allows users to customize the configuration template according to their specific requirements.
	//
	// +optional
	CustomTemplates *ConfigTemplateExtension `json:"userConfigTemplates,omitempty"`

	// Specifies the user-defined configuration parameters.
	//
	// When provided, the parameter values in `configFileParams` override the default configuration parameters.
	// This allows users to override the default configuration according to their specific needs.
	//
	// +optional
	ConfigFileParams map[string]ParametersInFile `json:"configFileParams,omitempty"`
}

// ParameterInputs describes user-provided parameter inputs and template overrides.
type ParameterInputs struct {
	// Specifies the values to set for the component's parameters.
	//
	// A null value lets the parameter use its default when there is no explicit update for it.
	//
	// +optional
	Assignments map[string]*string `json:"assignments,omitempty"`

	// Lists the parameters to set or remove.
	//
	// If a parameter has both an assignment and an update, the update takes precedence.
	// If it has multiple updates, the last one takes precedence.
	//
	// +optional
	Updates []ParameterUpdate `json:"updates,omitempty"`

	// UnmanagedUpdates is the advanced path for parameters not defined in ParametersDefinition.
	//
	// +optional
	UnmanagedUpdates []UnmanagedParameterUpdate `json:"unmanagedUpdates,omitempty"`

	// Templates are user-provided template overrides keyed by config template name.
	//
	// +optional
	Templates map[string]ConfigTemplateExtension `json:"userConfigTemplates,omitempty"`
}

// ParameterUpdateType defines supported parameter update types.
// +enum
type ParameterUpdateType string

const (
	// ParameterUpdateSet assigns the supplied value to the key in the rendered configuration. A value is required.
	ParameterUpdateSet ParameterUpdateType = "Set"

	// ParameterUpdateRemove deletes the key from the rendered configuration.
	ParameterUpdateRemove ParameterUpdateType = "Remove"
)

// ParameterUpdate is an explicit parameter update.
type ParameterUpdate struct {
	// Type defines the update type.
	//
	// +kubebuilder:validation:Required
	Type ParameterUpdateType `json:"type"`

	// Key is the logical parameter key defined in ParametersDefinition.
	//
	// +kubebuilder:validation:Required
	Key string `json:"key"`

	// Value is used by set/update style operations.
	//
	// +optional
	Value *string `json:"value,omitempty"`
}

// UnmanagedParameterUpdate describes unmanaged parameter updates scoped to a target template and file.
type UnmanagedParameterUpdate struct {
	// Template is the target config template name.
	//
	// +kubebuilder:validation:Required
	Template string `json:"template"`

	// File is the target config file name under the template.
	//
	// +kubebuilder:validation:Required
	File string `json:"file"`

	// Updates are the unmanaged parameter changes to apply within the target file scope.
	//
	// +optional
	Updates []UnmanagedParameterSectionUpdate `json:"updates,omitempty"`
}

// UnmanagedParameterSectionUpdate describes unmanaged parameter updates scoped to an optional section within a file.
type UnmanagedParameterSectionUpdate struct {
	// Section optionally identifies a nested scope for formats that support it.
	//
	// +optional
	Section *string `json:"section,omitempty"`

	// Updates are the unmanaged parameter changes to apply within the target section scope.
	//
	// +optional
	Updates []ParameterUpdate `json:"updates,omitempty"`
}

// ComponentParameterStatus defines the observed state of ComponentConfiguration
type ComponentParameterStatus struct {
	// ObservedGeneration is the most recent ComponentParameter generation observed by the controller.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// Phase summarizes parameter updates for the Component.
	//
	// Possible values include "Creating", "Init", "Running", "Pending", "Merged", "MergeFailed", "FailedAndPause",
	// "Upgrading", "Deleting", "FailedAndRetry", "Finished".
	//
	// +optional
	Phase ParameterPhase `json:"phase,omitempty"`

	// Provides a description of any abnormal status.
	//
	// +optional
	Message string `json:"message,omitempty"`

	// Conditions describes the observed state of the Component's parameter configuration.
	//
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// Validation reports errors in individual parameter names and values.
	// +optional
	Validation *ParameterValidationStatus `json:"validation,omitempty"`

	// ConfigurationItemStatus reports updates to each shared Component config.
	//
	// +patchMergeKey=name
	// +patchStrategy=merge,retainKeys
	// +listType=map
	// +listMapKey=name
	ConfigurationItemStatus []ConfigTemplateItemDetailStatus `json:"configurationStatus"`

	// Instances reports the status of parameter changes for each InstanceTemplate with overrides.
	// After you remove overrides, the status tracks progress until the affected instances use the shared settings.
	//
	// +optional
	// +patchMergeKey=name
	// +patchStrategy=merge,retainKeys
	// +listType=map
	// +listMapKey=name
	Instances []InstanceTemplateParameterStatus `json:"instances,omitempty"`
}

// ParameterValidationStatus describes individual parameter validation errors for a ComponentParameter generation.
type ParameterValidationStatus struct {
	// ObservedGeneration identifies the ComponentParameter generation described by these errors.
	ObservedGeneration int64 `json:"observedGeneration"`

	// Errors lists the rejected parameter names or values for the observed generation.
	Errors []ParameterValidationError `json:"errors"`
}

// ParameterValidationError describes a rejected parameter name or value.
type ParameterValidationError struct {
	// Parameter is the parameter name, without any array assignment prefix.
	Parameter string `json:"parameter"`

	// Reason identifies why the input failed validation. UnknownParameter means the parameter is absent
	// from the schema. InvalidValue means the value violates the parameter's schema.
	Reason string `json:"reason"`

	// Message describes the rejected input and the validation error.
	Message string `json:"message"`
}

const (
	ParameterValidationReasonUnknownParameter = "UnknownParameter"
	ParameterValidationReasonInvalidValue     = "InvalidValue"
)

// InstanceTemplateParameterStatus reports parameter update status for one InstanceTemplate.
type InstanceTemplateParameterStatus struct {
	// Name is the name of the InstanceTemplate.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=54
	// +kubebuilder:validation:Pattern:=`^[a-z0-9]([a-z0-9\.\-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Conditions includes Valid, which reports whether the template and its parameter overrides are valid.
	//
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty"`

	// ConfigurationItemStatus reports the update status of each affected config.
	// Application counts cover the instances of this InstanceTemplate that use the config.
	//
	// +optional
	// +patchMergeKey=name
	// +patchStrategy=merge,retainKeys
	// +listType=map
	// +listMapKey=name
	ConfigurationItemStatus []ConfigTemplateItemDetailStatus `json:"configurationStatus,omitempty"`
}

type ConfigTemplateItemDetailStatus struct {
	// Specifies the name of the configuration template. It is a required field and must be a string of maximum 63 characters.
	// The name should only contain lowercase alphanumeric characters, hyphens, or periods. It should start and end with an alphanumeric character.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:validation:MaxLength=63
	// +kubebuilder:validation:Pattern:=`^[a-z0-9]([a-z0-9\.\-]*[a-z0-9])?$`
	Name string `json:"name"`

	// Indicates the current status of the configuration item.
	//
	// Possible values include "Creating", "Init", "Running", "Pending", "Merged", "MergeFailed", "FailedAndPause",
	// "Upgrading", "Deleting", "FailedAndRetry", "Finished".
	//
	// +optional
	Phase ParameterPhase `json:"phase,omitempty"`

	// Represents the last completed revision of the configuration item. This field is optional.
	//
	// +optional
	LastDoneRevision string `json:"lastDoneRevision,omitempty"`

	// Represents the current revision of the configuration item. This field is optional.
	//
	// +optional
	// CurrentRevision string `json:"currentRevision,omitempty"`

	// UpdateRevision records the ComponentParameter generation as a decimal string
	// when the controller publishes this template. Templates that the controller
	// does not republish can retain an earlier revision.
	//
	// +optional
	UpdateRevision string `json:"updateRevision,omitempty"`

	// Provides a description of any abnormal status. This field is optional.
	//
	// +optional
	Message *string `json:"message,omitempty"`

	// Provides detailed information about the execution of the configuration change. This field is optional.
	//
	// +optional
	ReconcileDetail *ReconcileDetail `json:"reconcileDetail,omitempty"`
}

const (
	// ExecResultActionFailed indicates an explicit synchronous reload failure.
	ExecResultActionFailed = "ActionFailed"
	// ExecResultOutcomeUnknown indicates an unconfirmed synchronous reload outcome.
	ExecResultOutcomeUnknown = "OutcomeUnknown"
)

type ReconcileDetail struct {
	// Represents the policy applied during the most recent execution.
	//
	// +optional
	Policy string `json:"policy"`

	// ExecResult reports the execution outcome for this revision. For synchronous
	// reloads, `ActionFailed` indicates an explicit failure and `OutcomeUnknown`
	// indicates an unconfirmed outcome, even if another instance reported failure.
	// Attribute either result to the current ComponentParameter generation only
	// when `status.observedGeneration` matches `metadata.generation`, both the
	// ComponentParameter and the configuration item are in `FailedAndPause`, and
	// both `updateRevision` and `currentRevision` match that generation in decimal.
	//
	// +optional
	ExecResult string `json:"execResult"`

	// CurrentRevision identifies the template revision that produced this result.
	// Compare it with the configuration item's `updateRevision` before using the result.
	//
	// +optional
	CurrentRevision string `json:"currentRevision,omitempty"`

	// Represents the number of pods where configuration changes were successfully applied.
	//
	// +kubebuilder:default=-1
	// +optional
	SucceedCount int32 `json:"succeedCount,omitempty"`

	// Represents the total number of pods that require execution of configuration changes.
	//
	// +kubebuilder:default=-1
	// +optional
	ExpectedCount int32 `json:"expectedCount,omitempty"`

	// Represents the error message generated when the execution of configuration changes fails.
	//
	// +optional
	ErrMessage string `json:"errMessage,omitempty"`
}
