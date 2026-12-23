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
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"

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
	switch phase {
	case opsv1alpha1.OpsRunningPhase, opsv1alpha1.OpsSucceedPhase:
		return r.syncReconfigureForOps(reqCtx, cli, resource, opsDeepCopy, phase)
	case opsv1alpha1.OpsFailedPhase:
		// A late execution result must not cancel the requests behind us.
		if _, err := opsTimeRemaining(resource.OpsRequest); err != nil && hasReloadOutcome(resource.OpsRequest) {
			return opsv1alpha1.OpsAbortedPhase, 0, err
		}
		msg = "reconfigure failed: " + msg
	}
	return phase, 0, intctrlutil.NewFatalError(reconfigureStatusMessage(reqCtx.Ctx, msg))
}

func (r *reconfigureAction) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) error {
	if len(resource.OpsRequest.Spec.Reconfigures) == 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, `invalid reconfigure request: %s`, resource.OpsRequest.GetName())
	}
	reconfigures := resource.OpsRequest.Spec.Reconfigures
	for _, reconfigure := range reconfigures {
		if err := validateReconfigure(reconfigure); err != nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "invalid reconfigure request for component %s: %v", reconfigure.ComponentName, err)
		}
	}

	err := r.submitTargets(reqCtx.Ctx, cli, resource)
	if err == nil || len(resource.OpsRequest.Status.LastConfiguration.Components) == 0 {
		return err
	}
	// Recover confirmed submissions even when another target is waiting or the deadline has expired.
	if errors.Is(err, errOpsTimedOut) || intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting) {
		if _, _, reconcileErr := r.reconcileTargets(reqCtx, cli, resource); reconcileErr != nil {
			return reconcileErr
		}
	}
	return err
}

func (r *reconfigureAction) submitTargets(ctx context.Context, cli client.Client, resource *OpsResource) error {
	ops := resource.OpsRequest
	if _, err := opsTimeRemaining(ops); err != nil {
		// A cached Creating request may predate a confirmed submission or the move to Running.
		if patchErr := checkReconfigureVersion(ctx, cli, ops); patchErr != nil {
			return patchErr
		}
		return err
	}
	targets, missing, err := r.resolveTargets(ctx, cli, resource)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(trackedReconfigureTargets(ops.Status))) {
		if _, found := targets[name]; !found && !slices.Contains(missing, name) {
			missing = append(missing, name)
		}
	}
	if len(missing) > 0 {
		return stopSubmissionsAfterTargetRemoval(ctx, cli, resource, missing)
	}

	pending, err := r.prepareSubmissions(ctx, cli, resource, targets)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(pending)) {
		if err := r.submitTarget(ctx, cli, ops, name, targets[name], pending[name]); err != nil {
			return err
		}
	}
	return nil
}

func (r *reconfigureAction) prepareSubmissions(ctx context.Context, cli client.Client, resource *OpsResource,
	targets map[string]reconfigureTarget) (map[string]*parametersv1alpha1.ComponentParameter, error) {
	status := &resource.OpsRequest.Status
	pending := make(map[string]*parametersv1alpha1.ComponentParameter)
	for _, name := range slices.Sorted(maps.Keys(targets)) {
		if hasSubmissionResult(status.Components[name]) {
			continue
		}
		previous := status.LastConfiguration.Components[name].Parameters
		cp, err := r.getRunningComponentParameter(ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
		if apierrors.IsNotFound(err) && previous != nil {
			pending[name] = nil
			continue
		}
		if err != nil {
			return nil, err
		}
		if cp.Generation != cp.Status.ObservedGeneration && targets[name].matchesPrevious(cp.Spec.Desired, previous) {
			return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting,
				"waiting for parameter validation on component %s before submitting changes", name)
		}
		pending[name] = cp
	}
	return pending, nil
}

