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
	"fmt"
	"reflect"
	"slices"
	"strconv"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	utilerrors "k8s.io/apimachinery/pkg/util/errors"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

// ComponentParameterReconciler reconciles a ComponentParameter object
type ComponentParameterReconciler struct {
	client.Client
	Scheme   *runtime.Scheme
	Recorder record.EventRecorder
}

// +kubebuilder:rbac:groups=parameters.kubeblocks.io,resources=componentparameters,verbs=get;list;watch;create;update;patch;delete
// +kubebuilder:rbac:groups=parameters.kubeblocks.io,resources=componentparameters/status,verbs=get;update;patch
// +kubebuilder:rbac:groups=parameters.kubeblocks.io,resources=componentparameters/finalizers,verbs=update

// Reconcile is part of the main kubernetes reconciliation loop which aims to
// move the current state of the cluster closer to the desired state.
//
// For more details, check Reconcile and its Result here:
// - https://pkg.go.dev/sigs.k8s.io/controller-runtime@v0.14.4/pkg/reconcile
func (r *ComponentParameterReconciler) Reconcile(ctx context.Context, req ctrl.Request) (ctrl.Result, error) {
	reqCtx := intctrlutil.RequestCtx{
		Ctx:      ctx,
		Req:      req,
		Recorder: r.Recorder,
		Log: log.FromContext(ctx).
			WithName("ComponentParameterReconciler").
			WithValues("Namespace", req.Namespace, "ComponentParameter", req.Name),
	}

	componentParam := &parametersv1alpha1.ComponentParameter{}
	if err := r.Client.Get(reqCtx.Ctx, reqCtx.Req.NamespacedName, componentParam); err != nil {
		return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, "")
	}

	res, err := intctrlutil.HandleCRDeletion(reqCtx, r, componentParam, constant.ConfigFinalizerName, r.deletionHandler(reqCtx, componentParam))
	if res != nil {
		return *res, err
	}
	return r.reconcile(reqCtx, componentParam)
}

// SetupWithManager sets up the controller with the Manager.
func (r *ComponentParameterReconciler) SetupWithManager(mgr ctrl.Manager) error {
	return intctrlutil.NewControllerManagedBy(mgr).
		For(&parametersv1alpha1.ComponentParameter{}).
		WithOptions(controller.Options{
			MaxConcurrentReconciles: viper.GetInt(constant.CfgKBReconcileWorkers) / 4,
		}).
		Owns(&corev1.ConfigMap{}).
		Watches(&appsv1.Component{}, handler.EnqueueRequestsFromMapFunc(r.enqueueByComponent)).
		Complete(r)
}

func (r *ComponentParameterReconciler) enqueueByComponent(_ context.Context, object client.Object) []reconcile.Request {
	comp, ok := object.(*appsv1.Component)
	if !ok {
		return nil
	}
	return []reconcile.Request{{
		NamespacedName: types.NamespacedName{
			Namespace: comp.Namespace,
			Name:      comp.Name,
		},
	}}
}

