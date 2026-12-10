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
	"reflect"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	parameterscore "github.com/apecloud/kubeblocks/pkg/parameters/core"
)

func TestReconfigureRestoresOwnedChangesAfterInterruptedSubmissionAndConflict(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{opsv1alpha1.AddToScheme, parametersv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
		Spec:       appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: "mysql"}}},
	}
	ops := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "reconfigure", Namespace: cluster.Namespace},
		Spec: opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{
			Reconfigures: []opsv1alpha1.Reconfigure{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "mysql"},
				Parameters: []opsv1alpha1.ParameterPair{
					{Key: "max_connections", Value: ptr.To("0")},
					{Key: "general_log", Value: ptr.To("1")},
				},
			}},
		}},
		Status: opsv1alpha1.OpsRequestStatus{LastConfiguration: opsv1alpha1.LastConfiguration{
			Components: map[string]opsv1alpha1.LastComponentConfiguration{"mysql": {Reconfigure: &opsv1alpha1.LastReconfigureConfiguration{
				BaseGeneration: 10,
				PreviousDesired: &parametersv1alpha1.ParameterInputs{Assignments: map[string]*string{
					"max_connections": ptr.To("500"), "general_log": ptr.To("0"),
				}},
			}}},
		}},
	}
	cp := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name:      parameterscore.GenerateComponentConfigurationName(cluster.Name, "mysql"),
			Namespace: cluster.Namespace, Generation: 11,
		},
		Spec: parametersv1alpha1.ComponentParameterSpec{Desired: &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": ptr.To("0"), "general_log": ptr.To("2")},
		}},
		Status: parametersv1alpha1.ComponentParameterStatus{
			ObservedGeneration: 11,
			Phase:              parametersv1alpha1.CMergeFailedPhase,
			DesiredValidation: &parametersv1alpha1.DesiredParameterValidationStatus{
				ObservedGeneration: 11,
				Errors: []parametersv1alpha1.DesiredParameterValidationError{{
					Parameter: "max_connections", Reason: parametersv1alpha1.ParameterValidationReasonInvalidValue, Message: "max_connections is invalid",
				}},
			},
		},
	}
	var wroteConcurrently bool
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ops, cp).WithStatusSubresource(ops, cp).
		WithInterceptorFuncs(interceptor.Funcs{Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if !wroteConcurrently {
				wroteConcurrently = true
				latest := &parametersv1alpha1.ComponentParameter{}
				if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), latest); err != nil {
					return err
				}
				latest.Spec.Desired.Assignments["report_host"] = ptr.To("external")
				latest.Generation++
				if err := cli.Update(ctx, latest); err != nil {
					return err
				}
				latest.Status.ObservedGeneration = latest.Generation
				if err := cli.Status().Update(ctx, latest); err != nil {
					return err
				}
			}
			return cli.Patch(ctx, obj, patch, opts...)
		}}).Build()
	resource := &OpsResource{OpsRequest: ops, Cluster: cluster}
	reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
	if err := (&reconfigureAction{}).Action(reqCtx, cli, resource); err != nil {
		t.Fatal(err)
	}
	if _, _, err := (&reconfigureAction{}).ReconcileAction(reqCtx, cli, resource); !apierrors.IsConflict(err) {
		t.Fatalf("rollback error = %v, want conflict", err)
	}
	for range 2 {
		restarted := &opsv1alpha1.OpsRequest{}
		if err := cli.Get(ctx, client.ObjectKeyFromObject(ops), restarted); err != nil {
			t.Fatal(err)
		}
		resource.OpsRequest = restarted
		phase, _, err := (&reconfigureAction{}).ReconcileAction(reqCtx, cli, resource)
		if phase != opsv1alpha1.OpsFailedPhase || err == nil || !strings.Contains(err.Error(), "max_connections is invalid") {
			t.Fatalf("phase = %q, error = %v", phase, err)
		}
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	for key, expected := range map[string]string{"max_connections": "500", "general_log": "2", "report_host": "external"} {
		if actual := ptr.Deref(cp.Spec.Desired.Assignments[key], ""); actual != expected {
			t.Errorf("parameter %s = %q, want %q", key, actual, expected)
		}
	}
}

