---
title: Parameters API Reference
description: Parameters API Reference
keywords: [parameters, api]
sidebar_position: 3
sidebar_label: Parameters
---
<br />
<p>Packages:</p>
<ul>
<li>
<a href="#parameters.kubeblocks.io%2fv1alpha1">parameters.kubeblocks.io/v1alpha1</a>
</li>
</ul>
<h2 id="parameters.kubeblocks.io/v1alpha1">parameters.kubeblocks.io/v1alpha1</h2>
Resource Types:
<ul><li>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameter">ComponentParameter</a>
</li><li>
<a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRenderer">ParamConfigRenderer</a>
</li><li>
<a href="#parameters.kubeblocks.io/v1alpha1.Parameter">Parameter</a>
</li><li>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterView">ParameterView</a>
</li><li>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinition">ParametersDefinition</a>
</li></ul>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentParameter">ComponentParameter
</h3>
<div>
<p>ComponentParameter is the Schema for the componentparameters API</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>apiVersion</code><br/>
string</td>
<td>
<code>parameters.kubeblocks.io/v1alpha1</code>
</td>
</tr>
<tr>
<td>
<code>kind</code><br/>
string
</td>
<td><code>ComponentParameter</code></td>
</tr>
<tr>
<td>
<code>metadata</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#objectmeta-v1-meta">
Kubernetes meta/v1.ObjectMeta
</a>
</em>
</td>
<td>
Refer to the Kubernetes API documentation for the fields of the
<code>metadata</code> field.
</td>
</tr>
<tr>
<td>
<code>spec</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterSpec">
ComponentParameterSpec
</a>
</em>
</td>
<td>
<br/>
<br/>
<table>
<tbody>
<tr>
<td>
<code>clusterName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the name of the Cluster that this configuration is associated with.</p>
</td>
</tr>
<tr>
<td>
<code>componentName</code><br/>
<em>
string
</em>
</td>
<td>
<p>Represents the name of the Component that this configuration pertains to.</p>
</td>
</tr>
<tr>
<td>
<code>configItemDetails</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetail">
[]ConfigTemplateItemDetail
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>ConfigItemDetails is the internal execution model derived and maintained by the controller.</p>
<p>It corresponds to configuration templates, resolved files, and effective
parameter/template overlays used by the reconcile pipeline.</p>
</td>
</tr>
<tr>
<td>
<code>initial</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">
ParameterInputs
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Initial provides the initial parameter inputs used when the managed runtime configuration is created.
It can only be supplied at creation and cannot be changed or removed afterward.
Managed assignments and updates may specify immutable parameters.</p>
</td>
</tr>
<tr>
<td>
<code>desired</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">
ParameterInputs
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Desired provides the current desired parameter inputs.</p>
<p>To restore a parameter&rsquo;s initial setting or template default, remove its assignment and any updates for that parameter from Desired.</p>
</td>
</tr>
<tr>
<td>
<code>instances</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameters">
[]InstanceTemplateParameters
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Instances overrides parameters for all replicas of each named InstanceTemplate.
Use overrides with mounted configs managed by Parameters on non-sharded Components.
Each override takes precedence over the corresponding Component setting.
Removing an override restores the Component setting.</p>
</td>
</tr>
</tbody>
</table>
</td>
</tr>
<tr>
<td>
<code>status</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterStatus">
ComponentParameterStatus
</a>
</em>
</td>
<td>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParamConfigRenderer">ParamConfigRenderer
</h3>
<div>
<p>Deprecated: retained for API compatibility only.</p>
<h1>ParamConfigRenderer is the Schema for the paramconfigrenderers API</h1>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>apiVersion</code><br/>
string</td>
<td>
<code>parameters.kubeblocks.io/v1alpha1</code>
</td>
</tr>
<tr>
<td>
<code>kind</code><br/>
string
</td>
<td><code>ParamConfigRenderer</code></td>
</tr>
<tr>
<td>
<code>metadata</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#objectmeta-v1-meta">
Kubernetes meta/v1.ObjectMeta
</a>
</em>
</td>
<td>
Refer to the Kubernetes API documentation for the fields of the
<code>metadata</code> field.
</td>
</tr>
<tr>
<td>
<code>spec</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRendererSpec">
ParamConfigRendererSpec
</a>
</em>
</td>
<td>
<br/>
<br/>
<table>
<tbody>
<tr>
<td>
<code>componentDef</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the ComponentDefinition custom resource (CR) that defines the Component&rsquo;s characteristics and behavior.
The value can represent an exact name, a name prefix, or a regular expression pattern.</p>
<p>For example:</p>
<ul>
<li>&ldquo;clickhouse-1.0.0&rdquo;: Matches the exact name &ldquo;clickhouse-1.0.0&rdquo;</li>
<li>&ldquo;clickhouse-1&rdquo;: Matches all names starting with &ldquo;clickhouse-1&rdquo;</li>
<li>&rdquo;^clickhouse-1\.\d+\.\d+$&ldquo;: Matches all names starting with &ldquo;clickhouse-1.&rdquo; followed by version numbers.</li>
</ul>
</td>
</tr>
<tr>
<td>
<code>serviceVersion</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>ServiceVersion specifies the version of the Service expected to be provisioned by this Component.
The version should follow the syntax and semantics of the &ldquo;Semantic Versioning&rdquo; specification (<a href="http://semver.org/">http://semver.org/</a>).
If no version is specified, the latest available version will be used.</p>
</td>
</tr>
<tr>
<td>
<code>parametersDefs</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the ParametersDefinition custom resource (CR) that defines the Component parameter&rsquo;s schema and behavior.</p>
</td>
</tr>
<tr>
<td>
<code>configs</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentConfigDescription">
[]ComponentConfigDescription
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the configuration files.</p>
</td>
</tr>
</tbody>
</table>
</td>
</tr>
<tr>
<td>
<code>status</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRendererStatus">
ParamConfigRendererStatus
</a>
</em>
</td>
<td>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.Parameter">Parameter
</h3>
<div>
<p>Deprecated: retained for API compatibility only.</p>
<h1>Parameter is the Schema for the parameters API</h1>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>apiVersion</code><br/>
string</td>
<td>
<code>parameters.kubeblocks.io/v1alpha1</code>
</td>
</tr>
<tr>
<td>
<code>kind</code><br/>
string
</td>
<td><code>Parameter</code></td>
</tr>
<tr>
<td>
<code>metadata</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#objectmeta-v1-meta">
Kubernetes meta/v1.ObjectMeta
</a>
</em>
</td>
<td>
Refer to the Kubernetes API documentation for the fields of the
<code>metadata</code> field.
</td>
</tr>
<tr>
<td>
<code>spec</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterSpec">
ParameterSpec
</a>
</em>
</td>
<td>
<br/>
<br/>
<table>
<tbody>
<tr>
<td>
<code>clusterName</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the Cluster resource that this operation is targeting.</p>
</td>
</tr>
<tr>
<td>
<code>componentParameters</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentParametersSpec">
[]ComponentParametersSpec
</a>
</em>
</td>
<td>
<p>Lists ComponentParametersSpec objects, each specifying a Component and its parameters and template updates.</p>
</td>
</tr>
</tbody>
</table>
</td>
</tr>
<tr>
<td>
<code>status</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterStatus">
ParameterStatus
</a>
</em>
</td>
<td>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterView">ParameterView
</h3>
<div>
<p>ParameterView is the Schema for the parameterviews API.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>apiVersion</code><br/>
string</td>
<td>
<code>parameters.kubeblocks.io/v1alpha1</code>
</td>
</tr>
<tr>
<td>
<code>kind</code><br/>
string
</td>
<td><code>ParameterView</code></td>
</tr>
<tr>
<td>
<code>metadata</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#objectmeta-v1-meta">
Kubernetes meta/v1.ObjectMeta
</a>
</em>
</td>
<td>
Refer to the Kubernetes API documentation for the fields of the
<code>metadata</code> field.
</td>
</tr>
<tr>
<td>
<code>spec</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSpec">
ParameterViewSpec
</a>
</em>
</td>
<td>
<br/>
<br/>
<table>
<tbody>
<tr>
<td>
<code>parameterRef</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#localobjectreference-v1-core">
Kubernetes core/v1.LocalObjectReference
</a>
</em>
</td>
<td>
<p>ParameterRef identifies the ComponentParameter edited through this view.</p>
</td>
</tr>
<tr>
<td>
<code>instanceTemplateName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>InstanceTemplateName selects an InstanceTemplate in the associated Component.
Omit this field or leave it empty to view and edit the shared Component parameters.
A named view shows the template&rsquo;s effective config. Edits in ReadWrite mode apply only to that template.
Create a separate view to select another InstanceTemplate.</p>
</td>
</tr>
<tr>
<td>
<code>templateName</code><br/>
<em>
string
</em>
</td>
<td>
<p>TemplateName identifies the config template inside the referenced ComponentParameter.</p>
</td>
</tr>
<tr>
<td>
<code>fileName</code><br/>
<em>
string
</em>
</td>
<td>
<p>FileName identifies the config file inside the selected template.</p>
</td>
</tr>
<tr>
<td>
<code>mode</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewMode">
ParameterViewMode
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Mode controls whether edits are allowed to be translated back into ComponentParameter patches.</p>
</td>
</tr>
<tr>
<td>
<code>resetToLatest</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>ResetToLatest requests the controller to discard the current draft in spec.content
and rebuild it from the latest observed effective content.</p>
<p>This is a reset-style action rather than a git-style rebase:
1. the current draft is dropped;
2. spec.content is reconstructed from status.latest;
3. status.base is advanced to the rebuilt content revision.</p>
</td>
</tr>
<tr>
<td>
<code>content</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewContent">
ParameterViewContent
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Content is the current user-facing document for the selected file.</p>
<p>Controllers treat Content as the user&rsquo;s current draft:
1. on initialization, Content is populated from the effective content and
   status.base and status.latest point to the same revision;
2. while status.base and status.latest remain equal, Content is based on the
   latest observed effective content;
3. when status.latest advances and Content is still only a projection of
   status.base, the controller may auto-refresh Content and move status.base
   forward to status.latest;
4. when the effective content changes after status.base and an edited ReadWrite
   draft differs semantically from the latest effective content, the controller
   reports Conflict and preserves Content and status.base until the draft is
resolved or resetToLatest is set.</p>
</td>
</tr>
</tbody>
</table>
</td>
</tr>
<tr>
<td>
<code>status</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewStatus">
ParameterViewStatus
</a>
</em>
</td>
<td>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParametersDefinition">ParametersDefinition
</h3>
<div>
<p>ParametersDefinition is the Schema for the parametersdefinitions API</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>apiVersion</code><br/>
string</td>
<td>
<code>parameters.kubeblocks.io/v1alpha1</code>
</td>
</tr>
<tr>
<td>
<code>kind</code><br/>
string
</td>
<td><code>ParametersDefinition</code></td>
</tr>
<tr>
<td>
<code>metadata</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#objectmeta-v1-meta">
Kubernetes meta/v1.ObjectMeta
</a>
</em>
</td>
<td>
Refer to the Kubernetes API documentation for the fields of the
<code>metadata</code> field.
</td>
</tr>
<tr>
<td>
<code>spec</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionSpec">
ParametersDefinitionSpec
</a>
</em>
</td>
<td>
<br/>
<br/>
<table>
<tbody>
<tr>
<td>
<code>componentDef</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the ComponentDefinition custom resource (CR) that defines the Component&rsquo;s characteristics and behavior.
The value can represent an exact name, a name prefix, or a regular expression pattern.</p>
</td>
</tr>
<tr>
<td>
<code>serviceVersion</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>ServiceVersion specifies the version of the Service expected to be provisioned by this Component.
The version should follow the syntax and semantics of the &ldquo;Semantic Versioning&rdquo; specification (<a href="http://semver.org/">http://semver.org/</a>).
If no version is specified, the latest available version will be used.</p>
</td>
</tr>
<tr>
<td>
<code>templateName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the name of the referenced config template.</p>
</td>
</tr>
<tr>
<td>
<code>fileName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the config file name in the config template.</p>
</td>
</tr>
<tr>
<td>
<code>fileFormatConfig</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.FileFormatConfig">
FileFormatConfig
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the format of the configuration file and any associated parameters that are specific to the chosen format.
Supported formats include <code>ini</code>, <code>xml</code>, <code>yaml</code>, <code>json</code>, <code>hcl</code>, <code>dotenv</code>, <code>properties</code>, and <code>toml</code>.</p>
</td>
</tr>
<tr>
<td>
<code>parametersSchema</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersSchema">
ParametersSchema
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Defines a list of parameters including their names, default values, descriptions,
types, and constraints (permissible values or the range of valid values).</p>
</td>
</tr>
<tr>
<td>
<code>reloadAction</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ReloadAction">
ReloadAction
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the dynamic reload (dynamic reconfiguration) actions supported by the engine.
When set, the controller executes the scripts defined in these actions to handle dynamic parameter updates.</p>
<p>Dynamic reloading is triggered only if both of the following conditions are met:</p>
<ol>
<li>The modified parameters are listed in the <code>dynamicParameters</code> field.
If <code>dynamicParameterSelectedPolicy</code> is set to &ldquo;all&rdquo;, modifications to <code>staticParameters</code>
can also trigger a reload.</li>
<li><code>reloadAction</code> is set.</li>
</ol>
<p>If <code>reloadAction</code> is not set or the modified parameters are not listed in <code>dynamicParameters</code>,
dynamic reloading will not be triggered.</p>
</td>
</tr>
<tr>
<td>
<code>deletedPolicy</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterDeletedPolicy">
ParameterDeletedPolicy
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the policy when parameter be removed.</p>
</td>
</tr>
<tr>
<td>
<code>mergeReloadAndRestart</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>Indicates whether to consolidate dynamic reload and restart actions into a single restart.</p>
<ul>
<li>If true, updates requiring both actions will result in only a restart, merging the actions.</li>
<li>If false, updates will trigger both actions executed sequentially: first dynamic reload, then restart.</li>
</ul>
<p>This flag allows for more efficient handling of configuration changes by potentially eliminating
an unnecessary reload step.</p>
</td>
</tr>
<tr>
<td>
<code>reloadStaticParamsBeforeRestart</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>Configures whether the dynamic reload specified in <code>reloadAction</code> applies only to dynamic parameters or
to all parameters (including static parameters).</p>
<ul>
<li>false (default): Only modifications to the dynamic parameters listed in <code>dynamicParameters</code>
will trigger a dynamic reload.</li>
<li>true: Modifications to both dynamic parameters listed in <code>dynamicParameters</code> and static parameters
listed in <code>staticParameters</code> will trigger a dynamic reload.
The &ldquo;all&rdquo; option is for certain engines that require static parameters to be set
via SQL statements before they can take effect on restart.</li>
</ul>
<p>When true, a synchronous template reconfigure ExecAction also processes changed
static parameters before restart. The per-key arguments, results and diagnostics
described under <code>dynamicParameters</code> apply even when the only change is a removal.</p>
</td>
</tr>
<tr>
<td>
<code>staticParameters</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>List static parameters.
Modifications to any of these parameters require a restart of the process to take effect.</p>
</td>
</tr>
<tr>
<td>
<code>dynamicParameters</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>List dynamic parameters.
These parameters can be reloaded without requiring a process restart.
For parameter updates via a ComponentDefinition config template, synchronous
reconfigure Exec receives one argument group per selected key. This includes
static keys when <code>reloadStaticParamsBeforeRestart</code> is enabled.</p>
<p><code>[key, value]</code> sets the rendered value, including a value restored from the template
after clearing an override. <code>[key, &quot;&quot;]</code> sets an empty string.
<code>[key]</code> requests removal of an explicit setting absent from the rendered file.
The addon decides the runtime effect and may accept the current value.
An empty argument list does not request removal.</p>
<p>For normal reconfigure Exec exits, 0 means success, 112 through 119 mean explicit
failure (<code>ActionFailed</code>, prefer 112), and all other nonzero codes mean an unknown
outcome (<code>OutcomeUnknown</code>, prefer 1). The addon must map client errors accordingly.
An unconfirmed result after a timeout, lost response or signal termination is unknown.
Each key is attempted once unless <code>retryPolicy</code> enables retries for both outcomes.
Success advances to the next key. Exhausting retries stops the batch and reports
the last attempt&rsquo;s result and diagnostic. Earlier changes may have taken effect.</p>
<p>Diagnostics are user-visible text and do not determine the outcome. The addon must
sanitize all Exec stderr, including on unexpected exits. Exclude parameter values,
credentials, raw client output and internal errors. The action may include the
parameter name in its sanitized diagnostic. KBAgent limits the message length
and does not infer parameter names from arguments.</p>
<p>If the config volume mount path can be resolved from the workload pod template,
KubeBlocks also guards the action with the target rendered file checksum.
When the mount path cannot be resolved, the action is invoked without the checksum guard.
HTTP and gRPC reconfigure actions are not currently supported for parameter updates.</p>
</td>
</tr>
<tr>
<td>
<code>immutableParameters</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Lists the parameters that cannot be modified once set.
These parameters may be specified by managed assignments and updates in ComponentParameter.spec.initial at creation.
Subsequent managed parameter updates are rejected during configuration merge and surface as a merge failure.</p>
</td>
</tr>
</tbody>
</table>
</td>
</tr>
<tr>
<td>
<code>status</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionStatus">
ParametersDefinitionStatus
</a>
</em>
</td>
<td>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.AutoTrigger">AutoTrigger
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ReloadAction">ReloadAction</a>)
</p>
<div>
<p>AutoTrigger automatically perform the reload when specified conditions are met.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>processName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>The name of the process.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.CfgFileFormat">CfgFileFormat
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.FileFormatConfig">FileFormatConfig</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewStatus">ParameterViewStatus</a>)
</p>
<div>
<p>CfgFileFormat defines formatter of configuration files.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;dotenv&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;hcl&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;ini&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;json&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;properties&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;props-plus&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;props-ultra&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;redis&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;toml&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;xml&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;yaml&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentConfigDescription">ComponentConfigDescription
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRendererSpec">ParamConfigRendererSpec</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>name</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the config file name in the config template.</p>
</td>
</tr>
<tr>
<td>
<code>templateName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the name of the referenced componentTemplateSpec.</p>
</td>
</tr>
<tr>
<td>
<code>fileFormatConfig</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.FileFormatConfig">
FileFormatConfig
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the format of the configuration file and any associated parameters that are specific to the chosen format.
Supported formats include <code>ini</code>, <code>xml</code>, <code>yaml</code>, <code>json</code>, <code>hcl</code>, <code>dotenv</code>, <code>properties</code>, and <code>toml</code>.</p>
<p>Each format may have its own set of parameters that can be configured.
For instance, when using the <code>ini</code> format, you can specify the section name.</p>
<p>Example:</p>
<pre><code>fileFormatConfig:
 format: ini
 iniConfig:
   sectionName: mysqld
</code></pre>
</td>
</tr>
<tr>
<td>
<code>reRenderResourceTypes</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.RerenderResourceType">
[]RerenderResourceType
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies whether the configuration needs to be re-rendered after v-scale or h-scale operations to reflect changes.</p>
<p>In some scenarios, the configuration may need to be updated to reflect the changes in resource allocation
or cluster topology. Examples:</p>
<ul>
<li>Redis: adjust maxmemory after v-scale operation.</li>
<li>MySQL: increase max connections after v-scale operation.</li>
<li>Zookeeper: update zoo.cfg with new node addresses after h-scale operation.</li>
</ul>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentParameterSpec">ComponentParameterSpec
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameter">ComponentParameter</a>)
</p>
<div>
<p>ComponentParameterSpec defines the desired and execution state of ComponentParameter.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>clusterName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the name of the Cluster that this configuration is associated with.</p>
</td>
</tr>
<tr>
<td>
<code>componentName</code><br/>
<em>
string
</em>
</td>
<td>
<p>Represents the name of the Component that this configuration pertains to.</p>
</td>
</tr>
<tr>
<td>
<code>configItemDetails</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetail">
[]ConfigTemplateItemDetail
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>ConfigItemDetails is the internal execution model derived and maintained by the controller.</p>
<p>It corresponds to configuration templates, resolved files, and effective
parameter/template overlays used by the reconcile pipeline.</p>
</td>
</tr>
<tr>
<td>
<code>initial</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">
ParameterInputs
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Initial provides the initial parameter inputs used when the managed runtime configuration is created.
It can only be supplied at creation and cannot be changed or removed afterward.
Managed assignments and updates may specify immutable parameters.</p>
</td>
</tr>
<tr>
<td>
<code>desired</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">
ParameterInputs
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Desired provides the current desired parameter inputs.</p>
<p>To restore a parameter&rsquo;s initial setting or template default, remove its assignment and any updates for that parameter from Desired.</p>
</td>
</tr>
<tr>
<td>
<code>instances</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameters">
[]InstanceTemplateParameters
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Instances overrides parameters for all replicas of each named InstanceTemplate.
Use overrides with mounted configs managed by Parameters on non-sharded Components.
Each override takes precedence over the corresponding Component setting.
Removing an override restores the Component setting.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentParameterStatus">ComponentParameterStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameter">ComponentParameter</a>)
</p>
<div>
<p>ComponentParameterStatus defines the observed state of ComponentConfiguration</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>observedGeneration</code><br/>
<em>
int64
</em>
</td>
<td>
<em>(Optional)</em>
<p>ObservedGeneration is the most recent ComponentParameter generation observed by the controller.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterPhase">
ParameterPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Phase summarizes parameter updates for the Component.</p>
<p>Possible values include &ldquo;Creating&rdquo;, &ldquo;Init&rdquo;, &ldquo;Running&rdquo;, &ldquo;Pending&rdquo;, &ldquo;Merged&rdquo;, &ldquo;MergeFailed&rdquo;, &ldquo;FailedAndPause&rdquo;,
&ldquo;Upgrading&rdquo;, &ldquo;Deleting&rdquo;, &ldquo;FailedAndRetry&rdquo;, &ldquo;Finished&rdquo;.</p>
</td>
</tr>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Provides a description of any abnormal status.</p>
</td>
</tr>
<tr>
<td>
<code>conditions</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#condition-v1-meta">
[]Kubernetes meta/v1.Condition
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Conditions describes the observed state of the Component&rsquo;s parameter configuration.</p>
</td>
</tr>
<tr>
<td>
<code>validation</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterValidationStatus">
ParameterValidationStatus
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Validation reports errors in individual parameter names and values.</p>
</td>
</tr>
<tr>
<td>
<code>configurationStatus</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetailStatus">
[]ConfigTemplateItemDetailStatus
</a>
</em>
</td>
<td>
<p>ConfigurationItemStatus reports updates to each shared Component config.</p>
</td>
</tr>
<tr>
<td>
<code>instances</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameterStatus">
[]InstanceTemplateParameterStatus
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Instances reports the status of parameter changes for each InstanceTemplate with overrides.
After you remove overrides, the status tracks progress until the affected instances use the shared settings.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentParameters">ComponentParameters
(<code>map[string]*string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParametersSpec">ComponentParametersSpec</a>)
</p>
<div>
</div>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentParametersSpec">ComponentParametersSpec
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterSpec">ParameterSpec</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>componentName</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the Component.</p>
</td>
</tr>
<tr>
<td>
<code>parameters</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameters">
ComponentParameters
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the user-defined configuration template or parameters.</p>
</td>
</tr>
<tr>
<td>
<code>userConfigTemplates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateExtension">
map[string]github.com/apecloud/kubeblocks/apis/parameters/v1alpha1.ConfigTemplateExtension
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the user-defined configuration template.</p>
<p>When provided, the <code>importTemplateRef</code> overrides the default configuration template
specified in <code>configSpec.templateRef</code>.
This allows users to customize the configuration template according to their specific requirements.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ComponentReconfiguringStatus">ComponentReconfiguringStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterStatus">ParameterStatus</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>componentName</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the Component.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterPhase">
ParameterPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Indicates the current status of the configuration item.</p>
<p>Possible values include &ldquo;Creating&rdquo;, &ldquo;Init&rdquo;, &ldquo;Running&rdquo;, &ldquo;Pending&rdquo;, &ldquo;Merged&rdquo;, &ldquo;MergeFailed&rdquo;, &ldquo;FailedAndPause&rdquo;,
&ldquo;Upgrading&rdquo;, &ldquo;Deleting&rdquo;, &ldquo;FailedAndRetry&rdquo;, &ldquo;Finished&rdquo;.</p>
</td>
</tr>
<tr>
<td>
<code>parameterStatus</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ReconfiguringStatus">
[]ReconfiguringStatus
</a>
</em>
</td>
<td>
<p>Describes the status of the component reconfiguring.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ConfigTemplateExtension">ConfigTemplateExtension
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParametersSpec">ComponentParametersSpec</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetail">ConfigTemplateItemDetail</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">ParameterInputs</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ReconfiguringStatus">ReconfiguringStatus</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>templateRef</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the referenced configuration template ConfigMap object.</p>
</td>
</tr>
<tr>
<td>
<code>namespace</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the namespace of the referenced configuration template ConfigMap object.
An empty namespace is equivalent to the &ldquo;default&rdquo; namespace.</p>
</td>
</tr>
<tr>
<td>
<code>policy</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.MergedPolicy">
MergedPolicy
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Defines the strategy for merging externally imported templates into component templates.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetail">ConfigTemplateItemDetail
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterSpec">ComponentParameterSpec</a>)
</p>
<div>
<p>ConfigTemplateItemDetail corresponds to settings of a configuration template (a ConfigMap).</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>name</code><br/>
<em>
string
</em>
</td>
<td>
<p>Defines the unique identifier of the configuration template.</p>
<p>It must be a string of maximum 63 characters, and can only include lowercase alphanumeric characters,
hyphens, and periods.
The name must start and end with an alphanumeric character.</p>
</td>
</tr>
<tr>
<td>
<code>payload</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.Payload">
Payload
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Deprecated: retained for API compatibility only.</p>
</td>
</tr>
<tr>
<td>
<code>configSpec</code><br/>
<em>
<a href="cluster.md#apps.kubeblocks.io/v1.ComponentFileTemplate">
github.com/apecloud/kubeblocks/apis/apps/v1.ComponentFileTemplate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the name of the configuration template (a ConfigMap), ConfigConstraint, and other miscellaneous options.</p>
<p>The configuration template is a ConfigMap that contains multiple configuration files.
Each configuration file is stored as a key-value pair within the ConfigMap.</p>
<p>ConfigConstraint allows defining constraints and validation rules for configuration parameters.
It ensures that the configuration adheres to certain requirements and limitations.</p>
</td>
</tr>
<tr>
<td>
<code>userConfigTemplates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateExtension">
ConfigTemplateExtension
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the user-defined configuration template.</p>
<p>When provided, the <code>importTemplateRef</code> overrides the default configuration template
specified in <code>configSpec.templateRef</code>.
This allows users to customize the configuration template according to their specific requirements.</p>
</td>
</tr>
<tr>
<td>
<code>configFileParams</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersInFile">
map[string]github.com/apecloud/kubeblocks/apis/parameters/v1alpha1.ParametersInFile
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the user-defined configuration parameters.</p>
<p>When provided, the parameter values in <code>configFileParams</code> override the default configuration parameters.
This allows users to override the default configuration according to their specific needs.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetailStatus">ConfigTemplateItemDetailStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterStatus">ComponentParameterStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameterStatus">InstanceTemplateParameterStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ReconfiguringStatus">ReconfiguringStatus</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>name</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the configuration template. It is a required field and must be a string of maximum 63 characters.
The name should only contain lowercase alphanumeric characters, hyphens, or periods. It should start and end with an alphanumeric character.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterPhase">
ParameterPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Indicates the current status of the configuration item.</p>
<p>Possible values include &ldquo;Creating&rdquo;, &ldquo;Init&rdquo;, &ldquo;Running&rdquo;, &ldquo;Pending&rdquo;, &ldquo;Merged&rdquo;, &ldquo;MergeFailed&rdquo;, &ldquo;FailedAndPause&rdquo;,
&ldquo;Upgrading&rdquo;, &ldquo;Deleting&rdquo;, &ldquo;FailedAndRetry&rdquo;, &ldquo;Finished&rdquo;.</p>
</td>
</tr>
<tr>
<td>
<code>lastDoneRevision</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the last completed revision of the configuration item. This field is optional.</p>
</td>
</tr>
<tr>
<td>
<code>updateRevision</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>UpdateRevision records the ComponentParameter generation as a decimal string
when the controller publishes this template. Templates that the controller
does not republish can retain an earlier revision.</p>
</td>
</tr>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Provides a description of any abnormal status. This field is optional.</p>
</td>
</tr>
<tr>
<td>
<code>reconcileDetail</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ReconcileDetail">
ReconcileDetail
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Provides detailed information about the execution of the configuration change. This field is optional.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.FileFormatConfig">FileFormatConfig
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentConfigDescription">ComponentConfigDescription</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionSpec">ParametersDefinitionSpec</a>)
</p>
<div>
<p>FileFormatConfig specifies the format of the configuration file and any associated parameters
that are specific to the chosen format.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>FormatterAction</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.FormatterAction">
FormatterAction
</a>
</em>
</td>
<td>
<p>
(Members of <code>FormatterAction</code> are embedded into this type.)
</p>
<em>(Optional)</em>
<p>Each format may have its own set of parameters that can be configured.
For instance, when using the <code>ini</code> format, you can specify the section name.</p>
</td>
</tr>
<tr>
<td>
<code>format</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.CfgFileFormat">
CfgFileFormat
</a>
</em>
</td>
<td>
<p>The config file format. Valid values are <code>ini</code>, <code>xml</code>, <code>yaml</code>, <code>json</code>,
<code>hcl</code>, <code>dotenv</code>, <code>properties</code> and <code>toml</code>. Each format has its own characteristics and use cases.</p>
<ul>
<li>ini: is a text-based content with a structure and syntax comprising key–value pairs for properties, reference wiki: <a href="https://en.wikipedia.org/wiki/INI_file">https://en.wikipedia.org/wiki/INI_file</a></li>
<li>xml: refers to wiki: <a href="https://en.wikipedia.org/wiki/XML">https://en.wikipedia.org/wiki/XML</a></li>
<li>yaml: supports for complex data types and structures.</li>
<li>json: refers to wiki: <a href="https://en.wikipedia.org/wiki/JSON">https://en.wikipedia.org/wiki/JSON</a></li>
<li>hcl: The HashiCorp Configuration Language (HCL) is a configuration language authored by HashiCorp, reference url: <a href="https://www.linode.com/docs/guides/introduction-to-hcl/">https://www.linode.com/docs/guides/introduction-to-hcl/</a></li>
<li>dotenv: is a plain text file with simple key–value pairs, reference wiki: <a href="https://en.wikipedia.org/wiki/Configuration_file#MS-DOS">https://en.wikipedia.org/wiki/Configuration_file#MS-DOS</a></li>
<li>properties: a file extension mainly used in Java, reference wiki: <a href="https://en.wikipedia.org/wiki/.properties">https://en.wikipedia.org/wiki/.properties</a></li>
<li>toml: refers to wiki: <a href="https://en.wikipedia.org/wiki/TOML">https://en.wikipedia.org/wiki/TOML</a></li>
<li>props-plus: a file extension mainly used in Java, supports CamelCase(e.g: brokerMaxConnectionsPerIp)</li>
</ul>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.FormatterAction">FormatterAction
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.FileFormatConfig">FileFormatConfig</a>)
</p>
<div>
<p>FormatterAction configures format-specific options for different configuration file format.
Note: Only one of its members should be specified at any given time.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>iniConfig</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.IniConfig">
IniConfig
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Holds options specific to the &lsquo;ini&rsquo; file format.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ImageMapping">ImageMapping
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ToolConfig">ToolConfig</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>serviceVersions</code><br/>
<em>
[]string
</em>
</td>
<td>
<p>ServiceVersions is a list of service versions that this mapping applies to.</p>
</td>
</tr>
<tr>
<td>
<code>image</code><br/>
<em>
string
</em>
</td>
<td>
<p>Image is the container image addresses to use for the matched service versions.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.IniConfig">IniConfig
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.FormatterAction">FormatterAction</a>)
</p>
<div>
<p>IniConfig holds options specific to the &lsquo;ini&rsquo; file format.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>sectionName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>A string that describes the name of the ini section.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.InitialParameters">InitialParameters
(<code>map[string]github.com/apecloud/kubeblocks/apis/parameters/v1alpha1.ParameterInputs</code> alias)</h3>
<div>
<p>InitialParameters describes the initialization overlays keyed by cluster sub-resource name,
such as a component or sharding item name.</p>
</div>
<h3 id="parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameterStatus">InstanceTemplateParameterStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterStatus">ComponentParameterStatus</a>)
</p>
<div>
<p>InstanceTemplateParameterStatus reports parameter update status for one InstanceTemplate.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>name</code><br/>
<em>
string
</em>
</td>
<td>
<p>Name is the name of the InstanceTemplate.</p>
</td>
</tr>
<tr>
<td>
<code>conditions</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#condition-v1-meta">
[]Kubernetes meta/v1.Condition
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Conditions includes Valid, which reports whether the template and its parameter overrides are valid.</p>
</td>
</tr>
<tr>
<td>
<code>configurationStatus</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetailStatus">
[]ConfigTemplateItemDetailStatus
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>ConfigurationItemStatus reports the update status of each affected config.
Application counts cover the instances of this InstanceTemplate that use the config.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameters">InstanceTemplateParameters
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterSpec">ComponentParameterSpec</a>)
</p>
<div>
<p>InstanceTemplateParameters provides parameter overrides for one InstanceTemplate.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>name</code><br/>
<em>
string
</em>
</td>
<td>
<p>Name is the name of an InstanceTemplate in the associated Component.</p>
</td>
</tr>
<tr>
<td>
<code>desired</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">
ParameterInputs
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Desired sets or removes parameters for this InstanceTemplate.
To inherit a Component setting, omit the assignment and any updates for that parameter.
A null assignment has the same effect as an omitted assignment.
A Remove update deletes the parameter from the effective config.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.MergedPolicy">MergedPolicy
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateExtension">ConfigTemplateExtension</a>)
</p>
<div>
<p>MergedPolicy defines how to merge external imported templates into component templates.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;none&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;add&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;patch&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;replace&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParamConfigRendererSpec">ParamConfigRendererSpec
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRenderer">ParamConfigRenderer</a>)
</p>
<div>
<p>ParamConfigRendererSpec defines the desired state of ParamConfigRenderer</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>componentDef</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the ComponentDefinition custom resource (CR) that defines the Component&rsquo;s characteristics and behavior.
The value can represent an exact name, a name prefix, or a regular expression pattern.</p>
<p>For example:</p>
<ul>
<li>&ldquo;clickhouse-1.0.0&rdquo;: Matches the exact name &ldquo;clickhouse-1.0.0&rdquo;</li>
<li>&ldquo;clickhouse-1&rdquo;: Matches all names starting with &ldquo;clickhouse-1&rdquo;</li>
<li>&rdquo;^clickhouse-1\.\d+\.\d+$&ldquo;: Matches all names starting with &ldquo;clickhouse-1.&rdquo; followed by version numbers.</li>
</ul>
</td>
</tr>
<tr>
<td>
<code>serviceVersion</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>ServiceVersion specifies the version of the Service expected to be provisioned by this Component.
The version should follow the syntax and semantics of the &ldquo;Semantic Versioning&rdquo; specification (<a href="http://semver.org/">http://semver.org/</a>).
If no version is specified, the latest available version will be used.</p>
</td>
</tr>
<tr>
<td>
<code>parametersDefs</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the ParametersDefinition custom resource (CR) that defines the Component parameter&rsquo;s schema and behavior.</p>
</td>
</tr>
<tr>
<td>
<code>configs</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentConfigDescription">
[]ComponentConfigDescription
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the configuration files.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParamConfigRendererStatus">ParamConfigRendererStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRenderer">ParamConfigRenderer</a>)
</p>
<div>
<p>ParamConfigRendererStatus defines the observed state of ParamConfigRenderer</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>observedGeneration</code><br/>
<em>
int64
</em>
</td>
<td>
<em>(Optional)</em>
<p>The most recent generation number of the ParamsDesc object that has been observed by the controller.</p>
</td>
</tr>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Provides additional information about the current phase.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersDescPhase">
ParametersDescPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the status of the configuration template.
When set to PDAvailablePhase, the ParamsDesc can be referenced by ComponentDefinition.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterDeletedMethod">ParameterDeletedMethod
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterDeletedPolicy">ParameterDeletedPolicy</a>)
</p>
<div>
<p>Deprecated: It is retained for API compatibility with existing ParametersDefinition objects.</p>
<p>ParameterDeletedMethod defines how to handle parameter remove</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;RestoreToDefault&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Reset&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterDeletedPolicy">ParameterDeletedPolicy
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionSpec">ParametersDefinitionSpec</a>)
</p>
<div>
<p>Deprecated: It is retained for API compatibility with existing ParametersDefinition objects.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>deletedMethod</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterDeletedMethod">
ParameterDeletedMethod
</a>
</em>
</td>
<td>
<p>Specifies the method to handle the deletion of a parameter.
If set to &ldquo;RestoreToDefault&rdquo;, the parameter will be restored to its default value,
which requires engine support, such as pg.
If set to &ldquo;Reset&rdquo;, the parameter will be re-rendered through the configuration template.</p>
</td>
</tr>
<tr>
<td>
<code>defaultValue</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the value to use if DeletedMethod is RestoreToDefault.
Example: pg
SET configuration_parameter TO DEFAULT;</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterInputs">ParameterInputs
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterSpec">ComponentParameterSpec</a>, <a href="#parameters.kubeblocks.io/v1alpha1.InstanceTemplateParameters">InstanceTemplateParameters</a>)
</p>
<div>
<p>ParameterInputs describes user-provided parameter inputs and template overrides.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>assignments</code><br/>
<em>
map[string]*string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the values to set for the component&rsquo;s parameters.</p>
<p>A null value lets the parameter use its default when there is no explicit update for it.</p>
</td>
</tr>
<tr>
<td>
<code>updates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterUpdate">
[]ParameterUpdate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Lists the parameters to set or remove.</p>
<p>If a parameter has both an assignment and an update, the update takes precedence.
If it has multiple updates, the last one takes precedence.</p>
</td>
</tr>
<tr>
<td>
<code>unmanagedUpdates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.UnmanagedParameterUpdate">
[]UnmanagedParameterUpdate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>UnmanagedUpdates is the advanced path for parameters not defined in ParametersDefinition.</p>
</td>
</tr>
<tr>
<td>
<code>userConfigTemplates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateExtension">
map[string]github.com/apecloud/kubeblocks/apis/parameters/v1alpha1.ConfigTemplateExtension
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Templates are user-provided template overrides keyed by config template name.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterPhase">ParameterPhase
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterStatus">ComponentParameterStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ComponentReconfiguringStatus">ComponentReconfiguringStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetailStatus">ConfigTemplateItemDetailStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParameterStatus">ParameterStatus</a>)
</p>
<div>
<p>ParameterPhase defines the Configuration FSM phase</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;Creating&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Deleting&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;FailedAndPause&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;FailedAndRetry&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Finished&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Init&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;MergeFailed&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Merged&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Pending&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Running&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Upgrading&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterSpec">ParameterSpec
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.Parameter">Parameter</a>)
</p>
<div>
<p>ParameterSpec defines the desired state of Parameter</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>clusterName</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the Cluster resource that this operation is targeting.</p>
</td>
</tr>
<tr>
<td>
<code>componentParameters</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentParametersSpec">
[]ComponentParametersSpec
</a>
</em>
</td>
<td>
<p>Lists ComponentParametersSpec objects, each specifying a Component and its parameters and template updates.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterStatus">ParameterStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.Parameter">Parameter</a>)
</p>
<div>
<p>ParameterStatus defines the observed state of Parameter</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Provides a description of any abnormal status.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterPhase">
ParameterPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Indicates the current status of the configuration item.</p>
<p>Possible values include &ldquo;Creating&rdquo;, &ldquo;Init&rdquo;, &ldquo;Running&rdquo;, &ldquo;Pending&rdquo;, &ldquo;Merged&rdquo;, &ldquo;MergeFailed&rdquo;, &ldquo;FailedAndPause&rdquo;,
&ldquo;Upgrading&rdquo;, &ldquo;Deleting&rdquo;, &ldquo;FailedAndRetry&rdquo;, &ldquo;Finished&rdquo;.</p>
</td>
</tr>
<tr>
<td>
<code>observedGeneration</code><br/>
<em>
int64
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the latest generation observed for this
ClusterDefinition. It corresponds to the ConfigConstraint&rsquo;s generation, which is
updated by the API Server.</p>
</td>
</tr>
<tr>
<td>
<code>componentReconfiguringStatus</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ComponentReconfiguringStatus">
[]ComponentReconfiguringStatus
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Records the status of a reconfiguring operation if <code>opsRequest.spec.type</code> equals to &ldquo;Reconfiguring&rdquo;.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterUpdate">ParameterUpdate
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">ParameterInputs</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmission">ParameterViewSubmission</a>, <a href="#parameters.kubeblocks.io/v1alpha1.UnmanagedParameterSectionUpdate">UnmanagedParameterSectionUpdate</a>)
</p>
<div>
<p>ParameterUpdate is an explicit parameter update.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>type</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterUpdateType">
ParameterUpdateType
</a>
</em>
</td>
<td>
<p>Type defines the update type.</p>
</td>
</tr>
<tr>
<td>
<code>key</code><br/>
<em>
string
</em>
</td>
<td>
<p>Key is the logical parameter key defined in ParametersDefinition.</p>
</td>
</tr>
<tr>
<td>
<code>value</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Value is used by set/update style operations.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterUpdateType">ParameterUpdateType
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterUpdate">ParameterUpdate</a>)
</p>
<div>
<p>ParameterUpdateType defines supported parameter update types.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;Remove&#34;</p></td>
<td><p>ParameterUpdateRemove deletes the key from the rendered configuration.</p>
</td>
</tr><tr><td><p>&#34;Set&#34;</p></td>
<td><p>ParameterUpdateSet assigns the supplied value to the key in the rendered configuration. A value is required.</p>
</td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterValidationError">ParameterValidationError
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterValidationStatus">ParameterValidationStatus</a>)
</p>
<div>
<p>ParameterValidationError describes a rejected parameter name or value.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>parameter</code><br/>
<em>
string
</em>
</td>
<td>
<p>Parameter is the parameter name, without any array assignment prefix.</p>
</td>
</tr>
<tr>
<td>
<code>reason</code><br/>
<em>
string
</em>
</td>
<td>
<p>Reason identifies why the input failed validation. UnknownParameter means the parameter is absent
from the schema. InvalidValue means the value violates the parameter&rsquo;s schema.</p>
</td>
</tr>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<p>Message describes the rejected input and the validation error.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterValidationStatus">ParameterValidationStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentParameterStatus">ComponentParameterStatus</a>)
</p>
<div>
<p>ParameterValidationStatus describes individual parameter validation errors for a ComponentParameter generation.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>observedGeneration</code><br/>
<em>
int64
</em>
</td>
<td>
<p>ObservedGeneration identifies the ComponentParameter generation described by these errors.</p>
</td>
</tr>
<tr>
<td>
<code>errors</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterValidationError">
[]ParameterValidationError
</a>
</em>
</td>
<td>
<p>Errors lists the rejected parameter names or values for the observed generation.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewContent">ParameterViewContent
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSpec">ParameterViewSpec</a>)
</p>
<div>
<p>ParameterViewContent describes the editable document shown to users.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>type</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewContentType">
ParameterViewContentType
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Type declares how Text should be parsed and rendered.</p>
</td>
</tr>
<tr>
<td>
<code>text</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Text is the user-facing document content.</p>
<p>When type is PlainText, Text is the raw editable file content.
When type is MarkerLine, each line is expected to begin with a marker such as
&ldquo;[D]&rdquo;, &ldquo;[S]&rdquo;, &ldquo;[I]&rdquo;, or &ldquo;[U]&rdquo;. The controller is responsible for parsing the
view document into raw file content before translating edits into ComponentParameter
patches.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewContentMarker">ParameterViewContentMarker
(<code>string</code> alias)</h3>
<div>
<p>ParameterViewContentMarker indicates how a marker line should be interpreted.</p>
<p>D means a dynamic parameter managed by ParametersDefinition.
S means a static parameter managed by ParametersDefinition.
I means an immutable parameter that is rendered but not editable.
U means unmanaged content such as comments, section headers, blank lines, or
file fragments that are not defined by the current ParametersDefinition.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;D&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;I&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;S&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;U&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewContentType">ParameterViewContentType
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewContent">ParameterViewContent</a>)
</p>
<div>
<p>ParameterViewContentType defines how ParameterView content should be interpreted.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;MarkerLine&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;PlainText&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewMode">ParameterViewMode
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSpec">ParameterViewSpec</a>)
</p>
<div>
<p>ParameterViewMode defines whether a ParameterView can be edited.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;ReadOnly&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;ReadWrite&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewPhase">ParameterViewPhase
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewStatus">ParameterViewStatus</a>)
</p>
<div>
<p>ParameterViewPhase defines the current lifecycle state of a ParameterView.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;Applying&#34;</p></td>
<td><p>ParameterViewApplyingPhase means the controller has already derived and
submitted desired parameter updates from the current draft and is waiting
for the effective content to catch up.</p>
</td>
</tr><tr><td><p>&#34;Conflict&#34;</p></td>
<td><p>ParameterViewConflictPhase means the preserved draft in spec.content is
based on an older revision and the controller cannot automatically move it
forward to the latest observed effective content revision.</p>
</td>
</tr><tr><td><p>&#34;Invalid&#34;</p></td>
<td><p>ParameterViewInvalidPhase means the current view or draft cannot be
processed, for example because the reference is invalid, the content type
is unsupported, or the draft cannot be translated into a valid desired
parameter patch.</p>
</td>
</tr><tr><td><p>&#34;Synced&#34;</p></td>
<td><p>ParameterViewSyncedPhase means spec.content is aligned with the latest
effective content revision observed by the controller and there is no
pending submission, invalid draft, or unresolved conflict.</p>
</td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewRevision">ParameterViewRevision
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewStatus">ParameterViewStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmission">ParameterViewSubmission</a>)
</p>
<div>
<p>ParameterViewRevision identifies an effective content revision for a view.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>revision</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Revision records the effective content revision associated with this view state.
The controller resolves it from the generated ConfigMap revision metadata when available.</p>
</td>
</tr>
<tr>
<td>
<code>contentHash</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>ContentHash records the hash of the effective file content for this revision.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewSpec">ParameterViewSpec
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterView">ParameterView</a>)
</p>
<div>
<p>ParameterViewSpec defines the desired state of ParameterView.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>parameterRef</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#localobjectreference-v1-core">
Kubernetes core/v1.LocalObjectReference
</a>
</em>
</td>
<td>
<p>ParameterRef identifies the ComponentParameter edited through this view.</p>
</td>
</tr>
<tr>
<td>
<code>instanceTemplateName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>InstanceTemplateName selects an InstanceTemplate in the associated Component.
Omit this field or leave it empty to view and edit the shared Component parameters.
A named view shows the template&rsquo;s effective config. Edits in ReadWrite mode apply only to that template.
Create a separate view to select another InstanceTemplate.</p>
</td>
</tr>
<tr>
<td>
<code>templateName</code><br/>
<em>
string
</em>
</td>
<td>
<p>TemplateName identifies the config template inside the referenced ComponentParameter.</p>
</td>
</tr>
<tr>
<td>
<code>fileName</code><br/>
<em>
string
</em>
</td>
<td>
<p>FileName identifies the config file inside the selected template.</p>
</td>
</tr>
<tr>
<td>
<code>mode</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewMode">
ParameterViewMode
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Mode controls whether edits are allowed to be translated back into ComponentParameter patches.</p>
</td>
</tr>
<tr>
<td>
<code>resetToLatest</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>ResetToLatest requests the controller to discard the current draft in spec.content
and rebuild it from the latest observed effective content.</p>
<p>This is a reset-style action rather than a git-style rebase:
1. the current draft is dropped;
2. spec.content is reconstructed from status.latest;
3. status.base is advanced to the rebuilt content revision.</p>
</td>
</tr>
<tr>
<td>
<code>content</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewContent">
ParameterViewContent
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Content is the current user-facing document for the selected file.</p>
<p>Controllers treat Content as the user&rsquo;s current draft:
1. on initialization, Content is populated from the effective content and
   status.base and status.latest point to the same revision;
