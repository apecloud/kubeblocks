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

package apps

import (
	"context"
	"testing"

	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
)

func TestShardingDefinitionUpdatedDuringReconcile(t *testing.T) {
	const newCompDef = "new"
	tests := []struct {
		name        string
		hashStored  bool // by the previous reconcile, but the cache does not have it yet
		newCompDefs []client.Object
		wantMessage string
	}{
		{
			name:        "immutable fields are changed",
			hashStored:  true,
			newCompDefs: []client.Object{&appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: newCompDef}}},
			wantMessage: "immutable fields can't be updated",
		},
		{
			name:        "new spec is invalid",
			wantMessage: "no component definition found for the specified template",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			g := NewWithT(t)
			scheme := runtime.NewScheme()
			g.Expect(appsv1.AddToScheme(scheme)).Should(Succeed())
			sdd := &appsv1.ShardingDefinition{
				ObjectMeta: metav1.ObjectMeta{Name: "sharding", Generation: 1, Finalizers: []string{shardingDefinitionFinalizerName}},
				Spec:       appsv1.ShardingDefinitionSpec{Template: appsv1.ShardingTemplate{CompDef: "old"}},
			}
			key := client.ObjectKeyFromObject(sdd)
			reconciler := &ShardingDefinitionReconciler{Scheme: scheme, Recorder: record.NewFakeRecorder(10)}

			updated := false
			reconciler.Client = fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(sdd).
				WithObjects(sdd, &appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "old"}}).
				WithObjects(tt.newCompDefs...).
				WithInterceptorFuncs(interceptor.Funcs{
					Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
						if !updated {
							// the user updates the spec after the old one has been validated
							updated = true
							current := &appsv1.ShardingDefinition{}
							g.Expect(cli.Get(ctx, key, current)).Should(Succeed())
							if tt.hashStored {
								hash, err := reconciler.specHash(current)
								g.Expect(err).ShouldNot(HaveOccurred())
								current.Annotations = map[string]string{immutableHashAnnotationKey: hash}
							}
							current.Spec.Template.CompDef = newCompDef
							current.Generation++
							g.Expect(cli.Update(ctx, current)).Should(Succeed())
						}
						return cli.Patch(ctx, obj, patch, opts...)
					},
				}).Build()

			for i := 0; i < 3; i++ {
				_, _ = reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: key})
			}

			g.Expect(updated).Should(BeTrue())
			g.Expect(reconciler.Client.Get(context.Background(), key, sdd)).Should(Succeed())
			g.Expect(sdd.Status.ObservedGeneration).Should(Equal(int64(2)))
			g.Expect(sdd.Status.Phase).Should(Equal(appsv1.UnavailablePhase))
			g.Expect(sdd.Status.Message).Should(Equal(tt.wantMessage))
		})
	}
}
