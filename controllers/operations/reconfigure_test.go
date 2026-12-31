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
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	. "github.com/onsi/gomega"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
)

func checkReloadQueueCleanup(t *testing.T, r *OpsRequestReconciler, cluster *appsv1.Cluster, ops *opsv1alpha1.OpsRequest) {
	t.Helper()
	g := NewWithT(t)
	ctx := t.Context()
	result := ops.Status.DeepCopy()
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
	g.Expect(cluster.Annotations).NotTo(HaveKey(constant.OpsRequestAnnotationKey))
	g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(&ops.Status).To(Equal(result))
}

func reconcileOpsTo(t *testing.T, r *OpsRequestReconciler, ops *opsv1alpha1.OpsRequest, phase opsv1alpha1.OpsPhase) {
	t.Helper()
	g := NewWithT(t)
	reconcileOwnerTest(t, r, ops)
	g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(ops), ops)).To(Succeed())
	g.Expect(ops.Status.Phase).To(Equal(phase))
}

func startReload(t *testing.T, timeout *int32, parameters ...*parametersv1alpha1.ComponentParameter) (*OpsRequestReconciler, *appsv1.Cluster, *opsv1alpha1.OpsRequest) {
	t.Helper()
	pair := opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("0")}
	r, cluster, ops := pendingReconfigure(t, pair, timeout, parameters...)
	reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
	reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
	return r, cluster, ops
}

// The fake client does not advance generation on a spec write. Model the
// generation observed by Parameters after projecting the desired inputs.
func advanceParameterGeneration(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter) {
	t.Helper()
	g := NewWithT(t)
	g.Expect(cli.Get(t.Context(), client.ObjectKeyFromObject(cp), cp)).To(Succeed())
	cp.Generation += 2
	g.Expect(cli.Update(t.Context(), cp)).To(Succeed())
}

func reportCurrentReload(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter, result string) {
	t.Helper()
	phase, itemPhase := parametersv1alpha1.CFailedAndPausePhase, parametersv1alpha1.CFailedAndPausePhase
	switch result {
	case "None":
		phase, itemPhase = parametersv1alpha1.CFinishedPhase, parametersv1alpha1.CFinishedPhase
	case "Retry":
		phase, itemPhase = parametersv1alpha1.CRunningPhase, parametersv1alpha1.CUpgradingPhase
	}
	rev := fmt.Sprint(cp.Generation)
	cp.Status = parametersv1alpha1.ComponentParameterStatus{
		Phase: phase, ObservedGeneration: cp.Generation,
		ConfigurationItemStatus: []parametersv1alpha1.ConfigTemplateItemDetailStatus{{
			Name: "mysql-config", Phase: itemPhase, UpdateRevision: rev,
			ReconcileDetail: &parametersv1alpha1.ReconcileDetail{CurrentRevision: rev, ExecResult: result, ErrMessage: "reload " + result},
		}},
	}
	NewWithT(t).Expect(cli.Status().Update(t.Context(), cp)).To(Succeed())
}

func reportReload(t *testing.T, cli client.Client, cp *parametersv1alpha1.ComponentParameter, result string) {
	t.Helper()
	advanceParameterGeneration(t, cli, cp)
	reportCurrentReload(t, cli, cp, result)
}

func TestReconfigureReloadResults(t *testing.T) {
	for _, tc := range []struct {
		original, recovery, reason string
	}{
		{"ActionFailed", "None", "ParameterRollbackSucceeded"},
		{"ActionFailed", "ActionFailed", "ParameterRollbackFailed"},
		{"ActionFailed", "OutcomeUnknown", "ParameterRollbackUnconfirmed"},
		{"OutcomeUnknown", "", "ParameterReloadOutcomeUnknown"},
	} {
		t.Run(tc.reason, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, cluster, ops := startReload(t, nil, db, peer)
			reportReload(t, r.Client, peer, "None")
			reportReload(t, r.Client, db, tc.original)
			expected := db.Spec.Desired.DeepCopy()
			if tc.recovery != "" {
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
				g.Expect(db.Spec.Desired).To(Equal(expected))
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				reportReload(t, r.Client, db, tc.recovery)
				expected = nil
			}
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired).To(Equal(expected))
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSucceeded"))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
			g.Expect(ops.Status.Components["db"].Reason).To(Equal(tc.reason))
			g.Expect(ops.Status.Components["db"].Message).To(ContainSubstring("reload " + tc.original))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).To(Equal("reconfigure failed: db: " + ops.Status.Components["db"].Message))
			checkReloadQueueCleanup(t, r, cluster, ops)
		})
	}
}

