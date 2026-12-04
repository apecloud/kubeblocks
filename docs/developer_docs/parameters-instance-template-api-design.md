# Parameters for InstanceTemplates

## Design status and scope

This proposal extends `ComponentParameter` and `ParameterView` with InstanceTemplate scope. The examples show proposed fields.

The implementation will deliver the API definitions, validation, generated artifacts, controllers, and behavioral tests together.

Each Component retains one `ComponentParameter`. Named overrides live in that object's `spec.instances`, following the `instances[].name` convention in Apps and Workloads. This design introduces no resource, annotation, intermediate object, or controller layer. Apps config changes remain a separate work item.

The design is based on commit `499cf66e81cefd710158266b135e669ad735b060`.

## Existing contracts

The existing APIs supply the inputs and status used by this design.

- `ComponentParameter.spec.initial` supplies create-only inputs. The API prevents changing or removing this field after creation.
- `ComponentParameter.spec.desired` supplies mutable inputs. Removing a desired override restores its initial setting or rendered default.
- `ParameterInputs` supports managed assignments, ordered `Set` and `Remove` updates, unmanaged file updates, and custom templates.
- `spec.configItemDetails` is the controller's existing execution model. Users declare named overrides in `spec.instances`.
- `status.configurationStatus` reports configuration progress and revisions. `observedGeneration` records which generation the controller has observed.
- `ParameterView` edits one logical config template and file within a `ComponentParameter`.

Source references are [ComponentParameter types](../../apis/parameters/v1alpha1/componentparameter_types.go), [ParameterView types](../../apis/parameters/v1alpha1/parameterview_types.go), and the [ComponentParameter controller](../../controllers/parameters/componentparameter_controller.go).

The [Component config renderer](../../controllers/apps/component/transformer_component_template.go) uses the Component's resolved logical configs. Its existing InstanceTemplate path supports config overrides and template operands such as service version. This proposal uses that supported path. An independent config-definition resolver for `InstanceTemplate.compDef` is outside this design.

## Target identity and ownership

`spec.instances[].name` identifies an entry in the current `Component.spec.instances`. The override applies to all current and future replicas of that template.

The list uses Kubernetes map-list semantics, keyed by `name`. Each name is unique, nonempty, and follows the existing Apps InstanceTemplate syntax and maximum length of 54 characters. Names have no wildcard or selector syntax. Changing a name withdraws the old target and requests the new target.

Component-wide inputs remain at the top level. They apply to every consumer that inherits the relevant configuration, including replicas outside named InstanceTemplates. An empty name is not a second way to address those inputs.

Parameters owns parameter intent, validation, rendering, and reconfiguration results. Apps owns managed config publication and workload intent. Workloads owns runtime application and replica lifecycle. Parameters must use the owning subsystem's supported contracts for progress and release. Consumers must not reconstruct target identities from ConfigMap names or parse private controller annotations.

## ComponentParameter inputs

Put the named override alongside the shared inputs.

```yaml
spec:
  initial:                         # Existing shared, create-only ParameterInputs.
    assignments:
      immutable_parameter: "initial-value"
  desired:                         # Existing shared, mutable ParameterInputs.
    assignments:
      parameter_a: "common-value"
  instances:                       # New optional map-list, keyed by name.
    - name: canary
      desired:                     # Optional existing ParameterInputs shape.
        assignments:
          parameter_a: "canary-value"
```

Each entry contains exactly `name` and optional `desired`. There is no `instances[].initial`. The existing shared `initial` contract remains unchanged. Named overrides cannot initialize or modify immutable parameters through a second initialization path.

All existing `ParameterInputs` fields are available inside a named `desired`:

| Field | Meaning within a named override |
| --- | --- |
| `assignments` | Managed parameter values for this InstanceTemplate. |
| `updates` | Ordered managed `Set` or `Remove` operations for this InstanceTemplate. |
| `unmanagedUpdates` | Existing template, file, and section operations for this InstanceTemplate. |
| `userConfigTemplates` | Existing custom-template overrides for this InstanceTemplate, keyed by logical config name. |

### Inheritance and precedence

The controller derives each target's effective inputs in this order:

1. Render the config through the supported Component config path, with the target's existing template operands.
2. Apply the shared `initial` inputs.
3. Apply the shared `desired` inputs.
4. Apply the target's `instances[].desired` inputs.

Each later explicit value overrides the earlier value for the same parameter. A named overlay affects only the configs and fields that it addresses. Other configs continue to inherit common inputs. A custom-template selection follows the same precedence, then the effective parameter inputs apply to the selected template.

Within each `ParameterInputs`, an update takes precedence over an assignment for the same parameter. When updates repeat a key, the last update wins. Existing unmanaged-operation ordering remains unchanged.

The omission of a named assignment or update restores inheritance for that parameter. Removing the entire named entry restores common inputs for that target. Removing a shared desired override restores the shared initial input or rendered default, unless a named override still supplies a value.

`Remove` explicitly deletes the parameter from the rendered configuration. A named `Remove` can therefore suppress a parameter inherited from common inputs. Removing that `Remove` operation restores inheritance. Immutable-parameter and final-config validation still apply.

For compatibility, this design preserves the implementation's current treatment of a null assignment as a removal. New examples use explicit `Remove` for deletion and omission for inheritance. The current assignment comment describes null as use of the default, but the controller normalizes null assignments and `Remove` to the same deletion value. This document does not change that existing behavior. See [normalization](../../controllers/parameters/componentparameter_controller_utils.go) and [remove encoding](../../pkg/parameters/remove_marker.go).

### Validation

Structural validation covers unique names, name syntax, and existing input shapes. A `Set` operation requires a value. `Remove` deletes a key without assigning a value. This design adds no new operation or parameter-key syntax.

The controller validates references and effective inputs against the supported Component config context. Validation includes the target name, managed parameter schema, immutable parameters, logical config names, files, sections, custom-template references, and final rendered configuration.

A named target must exist in `Component.spec.instances`. An unknown target produces a failed validation result for that named entry. The controller preserves the user's entry and applies none of its inputs to another target. A later Component update that creates the target allows reconciliation to resume.

An existing InstanceTemplate with zero replicas is a valid target. Its inputs remain declarative intent for later scale-up. Zero replicas require no successful runtime applications. They do not bypass reference or input validation.

Relevant Component and parameter dependency changes must wake the affected reconciliation. Temporary observation gaps remain retryable.

## Config identity and runtime application

Only configs addressed by explicit named inputs receive a scoped ConfigMap. Other configs retain their existing common binding. This selection follows input intent, even when a named override happens to produce the same bytes as the common config.

A scoped ConfigMap keeps a stable name across content and hash changes. Equal common and scoped bytes do not merge their identities. Removing named intent follows the withdrawal sequence below before the controller removes the scoped ConfigMap. The design uses existing config identity and ownership contracts. It adds no content-addressed resource or naming contract for clients to parse.

Existing dynamic reconfiguration and static reconfiguration or restart policies apply to scoped content changes. Changing the config source binding follows the existing workload replacement and rollout policy. A source change does not bypass that policy because the content hashes happen to match.

The same semantics apply when an InstanceSet manages Pods directly and when it delegates to Instance objects. Workloads remains responsible for runtime changes in both paths. Parameters does not add a separate Pod rollout or choose a target Kubernetes cluster.

Expected consumers follow the existing workload desired-state contract. Expected Active instances remain in the count while their runtime is absent or in transition. Offline and released instances do not count as expected applications. A temporary absence must not let a config report success before its expected Active consumers converge.

## Status and completion

The existing root fields remain. The proposed `status.instances` is a map-list keyed by the same InstanceTemplate name.

```yaml
status:
  observedGeneration: 12
  phase: Running
  configurationStatus:
    - name: database
      phase: Finished
      updateRevision: "common-revision"
      lastDoneRevision: "common-revision"
  instances:
    - name: canary
      phase: Running
      conditions: []
      configurationStatus:
        - name: database
          phase: Running
          updateRevision: "canary-new-revision"
          lastDoneRevision: "canary-old-revision"
```

Revision strings in this example are illustrative. Clients treat revision strings as opaque.

