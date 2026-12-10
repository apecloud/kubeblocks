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

package operations

import (
	"context"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/sharding"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
)

type reconfigureAction struct {
}

func init() {
	reAction := reconfigureAction{}
	opsManager := GetOpsManager()
	reconfigureBehaviour := OpsBehaviour{
		// REVIEW: can do opsrequest if not running?
		FromClusterPhases: appsv1.GetReconfiguringRunningPhases(),
		// TODO: add cluster reconcile Reconfiguring phase.
		ToClusterPhase: appsv1.UpdatingClusterPhase,
		QueueByCluster: true,
		OpsHandler:     &reAction,
	}
	opsManager.RegisterOps(opsv1alpha1.ReconfiguringType, reconfigureBehaviour)
}

var noRequeueAfter time.Duration = 0

// ActionStartedCondition the started condition when handle the reconfiguring request.
func (r *reconfigureAction) ActionStartedCondition(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (*metav1.Condition, error) {
	return opsv1alpha1.NewReconfigureCondition(opsRes.OpsRequest), nil
}

func (r *reconfigureAction) SaveLastConfiguration(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	return nil
}

func (r *reconfigureAction) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	opsDeepCopy := resource.OpsRequest.DeepCopy()
	phase, msg, err := r.reconcileTargets(reqCtx, cli, resource)
	if err != nil {
		return "", noRequeueAfter, err
	}
	if phase == opsv1alpha1.OpsRunningPhase {
		return r.syncReconfigureForOps(reqCtx, cli, resource, opsDeepCopy, opsv1alpha1.OpsRunningPhase)
	}
	if phase == opsv1alpha1.OpsSucceedPhase {
		return r.syncReconfigureForOps(reqCtx, cli, resource, opsDeepCopy, opsv1alpha1.OpsSucceedPhase)
	}
	return phase, 0, intctrlutil.NewFatalError(fmt.Sprintf("reconfigure failed: %s", msg))
}

func (r *reconfigureAction) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (err error) {
	if len(resource.OpsRequest.Spec.Reconfigures) == 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, `invalid reconfigure request: %s`, resource.OpsRequest.GetName())
	}
	reconfigures := resource.OpsRequest.Spec.Reconfigures
	for _, reconfigure := range reconfigures {
		if err := validateReconfigure(reconfigure); err != nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "invalid reconfigure request for component %s: %v", reconfigure.ComponentName, err)
		}
	}
	targets, err := r.resolveTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return err
	}
	pending := make(map[string]*parametersv1alpha1.ComponentParameter)
	names := slices.Sorted(maps.Keys(targets))
	for _, name := range names {
		record := resource.OpsRequest.Status.LastConfiguration.Components[name].Reconfigure
		if record != nil && (record.SubmittedGeneration != 0 || record.FailureMessage != "") {
			continue
		}
		cp, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
		if apierrors.IsNotFound(err) && record != nil {
			pending[name] = nil
			continue
		}
		if err != nil {
			return err
		}
		if (record == nil || record.BaseGeneration == cp.Generation) && cp.Generation != cp.Status.ObservedGeneration {
			if len(resource.OpsRequest.Status.LastConfiguration.Components) > 0 {
				if _, _, err := r.reconcileTargets(reqCtx, cli, resource); err != nil {
					return err
				}
			}
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting,
				"waiting for parameter validation on component %s before submitting changes", name)
		}
		pending[name] = cp
	}
	for _, name := range names {
		if cp, found := pending[name]; found {
			if err := r.submitTarget(reqCtx.Ctx, cli, resource, name, targets[name], cp); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *reconfigureAction) syncReconfigureForOps(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource, opsDeepCopy *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) (opsv1alpha1.OpsPhase, time.Duration, error) {
	if err := PatchOpsStatusWithOpsDeepCopy(reqCtx.Ctx, cli, resource, opsDeepCopy, phase); err != nil {
		return "", noRequeueAfter, err
	}
	return phase, noRequeueAfter, nil
}

func (r *reconfigureAction) aggregatePhase(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, string, error) {
	for _, reconfigure := range resource.OpsRequest.Spec.Reconfigures {
		compNames, err := r.resolveReconfigureComponents(reqCtx.Ctx, cli, resource.Cluster, reconfigure.ComponentName)
		if err != nil {
			return "", "", err
		}
		for _, compName := range compNames {
			compParam, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, compName)
			if err != nil {
				return "", "", err
			}
			if compParam.Generation != compParam.Status.ObservedGeneration {
				return opsv1alpha1.OpsRunningPhase, "", nil
			}
			switch compParam.Status.Phase {
			case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
				return opsv1alpha1.OpsFailedPhase, compParam.Status.Message, nil
			case parametersv1alpha1.CFinishedPhase:
				continue
			default:
				return opsv1alpha1.OpsRunningPhase, "", nil
			}
		}
	}
	return opsv1alpha1.OpsSucceedPhase, "", nil
}