func TestReconfigureReloadAttribution(t *testing.T) {
	t.Run("neither an old template failure nor an unchanged input authorizes rollback", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		peer.Spec.Desired = &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{"general_log": ptr.To("1")}}
		r, _, ops := startReload(t, nil, db, peer)
		reportReload(t, r.Client, db, "ActionFailed")
		// The next configuration retains the previous template's failure.
		db.Spec.Desired.Assignments["general_log"] = ptr.To("1")
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		db.Status.ObservedGeneration = db.Generation
		g.Expect(r.Status().Update(ctx, db)).To(Succeed())
		// Only an unrelated change on peer reached the failing reload.
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
		peer.Spec.Desired.Assignments["expire_logs_days"] = ptr.To("1")
		peer.Generation++
		g.Expect(r.Update(ctx, peer)).To(Succeed())
		reportCurrentReload(t, r.Client, peer, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		for _, cp := range []*parametersv1alpha1.ComponentParameter{db, peer} {
			g.Expect(ops.Status.Components[cp.Spec.ComponentName].Reason).To(Equal("ReconfigureFailed"))
			want := cp.Spec.Desired.DeepCopy()
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
			g.Expect(cp.Spec.Desired).To(Equal(want))
		}
	})
	t.Run("reordering removals for different keys does not create a rollback", func(t *testing.T) {
		g := NewWithT(t)
		db := newReconfigureParameter("db", 1)
		db.Spec.Desired = &parametersv1alpha1.ParameterInputs{Updates: []parametersv1alpha1.ParameterUpdate{
			{Key: "sql_mode", Type: parametersv1alpha1.ParameterUpdateRemove},
			{Key: "general_log", Type: parametersv1alpha1.ParameterUpdateRemove},
		}}
		r, _, ops := pendingReconfigure(t, opsv1alpha1.ParameterPair{Key: "general_log"}, nil, db)
		ops.Spec.Reconfigures[0].Parameters = nil
		ops.Spec.Reconfigures[0].Updates = db.Spec.Desired.Updates
		g.Expect(r.Update(t.Context(), ops)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		reportReload(t, r.Client, db, "ActionFailed")
		g.Expect(db.Spec.Desired.Updates[0].Key).To(Equal("general_log"))
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureFailed"))
	})
}

func TestReconfigureAfterRepair(t *testing.T) {
	for _, tc := range []struct{ intermediate, outcome string }{
		{"direct", "ActionFailed"},
		{"unobserved", "ActionFailed"},
		{"direct", "OutcomeUnknown"},
		{"upgrading", "OutcomeUnknown"},
		{"direct", "None"},
	} {
		t.Run("repaired configuration/"+tc.intermediate+"/"+tc.outcome, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, _, ops := pendingReconfigure(t, opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("600")}, nil, db, peer)
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			// Keep the batch running while an unrelated invalid key prevents
			// the submitted general_log change from reaching the reload.
			advanceParameterGeneration(t, r.Client, db)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			peer.Spec.Desired.Assignments["max_connections"] = ptr.To("0")
			peer.Generation++
			g.Expect(r.Update(ctx, peer)).To(Succeed())
			rejectMaxConnections(t, r.Client, peer)
			oldError := peer.Status.Message
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureFailed"))
			g.Expect(ops.Status.Components["peer"].Message).To(ContainSubstring(oldError))

			peer.Spec.Desired.Assignments["max_connections"] = ptr.To("600")
			peer.Generation++
			g.Expect(r.Update(ctx, peer)).To(Succeed())
			if tc.intermediate == "upgrading" {
				reportCurrentReload(t, r.Client, peer, "Retry")
			}
			if tc.intermediate != "direct" {
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			}
			reportCurrentReload(t, r.Client, db, "None")
			reportCurrentReload(t, r.Client, peer, tc.outcome)
			expected := map[string]*string{"general_log": ptr.To("1"), "max_connections": ptr.To("600")}
			phase, reason := opsv1alpha1.OpsFailedPhase, "ParameterReloadOutcomeUnknown"
			switch tc.outcome {
			case "None":
				phase, reason = opsv1alpha1.OpsSucceedPhase, "ReconfigureSucceeded"
			case "ActionFailed":
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ParameterReloadFailed"))
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
				g.Expect(peer.Spec.Desired.Assignments).To(Equal(expected))
				reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
				delete(expected, "general_log")
				reportReload(t, r.Client, peer, "None")
				reason = "ParameterRollbackSucceeded"
			}
			reconcileOpsTo(t, r, ops, phase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(Equal(expected))
			result := ops.Status.Components["peer"]
			g.Expect(result.Reason).To(Equal(reason))
			g.Expect(result.Message).NotTo(ContainSubstring(oldError))
			if phase == opsv1alpha1.OpsFailedPhase {
				g.Expect(result.Message).To(ContainSubstring("reload " + tc.outcome))
				failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
				g.Expect(failed).NotTo(BeNil())
				g.Expect(failed.Message).To(Equal("reconfigure failed: peer: " + result.Message))
			}
		})
	}
}