func (r *ComponentParameterReconciler) reconcile(reqCtx intctrlutil.RequestCtx, compParam *parametersv1alpha1.ComponentParameter) (ctrl.Result, error) {
	fetcherTask, err := prepareReconcileTask(reqCtx, r.Client, compParam)
	if err != nil {
		return intctrlutil.RequeueWithError(err, reqCtx.Log, errors.Wrap(err, "failed to get related object").Error())
	}
	if model.IsObjectDeleting(fetcherTask.ComponentObj) {
		reqCtx.Log.Info("cluster is deleting, skip reconcile")
		return intctrlutil.Reconciled()
	}
	if fetcherTask.ClusterComObj == nil || fetcherTask.ComponentObj == nil {
		return r.failWithInvalidComponent(reqCtx, compParam)
	}

	// Reconcile the internal execution model in stages:
	// 1. ensure the config item skeleton exists and is aligned with the current component definition;
	// 2. project spec.init/spec.desired into the skeletonized config item details;
	// 3. execute the downstream render/reconfigure flow only after spec has stabilized.
	//
	// Each spec mutation returns early and relies on the next reconcile to continue with a fresh view.
	skeletonUpdated, err := r.reconcileConfigItemDetails(reqCtx, compParam, fetcherTask)
	if err != nil {
		return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, errors.Wrap(err, "failed to reconcile config item details").Error())
	}
	if skeletonUpdated {
		return intctrlutil.Reconciled()
	}

	specUpdated, sharedInputsInvalid, err := r.reconcileParameterValues(reqCtx, compParam, fetcherTask)
	if err != nil {
		return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, errors.Wrap(err, "failed to reconcile parameter values").Error())
	}
	if specUpdated {
		return intctrlutil.Reconciled()
	}

	hasInstanceParameters := len(compParam.Spec.Instances) > 0 || len(compParam.Status.Instances) > 0
	if sharedInputsInvalid && !hasInstanceParameters {
		return intctrlutil.Reconciled()
	}
	tasks := generateReconcileTasks(reqCtx, compParam, fetcherTask.ComponentObj.Generation)
	if len(tasks) == 0 && !hasInstanceParameters {
		reqCtx.Log.Info("nothing to reconcile")
		return intctrlutil.Reconciled()
	}
	taskCtx, err := newTaskContext(reqCtx.Ctx, r.Client, compParam, fetcherTask)
	if err != nil {
		return intctrlutil.RequeueWithError(err, reqCtx.Log, errors.Wrap(err, "failed to create task context").Error())
	}
	var sharedErr error
	if !sharedInputsInvalid {
		sharedErr = r.runTasks(taskCtx, tasks, fetcherTask)
	}
	if hasInstanceParameters {
		// Shared failures must not block independent instance updates or withdrawals.
		wait, err := r.reconcileInstanceParameters(taskCtx, fetcherTask, sharedInputsInvalid || sharedErr != nil)
		if err != nil {
			if sharedErr != nil {
				err = utilerrors.NewAggregate([]error{sharedErr, err})
			}
			return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log, "failed to reconcile instance template parameters")
		}
		if wait && sharedErr == nil {
			return intctrlutil.RequeueAfter(configReconcileInterval, reqCtx.Log, "waiting for instance template configuration")
		}
	}
	if sharedErr != nil {
		return intctrlutil.CheckedRequeueWithError(sharedErr, reqCtx.Log,
			errors.Wrap(sharedErr, "failed to run parameters reconcile task").Error())
	}
	return intctrlutil.Reconciled()
}

