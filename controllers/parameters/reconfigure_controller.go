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
	"time"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/builder"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/event"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/controllers/parameters/reconfigure"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	"github.com/apecloud/kubeblocks/pkg/parameters/core"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

// ReconfigureReconciler reconciles a ReconfigureRequest object
type ReconfigureReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

const (
	configReconcileInterval = time.Second * 1

	configurationNoChangedMessage           = "the configuration file has not been modified, skip reconfigure"
	configurationNotRelatedComponentMessage = "related component does not found any configSpecs, skip reconfigure"
	legacyReloadValidationPolicy            = "legacyReloadValidation"
	reasonReconfigureFailed                 = "ReconfigureFailed"
	reasonReconfigureRunning                = "ReconfigureRunning"
	reasonReconfigureSucceed                = "ReconfigureSucceed"
)

var reconfigureRequiredLabels = []string{
	constant.AppInstanceLabelKey,
	constant.KBAppComponentLabelKey,
	constant.CMConfigurationTemplateNameLabelKey,
	constant.CMConfigurationTypeLabelKey,
	constant.CMConfigurationSpecProviderLabelKey,
}

// +kubebuilder:rbac:groups=core,resources=configmaps,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=core,resources=configmaps/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
// TODO(user): Modify the Reconcile function to compare the state specified by
// the ReconfigureRequest object against the actual cluster state, and then
// perform operations to make the cluster state reflect the state specified by
// the user.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.11.2/pkg/reconcile
func (r *ReconfigureReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reqCtx := intctrlutil.RequestCtx{
		Ctx:      ctx,
		Req:      req,
		Log:      log.FromContext(ctx).WithName("ReconfigureRequestReconcile").WithValues("ConfigMap", req.NamespacedName),
		Recorder: r.Recorder,
	}

	config := &corev1.ConfigMap{}
	if err := r.Client.Get(reqCtx.Ctx, reqCtx.Req.NamespacedName, config); err != nil {
		return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, "")
	}
	if model.IsObjectDeleting(config) {
		return intctrlutil.Reconciled()
	}
	if !checkConfigurationObject(config) {
		return intctrlutil.Reconciled()
	}

	reqCtx.Log = reqCtx.Log.
		WithValues("ClusterName", config.Labels[constant.AppInstanceLabelKey]).
		WithValues("ComponentName", config.Labels[constant.KBAppComponentLabelKey])

	_, initialized := config.Annotations[constant.LastAppliedConfigAnnotationKey]
	isAppliedConfigs, err := checkAndApplyConfigsChanged(r.Client, reqCtx, config)
	if err != nil {
		return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log,
			errors.Wrap(err, "failed to check last-applied-configuration").Error())
	}
	if isAppliedConfigs && !initialized {
		return updateConfigPhase(r.Client, reqCtx, config, parametersv1alpha1.CFinishedPhase, configurationNoChangedMessage)
	}
	rctx, err := initReconcileContext(reqCtx, r.Client, config)
	if err != nil {
		return intctrlutil.RequeueWithError(err, reqCtx.Log,
			errors.Wrap(err, "failed to fetch related resources").Error())
	}
	var skipped *appsv1.ClusterComponentConfig
	if isAppliedConfigs {
		target := independentConfigurationTarget(rctx.ClusterObj, rctx.ComponentObj, config)
		if target == nil {
			return updateConfigPhase(r.Client, reqCtx, config, parametersv1alpha1.CFinishedPhase, configurationNoChangedMessage)
		}
		revision := config.Annotations[constant.ConfigurationRevision]
		result := parseResult(config.Annotations[core.GenerateRevisionPhaseKey(revision)], revision)
		if ptr.Equal(target.ConfigHash, computeTargetConfigHash(nil, config.Data)) && result.Revision == revision && result.Phase == parametersv1alpha1.CFinishedPhase {
			if result.ExecResult == reconfigure.StatusNone {
				return intctrlutil.Reconciled()
			}
			skipped = target
		}
	}

	configSpec, err := r.getConfigSpec(reqCtx, config)
	// A file-only completion cannot confirm a synchronous action. Keep completed
	// configurations stable when the owning ComponentParameter is gone.
	if skipped != nil && (apierrors.IsNotFound(err) || (err == nil && !reconfigure.IsSyncExecTarget(configSpec, skipped))) {
		return intctrlutil.Reconciled()
	}
	if err != nil {
		return intctrlutil.RequeueWithError(err, reqCtx.Log,
			errors.Wrap(err, "failed to fetch related resources").Error())
	}
	if configSpec == nil {
		reqCtx.Log.Info(fmt.Sprintf("not found configSpec[%s] in the component[%s].",
			config.Labels[constant.CMConfigurationSpecProviderLabelKey], config.Labels[constant.KBAppComponentLabelKey]))
		reqCtx.Recorder.Event(config,
			corev1.EventTypeWarning,
			reasonReconfigureFailed,
			configurationNotRelatedComponentMessage)
		return updateConfigPhase(r.Client, reqCtx, config, parametersv1alpha1.CFinishedPhase, configurationNotRelatedComponentMessage)
	}
	if err := rctx.initRuntime(); err != nil {
		return intctrlutil.RequeueWithErrorAndRecordEvent(config, r.Recorder, err, reqCtx.Log)
	}

	return r.sync(rctx, configSpec, isAppliedConfigs)
}

