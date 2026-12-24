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
	"errors"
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
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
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

// ActionStartedCondition the started condition when handle the reconfiguring request.
func (r *reconfigureAction) ActionStartedCondition(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (*metav1.Condition, error) {
	return opsv1alpha1.NewReconfigureCondition(opsRes.OpsRequest), nil
}

// SaveLastConfiguration records the previous values of the requested parameters for each component and shard.
func (r *reconfigureAction) SaveLastConfiguration(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) error {
	targets, missing, err := r.resolveTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return err
	}
	if len(missing) > 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "component not found: %s", missing[0])
	}
	names := slices.Sorted(maps.Keys(targets))
	if err := loadParameters(reqCtx.Ctx, cli, resource.Cluster, names, targets); err != nil {
		return err
	}
	components := make(map[string]opsv1alpha1.LastComponentConfiguration, len(targets))
	for _, name := range names {
		cp := targets[name].parameter
		if cp == nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "ComponentParameter not found for component %s", name)
		}
		components[name] = opsv1alpha1.LastComponentConfiguration{
			Parameters: targets[name].values(cp.Spec.Desired),
		}
	}
	resource.OpsRequest.Status.LastConfiguration.Components = components
	return nil
}

func (r *reconfigureAction) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) error {
	ops := resource.OpsRequest
	if len(ops.Spec.Reconfigures) == 0 || len(ops.Status.LastConfiguration.Components) == 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, `invalid reconfigure request: %s`, ops.Name)
	}
	for _, reconfigure := range ops.Spec.Reconfigures {
		if err := validateReconfigure(reconfigure); err != nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "invalid reconfigure request for component %s: %v", reconfigure.ComponentName, err)
		}
	}
	names, targets, err := r.loadTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return err
	}
	if err := checkSubmissionPreconditions(ops, names, targets); err != nil {
		return err
	}
	// A parameter event can requeue this batch before the OpsRequest cache observes Running.
	// Check the request version before a stale Creating retry can submit rejected changes.
	if err := PatchOpsStatus(reqCtx.Ctx, cli, resource, ops.Status.Phase); err != nil {
		return err
	}
	ready := prepareSubmissions(ops, names, targets)
	for _, name := range ready {
		if err := targets[name].submit(reqCtx.Ctx, cli, ops, name); err != nil {
			return err
		}
	}
	return nil
}

func (r *reconfigureAction) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	phase, msg, err := r.reconcileTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return "", 0, err
	}
	switch phase {
	case opsv1alpha1.OpsFailedPhase:
		return phase, 0, intctrlutil.NewFatalError(intctrlutil.TruncateConditionMessage("reconfigure failed: " + msg))
	case opsv1alpha1.OpsAbortedPhase:
		return phase, 0, errors.New(intctrlutil.TruncateConditionMessage(msg))
	default:
		return phase, 0, nil
	}
}

func (r *reconfigureAction) reconcileTargets(ctx context.Context, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, string, error) {
	ops := resource.OpsRequest
	tracked := ops.Status.LastConfiguration.Components
	if len(tracked) == 0 {
		return opsv1alpha1.OpsFailedPhase, "missing previous parameter settings", nil
	}

	canRollback, err := hasReconfigureQueueEntry(resource)
	if err != nil {
		return "", "", err
	}
	if !canRollback {
		// A stale Running event must not replace an already persisted terminal result.
		if err := PatchOpsStatus(ctx, cli, resource, ops.Status.Phase); err != nil {
			return "", "", err
		}
	}
	names, targets, err := r.loadTargets(ctx, cli, resource)
	if err != nil {
		return "", "", err
	}
	var failures, conflicts, blocked []string
	waiting := false
	for _, name := range names {
		state := targetAborted
		message := fmt.Sprintf("component %s is no longer targeted", name)
		if target, found := targets[name]; found {
			var err error
			state, message, err = r.reconcileTarget(ctx, cli, resource, name, target, canRollback)
			if err != nil {
				return "", "", err
			}
		}
		switch state {
		case targetWaiting:
			waiting = true
		case targetBlocked:
			blocked = append(blocked, fmt.Sprintf("component %s is blocked by unrelated parameter errors: %s", name, message))
		case targetFailed:
			failures = append(failures, fmt.Sprintf("%s: %s", name, message))
		case targetAborted:
			result := resource.OpsRequest.Status.Components[name]
			if result.Reason != parameterConflict {
				if err := saveParameterResult(ctx, cli, resource, name, parameterConflict, message); err != nil {
					return "", "", err
				}
			}
			conflicts = append(conflicts, message)
		}
	}
	if waiting {
		return opsv1alpha1.OpsRunningPhase, "", nil
	}
	if len(failures) > 0 {
		return opsv1alpha1.OpsFailedPhase, strings.Join(append(failures, conflicts...), "; "), nil
	}
	if len(conflicts) > 0 || len(blocked) > 0 {
		return opsv1alpha1.OpsAbortedPhase, strings.Join(append(conflicts, blocked...), "; "), nil
	}
	return opsv1alpha1.OpsSucceedPhase, "", nil
}

