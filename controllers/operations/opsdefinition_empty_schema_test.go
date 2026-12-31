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
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
)

func TestOpsDefinitionWithEmptyParametersSchema(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := opsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	opsDef := &opsv1alpha1.OpsDefinition{
		ObjectMeta: metav1.ObjectMeta{
			Name:       "empty-parameters-schema",
			Generation: 1,
			Finalizers: []string{opsDefinitionFinalizerName},
		},
		Spec: opsv1alpha1.OpsDefinitionSpec{
			ParametersSchema: &opsv1alpha1.ParametersSchema{},
		},
	}
	cli := fake.NewClientBuilder().
		WithScheme(scheme).
		WithObjects(opsDef).
		WithStatusSubresource(opsDef).
		Build()
	r := &OpsDefinitionReconciler{
		Client:   cli,
		Scheme:   scheme,
		Recorder: record.NewFakeRecorder(10),
	}

	result, err := r.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(opsDef)})
	if err != nil {
		t.Fatalf("Reconcile returned an error: %v", err)
	}
	if result != (ctrl.Result{}) {
		t.Fatalf("unexpected reconcile result: %v", result)
	}

	fetched := &opsv1alpha1.OpsDefinition{}
	if err = cli.Get(context.Background(), client.ObjectKeyFromObject(opsDef), fetched); err != nil {
		t.Fatal(err)
	}
	if fetched.Status.Phase != opsv1alpha1.AvailablePhase {
		t.Fatalf("expected phase %s with an empty parametersSchema, got %s (message: %s)",
			opsv1alpha1.AvailablePhase, fetched.Status.Phase, fetched.Status.Message)
	}
	if fetched.Status.ObservedGeneration != opsDef.Generation {
		t.Fatalf("expected observedGeneration %d, got %d", opsDef.Generation, fetched.Status.ObservedGeneration)
	}
}