// SetupWithManager sets up the controller with the Manager.
func (r *ReconfigureReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return intctrlutil.NewControllerManagedBy(mgr).
		For(&corev1.ConfigMap{}, builder.WithPredicates(predicate.NewPredicateFuncs(checkConfigurationObject))).
		Watches(&workloads.InstanceSet{}, handler.EnqueueRequestsFromMapFunc(enqueueReloadResults),
			builder.WithPredicates(predicate.Funcs{UpdateFunc: func(e event.UpdateEvent) bool {
				return !reflect.DeepEqual(e.ObjectOld.(*workloads.InstanceSet).Status.InstanceStatus, e.ObjectNew.(*workloads.InstanceSet).Status.InstanceStatus)
			}})).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: viper.GetInt(constant.CfgKBReconcileWorkers) / 4,
		}).
		Complete(r)
}

// The update handler maps both old and new objects, including errors that just cleared.
func enqueueReloadResults(_ context.Context, obj client.Object) []ctrl.Request {
	its := obj.(*workloads.InstanceSet)
	cluster, component := its.Labels[constant.AppInstanceLabelKey], its.Labels[constant.KBAppComponentLabelKey]
	if cluster == "" || component == "" {
		return nil
	}
	var requests []ctrl.Request
	for _, inst := range its.Status.InstanceStatus {
		for _, cfg := range inst.Configs {
			if cfg.Reconfigure != nil {
				requests = append(requests, ctrl.Request{NamespacedName: client.ObjectKey{Namespace: its.Namespace, Name: core.GetComponentCfgName(cluster, component, cfg.Name)}})
			}
		}
	}
	return requests
}

func checkConfigurationObject(object client.Object) bool {
	labels := object.GetLabels()
	if len(labels) == 0 {
		return false
	}

	for _, label := range reconfigureRequiredLabels {
		if _, ok := labels[label]; !ok {
			return false
		}
	}

	// reconfigure ConfigMap for db instance
	if ins, ok := labels[constant.CMConfigurationTypeLabelKey]; !ok || ins != constant.ConfigInstanceType {
		return false
	}

	return checkEnableCfgUpgrade(object)
}

func (r *ReconfigureReconciler) getConfigSpec(reqCtx intctrlutil.RequestCtx, cm *corev1.ConfigMap) (*appsv1.ComponentFileTemplate, error) {
	configSpecName, ok := cm.Labels[constant.CMConfigurationSpecProviderLabelKey]
	if !ok {
		return nil, nil
	}

	key := client.ObjectKey{
		Namespace: cm.Namespace,
		Name:      core.GenerateComponentConfigurationName(cm.Labels[constant.AppInstanceLabelKey], cm.Labels[constant.KBAppComponentLabelKey]),
	}
	obj := &parametersv1alpha1.ComponentParameter{}
	if err := r.Client.Get(reqCtx.Ctx, key, obj); err != nil {
		return nil, err
	}

	configSpec := parameters.GetConfigTemplateItem(&obj.Spec, configSpecName)
	if configSpec == nil {
		return nil, fmt.Errorf("not found config spec: %s in configuration[%s]", configSpecName, obj.Name)
	}
	return configSpec.ConfigSpec, nil
}

func (r *ReconfigureReconciler) sync(rctx *reconcileContext, configSpec *appsv1.ComponentFileTemplate, applied bool) (ctrl.Result, error) {
	reqCtx := rctx.RequestCtx
	configMap := rctx.configMap

	if rctx.ClusterComObj == nil || rctx.ComponentObj == nil {
		reqCtx.Log.Info("not found component.")
		return intctrlutil.Reconciled()
	}
	if applied {
		return r.reconcileUnchangedConfig(rctx, configSpec, applied)
	}

	configPatch, forceRestart, err := createConfigPatch(configMap, configSpec, rctx.configDescs, rctx.parametersDefs)
	if err != nil {
		return intctrlutil.RequeueWithErrorAndRecordEvent(configMap, r.Recorder, err, reqCtx.Log)
	}

	// No parameters updated
	if configPatch != nil && !configPatch.IsModify {
		reqCtx.Recorder.Event(configMap, corev1.EventTypeNormal, reasonReconfigureRunning, "nothing changed, skip reconfigure")
		return r.reconcileUnchangedConfig(rctx, configSpec, applied)
	}

	if configPatch != nil {
		reqCtx.Log.V(1).Info(fmt.Sprintf(
			"reconfigure params: \n\tadd: %s\n\tdelete: %s\n\tupdate: %s",
			configPatch.AddConfig,
			configPatch.DeleteConfig,
			configPatch.UpdateConfig))
	}
	if err := validateLegacyReloadActionSupport(rctx, configPatch); err != nil {
		reqCtx.Log.Error(err, "reject legacy reloadAction for unsupported instance")
		reqCtx.Recorder.Event(configMap, corev1.EventTypeWarning, reasonReconfigureFailed, err.Error())
		status := reconfigure.Status{Status: reconfigure.StatusFailed, Reason: err.Error(), ExpectedCount: core.Unconfirmed, SucceedCount: core.Unconfirmed}
		result := reconciled(status, legacyReloadValidationPolicy, parametersv1alpha1.CFailedAndPausePhase, withFailed(err, false))
		return updateConfigPhaseWithResult(r.Client, reqCtx, configMap, result)
	}

	tasks, err := r.buildReconfigureTasks(configSpec, rctx, configPatch, forceRestart)
	if err != nil {
		return intctrlutil.RequeueWithErrorAndRecordEvent(configMap, r.Recorder, err, reqCtx.Log)
	}
	return r.performUpgrade(rctx, tasks)
}