func TestReconfigureDoesNotSubmitBeforeObservingCurrentParameterValidation(t *testing.T) {
	ctx := context.Background()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{opsv1alpha1.AddToScheme, parametersv1alpha1.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := &appsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"},
		Spec:       appsv1.ClusterSpec{ComponentSpecs: []appsv1.ClusterComponentSpec{{Name: "db"}, {Name: "mysql"}}},
	}
	ops := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "reconfigure", Namespace: cluster.Namespace},
		Spec: opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.ReconfiguringType, SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{
			Reconfigures: []opsv1alpha1.Reconfigure{{
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "mysql"},
				Parameters: []opsv1alpha1.ParameterPair{
					{Key: "max_connections", Value: ptr.To("600")},
					{Key: "general_log", Value: ptr.To("1")},
				},
			}, {
				ComponentOps: opsv1alpha1.ComponentOps{ComponentName: "db"},
				Parameters:   []opsv1alpha1.ParameterPair{{Key: "general_log", Value: ptr.To("1")}},
			}},
		}},
	}
	cp := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name:      parameterscore.GenerateComponentConfigurationName(cluster.Name, "mysql"),
			Namespace: cluster.Namespace, Generation: 2,
		},
		Spec: parametersv1alpha1.ComponentParameterSpec{Desired: &parametersv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"max_connections": ptr.To("0")},
		}},
		Status: parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: 1, Phase: parametersv1alpha1.CFinishedPhase},
	}
	db := &parametersv1alpha1.ComponentParameter{
		ObjectMeta: metav1.ObjectMeta{
			Name: parameterscore.GenerateComponentConfigurationName(cluster.Name, "db"), Namespace: cluster.Namespace, Generation: 1,
		},
		Status: parametersv1alpha1.ComponentParameterStatus{ObservedGeneration: 1, Phase: parametersv1alpha1.CFinishedPhase},
	}
	before := cp.Spec.Desired.DeepCopy()
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(ops, cp, db).WithStatusSubresource(ops, cp).Build()
	resource := &OpsResource{OpsRequest: ops, Cluster: cluster}
	reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
	action := &reconfigureAction{}
	if err := action.Action(reqCtx, cli, resource); !intctrlutil.IsTargetError(err, intctrlutil.ErrorTypeNeedWaiting) {
		t.Fatalf("submission error = %v, want waiting for validation", err)
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(db), db); err != nil {
		t.Fatal(err)
	}
	if db.Spec.Desired != nil {
		t.Fatalf("submitted db before all targets were observed: %#v", db.Spec.Desired)
	}

	timedOut := ops.DeepCopy()
	timedOut.ObjectMeta = metav1.ObjectMeta{Name: "reconfigure-timeout", Namespace: cluster.Namespace}
	timedOut.Spec.TimeoutSeconds = ptr.To(int32(1))
	if err := cli.Create(ctx, timedOut); err != nil {
		t.Fatal(err)
	}
	timedOut.Status.Phase = opsv1alpha1.OpsCreatingPhase
	timedOut.Status.StartTimestamp = metav1.NewTime(time.Now().Add(-time.Minute))
	if err := cli.Status().Update(ctx, timedOut); err != nil {
		t.Fatal(err)
	}
	timedResource := &OpsResource{
		OpsRequest: timedOut, Cluster: cluster, Recorder: record.NewFakeRecorder(10), Runtimes: map[string]OpsRuntime{},
	}
	if _, err := GetOpsManager().Do(reqCtx, cli, timedResource); err != nil {
		t.Fatal(err)
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(timedOut), timedOut); err != nil {
		t.Fatal(err)
	}
	if timedOut.Status.Phase != opsv1alpha1.OpsAbortedPhase || timedOut.Status.CompletionTimestamp.IsZero() {
		t.Fatalf("timed-out request status: %#v", timedOut.Status)
	}

	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	cp.Status.ObservedGeneration = cp.Generation
	cp.Status.Phase = parametersv1alpha1.CMergeFailedPhase
	cp.Status.DesiredValidation = &parametersv1alpha1.DesiredParameterValidationStatus{
		ObservedGeneration: cp.Generation,
		Errors: []parametersv1alpha1.DesiredParameterValidationError{{
			Parameter: "max_connections", Reason: parametersv1alpha1.ParameterValidationReasonInvalidValue, Message: "max_connections is invalid",
		}},
	}
	if err := cli.Status().Update(ctx, cp); err != nil {
		t.Fatal(err)
	}

	if err := action.Action(reqCtx, cli, resource); err != nil {
		t.Fatal(err)
	}
	phase, _, err := action.ReconcileAction(reqCtx, cli, resource)
	if phase != opsv1alpha1.OpsAbortedPhase || err == nil || !strings.Contains(err.Error(), "max_connections is invalid") {
		t.Fatalf("phase = %q, error = %v", phase, err)
	}
	if err := cli.Get(ctx, client.ObjectKeyFromObject(cp), cp); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(cp.Spec.Desired, before) {
		t.Fatalf("blocked submission changed desired: got %#v, want %#v", cp.Spec.Desired, before)
	}
}
