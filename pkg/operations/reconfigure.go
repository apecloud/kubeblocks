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
	"k8s.io/apimachinery/pkg/util/sets"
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

func (r *reconfigureAction) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	ops := resource.OpsRequest
	if len(ops.Status.LastConfiguration.Components) == 0 {
		return opsv1alpha1.OpsFailedPhase, 0, intctrlutil.NewFatalError("reconfigure failed: missing previous parameter settings")
	}
	names, targets, err := r.loadTargets(reqCtx.Ctx, cli, resource)
	if err != nil {
		return "", 0, err
	}

	phase, rollbacks, resultErr := evaluateReconfigureTargets(&ops.Status, names, targets)
	if len(rollbacks) > 0 {
		// A cached failure may have been superseded by an unknown outcome.
		// Check only the request version. Keep this pass's results for OpsManager.
		guard := ops.DeepCopy()
		patch := client.MergeFromWithOptions(ops, client.MergeFromWithOptimisticLock{})
		if err := cli.Status().Patch(reqCtx.Ctx, guard, patch); err != nil {
			return "", 0, err
		}
		ops.ResourceVersion = guard.ResourceVersion
	}
	for _, rollback := range rollbacks {
		previous := ops.Status.LastConfiguration.Components[rollback.name].Parameters
		if err := restoreParameterValues(reqCtx.Ctx, cli, targets[rollback.name].parameter, previous, rollback.keys); err != nil {
			return "", 0, err
		}
	}
	return phase, 0, resultErr
}

type reconfigureResult struct {
	phase           opsv1alpha1.OpsPhase
	reason, message string
	rollbackKeys    map[string]bool

	// A reload summary can stand alone. Related details only accompany a summary.
	summary string
	related string
}

type parameterRollback struct {
	name string
	keys map[string]bool
}

func evaluateReconfigureTargets(status *opsv1alpha1.OpsRequestStatus, names []string,
	targets map[string]reconfigureTarget) (opsv1alpha1.OpsPhase, []parameterRollback, error) {
	var rollbacks []parameterRollback
	var diagnostics reconfigureDiagnostics
	phases := sets.New[opsv1alpha1.OpsPhase]()
	// Leave room for names and the condition prefix. Keep at least 2 KiB
	// per component even when the full summary cannot fit in one condition.
	budget := max(2*1024, 30*1024/max(1, len(names)))
	for _, name := range names {
		snapshot := status.LastConfiguration.Components[name].Parameters
		result := targets[name].result(snapshot, status.Components[name], budget)
		setParameterResult(status, name, result.reason, result.message)
		if len(result.rollbackKeys) > 0 {
			rollbacks = append(rollbacks, parameterRollback{name: name, keys: result.rollbackKeys})
		}
		phases.Insert(result.phase)
		diagnostics.add(name, result.summary, result.related)
	}
	switch {
	case phases.Has(opsv1alpha1.OpsRunningPhase):
		return opsv1alpha1.OpsRunningPhase, rollbacks, nil
	case phases.Has(opsv1alpha1.OpsFailedPhase):
		return opsv1alpha1.OpsFailedPhase, rollbacks, diagnostics.failure()
	case phases.Has(opsv1alpha1.OpsAbortedPhase):
		return opsv1alpha1.OpsAbortedPhase, rollbacks, errors.New("reconfiguration aborted, see status.components for details")
	default:
		return opsv1alpha1.OpsSucceedPhase, rollbacks, nil
	}
}

const (
	reconfigureSubmitted = "ReconfigureSubmitted"
	reconfigureSucceeded = "ReconfigureSucceeded"
	reconfigureBlocked   = "ReconfigureBlocked"
	reconfigureAborted   = "ReconfigureAborted"
	reconfigureRejected  = "ReconfigureRejected"

	parameterReloadFailed         = "ParameterReloadFailed"
	parameterReloadOutcomeUnknown = "ParameterReloadOutcomeUnknown"
	parameterRollbackSucceeded    = "ParameterRollbackSucceeded"
	parameterRollbackFailed       = "ParameterRollbackFailed"
	parameterRollbackUnconfirmed  = "ParameterRollbackUnconfirmed"

	componentNoLongerTargeted     = "Component is no longer targeted"
	parameterConfigurationMissing = "Parameter configuration no longer exists"
	parameterValuesOverwritten    = "Submitted parameter values were overwritten"
)