func independentConfigurationTarget(cluster *appsv1.Cluster, comp *appsv1.Component, cm *corev1.ConfigMap) *appsv1.ClusterComponentConfig {
	if comp == nil {
		return nil
	}
	var configs []appsv1.ClusterComponentConfig
	if comp.Labels[constant.KBAppShardingNameLabelKey] == "" {
		component := cluster.Spec.GetComponentByName(cm.Labels[constant.KBAppComponentLabelKey])
		if component == nil {
			return nil
		}
		configs = component.Configs
	} else {
		configs = comp.Spec.Configs
	}
	for i := range configs {
		config := &configs[i]
		if ptr.Deref(config.Name, "") == cm.Labels[constant.CMConfigurationSpecProviderLabelKey] && config.ConfigHash != nil &&
			(config.ConfigMap == nil || config.ConfigMap.Name == cm.Name) {
			if config.ConfigMap == nil {
				for _, actual := range comp.Spec.Configs {
					if ptr.Equal(actual.Name, config.Name) && actual.ConfigMap != nil && actual.ConfigMap.Name != cm.Name {
						return nil
					}
				}
			}
			return config
		}
	}
	return nil
}

func (r *ReconfigureReconciler) reconcileUnchangedConfig(rctx *reconcileContext, configSpec *appsv1.ComponentFileTemplate, applied bool) (ctrl.Result, error) {
	config := independentConfigurationTarget(rctx.ClusterObj, rctx.ComponentObj, rctx.configMap)
	if config == nil {
		if applied {
			return updateConfigPhase(r.Client, rctx.RequestCtx, rctx.configMap, parametersv1alpha1.CFinishedPhase, configurationNoChangedMessage)
		}
		return r.updateConfigCMStatus(rctx.RequestCtx, rctx.configMap, core.ReconfigureNoChangeType, nil)
	}
	task := r.buildTargetTask(reconfigure.NonePolicy, configSpec, rctx)
	if ptr.Equal(config.ConfigHash, task.Ctx.ConfigHash) {
		if reconfigure.IsSyncExecTarget(configSpec, config) {
			// The target already carries the desired arguments. Only observe it.
			return r.status(rctx, string(task.Policy), reconfigure.ObserveTarget(task.Ctx, config), nil)
		}
		desired := false
		for _, cfg := range rctx.its.Spec.Configs {
			if cfg.Name == configSpec.Name && ptr.Equal(cfg.ConfigHash, task.Ctx.ConfigHash) {
				desired = true
				break
			}
		}
		if !desired {
			var replicas int32
			if rctx.ComponentObj.Labels[constant.KBAppShardingNameLabelKey] == "" {
				replicas = rctx.ClusterObj.Spec.GetComponentByName(rctx.ComponentName).Replicas
			} else {
				replicas = rctx.ComponentObj.Spec.Replicas
			}
			return r.status(rctx, string(task.Policy), reconfigure.Status{
				Status: reconfigure.StatusRetry, Reason: "waiting for configuration target propagation",
				ExpectedCount: replicas, SucceedCount: 0,
			}, nil)
		}
		lastConfig, err := getLastVersionConfig(rctx.configMap)
		if err != nil {
			return intctrlutil.RequeueWithErrorAndRecordEvent(rctx.configMap, r.Recorder, err, rctx.Log)
		}
		revision := rctx.configMap.Annotations[constant.ConfigurationRevision]
		result := parseResult(rctx.configMap.Annotations[core.GenerateRevisionPhaseKey(revision)], revision)
		if reflect.DeepEqual(rctx.configMap.Data, lastConfig) && result.Revision == revision && result.Phase == parametersv1alpha1.CFinishedPhase {
			return intctrlutil.Reconciled()
		}
	}
	tasks, err := r.templateReload(rctx, []reconfigure.Task{task}, false)
	if err != nil {
		return intctrlutil.RequeueWithError(err, rctx.Log, "failed to resolve current reload parameters")
	}
	return r.performUpgrade(rctx, tasks)
}

