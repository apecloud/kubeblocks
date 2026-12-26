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

package v1

import (
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
)

const (
	defaultInstanceTemplateReplicas = 1
)

// +genclient
// +kubebuilder:object:root=true
// +kubebuilder:subresource:status
// +kubebuilder:subresource:scale:specpath=.spec.replicas,statuspath=.status.replicas
// +kubebuilder:storageversion
// +kubebuilder:resource:categories={kubeblocks},shortName=its
// +kubebuilder:printcolumn:name="DESIRED",type="string",JSONPath=".spec.replicas",description="desired replicas."
// +kubebuilder:printcolumn:name="UP-TO-DATE",type="string",JSONPath=".status.updatedReplicas",description="updated replicas."
// +kubebuilder:printcolumn:name="READY",type="string",JSONPath=".status.readyReplicas",description="ready replicas."
// +kubebuilder:printcolumn:name="AVAILABLE",type="string",JSONPath=".status.availableReplicas",description="available replicas, which are ready for at least minReadySeconds."
// +kubebuilder:printcolumn:name="AGE",type="date",JSONPath=".metadata.creationTimestamp"

// InstanceSet is the Schema for the instancesets API.
type InstanceSet struct {
	// The metadata for the type, like API version and kind.
	metav1.TypeMeta `json:",inline"`

	// Contains the metadata for the particular object, such as name, namespace, labels, and annotations.
	metav1.ObjectMeta `json:"metadata,omitempty"`

	// Defines the desired state of the state machine. It includes the configuration details for the state machine.
	//
	Spec InstanceSetSpec `json:"spec,omitempty"`

	// Represents the current information about the state machine. This data may be out of date.
	//
	Status InstanceSetStatus `json:"status,omitempty"`
}

// +kubebuilder:object:root=true

// InstanceSetList contains a list of InstanceSet
type InstanceSetList struct {
	metav1.TypeMeta `json:",inline"`
	metav1.ListMeta `json:"metadata,omitempty"`
	Items           []InstanceSet `json:"items"`
}

func init() {
	SchemeBuilder.Register(&InstanceSet{}, &InstanceSetList{})
}