type reconfigureTarget struct {
	parameter   *parametersv1alpha1.ComponentParameter
	assignments map[string]*string
	resetKeys   []string
	keys        map[string]bool
}

// result evaluates one target, including any recovery still in progress.
func (t reconfigureTarget) result(snapshot *opsv1alpha1.LastParameters,
	previous opsv1alpha1.OpsRequestComponentStatus, budget int) reconfigureResult {
	// A later configuration cannot change a confirmed outcome. An ordinary
	// configuration error may still clear while other targets are pending.
	switch previous.Reason {
	case reconfigureBlocked:
		return rejectedReconfigure(previous.Reason, previous.Message, nil)
	case reconfigureAborted:
		return abortedReconfigure(previous.Message)
	case reconfigureSucceeded:
		return reconfigureResult{phase: opsv1alpha1.OpsSucceedPhase, reason: previous.Reason, message: previous.Message}
	case parameterReloadOutcomeUnknown, parameterRollbackSucceeded, parameterRollbackFailed, parameterRollbackUnconfirmed:
		return failedReload(previous.Reason, previous.Message)
	case parameterReloadFailed:
		return t.rollbackResult(snapshot, previous.Message, budget)
	default:
		return t.submissionResult(snapshot, previous, budget)
	}
}

func (t reconfigureTarget) submissionResult(snapshot *opsv1alpha1.LastParameters,
	previous opsv1alpha1.OpsRequestComponentStatus, budget int) reconfigureResult {
	if len(t.keys) == 0 {
		return abortedReconfigure(componentNoLongerTargeted)
	}
	if snapshot == nil {
		return reconfigureResult{phase: opsv1alpha1.OpsFailedPhase, reason: opsv1alpha1.ReasonReconfigureFailed, message: "missing previous parameter settings"}
	}
	cp := t.parameter
	if cp == nil {
		return abortedReconfigure(parameterConfigurationMissing)
	}
	current := t.values(cp.Spec.Desired)
	expected := t.submittedValues()
	if previous.Reason == reconfigureRejected {
		return t.rejectionResult(current, expected, snapshot, previous.Message)
	}
	if cp.Generation != cp.Status.ObservedGeneration {
		return reconfigureResult{phase: opsv1alpha1.OpsRunningPhase, reason: reconfigureSubmitted}
	}
	if cp.Status.Validation != nil {
		owned, _ := matchingParameterChanges(current, expected, snapshot, t.keys)
		if failures := t.submittedParameterErrors(cp, owned); len(failures) > 0 {
			// OpsManager saves the rejection before the next pass can erase it.
			return reconfigureResult{phase: opsv1alpha1.OpsRunningPhase, reason: reconfigureRejected, message: strings.Join(failures, "; ")}
		}
	}
	if !reflect.DeepEqual(current, expected) {
		return abortedReconfigure(parameterValuesOverwritten)
	}
	failure := currentReloadFailure(cp)
	if failure == nil || sameParameterValues(expected, snapshot) {
		return t.parameterResult(&cp.Status)
	}
	if failure.unknown {
		return failedReload(parameterReloadOutcomeUnknown, shortenReloadDiagnostic(failure.message, budget))
	}
	// Only a subsequent pass with the persisted failure may restore the inputs.
	return reconfigureResult{phase: opsv1alpha1.OpsRunningPhase, reason: parameterReloadFailed, message: failure.message}
}

func (t reconfigureTarget) rejectionResult(current, expected, snapshot *opsv1alpha1.LastParameters, message string) reconfigureResult {
	// A rollback can be visible before Parameters observes it.
	owned, restored := matchingParameterChanges(current, expected, snapshot, t.keys)
	if len(owned) == 0 {
		if restored {
			return rejectedReconfigure(reconfigureRejected, message, nil)
		}
		return abortedReconfigure(parameterValuesOverwritten)
	}
	cp := t.parameter
	if cp.Generation != cp.Status.ObservedGeneration {
		return reconfigureResult{phase: opsv1alpha1.OpsRunningPhase, reason: reconfigureRejected, message: message}
	}
	if len(t.submittedParameterErrors(cp, owned)) > 0 {
		return rejectedReconfigure(reconfigureRejected, message, owned)
	}
	if !reflect.DeepEqual(current, expected) {
		return abortedReconfigure(parameterValuesOverwritten)
	}
	return rejectedReconfigure(reconfigureRejected, message, nil)
}