func TestReconfigureConcurrentReloads(t *testing.T) {
	submitForced := func(t *testing.T, r *OpsRequestReconciler) *opsv1alpha1.OpsRequest {
		t.Helper()
		_, second := ownerTestObjects()
		second.Name, second.UID = "forced-reload", "forced"
		second.Spec.Type = opsv1alpha1.ReconfiguringType
		second.Labels[constant.OpsRequestTypeLabelKey] = string(second.Spec.Type)
		second.Spec.Force = true
		second.Spec.Reconfigures = []opsv1alpha1.Reconfigure{{
			ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
			Parameters:   []opsv1alpha1.ParameterPair{{Key: "expire_logs_days", Value: ptr.To("1")}},
		}}
		NewWithT(t).Expect(r.Create(t.Context(), second)).To(Succeed())
		reconcileOpsTo(t, r, second, opsv1alpha1.OpsPendingPhase)
		reconcileOpsTo(t, r, second, opsv1alpha1.OpsCreatingPhase)
		reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
		return second
	}
	for _, tc := range []struct {
		name                 string
		sawFailure           bool
		afterRestore, reason string
	}{
		{"first sees only success", false, "None", "ReconfigureSucceeded"},
		{"success before first restores", true, "None", "ParameterRollbackUnconfirmed"},
		{"failure persists after second restores", true, "ActionFailed", "ParameterRollbackSucceeded"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			db := newReconfigureParameter("db", 1)
			pair := opsv1alpha1.ParameterPair{Key: "general_log", Value: ptr.To("1")}
			r, _, first := pendingReconfigure(t, pair, nil, db)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsCreatingPhase)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			reportReload(t, r.Client, db, "Retry")
			second := submitForced(t, r)
			reportReload(t, r.Client, db, "ActionFailed")
			if tc.sawFailure {
				reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
				g.Expect(first.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
			}
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			reportReload(t, r.Client, db, tc.afterRestore)
			g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"general_log": ptr.To("1")}))
			if tc.afterRestore == "ActionFailed" {
				reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
				reportReload(t, r.Client, db, "None")
				g.Expect(db.Spec.Desired).To(BeNil())
			}
			phase := opsv1alpha1.OpsSucceedPhase
			if tc.sawFailure {
				phase = opsv1alpha1.OpsFailedPhase
			}
			reconcileOpsTo(t, r, first, phase)
			result := first.Status.Components["db"]
			g.Expect(result.Reason).To(Equal(tc.reason))
			if tc.sawFailure {
				g.Expect(result.Message).To(ContainSubstring("reload ActionFailed"))
			}
			if tc.afterRestore == "None" {
				g.Expect(r.Get(t.Context(), client.ObjectKeyFromObject(db), db)).To(Succeed())
				g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"general_log": ptr.To("1")}))
			}
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsFailedPhase)
			g.Expect(second.Status.Components["db"].Reason).To(Equal("ParameterRollbackSucceeded"))
		})
	}
	t.Run("a later edit to one submitted key prevents the entire reload rollback", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		pair := opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("600")}
		r, _, ops := pendingReconfigure(t, pair, nil, db)
		change := &ops.Spec.Reconfigures[0]
		change.Parameters = append(change.Parameters, opsv1alpha1.ParameterPair{Key: "general_log", Value: ptr.To("1")})
		g.Expect(r.Update(ctx, ops)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsCreatingPhase)
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		reportReload(t, r.Client, db, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
		db.Spec.Desired.Assignments["max_connections"] = ptr.To("700")
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		reportCurrentReload(t, r.Client, db, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		result := ops.Status.Components["db"]
		g.Expect(result.Reason).To(Equal("ParameterRollbackUnconfirmed"))
		g.Expect(result.Message).To(ContainSubstring("reload ActionFailed"))
		g.Expect(result.Message).To(ContainSubstring("parameter inputs changed"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"max_connections": ptr.To("700"), "general_log": ptr.To("1")}))
	})
	for _, observation := range []string{"unobserved", "upgrading", "failed"} {
		t.Run("completed target survives forced update to another key while "+observation, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			pair := opsv1alpha1.ParameterPair{Key: "max_connections", Value: ptr.To("600")}
			r, _, first := pendingReconfigure(t, pair, nil, db, peer)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsCreatingPhase)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			advanceParameterGeneration(t, r.Client, peer)
			reportReload(t, r.Client, db, "None")
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			saved := first.Status.Components["db"]
			g.Expect(saved.Reason).To(Equal("ReconfigureSucceeded"))

			second := submitForced(t, r)
			advanceParameterGeneration(t, r.Client, db)
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("expire_logs_days", ptr.To("1")))
			if observation == "upgrading" {
				reportCurrentReload(t, r.Client, db, "Retry")
			}
			if observation != "failed" {
				reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
				g.Expect(first.Status.Components["db"]).To(Equal(saved))
			}
			reportCurrentReload(t, r.Client, db, "ActionFailed")
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			g.Expect(second.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
			// Give the first request both the failure observation and the restore pass.
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("600")))
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("expire_logs_days", ptr.To("1")))
			reportCurrentReload(t, r.Client, peer, "None")
			reconcileOpsTo(t, r, first, opsv1alpha1.OpsSucceedPhase)
			g.Expect(first.Status.Components["db"]).To(Equal(saved))
			reconcileOpsTo(t, r, second, opsv1alpha1.OpsRunningPhase)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(Equal(map[string]*string{"max_connections": ptr.To("600")}))
		})
	}
}