// InstanceSetSpec defines the desired state of InstanceSet
type InstanceSetSpec struct {
	// Specifies the desired number of replicas of the given Template.
	// These replicas are instantiations of the same Template, with each having a consistent identity.
	// Defaults to 1 if unspecified.
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// Specifies the desired Ordinals.
	// The Ordinals used to specify the ordinal of the instance (pod) names to be generated under the InstanceSet.
	// If Ordinals are defined, their number must be equal to or more than the corresponding replicas.
	//
	// +optional
	Ordinals Ordinals `json:"ordinals,omitempty"`

	// Defines the minimum number of seconds a newly created pod should be ready
	// without any of its container crashing to be considered available.
	// Defaults to 0, meaning the pod will be considered available as soon as it is ready.
	// +kubebuilder:default=0
	// +kubebuilder:validation:Minimum=0
	// +optional
	MinReadySeconds int32 `json:"minReadySeconds,omitempty"`

	// Represents a label query over pods that should match the desired replica count indicated by the `replica` field.
	// It must match the labels defined in the pod template.
	// More info: https://kubernetes.io/docs/concepts/overview/working-with-objects/labels/#label-selectors
	Selector *metav1.LabelSelector `json:"selector"`

	Template corev1.PodTemplateSpec `json:"template"`

	// Overrides values in default Template.
	//
	// Instance is the fundamental unit managed by KubeBlocks.
	// It represents a Pod with additional objects such as PVCs, Services, ConfigMaps, etc.
	// An InstanceSet manages instances with a total count of Replicas,
	// and by default, all these instances are generated from the same template.
	// The InstanceTemplate provides a way to override values in the default template,
	// allowing the InstanceSet to manage instances from different templates.
	//
	// By default, the ordinal starts from 0 for each InstanceTemplate.
	// It is important to ensure that the Name of each InstanceTemplate is unique.
	//
	// The sum of replicas across all InstanceTemplates should not exceed the total number of Replicas specified for the InstanceSet.
	// Any remaining replicas will be generated using the default template and will follow the default naming rules.
	//
	// +optional
	// +patchMergeKey=name
	// +patchStrategy=merge,retainKeys
	// +listType=map
	// +listMapKey=name
	Instances []InstanceTemplate `json:"instances,omitempty" patchStrategy:"merge,retainKeys" patchMergeKey:"name"`

	// flatInstanceOrdinal controls whether the naming of instances(pods) under this component uses a flattened,
	// globally uniquely ordinal scheme, regardless of the instance template.
	//
	// Defaults to false.
	//
	// +optional
	// +kubebuilder:default=false
	FlatInstanceOrdinal bool `json:"flatInstanceOrdinal,omitempty"`

	// Specifies the names of instances to be transitioned to offline status.
	//
	// Marking an instance as offline results in the following:
	//
	// 1. The associated pod is stopped, and its PersistentVolumeClaim (PVC) is retained for potential
	//    future reuse or data recovery, but it is no longer actively used.
	// 2. The ordinal number assigned to this instance is preserved, ensuring it remains unique
	//    and avoiding conflicts with new instances.
	//
	// Setting instances to offline allows for a controlled scale-in process, preserving their data and maintaining
	// ordinal consistency within the cluster.
	// Note that offline instances and their associated resources, such as PVCs, are not automatically deleted.
	// The cluster administrator must manually manage the cleanup and removal of these resources when they are no longer needed.
	//
	// +optional
	OfflineInstances []string `json:"offlineInstances,omitempty"`

	// Specifies a list of PersistentVolumeClaim templates that define the storage requirements for each replica.
	// Each template specifies the desired characteristics of a persistent volume, such as storage class,
	// size, and access modes.
	// These templates are used to dynamically provision persistent volumes for replicas upon their creation.
	// The final name of each PVC is generated by appending the pod's identifier to the name specified in volumeClaimTemplates[*].name.
	//
	// +optional
	VolumeClaimTemplates []corev1.PersistentVolumeClaim `json:"volumeClaimTemplates,omitempty"`

	// persistentVolumeClaimRetentionPolicy describes the lifecycle of persistent
	// volume claims created from volumeClaimTemplates. By default, all persistent
	// volume claims are created as needed and retained until manually deleted. This
	// policy allows the lifecycle to be altered, for example by deleting persistent
	// volume claims when their workload is deleted, or when their pod is scaled
	// down.
	//
	// +optional
	PersistentVolumeClaimRetentionPolicy *PersistentVolumeClaimRetentionPolicy `json:"persistentVolumeClaimRetentionPolicy,omitempty"`

	// Controls how pods are created during initial scale up,
	// when replacing pods on nodes, or when scaling down.
	//
	// The default policy is `OrderedReady`, where pods are created in increasing order and the controller waits until each pod is ready before
	// continuing. When scaling down, the pods are removed in the opposite order.
	// The alternative policy is `Parallel` which will create pods in parallel
	// to match the desired scale without waiting, and on scale down will delete
	// all pods at once.
	//
	// Note: This field will be removed in future version.
	//
	// +optional
	PodManagementPolicy appsv1.PodManagementPolicyType `json:"podManagementPolicy,omitempty"`

	// Controls the concurrency of pods during initial scale up, when replacing pods on nodes,
	// or when scaling down. It only used when `PodManagementPolicy` is set to `Parallel`.
	// The default Concurrency is 100%.
	//
	// +optional
	ParallelPodManagementConcurrency *intstr.IntOrString `json:"parallelPodManagementConcurrency,omitempty"`

	// PodUpdatePolicy indicates how pods should be updated.
	//
	// +optional
	PodUpdatePolicy PodUpdatePolicyType `json:"podUpdatePolicy,omitempty"`

	// PodUpgradePolicy indicates how pods should be upgraded.
	//
	// +optional
	PodUpgradePolicy PodUpdatePolicyType `json:"podUpgradePolicy,omitempty"`

	// Provides fine-grained control over the spec update process of all instances.
	//
	// +optional
	InstanceUpdateStrategy *InstanceUpdateStrategy `json:"instanceUpdateStrategy,omitempty"`

	// Specifies the update order and concurrency for members when the InstanceSet defines roles.
	//
	// - `Serial` updates one member at a time in ascending `updatePriority` order,
	//   waiting for each member to become ready before updating the next.
	// - `Parallel` allows all members to update together.
	// - `BestEffortParallel` groups members by quorum participation and `updatePriority`
	//   to help maintain availability. Members with different priorities may update together.
	//
	// +kubebuilder:validation:Enum={Serial,Parallel,BestEffortParallel}
	// +optional
	MemberUpdateStrategy *MemberUpdateStrategy `json:"memberUpdateStrategy,omitempty"`

	// A list of roles defined in the system. Instanceset obtains role through pods' role label `kubeblocks.io/role`.
	//
	// +optional
	Roles []ReplicaRole `json:"roles,omitempty"`

	// Defines a set of hooks that customize the behavior of an Instance throughout its lifecycle.
	//
	// +optional
	LifecycleActions *LifecycleActions `json:"lifecycleActions,omitempty"`

	// Indicates that the InstanceSet is paused, meaning the reconciliation of this InstanceSet object will be paused.
	//
	// +optional
	Paused bool `json:"paused,omitempty"`

	// Stop the InstanceSet.
	// If set, all the computing resources will be released.
	//
	// +optional
	Stop *bool `json:"stop,omitempty"`

	// Configs defines the default configurations and update settings for the InstanceSet.
	// If a config sets volume, set volume.volumeName to the name of a ConfigMap volume
	// in spec.template.spec.volumes. The volume supplies the default ConfigMap.
	// If set, volume.configMapName must match that ConfigMap.
	//
	// +optional
	Configs []ConfigTemplate `json:"configs,omitempty"`

	// Specifies whether to create the default headless service.
	//
	// +kubebuilder:default=false
	// +optional
	DisableDefaultHeadlessService bool `json:"disableDefaultHeadlessService,omitempty"`

	// Specifies whether to enable the new Instance API.
	//
	// +optional
	EnableInstanceAPI *bool `json:"enableInstanceAPI,omitempty"`

	// Assistant objects that are necessary to run the instance.
	//
	// - Service:
	//   - component service
	// - ConfigMap:
	//   - config & script templates
	//   - env
	//   - kbagent task
	// - Secret:
	//   - account
	//   - TLS
	// - RBAC:
	//   - sa
	//   - role
	//   - rolebinding
	//
	// +optional
	InstanceAssistantObjects []corev1.ObjectReference `json:"instanceAssistantObjects,omitempty"`
}