func (t reconfigureTarget) parameterResult(status *parametersv1alpha1.ComponentParameterStatus) reconfigureResult {
	switch status.Phase {
	case parametersv1alpha1.CFinishedPhase:
		return reconfigureResult{phase: opsv1alpha1.OpsSucceedPhase, reason: reconfigureSucceeded}
	case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
		message := reconfigureFailureMessage(status)
		if status.Validation != nil && len(t.assignments) > 0 && len(parameterValidationMessages(status.Validation, t.keys)) == 0 {
			message = "Submitted changes could not be applied because other parameters are invalid: " + message
		}
		return reconfigureResult{phase: opsv1alpha1.OpsFailedPhase, reason: opsv1alpha1.ReasonReconfigureFailed, message: message}
	default:
		return reconfigureResult{phase: opsv1alpha1.OpsRunningPhase, reason: reconfigureSubmitted}
	}
}

func reconfigureFailureMessage(status *parametersv1alpha1.ComponentParameterStatus) string {
	if status.Message != "" {
		return status.Message
	}
	if status.Phase == parametersv1alpha1.CMergeFailedPhase {
		return "Failed to merge configuration changes"
	}
	return "Failed to apply configuration changes"
}

func (t reconfigureTarget) rollbackResult(before *opsv1alpha1.LastParameters, original string, budget int) reconfigureResult {
	finish := func(reason, message string) reconfigureResult {
		return failedReload(reason, reloadDiagnostic(original, message, budget))
	}
	cp := t.parameter
	if cp == nil {
		return finish(parameterRollbackUnconfirmed, "rollback not confirmed because the configuration was removed")
	}
	if before == nil {
		return finish(parameterRollbackUnconfirmed, "rollback skipped because previous parameter settings are missing")
	}

	current := t.values(cp.Spec.Desired)
	ready := cp.Generation == cp.Status.ObservedGeneration && parameters.IsParameterFinished(cp.Status.Phase)
	pending := reconfigureResult{phase: opsv1alpha1.OpsRunningPhase, reason: parameterReloadFailed, message: original}
	switch {
	case reflect.DeepEqual(current, before):
		if !ready {
			return pending
		}
		return finish(restoredParameterResult(cp))
	case reflect.DeepEqual(current, t.submittedValues()):
		// A conflicting write can change the result without changing our keys.
		if !ready {
			return pending
		}
		failure := currentReloadFailure(cp)
		if failure == nil {
			return finish(parameterRollbackUnconfirmed, "rollback skipped because the reload result changed")
		}
		if failure.unknown {
			return finish(parameterReloadOutcomeUnknown, failure.message)
		}
		pending.rollbackKeys = t.keys
		return pending
	default:
		// Never restore only part of a rejected reload.
		return finish(parameterRollbackUnconfirmed, "rollback not confirmed because the parameter inputs changed")
	}
}

func restoredParameterResult(cp *parametersv1alpha1.ComponentParameter) (reason, message string) {
	if cp.Status.Phase == parametersv1alpha1.CFinishedPhase {
		return parameterRollbackSucceeded, "previous parameter overrides restored"
	}
	// A general CP error can contain internal details or parameter values.
	message = "configuration phase " + string(cp.Status.Phase)
	if failure := currentReloadFailure(cp); failure != nil {
		if failure.unknown {
			return parameterRollbackUnconfirmed, "rollback unconfirmed: " + failure.message
		}
		message = failure.message
	}
	return parameterRollbackFailed, "rollback failed, check manually: " + message
}

type reloadFailure struct {
	unknown bool
	message string
}

// A pause alone can mean an unsupported policy. Only consume execution
// results for the observed target. Unknown takes precedence across items.
// TODO(#11233): use the exported Parameters result constants once available
// on the Ops base branch.
func currentReloadFailure(cp *parametersv1alpha1.ComponentParameter) *reloadFailure {
	if cp.Status.Phase != parametersv1alpha1.CFailedAndPausePhase || cp.Status.Validation != nil {
		return nil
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
			return &reloadFailure{
				unknown: true,
				message: fmt.Sprintf("reload outcome unknown for %s, check manually: %s", item.Name, detail.ErrMessage),
			}
		case "ActionFailed":
			failures = append(failures, fmt.Sprintf("reload failed for %s: %s", item.Name, detail.ErrMessage))
		}
	}
	if len(failures) > 0 {
		return &reloadFailure{message: strings.Join(failures, "; ")}
	}
	return nil
}