type reconfigureTargetState string

const (
	targetWaiting   reconfigureTargetState = "Waiting"
	targetBlocked   reconfigureTargetState = "Blocked"
	targetFailed    reconfigureTargetState = "Failed"
	targetAborted   reconfigureTargetState = "Aborted"
	targetSucceeded reconfigureTargetState = "Succeeded"
)

// loadParameters reads each target once for submission and result processing.
func loadParameters(ctx context.Context, cli client.Reader, cluster *appsv1.Cluster,
	names []string, targets map[string]reconfigureTarget) error {
	for _, name := range names {
		target, found := targets[name]
		if !found {
			continue
		}
		key := client.ObjectKey{Namespace: cluster.Namespace, Name: parameterscore.GenerateComponentConfigurationName(cluster.Name, name)}
		target.parameter = &parametersv1alpha1.ComponentParameter{}
		if err := cli.Get(ctx, key, target.parameter); apierrors.IsNotFound(err) {
			target.parameter = nil
		} else if err != nil {
			return err
		}
		targets[name] = target
	}
	return nil
}

func (r *reconfigureAction) loadTargets(ctx context.Context, cli client.Reader, resource *OpsResource) ([]string, map[string]reconfigureTarget, error) {
	names := slices.Sorted(maps.Keys(resource.OpsRequest.Status.LastConfiguration.Components))
	targets, _, err := r.resolveTargets(ctx, cli, resource)
	if err != nil {
		return nil, nil, err
	}
	return names, targets, loadParameters(ctx, cli, resource.Cluster, names, targets)
}

// checkSubmissionPreconditions waits only for targets that still need a write.
// The controller discards in-memory results when Action returns NeedWaiting.
func checkSubmissionPreconditions(ops *opsv1alpha1.OpsRequest, names []string, targets map[string]reconfigureTarget) error {
	waiting := false
	for _, name := range names {
		target := targets[name]
		cp := target.parameter
		if cp == nil {
			// A missing target stops the batch even if another target is still waiting.
			return nil
		}
		if waiting || cp.Generation == cp.Status.ObservedGeneration || submissionRecorded(ops, name) {
			continue
		}
		previous := ops.Status.LastConfiguration.Components[name].Parameters
		waiting = reflect.DeepEqual(target.values(cp.Spec.Desired), previous)
	}
	if waiting {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for ComponentParameter to observe the current settings")
	}
	return nil
}

func submissionRecorded(ops *opsv1alpha1.OpsRequest, name string) bool {
	reason := ops.Status.Components[name].Reason
	return reason == parametersSubmitted || reason == parameterConflict
}

// prepareSubmissions recovers completed writes and identifies the targets still needing a write.
func prepareSubmissions(ops *opsv1alpha1.OpsRequest, names []string, targets map[string]reconfigureTarget) []string {
	var ready []string
	var missing string
	for _, name := range names {
		target, found := targets[name]
		cp := target.parameter
		if cp == nil {
			missing = name
			message := fmt.Sprintf("component %s is no longer targeted", name)
			if found {
				message = fmt.Sprintf("component %s parameter configuration no longer exists", name)
			}
			setParameterResult(&ops.Status, name, parameterConflict, message)
			continue
		}
		if submissionRecorded(ops, name) {
			continue
		}
		current := target.values(cp.Spec.Desired)
		previous := ops.Status.LastConfiguration.Components[name].Parameters
		switch {
		case reflect.DeepEqual(current, previous):
			ready = append(ready, name)
		case reflect.DeepEqual(current, target.submittedValues()):
			// The parameter patch may have succeeded before the status write failed.
			setParameterResult(&ops.Status, name, parametersSubmitted, "")
		default:
			setParameterResult(&ops.Status, name, parameterConflict,
				fmt.Sprintf("parameters for component %s changed before submission", name))
		}
	}
	if missing != "" {
		for _, name := range ready {
			setParameterResult(&ops.Status, name, parameterConflict,
				fmt.Sprintf("parameter submission for component %s stopped because target %s was removed", name, missing))
		}
		return nil
	}
	return ready
}