// InstanceSetStatus defines the observed state of InstanceSet
type InstanceSetStatus struct {
	// observedGeneration is the most recent generation observed for this InstanceSet. It corresponds to the
	// InstanceSet's generation, which is updated on mutation by the API Server.
	//
	// +optional
	ObservedGeneration int64 `json:"observedGeneration,omitempty"`

	// replicas is the number of instances created by the InstanceSet controller.
	Replicas int32 `json:"replicas"`

	// readyReplicas is the number of instances created for this InstanceSet with a Ready Condition.
	//
	// +optional
	ReadyReplicas int32 `json:"readyReplicas"`

	// currentReplicas is the number of instances created by the InstanceSet controller from the InstanceSet version
	// indicated by CurrentRevisions.
	CurrentReplicas int32 `json:"currentReplicas,omitempty"`

	// updatedReplicas is the number of instances created by the InstanceSet controller from the InstanceSet version
	// indicated by UpdateRevisions.
	UpdatedReplicas int32 `json:"updatedReplicas,omitempty"`

	// currentRevision, if not empty, indicates the version of the InstanceSet used to generate instances in the
	// sequence [0,currentReplicas).
	CurrentRevision string `json:"currentRevision,omitempty"`

	// updateRevision, if not empty, indicates the version of the InstanceSet used to generate instances in the sequence
	// [replicas-updatedReplicas,replicas)
	UpdateRevision string `json:"updateRevision,omitempty"`

	// Represents the latest available observations of an instanceset's current state.
	// Known .status.conditions.type are: "InstanceFailure", "InstanceReady", "InstanceAvailable", "Restore".
	//
	// +optional
	// +patchMergeKey=type
	// +patchStrategy=merge
	// +listType=map
	// +listMapKey=type
	Conditions []metav1.Condition `json:"conditions,omitempty" patchStrategy:"merge" patchMergeKey:"type"`

	// Total number of available instances (ready for at least minReadySeconds) targeted by this InstanceSet.
	//
	// +optional
	AvailableReplicas int32 `json:"availableReplicas"`

	// Defines the initial number of instances when the cluster is first initialized.
	// This value is set to spec.Replicas at the time of object creation and remains constant thereafter.
	//
	// +optional
	InitReplicas int32 `json:"initReplicas"`

	// Represents the number of instances that have already reached the InstanceStatus during the cluster initialization stage.
	// This value remains constant once it equals InitReplicas.
	//
	// +optional
	ReadyInitReplicas int32 `json:"readyInitReplicas,omitempty"`

	// Provides the status of each instance in the ITS.
	//
	// +optional
	InstanceStatus []InstanceStatus `json:"instanceStatus,omitempty"`

	// currentRevisions, if not empty, indicates the old version of the InstanceSet used to generate the underlying workload.
	// key is the pod name, value is the revision.
	//
	// +optional
	CurrentRevisions map[string]string `json:"currentRevisions,omitempty"`

	// updateRevisions, if not empty, indicates the new version of the InstanceSet used to generate the underlying workload.
	// key is the pod name, value is the revision.
	//
	// +optional
	UpdateRevisions map[string]string `json:"updateRevisions,omitempty"`

	// revisions of desired pod template. But the update process is deferred until another pod update process is triggered.
	// i.e. a running pod may still use a revision in `updateRevisions`.
	// key is the pod name, value is the revision.
	//
	// +optional
	DeferredUpdatedRevisions map[string]string `json:"deferredUpdatedRevisions,omitempty"`

	// TemplatesStatus represents status of each instance generated by InstanceTemplates.
	//
	// +optional
	TemplatesStatus []InstanceTemplateStatus `json:"templatesStatus,omitempty"`

	// AssignedOrdinals is the ordinals assigned to the workload instances.
	//
	// This field represents the authoritative set of ordinal identifiers currently in use by the workload.
	// It enables support for non-contiguous ordinals, allowing any instance to be terminated without affecting others.
	//
	// The controller uses this to maintain identity consistency and to decide which specific ordinal
	// to allocate next during scaling up, or which identity is preserved during a restart.
	//
	// +optional
	AssignedOrdinals map[string]Ordinals `json:"assignedOrdinals,omitempty"`
}