func validateReconfigure(reconfigure opsv1alpha1.Reconfigure) error {
	if len(reconfigure.Parameters) == 0 && len(reconfigure.Updates) == 0 {
		return fmt.Errorf("no parameter assignments or updates")
	}
	for _, pair := range reconfigure.Parameters {
		if parameterscore.GetValidFieldName(pair.Key) == "" {
			return fmt.Errorf("parameter key must not be empty")
		}
	}
	for _, update := range reconfigure.Updates {
		if parameterscore.GetValidFieldName(update.Key) == "" {
			return fmt.Errorf("parameter update key must not be empty")
		}
		switch update.Type {
		case parametersv1alpha1.ParameterUpdateSet:
			if update.Value == nil {
				return fmt.Errorf("parameter update %q with type %q requires a value", update.Key, update.Type)
			}
		case parametersv1alpha1.ParameterUpdateRemove:
		default:
			return fmt.Errorf("unsupported parameter update type %q for key %q", update.Type, update.Key)
		}
	}
	return nil
}

func reconfigureParameterInputs(reconfigure opsv1alpha1.Reconfigure) (map[string]*string, []string) {
	pairs := make(map[string]opsv1alpha1.ParameterPair, len(reconfigure.Parameters))
	for _, pair := range reconfigure.Parameters {
		pairs[parameterscore.GetValidFieldName(pair.Key)] = pair
	}
	assignments := make(map[string]*string, len(pairs)+len(reconfigure.Updates))
	for _, update := range reconfigure.Updates {
		delete(pairs, parameterscore.GetValidFieldName(update.Key))
		parameterscore.DeleteParameterField(assignments, update.Key)
		if update.Type == parametersv1alpha1.ParameterUpdateRemove {
			update.Value = nil
		}
		assignments[update.Key] = update.Value
	}
	var resetKeys []string
	for _, pair := range pairs {
		if pair.Value == nil {
			resetKeys = append(resetKeys, pair.Key)
			continue
		}
		assignments[pair.Key] = pair.Value
	}
	return assignments, resetKeys
}

func patchReconfigureDesired(ctx context.Context, cli client.Client, compParam *parametersv1alpha1.ComponentParameter, desired *parametersv1alpha1.ParameterInputs) error {
	if reflect.DeepEqual(compParam.Spec.Desired, desired) {
		return nil
	}
	patch := client.MergeFromWithOptions(compParam.DeepCopy(), client.MergeFromWithOptimisticLock{})
	compParam.Spec.Desired = desired
	return cli.Patch(ctx, compParam, patch)
}

func (r *reconfigureAction) resolveReconfigureComponents(ctx context.Context, reader client.Reader, cluster *appsv1.Cluster, compName string) ([]string, error) {
	if compSpec := cluster.Spec.GetComponentByName(compName); compSpec != nil {
		return []string{compSpec.Name}, nil
	}
	shardingComp := cluster.Spec.GetShardingByName(compName)
	if shardingComp == nil {
		return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "component not found: %s", compName)
	}
	comps, err := sharding.ListShardingComponents(ctx, reader, cluster, compName)
	if err != nil {
		return nil, err
	}
	compNames := make([]string, 0, len(comps))
	for _, comp := range comps {
		shortName, err := component.ShortName(cluster.Name, comp.Name)
		if err != nil {
			return nil, err
		}
		compNames = append(compNames, shortName)
	}
	return compNames, nil
}