func (r *reconfigureAction) reconcileTargets(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, string, error) {
	ops := resource.OpsRequest
	tracked := trackedReconfigureTargets(ops.Status)
	if len(tracked) == 0 {
		return r.aggregatePhase(reqCtx, cli, resource)
	}

	canRollback, err := hasReconfigureQueueEntry(resource)
	if err != nil {
		return "", "", err
	}
	if !canRollback {
		// A cached Running request may already have a terminal status.
		if err := checkReconfigureVersion(reqCtx.Ctx, cli, ops); err != nil {
			return "", "", err
		}
	}

	// After dequeue, only the persisted reload outcomes still belong to
	// this request. Other components may already be applying a successor.
	replay := !canRollback && hasReloadOutcome(ops)
	var targets map[string]reconfigureTarget
	var missing []string
	if !replay {
		targets, missing, err = r.resolveTargets(reqCtx.Ctx, cli, resource)
		if err != nil {
			return "", "", err
		}
	}
	var failures, conflicts, blocked []string
	for _, name := range missing {
		if _, found := tracked[name]; !found {
			conflicts = append(conflicts, fmt.Sprintf("component %s is no longer targeted", name))
		}
	}
	waiting := false
	for _, name := range slices.Sorted(maps.Keys(tracked)) {
		state := targetAborted
		message := fmt.Sprintf("component %s is no longer targeted", name)
		result := ops.Status.Components[name]
		if isReloadOutcome(result.Reason) {
			state, message = targetFailed, result.Message
		} else if replay {
			continue
		} else if target, found := targets[name]; found {
			state, message, err = r.reconcileTarget(reqCtx.Ctx, cli, resource, name, target, canRollback)
		}
		if state == targetAborted && result.Reason == parameterActionFailed {
			state, message, err = finishReloadFailure(reqCtx.Ctx, cli, ops, name, parameterRollbackUnconfirmed, message)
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
				if err := saveParameterResult(reqCtx.Ctx, cli, ops, name, parameterConflict, message); err != nil {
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

func (r *reconfigureAction) submitTarget(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest,
	name string, target reconfigureTarget, cp *parametersv1alpha1.ComponentParameter) error {
	snapshot := ops.Status.LastConfiguration.Components[name].Parameters
	if cp == nil {
		return saveParameterResult(ctx, cli, ops, name, parameterConflict,
			fmt.Sprintf("component %s parameter configuration disappeared during submission", name))
	}
	keys := target.keys()
	current := selectParameterOverrides(cp.Spec.Desired, keys)
	if snapshot != nil && !reflect.DeepEqual(current, snapshot) {
		expected := selectParameterOverrides(target.applyTo(nil), keys)
		if matching, _ := matchingParameterChanges(current, expected, snapshot, keys); len(matching) > 0 {
			return saveParameterResult(ctx, cli, ops, name, parameterSubmissionUnconfirmed,
				"Could not confirm whether this request submitted the parameter changes.")
		}
		return saveParameterResult(ctx, cli, ops, name, parameterConflict,
			fmt.Sprintf("could not confirm parameter submission for component %s after its configuration changed", name))
	}
	validation := cp.Status.Validation
	// A reset can clear a rejected override or recover from merged-configuration validation.
	canReset := len(target.assignments) == 0 && (validation == nil || len(parameterValidationMessages(validation, keys)) > 0)
	if cp.Status.Phase == parametersv1alpha1.CMergeFailedPhase && !canReset {
		message := fmt.Sprintf("cannot submit parameters for component %s while parameter configuration is in %s", name, cp.Status.Phase)
		if cp.Status.Message != "" {
			message += ": " + cp.Status.Message
		}
		return saveParameterResult(ctx, cli, ops, name, parameterConflict, message)
	}
	// Check the request's resource version before resuming a prepared submission.
	if err := saveLastParameters(ctx, cli, ops, name, current); err != nil {
		return err
	}

	// Preparing the targets and saving their previous values may span the deadline.
	if _, err := opsTimeRemaining(ops); err != nil {
		return err
	}
	desired := target.applyTo(cp.Spec.Desired)
	if err := patchReconfigureDesired(ctx, cli, cp, desired); err != nil {
		return err
	}
	return saveParameterResult(ctx, cli, ops, name, parametersSubmitted, "")
}

// Check the cached request against the API server without changing its status.
func checkReconfigureVersion(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest) error {
	patch := client.MergeFromWithOptions(ops, client.MergeFromWithOptimisticLock{})
	return cli.Status().Patch(ctx, ops.DeepCopy(), patch)
}

// A terminal status or finalizer write can retry after the next request has started.
func hasReconfigureQueueEntry(resource *OpsResource) (bool, error) {
	queue, err := opsutil.GetOpsRequestSliceFromCluster(resource.Cluster)
	if err != nil {
		return false, err
	}
	index, _ := GetOpsRecorderFromSlice(queue, resource.OpsRequest.Name)
	return index >= 0, nil
}

// RecoverReconfigureSubmissions waits for confirmed changes and any recovery
// when deletion interrupts submission.
func RecoverReconfigureSubmissions(ctx context.Context, cli client.Client, resource *OpsResource) (bool, error) {
	ops := resource.OpsRequest
	canRollback, err := hasReconfigureQueueEntry(resource)
	if err != nil || !canRollback || len(ops.Status.Components) == 0 {
		return false, err
	}

	r := &reconfigureAction{}
	targets, _, err := r.resolveTargets(ctx, cli, resource)
	if err != nil {
		return false, err
	}
	waiting := false
	for name, result := range ops.Status.Components {
		if result.Reason != parametersSubmitted && result.Reason != parameterValidationFailed && result.Reason != parameterActionFailed {
			continue
		}
		target, found := targets[name]
		if !found || ops.Status.LastConfiguration.Components[name].Parameters == nil {
			continue
		}
		state, _, err := r.reconcileTarget(ctx, cli, resource, name, target, canRollback)
		if err != nil {
			return false, err
		}
		waiting = waiting || state == targetWaiting
	}
	_, err = opsTimeRemaining(ops)
	return waiting && err == nil, nil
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
	keys := target.keys()
	current := selectParameterOverrides(cp.Spec.Desired, keys)
	expected := selectParameterOverrides(target.applyTo(nil), keys)
	if result.Reason == parameterActionFailed {
		if !canRollback {
			return targetAborted, "rollback not confirmed after leaving the queue", nil
		}
		return reconcileParameterRollback(ctx, cli, ops, name, cp, current, expected, keys)
	}
	owned, restored := matchingParameterChanges(current, expected, snapshot, keys)
	if result.Reason == parameterValidationFailed && len(owned) == 0 {
		if restored {
			return targetFailed, result.Message, nil
		}
		return targetAborted, fmt.Sprintf("parameter values submitted for component %s were overwritten before recovery", name), nil
	}
	if ops.Status.Phase == opsv1alpha1.OpsCreatingPhase && !ops.DeletionTimestamp.IsZero() && len(owned) == 0 {
		return targetAborted, "", nil
	}
	if cp.Generation != cp.Status.ObservedGeneration {
		return targetWaiting, "", nil
	}
	if failures := target.submittedParameterErrors(cp, owned); canRollback && len(failures) > 0 {
		return rollbackRejectedParameters(ctx, cli, ops, name, cp, owned, failures)
	}
	if !reflect.DeepEqual(current, expected) {
		return targetAborted, fmt.Sprintf("parameter values submitted for component %s were overwritten", name), nil
	}
	if canRollback && result.Reason == parametersSubmitted && cp.Status.Validation == nil && len(owned) > 0 {
		switch reason, message := reloadFailure(cp); reason {
		case parameterOutcomeUnknown:
			return finishReloadFailure(ctx, cli, ops, name, reason, message)
		case parameterActionFailed:
			// Save the original diagnostic before replacing the failed target.
			err := patchReconfigureStatus(ctx, cli, ops, func(status *opsv1alpha1.OpsRequestStatus) {
				setParameterResult(ctx, status, name, reason, message)
				component := status.Components[name]
				component.ParameterFailureGeneration = cp.Generation
				status.Components[name] = component
			})
			if err != nil {
				return "", "", err
			}
			return reconcileParameterRollback(ctx, cli, ops, name, cp, current, expected, keys)
		}
	}
	state, message := target.parameterResult(&cp.Status, result, keys, !reflect.DeepEqual(current, snapshot))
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

func recordReconfigureTimeout(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, timeout string) (string, error) {
	var failures []string
	for _, name := range slices.Sorted(maps.Keys(ops.Status.Components)) {
		result := ops.Status.Components[name]
		switch {
		case result.Reason == parameterActionFailed:
			_, message, err := finishReloadFailure(ctx, cli, ops, name, parameterRollbackUnconfirmed, "rollback not confirmed before timeout")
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
	return reconfigureStatusMessage(ctx, timeout+": "+strings.Join(failures, "; ")), nil
}

func finishReloadFailure(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest,
	name, reason, message string) (reconfigureTargetState, string, error) {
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
	err := saveParameterResult(ctx, cli, ops, name, reason, message)
	return targetFailed, message, err
}

func shortenReloadDiagnostic(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	const marker = "...[truncated]"
	return strings.ToValidUTF8(message[:limit-len(marker)], "") + marker
}

func reconcileParameterRollback(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string,
	cp *parametersv1alpha1.ComponentParameter, current, expected *opsv1alpha1.LastParameters, keys map[string]bool) (reconfigureTargetState, string, error) {
	before := ops.Status.LastConfiguration.Components[name].Parameters
	failedGeneration := ops.Status.Components[name].ParameterFailureGeneration
	if _, err := opsTimeRemaining(ops); err != nil || cp.Generation < failedGeneration {
		return targetWaiting, "", nil
	}
	// Only the failed generation may be written. After a lost patch response
	// even identical submitted values can belong to a subsequent writer.
	if failedGeneration > 0 && cp.Generation == failedGeneration && reflect.DeepEqual(current, expected) {
		// A status-only update can conflict with the restore without changing
		// generation. Recheck the execution result before retrying the write.
		reason, message := reloadFailure(cp)
		if reason == parameterOutcomeUnknown {
			return finishReloadFailure(ctx, cli, ops, name, reason, message)
		}
		if reason != parameterActionFailed {
			return finishReloadFailure(ctx, cli, ops, name, parameterRollbackUnconfirmed,
				"rollback skipped because the reload result changed")
		}
		// All requested keys still match. Restore them together so interleaved
		// unchanged Remove entries retain their original order.
		return targetWaiting, "", restoreParameterValues(ctx, cli, cp, before, keys)
	}
	if failedGeneration == 0 || !reflect.DeepEqual(current, before) {
		return finishReloadFailure(ctx, cli, ops, name, parameterRollbackUnconfirmed,
			"rollback not confirmed because the parameter inputs changed")
	}
	// Parameters can advance generation again while applying restored inputs.
	if cp.Generation != cp.Status.ObservedGeneration || cp.Generation == failedGeneration {
		return targetWaiting, "", nil
	}
	switch cp.Status.Phase {
	case parametersv1alpha1.CFinishedPhase:
		return finishReloadFailure(ctx, cli, ops, name, parameterRollbackSucceeded, "previous parameter overrides restored")
	case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
		reason, message := reloadFailure(cp)
		if reason == parameterOutcomeUnknown {
			return finishReloadFailure(ctx, cli, ops, name, parameterRollbackUnconfirmed, "rollback unconfirmed: "+message)
		}
		if message == "" {
			// A general CP error can contain internal details or parameter values.
			message = "configuration phase " + string(cp.Status.Phase)
		}
		return finishReloadFailure(ctx, cli, ops, name, parameterRollbackFailed, "rollback failed, check manually: "+message)
	default:
		return targetWaiting, "", nil
	}
}

func rollbackRejectedParameters(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string,
	cp *parametersv1alpha1.ComponentParameter, owned map[string]bool, failures []string) (reconfigureTargetState, string, error) {
	result := ops.Status.Components[name]
	message := result.Message
	if result.Reason != parameterValidationFailed {
		message = strings.Join(failures, "; ")
		if err := saveParameterResult(ctx, cli, ops, name, parameterValidationFailed, message); err != nil {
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
	result opsv1alpha1.OpsRequestComponentStatus, keys map[string]bool, changed bool) (reconfigureTargetState, string) {
	if validation := status.Validation; validation != nil {
		if !changed {
			if failures := parameterValidationMessages(validation, keys); len(failures) > 0 {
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

// Publish the target outcomes and leave Creating in the same write.
func stopSubmissionsAfterTargetRemoval(ctx context.Context, cli client.Client, resource *OpsResource, missing []string) error {
	ops := resource.OpsRequest
	if len(ops.Status.LastConfiguration.Components) == 0 && len(ops.Status.Components) == 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "component not found: %s", missing[0])
	}
	return patchReconfigureStatus(ctx, cli, ops, func(status *opsv1alpha1.OpsRequestStatus) {
		for _, name := range missing {
			result := status.Components[name]
			if result.Reason != parameterConflict && result.Reason != parameterActionFailed && !isReloadOutcome(result.Reason) {
				setParameterResult(ctx, status, name,
					parameterConflict, fmt.Sprintf("component %s is no longer targeted", name))
			}
		}
		for name, previous := range status.LastConfiguration.Components {
			if previous.Parameters != nil && !hasSubmissionResult(status.Components[name]) {
				setParameterResult(ctx, status, name, parameterSubmissionUnconfirmed,
					"Submission could not be confirmed before a target was removed.")
			}
		}
		status.Phase = opsv1alpha1.OpsRunningPhase
		status.ClusterGeneration = resource.Cluster.Generation
	})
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
		if compNames == nil {
			return "", "", intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "component not found: %s", reconfigure.ComponentName)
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
}

func (r *reconfigureAction) resolveTargets(ctx context.Context, cli client.Reader, resource *OpsResource) (map[string]reconfigureTarget, []string, error) {
	targets := make(map[string]reconfigureTarget)
	var missing []string
	for _, reconfigure := range resource.OpsRequest.Spec.Reconfigures {
		names, err := r.resolveReconfigureComponents(ctx, cli, resource.Cluster, reconfigure.ComponentName)
		if err != nil {
			return nil, nil, err
		}
		if names == nil {
			missing = append(missing, reconfigure.ComponentName)
			continue
		}
		assignments, resetKeys := reconfigureParameterInputs(reconfigure)
		for _, name := range names {
			targets[name] = reconfigureTarget{assignments: assignments, resetKeys: resetKeys}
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

func (t reconfigureTarget) matchesPrevious(desired *parametersv1alpha1.ParameterInputs, previous *opsv1alpha1.LastParameters) bool {
	return previous == nil || reflect.DeepEqual(selectParameterOverrides(desired, t.keys()), previous)
}

func saveLastParameters(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string, previous *opsv1alpha1.LastParameters) error {
	return patchReconfigureStatus(ctx, cli, ops, func(status *opsv1alpha1.OpsRequestStatus) {
		if status.LastConfiguration.Components == nil {
			status.LastConfiguration.Components = make(map[string]opsv1alpha1.LastComponentConfiguration)
		}
		config := status.LastConfiguration.Components[name]
		config.Parameters = previous
		status.LastConfiguration.Components[name] = config
	})
}

func saveParameterResult(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, name string, reason, message string) error {
	return patchReconfigureStatus(ctx, cli, ops, func(status *opsv1alpha1.OpsRequestStatus) {
		setParameterResult(ctx, status, name, reason, message)
	})
}

func setParameterResult(ctx context.Context, status *opsv1alpha1.OpsRequestStatus, name string, reason, message string) {
	if status.Components == nil {
		status.Components = make(map[string]opsv1alpha1.OpsRequestComponentStatus)
	}
	component := status.Components[name]
	component.Reason = reason
	component.Message = reconfigureStatusMessage(ctx, message)
	status.Components[name] = component
}

func reconfigureStatusMessage(ctx context.Context, message string) string {
	summary := intctrlutil.TruncateConditionMessage(message)
	if summary != message {
		log.FromContext(ctx).Info("Full parameter update error", "message", message)
	}
	return summary
}

func patchReconfigureStatus(ctx context.Context, cli client.Client, ops *opsv1alpha1.OpsRequest, update func(*opsv1alpha1.OpsRequestStatus)) error {
	updated := ops.DeepCopy()
	update(&updated.Status)
	if err := cli.Status().Patch(ctx, updated, client.MergeFromWithOptions(ops, client.MergeFromWithOptimisticLock{})); err != nil {
		return err
	}
	*ops = *updated
	return nil
}

func trackedReconfigureTargets(status opsv1alpha1.OpsRequestStatus) map[string]struct{} {
	tracked := make(map[string]struct{})
	for name, component := range status.Components {
		if hasSubmissionResult(component) {
			tracked[name] = struct{}{}
		}
	}
	for name, component := range status.LastConfiguration.Components {
		if component.Parameters != nil {
			tracked[name] = struct{}{}
		}
	}
	return tracked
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

func selectParameterOverrides(inputs *parametersv1alpha1.ParameterInputs, keys map[string]bool) *opsv1alpha1.LastParameters {
	selected := &opsv1alpha1.LastParameters{}
	if inputs == nil {
		return selected
	}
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

	saved := selectParameterOverrides(&parametersv1alpha1.ParameterInputs{
		Assignments: previous.Assignments,
		Updates:     previous.Updates,
	}, keys)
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