// PersistentVolumeClaimRetentionPolicy describes the policy used for PVCs created from the VolumeClaimTemplates.
//
// +kubebuilder:object:generate=false
type PersistentVolumeClaimRetentionPolicy = kbappsv1.PersistentVolumeClaimRetentionPolicy

// Ordinals represents a combination of continuous segments and individual values.
//
// +kubebuilder:object:generate=false
type Ordinals = kbappsv1.Ordinals

// SchedulingPolicy defines the scheduling policy for instances.
//
// +kubebuilder:object:generate=false
type SchedulingPolicy = kbappsv1.SchedulingPolicy

// InstanceTemplate allows customization of individual replica configurations in a Component.
type InstanceTemplate struct {
	// Name specifies the unique name of the instance Pod created using this InstanceTemplate.
	// This name is constructed by concatenating the Component's name, the template's name, and the instance's ordinal
	// using the pattern: $(cluster.name)-$(component.name)-$(template.name)-$(ordinal). Ordinals start from 0.
	// The specified name overrides any default naming conventions or patterns.
	//
	// +kubebuilder:validation:MaxLength=54
	// +kubebuilder:validation:Pattern:=`^[a-z0-9]([a-z0-9\.\-]*[a-z0-9])?$`
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// Specifies the number of instances (Pods) to create from this InstanceTemplate.
	// This field allows setting how many replicated instances of the Component,
	// with the specific overrides in the InstanceTemplate, are created.
	// The default value is 1. A value of 0 disables instance creation.
	//
	// +kubebuilder:default=1
	// +kubebuilder:validation:Minimum=0
	// +optional
	Replicas *int32 `json:"replicas,omitempty"`

	// Specifies the desired Ordinals of this InstanceTemplate.
	// The Ordinals used to specify the ordinal of the instance (pod) names to be generated under this InstanceTemplate.
	//
	// For example, if Ordinals is {ranges: [{start: 0, end: 1}], discrete: [7]},
	// then the instance names generated under this InstanceTemplate would be
	// $(cluster.name)-$(component.name)-$(template.name)-0、$(cluster.name)-$(component.name)-$(template.name)-1 and
	// $(cluster.name)-$(component.name)-$(template.name)-7
	//
	// +optional
	Ordinals Ordinals `json:"ordinals,omitempty"`

	// Specifies a map of key-value pairs to be merged into the Pod's existing annotations.
	// Existing keys will have their values overwritten, while new keys will be added to the annotations.
	//
	// +optional
	Annotations map[string]string `json:"annotations,omitempty"`

	// Specifies a map of key-value pairs that will be merged into the Pod's existing labels.
	// Values for existing keys will be overwritten, and new keys will be added.
	//
	// +optional
	Labels map[string]string `json:"labels,omitempty"`

	// Specifies the scheduling policy for the Component.
	//
	// +optional
	SchedulingPolicy *SchedulingPolicy `json:"schedulingPolicy,omitempty"`

	// Specifies an override for the resource requirements of the first container in the Pod.
	// This field allows for customizing resource allocation (CPU, memory, etc.) for the container.
	//
	// +optional
	Resources *corev1.ResourceRequirements `json:"resources,omitempty"`

	// Defines Env to override.
	// Add new or override existing envs.
	// +optional
	Env []corev1.EnvVar `json:"env,omitempty"`

	// Specifies an override for the storage requirements of the instances.
	//
	// +optional
	VolumeClaimTemplates []corev1.PersistentVolumeClaim `json:"volumeClaimTemplates,omitempty"`

	// Images for the containers of the instance template.
	//
	// +optional
	Images map[string]string `json:"images,omitempty"`

	// Configs overrides the InstanceSet's configurations by name for this InstanceTemplate.
	// Each override must match exactly one configuration in the InstanceSet.
	// Configurations without an override are inherited.
	// An override replaces the matching configuration's settings. If the override omits volume,
	// it inherits the matching configuration's volume and ConfigMap.
	// To select a different ConfigMap, set volume.configMapName. The override uses
	// the volume of the matching InstanceSet configuration. If set, volume.volumeName
	// must match that volume name.
	// Configurations that use the same volume in a Pod must select the same ConfigMap.
	//
	// +optional
	// +listType=map
	// +listMapKey=name
	Configs []ConfigTemplate `json:"configs,omitempty"`
}

func (t *InstanceTemplate) GetName() string {
	return t.Name
}

func (t *InstanceTemplate) GetReplicas() int32 {
	if t.Replicas != nil {
		return *t.Replicas
	}
	return defaultInstanceTemplateReplicas
}

func (t *InstanceTemplate) GetOrdinals() Ordinals {
	return t.Ordinals
}

// PodUpdatePolicyType indicates how pods should be updated
//
// +kubebuilder:object:generate=false
type PodUpdatePolicyType = kbappsv1.PodUpdatePolicyType