func (t reconfigureTarget) submit(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string) error {
	cp := t.parameter
	if cp.Status.Phase == parametersv1alpha1.CMergeFailedPhase && !t.canReset(cp.Status.Validation) {
		message := fmt.Sprintf("cannot submit parameters for component %s while parameter configuration is in %s", name, cp.Status.Phase)
		if cp.Status.Message != "" {
			message += ": " + cp.Status.Message
		}
		setParameterResult(&ops.Status, name, parameterConflict, message)
		return nil
	}
	if err := patchReconfigureDesired(ctx, cli, cp, t.applyTo(cp.Spec.Desired)); err != nil {
		return err
	}
	setParameterResult(&ops.Status, name, parametersSubmitted, "")
	return nil
}

// A reset can clear a rejected override or recover from merged-configuration validation.
func (t reconfigureTarget) canReset(validation *parametersv1alpha1.ParameterValidationStatus) bool {
	return len(t.assignments) == 0 && (validation == nil || len(parameterValidationMessages(validation, t.keys)) > 0)
}

// A terminal status write can retry after the next request has started.
func hasReconfigureQueueEntry(resource *OpsResource) (bool, error) {
	queue, err := opsutil.GetOpsRequestSliceFromCluster(resource.Cluster)
	if err != nil {
		return false, err
	}
	index, _ := GetOpsRecorderFromSlice(queue, resource.OpsRequest.Name)
	return index >= 0, nil
}

func (r *reconfigureAction) reconcileTarget(ctx context.Context, cli client.Client, resource *OpsResource,
	name string, target reconfigureTarget, canRollback bool) (reconfigureTargetState, string, error) {
	ops := resource.OpsRequest
	result := ops.Status.Components[name]
	if result.Reason == parameterConflict {
		return targetAborted, result.Message, nil
	}
	snapshot := ops.Status.LastConfiguration.Components[name].Parameters
	if snapshot == nil {
		return targetFailed, "missing previous parameter settings", nil
	}
	cp := target.parameter
	if cp == nil {
		return targetAborted, fmt.Sprintf("component %s parameter configuration no longer exists", name), nil
	}
	current := target.values(cp.Spec.Desired)
	expected := target.submittedValues()
	// A rollback can be visible before Parameters observes it.
	var owned map[string]bool
	if result.Reason == parameterValidationFailed || (canRollback && cp.Status.Validation != nil) {
		var restored bool
		owned, restored = matchingParameterChanges(current, expected, snapshot, target.keys)
		if result.Reason == parameterValidationFailed && len(owned) == 0 {
			if restored {
				return targetFailed, result.Message, nil
			}
			return targetAborted, fmt.Sprintf("parameter values submitted for component %s were overwritten before recovery", name), nil
		}
	}
	if cp.Generation != cp.Status.ObservedGeneration {
		return targetWaiting, "", nil
	}
	if canRollback && len(owned) > 0 {
		if failures := target.submittedParameterErrors(cp, owned); len(failures) > 0 {
			return rollbackRejectedParameters(ctx, cli, resource, name, cp, owned, failures)
		}
	}
	if !reflect.DeepEqual(current, expected) {
		return targetAborted, fmt.Sprintf("parameter values submitted for component %s were overwritten", name), nil
	}
	state, message := target.parameterResult(&cp.Status, result, !reflect.DeepEqual(current, snapshot))
	return state, message, nil
}

func rollbackRejectedParameters(ctx context.Context, cli client.Client, resource *OpsResource, name string,
	cp *parametersv1alpha1.ComponentParameter, owned map[string]bool, failures []string) (reconfigureTargetState, string, error) {
	ops := resource.OpsRequest
	result := ops.Status.Components[name]
	message := result.Message
	if result.Reason != parameterValidationFailed {
		message = strings.Join(failures, "; ")
		if err := saveParameterResult(ctx, cli, resource, name, parameterValidationFailed, message); err != nil {
			return "", "", err
		}
	}
	before := ops.Status.LastConfiguration.Components[name].Parameters
	if err := restoreParameterValues(ctx, cli, cp, before, owned); err != nil {
		return "", "", err
	}
	return targetFailed, message, nil
}