func (r *reconfigureAction) getRunningComponentParameter(ctx context.Context, cli client.Client, namespace, clusterName, compName string) (*parametersv1alpha1.ComponentParameter, error) {
	compParam := &parametersv1alpha1.ComponentParameter{}
	key := client.ObjectKey{
		Namespace: namespace,
		Name:      parameterscore.GenerateComponentConfigurationName(clusterName, compName),
	}
	if err := cli.Get(ctx, key, compParam); err != nil {
		return nil, err
	}
	return compParam, nil
}

type reconfigureTarget struct {
	assignments map[string]*string
	resetKeys   []string
}

func (r *reconfigureAction) resolveTargets(ctx context.Context, cli client.Reader, resource *OpsResource) (map[string]reconfigureTarget, error) {
	targets := make(map[string]reconfigureTarget)
	for _, reconfigure := range resource.OpsRequest.Spec.Reconfigures {
		names, err := r.resolveReconfigureComponents(ctx, cli, resource.Cluster, reconfigure.ComponentName)
		if err != nil {
			return nil, err
		}
		assignments, resetKeys := reconfigureParameterInputs(reconfigure)
		for _, name := range names {
			targets[name] = reconfigureTarget{assignments: assignments, resetKeys: resetKeys}
		}
	}
	return targets, nil
}

func (r *reconfigureAction) submitTarget(ctx context.Context, cli client.Client, resource *OpsResource, name string, target reconfigureTarget, cp *parametersv1alpha1.ComponentParameter) error {
	ops := resource.OpsRequest
	record := ops.Status.LastConfiguration.Components[name].Reconfigure
	if cp == nil {
		record = record.DeepCopy()
		record.FailureMessage = fmt.Sprintf("component %s parameter configuration disappeared during submission", name)
		return saveReconfigureRecord(ctx, cli, ops, name, record)
	}
	if record != nil && record.BaseGeneration != cp.Generation {
		record = record.DeepCopy()
		keys := target.keys()
		expected := parameters.MergeManagedParameterInputs(record.PreviousDesired, target.assignments, target.resetKeys...)
		if cp.Generation > record.BaseGeneration && len(matchingParameterChanges(cp.Spec.Desired, expected, record.PreviousDesired, keys)) > 0 {
			record.SubmittedGeneration = record.BaseGeneration + 1
		} else {
			record.FailureMessage = fmt.Sprintf("could not confirm parameter submission for component %s after its configuration changed", name)
		}
		return saveReconfigureRecord(ctx, cli, ops, name, record)
	}
	keys := target.keys()
	if validation := cp.Status.DesiredValidation; validation != nil {
		for _, failure := range validation.Errors {
			if keys[failure.Parameter] {
				return saveReconfigureRecord(ctx, cli, ops, name, &opsv1alpha1.LastReconfigureConfiguration{
					FailureMessage: fmt.Sprintf("cannot submit parameters for component %s while %s is invalid: %s",
						name, failure.Parameter, failure.Message),
				})
			}
		}
	}
	if record == nil {
		record = &opsv1alpha1.LastReconfigureConfiguration{
			BaseGeneration:  cp.Generation,
			PreviousDesired: selectParameterOverrides(cp.Spec.Desired, keys),
		}
		if err := saveReconfigureRecord(ctx, cli, ops, name, record); err != nil {
			return err
		}
	}

	desired := parameters.MergeManagedParameterInputs(cp.Spec.Desired, target.assignments, target.resetKeys...)
	if err := patchReconfigureDesired(ctx, cli, cp, desired); err != nil {
		if apierrors.IsConflict(err) {
			if saveErr := saveReconfigureRecord(ctx, cli, ops, name, nil); saveErr != nil {
				return saveErr
			}
		}
		return err
	}
	record = record.DeepCopy()
	record.SubmittedGeneration = cp.Generation
	return saveReconfigureRecord(ctx, cli, ops, name, record)
}

