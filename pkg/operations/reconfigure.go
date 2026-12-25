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
	ops := resource.OpsRequest
	if len(ops.Status.LastConfiguration.Components) == 0 {
		return opsv1alpha1.OpsFailedPhase, 0, intctrlutil.NewFatalError("reconfigure failed: missing previous parameter settings")
	}
	names, targets, err := r.loadTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return "", 0, err
	}

	// Persist all component results before restoring any rejected changes.
	before := ops.DeepCopy()
	phase, rollbacks := evaluateReconfigureTargets(&ops.Status, names, targets)
	if !reflect.DeepEqual(before.Status.Components, ops.Status.Components) {
		if err := PatchOpsStatusWithOpsDeepCopy(reqCtx.Ctx, cli, resource, before, ops.Status.Phase); err != nil {
			return "", 0, err
		}
	}
	for _, rollback := range rollbacks {
		previous := ops.Status.LastConfiguration.Components[rollback.name].Parameters
		if err := restoreParameterValues(reqCtx.Ctx, cli, targets[rollback.name].parameter, previous, rollback.keys); err != nil {
			return "", 0, err
		}
	}
	if phase == opsv1alpha1.OpsAbortedPhase {
		return phase, 0, errors.New("reconfiguration aborted, see status.components for details")
	}
	return phase, 0, nil
}

type parameterRollback struct {
	name string
	keys map[string]bool
}

func evaluateReconfigureTargets(status *opsv1alpha1.OpsRequestStatus, names []string, targets map[string]reconfigureTarget) (opsv1alpha1.OpsPhase, []parameterRollback) {
	var rollbacks []parameterRollback
	var waiting, failed, aborted bool
	for _, name := range names {
		target, found := targets[name]
		if !found {
			setParameterResult(status, name, reconfigureAborted, componentNoLongerTargeted)
			aborted = true
			continue
		}
		previous := status.Components[name]
		reason, message, keys := target.result(status.LastConfiguration.Components[name].Parameters, previous)
		switch reason {
		case reconfigureSubmitted:
			waiting = true
			// A previous rollback may be waiting for an up-to-date observation after a conflict.
			if previous.Reason == reconfigureRejected {
				continue
			}
		case reconfigureRejected, reconfigureBlocked, opsv1alpha1.ReasonReconfigureFailed:
			failed = true
		case reconfigureAborted:
			aborted = true
		}
		setParameterResult(status, name, reason, message)
		if len(keys) > 0 {
			rollbacks = append(rollbacks, parameterRollback{name: name, keys: keys})
		}
	}
	switch {
	case waiting:
		return opsv1alpha1.OpsRunningPhase, rollbacks
	case failed:
		return opsv1alpha1.OpsFailedPhase, rollbacks
	case aborted:
		return opsv1alpha1.OpsAbortedPhase, rollbacks
	default:
		return opsv1alpha1.OpsSucceedPhase, rollbacks
	}
}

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
	return reason == reconfigureSubmitted || reason == reconfigureBlocked || reason == reconfigureAborted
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
			message := componentNoLongerTargeted
			if found {
				message = parameterConfigurationMissing
			}
			setParameterResult(&ops.Status, name, reconfigureAborted, message)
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
			setParameterResult(&ops.Status, name, reconfigureSubmitted, "")
		default:
			setParameterResult(&ops.Status, name, reconfigureAborted, "Parameter values changed before submission")
		}
	}
	if missing != "" {
		for _, name := range ready {
			setParameterResult(&ops.Status, name, reconfigureAborted,
				fmt.Sprintf("Submission stopped because target %s was removed", missing))
		}
		return nil
	}
	return ready
}

func (t reconfigureTarget) submit(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string) error {
	cp := t.parameter
	if cp.Status.Phase == parametersv1alpha1.CMergeFailedPhase && !t.canReset(cp.Status.Validation) {
		message := "Changes were not submitted because the current configuration has errors"
		if cp.Status.Message != "" {
			message += ": " + cp.Status.Message
		}
		setParameterResult(&ops.Status, name, reconfigureBlocked, message)
		return nil
	}
	if err := patchReconfigureDesired(ctx, cli, cp, t.applyTo(cp.Spec.Desired)); err != nil {
		return err
	}
	setParameterResult(&ops.Status, name, reconfigureSubmitted, "")
	return nil
}

