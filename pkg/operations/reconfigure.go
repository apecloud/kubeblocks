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
	"encoding/json"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"
	"time"

	apiequality "k8s.io/apimachinery/pkg/api/equality"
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

var noRequeueAfter time.Duration = 0

// ActionStartedCondition the started condition when handle the reconfiguring request.
func (r *reconfigureAction) ActionStartedCondition(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (*metav1.Condition, error) {
	return opsv1alpha1.NewReconfigureCondition(opsRes.OpsRequest), nil
}

const (
	reconfigureBaselineExtraKey = "reconfigure.kubeblocks.io/desired-baseline"
	reconfigureRollbackExtraKey = "reconfigure.kubeblocks.io/rollback-intent"
)

type componentFieldBaseline struct {
	Generation         int64                                `json:"generation"`
	DesiredWasNil      bool                                 `json:"desiredWasNil"`
	Mutated            bool                                 `json:"mutated"`
	TouchedKeys        []string                             `json:"touchedKeys,omitempty"`
	PriorAssignments   map[string]*string                   `json:"priorAssignments,omitempty"`
	PriorUpdates       []parametersv1alpha1.ParameterUpdate `json:"priorUpdates,omitempty"`
	PriorUpdateIndexes []int                                `json:"priorUpdateIndexes,omitempty"`
	AppliedAssignments map[string]*string                   `json:"appliedAssignments,omitempty"`
	AppliedUpdates     []parametersv1alpha1.ParameterUpdate `json:"appliedUpdates,omitempty"`
}

type reconfigureRollbackIntent struct {
	Message    string   `json:"message"`
	Components []string `json:"components,omitempty"`
}

func getOpsExtra(ops *opsv1alpha1.OpsRequest, key string) (string, bool) {
	for _, entry := range ops.Status.Extras {
		if value, ok := entry[key]; ok {
			return value, true
		}
	}
	return "", false
}

func setOpsExtra(ops *opsv1alpha1.OpsRequest, key, value string) {
	for _, entry := range ops.Status.Extras {
		if _, ok := entry[key]; ok {
			entry[key] = value
			return
		}
	}
	ops.Status.Extras = append(ops.Status.Extras, map[string]string{key: value})
}

// Group repeated requests for a component in submission order so the snapshot
// and the single spec patch describe the same final value.
func (r *reconfigureAction) componentChanges(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (map[string][]opsv1alpha1.Reconfigure, error) {
	changes := map[string][]opsv1alpha1.Reconfigure{}
	for _, rc := range resource.OpsRequest.Spec.Reconfigures {
		names, err := r.resolveReconfigureComponents(reqCtx.Ctx, cli, resource.Cluster, rc.ComponentName)
		if err != nil {
			return nil, err
		}
		for _, name := range names {
			changes[name] = append(changes[name], rc)
		}
	}
	return changes, nil
}

func mergeComponentChanges(initial *parametersv1alpha1.ParameterInputs, changes []opsv1alpha1.Reconfigure) (*parametersv1alpha1.ParameterInputs, sets.Set[string]) {
	desired := initial
	touched := sets.New[string]()
	for _, rc := range changes {
		assignments, resets := reconfigureParameterInputs(rc)
		for k := range assignments {
			touched.Insert(parameterscore.GetValidFieldName(k))
		}
		for _, k := range resets {
			touched.Insert(parameterscore.GetValidFieldName(k))
		}
		desired = parameters.MergeManagedParameterInputs(desired, assignments, resets...)
	}
	return desired, touched
}

func extractTouchedParameterInputs(inputs *parametersv1alpha1.ParameterInputs, keys sets.Set[string]) (map[string]*string, []parametersv1alpha1.ParameterUpdate, []int) {
	if inputs == nil {
		return nil, nil, nil
	}
	var assignments map[string]*string
	for k, v := range inputs.Assignments {
		if keys.Has(parameterscore.GetValidFieldName(k)) {
			if assignments == nil {
				assignments = map[string]*string{}
			}
			if v != nil {
				value := *v
				v = &value
			}
			assignments[k] = v
		}
	}
	var updates []parametersv1alpha1.ParameterUpdate
	var indexes []int
	for i, u := range inputs.Updates {
		if keys.Has(parameterscore.GetValidFieldName(u.Key)) {
			updates = append(updates, *u.DeepCopy())
			indexes = append(indexes, i)
		}
	}
	return assignments, updates, indexes
}

func (r *reconfigureAction) SaveLastConfiguration(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) error {
	ops := resource.OpsRequest
	if _, ok := getOpsExtra(ops, reconfigureBaselineExtraKey); ok || len(ops.Spec.Reconfigures) == 0 {
		return nil
	}
	// Action reports validation failures before writing any component.
	for _, rc := range ops.Spec.Reconfigures {
		if validateReconfigure(rc) != nil {
			return nil
		}
	}
	changes, err := r.componentChanges(reqCtx, cli, resource)
	if err != nil {
		return err
	}
	baselines := make(map[string]componentFieldBaseline, len(changes))
	for name, group := range changes {
		cp, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
		if err != nil {
			return err
		}
		prior := cp.Spec.Desired
		applied, touched := mergeComponentChanges(prior, group)
		base := componentFieldBaseline{
			Generation:    cp.Generation,
			DesiredWasNil: prior == nil,
			Mutated:       !apiequality.Semantic.DeepEqual(prior, applied),
			TouchedKeys:   sets.List(touched),
		}
		base.PriorAssignments, base.PriorUpdates, base.PriorUpdateIndexes = extractTouchedParameterInputs(prior, touched)
		base.AppliedAssignments, base.AppliedUpdates, _ = extractTouchedParameterInputs(applied, touched)
		baselines[name] = base
	}
	raw, err := json.Marshal(baselines)
	if err != nil {
		return err
	}
	setOpsExtra(ops, reconfigureBaselineExtraKey, string(raw))
	return nil
}

type managedParameterField struct {
	assignments map[string]*string
	updates     []parametersv1alpha1.ParameterUpdate
}

func managedFieldsByKey(inputs *parametersv1alpha1.ParameterInputs) map[string]managedParameterField {
	if inputs == nil {
		return nil
	}
	fields := make(map[string]managedParameterField)
	for k, v := range inputs.Assignments {
		key := parameterscore.GetValidFieldName(k)
		f := fields[key]
		if f.assignments == nil {
			f.assignments = map[string]*string{}
		}
		f.assignments[k] = v
		fields[key] = f
	}
	for _, u := range inputs.Updates {
		key := parameterscore.GetValidFieldName(u.Key)
		f := fields[key]
		f.updates = append(f.updates, u)
		fields[key] = f
	}
	return fields
}

// Restore each canonical field only while its assignment variants and ordered
// updates still match what this request wrote.
func restoreBaselineFields(current *parametersv1alpha1.ParameterInputs, base componentFieldBaseline) *parametersv1alpha1.ParameterInputs {
	if !base.Mutated {
		return current
	}
	live := managedFieldsByKey(current)
	applied := managedFieldsByKey(&parametersv1alpha1.ParameterInputs{Assignments: base.AppliedAssignments, Updates: base.AppliedUpdates})
	restore := sets.New[string]()
	for _, k := range base.TouchedKeys {
		if reflect.DeepEqual(live[k], applied[k]) {
			restore.Insert(k)
		}
	}
	if len(restore) == 0 {
		return current
	}
	out := current.DeepCopy()
	if out == nil {
		out = &parametersv1alpha1.ParameterInputs{}
	}
	for k := range out.Assignments {
		if restore.Has(parameterscore.GetValidFieldName(k)) {
			delete(out.Assignments, k)
		}
	}
	for k, v := range base.PriorAssignments {
		if restore.Has(parameterscore.GetValidFieldName(k)) {
			if out.Assignments == nil {
				out.Assignments = map[string]*string{}
			}
			out.Assignments[k] = v
		}
	}
	remaining := slices.DeleteFunc(out.Updates, func(u parametersv1alpha1.ParameterUpdate) bool {
		return restore.Has(parameterscore.GetValidFieldName(u.Key))
	})
	// Interleave restored entries at their original positions, retaining the
	// relative order of all updates that belong to other writers.
	var updates []parametersv1alpha1.ParameterUpdate
	for i, u := range base.PriorUpdates {
		if !restore.Has(parameterscore.GetValidFieldName(u.Key)) {
			continue
		}
		if i < len(base.PriorUpdateIndexes) {
			n := min(max(0, base.PriorUpdateIndexes[i]-len(updates)), len(remaining))
			updates = append(updates, remaining[:n]...)
			remaining = remaining[n:]
		}
		updates = append(updates, u)
	}
	updates = append(updates, remaining...)
	out.Updates = updates
	if len(out.Assignments) == 0 {
		out.Assignments = nil
	}
	if base.DesiredWasNil && len(out.Assignments) == 0 && len(out.Updates) == 0 && len(out.UnmanagedUpdates) == 0 && len(out.Templates) == 0 {
		return nil
	}
	return out
}

func (r *reconfigureAction) rollbackComponentsDesired(reqCtx intctrlutil.RequestCtx, cli client.Client, cluster *appsv1.Cluster, baselines map[string]componentFieldBaseline, names []string) error {
	for _, name := range names {
		base, ok := baselines[name]
		if !ok {
			continue
		}
		cp, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, cluster.Namespace, cluster.Name, name)
		if apierrors.IsNotFound(err) {
			continue
		}
		if err != nil {
			return err
		}
		restored := restoreBaselineFields(cp.Spec.Desired, base)
		if err := client.IgnoreNotFound(patchComponentDesired(reqCtx.Ctx, cli, cp, restored)); err != nil {
			return err
		}
	}
	return nil
}

func (r *reconfigureAction) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	ops := resource.OpsRequest
	var baselines map[string]componentFieldBaseline
	if raw, ok := getOpsExtra(ops, reconfigureBaselineExtraKey); ok {
		if err := json.Unmarshal([]byte(raw), &baselines); err != nil {
			return "", noRequeueAfter, err
		}
	}
	var intent reconfigureRollbackIntent
	if raw, ok := getOpsExtra(ops, reconfigureRollbackExtraKey); ok {
		if err := json.Unmarshal([]byte(raw), &intent); err != nil {
			return "", noRequeueAfter, err
		}
	} else {
		phase, result, err := r.aggregatePhase(reqCtx, cli, resource, baselines)
		if err != nil {
			return "", noRequeueAfter, err
		}
		if phase != opsv1alpha1.OpsFailedPhase {
			return r.syncReconfigureForOps(reqCtx, cli, resource, ops.DeepCopy(), phase)
		}
		intent = result
		if len(intent.Components) > 0 {
			raw, err := json.Marshal(intent)
			if err != nil {
				return "", noRequeueAfter, err
			}
			// Commit the failure before the first rollback can cause Finished.
			next := ops.DeepCopy()
			setOpsExtra(next, reconfigureRollbackExtraKey, string(raw))
			if err := cli.Status().Patch(reqCtx.Ctx, next, client.MergeFromWithOptions(ops, client.MergeFromWithOptimisticLock{})); err != nil {
				return "", noRequeueAfter, err
			}
			*ops = *next
		}
	}
	if err := r.rollbackComponentsDesired(reqCtx, cli, resource.Cluster, baselines, intent.Components); err != nil {
		return "", noRequeueAfter, err
	}
	return opsv1alpha1.OpsFailedPhase, 0, intctrlutil.NewFatalError(fmt.Sprintf("reconfigure failed: %s", intent.Message))
}