func (t reconfigureTarget) parameterResult(status *parametersv1alpha1.ComponentParameterStatus,
	result opsv1alpha1.OpsRequestComponentStatus, changed bool) (reconfigureTargetState, string) {
	if validation := status.Validation; validation != nil {
		if !changed {
			if failures := parameterValidationMessages(validation, t.keys); len(failures) > 0 {
				return targetFailed, strings.Join(failures, "; ")
			}
		}
		message := strings.Join(parameterValidationMessages(validation, nil), "; ")
		if len(t.assignments) == 0 && changed {
			return targetFailed, message
		}
		return targetBlocked, message
	}
	if result.Reason == parameterValidationFailed {
		return targetFailed, result.Message
	}
	switch status.Phase {
	case parametersv1alpha1.CFinishedPhase:
		return targetSucceeded, ""
	case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
		return targetFailed, status.Message
	default:
		return targetWaiting, ""
	}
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

func reconfigureParameterInputs(reconfigure opsv1alpha1.Reconfigure) reconfigureTarget {
	keys := make(map[string]bool, len(reconfigure.Parameters)+len(reconfigure.Updates))
	pairs := make(map[string]opsv1alpha1.ParameterPair, len(reconfigure.Parameters))
	for _, pair := range reconfigure.Parameters {
		field := parameterscore.GetValidFieldName(pair.Key)
		keys[field] = true
		pairs[field] = pair
	}
	assignments := make(map[string]*string, len(pairs)+len(reconfigure.Updates))
	for _, update := range reconfigure.Updates {
		field := parameterscore.GetValidFieldName(update.Key)
		keys[field] = true
		delete(pairs, field)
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
	return reconfigureTarget{assignments: assignments, resetKeys: resetKeys, keys: keys}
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
		return nil, nil
	}
	comps, err := sharding.ListShardingComponents(ctx, reader, cluster, compName)
	if err != nil {
		return nil, err
	}
	compNames := make([]string, 0, len(comps))
	for _, comp := range comps {
		if !comp.DeletionTimestamp.IsZero() {
			continue
		}
		shortName, err := component.ShortName(cluster.Name, comp.Name)
		if err != nil {
			return nil, err
		}
		compNames = append(compNames, shortName)
	}
	return compNames, nil
}

type reconfigureTarget struct {
	parameter   *parametersv1alpha1.ComponentParameter
	assignments map[string]*string
	resetKeys   []string
	keys        map[string]bool
}

func (r *reconfigureAction) resolveTargets(ctx context.Context, cli client.Reader, resource *OpsResource) (map[string]reconfigureTarget, []string, error) {
	targets := make(map[string]reconfigureTarget)
	var missing []string
	for _, reconfigure := range resource.OpsRequest.Spec.Reconfigures {
		names, err := r.resolveReconfigureComponents(ctx, cli, resource.Cluster, reconfigure.ComponentName)
		if err != nil {
			return nil, nil, err
		}
		if len(names) == 0 {
			missing = append(missing, reconfigure.ComponentName)
			continue
		}
		target := reconfigureParameterInputs(reconfigure)
		for _, name := range names {
			targets[name] = target
		}
	}
	return targets, missing, nil
}

const (
	parametersSubmitted       = "ParametersSubmitted"
	parameterConflict         = "ParameterConflict"
	parameterValidationFailed = "ParameterValidationFailed"
)

func saveParameterResult(ctx context.Context, cli client.Client, resource *OpsResource, name, reason, message string) error {
	ops := resource.OpsRequest
	before := ops.DeepCopy()
	setParameterResult(&ops.Status, name, reason, message)
	return PatchOpsStatusWithOpsDeepCopy(ctx, cli, resource, before, ops.Status.Phase)
}

func setParameterResult(status *opsv1alpha1.OpsRequestStatus, name, reason, message string) {
	if status.Components == nil {
		status.Components = make(map[string]opsv1alpha1.OpsRequestComponentStatus)
	}
	component := status.Components[name]
	component.Reason = reason
	component.Message = intctrlutil.TruncateConditionMessage(message)
	status.Components[name] = component
}

func (t reconfigureTarget) submittedParameterErrors(cp *parametersv1alpha1.ComponentParameter, keys map[string]bool) []string {
	if len(t.assignments) == 0 {
		return nil
	}
	validation := cp.Status.Validation
	if validation == nil || validation.ObservedGeneration != cp.Status.ObservedGeneration {
		return nil
	}
	return parameterValidationMessages(validation, keys)
}

func parameterValidationMessages(validation *parametersv1alpha1.ParameterValidationStatus, keys map[string]bool) []string {
	if validation == nil {
		return nil
	}
	var messages []string
	for _, failure := range validation.Errors {
		if keys == nil || keys[failure.Parameter] {
			messages = append(messages, failure.Message)
		}
	}
	return messages
}

func (t reconfigureTarget) applyTo(desired *parametersv1alpha1.ParameterInputs) *parametersv1alpha1.ParameterInputs {
	return parameters.MergeManagedParameterInputs(desired, t.assignments, t.resetKeys...)
}

// matchingParameterChanges returns changes still present and whether any have been restored.
func matchingParameterChanges(current, submitted, previous *opsv1alpha1.LastParameters, keys map[string]bool) (map[string]bool, bool) {
	actual := parametersByKey(current)
	expected := parametersByKey(submitted)
	before := parametersByKey(previous)
	matching := make(map[string]bool)
	restored := false
	for key := range keys {
		if reflect.DeepEqual(expected[key], before[key]) {
			continue
		}
		if reflect.DeepEqual(actual[key], expected[key]) {
			matching[key] = true
		} else if reflect.DeepEqual(actual[key], before[key]) {
			restored = true
		}
	}
	return matching, restored
}

func parametersByKey(inputs *opsv1alpha1.LastParameters) map[string]opsv1alpha1.LastParameters {
	grouped := make(map[string]opsv1alpha1.LastParameters)
	for key, value := range inputs.Assignments {
		field := parameterscore.GetValidFieldName(key)
		entry := grouped[field]
		if entry.Assignments == nil {
			entry.Assignments = make(map[string]*string)
		}
		entry.Assignments[key] = value
		grouped[field] = entry
	}
	for _, update := range inputs.Updates {
		field := parameterscore.GetValidFieldName(update.Key)
		entry := grouped[field]
		entry.Updates = append(entry.Updates, update)
		grouped[field] = entry
	}
	return grouped
}

func (t reconfigureTarget) submittedValues() *opsv1alpha1.LastParameters {
	inputs := t.applyTo(nil)
	if inputs == nil {
		return &opsv1alpha1.LastParameters{}
	}
	return &opsv1alpha1.LastParameters{Assignments: inputs.Assignments, Updates: inputs.Updates}
}

func (t reconfigureTarget) values(inputs *parametersv1alpha1.ParameterInputs) *opsv1alpha1.LastParameters {
	if inputs == nil {
		return &opsv1alpha1.LastParameters{}
	}
	return selectParameters(inputs.Assignments, inputs.Updates, t.keys)
}

// Keep the original spelling of assignments and the order of updates.
func selectParameters(assignments map[string]*string, updates []parametersv1alpha1.ParameterUpdate, keys map[string]bool) *opsv1alpha1.LastParameters {
	selected := &opsv1alpha1.LastParameters{}
	for key, value := range assignments {
		if !keys[parameterscore.GetValidFieldName(key)] {
			continue
		}
		if selected.Assignments == nil {
			selected.Assignments = make(map[string]*string)
		}
		selected.Assignments[key] = value
	}
	for _, update := range updates {
		if keys[parameterscore.GetValidFieldName(update.Key)] {
			selected.Updates = append(selected.Updates, update)
		}
	}
	return selected
}

func restoreParameterValues(ctx context.Context, cli client.Client, cp *parametersv1alpha1.ComponentParameter,
	previous *opsv1alpha1.LastParameters, keys map[string]bool) error {
	restored := cp.Spec.Desired.DeepCopy()
	if restored == nil {
		restored = &parametersv1alpha1.ParameterInputs{}
	}
	// The rollback keys are already normalized. Only normalize the stored names.
	maps.DeleteFunc(restored.Assignments, func(key string, _ *string) bool {
		return keys[parameterscore.GetValidFieldName(key)]
	})
	restored.Updates = slices.DeleteFunc(restored.Updates, func(update parametersv1alpha1.ParameterUpdate) bool {
		return keys[parameterscore.GetValidFieldName(update.Key)]
	})

	saved := selectParameters(previous.Assignments, previous.Updates, keys)
	if len(saved.Assignments) > 0 && restored.Assignments == nil {
		restored.Assignments = make(map[string]*string)
	}
	maps.Copy(restored.Assignments, saved.Assignments)
	restored.Updates = append(restored.Updates, saved.Updates...)
	if len(restored.Assignments) == 0 && len(restored.Updates) == 0 &&
		len(restored.Templates) == 0 && len(restored.UnmanagedUpdates) == 0 {
		restored = nil
	}
	return patchReconfigureDesired(ctx, cli, cp, restored)
}