func TestReconfigureReloadDiagnostics(t *testing.T) {
	// Targets are evaluated by name. Exercise a reload failure both before and after other outcomes.
	for _, tc := range []struct{ name, reload string }{
		{"db", "None"},
		{"a-db", "OutcomeUnknown"},
		{"z-db", "OutcomeUnknown"},
	} {
		t.Run("aggregate rejection, abort and configuration failure with "+tc.reload+" on "+tc.name, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, blocked := newReconfigureParameter(tc.name, 1), newReconfigureParameter("blocked", 1)
			removed, invalid := newReconfigureParameter("removed", 1), newReconfigureParameter("invalid", 1)
			rejected := newReconfigureParameter("rejected", 1)
			blocked.Status.Phase = parametersv1alpha1.CMergeFailedPhase
			blocked.Status.Message = "internal client error"
			r, _, ops := startReload(t, nil, db, blocked, removed, invalid, rejected)
			reportReload(t, r.Client, db, tc.reload)
			g.Expect(r.Delete(ctx, removed)).To(Succeed())
			for _, cp := range []*parametersv1alpha1.ComponentParameter{invalid, rejected} {
				g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cp), cp)).To(Succeed())
				cp.Generation++
				g.Expect(r.Update(ctx, cp)).To(Succeed())
				cp.Status.ObservedGeneration = cp.Generation
				cp.Status.Phase = parametersv1alpha1.CMergeFailedPhase
			}
			invalid.Status.Message = "internal merge details"
			g.Expect(r.Status().Update(ctx, invalid)).To(Succeed())
			rejected.Status.Validation = &parametersv1alpha1.ParameterValidationStatus{
				ObservedGeneration: rejected.Generation,
				Errors: []parametersv1alpha1.ParameterValidationError{{
					Parameter: "general_log", Reason: parametersv1alpha1.ParameterValidationReasonInvalidValue,
					Message: `parameter general_log value "1" is invalid`,
				}},
			}
			g.Expect(r.Status().Update(ctx, rejected)).To(Succeed())

			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["rejected"].Reason).To(Equal("ReconfigureRejected"))
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
			g.Expect(ops.Status.Components["blocked"].Reason).To(Equal("ReconfigureBlocked"))
			g.Expect(ops.Status.Components["blocked"].Message).To(ContainSubstring("internal client error"))
			g.Expect(ops.Status.Components["rejected"].Reason).To(Equal("ReconfigureRejected"))
			g.Expect(ops.Status.Components["rejected"].Message).To(ContainSubstring(`value "1"`))
			g.Expect(ops.Status.Components["removed"].Reason).To(Equal("ReconfigureAborted"))
			g.Expect(ops.Status.Components["invalid"].Reason).To(Equal("ReconfigureFailed"))
			g.Expect(ops.Status.Components["invalid"].Message).To(Equal("internal merge details"))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).NotTo(ContainSubstring("internal merge details"))
			g.Expect(failed.Message).NotTo(ContainSubstring("internal client error"))
			g.Expect(failed.Message).NotTo(ContainSubstring(`value "1"`))
			if tc.reload == "None" {
				g.Expect(failed.Message).To(Equal(opsv1alpha1.NewFailedCondition(ops, nil).Message))
			} else {
				g.Expect(failed.Message).To(ContainSubstring("blocked: parameter changes not applied"))
				g.Expect(failed.Message).To(ContainSubstring("rejected: parameter changes not applied"))
				for _, name := range []string{tc.name, "removed"} {
					g.Expect(failed.Message).To(ContainSubstring(name + ": " + ops.Status.Components[name].Message))
				}
			}
		})
	}
	t.Run("keep both diagnostics when the original and rollback errors are long", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		r, _, ops := startReload(t, nil, db, peer)
		reportReload(t, r.Client, peer, "None")
		for i, label := range []string{"original error", "restore error"} {
			reportReload(t, r.Client, db, "ActionFailed")
			db.Status.ConfigurationItemStatus[0].ReconcileDetail.ErrMessage = label + strings.Repeat("\u754c", 3000)
			g.Expect(r.Status().Update(ctx, db)).To(Succeed())
			reconcileOwnerTest(t, r, ops)
			if i == 0 {
				reconcileOwnerTest(t, r, ops)
			}
		}
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
		result := ops.Status.Components["db"]
		g.Expect(result.Reason).To(Equal("ParameterRollbackFailed"))
		g.Expect(result.Message).To(ContainSubstring("original error"))
		g.Expect(result.Message).To(ContainSubstring("restore error"))
		g.Expect(result.Message).NotTo(ContainSubstring("\ufffd"))
		g.Expect(utf8.ValidString(result.Message)).To(BeTrue())
		g.Expect(len(result.Message)).To(BeNumerically("<=", 15*1024))
		failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
		g.Expect(failed).NotTo(BeNil())
		g.Expect(failed.Message).To(ContainSubstring("db: " + result.Message))
	})
}