// InstanceUpdateStrategy defines fine-grained control over the spec update process of all instances.
//
// +kubebuilder:object:generate=false
type InstanceUpdateStrategy = kbappsv1.InstanceUpdateStrategy

// RollingUpdate specifies how the rolling update should be applied.
//
// +kubebuilder:object:generate=false
type RollingUpdate = kbappsv1.RollingUpdate

// MemberUpdateStrategy defines the update order and concurrency for InstanceSet members.
//
// +enum
type MemberUpdateStrategy string

const (
	// SerialUpdateStrategy updates one member at a time.
	SerialUpdateStrategy MemberUpdateStrategy = "Serial"

	// ParallelUpdateStrategy allows all members to update together.
	ParallelUpdateStrategy MemberUpdateStrategy = "Parallel"

	// BestEffortParallelUpdateStrategy groups members by quorum participation and `updatePriority`
	// to help maintain availability.
	// Members with different priorities may update together.
	BestEffortParallelUpdateStrategy MemberUpdateStrategy = "BestEffortParallel"
)

// ReplicaRole represents a role that can be assigned to a component instance, defining its behavior and responsibilities.
// +kubebuilder:object:generate=false
type ReplicaRole = kbappsv1.ReplicaRole

// Action defines a customizable hook or procedure tailored for different database engines,
// designed to be invoked at predetermined points within the lifecycle of a Component instance.
//
// +kubebuilder:object:generate=false
type Action = kbappsv1.Action

// LifecycleActions defines actions for customizing the behavior of a workload.
type LifecycleActions struct {
	// Provides variables which are used to call Actions.
	//
	// +optional
	TemplateVars map[string]string `json:"templateVars,omitempty"`

	// Defines the procedure for a controlled transition of a role to a new replica.
	//
	// +optional
	Switchover *Action `json:"switchover,omitempty"`

	// Defines the procedure to update a replica with new configuration.
	//
	// +optional
	Reconfigure *Action `json:"reconfigure,omitempty"`

	// Defines the procedure to add a new replica to the replication group.
	// This action is initiated after a replica Pod becomes ready.
	//
	// +optional
	MemberJoin *Action `json:"memberJoin,omitempty"`

	// Defines the procedure to remove a replica from the replication group.
	// The operator waits for successful completion before releasing the replica and cleaning up its resources.
	//
	// +optional
	MemberLeave *Action `json:"memberLeave,omitempty"`

	// Defines the procedure for exporting the data from a replica.
	// The output must be a valid data dump streamed to stdout.
	//
	// +optional
	DataDump *Action `json:"dataDump,omitempty"`

	// Defines the procedure for importing data into a replica.
	// Data is received through stdin. The action must be idempotent to allow retries from the beginning.
	//
	// +optional
	DataLoad *Action `json:"dataLoad,omitempty"`
}

type ConfigTemplate struct {
	// The name of the config.
	Name string `json:"name"`

	// Volume identifies the ConfigMap volume for this configuration.
	//
	// +optional
	Volume *ConfigVolumeBinding `json:"volume,omitempty"`

	// Represents a checksum or hash of the config content.
	//
	// +optional
	ConfigHash *string `json:"configHash,omitempty"`

	// Specifies whether to restart instances.
	//
	// +optional
	Restart *bool `json:"restart,omitempty"`

	// The custom reconfigure action.
	//
	// +optional
	Reconfigure *kbappsv1.Action `json:"reconfigure,omitempty"`

	// The name of the custom reconfigure action.
	//
	// An empty name indicates that the reconfigure action is the default one defined by lifecycle actions.
	//
	// +optional
	ReconfigureActionName string `json:"reconfigureActionName,omitempty"`

	// The env/template parameters to call the reconfigure action.
	//
	// +optional
	Parameters map[string]string `json:"parameters,omitempty"`

	// ReconfigureArgs is the runtime argv payload for the reconfigure action.
	//
	// +optional
	ReconfigureArgs [][]string `json:"reconfigureArgs,omitempty"`
}

// ConfigVolumeBinding associates a configuration with a Pod volume and its ConfigMap.
type ConfigVolumeBinding struct {
	// VolumeName is the name of the ConfigMap volume in the Pod template.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	VolumeName string `json:"volumeName,omitempty"`

	// ConfigMapName is the name of the ConfigMap in the Pod namespace.
	//
	// +optional
	// +kubebuilder:validation:MinLength=1
	ConfigMapName string `json:"configMapName,omitempty"`
}