func (r *ComponentParameterReconciler) reconcileInstanceParameters(taskCtx *taskContext, resource *Task, sharedFailed bool) (bool, error) {
	ctx := taskCtx.ctx
	compParam := taskCtx.componentParameter
	original := compParam.DeepCopy()
	for _, instance := range compParam.Spec.Instances {
		if parameterInstanceStatus(compParam, instance.Name) == nil {
			compParam.Status.Instances = append(compParam.Status.Instances, parametersv1alpha1.InstanceTemplateParameterStatus{
				Name: instance.Name,
			})
		}
	}
	// A status entry survives withdrawal or interruption after publishing the scoped ConfigMap.
	if len(compParam.Status.Instances) != len(original.Status.Instances) {
		if !sharedFailed {
			r.updateCompParamStatus(compParam, nil)
		}
		return true, r.Client.Status().Patch(ctx, compParam, client.MergeFrom(original))
	}

	cms := &corev1.ConfigMapList{}
	if err := r.List(ctx, cms, client.InNamespace(compParam.Namespace),
		client.MatchingLabels(constant.GetCompLabels(compParam.Spec.ClusterName, compParam.Spec.ComponentName)),
		client.HasLabels{constant.KBAppInstanceTemplateLabelKey, constant.CMConfigurationSpecProviderLabelKey}); err != nil {
		return false, err
	}
	owned := ownedInstanceParameterConfigMaps(compParam, cms.Items)
	its, err := r.getParameterWorkload(ctx, compParam)
	if err != nil {
		return false, err
	}

	cluster := resource.ClusterObj.DeepCopy()
	componentSpec := cluster.Spec.GetComponentByName(compParam.Spec.ComponentName)
	retained, requested := sets.New[string](), sets.New[string]()
	wait := false
	for _, override := range compParam.Spec.Instances {
		requested.Insert(override.Name)
		status := parameterInstanceStatus(compParam, override.Name)
		if componentSpec == nil {
			setInstanceParameterValidity(status, compParam.Generation, metav1.ConditionFalse, "InvalidTarget",
				"instance template parameters require a component declared in spec.componentSpecs")
			continue
		}
		index := slices.IndexFunc(componentSpec.Instances, func(instance appsv1.InstanceTemplate) bool { return instance.Name == override.Name })
		if index == -1 {
			setInstanceParameterValidity(status, compParam.Generation, metav1.ConditionFalse, "InvalidTarget",
				fmt.Sprintf("instance template %q is not defined for this component", override.Name))
			continue
		}
		instance := &componentSpec.Instances[index]
		items, scopedCtx, err := instanceParameterItems(taskCtx, resource, instance, override.Desired)
		if err != nil {
			if apierrors.IsNotFound(err) || apierrors.IsTimeout(err) {
				setInstanceParameterValidity(status, compParam.Generation, metav1.ConditionUnknown, "DependencyNotReady", err.Error())
				wait = true
			} else {
				setInstanceParameterValidity(status, compParam.Generation, metav1.ConditionFalse, "InvalidInput", err.Error())
			}
			for name, cm := range owned {
				if cm.Labels[constant.KBAppInstanceTemplateLabelKey] == override.Name {
					retained.Insert(name)
				}
			}
			continue
		}

		setInstanceParameterValidity(status, compParam.Generation, metav1.ConditionTrue, "ValidInputs", "")
		for _, item := range items {
			retained.Insert(instanceParameterConfigMapName(compParam, instance.Name, item.Name))
			itemStatus := reconcileInstanceParameterConfig(scopedCtx, resource, its, instance, item, owned, status.ConfigurationItemStatus)
			upsertInstanceParameterConfigStatus(status, itemStatus)
			if !parameters.IsFailedPhase(itemStatus.Phase) && !parameters.IsParameterFinished(itemStatus.Phase) {
				wait = true
			}
		}
	}

	obsolete := make(map[string]*corev1.ConfigMap)
	for name, cm := range owned {
		if !retained.Has(name) {
			obsolete[name] = cm
		}
	}
	pending, err := r.withdrawInstanceParameterConfigs(ctx, compParam, resource.ClusterObj, cluster, resource.ComponentObj.Spec.Instances, its, obsolete)
	if err != nil {
		return false, err
	}
	for name := range pending {
		cm := obsolete[name]
		scope := cm.Labels[constant.KBAppInstanceTemplateLabelKey]
		config := cm.Labels[constant.CMConfigurationSpecProviderLabelKey]
		if status := parameterInstanceStatus(compParam, scope); status != nil {
			if !requested.Has(scope) {
				meta.RemoveStatusCondition(&status.Conditions, "Valid")
			}
			if item := findConfigItemStatus(status.ConfigurationItemStatus, config); item != nil {
				item.Phase, item.Message, item.ReconcileDetail = parametersv1alpha1.CRunningPhase, nil, nil
			} else {
				status.ConfigurationItemStatus = append(status.ConfigurationItemStatus, parametersv1alpha1.ConfigTemplateItemDetailStatus{
					Name: config, Phase: parametersv1alpha1.CRunningPhase,
				})
			}
		}
		requested.Insert(scope)
		retained.Insert(name)
	}
	wait = wait || len(pending) > 0
	compParam.Status.Instances = slices.DeleteFunc(compParam.Status.Instances, func(status parametersv1alpha1.InstanceTemplateParameterStatus) bool {
		return !requested.Has(status.Name)
	})
	for i := range compParam.Status.Instances {
		status := &compParam.Status.Instances[i]
		status.ConfigurationItemStatus = slices.DeleteFunc(status.ConfigurationItemStatus, func(config parametersv1alpha1.ConfigTemplateItemDetailStatus) bool {
			return !retained.Has(instanceParameterConfigMapName(compParam, status.Name, config.Name))
		})
	}
	if !sharedFailed {
		r.updateCompParamStatus(compParam, nil)
	}
	if reflect.DeepEqual(compParam.Status, original.Status) {
		return wait, nil
	}
	return wait, r.Client.Status().Patch(ctx, compParam, client.MergeFrom(original))
}