func (r *ReconfigureReconciler) buildReconfigureTasks(templateSpec *appsv1.ComponentFileTemplate,
	rctx *reconcileContext, patch *core.ConfigPatchInfo, forceRestart bool) ([]reconfigure.Task, error) {

	// If the patch or ConfigRender is nil, return a single restart task.
	if patch == nil || len(rctx.configDescs) == 0 {
		return []reconfigure.Task{r.buildTargetTask(reconfigure.RestartPolicy, templateSpec, rctx)}, nil
	}

	syncExec := templateSpec != nil && reconfigure.IsSyncExec(templateSpec.Reconfigure)
	var tasks []reconfigure.Task
	for key, jsonPatch := range patch.UpdateConfig {
		pd, ok := rctx.parametersDefs[key]
		if !ok {
			continue
		}
		configFormat := parameters.GetComponentConfigDescription(rctx.configDescs, key)
		if configFormat == nil || configFormat.FileFormatConfig == nil {
			continue
		}
		if !supportsReloadAction(pd, templateSpec) {
			continue
		}
		// Determine the appropriate ReloadPolicy.
		policy, err := r.resolveReconfigurePolicy(string(jsonPatch), configFormat.FileFormatConfig, &pd.Spec, templateSpec)
		if err != nil {
			return nil, err
		}
		// The template Exec path combines the restart requirement across files.
		// Keep the file-specific legacy policy for other reloads.
		if forceRestart && (!syncExec || pd.Spec.ReloadAction != nil) &&
			(policy != reconfigure.SyncDynamicReloadPolicy || !parameters.NeedDynamicReloadAction(&pd.Spec)) {
			continue
		}
		tasks = append(tasks, r.buildReloadTask(policy, templateSpec, rctx, pd, configFormat, patch))
	}

	if len(tasks) == 0 {
		tasks = append(tasks, r.buildTargetTask(reconfigure.RestartPolicy, templateSpec, rctx))
	}
	return r.templateReload(rctx, tasks, forceRestart)
}

func validateLegacyReloadActionSupport(rctx *reconcileContext, patch *core.ConfigPatchInfo) error {
	if patch == nil {
		return nil
	}
	for configFile := range patch.UpdateConfig {
		pd, ok := rctx.parametersDefs[configFile]
		if !ok || pd == nil || pd.Spec.ReloadAction == nil {
			continue
		}
		requirementState, err := parameters.LegacyConfigManagerRequirementStateForCluster(rctx.ClusterObj)
		if err != nil {
			return err
		}
		// A missing cluster marker is treated as "unknown" during controller upgrade races.
		// In that case we fall back to the live workload runtime check so existing instances
		// keep working until the parameters controller explicitly writes "true" or "false".
		if requirementState == parameters.LegacyConfigManagerRequirementCleanup {
			return fmt.Errorf("unsupported legacy reloadAction for component %q config %q (ParametersDefinition %q): cluster annotation %q is not enabled; only existing instances explicitly marked for legacy config-manager compatibility are supported, new addons must use ComponentDefinition lifecycle actions",
				rctx.ComponentName, configFile, pd.Name, constant.LegacyConfigManagerRequiredAnnotationKey)
		}
		if err := reconfigure.ValidateLegacyConfigManagerRuntime(rctx.its); err != nil {
			return fmt.Errorf("unsupported legacy reloadAction for component %q config %q (ParametersDefinition %q): %w; only existing instances explicitly marked for legacy config-manager compatibility and still carrying the legacy config-manager are supported, new addons must use ComponentDefinition lifecycle actions", rctx.ComponentName, configFile, pd.Name, err)
		}
	}
	return nil
}

func (r *ReconfigureReconciler) buildReloadTask(policy reconfigure.Policy,
	templateSpec *appsv1.ComponentFileTemplate, rctx *reconcileContext, pd *parametersv1alpha1.ParametersDefinition,
	configDescription *parametersv1alpha1.ComponentConfigDescription, patch *core.ConfigPatchInfo) reconfigure.Task {
	reCtx := reconfigure.Context{
		RequestCtx:        rctx.RequestCtx,
		Client:            rctx.Client,
		ConfigTemplate:    *templateSpec,
		ConfigMapName:     rctx.configMap.Name,
		ConfigHash:        computeTargetConfigHash(&rctx.RequestCtx, rctx.configMap.Data),
		ConfigData:        rctx.configMap.Data,
		Cluster:           rctx.ClusterObj,
		ClusterComponent:  rctx.ClusterComObj,
		Component:         rctx.ComponentObj,
		ITS:               rctx.its,
		ConfigDescription: configDescription,
		ParametersDef:     &pd.Spec,
		Patch:             patch,
	}
	return reconfigure.Task{Policy: policy, Ctx: reCtx}
}

func (r *ReconfigureReconciler) buildTargetTask(policy reconfigure.Policy, configTemplate *appsv1.ComponentFileTemplate, rctx *reconcileContext) reconfigure.Task {
	return reconfigure.Task{
		Policy: policy,
		Ctx: reconfigure.Context{
			RequestCtx:       rctx.RequestCtx,
			Client:           rctx.Client,
			ConfigTemplate:   *configTemplate,
			ConfigMapName:    rctx.configMap.Name,
			ConfigHash:       computeTargetConfigHash(&rctx.RequestCtx, rctx.configMap.Data),
			Cluster:          rctx.ClusterObj,
			ClusterComponent: rctx.ClusterComObj,
			Component:        rctx.ComponentObj,
			ITS:              rctx.its,
		},
	}
}