func (r *reconfigureAction) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource) error {
	if len(resource.OpsRequest.Spec.Reconfigures) == 0 {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, `invalid reconfigure request: %s`, resource.OpsRequest.GetName())
	}
	for _, reconfigure := range resource.OpsRequest.Spec.Reconfigures {
		if err := validateReconfigure(reconfigure); err != nil {
			return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "invalid reconfigure request for component %s: %v", reconfigure.ComponentName, err)
		}
	}
	changes, err := r.componentChanges(reqCtx, cli, resource)
	if err != nil {
		return err
	}
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		if err := r.applyReconfigureToParameters(reqCtx, cli, resource.Cluster, name, changes[name]); err != nil {
			return err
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

func (r *reconfigureAction) aggregatePhase(reqCtx intctrlutil.RequestCtx, cli client.Client, resource *OpsResource, baselines map[string]componentFieldBaseline) (opsv1alpha1.OpsPhase, reconfigureRollbackIntent, error) {
	var result reconfigureRollbackIntent
	changes, err := r.componentChanges(reqCtx, cli, resource)
	if err != nil {
		return "", result, err
	}
	var messages []string
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		cp, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, resource.Cluster.Namespace, resource.Cluster.Name, name)
		if err != nil {
			return "", result, err
		}
		base, ok := baselines[name]
		if (base.Mutated && base.Generation > 0 && cp.Generation <= base.Generation) || cp.Generation != cp.Status.ObservedGeneration {
			return opsv1alpha1.OpsRunningPhase, result, nil
		}
		switch cp.Status.Phase {
		case parametersv1alpha1.CFinishedPhase:
		case parametersv1alpha1.CMergeFailedPhase, parametersv1alpha1.CFailedAndPausePhase:
			messages = append(messages, cp.Status.Message)
			if cp.Status.Phase == parametersv1alpha1.CMergeFailedPhase && ok {
				result.Components = append(result.Components, name)
			}
		default:
			return opsv1alpha1.OpsRunningPhase, result, nil
		}
	}
	if len(messages) > 0 {
		result.Message = strings.Join(messages, "; ")
		return opsv1alpha1.OpsFailedPhase, result, nil
	}
	return opsv1alpha1.OpsSucceedPhase, result, nil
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

func (r *reconfigureAction) applyReconfigureToParameters(reqCtx intctrlutil.RequestCtx, cli client.Client,
	cluster *appsv1.Cluster, compName string, changes []opsv1alpha1.Reconfigure) error {
	cp, err := r.getRunningComponentParameter(reqCtx.Ctx, cli, cluster.Namespace, cluster.Name, compName)
	if err != nil {
		return err
	}
	desired, _ := mergeComponentChanges(cp.Spec.Desired, changes)
	return patchComponentDesired(reqCtx.Ctx, cli, cp, desired)
}

func patchComponentDesired(ctx context.Context, cli client.Client, cp *parametersv1alpha1.ComponentParameter, desired *parametersv1alpha1.ParameterInputs) error {
	// Empty maps and slices are omitted on the wire and cannot advance generation.
	if apiequality.Semantic.DeepEqual(cp.Spec.Desired, desired) {
		return nil
	}
	patch := client.MergeFromWithOptions(cp.DeepCopy(), client.MergeFromWithOptimisticLock{})
	cp.Spec.Desired = desired
	return cli.Patch(ctx, cp, patch)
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
