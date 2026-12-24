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
	"strconv"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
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
	components := make(map[string]opsv1alpha1.LastComponentConfiguration, len(targets))
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		cp, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
		if apierrors.IsNotFound(err) {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "ComponentParameter not found for component %s", name)
		}
		if err != nil {
			return err
		}
		components[name] = opsv1alpha1.LastComponentConfiguration{
			Parameters: targets[name].values(cp.Spec.Desired),
		}
	}
	resource.OpsRequest.Status.LastConfiguration.Components = components
	return nil
}

func (r *reconfigureAction) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) error {
	if len(resource.OpsRequest.Spec.Reconfigures) == 0 || len(resource.OpsRequest.Status.LastConfiguration.Components) == 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, `invalid reconfigure request: %s`, resource.OpsRequest.GetName())
	}
	reconfigures := resource.OpsRequest.Spec.Reconfigures
	for _, reconfigure := range reconfigures {
		if err := validateReconfigure(reconfigure); err != nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "invalid reconfigure request for component %s: %v", reconfigure.ComponentName, err)
		}
	}
	return nil
}

func (r *reconfigureAction) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	ops := resource.OpsRequest
	// The manager dequeues before writing the terminal phase. A retry must
	// finish the same decision even if the deadline or the targets have changed.
	failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
	if failed != nil && hasReloadOutcome(ops) {
		if err := checkReconfigureVersion(reqCtx.Ctx, cli, ops); err != nil {
			return "", 0, err
		}
		return opsv1alpha1.OpsFailedPhase, 0, intctrlutil.NewFatalError(failed.Message)
	}
	phase, msg, err := r.reconcileTargets(reqCtx, cli, resource)
	if err != nil {
		return "", 0, err
	}
	switch phase {
	case opsv1alpha1.OpsFailedPhase:
		failure := intctrlutil.NewFatalError(intctrlutil.TruncateConditionMessage("reconfigure failed: " + msg))
		if hasReloadOutcome(ops) {
			if !beforeReconfigureDeadline(ops) {
				return opsv1alpha1.OpsRunningPhase, 0, nil
			}
			// Save the full summary before failure can cancel queued requests.
			// Leave the terminal phase and event to the manager.
			before := ops.DeepCopy()
			ops.SetStatusCondition(*opsv1alpha1.NewFailedCondition(ops, failure))
			if err := PatchOpsStatusWithOpsDeepCopy(reqCtx.Ctx, cli, resource, before, ops.Status.Phase); err != nil {
				return "", 0, err
			}
		}
		return phase, 0, failure
	case opsv1alpha1.OpsAbortedPhase:
		return phase, 0, errors.New(intctrlutil.TruncateConditionMessage(msg))
	default:
		return phase, 0, nil
	}
}

func (r *reconfigureAction) reconcileTargets(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, string, error) {
	ops := resource.OpsRequest
	tracked := ops.Status.LastConfiguration.Components
	if len(tracked) == 0 {
		return opsv1alpha1.OpsFailedPhase, "missing previous parameter settings", nil
	}

	names := slices.Sorted(maps.Keys(tracked))
	pending := slices.ContainsFunc(names, func(name string) bool {
		return !hasSubmissionResult(ops.Status.Components[name])
	})
	inQueue, err := hasReconfigureQueueEntry(resource)
	if err != nil {
		return "", "", err
	}
	if pending || !inQueue {
		// A stale request must not resume stopped submissions or replace a terminal result.
		if err := checkReconfigureVersion(reqCtx.Ctx, cli, resource.OpsRequest); err != nil {
			return "", "", err
		}
	}

	if pending && !ops.DeletionTimestamp.IsZero() {
		return opsv1alpha1.OpsAbortedPhase, "parameter submission stopped because the request is being deleted", nil
	}
	// A timeout can also be interrupted after dequeue. Let the manager
	// finish it without reading the next request's parameter values.
	if !inQueue && (pending || hasReloadOutcome(ops)) {
		return opsv1alpha1.OpsRunningPhase, "", nil
	}
	targets, _, err := r.resolveTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return "", "", err
	}
	if pending {
		waitForObservation, err := r.submitTargets(reqCtx.Ctx, cli, resource, names, targets)
		if err != nil {
			return "", "", err
		}
		if waitForObservation {
			return opsv1alpha1.OpsRunningPhase, "", nil
		}
	}
	return r.collectResults(reqCtx.Ctx, cli, resource, names, targets, inQueue)
}