Each named status entry contains `name`, optional `phase`, optional `message`, optional `conditions`, and `configurationStatus`. Conditions use `metav1.Condition` and map-list semantics keyed by `type`. Named config entries reuse `ConfigTemplateItemDetailStatus`, including its existing reconciliation detail and revision fields. This design adds no per-Pod status or second inventory of every Apps InstanceTemplate.

The named `Valid` condition is `False` with reason `InvalidTarget` for an unknown target or `InvalidInput` for rejected inputs. It is `True` with reason `ValidInputs` after validation succeeds. Its `observedGeneration` refers to the ComponentParameter generation used for that validation. Valid inputs do not imply successful application. A temporarily unavailable validation dependency keeps `Valid` at `Unknown` with reason `DependencyNotReady` and resumes through the existing retry path.

Named status exists for entries in `spec.instances` and for prior entries whose withdrawal has not finished. Invalid user entries retain named status. Templates that inherit all common inputs without a named entry do not receive named parameter status.

Each named `configurationStatus` covers configs addressed by that named intent and configs still returning to inheritance. Shared and scoped expected and successful counts follow each config's binding. A template that overrides config A can still consume common config B. The controller counts that template's consumers in the status for common config B.

A config with no expected consumers has no runtime applications to await. A named override with zero replicas remains validated intent with zero expected applications.

### Revisions and observed progress

`updateRevision` identifies the effective config that the controller is trying to apply within that status entry. `lastDoneRevision` identifies the last successfully completed config application for that entry. A merge or validation failure does not advance `lastDoneRevision`.

The same revision text in different status entries does not make their results interchangeable. Named completion cannot be inferred from a common config's result. The controller associates each result with its target and effective config before it updates status.

`observedGeneration` retains its ComponentParameter reconciliation meaning. It does not promise that every field is current, that all dependencies have converged, or that application succeeded. Component changes can require work without a ComponentParameter generation change. The controller must invalidate affected progress and refresh effective revisions when it observes those changes. This design adds no `observedComponentGeneration` field and promises no atomic snapshot across resources.

The root phase aggregates common configs, named configs, and pending withdrawals. `Finished` requires successful completion of all current work. A failed named target prevents root success even when common configs have finished. A pending withdrawal prevents root success until inheritance and release converge.

Existing phases distinguish preparation, merge, application, retryable failure, paused failure, and completion. `Merged` means rendered intent is available. It is not runtime completion. A rejected named input uses `MergeFailed` and its `Valid` condition. Human-readable messages are not a contract for deciding success.

Independent config applications can complete at different times. This proposal adds no transaction across configs or targets. Status exposes partial progress, and retries continue from persisted state.

## Lifecycle and withdrawal

When a named entry changes, the last completed revision remains visible until the new effective config succeeds. A restart after publication resumes from persisted resources and status. Repeated reconciliation must not repeat harmful application steps.

When a named override is withdrawn, the controller restores inheritance before cleanup.

1. Record that the prior named configuration is returning to inheritance.
2. Derive and publish the target's effective common configuration.
3. Wait for expected Active consumers to converge and release the prior scoped binding through the owning subsystem's contract.
4. Clean obsolete Parameters-owned output and remove the withdrawn named status.

The controller retains enough existing status and owned output to resume this sequence after a restart. It must not discard the named status as soon as the spec entry disappears. Recreating the entry during withdrawal reconciles the current inputs and cancels obsolete cleanup work.

When the Apps InstanceTemplate is removed, Parameters stops publishing new intent for that target. Cleanup follows the existing downline policy. Instances that the InstanceSet is taking offline do not delay cleanup. Any instance that remains Active and must switch to inherited configuration still has to release the old binding. If the user retains the named parameter entry, its `Valid` condition reports `InvalidTarget`. If the user also removes that entry, the controller removes named status after cleanup completes.

A target name can later be reused. Reconciliation must re-evaluate the current target and desired inputs. A result from the removed target is not evidence that the new target has applied its config.

Deleting the ComponentParameter retains the existing ownership and deletion policy. Scoped output participates in the same recoverable cleanup. The design does not delete user-supplied custom templates.

## ParameterView selection

`ParameterView.spec.instanceTemplateName` is an optional InstanceTemplate selector. Omission or an empty string selects existing common parameter inputs. A nonempty value selects the corresponding named inputs in the referenced ComponentParameter.