// InstanceStatus describes the desired allocation and observed runtime state of an instance identity.
type InstanceStatus struct {
	// PodName is the stable name of the instance allocated by the InstanceSet.
	//
	// +kubebuilder:validation:Required
	// +kubebuilder:default=Unknown
	PodName string `json:"podName"`

	// TemplateName is the instance template assigned to this instance.
	// nil means that the template is unknown, while an empty string identifies the default template.
	//
	// +optional
	TemplateName *string `json:"templateName,omitempty"`

	// DesiredState describes whether the instance should be running (Active), is retained without running (Offline),
	// or is no longer allocated and is kept only while its runtime is still observed (Released).
	// An empty value from an older object is treated as Active.
	//
	// +optional
	// +kubebuilder:validation:Enum=Active;Offline;Released
	DesiredState InstanceDesiredState `json:"desiredState,omitempty"`

	// CurrentState describes whether the instance runtime is currently present, terminating, or absent.
	// An empty value from an older object is treated as Present because those entries represented observed instances.
	//
	// +optional
	// +kubebuilder:validation:Enum=Present;Terminating;Absent
	CurrentState InstanceCurrentState `json:"currentState,omitempty"`

	// Provisioned records that a Present or Terminating runtime has been observed for this instance.
	// Once true, it stays true while the status entry is retained. It does not indicate current presence,
	// readiness, or completion of provisioning work.
	//
	// +optional
	Provisioned bool `json:"provisioned,omitempty"`

	// DataLoaded records the tracked data-loading result. nil means no result is tracked,
	// false means loading is incomplete, and true means completion has been recorded.
	// Runtime health and restore conditions do not determine this value.
	//
	// +optional
	DataLoaded *bool `json:"dataLoaded,omitempty"`

	// MemberJoined records the tracked membership result. nil means no result is tracked and does not prove absence,
	// false records not joined, and true records joined. A successful leave can record false.
	// Runtime health and role do not determine this value.
	//
	// +optional
	MemberJoined *bool `json:"memberJoined,omitempty"`

	// CurrentRevision identifies the revision currently applied to this instance.
	// It is empty when CurrentState is Absent.
	//
	// +optional
	CurrentRevision string `json:"currentRevision,omitempty"`

	// UpdateRevision identifies the revision desired for an Active instance.
	// It is empty for Offline and Released instances.
	//
	// +optional
	UpdateRevision string `json:"updateRevision,omitempty"`

	// UpToDate indicates that the workload owner has observed the Active instance fully applied the current
	// InstanceSet desired state, including changes intentionally excluded from revision hashes.
	// It can be true only when DesiredState is Active and CurrentState is Present.
	//
	// +optional
	UpToDate bool `json:"upToDate,omitempty"`

	// Ready indicates whether the instance is ready to serve requests when CurrentState is Present.
	// It is independent of desired-state convergence reported by UpToDate.
	//
	// +optional
	Ready bool `json:"ready,omitempty"`

	// Available indicates whether the instance has remained ready for the required minimum duration when CurrentState is Present.
	// Available can be true only when Ready is true.
	// It is independent of desired-state convergence reported by UpToDate.
	//
	// +optional
	Available bool `json:"available,omitempty"`

	// Failed indicates whether the instance reports a terminal failure when CurrentState is Present. It is independent of
	// desired-state convergence.
	//
	// +optional
	Failed bool `json:"failed,omitempty"`

	// Represents the role observed for the instance when CurrentState is Present.
	//
	// +optional
	Role string `json:"role,omitempty"`

	// The config status observed for the instance when CurrentState is Present.
	//
	// +optional
	Configs []InstanceConfigStatus `json:"configs,omitempty"`

	// Represents whether storage for the instance is being expanded when CurrentState is Present.
	//
	// +optional
	VolumeExpansion bool `json:"volumeExpansion,omitempty"`
}

// InstanceDesiredState describes the allocation state desired by the InstanceSet for an instance identity.
type InstanceDesiredState string

const (
	InstanceDesiredStateActive   InstanceDesiredState = "Active"
	InstanceDesiredStateOffline  InstanceDesiredState = "Offline"
	InstanceDesiredStateReleased InstanceDesiredState = "Released"
)

// InstanceCurrentState describes the observed lifecycle state of an instance runtime.
type InstanceCurrentState string

const (
	InstanceCurrentStatePresent     InstanceCurrentState = "Present"
	InstanceCurrentStateTerminating InstanceCurrentState = "Terminating"
	InstanceCurrentStateAbsent      InstanceCurrentState = "Absent"
)

// EffectiveDesiredState returns DesiredState with the compatibility default for older persisted status entries.
func (s *InstanceStatus) EffectiveDesiredState() InstanceDesiredState {
	if s == nil || s.DesiredState == "" {
		return InstanceDesiredStateActive
	}
	return s.DesiredState
}

// EffectiveCurrentState returns CurrentState with the compatibility default for older persisted status entries.
func (s *InstanceStatus) EffectiveCurrentState() InstanceCurrentState {
	if s == nil || s.CurrentState == "" {
		return InstanceCurrentStatePresent
	}
	return s.CurrentState
}

type InstanceConfigStatus struct {
	// The name of the config.
	//
	// +kubebuilder:validation:Required
	Name string `json:"name"`

	// ConfigHash identifies the applied configuration. It is omitted while the applied
	// configuration cannot be confirmed.
	//
	// +optional
	ConfigHash *string `json:"configHash,omitempty"`

	// Reconfigure reports a failure or an unknown outcome of the synchronous reconfigure action
	// for the current target. It is cleared when the action succeeds or the target changes.
	// Its absence alone does not indicate that the configuration has been applied.
	//
	// +optional
	Reconfigure *ReconfigureStatus `json:"reconfigure,omitempty"`
}