func (r *reconfigureAction) collectResults(ctx context.Context, cli client.Client, resource *OpsResource,
	names []string, targets map[string]reconfigureTarget, canRollback bool) (opsv1alpha1.OpsPhase, string, error) {
	var failures, conflicts, blocked []string
	waiting := false
	for _, name := range names {
		state := targetAborted
		message := fmt.Sprintf("component %s is no longer targeted", name)
		result := resource.OpsRequest.Status.Components[name]
		var err error
		if isReloadOutcome(result.Reason) {
			state, message = targetFailed, result.Message
		} else if target, found := targets[name]; found {
			state, message, err = r.reconcileTarget(ctx, cli, resource, name, target, canRollback)
		}
		if state == targetAborted && result.Reason == parameterActionFailed {
			state, message, err = finishReloadFailure(ctx, cli, resource, name, parameterRollbackUnconfirmed, message)
		}
		if err != nil {
			return "", "", err
		}
		switch state {
		case targetWaiting:
			waiting = true
		case targetBlocked:
			blocked = append(blocked, fmt.Sprintf("component %s is blocked by unrelated parameter errors: %s", name, message))
		case targetFailed:
			failures = append(failures, fmt.Sprintf("%s: %s", name, message))
		case targetAborted:
			if result.Reason != parameterConflict && result.Reason != parameterSubmissionUnconfirmed {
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

// submitTargets checks all targets before the first write. While a target is waiting,
// previously confirmed submissions can still be reconciled.
func (r *reconfigureAction) submitTargets(ctx context.Context, cli client.Client, resource *OpsResource,
	names []string, targets map[string]reconfigureTarget) (bool, error) {
	ops := resource.OpsRequest
	pending := make(map[string]*parametersv1alpha1.ComponentParameter)
	waiting := false
	for _, name := range names {
		target, found := targets[name]
		if !found {
			return false, stopSubmissionsAfterTargetRemoval(ctx, cli, resource, name, fmt.Sprintf("component %s is no longer targeted", name))
		}
		cp, err := r.getRunningComponentParameter(ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
		if apierrors.IsNotFound(err) {
			return false, stopSubmissionsAfterTargetRemoval(ctx, cli, resource, name, fmt.Sprintf("component %s parameter configuration no longer exists", name))
		}
		if err != nil {
			return false, err
		}
		if hasSubmissionResult(ops.Status.Components[name]) {
			continue
		}
		previous := ops.Status.LastConfiguration.Components[name].Parameters
		if cp.Generation != cp.Status.ObservedGeneration && reflect.DeepEqual(target.values(cp.Spec.Desired), previous) {
			waiting = true
		}
		pending[name] = cp
	}
	if waiting {
		return false, nil
	}

	for _, name := range names {
		cp := pending[name]
		if cp == nil {
			continue
		}
		if !beforeReconfigureDeadline(ops) {
			return false, nil
		}
		if err := r.submitTarget(ctx, cli, resource, name, targets[name], cp); err != nil {
			return false, err
		}
	}
	return beforeReconfigureDeadline(ops), nil
}

// The manager checks the timeout after ReconcileAction. Stop both submission
// and recovery writes at the deadline while still collecting visible results.
func beforeReconfigureDeadline(ops *opsv1alpha1.OpsRequest) bool {
	seconds := ops.Spec.TimeoutSeconds
	return seconds == nil || *seconds == 0 || time.Now().Before(ops.Status.StartTimestamp.Add(time.Duration(*seconds)*time.Second))
}

func (r *reconfigureAction) submitTarget(ctx context.Context, cli client.Client, resource *OpsResource,
	name string, target reconfigureTarget, cp *parametersv1alpha1.ComponentParameter) error {
	snapshot := resource.OpsRequest.Status.LastConfiguration.Components[name].Parameters
	current := target.values(cp.Spec.Desired)
	if !reflect.DeepEqual(current, snapshot) {
		expected := target.submittedValues()
		if matching, _ := matchingParameterChanges(current, expected, snapshot, target.keys); len(matching) > 0 {
			return saveParameterResult(ctx, cli, resource, name, parameterSubmissionUnconfirmed,
				"Could not confirm whether this request submitted the parameter changes.")
		}
		return saveParameterResult(ctx, cli, resource, name, parameterConflict,
			fmt.Sprintf("could not confirm parameter submission for component %s after its configuration changed", name))
	}
	validation := cp.Status.Validation
	// A reset can clear a rejected override or recover from merged-configuration validation.
	canReset := len(target.assignments) == 0 && (validation == nil || len(parameterValidationMessages(validation, target.keys)) > 0)
	if cp.Status.Phase == parametersv1alpha1.CMergeFailedPhase && !canReset {
		message := fmt.Sprintf("cannot submit parameters for component %s while parameter configuration is in %s", name, cp.Status.Phase)
		if cp.Status.Message != "" {
			message += ": " + cp.Status.Message
		}
		return saveParameterResult(ctx, cli, resource, name, parameterConflict, message)
	}
	desired := target.applyTo(cp.Spec.Desired)
	if err := patchReconfigureDesired(ctx, cli, cp, desired); err != nil {
		return err
	}
	return saveParameterResult(ctx, cli, resource, name, parametersSubmitted, "")
}

// Check the cached request against the API server without changing its status.
func checkReconfigureVersion(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest) error {
	patch := client.MergeFromWithOptions(ops.DeepCopy(), client.MergeFromWithOptimisticLock{})
	return cli.Status().Patch(ctx, ops, patch)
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
	if result.Reason == parameterConflict || result.Reason == parameterSubmissionUnconfirmed {
		return targetAborted, result.Message, nil
	}
	snapshot := ops.Status.LastConfiguration.Components[name].Parameters
	if snapshot == nil || !hasSubmissionResult(result) {
		return targetWaiting, "", nil
	}
	cp, err := r.getRunningComponentParameter(ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
	if apierrors.IsNotFound(err) {
		return targetAborted, fmt.Sprintf("component %s parameter configuration no longer exists", name), nil
	}
	if err != nil {
		return "", "", err
	}
	current := target.values(cp.Spec.Desired)
	expected := target.submittedValues()
	if result.Reason == parameterActionFailed {
		if !canRollback {
			return targetAborted, "rollback not confirmed after leaving the queue", nil
		}
		return reconcileParameterRollback(ctx, cli, resource, name, cp, current, expected, target.keys)
	}
	// A rollback can be visible before Parameters observes it.
	var owned map[string]bool
	needsRecovery := canRollback && (cp.Status.Validation != nil || cp.Status.Phase == parametersv1alpha1.CFailedAndPausePhase)
	if result.Reason == parameterValidationFailed || needsRecovery {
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
	if canRollback && result.Reason == parametersSubmitted && cp.Status.Validation == nil && len(owned) > 0 {
		switch reason, message := reloadFailure(cp); reason {
		case parameterOutcomeUnknown:
			return finishReloadFailure(ctx, cli, resource, name, reason, message)
		case parameterActionFailed:
			// Save the original diagnostic before replacing the failed target.
			before := ops.DeepCopy()
			setParameterResult(&ops.Status, name, reason, message)
			component := ops.Status.Components[name]
			component.ParameterFailureGeneration = cp.Generation
			ops.Status.Components[name] = component
			if err := PatchOpsStatusWithOpsDeepCopy(ctx, cli, resource, before, ops.Status.Phase); err != nil {
				return "", "", err
			}
			return reconcileParameterRollback(ctx, cli, resource, name, cp, current, expected, target.keys)
		}
	}
	state, message := target.parameterResult(&cp.Status, result, !reflect.DeepEqual(current, snapshot))
	return state, message, nil
}

// A pause alone can mean an unsupported policy. Only consume execution
// results for the observed target. Unknown takes precedence across items.
// TODO(#11233): use the exported Parameters result constants once available
// on the Ops base branch.
func reloadFailure(cp *parametersv1alpha1.ComponentParameter) (string, string) {
	if cp.Status.Phase != parametersv1alpha1.CFailedAndPausePhase || cp.Status.ObservedGeneration != cp.Generation {
		return "", ""
	}
	revision := strconv.FormatInt(cp.Generation, 10)
	var failures []string
	for _, item := range cp.Status.ConfigurationItemStatus {
		detail := item.ReconcileDetail
		if item.Phase != parametersv1alpha1.CFailedAndPausePhase || detail == nil ||
			item.UpdateRevision != revision || detail.CurrentRevision != item.UpdateRevision {
			continue
		}
		switch detail.ExecResult {
		case "OutcomeUnknown":
			return parameterOutcomeUnknown, fmt.Sprintf("reload outcome unknown for %s, check manually: %s", item.Name, detail.ErrMessage)
		case "ActionFailed":
			failures = append(failures, fmt.Sprintf("reload failed for %s: %s", item.Name, detail.ErrMessage))
		}
	}
	if len(failures) > 0 {
		return parameterActionFailed, strings.Join(failures, "; ")
	}
	return "", ""
}

func isReloadOutcome(reason string) bool {
	switch reason {
	case parameterOutcomeUnknown, parameterRollbackSucceeded, parameterRollbackFailed, parameterRollbackUnconfirmed:
		return true
	default:
		return false
	}
}

func hasReloadOutcome(ops *opsv1alpha1.OpsRequest) bool {
	for _, result := range ops.Status.Components {
		if isReloadOutcome(result.Reason) {
			return true
		}
	}
	return false
}

func recordReconfigureTimeout(ctx context.Context, cli client.Client, resource *OpsResource, timeout string) (string, error) {
	ops := resource.OpsRequest
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(ops.Status.Components)) {
		result := ops.Status.Components[name]
		switch {
		case result.Reason == parameterActionFailed:
			_, message, err := finishReloadFailure(ctx, cli, resource, name, parameterRollbackUnconfirmed, "rollback not confirmed before timeout")
			if err != nil {
				return "", err
			}
			failures = append(failures, name+": "+message)
		case isReloadOutcome(result.Reason):
			failures = append(failures, name+": "+result.Message)
		}
	}
	if len(failures) == 0 {
		return timeout, nil
	}
	return intctrlutil.TruncateConditionMessage(timeout + ": " + strings.Join(failures, "; ")), nil
}

func finishReloadFailure(ctx context.Context, cli client.Client, resource *OpsResource,
	name, reason, message string) (reconfigureTargetState, string, error) {
	ops := resource.OpsRequest
	// Share 30 KiB of the condition across components, leaving room for names
	// and the condition prefix. Keep at least 2 KiB per component in status
	// even when a large request cannot fit in a single condition.
	budget := max(2*1024, 30*1024/max(1, len(ops.Status.Components)))
	if original := ops.Status.Components[name].Message; original != "" {
		// Reserve space for both diagnostics before joining them. Either can
		// use the other's unused space.
		budget -= len("; ")
		original = shortenReloadDiagnostic(original, max(budget/2, budget-len(message)))
		message = original + "; " + shortenReloadDiagnostic(message, budget-len(original))
	} else {
		message = shortenReloadDiagnostic(message, budget)
	}
	err := saveParameterResult(ctx, cli, resource, name, reason, message)
	return targetFailed, message, err
}

func shortenReloadDiagnostic(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	const marker = "...[truncated]"
	return strings.ToValidUTF8(message[:limit-len(marker)], "") + marker
}

func reconcileParameterRollback(ctx context.Context, cli client.Client, resource *OpsResource, name string,
	cp *parametersv1alpha1.ComponentParameter, current, expected *opsv1alpha1.LastParameters, keys map[string]bool) (reconfigureTargetState, string, error) {
	ops := resource.OpsRequest
	before := ops.Status.LastConfiguration.Components[name].Parameters
	failedGeneration := ops.Status.Components[name].ParameterFailureGeneration
	if !beforeReconfigureDeadline(ops) || cp.Generation < failedGeneration {
		return targetWaiting, "", nil
	}
	// Only the failed generation may be written. After a lost patch response
	// even identical submitted values can belong to a subsequent writer.
	if failedGeneration > 0 && cp.Generation == failedGeneration && reflect.DeepEqual(current, expected) {
		// A status-only update can conflict with the restore without changing
		// generation. Recheck the execution result before retrying the write.
		reason, message := reloadFailure(cp)
		if reason == parameterOutcomeUnknown {
			return finishReloadFailure(ctx, cli, resource, name, reason, message)
		}
		if reason != parameterActionFailed {
			return finishReloadFailure(ctx, cli, resource, name, parameterRollbackUnconfirmed,
				"rollback skipped because the reload result changed")
		}
		// All requested keys still match. Restore them together so interleaved
		// unchanged Remove entries retain their original order.
		return targetWaiting, "", restoreParameterValues(ctx, cli, cp, before, keys)
	}
	if failedGeneration == 0 || !reflect.DeepEqual(current, before) {
		return finishReloadFailure(ctx, cli, resource, name, parameterRollbackUnconfirmed,
			"rollback not confirmed because the parameter inputs changed")
	}
	// Parameters can advance generation again while applying restored inputs.
	if cp.Generation != cp.Status.ObservedGeneration || cp.Generation == failedGeneration {
		return targetWaiting, "", nil
	}
	switch cp.Status.Phase {
	case parametersv1alpha1.CFinishedPhase:
		return finishReloadFailure(ctx, cli, resource, name, parameterRollbackSucceeded, "previous parameter overrides restored")
	case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
		reason, message := reloadFailure(cp)
		if reason == parameterOutcomeUnknown {
			return finishReloadFailure(ctx, cli, resource, name, parameterRollbackUnconfirmed, "rollback unconfirmed: "+message)
		}
		if message == "" {
			// A general CP error can contain internal details or parameter values.
			message = "configuration phase " + string(cp.Status.Phase)
		}
		return finishReloadFailure(ctx, cli, resource, name, parameterRollbackFailed, "rollback failed, check manually: "+message)
	default:
		return targetWaiting, "", nil
	}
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

func stopSubmissionsAfterTargetRemoval(ctx context.Context, cli client.Client, resource *OpsResource, name, message string) error {
	ops := resource.OpsRequest
	before := ops.DeepCopy()
	status := &ops.Status
	if result := status.Components[name]; result.Reason != parameterActionFailed && !isReloadOutcome(result.Reason) {
		setParameterResult(status, name, parameterConflict, message)
	}
	for name := range status.LastConfiguration.Components {
		if !hasSubmissionResult(status.Components[name]) {
			setParameterResult(status, name, parameterSubmissionUnconfirmed,
				"Submission could not be confirmed before a target was removed.")
		}
	}
	return PatchOpsStatusWithOpsDeepCopy(ctx, cli, resource, before, ops.Status.Phase)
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
	parametersSubmitted            = "ParametersSubmitted"
	parameterConflict              = "ParameterConflict"
	parameterValidationFailed      = "ParameterValidationFailed"
	parameterSubmissionUnconfirmed = "ParameterSubmissionUnconfirmed"
	parameterActionFailed          = "ParameterActionFailed"
	parameterOutcomeUnknown        = "ParameterOutcomeUnknown"
	parameterRollbackSucceeded     = "ParameterRollbackSucceeded"
	parameterRollbackFailed        = "ParameterRollbackFailed"
	parameterRollbackUnconfirmed   = "ParameterRollbackUnconfirmed"
)

func hasSubmissionResult(status opsv1alpha1.OpsRequestComponentStatus) bool {
	switch status.Reason {
	case parametersSubmitted, parameterConflict, parameterValidationFailed, parameterSubmissionUnconfirmed, parameterActionFailed:
		return true
	default:
		return isReloadOutcome(status.Reason)
	}
}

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