func ownedInstanceParameterConfigMaps(compParam *parametersv1alpha1.ComponentParameter, cms []corev1.ConfigMap) map[string]*corev1.ConfigMap {
	owned := make(map[string]*corev1.ConfigMap)
	for i := range cms {
		cm := &cms[i]
		if cm.Labels[constant.KBAppInstanceTemplateLabelKey] != "" &&
			cm.Labels[constant.CMConfigurationSpecProviderLabelKey] != "" && model.IsOwnerOf(compParam, cm) {
			owned[cm.Name] = cm
		}
	}
	return owned
}

func (r *ComponentParameterReconciler) getParameterWorkload(ctx context.Context, compParam *parametersv1alpha1.ComponentParameter) (*workloads.InstanceSet, error) {
	its := &workloads.InstanceSet{}
	key := client.ObjectKey{
		Namespace: compParam.Namespace,
		Name:      constant.GenerateWorkloadNamePattern(compParam.Spec.ClusterName, compParam.Spec.ComponentName),
	}
	if err := r.Get(ctx, key, its); err != nil {
		return nil, client.IgnoreNotFound(err)
	}
	return its, nil
}

func (r *ComponentParameterReconciler) withdrawInstanceParameterConfigs(ctx context.Context, compParam *parametersv1alpha1.ComponentParameter,
	current, desired *appsv1.Cluster, instances []appsv1.InstanceTemplate, its *workloads.InstanceSet,
	obsolete map[string]*corev1.ConfigMap) (sets.Set[string], error) {
	if spec := desired.Spec.GetComponentByName(compParam.Spec.ComponentName); spec != nil {
		for i := range spec.Instances {
			instance := &spec.Instances[i]
			instance.Configs = slices.DeleteFunc(instance.Configs, func(config appsv1.ClusterComponentConfig) bool {
				if config.ConfigMap == nil {
					return false
				}
				cm := obsolete[config.ConfigMap.Name]
				return cm != nil && cm.Labels[constant.KBAppInstanceTemplateLabelKey] == instance.Name &&
					cm.Labels[constant.CMConfigurationSpecProviderLabelKey] == ptr.Deref(config.Name, "")
			})
		}
	}
	if !reflect.DeepEqual(current.Spec, desired.Spec) {
		if err := r.Update(ctx, desired); err != nil {
			return nil, err
		}
		// Check downstream references after the Cluster bindings have been committed.
		return sets.KeySet(obsolete), nil
	}

	pending := sets.New[string]()
	for name, cm := range obsolete {
		scope := cm.Labels[constant.KBAppInstanceTemplateLabelKey]
		targetExists := slices.ContainsFunc(instances, func(instance appsv1.InstanceTemplate) bool { return instance.Name == scope })
		if componentReferencesParameterConfig(instances, scope, name) || instanceConfigInUse(its, scope, name, targetExists) {
			pending.Insert(name)
			continue
		}
		if err := client.IgnoreNotFound(removeConfigRelatedFinalizer(ctx, r.Client, []corev1.ConfigMap{*cm})); err != nil {
			return nil, err
		}
		if err := client.IgnoreNotFound(r.Delete(ctx, cm)); err != nil {
			return nil, err
		}
	}
	return pending, nil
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

func (r *ComponentParameterReconciler) reconcileConfigItemDetails(reqCtx intctrlutil.RequestCtx, compParam *parametersv1alpha1.ComponentParameter, fetchTask *Task) (bool, error) {
	return reconcileConfigItemDetailsIntoSpec(reqCtx.Ctx, r.Client, compParam, fetchTask)
}

func (r *ComponentParameterReconciler) reconcileParameterValues(reqCtx intctrlutil.RequestCtx, compParam *parametersv1alpha1.ComponentParameter, fetchTask *Task) (bool, bool, error) {
	if compParam.Spec.Initial == nil && compParam.Spec.Desired == nil && !hasManagedParameterOverlays(&compParam.Spec) {
		return false, false, nil
	}
	patched, err := reconcileParameterValuesIntoSpec(reqCtx.Ctx, r.Client, compParam, fetchTask)
	if err == nil {
		return patched, false, nil
	}
	if statusErr := r.failWithParameterValues(reqCtx, compParam, err); statusErr != nil {
		return false, false, statusErr
	}
	return false, true, nil
}

func (r *ComponentParameterReconciler) failWithInvalidComponent(reqCtx intctrlutil.RequestCtx, compParam *parametersv1alpha1.ComponentParameter) (ctrl.Result, error) {
	msg := fmt.Sprintf("not found cluster component: [%s]", compParam.Spec.ComponentName)

	reqCtx.Log.Error(fmt.Errorf("%s", msg), "")
	patch := client.MergeFrom(compParam.DeepCopy())
	compParam.Status.Message = msg
	if err := r.Client.Status().Patch(reqCtx.Ctx, compParam, patch); err != nil {
		return intctrlutil.CheckedRequeueWithError(err, reqCtx.Log,
			errors.Wrap(err, "failed to update componentParameter status").Error())
	}
	return intctrlutil.Reconciled()
}

func (r *ComponentParameterReconciler) failWithParameterValues(reqCtx intctrlutil.RequestCtx, compParam *parametersv1alpha1.ComponentParameter, cause error) error {
	msg := cause.Error()
	if compParam.Status.ObservedGeneration == compParam.Generation &&
		compParam.Status.Phase == parametersv1alpha1.CMergeFailedPhase &&
		compParam.Status.Message == msg {
		return nil
	}
	patch := client.MergeFrom(compParam.DeepCopy())
	compParam.Status.ObservedGeneration = compParam.Generation
	compParam.Status.Phase = parametersv1alpha1.CMergeFailedPhase
	compParam.Status.Message = msg
	return r.Client.Status().Patch(reqCtx.Ctx, compParam, patch)
}

func (r *ComponentParameterReconciler) runTasks(taskCtx *taskContext, tasks []Task, resource *Task) error {
	var (
		errs          []error
		compParameter = taskCtx.componentParameter
	)

	patch := client.MergeFrom(compParameter.DeepCopy())
	revision := strconv.FormatInt(compParameter.GetGeneration(), 10)
	for _, task := range tasks {
		if err := task.Do(resource, taskCtx, revision); err != nil {
			errs = append(errs, err)
			continue
		}
	}

	r.updateCompParamStatus(compParameter, errs)
	if err := r.Client.Status().Patch(taskCtx.ctx, compParameter, patch); err != nil {
		errs = append(errs, err)
	}
	if len(errs) == 0 {
		return nil
	}
	return utilerrors.NewAggregate(errs)
}

func (r *ComponentParameterReconciler) updateCompParamStatus(compParam *parametersv1alpha1.ComponentParameter, errs []error) {
	status, generation := &compParam.Status, compParam.Generation
	status.ObservedGeneration = generation
	status.Message = ""
	status.Phase = parameters.AggregateConfigPhase(status.ConfigurationItemStatus)
	if len(errs) > 0 {
		status.Message = utilerrors.NewAggregate(errs).Error()
	}
	if parameters.IsFailedPhase(status.Phase) {
		return
	}
	for _, instance := range compParam.Spec.Instances {
		if parameterInstanceStatus(compParam, instance.Name) == nil {
			status.Phase = parametersv1alpha1.CRunningPhase
			break
		}
	}
	for _, instance := range status.Instances {
		valid := meta.FindStatusCondition(instance.Conditions, "Valid")
		if valid == nil || valid.ObservedGeneration != generation || valid.Status == metav1.ConditionUnknown {
			status.Phase = parametersv1alpha1.CRunningPhase
			continue
		}
		if valid.Status == metav1.ConditionFalse {
			status.Phase = parametersv1alpha1.CMergeFailedPhase
			return
		}
		phase := parameters.AggregateConfigPhase(instance.ConfigurationItemStatus)
		if parameters.IsFailedPhase(phase) {
			status.Phase = phase
			return
		}
		if !parameters.IsParameterFinished(phase) {
			status.Phase = parametersv1alpha1.CRunningPhase
		}
	}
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

func setInstanceParameterValidity(status *parametersv1alpha1.InstanceTemplateParameterStatus, generation int64,
	valid metav1.ConditionStatus, reason, message string) {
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

func (r *ComponentParameterReconciler) deletionHandler(reqCtx intctrlutil.RequestCtx, compParam *parametersv1alpha1.ComponentParameter) func() (*ctrl.Result, error) {
	return func() (*ctrl.Result, error) {
		cms := &corev1.ConfigMapList{}
		listOpts := []client.ListOption{
			client.InNamespace(compParam.GetNamespace()),
			client.MatchingLabels(constant.GetCompLabels(compParam.Spec.ClusterName, compParam.Spec.ComponentName)),
		}
		if err := r.Client.List(reqCtx.Ctx, cms, listOpts...); err != nil {
			return &reconcile.Result{}, err
		}
		if obsolete := ownedInstanceParameterConfigMaps(compParam, cms.Items); len(obsolete) > 0 {
			cluster := &appsv1.Cluster{}
			clusterKey := client.ObjectKey{Namespace: compParam.Namespace, Name: compParam.Spec.ClusterName}
			if err := client.IgnoreNotFound(r.Get(reqCtx.Ctx, clusterKey, cluster)); err != nil {
				return &reconcile.Result{}, err
			}
			comp := &appsv1.Component{}
			compKey := client.ObjectKey{
				Namespace: compParam.Namespace,
				Name:      constant.GenerateClusterComponentName(compParam.Spec.ClusterName, compParam.Spec.ComponentName),
			}
			if err := client.IgnoreNotFound(r.Get(reqCtx.Ctx, compKey, comp)); err != nil {
				return &reconcile.Result{}, err
			}
			its, err := r.getParameterWorkload(reqCtx.Ctx, compParam)
			if err != nil {
				return &reconcile.Result{}, err
			}
			pending, err := r.withdrawInstanceParameterConfigs(reqCtx.Ctx, compParam, cluster, cluster.DeepCopy(), comp.Spec.Instances, its, obsolete)
			if err != nil {
				return &reconcile.Result{}, err
			}
			if len(pending) > 0 {
				return &ctrl.Result{RequeueAfter: configReconcileInterval}, nil
			}
			cms.Items = slices.DeleteFunc(cms.Items, func(cm corev1.ConfigMap) bool { return obsolete[cm.Name] != nil })
		}
		if err := removeConfigRelatedFinalizer(reqCtx.Ctx, r.Client, cms.Items); err != nil {
			return &reconcile.Result{}, err
		}
		return nil, nil
	}
}

func removeConfigRelatedFinalizer(ctx context.Context, cli client.Client, objs []corev1.ConfigMap) error {
	for _, obj := range objs {
		if !controllerutil.ContainsFinalizer(&obj, constant.ConfigFinalizerName) {
			continue
		}
		patch := client.MergeFrom(obj.DeepCopy())
		controllerutil.RemoveFinalizer(&obj, constant.ConfigFinalizerName)
		if err := cli.Patch(ctx, &obj, patch); err != nil {
			return err
		}
	}
	return nil
}