// ReconfigureStatus describes a failure or an unknown outcome of a reconfigure action for one instance configuration.
type ReconfigureStatus struct {
	// ConfigHash identifies the target configuration for the reconfigure action.
	ConfigHash string `json:"configHash"`

	// Result distinguishes an explicit failure from an unknown outcome.
	//
	// +kubebuilder:validation:Enum=Failed;Unknown
	Result ReconfigureResult `json:"result"`

	// Reason is a machine-readable cause of the error.
	//
	// +optional
	Reason string `json:"reason,omitempty"`

	// Message describes the error.
	//
	// +optional
	Message string `json:"message,omitempty"`
}

// ReconfigureResult distinguishes a confirmed reconfigure action failure from an unknown outcome.
type ReconfigureResult string

const (
	ReconfigureFailed  ReconfigureResult = "Failed"
	ReconfigureUnknown ReconfigureResult = "Unknown"
)

// InstanceTemplateStatus aggregates the status of replicas for each InstanceTemplate
type InstanceTemplateStatus struct {
	// Name, the name of the InstanceTemplate.
	Name string `json:"name"`

	// Replicas is the number of replicas of the InstanceTemplate.
	// +optional
	Replicas int32 `json:"replicas,omitempty"`

	// ReadyReplicas is the number of Pods that have a Ready Condition.
	// +optional
	ReadyReplicas int32 `json:"readyReplicas,omitempty"`

	// AvailableReplicas is the number of Pods that ready for at least minReadySeconds.
	// +optional
	AvailableReplicas int32 `json:"availableReplicas,omitempty"`

	// currentReplicas is the number of instances created by the InstanceSet controller from the InstanceSet version
	// indicated by CurrentRevisions.
	CurrentReplicas int32 `json:"currentReplicas,omitempty"`

	// UpdatedReplicas is the number of Pods created by the InstanceSet controller from the InstanceSet version
	// indicated by UpdateRevisions.
	// +optional
	UpdatedReplicas int32 `json:"updatedReplicas,omitempty"`
}

type ConditionType string

const (
	// InstanceReady indicates whether an Instance is ready.
	// For an InstanceSet, it is True when every expected instance exists and is ready,
	// and False when any expected instance is missing or not ready.
	// Expected instances follow the replica and instance-template configuration.
	// The expected replica count is spec.replicas, which defaults to 1.
	// An explicit replica count of 0 makes this condition True.
	// Instances outside the expected set do not affect this condition.
	InstanceReady ConditionType = "InstanceReady"

	// InstanceAvailable indicates whether an Instance is ready and has remained ready
	// for at least spec.minReadySeconds seconds.
	// For an InstanceSet, it is True when every expected instance is available,
	// and False when any expected instance is missing or unavailable.
	// An explicit replica count of 0 makes this condition True.
	// Instances outside the expected set do not affect this condition.
	InstanceAvailable ConditionType = "InstanceAvailable"

	// InstanceFailure is added in an instance set when at least one of its instances(pods) is in a `Failed` phase.
	InstanceFailure ConditionType = "InstanceFailure"

	// InstanceRestore indicates whether the initial data restore for this Instance or InstanceSet has completed.
	InstanceRestore ConditionType = "Restore"

	// InstanceUpdateRestricted represents a ConditionType that indicates updates to an InstanceSet are blocked(when the
	// PodUpdatePolicy is set to StrictInPlace but the pods cannot be updated in-place).
	InstanceUpdateRestricted ConditionType = "InstanceUpdateRestricted"
)

const (
	// ReasonNotReady is a reason for condition InstanceReady.
	ReasonNotReady = "NotReady"

	// ReasonReady is a reason for condition InstanceReady.
	ReasonReady = "Ready"

	// ReasonNotAvailable is a reason for condition InstanceAvailable.
	ReasonNotAvailable = "NotAvailable"

	// ReasonAvailable is a reason for condition InstanceAvailable.
	ReasonAvailable = "Available"

	// ReasonInstanceFailure is a reason for condition InstanceFailure.
	ReasonInstanceFailure = "InstanceFailure"

	// ReasonRestoreCompleted is a reason for condition InstanceRestore.
	ReasonRestoreCompleted = "RestoreCompleted"

	// ReasonRestoreRunning is a reason for condition InstanceRestore.
	ReasonRestoreRunning = "RestoreRunning"

	// ReasonRestoreFailed is a reason for condition InstanceRestore.
	ReasonRestoreFailed = "RestoreFailed"

	// ReasonInstanceUpdateRestricted is a reason for condition InstanceUpdateRestricted.
	ReasonInstanceUpdateRestricted = "InstanceUpdateRestricted"
)