```yaml
apiVersion: parameters.kubeblocks.io/v1alpha1
kind: ParameterView
metadata:
  name: demo-mysql-canary
spec:
  parameterRef:
    name: demo-mysql
  instanceTemplateName: canary
  templateName: database
  fileName: my.cnf
  mode: ReadWrite
```

`templateName` still selects the logical config template. `fileName` still selects its file. `parameterRef` retains its existing namespace rules.

The named target must exist in the Component. A named view can read inherited effective content before `spec.instances` contains an entry. A write creates or updates only that target's named desired inputs. A common view updates only common desired inputs and preserves named overrides.

The view's base, latest content, conflicts, resets, and submissions refer to the selected target, config, and file. The view derives submission outcomes from that target's config result. Another target's successful revision cannot complete the submission.

The view refreshes after named withdrawal or a shared change that affects inherited content. An unresolved edited draft retains the existing conflict behavior. A deleted or unknown target makes the named view invalid. The controller must not redirect the view to common inputs.

## User examples

These examples assume that the Component already has an InstanceTemplate named `canary`. Its parameter schema defines mutable `max_connections` and `slow_query_log` parameters in config `database`, file `my.cnf`.

### Try a parameter value on the canary

The common value remains 500. Every replica of `canary` uses 100, including replicas added later.

```yaml
apiVersion: parameters.kubeblocks.io/v1alpha1
kind: ComponentParameter
metadata:
  name: demo-mysql
spec:
  clusterName: demo
  componentName: mysql
  desired:
    assignments:
      max_connections: "500"
      slow_query_log: "1"
  instances:
    - name: canary
      desired:
        assignments:
          max_connections: "100"
```

Changing the common value to 600 preserves the canary value of 100. Removing the canary assignment makes the canary inherit 600 after reconciliation. Removing the named entry also returns all of its other parameter inputs to inheritance.

### Suppress an inherited key

This named update removes `slow_query_log` from the canary's rendered file. Other consumers retain the common value.

```yaml
spec:
  instances:
    - name: canary
      desired:
        updates:
          - type: Remove
            key: slow_query_log
```

Removing this update restores the common `slow_query_log` value. Assigning a null value is not the inheritance operation.

## Compatibility and delivery

Objects without `spec.instances` keep the existing common-input behavior. Views without `instanceTemplateName` keep their existing selection. Existing `initial`, desired-input ordering, immutable checks, null handling, and legacy parameter compatibility remain unchanged.

The implementation release must ship accepting APIs and supporting controllers together. Operators must not write the proposed fields while an older controller can reconcile the objects. This design requires no data migration for existing objects. A downgrade with active named intent requires withdrawing that intent and waiting for completion before installing controllers that do not support it.

## Implementation acceptance behaviors

The implementation must verify these behaviors through the API and reconciliation paths.

- A named canary override changes all of that template's replicas and leaves other consumers on common inputs. Later scale-up uses the same intent.
- Shared desired updates reach inheriting consumers per config. Named values remain in force, and unaffected configs stay inherited.
- Scoped ConfigMap names remain stable through content changes and equality with common content. Existing content-update, source-replacement, and rollout policies apply in both workload paths.
- Omission restores inheritance. Explicit `Remove` suppresses an inherited key. Existing null handling and immutable validation remain unchanged.
- Unknown names report scoped validation failure without changing common inputs. Creating the referenced template resumes the request. Duplicate and malformed names fail structural validation.
- Supported template operands, custom-template selection, managed updates, and unmanaged file updates retain their existing validation and rendering behavior.
- Zero-replica targets retain validated intent. Absent expected Active instances prevent premature success, while Offline and released instances do not enter application counts.
- A common success or matching revision string from another target cannot mask a named failure. Observation, merge, and runtime completion remain distinct.
- Removing named intent restores inheritance before cleanup. Restart and partial application preserve progress. Removed-template cleanup follows the existing downline policy without waiting for every old Pod deletion.
- A named view reads the selected effective content and writes only its named desired inputs. Conflict, reset, and submission results remain tied to that target.
- Existing objects and views with omitted new fields follow their previous behavior through the supported upgrade path.