func TestReconfigureReloadWriteRetries(t *testing.T) {
	t.Run("stale failure cannot undo a recorded unknown outcome", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
		r, _, ops := startReload(t, nil, db, peer)
		advanceParameterGeneration(t, r.Client, peer)
		reportReload(t, r.Client, db, "ActionFailed")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
		stale := ops.DeepCopy()

		reportCurrentReload(t, r.Client, db, "OutcomeUnknown")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
		saved := ops.Status.Components["db"]
		g.Expect(saved.Reason).To(Equal("ParameterReloadOutcomeUnknown"))

		// The CP can advance again before the request cache sees the unknown outcome.
		db.Spec.Desired.Assignments["general_log"] = ptr.To("1")
		db.Generation++
		g.Expect(r.Update(ctx, db)).To(Succeed())
		reportCurrentReload(t, r.Client, db, "ActionFailed")
		base := r.Client.(client.WithWatch)
		r.Client = withCachedOpsRequest(base, stale)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(ops)})
		r.Client = base
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
		g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
		reportCurrentReload(t, r.Client, peer, "None")
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["db"]).To(Equal(saved))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
	})

	t.Run("failed progress write cannot authorize a restore", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, _, ops := startReload(t, nil, db)
		reportReload(t, r.Client, db, "ActionFailed")
		base := r.Client.(client.WithWatch)
		writeErr := errors.New("progress write failed")
		r.Client = interceptor.NewClient(base, interceptor.Funcs{
			SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
				if request, ok := obj.(*opsv1alpha1.OpsRequest); ok && request.Status.Components["db"].Reason == "ParameterReloadFailed" {
					return writeErr
				}
				return cli.SubResource(subresource).Patch(ctx, obj, patch, opts...)
			},
		})
		key := client.ObjectKeyFromObject(ops)
		_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
		g.Expect(err).To(MatchError(writeErr))
		r.Client = base
		g.Expect(r.Get(ctx, key, ops)).To(Succeed())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ReconfigureSubmitted"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))

		detail := db.Status.ConfigurationItemStatus[0].ReconcileDetail
		detail.ExecResult, detail.ErrMessage = "OutcomeUnknown", "reload OutcomeUnknown"
		g.Expect(r.Status().Update(ctx, db)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsFailedPhase)
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadOutcomeUnknown"))
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
		g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
	})
	for _, retryResult := range []string{"ActionFailed", "OutcomeUnknown"} {
		t.Run("retry a conflicting restore with "+retryResult, func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db, peer := newReconfigureParameter("db", 1), newReconfigureParameter("peer", 1)
			r, _, ops := startReload(t, nil, db, peer)
			reportReload(t, r.Client, db, "ActionFailed")
			advanceParameterGeneration(t, r.Client, peer)
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ReconfigureSubmitted"))

			// The restore must preserve a new result observed in the same pass.
			reportCurrentReload(t, r.Client, peer, "OutcomeUnknown")
			// Change an unrelated key between the read and the optimistic restore.
			base := r.Client.(client.WithWatch)
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					if obj.GetName() == db.Name {
						db.Spec.Desired.Assignments["general_log"] = ptr.To("1")
						db.Generation++
						g.Expect(cli.Update(ctx, db)).To(Succeed())
					}
					return cli.Patch(ctx, obj, patch, opts...)
				},
			})
			key := client.ObjectKeyFromObject(ops)
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			g.Expect(apierrors.IsConflict(err)).To(BeTrue(), "got %v", err)
			r.Client = base
			// Both observations must be durable despite the conflict.
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			saved := ops.Status.Components["db"]
			g.Expect(saved.Reason).To(Equal("ParameterReloadFailed"))
			g.Expect(saved.Message).To(ContainSubstring("reload ActionFailed"))
			g.Expect(ops.Status.Components["peer"].Reason).To(Equal("ParameterReloadOutcomeUnknown"))
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["db"]).To(Equal(saved))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))

			reportCurrentReload(t, r.Client, db, "Retry")
			reconcileOpsTo(t, r, ops, opsv1alpha1.OpsRunningPhase)
			g.Expect(ops.Status.Components["db"]).To(Equal(saved))

			reportCurrentReload(t, r.Client, db, retryResult)
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
			want := "ParameterReloadOutcomeUnknown"
			if retryResult == "ActionFailed" {
				g.Expect(db.Spec.Desired.Assignments).NotTo(HaveKey("max_connections"))
				reportReload(t, r.Client, db, "None")
				reconcileOwnerTest(t, r, ops)
				want = "ParameterRollbackSucceeded"
			} else {
				g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
			}
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
			g.Expect(ops.Status.Components["db"].Reason).To(Equal(want))
			g.Expect(ops.Status.Components["db"].Message).To(ContainSubstring("reload ActionFailed"))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(peer), peer)).To(Succeed())
			g.Expect(peer.Spec.Desired.Assignments).To(HaveKeyWithValue("general_log", ptr.To("1")))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			g.Expect(failed).NotTo(BeNil())
			g.Expect(failed.Message).To(ContainSubstring("db: " + ops.Status.Components["db"].Message))
			g.Expect(failed.Message).To(ContainSubstring("peer: " + ops.Status.Components["peer"].Message))
		})
	}
}