// IsInstancesReady gives Instance level 'ready' state when all instances are available
func (r *InstanceSet) IsInstancesReady() bool {
	if r == nil {
		return false
	}
	// check whether the cluster has been initialized
	if r.Status.ReadyInitReplicas != r.Status.InitReplicas {
		return false
	}
	// check whether latest spec has been sent to the underlying workload
	if r.Status.ObservedGeneration != r.Generation {
		return false
	}
	// check whether the underlying workload is ready
	if r.Spec.Replicas == nil {
		return false
	}
	replicas := *r.Spec.Replicas
	if r.Status.Replicas != replicas ||
		r.Status.ReadyReplicas != replicas ||
		r.Status.UpdatedReplicas != replicas {
		return false
	}
	// check availableReplicas only if minReadySeconds is set
	if r.Spec.MinReadySeconds > 0 && r.Status.AvailableReplicas != replicas {
		return false
	}

	return true
}

// IsInstanceSetReady gives InstanceSet level 'ready' state:
// 1. all instances are available
// 2. and all instances have role set (if they are role-ful)
func (r *InstanceSet) IsInstanceSetReady() bool {
	instancesReady := r.IsInstancesReady()
	if !instancesReady {
		return false
	}
	return r.IsRoleProbeDone()
}

func (r *InstanceSet) IsRoleProbeDone() bool {
	replicas := int(*r.Spec.Replicas)
	if len(r.Spec.Roles) == 0 {
		replicas = 0
	}
	cnt := 0
	for _, inst := range r.ActivePresentInstanceStatuses() {
		if len(inst.Role) > 0 {
			cnt++
		}
	}
	return cnt == replicas
}

// FindInstanceStatus returns the status entry for instanceName.
func (r *InstanceSet) FindInstanceStatus(instanceName string) *InstanceStatus {
	if r == nil {
		return nil
	}
	for i := range r.Status.InstanceStatus {
		if r.Status.InstanceStatus[i].PodName == instanceName {
			return &r.Status.InstanceStatus[i]
		}
	}
	return nil
}

// ActiveInstanceStatuses returns the allocated instances that should be online.
func (r *InstanceSet) ActiveInstanceStatuses() []*InstanceStatus {
	return r.instanceStatusesByDesiredState(InstanceDesiredStateActive)
}

// OfflineInstanceStatuses returns the allocated instances retained offline.
func (r *InstanceSet) OfflineInstanceStatuses() []*InstanceStatus {
	return r.instanceStatusesByDesiredState(InstanceDesiredStateOffline)
}

// RetainedInstanceStatuses returns all instances whose identity is retained by the InstanceSet.
func (r *InstanceSet) RetainedInstanceStatuses() []*InstanceStatus {
	if r == nil {
		return nil
	}
	result := make([]*InstanceStatus, 0, len(r.Status.InstanceStatus))
	for i := range r.Status.InstanceStatus {
		status := &r.Status.InstanceStatus[i]
		if desiredState := status.EffectiveDesiredState(); desiredState == InstanceDesiredStateActive || desiredState == InstanceDesiredStateOffline {
			result = append(result, status)
		}
	}
	return result
}

// ActivePresentInstanceStatuses returns Active instances whose runtime is currently Present.
func (r *InstanceSet) ActivePresentInstanceStatuses() []*InstanceStatus {
	if r == nil {
		return nil
	}
	result := make([]*InstanceStatus, 0, len(r.Status.InstanceStatus))
	for i := range r.Status.InstanceStatus {
		status := &r.Status.InstanceStatus[i]
		if status.EffectiveDesiredState() == InstanceDesiredStateActive && status.EffectiveCurrentState() == InstanceCurrentStatePresent {
			result = append(result, status)
		}
	}
	return result
}

// PresentInstanceStatuses returns instances whose current state is Present.
func (r *InstanceSet) PresentInstanceStatuses() []*InstanceStatus {
	if r == nil {
		return nil
	}
	result := make([]*InstanceStatus, 0, len(r.Status.InstanceStatus))
	for i := range r.Status.InstanceStatus {
		status := &r.Status.InstanceStatus[i]
		if status.EffectiveCurrentState() == InstanceCurrentStatePresent {
			result = append(result, status)
		}
	}
	return result
}

// HasPresentInstance reports whether instanceName currently identifies a Present instance.
func (r *InstanceSet) HasPresentInstance(instanceName string) bool {
	status := r.FindInstanceStatus(instanceName)
	return status != nil && status.EffectiveCurrentState() == InstanceCurrentStatePresent
}

func (r *InstanceSet) instanceStatusesByDesiredState(desiredState InstanceDesiredState) []*InstanceStatus {
	if r == nil {
		return nil
	}
	result := make([]*InstanceStatus, 0, len(r.Status.InstanceStatus))
	for i := range r.Status.InstanceStatus {
		status := &r.Status.InstanceStatus[i]
		if status.EffectiveDesiredState() == desiredState {
			result = append(result, status)
		}
	}
	return result
}