func (r *ReconfigureReconciler) resolveReconfigurePolicy(jsonPatch string, format *parametersv1alpha1.FileFormatConfig,
	pd *parametersv1alpha1.ParametersDefinitionSpec, templateSpec *appsv1.ComponentFileTemplate) (reconfigure.Policy, error) {
	var policy = reconfigure.NonePolicy
	dynamicUpdate, err := core.CheckUpdateDynamicParameters(format, pd, jsonPatch)
	if err != nil {
		return policy, err
	}
	hasDynamicUpdate, err := core.HasDynamicParameterUpdate(format, pd, jsonPatch)
	if err != nil {
		return policy, err
	}
	if pd.ReloadAction == nil && templateSpec != nil && templateSpec.Reconfigure != nil {
		if dynamicUpdate {
			return reconfigure.SyncDynamicReloadPolicy, nil
		}
		if parameters.ReloadStaticParameters(pd) || (hasDynamicUpdate && parameters.NeedDynamicReloadAction(pd)) {
			return reconfigure.DynamicReloadAndRestartPolicy, nil
		}
		return reconfigure.RestartPolicy, nil
	}

	// make decision
	switch {
	case !dynamicUpdate && (parameters.ReloadStaticParameters(pd) || (hasDynamicUpdate && parameters.NeedDynamicReloadAction(pd))): // static parameters update and need to do hot update
		policy = reconfigure.DynamicReloadAndRestartPolicy
	case !dynamicUpdate: // static parameters update and only need to restart
		policy = reconfigure.RestartPolicy
	case isAutoReload(pd.ReloadAction): // if core support hot update, don't need to do anything
		policy = reconfigure.AsyncDynamicReloadPolicy
	case r.enableSyncTrigger(pd.ReloadAction): // sync config-manager exec hot update
		policy = reconfigure.SyncDynamicReloadPolicy
	default: // config-manager auto trigger to hot update
		policy = reconfigure.AsyncDynamicReloadPolicy
	}
	return policy, nil
}

func (r *ReconfigureReconciler) enableSyncTrigger(reloadAction *parametersv1alpha1.ReloadAction) bool {
	if reloadAction == nil {
		return false
	}
	if reloadAction.ShellTrigger != nil {
		return !core.IsWatchModuleForShellTrigger(reloadAction.ShellTrigger)
	}
	return false
}

func (r *ReconfigureReconciler) updateConfigCMStatus(reqCtx intctrlutil.RequestCtx, cfg *corev1.ConfigMap, reconfigureType string, result *parameters.Result) (ctrl.Result, error) {
	configData, err := json.Marshal(cfg.Data)
	if err != nil {
		return intctrlutil.RequeueWithErrorAndRecordEvent(cfg, r.Recorder, err, reqCtx.Log)
	}

	if ok, err := updateAppliedConfigs(r.Client, reqCtx, cfg, configData, reconfigureType, result); err != nil || !ok {
		return intctrlutil.RequeueAfter(configReconcileInterval, reqCtx.Log, "failed to patch status and retry...", "error", err)
	}

	return intctrlutil.Reconciled()
}

// Apps publishes a single hash, action and argument list per template. Collect
// the files before submitting anything so one file cannot acknowledge another.
func (r *ReconfigureReconciler) templateReload(rctx *reconcileContext, tasks []reconfigure.Task, restart bool) ([]reconfigure.Task, error) {
	tpl := &tasks[0].Ctx.ConfigTemplate
	if !reconfigure.IsSyncExec(tpl.Reconfigure) {
		return tasks, nil
	}

	files := make(map[string]parametersv1alpha1.ComponentParameters)
	for _, task := range tasks {
		if pd := task.Ctx.ParametersDef; pd != nil && pd.ReloadAction != nil {
			return tasks, nil // Legacy config-manager requests are file-specific.
		}
		if task.Policy == reconfigure.RestartPolicy || task.Policy == reconfigure.DynamicReloadAndRestartPolicy {
			restart = true
		}
		if desc := task.Ctx.ConfigDescription; desc != nil {
			values, removedStatic := task.Ctx.FileParameters()
			files[desc.Name] = values
			restart = restart || removedStatic
		}
	}
	task := r.buildTargetTask(reconfigure.NonePolicy, tpl, rctx)
	restoreStatic, err := includeCurrentReload(rctx, task.Ctx, files)
	if err != nil {
		return nil, err
	}
	restart = restart || restoreStatic
	if restart {
		task.Policy = reconfigure.RestartPolicy
	}
	args := make(parametersv1alpha1.ComponentParameters)
	task.Ctx.ConfigData = make(map[string]string)
	for file, values := range files {
		pd := &rctx.parametersDefs[file].Spec
		if len(values) == 0 || (restart && !parameters.NeedDynamicReloadAction(pd) && !parameters.ReloadStaticParameters(pd)) {
			continue
		}
		for key, value := range values {
			if old, ok := args[key]; ok && !ptr.Equal(old, value) {
				return nil, fmt.Errorf("conflicting reload values for parameter %q in template %q", key, tpl.Name)
			}
			args[key] = value
		}
		if content, ok := rctx.configMap.Data[file]; ok {
			task.Ctx.ConfigData[file] = content
		}
	}
	if len(args) > 0 {
		task.Ctx.ReloadParameters = args
		task.Policy = reconfigure.SyncDynamicReloadPolicy
		if restart {
			task.Policy = reconfigure.DynamicReloadAndRestartPolicy
		}
	}
	return []reconfigure.Task{task}, nil
}