2. while status.base and status.latest remain equal, Content is based on the
   latest observed effective content;
3. when status.latest advances and Content is still only a projection of
   status.base, the controller may auto-refresh Content and move status.base
   forward to status.latest;
4. when the effective content changes after status.base and an edited ReadWrite
   draft differs semantically from the latest effective content, the controller
   reports Conflict and preserves Content and status.base until the draft is
resolved or resetToLatest is set.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewStatus">ParameterViewStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterView">ParameterView</a>)
</p>
<div>
<p>ParameterViewStatus defines the observed state of ParameterView.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>observedGeneration</code><br/>
<em>
int64
</em>
</td>
<td>
<em>(Optional)</em>
<p>ObservedGeneration is the most recent ParameterView generation observed by the controller.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewPhase">
ParameterViewPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Phase describes the current state of this view.</p>
</td>
</tr>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Message provides a human-readable summary for the current state.</p>
</td>
</tr>
<tr>
<td>
<code>conditions</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#condition-v1-meta">
[]Kubernetes meta/v1.Condition
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Conditions captures detailed reconciliation and validation status.</p>
</td>
</tr>
<tr>
<td>
<code>fileFormat</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.CfgFileFormat">
CfgFileFormat
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>FileFormat identifies the file format used by the selected config file.
It is resolved and refreshed by the controller from template metadata.</p>
</td>
</tr>
<tr>
<td>
<code>base</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewRevision">
ParameterViewRevision
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Base records the effective content revision that spec.content is currently based on.
It is the draft base used to decide whether spec.content is still only a
projection of the source, or whether it has diverged into a real user draft.</p>
</td>
</tr>
<tr>
<td>
<code>latest</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewRevision">
ParameterViewRevision
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Latest records the latest effective content revision observed by the controller.
When Base and Latest are equal, spec.content is based on the current latest
effective revision. When their content hashes differ, unedited content can
auto-refresh. An edited ReadWrite draft that differs semantically from the
latest effective content enters Conflict, preserving spec.content and Base
until resolved or reset.</p>
</td>
</tr>
<tr>
<td>
<code>submissions</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmission">
[]ParameterViewSubmission
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Submissions records recent desired parameter submissions derived from this view.
Newer entries appear first. The controller may compact older entries, but it
keeps enough history for users to understand which changes were recently submitted.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewSubmission">ParameterViewSubmission
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewStatus">ParameterViewStatus</a>)
</p>
<div>
<p>ParameterViewSubmission records the most recent submission derived from a view draft.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>revision</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewRevision">
ParameterViewRevision
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Revision records the effective content revision that the submission was based on.</p>
</td>
</tr>
<tr>
<td>
<code>submittedAt</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#time-v1-meta">
Kubernetes meta/v1.Time
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>SubmittedAt records the time of the original submission.</p>
</td>
</tr>
<tr>
<td>
<code>assignments</code><br/>
<em>
map[string]*string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Assignments contains the parameter values assigned by this submission.</p>
</td>
</tr>
<tr>
<td>
<code>updates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterUpdate">
[]ParameterUpdate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Updates contains the explicit parameter updates in this submission.</p>
</td>
</tr>
<tr>
<td>
<code>result</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmissionResult">
ParameterViewSubmissionResult
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Result records the current observed outcome of this submission after it has
been handed off to the ComponentParameter controller.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewSubmissionPhase">ParameterViewSubmissionPhase
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmissionResult">ParameterViewSubmissionResult</a>)
</p>
<div>
<p>ParameterViewSubmissionPhase defines the observed execution state of a submission.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;Failed&#34;</p></td>
<td><p>ParameterViewSubmissionFailedPhase means the submission has reached a final
failure outcome in the ComponentParameter processing chain.</p>
</td>
</tr><tr><td><p>&#34;Processing&#34;</p></td>
<td><p>ParameterViewSubmissionProcessingPhase means the submission has already
been handed off to the ComponentParameter controller, and its final
execution outcome is not known yet.</p>
</td>
</tr><tr><td><p>&#34;Succeeded&#34;</p></td>
<td><p>ParameterViewSubmissionSucceededPhase means the submission has reached a
final successful outcome in the ComponentParameter processing chain.</p>
</td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParameterViewSubmissionResult">ParameterViewSubmissionResult
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmission">ParameterViewSubmission</a>)
</p>
<div>
<p>ParameterViewSubmissionResult records the current observed outcome of a submission.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterViewSubmissionPhase">
ParameterViewSubmissionPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Phase describes the current execution state of this submission.</p>
</td>
</tr>
<tr>
<td>
<code>reason</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Reason is a stable, machine-friendly summary for the current submission result.</p>
</td>
</tr>
<tr>
<td>
<code>message</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Message provides a human-readable summary for the current submission result.</p>
</td>
</tr>
<tr>
<td>
<code>updatedAt</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#time-v1-meta">
Kubernetes meta/v1.Time
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>UpdatedAt records when the result was last refreshed by the controller.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParametersDefinitionSpec">ParametersDefinitionSpec
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinition">ParametersDefinition</a>)
</p>
<div>
<p>ParametersDefinitionSpec defines the desired state of ParametersDefinition</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>componentDef</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the ComponentDefinition custom resource (CR) that defines the Component&rsquo;s characteristics and behavior.
The value can represent an exact name, a name prefix, or a regular expression pattern.</p>
</td>
</tr>
<tr>
<td>
<code>serviceVersion</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>ServiceVersion specifies the version of the Service expected to be provisioned by this Component.
The version should follow the syntax and semantics of the &ldquo;Semantic Versioning&rdquo; specification (<a href="http://semver.org/">http://semver.org/</a>).
If no version is specified, the latest available version will be used.</p>
</td>
</tr>
<tr>
<td>
<code>templateName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the name of the referenced config template.</p>
</td>
</tr>
<tr>
<td>
<code>fileName</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the config file name in the config template.</p>
</td>
</tr>
<tr>
<td>
<code>fileFormatConfig</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.FileFormatConfig">
FileFormatConfig
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the format of the configuration file and any associated parameters that are specific to the chosen format.
Supported formats include <code>ini</code>, <code>xml</code>, <code>yaml</code>, <code>json</code>, <code>hcl</code>, <code>dotenv</code>, <code>properties</code>, and <code>toml</code>.</p>
</td>
</tr>
<tr>
<td>
<code>parametersSchema</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersSchema">
ParametersSchema
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Defines a list of parameters including their names, default values, descriptions,
types, and constraints (permissible values or the range of valid values).</p>
</td>
</tr>
<tr>
<td>
<code>reloadAction</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ReloadAction">
ReloadAction
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the dynamic reload (dynamic reconfiguration) actions supported by the engine.
When set, the controller executes the scripts defined in these actions to handle dynamic parameter updates.</p>
<p>Dynamic reloading is triggered only if both of the following conditions are met:</p>
<ol>
<li>The modified parameters are listed in the <code>dynamicParameters</code> field.
If <code>dynamicParameterSelectedPolicy</code> is set to &ldquo;all&rdquo;, modifications to <code>staticParameters</code>
can also trigger a reload.</li>
<li><code>reloadAction</code> is set.</li>
</ol>
<p>If <code>reloadAction</code> is not set or the modified parameters are not listed in <code>dynamicParameters</code>,
dynamic reloading will not be triggered.</p>
</td>
</tr>
<tr>
<td>
<code>deletedPolicy</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterDeletedPolicy">
ParameterDeletedPolicy
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the policy when parameter be removed.</p>
</td>
</tr>
<tr>
<td>
<code>mergeReloadAndRestart</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>Indicates whether to consolidate dynamic reload and restart actions into a single restart.</p>
<ul>
<li>If true, updates requiring both actions will result in only a restart, merging the actions.</li>
<li>If false, updates will trigger both actions executed sequentially: first dynamic reload, then restart.</li>
</ul>
<p>This flag allows for more efficient handling of configuration changes by potentially eliminating
an unnecessary reload step.</p>
</td>
</tr>
<tr>
<td>
<code>reloadStaticParamsBeforeRestart</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>Configures whether the dynamic reload specified in <code>reloadAction</code> applies only to dynamic parameters or
to all parameters (including static parameters).</p>
<ul>
<li>false (default): Only modifications to the dynamic parameters listed in <code>dynamicParameters</code>
will trigger a dynamic reload.</li>
<li>true: Modifications to both dynamic parameters listed in <code>dynamicParameters</code> and static parameters
listed in <code>staticParameters</code> will trigger a dynamic reload.
The &ldquo;all&rdquo; option is for certain engines that require static parameters to be set
via SQL statements before they can take effect on restart.</li>
</ul>
<p>When true, a synchronous template reconfigure ExecAction also processes changed
static parameters before restart. The per-key arguments, results and diagnostics
described under <code>dynamicParameters</code> apply even when the only change is a removal.</p>
</td>
</tr>
<tr>
<td>
<code>staticParameters</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>List static parameters.
Modifications to any of these parameters require a restart of the process to take effect.</p>
</td>
</tr>
<tr>
<td>
<code>dynamicParameters</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>List dynamic parameters.
These parameters can be reloaded without requiring a process restart.
For parameter updates via a ComponentDefinition config template, synchronous
reconfigure Exec receives one argument group per selected key. This includes
static keys when <code>reloadStaticParamsBeforeRestart</code> is enabled.</p>
<p><code>[key, value]</code> sets the rendered value, including a value restored from the template
after clearing an override. <code>[key, &quot;&quot;]</code> sets an empty string.
<code>[key]</code> requests removal of an explicit setting absent from the rendered file.
The addon decides the runtime effect and may accept the current value.
An empty argument list does not request removal.</p>
<p>For normal reconfigure Exec exits, 0 means success, 112 through 119 mean explicit
failure (<code>ActionFailed</code>, prefer 112), and all other nonzero codes mean an unknown
outcome (<code>OutcomeUnknown</code>, prefer 1). The addon must map client errors accordingly.
An unconfirmed result after a timeout, lost response or signal termination is unknown.
Each key is attempted once unless <code>retryPolicy</code> enables retries for both outcomes.
Success advances to the next key. Exhausting retries stops the batch and reports
the last attempt&rsquo;s result and diagnostic. Earlier changes may have taken effect.</p>
<p>Diagnostics are user-visible text and do not determine the outcome. The addon must
sanitize all Exec stderr, including on unexpected exits. Exclude parameter values,
credentials, raw client output and internal errors. The action may include the
parameter name in its sanitized diagnostic. KBAgent limits the message length
and does not infer parameter names from arguments.</p>
<p>If the config volume mount path can be resolved from the workload pod template,
KubeBlocks also guards the action with the target rendered file checksum.
When the mount path cannot be resolved, the action is invoked without the checksum guard.
HTTP and gRPC reconfigure actions are not currently supported for parameter updates.</p>
</td>
</tr>
<tr>
<td>
<code>immutableParameters</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Lists the parameters that cannot be modified once set.
These parameters may be specified by managed assignments and updates in ComponentParameter.spec.initial at creation.
Subsequent managed parameter updates are rejected during configuration merge and surface as a merge failure.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParametersDefinitionStatus">ParametersDefinitionStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinition">ParametersDefinition</a>)
</p>
<div>
<p>ParametersDefinitionStatus defines the observed state of ParametersDefinition</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>observedGeneration</code><br/>
<em>
int64
</em>
</td>
<td>
<em>(Optional)</em>
<p>The most recent generation number of the ParamsDesc object that has been observed by the controller.</p>
</td>
</tr>
<tr>
<td>
<code>phase</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersDescPhase">
ParametersDescPhase
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the status of the configuration template.
When set to PDAvailablePhase, the ParamsDesc can be referenced by ComponentDefinition.</p>
</td>
</tr>
<tr>
<td>
<code>conditions</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#condition-v1-meta">
[]Kubernetes meta/v1.Condition
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents a list of detailed status of the ParametersDescription object.</p>
<p>This field is crucial for administrators and developers to monitor and respond to changes within the ParametersDescription.
It provides a history of state transitions and a snapshot of the current state that can be used for
automated logic or direct inspection.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParametersDescPhase">ParametersDescPhase
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParamConfigRendererStatus">ParamConfigRendererStatus</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionStatus">ParametersDefinitionStatus</a>)
</p>
<div>
<p>ParametersDescPhase defines the ParametersDescription CR .status.phase</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;Available&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Deleting&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;Unavailable&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParametersInFile">ParametersInFile
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetail">ConfigTemplateItemDetail</a>, <a href="#parameters.kubeblocks.io/v1alpha1.ReconfiguringStatus">ReconfiguringStatus</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>content</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Holds the configuration keys and values. This field is a workaround for issues found in kubebuilder and code-generator.
Refer to <a href="https://github.com/kubernetes-sigs/kubebuilder/issues/528">https://github.com/kubernetes-sigs/kubebuilder/issues/528</a> and <a href="https://github.com/kubernetes/code-generator/issues/50">https://github.com/kubernetes/code-generator/issues/50</a> for more details.</p>
<p>Represents the content of the configuration file.</p>
</td>
</tr>
<tr>
<td>
<code>parameters</code><br/>
<em>
map[string]*string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the updated parameters for a single configuration file.</p>
</td>
</tr>
<tr>
<td>
<code>unmanagedUpdates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.UnmanagedParameterSectionUpdate">
[]UnmanagedParameterSectionUpdate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents unmanaged parameter updates for a single configuration file.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ParametersSchema">ParametersSchema
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionSpec">ParametersDefinitionSpec</a>)
</p>
<div>
<p>ParametersSchema Defines a list of configuration items with their names, default values, descriptions,
types, and constraints.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>topLevelKey</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the top-level key in the &lsquo;configSchema.cue&rsquo; that organizes the validation rules for parameters.
This key must exist within the CUE script defined in &lsquo;configSchema.cue&rsquo;.</p>
</td>
</tr>
<tr>
<td>
<code>cue</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Hold a string that contains a script written in CUE language that defines a list of configuration items.
Each item is detailed with its name, default value, description, type (e.g. string, integer, float),
and constraints (permissible values or the valid range of values).</p>
<p>CUE (Configure, Unify, Execute) is a declarative language designed for defining and validating
complex data configurations.
It is particularly useful in environments like K8s where complex configurations and validation rules are common.</p>
<p>This script functions as a validator for user-provided configurations, ensuring compliance with
the established specifications and constraints.</p>
</td>
</tr>
<tr>
<td>
<code>schemaInJSON</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#jsonschemaprops-v1-apiextensions-k8s-io">
Kubernetes api extensions v1.JSONSchemaProps
</a>
</em>
</td>
<td>
<p>Generated from the &lsquo;cue&rsquo; field and transformed into a JSON format.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.Payload">Payload
(<code>map[string]encoding/json.RawMessage</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetail">ConfigTemplateItemDetail</a>)
</p>
<div>
<p>Deprecated: It is retained for API compatibility with existing ComponentParameter objects.</p>
<p>Payload holds the payload data. This field is optional and can contain any type of data.
Not included in the JSON representation of the object.</p>
</div>
<h3 id="parameters.kubeblocks.io/v1alpha1.ReconcileDetail">ReconcileDetail
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetailStatus">ConfigTemplateItemDetailStatus</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>policy</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the policy applied during the most recent execution.</p>
</td>
</tr>
<tr>
<td>
<code>execResult</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>ExecResult reports the execution outcome for this revision. For synchronous
reloads, <code>ActionFailed</code> indicates an explicit failure and <code>OutcomeUnknown</code>
indicates an unconfirmed outcome, even if another instance reported failure.
Attribute either result to the current ComponentParameter generation only
when <code>status.observedGeneration</code> matches <code>metadata.generation</code>, both the
ComponentParameter and the configuration item are in <code>FailedAndPause</code>, and
both <code>updateRevision</code> and <code>currentRevision</code> match that generation in decimal.</p>
</td>
</tr>
<tr>
<td>
<code>currentRevision</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>CurrentRevision identifies the template revision that produced this result.
Compare it with the configuration item&rsquo;s <code>updateRevision</code> before using the result.</p>
</td>
</tr>
<tr>
<td>
<code>succeedCount</code><br/>
<em>
int32
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the number of pods where configuration changes were successfully applied.</p>
</td>
</tr>
<tr>
<td>
<code>expectedCount</code><br/>
<em>
int32
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the total number of pods that require execution of configuration changes.</p>
</td>
</tr>
<tr>
<td>
<code>errMessage</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Represents the error message generated when the execution of configuration changes fails.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ReconfiguringStatus">ReconfiguringStatus
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentReconfiguringStatus">ComponentReconfiguringStatus</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>ConfigTemplateItemDetailStatus</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateItemDetailStatus">
ConfigTemplateItemDetailStatus
</a>
</em>
</td>
<td>
<p>
(Members of <code>ConfigTemplateItemDetailStatus</code> are embedded into this type.)
</p>
</td>
</tr>
<tr>
<td>
<code>updatedParameters</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParametersInFile">
map[string]github.com/apecloud/kubeblocks/apis/parameters/v1alpha1.ParametersInFile
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Contains the updated parameters.</p>
</td>
</tr>
<tr>
<td>
<code>userConfigTemplates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ConfigTemplateExtension">
ConfigTemplateExtension
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the user-defined configuration template.</p>
<p>When provided, the <code>importTemplateRef</code> overrides the default configuration template
specified in <code>configSpec.templateRef</code>.
This allows users to customize the configuration template according to their specific requirements.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ReloadAction">ReloadAction
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParametersDefinitionSpec">ParametersDefinitionSpec</a>)
</p>
<div>
<p>ReloadAction defines the mechanisms available for dynamically reloading a process within K8s without requiring a restart.</p>
<p>Deprecated: It is retained for API compatibility with existing ParametersDefinition objects.</p>
<p>Only one of the mechanisms can be specified at a time.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>shellTrigger</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ShellTrigger">
ShellTrigger
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Allows to execute a custom shell script to reload the process.</p>
</td>
</tr>
<tr>
<td>
<code>autoTrigger</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.AutoTrigger">
AutoTrigger
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Automatically perform the reload when specified conditions are met.</p>
</td>
</tr>
<tr>
<td>
<code>targetPodSelector</code><br/>
<em>
<a href="https://kubernetes.io/docs/reference/generated/kubernetes-api/v1.25/#labelselector-v1-meta">
Kubernetes meta/v1.LabelSelector
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Used to match labels on the pod to determine whether a dynamic reload should be performed.</p>
<p>In some scenarios, only specific pods (e.g., primary replicas) need to undergo a dynamic reload.
The <code>reloadedPodSelector</code> allows you to specify label selectors to target the desired pods for the reload process.</p>
<p>If the <code>reloadedPodSelector</code> is not specified or is nil, all pods managed by the workload will be considered for the dynamic
reload.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.RerenderResourceType">RerenderResourceType
(<code>string</code> alias)</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ComponentConfigDescription">ComponentConfigDescription</a>)
</p>
<div>
<p>Deprecated: It is retained for API compatibility with existing ParamConfigRenderer objects.</p>
<p>RerenderResourceType defines the resource requirements for a component.</p>
</div>
<table>
<thead>
<tr>
<th>Value</th>
<th>Description</th>
</tr>
</thead>
<tbody><tr><td><p>&#34;hscale&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;tls&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;vscale&#34;</p></td>
<td></td>
</tr><tr><td><p>&#34;shardingHScale&#34;</p></td>
<td></td>
</tr></tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ScriptConfig">ScriptConfig
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ShellTrigger">ShellTrigger</a>)
</p>
<div>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>scriptConfigMapRef</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the reference to the ConfigMap containing the scripts.</p>
</td>
</tr>
<tr>
<td>
<code>namespace</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the namespace for the ConfigMap.
If not specified, it defaults to the &ldquo;default&rdquo; namespace.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ShellTrigger">ShellTrigger
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ReloadAction">ReloadAction</a>)
</p>
<div>
<p>ShellTrigger allows to execute a custom shell script to reload the process.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>command</code><br/>
<em>
[]string
</em>
</td>
<td>
<p>Specifies the command to execute in order to reload the process. It should be a valid shell command.</p>
</td>
</tr>
<tr>
<td>
<code>sync</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>Determines the synchronization mode of parameter updates with &ldquo;config-manager&rdquo;.</p>
<ul>
<li>&lsquo;True&rsquo;: Executes reload actions synchronously, pausing until completion.</li>
<li>&lsquo;False&rsquo;: Executes reload actions asynchronously, without waiting for completion.</li>
</ul>
</td>
</tr>
<tr>
<td>
<code>toolsSetup</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ToolsSetup">
ToolsSetup
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the tools container image used by ShellTrigger for dynamic reload.
If the dynamic reload action is triggered by a ShellTrigger, this field is required.
This image must contain all necessary tools for executing the ShellTrigger scripts.</p>
<p>Usually the specified image is referenced by the init container,
which is then responsible for copy the tools from the image to a bin volume.
This ensures that the tools are available to the &lsquo;config-manager&rsquo; sidecar.</p>
</td>
</tr>
<tr>
<td>
<code>scriptConfig</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ScriptConfig">
ScriptConfig
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>ScriptConfig object specifies a ConfigMap that contains script files that should be mounted inside the pod.
The scripts are mounted as volumes and can be referenced and executed by the dynamic reload.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ToolConfig">ToolConfig
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ToolsSetup">ToolsSetup</a>)
</p>
<div>
<p>ToolConfig specifies the settings of an init container that prepare tools for dynamic reload.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>name</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the name of the init container.</p>
</td>
</tr>
<tr>
<td>
<code>asContainerImage</code><br/>
<em>
bool
</em>
</td>
<td>
<em>(Optional)</em>
<p>Indicates whether the tool image should be used as the container image for a sidecar.
This is useful for large tool images, such as those for C++ tools, which may depend on
numerous libraries (e.g., *.so files).</p>
<p>If enabled, the tool image is deployed as a sidecar container image.</p>
<p>Examples:</p>
<pre><code class="language-yaml"> toolsSetup::
   mountPoint: /kb_tools
   toolConfigs:
     - name: kb-tools
       asContainerImage: true
       image:  apecloud/oceanbase:4.2.0.0-100010032023083021
</code></pre>
<p>generated containers:</p>
<pre><code class="language-yaml">initContainers:
 - name: install-config-manager-tool
   image: apecloud/kubeblocks-tools:$&#123;version&#125;
   command:
   - cp
   - /bin/config_render
   - /opt/tools
   volumemounts:
   - name: kb-tools
     mountpath: /opt/tools
containers:
 - name: config-manager
   image: apecloud/oceanbase:4.2.0.0-100010032023083021
   imagePullPolicy: IfNotPresent
	  command:
   - /opt/tools/reloader
   - --log-level
   - info
   - --operator-update-enable
   - --tcp
   - &quot;9901&quot;
   - --config
   - /opt/config-manager/config-manager.yaml
   volumemounts:
   - name: kb-tools
     mountpath: /opt/tools
</code></pre>
</td>
</tr>
<tr>
<td>
<code>image</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the tool container image.</p>
</td>
</tr>
<tr>
<td>
<code>imageMappings</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ImageMapping">
[]ImageMapping
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Defines image mapping for different service versions.</p>
</td>
</tr>
<tr>
<td>
<code>command</code><br/>
<em>
[]string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies the command to be executed by the init container.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.ToolsSetup">ToolsSetup
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ShellTrigger">ShellTrigger</a>)
</p>
<div>
<p>ToolsSetup prepares the tools for dynamic reloads used in ShellTrigger from a specified container image.</p>
<p>Example:</p>
<pre><code class="language-yaml">
toolsSetup:
	 mountPoint: /kb_tools
	 toolConfigs:
	   - name: kb-tools
	     command:
	       - cp
	       - /bin/ob-tools
	       - /kb_tools/obtools
	     image: docker.io/apecloud/obtools
</code></pre>
<p>This example copies the &ldquo;/bin/ob-tools&rdquo; binary from the image to &ldquo;/kb_tools/obtools&rdquo;.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>mountPoint</code><br/>
<em>
string
</em>
</td>
<td>
<p>Specifies the directory path in the container where the tools-related files are to be copied.
This field is typically used with an emptyDir volume to ensure a temporary, empty directory is provided at pod creation.</p>
</td>
</tr>
<tr>
<td>
<code>toolConfigs</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ToolConfig">
[]ToolConfig
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Specifies a list of settings of init containers that prepare tools for dynamic reload.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.UnmanagedParameterSectionUpdate">UnmanagedParameterSectionUpdate
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParametersInFile">ParametersInFile</a>, <a href="#parameters.kubeblocks.io/v1alpha1.UnmanagedParameterUpdate">UnmanagedParameterUpdate</a>)
</p>
<div>
<p>UnmanagedParameterSectionUpdate describes unmanaged parameter updates scoped to an optional section within a file.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>section</code><br/>
<em>
string
</em>
</td>
<td>
<em>(Optional)</em>
<p>Section optionally identifies a nested scope for formats that support it.</p>
</td>
</tr>
<tr>
<td>
<code>updates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.ParameterUpdate">
[]ParameterUpdate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Updates are the unmanaged parameter changes to apply within the target section scope.</p>
</td>
</tr>
</tbody>
</table>
<h3 id="parameters.kubeblocks.io/v1alpha1.UnmanagedParameterUpdate">UnmanagedParameterUpdate
</h3>
<p>
(<em>Appears on:</em><a href="#parameters.kubeblocks.io/v1alpha1.ParameterInputs">ParameterInputs</a>)
</p>
<div>
<p>UnmanagedParameterUpdate describes unmanaged parameter updates scoped to a target template and file.</p>
</div>
<table>
<thead>
<tr>
<th>Field</th>
<th>Description</th>
</tr>
</thead>
<tbody>
<tr>
<td>
<code>template</code><br/>
<em>
string
</em>
</td>
<td>
<p>Template is the target config template name.</p>
</td>
</tr>
<tr>
<td>
<code>file</code><br/>
<em>
string
</em>
</td>
<td>
<p>File is the target config file name under the template.</p>
</td>
</tr>
<tr>
<td>
<code>updates</code><br/>
<em>
<a href="#parameters.kubeblocks.io/v1alpha1.UnmanagedParameterSectionUpdate">
[]UnmanagedParameterSectionUpdate
</a>
</em>
</td>
<td>
<em>(Optional)</em>
<p>Updates are the unmanaged parameter changes to apply within the target file scope.</p>
</td>
</tr>
</tbody>
</table>
<hr/>
<p><em>
Generated with <code>gen-crd-api-reference-docs</code>
</em></p>