// A reset can clear a rejected override or recover from merged-configuration validation.
func (t reconfigureTarget) canReset(validation *parametersv1alpha1.ParameterValidationStatus) bool {
	return len(t.assignments) == 0 && (validation == nil || len(parameterValidationMessages(validation, t.keys)) > 0)
}

// result reports the component outcome and any submitted changes that still need to be restored.
func (t reconfigureTarget) result(snapshot *opsv1alpha1.LastParameters,
	previous opsv1alpha1.OpsRequestComponentStatus) (reason, message string, rollbackKeys map[string]bool) {
	if previous.Reason == reconfigureBlocked || previous.Reason == reconfigureAborted {
		return previous.Reason, previous.Message, nil
	}
	if snapshot == nil {
		return opsv1alpha1.ReasonReconfigureFailed, "missing previous parameter settings", nil
	}
	cp := t.parameter
	if cp == nil {
		return reconfigureAborted, parameterConfigurationMissing, nil
	}
	current := t.values(cp.Spec.Desired)
	expected := t.submittedValues()
	// A rollback can be visible before Parameters observes it.
	var owned map[string]bool
	if previous.Reason == reconfigureRejected || cp.Status.Validation != nil {
		var restored bool
		owned, restored = matchingParameterChanges(current, expected, snapshot, t.keys)
		if previous.Reason == reconfigureRejected && len(owned) == 0 {
			if restored {
				return reconfigureRejected, previous.Message, nil
			}
			return reconfigureAborted, parameterValuesOverwritten, nil
		}
	}
	if cp.Generation != cp.Status.ObservedGeneration {
		return reconfigureSubmitted, "", nil
	}
	if len(owned) > 0 {
		if failures := t.submittedParameterErrors(cp, owned); len(failures) > 0 {
			if previous.Reason == reconfigureRejected {
				return reconfigureRejected, previous.Message, owned
			}
			return reconfigureRejected, strings.Join(failures, "; "), owned
		}
	}
	if !reflect.DeepEqual(current, expected) {
		return reconfigureAborted, parameterValuesOverwritten, nil
	}
	if previous.Reason == reconfigureRejected {
		return reconfigureRejected, previous.Message, nil
	}
	reason, message = t.parameterResult(&cp.Status, !reflect.DeepEqual(current, snapshot))
	return reason, message, nil
}

func (t reconfigureTarget) parameterResult(status *parametersv1alpha1.ComponentParameterStatus, changed bool) (string, string) {
	if status.Validation != nil {
		return opsv1alpha1.ReasonReconfigureFailed, t.validationFailureMessage(status.Validation, changed)
	}
	switch status.Phase {
	case parametersv1alpha1.CFinishedPhase:
		return reconfigureSucceeded, ""
	case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
		return opsv1alpha1.ReasonReconfigureFailed, reconfigureFailureMessage(status)
	default:
		return reconfigureSubmitted, ""
	}
}

func (t reconfigureTarget) validationFailureMessage(validation *parametersv1alpha1.ParameterValidationStatus, changed bool) string {
	if !changed {
		if failures := parameterValidationMessages(validation, t.keys); len(failures) > 0 {
			return strings.Join(failures, "; ")
		}
	}
	message := strings.Join(parameterValidationMessages(validation, nil), "; ")
	if changed && len(t.assignments) == 0 {
		return message
	}
	return "Submitted changes could not be applied because other parameters are invalid: " + message
}

func reconfigureFailureMessage(status *parametersv1alpha1.ComponentParameterStatus) string {
	if status.Message != "" {
		return status.Message
	}
	if status.Phase == parametersv1alpha1.CMergeFailedPhase {
		return "Failed to merge configuration changes"
	}
	if name, message := parameters.CurrentExecutionError(status); message != "" {
		return name + ": " + message
	}
	return "Failed to apply configuration changes"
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
	reconfigureSubmitted = "ReconfigureSubmitted"
	reconfigureSucceeded = "ReconfigureSucceeded"
	reconfigureBlocked   = "ReconfigureBlocked"
	reconfigureAborted   = "ReconfigureAborted"
	reconfigureRejected  = "ReconfigureRejected"

	componentNoLongerTargeted     = "Component is no longer targeted"
	parameterConfigurationMissing = "Parameter configuration no longer exists"
	parameterValuesOverwritten    = "Submitted parameter values were overwritten"
)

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