// An unfinished target can have applied any subset of its arguments. Resolve
// those keys against each rendered file, even files absent from the new diff.
func includeCurrentReload(rctx *reconcileContext, ctx reconfigure.Context, files map[string]parametersv1alpha1.ComponentParameters) (bool, error) {
	target := independentConfigurationTarget(rctx.ClusterObj, rctx.ComponentObj, rctx.configMap)
	if !reconfigure.IsSyncExecTarget(&ctx.ConfigTemplate, target) {
		return false, nil
	}
	last, err := getLastVersionConfig(rctx.configMap)
	if err != nil {
		return false, err
	}
	// A restore can match last-applied before the workload has observed it.
	// Drop its keys from a new diff only after the published action has converged.
	if ptr.Equal(target.ConfigHash, computeTargetConfigHash(nil, last)) &&
		reconfigure.ObserveTarget(ctx, target).Status == reconfigure.StatusNone {
		return false, nil
	}
	tpl := &ctx.ConfigTemplate
	restoreStatic := false
	missing := make(map[string][]string)
	declared := make(map[string][]string)
	for _, desc := range parameters.GetComponentConfigDescriptions(rctx.configDescs, tpl.Name) {
		pd := rctx.parametersDefs[desc.Name]
		content, ok := rctx.configMap.Data[desc.Name]
		if !ok || pd == nil || pd.Spec.ReloadAction != nil || desc.FileFormatConfig == nil {
			continue
		}
		schema := parameters.ResolveConfigParameterSchema(pd, tpl)
		var values map[string]string
		for _, arg := range target.ReconfigureArgs {
			if len(arg) != 1 && len(arg) != 2 {
				continue
			}
			key := arg[0]
			dynamic := core.IsDynamicParameter(key, &pd.Spec)
			if !dynamic && !parameters.ReloadStaticParameters(&pd.Spec) {
				continue
			}
			// A static exclusion list can classify keys from other files as dynamic.
			if _, owns := parameters.FindParameterSchema(schema, core.GetValidFieldName(key)); len(schema) > 0 && !owns {
				continue
			}
			if _, changed := files[desc.Name][key]; changed {
				continue
			}
			if values == nil {
				values, err = core.TransformConfigFileToKeyValueMap(desc.Name, rctx.configDescs, []byte(content))
				if err != nil {
					return false, err
				}
			}
			if files[desc.Name] == nil {
				files[desc.Name] = make(parametersv1alpha1.ComponentParameters)
			}
			if value, present := values[key]; present {
				files[desc.Name][key] = ptr.To(value)
				restoreStatic = restoreStatic || !dynamic
			} else if len(schema) > 0 || slices.Contains(pd.Spec.DynamicParameters, key) || slices.Contains(pd.Spec.StaticParameters, key) {
				declared[key] = append(declared[key], desc.Name)
			} else {
				missing[key] = append(missing[key], desc.Name)
			}
		}
	}
	// Infer removal only for keys absent across the template. Prefer declared
	// owners over files whose policy merely accepts unlisted keys.
	maps.Copy(missing, declared)
	for _, values := range files {
		for key := range values {
			delete(missing, key)
		}
	}
	for key, names := range missing {
		for _, name := range names {
			files[name][key] = nil
			restoreStatic = restoreStatic || !core.IsDynamicParameter(key, &rctx.parametersDefs[name].Spec)
		}
	}
	return restoreStatic, nil
}

func (r *ReconfigureReconciler) performUpgrade(rctx *reconcileContext, tasks []reconfigure.Task) (ctrl.Result, error) {
	var (
		err    error
		policy string
		status reconfigure.Status
	)
	for _, task := range tasks {
		policy = string(task.Policy)
		status, err = task.Reconfigure()
		if err != nil || status.Status != reconfigure.StatusNone {
			break
		}
	}
	if err == nil && status.Status == reconfigure.StatusRetry && (policy == string(reconfigure.NonePolicy) ||
		policy == string(reconfigure.SyncDynamicReloadPolicy) || policy == string(reconfigure.DynamicReloadAndRestartPolicy)) {
		revision := rctx.configMap.Annotations[constant.ConfigurationRevision]
		result := parseResult(rctx.configMap.Annotations[core.GenerateRevisionPhaseKey(revision)], revision)
		if revision != "" && result.Revision == revision && result.Phase == parametersv1alpha1.CFinishedPhase {
			// Invalidate completed recovery before publishing its target so an interruption
			// cannot leave the repaired target paired with an old Finished result.
			return r.status(rctx, policy, status, nil)
		}
	}
	if err1 := r.submit(rctx); err1 != nil {
		return intctrlutil.RequeueAfter(configReconcileInterval, rctx.Log, "failed to submit configuration changes", "error", err1)
	}
	if err != nil || status.Status != reconfigure.StatusNone {
		return r.status(rctx, policy, status, err)
	}
	return r.succeed(rctx, policy, status)
}

func (r *ReconfigureReconciler) submit(rctx *reconcileContext) error {
	if rctx.ComponentObj != nil && rctx.ComponentObj.Labels[constant.KBAppShardingNameLabelKey] == "" {
		if rctx.ClusterObj == nil || rctx.ClusterObjCopy == nil {
			return fmt.Errorf("the cluster object is nil")
		}
		if reflect.DeepEqual(rctx.ClusterObj.Spec, rctx.ClusterObjCopy.Spec) {
			return nil
		}
		return rctx.Client.Update(rctx.RequestCtx.Ctx, rctx.ClusterObj)
	}
	if rctx.ComponentObj == nil || rctx.ComponentObjCopy == nil {
		return fmt.Errorf("the component object is nil")
	}
	if reflect.DeepEqual(rctx.ComponentObj.Spec, rctx.ComponentObjCopy.Spec) {
		return nil
	}
	return rctx.Client.Update(rctx.RequestCtx.Ctx, rctx.ComponentObj)
}

