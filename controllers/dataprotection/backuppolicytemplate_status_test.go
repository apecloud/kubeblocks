/*
Copyright (C) 2022-2026 ApeCloud Co., Ltd

Licensed under the Apache License, Version 2.0 (the "License");
you may not use this file except in compliance with the License.
You may obtain a copy of the License at

    http://www.apache.org/licenses/LICENSE-2.0

Unless required by applicable law or agreed to in writing, software
distributed under the License is distributed on an "AS IS" BASIS,
WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
See the License for the specific language governing permissions and
limitations under the License.
*/

package dataprotection

import (
	"context"
	"slices"
	"testing"

	. "github.com/onsi/gomega"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
)

func TestBackupPolicyTemplateStatusIgnoresListOrder(t *testing.T) {
	g := NewWithT(t)
	scheme := runtime.NewScheme()
	g.Expect(appsv1.AddToScheme(scheme)).Should(Succeed())
	g.Expect(dpv1alpha1.AddToScheme(scheme)).Should(Succeed())
	bpt := &dpv1alpha1.BackupPolicyTemplate{
		ObjectMeta: metav1.ObjectMeta{Name: "mysql"},
		Spec:       dpv1alpha1.BackupPolicyTemplateSpec{CompDefs: []string{"mysql-"}},
	}
	reversed, patches := false, 0
	cli := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(bpt).WithObjects(bpt,
		&appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql-5.7"}},
		&appsv1.ComponentDefinition{ObjectMeta: metav1.ObjectMeta{Name: "mysql-8.0"}},
	).WithInterceptorFuncs(interceptor.Funcs{
		List: func(ctx context.Context, cli client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			err := cli.List(ctx, list, opts...)
			if compDefs, ok := list.(*appsv1.ComponentDefinitionList); ok {
				// the cache returns the objects in a random order
				if reversed {
					slices.Reverse(compDefs.Items)
				}
				reversed = !reversed
			}
			return err
		},
		SubResourcePatch: func(ctx context.Context, cli client.Client, subResource string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			patches++
			return cli.SubResource(subResource).Patch(ctx, obj, patch, opts...)
		},
	}).Build()
	reconciler := &BackupPolicyTemplateReconciler{Client: cli, Scheme: scheme}

	for i := 0; i < 4; i++ {
		_, err := reconciler.Reconcile(context.Background(), ctrl.Request{NamespacedName: client.ObjectKeyFromObject(bpt)})
		g.Expect(err).ShouldNot(HaveOccurred())
	}
	g.Expect(cli.Get(context.Background(), client.ObjectKeyFromObject(bpt), bpt)).Should(Succeed())
	g.Expect(bpt.Status.MatchedCompDefs).Should(Equal([]string{"mysql-5.7", "mysql-8.0"}))
	g.Expect(patches).Should(Equal(1))
}