func TestReconfigureReloadTerminalRetryAndTimeout(t *testing.T) {
	for _, expired := range []bool{false, true} {
		t.Run(fmt.Sprintf("preserve unknown outcome on terminal write retry expired=%t", expired), func(t *testing.T) {
			g := NewWithT(t)
			ctx := t.Context()
			db := newReconfigureParameter("db", 1)
			r, cluster, ops := startReload(t, ptr.To(int32(30)), db)
			reportReload(t, r.Client, db, "OutcomeUnknown")
			// A definite failure on another template must not override the unknown result.
			item := db.Status.ConfigurationItemStatus[0].DeepCopy()
			item.Name = "other-config"
			item.ReconcileDetail.ExecResult = "ActionFailed"
			item.ReconcileDetail.ErrMessage = "other template failed"
			db.Status.ConfigurationItemStatus = append([]parametersv1alpha1.ConfigTemplateItemDetailStatus{*item}, db.Status.ConfigurationItemStatus...)
			g.Expect(r.Status().Update(ctx, db)).To(Succeed())
			base := r.Client.(client.WithWatch)
			writeErr := errors.New("terminal write failed")
			r.Client = interceptor.NewClient(base, interceptor.Funcs{
				SubResourcePatch: func(ctx context.Context, cli client.Client, subresource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
					if request, ok := obj.(*opsv1alpha1.OpsRequest); ok && request.Status.Phase == opsv1alpha1.OpsFailedPhase {
						return writeErr
					}
					return cli.SubResource(subresource).Patch(ctx, obj, patch, opts...)
				},
			})
			key := client.ObjectKeyFromObject(ops)
			_, err := r.Reconcile(ctx, reconcile.Request{NamespacedName: key})
			g.Expect(err).To(MatchError(writeErr))
			r.Client = base
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(cluster), cluster)).To(Succeed())
			g.Expect(cluster.Annotations).To(HaveKey(constant.OpsRequestAnnotationKey))
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsRunningPhase))
			saved := ops.Status.Components["db"]
			g.Expect(saved.Reason).To(Equal("ParameterReloadOutcomeUnknown"))
			g.Expect(saved.Message).To(ContainSubstring("reload OutcomeUnknown"))
			g.Expect(meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)).To(BeNil())
			if expired {
				ops.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
				g.Expect(r.Status().Update(ctx, ops)).To(Succeed())
			}
			reportReload(t, r.Client, db, "ActionFailed")
			reconcileOwnerTest(t, r, ops)
			g.Expect(r.Get(ctx, key, ops)).To(Succeed())
			g.Expect(ops.Status.Components["db"]).To(Equal(saved))
			g.Expect(r.Get(ctx, client.ObjectKeyFromObject(db), db)).To(Succeed())
			g.Expect(db.Spec.Desired.Assignments).To(HaveKeyWithValue("max_connections", ptr.To("0")))
			failed := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeFailed)
			if expired {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsAbortedPhase))
				g.Expect(failed).To(BeNil())
			} else {
				g.Expect(ops.Status.Phase).To(Equal(opsv1alpha1.OpsFailedPhase))
				g.Expect(failed).NotTo(BeNil())
				g.Expect(failed.Message).To(Equal("reconfigure failed: db: " + saved.Message))
			}
			checkReloadQueueCleanup(t, r, cluster, ops)
		})
	}
	t.Run("timeout during recovery preserves the original failure", func(t *testing.T) {
		g := NewWithT(t)
		ctx := t.Context()
		db := newReconfigureParameter("db", 1)
		r, cluster, ops := startReload(t, ptr.To(int32(30)), db)
		reportReload(t, r.Client, db, "ActionFailed")
		reconcileOwnerTest(t, r, ops)
		g.Expect(r.Get(ctx, client.ObjectKeyFromObject(ops), ops)).To(Succeed())
		g.Expect(ops.Status.Components["db"].Reason).To(Equal("ParameterReloadFailed"))
		saved := ops.Status.Components["db"]
		g.Expect(saved.Message).To(ContainSubstring("reload ActionFailed"))
		ops.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
		g.Expect(r.Status().Update(ctx, ops)).To(Succeed())
		reconcileOpsTo(t, r, ops, opsv1alpha1.OpsAbortedPhase)
		g.Expect(ops.Status.Components["db"]).To(Equal(saved))
		condition := meta.FindStatusCondition(ops.Status.Conditions, opsv1alpha1.ConditionTypeAborted)
		g.Expect(condition).NotTo(BeNil())
		g.Expect(condition.Message).To(ContainSubstring("timeoutSeconds"))
		g.Expect(condition.Message).NotTo(ContainSubstring("reload ActionFailed"))
		checkReloadQueueCleanup(t, r, cluster, ops)
	})
}