func (r *ReconfigureReconciler) status(rctx *reconcileContext, policy string, status reconfigure.Status, err error) (ctrl.Result, error) {
	updatePhase := func(phase parametersv1alpha1.ParameterPhase, options ...options) (ctrl.Result, error) {
		return updateConfigPhaseWithResult(rctx.Client, rctx.RequestCtx, rctx.configMap, reconciled(status, policy, phase, options...))
	}

	switch status.Status {
	case reconfigure.StatusFailedAndRetry:
		return updatePhase(parametersv1alpha1.CFailedPhase, withFailed(err, true))
	case reconfigure.StatusRetry:
		return updatePhase(parametersv1alpha1.CUpgradingPhase)
	case parametersv1alpha1.ExecResultActionFailed, parametersv1alpha1.ExecResultOutcomeUnknown:
		return updatePhase(parametersv1alpha1.CFailedAndPausePhase, func(result *parameters.Result) {
			result.Failed, result.Retry = true, false
		})
	case reconfigure.StatusFailed:
		return updatePhase(parametersv1alpha1.CFailedAndPausePhase, withFailed(err, false))
	case reconfigure.StatusNone:
		return r.succeed(rctx, policy, status)
	default:
		return updatePhase(parametersv1alpha1.CFailedAndPausePhase, withFailed(core.MakeError("unknown status: %s", status.Status), false))
	}
}

func (r *ReconfigureReconciler) succeed(rctx *reconcileContext, policy string, status reconfigure.Status) (ctrl.Result, error) {
	rctx.Recorder.Eventf(rctx.configMap,
		corev1.EventTypeNormal,
		reasonReconfigureSucceed,
		"the reconfigure[%s] has been processed successfully",
		policy)
	result := reconciled(status, policy, parametersv1alpha1.CFinishedPhase)
	return r.updateConfigCMStatus(rctx.RequestCtx, rctx.configMap, policy, &result)
}

func computeTargetConfigHash(reqCtx *intctrlutil.RequestCtx, data map[string]string) *string {
	hash, err := intctrlutil.ComputeHash(data)
	if err != nil {
		if reqCtx != nil {
			reqCtx.Log.Error(err, "failed to get configuration version!")
		}
		return nil
	}
	return &hash
}

func createConfigPatch(cfg *corev1.ConfigMap, configSpec *appsv1.ComponentFileTemplate,
	configDescs []parametersv1alpha1.ComponentConfigDescription, paramsDefs map[string]*parametersv1alpha1.ParametersDefinition) (*core.ConfigPatchInfo, bool, error) {
	if len(configDescs) == 0 {
		return nil, true, nil
	}
	lastConfig, err := getLastVersionConfig(cfg)
	if err != nil {
		return nil, false, core.WrapError(err, "failed to get last version data. config[%v]", client.ObjectKeyFromObject(cfg))
	}

	patch, restart, err := core.CreateConfigPatch(lastConfig, cfg.Data, configDescs, true)
	if err != nil {
		return nil, false, err
	}
	if !restart {
		restart = needRestart(paramsDefs, patch, configSpec)
	}
	return patch, restart, nil
}

func getLastVersionConfig(cm *corev1.ConfigMap) (map[string]string, error) {
	data := make(map[string]string, 0)
	cfgContent, ok := cm.GetAnnotations()[constant.LastAppliedConfigAnnotationKey]
	if !ok {
		return data, nil
	}

	if err := json.Unmarshal([]byte(cfgContent), &data); err != nil {
		return nil, err
	}

	return data, nil
}

func needRestart(paramsDefs map[string]*parametersv1alpha1.ParametersDefinition, patch *core.ConfigPatchInfo, configSpec *appsv1.ComponentFileTemplate) bool {
	if patch == nil {
		return false
	}
	for key := range patch.UpdateConfig {
		if paramsDef, ok := paramsDefs[key]; !ok || !supportsReloadAction(paramsDef, configSpec) {
			return true
		}
	}
	return false
}

func supportsReloadAction(paramsDef *parametersv1alpha1.ParametersDefinition, configSpec *appsv1.ComponentFileTemplate) bool {
	if paramsDef != nil && isSupportReload(paramsDef.Spec.ReloadAction) {
		return true
	}
	return configSpec != nil && configSpec.Reconfigure != nil
}

func isSupportReload(reload *parametersv1alpha1.ReloadAction) bool {
	return reload != nil && isValidReloadPolicy(*reload)
}

func isValidReloadPolicy(reload parametersv1alpha1.ReloadAction) bool {
	return reload.AutoTrigger != nil || reload.ShellTrigger != nil
}

func isAutoReload(reload *parametersv1alpha1.ReloadAction) bool {
	return reload != nil && reload.AutoTrigger != nil
}

type options = func(*parameters.Result)

func reconciled(status reconfigure.Status, policy string, phase parametersv1alpha1.ParameterPhase, options ...options) parameters.Result {
	result := parameters.Result{
		Policy:        policy,
		Phase:         phase,
		ExecResult:    status.Status,
		ExpectedCount: status.ExpectedCount,
		SucceedCount:  status.SucceedCount,
		Retry:         true,
		Message:       status.Reason,
	}
	for _, option := range options {
		option(&result)
	}
	return result
}