func abortedReconfigure(message string) reconfigureResult {
	return reconfigureResult{phase: opsv1alpha1.OpsAbortedPhase, reason: reconfigureAborted, message: message, related: message}
}

func rejectedReconfigure(reason, message string, keys map[string]bool) reconfigureResult {
	// Raw configuration errors and rejected values stay in component status.
	return reconfigureResult{
		phase: opsv1alpha1.OpsFailedPhase, reason: reason, message: message, rollbackKeys: keys,
		related: "parameter changes not applied, see status.components for details",
	}
}

// The original request failed even when the previous settings were restored.
func failedReload(reason, message string) reconfigureResult {
	return reconfigureResult{
		phase: opsv1alpha1.OpsFailedPhase, reason: reason, message: message,
		summary: message,
	}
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

type reconfigureDiagnostics struct {
	hasSummary bool
	messages   []string
}

func (d *reconfigureDiagnostics) add(name, summary, related string) {
	if summary != "" {
		d.hasSummary = true
		d.messages = append(d.messages, name+": "+summary)
	} else if related != "" {
		d.messages = append(d.messages, name+": "+related)
	}
}

func (d *reconfigureDiagnostics) failure() error {
	if !d.hasSummary {
		return nil // Use the standard Ops failure condition.
	}
	message := intctrlutil.TruncateConditionMessage("reconfigure failed: " + strings.Join(d.messages, "; "))
	return intctrlutil.NewFatalError(message)
}

func reloadDiagnostic(original, message string, budget int) string {
	// Reserve space for both diagnostics. Either can use the other's unused space.
	budget -= len("; ")
	original = shortenReloadDiagnostic(original, max(budget/2, budget-len(message)))
	return original + "; " + shortenReloadDiagnostic(message, budget-len(original))
}

func shortenReloadDiagnostic(message string, limit int) string {
	if len(message) <= limit {
		return message
	}
	const marker = "...[truncated]"
	return strings.ToValidUTF8(message[:limit-len(marker)], "") + marker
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
		if keys[failure.Parameter] {
			messages = append(messages, failure.Message)
		}
	}
	return messages
}

func (t reconfigureTarget) applyTo(desired *parametersv1alpha1.ParameterInputs) *parametersv1alpha1.ParameterInputs {
	return parameters.MergeManagedParameterInputs(desired, t.assignments, t.resetKeys...)
}

// Updates for different keys may be interleaved. Only their order within a key matters.
func sameParameterValues(a, b *opsv1alpha1.LastParameters) bool {
	return reflect.DeepEqual(parameters.GroupManagedParameterInputs(parameterInputs(a)),
		parameters.GroupManagedParameterInputs(parameterInputs(b)))
}

// matchingParameterChanges returns changes still present and whether any have been restored.
func matchingParameterChanges(current, submitted, previous *opsv1alpha1.LastParameters, keys map[string]bool) (map[string]bool, bool) {
	actual := parameters.GroupManagedParameterInputs(parameterInputs(current))
	expected := parameters.GroupManagedParameterInputs(parameterInputs(submitted))
	before := parameters.GroupManagedParameterInputs(parameterInputs(previous))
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

func parameterInputs(values *opsv1alpha1.LastParameters) *parametersv1alpha1.ParameterInputs {
	return &parametersv1alpha1.ParameterInputs{Assignments: values.Assignments, Updates: values.Updates}
}

func lastParameters(inputs *parametersv1alpha1.ParameterInputs) *opsv1alpha1.LastParameters {
	if inputs == nil {
		return &opsv1alpha1.LastParameters{}
	}
	return &opsv1alpha1.LastParameters{Assignments: inputs.Assignments, Updates: inputs.Updates}
}

func (t reconfigureTarget) submittedValues() *opsv1alpha1.LastParameters {
	return lastParameters(t.applyTo(nil))
}

func (t reconfigureTarget) values(inputs *parametersv1alpha1.ParameterInputs) *opsv1alpha1.LastParameters {
	return lastParameters(parameters.SelectManagedParameterInputs(inputs, t.keys))
}

func restoreParameterValues(ctx context.Context, cli client.Client, cp *parametersv1alpha1.ComponentParameter,
	previous *opsv1alpha1.LastParameters, keys map[string]bool) error {
	restored := parameters.ReplaceManagedParameterInputs(cp.Spec.Desired, parameterInputs(previous), keys)
	return patchReconfigureDesired(ctx, cli, cp, restored)
}