func saveReconfigureRecord(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string, record *opsv1alpha1.LastReconfigureConfiguration) error {
	updated := ops.DeepCopy()
	if updated.Status.LastConfiguration.Components == nil {
		updated.Status.LastConfiguration.Components = make(map[string]opsv1alpha1.LastComponentConfiguration)
	}
	config := updated.Status.LastConfiguration.Components[name]
	config.Reconfigure = record
	updated.Status.LastConfiguration.Components[name] = config
	if err := cli.Status().Patch(ctx, updated, client.MergeFromWithOptions(ops, client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	*ops = *updated
	return nil
}

func (r *reconfigureAction) reconcileTargets(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, string, error) {
	records := resource.OpsRequest.Status.LastConfiguration.Components
	if len(records) == 0 {
		return r.aggregatePhase(reqCtx, cli, resource)
	}

	targets, err := r.resolveTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return "", "", err
	}
	var failures, conflicts []string
	waiting := false
	for _, name := range slices.Sorted(maps.Keys(records)) {
		record := records[name].Reconfigure
		if record == nil {
			continue
		}
		target, found := targets[name]
		if !found {
			conflicts = append(conflicts, fmt.Sprintf("component %s is no longer targeted", name))
			continue
		}
		phase, message, err := r.reconcileTarget(reqCtx.Ctx, cli, resource, name, target, record)
		if err != nil {
			return "", "", err
		}
		switch phase {
		case opsv1alpha1.OpsRunningPhase:
			waiting = true
		case opsv1alpha1.OpsFailedPhase:
			failures = append(failures, fmt.Sprintf("%s: %s", name, message))
		case opsv1alpha1.OpsAbortedPhase:
			conflicts = append(conflicts, message)
		}
	}
	if waiting {
		return opsv1alpha1.OpsRunningPhase, "", nil
	}
	if len(failures) > 0 {
		return opsv1alpha1.OpsFailedPhase, strings.Join(append(failures, conflicts...), "; "), nil
	}
	if len(conflicts) > 0 {
		return opsv1alpha1.OpsAbortedPhase, strings.Join(conflicts, "; "), nil
	}
	return opsv1alpha1.OpsSucceedPhase, "", nil
}

func (r *reconfigureAction) reconcileTarget(ctx context.Context, cli client.Client, resource *OpsResource, name string, target reconfigureTarget, record *opsv1alpha1.LastReconfigureConfiguration) (opsv1alpha1.OpsPhase, string, error) {
	if record.SubmittedGeneration == 0 {
		return opsv1alpha1.OpsAbortedPhase, record.FailureMessage, nil
	}
	cp, err := r.getRunningComponentParameter(ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
	if apierrors.IsNotFound(err) {
		return opsv1alpha1.OpsAbortedPhase, fmt.Sprintf("component %s parameter configuration no longer exists", name), nil
	}
	if err != nil {
		return "", "", err
	}
	keys := target.keys()
	current := selectParameterOverrides(cp.Spec.Desired, keys)
	expected := parameters.MergeManagedParameterInputs(record.PreviousDesired, target.assignments, target.resetKeys...)
	expected = selectParameterOverrides(expected, keys)
	owned := matchingParameterChanges(current, expected, record.PreviousDesired, keys)
	if record.FailureMessage != "" && len(owned) == 0 {
		if len(matchingParameterChanges(current, record.PreviousDesired, expected, keys)) > 0 {
			return opsv1alpha1.OpsFailedPhase, record.FailureMessage, nil
		}
		return opsv1alpha1.OpsAbortedPhase, fmt.Sprintf("parameter values submitted for component %s were overwritten before recovery", name), nil
	}
	if cp.Generation != cp.Status.ObservedGeneration {
		return opsv1alpha1.OpsRunningPhase, "", nil
	}
	if validation := cp.Status.DesiredValidation; validation != nil {
		for _, failure := range validation.Errors {
			if !owned[failure.Parameter] || validation.ObservedGeneration < record.SubmittedGeneration ||
				validation.ObservedGeneration > cp.Status.ObservedGeneration {
				continue
			}
			if record.FailureMessage == "" {
				record = record.DeepCopy()
				record.FailureMessage = failure.Message
				if err := saveReconfigureRecord(ctx, cli, resource.OpsRequest, name, record); err != nil {
					return "", "", err
				}
			}
			previous := selectParameterOverrides(record.PreviousDesired, owned)
			restored := restoreParameterOverrides(cp.Spec.Desired, owned, previous)
			if err := patchReconfigureDesired(ctx, cli, cp, restored); err != nil {
				return "", "", err
			}
			return opsv1alpha1.OpsFailedPhase, record.FailureMessage, nil
		}
	}
	if !reflect.DeepEqual(current, expected) {
		return opsv1alpha1.OpsAbortedPhase, fmt.Sprintf("parameter values submitted for component %s were overwritten", name), nil
	}
	if validation := cp.Status.DesiredValidation; validation != nil {
		for _, failure := range validation.Errors {
			if keys[failure.Parameter] && reflect.DeepEqual(current, record.PreviousDesired) {
				return opsv1alpha1.OpsFailedPhase, failure.Message, nil
			}
		}
		return opsv1alpha1.OpsRunningPhase, "", nil
	}
	if record.FailureMessage != "" {
		return opsv1alpha1.OpsFailedPhase, record.FailureMessage, nil
	}
	switch cp.Status.Phase {
	case parametersv1alpha1.CFinishedPhase:
		return opsv1alpha1.OpsSucceedPhase, "", nil
	case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
		return opsv1alpha1.OpsFailedPhase, cp.Status.Message, nil
	default:
		return opsv1alpha1.OpsRunningPhase, "", nil
	}
}

func (t reconfigureTarget) keys() map[string]bool {
	keys := make(map[string]bool, len(t.assignments)+len(t.resetKeys))
	for key := range t.assignments {
		keys[parameterscore.GetValidFieldName(key)] = true
	}
	for _, key := range t.resetKeys {
		keys[parameterscore.GetValidFieldName(key)] = true
	}
	return keys
}

func matchingParameterChanges(current, submitted, previous *parametersv1alpha1.ParameterInputs, keys map[string]bool) map[string]bool {
	matching := make(map[string]bool)
	for key := range keys {
		parameter := map[string]bool{key: true}
		expected := selectParameterOverrides(submitted, parameter)
		if reflect.DeepEqual(selectParameterOverrides(current, parameter), expected) &&
			!reflect.DeepEqual(selectParameterOverrides(previous, parameter), expected) {
			matching[key] = true
		}
	}
	return matching
}

func selectParameterOverrides(inputs *parametersv1alpha1.ParameterInputs, keys map[string]bool) *parametersv1alpha1.ParameterInputs {
	if inputs == nil {
		return nil
	}
	selected := &parametersv1alpha1.ParameterInputs{}
	for key, value := range inputs.Assignments {
		if keys[parameterscore.GetValidFieldName(key)] {
			if selected.Assignments == nil {
				selected.Assignments = make(map[string]*string)
			}
			selected.Assignments[key] = value
		}
	}
	for _, update := range inputs.Updates {
		if keys[parameterscore.GetValidFieldName(update.Key)] {
			selected.Updates = append(selected.Updates, update)
		}
	}
	if len(selected.Assignments) == 0 && len(selected.Updates) == 0 {
		return nil
	}
	return selected.DeepCopy()
}

func restoreParameterOverrides(current *parametersv1alpha1.ParameterInputs, keys map[string]bool, previous *parametersv1alpha1.ParameterInputs) *parametersv1alpha1.ParameterInputs {
	restored := parameters.MergeManagedParameterInputs(current, nil, slices.Collect(maps.Keys(keys))...)
	if previous != nil {
		if len(previous.Assignments) > 0 && restored.Assignments == nil {
			restored.Assignments = make(map[string]*string)
		}
		maps.Copy(restored.Assignments, previous.Assignments)
		restored.Updates = append(restored.Updates, previous.Updates...)
	}
	if restored == nil || (len(restored.Assignments) == 0 && len(restored.Updates) == 0 &&
		len(restored.Templates) == 0 && len(restored.UnmanagedUpdates) == 0) {
		return nil
	}
	return restored
}