func unReconciled(phase parametersv1alpha1.ParameterPhase, revision string, message string) parameters.Result {
	return parameters.Result{
		Phase:         phase,
		Revision:      revision,
		Message:       message,
		SucceedCount:  core.NotStarted,
		ExpectedCount: core.Unconfirmed,
		Failed:        false,
		Retry:         false,
	}
}

func isReconciledResult(result parameters.Result) bool {
	return result.ExecResult != "" && result.Policy != ""
}

func withFailed(err error, retry bool) options {
	return func(result *parameters.Result) {
		result.Retry = retry
		if err != nil {
			result.Failed = true
			result.Message = err.Error()
		}
	}
}

func checkEnableCfgUpgrade(object client.Object) bool {
	// check user's upgrade switch
	// config.kubeblocks.io/disable-reconfigure = "false"
	annotations := object.GetAnnotations()
	value, ok := annotations[constant.DisableUpgradeInsConfigurationAnnotationKey]
	if !ok {
		return true
	}

	enable, err := strconv.ParseBool(value)
	if err == nil && enable {
		return false
	}

	return true
}

func updateConfigPhase(cli client.Client, ctx intctrlutil.RequestCtx, config *corev1.ConfigMap, phase parametersv1alpha1.ParameterPhase, message string) (ctrl.Result, error) {
	return updateConfigPhaseWithResult(cli, ctx, config, unReconciled(phase, "", message))
}

func updateConfigPhaseWithResult(cli client.Client, ctx intctrlutil.RequestCtx, config *corev1.ConfigMap, result parameters.Result) (ctrl.Result, error) {
	revision, ok := config.ObjectMeta.Annotations[constant.ConfigurationRevision]
	if !ok || revision == "" {
		return intctrlutil.Reconciled()
	}

	patch := client.MergeFromWithOptions(config.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if config.ObjectMeta.Annotations == nil {
		config.ObjectMeta.Annotations = map[string]string{}
	}

	if result.Failed && !result.Retry && result.ExecResult != parametersv1alpha1.ExecResultActionFailed && result.ExecResult != parametersv1alpha1.ExecResultOutcomeUnknown {
		ctx.Log.Info(fmt.Sprintf("failed to reconcile and disable retry for configmap[%+v]", client.ObjectKeyFromObject(config)))
		config.ObjectMeta.Annotations[constant.DisableUpgradeInsConfigurationAnnotationKey] = strconv.FormatBool(true)
	}

	gcConfigRevision(config)
	if _, ok := config.ObjectMeta.Annotations[core.GenerateRevisionPhaseKey(revision)]; !ok || isReconciledResult(result) {
		result.Revision = revision
		b, _ := json.Marshal(result)
		config.ObjectMeta.Annotations[core.GenerateRevisionPhaseKey(revision)] = string(b)
	}

	if err := cli.Patch(ctx.Ctx, config, patch); err != nil {
		return intctrlutil.RequeueWithError(err, ctx.Log, "")
	}
	if result.Retry {
		return intctrlutil.RequeueAfter(configReconcileInterval, ctx.Log, "")
	}
	return intctrlutil.Reconciled()
}

func checkAndApplyConfigsChanged(client client.Client, ctx intctrlutil.RequestCtx, cm *corev1.ConfigMap) (bool, error) {
	annotations := cm.GetAnnotations()

	configData, err := json.Marshal(cm.Data)
	if err != nil {
		return false, err
	}

	lastConfig, ok := annotations[constant.LastAppliedConfigAnnotationKey]
	if !ok {
		return updateAppliedConfigs(client, ctx, cm, configData, core.ReconfigureCreatedPhase, nil)
	}

	return lastConfig == string(configData), nil
}

func updateAppliedConfigs(cli client.Client, ctx intctrlutil.RequestCtx, config *corev1.ConfigMap, configData []byte, reconfigurePhase string, result *parameters.Result) (bool, error) {

	patch := client.MergeFromWithOptions(config.DeepCopy(), client.MergeFromWithOptimisticLock{})
	if config.ObjectMeta.Annotations == nil {
		config.ObjectMeta.Annotations = map[string]string{}
	}

	gcConfigRevision(config)
	if revision, ok := config.ObjectMeta.Annotations[constant.ConfigurationRevision]; ok && revision != "" {
		if result == nil {
			result = ptr.To(unReconciled(parametersv1alpha1.CFinishedPhase, "", fmt.Sprintf("phase: %s", reconfigurePhase)))
		}
		result.Revision = revision
		b, _ := json.Marshal(result)
		config.ObjectMeta.Annotations[core.GenerateRevisionPhaseKey(revision)] = string(b)
	}
	config.ObjectMeta.Annotations[constant.LastAppliedConfigAnnotationKey] = string(configData)
	hash, err := intctrlutil.ComputeHash(config.Data)
	if err != nil {
		return false, err
	}
	config.ObjectMeta.Labels[constant.CMInsConfigurationHashLabelKey] = hash

	// delete reconfigure-policy
	delete(config.ObjectMeta.Annotations, constant.UpgradePolicyAnnotationKey)
	if err := cli.Patch(ctx.Ctx, config, patch); err != nil {
		return false, err
	}

	return true, nil
}
