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

package plan

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

func TestRestoreNamesAcrossUpgrade(t *testing.T) {
	const clusterName = "obce-dp-63dc82c491df461c98fb-restore"
	const base = clusterName + "-oceanbase-9ca0ae69-"
	ctx := context.Background()
	scheme := runtime.NewScheme()
	require.NoError(t, appsv1.AddToScheme(scheme))
	require.NoError(t, dpv1alpha1.AddToScheme(scheme))
	comp := &component.SynthesizedComponent{
		Name: "oceanbase", Replicas: 1,
		VolumeClaimTemplates: []corev1.PersistentVolumeClaimTemplate{{ObjectMeta: metav1.ObjectMeta{Name: "data"}}},
	}
	owner := &appsv1.Component{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName + "-oceanbase", Namespace: "default", UID: "comp-uid"},
		Status:     appsv1.ComponentStatus{Phase: appsv1.RunningComponentPhase},
	}
	backup := &dpv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: "default"},
		Status: dpv1alpha1.BackupStatus{BackupMethod: &dpv1alpha1.BackupMethod{
			TargetVolumes: &dpv1alpha1.TargetVolumeInfo{Volumes: []string{"data"}},
		}},
	}

	const prepare, post = base + "preparedata", base + "postready"
	shortPrepare := constant.ShortenRestoreName(prepare, "9ca0ae69")
	shortPost := constant.ShortenRestoreName(post, "9ca0ae69")
	for _, name := range []string{shortPrepare, shortPost} {
		require.Empty(t, validation.IsValidLabelValue(name))
		require.Contains(t, name, "-9ca0ae69-")
	}
	require.NotEqual(t, shortPrepare, shortPost)

	for _, tc := range []struct {
		name         string
		preparePhase dpv1alpha1.RestorePhase
		stuckPost    bool
		wantNames    []string
	}{
		{"new restore", "", false, []string{shortPrepare, shortPost}},
		{"completed prepareData", dpv1alpha1.RestorePhaseCompleted, false, []string{prepare, shortPost}},
		{"running prepareData", dpv1alpha1.RestorePhaseRunning, false, []string{prepare}},
		{"failed prepareData", dpv1alpha1.RestorePhaseFailed, false, []string{prepare}},
		{"stuck postReady", dpv1alpha1.RestorePhaseCompleted, true, []string{prepare, post}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cluster := &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{
				Name: clusterName, Namespace: "default", UID: "9ca0ae69-1111-2222-3333-444444444444",
				Annotations: map[string]string{constant.RestoreFromBackupAnnotationKey: `{"oceanbase":{"name":"backup"}}`},
			}}
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster, backup).
				WithStatusSubresource(&dpv1alpha1.Restore{}).Build()
			reconcile := func() error {
				mgr := NewRestoreManager(ctx, cli, cluster, scheme, nil, 1, 0)
				return mgr.DoRestore(comp, owner, true)
			}
			seed := func(name string, phase dpv1alpha1.RestorePhase) {
				old := &dpv1alpha1.Restore{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
					Status:     dpv1alpha1.RestoreStatus{Phase: phase},
				}
				require.NoError(t, controllerutil.SetControllerReference(owner, old, scheme))
				require.NoError(t, cli.Create(ctx, old))
			}
			if tc.preparePhase != "" {
				seed(prepare, tc.preparePhase)
			} else {
				require.True(t, intctrlutil.IsTargetError(reconcile(), intctrlutil.ErrorTypeNeedWaiting))
				created := &dpv1alpha1.Restore{}
				require.NoError(t, cli.Get(ctx, client.ObjectKey{Namespace: "default", Name: shortPrepare}, created))
				require.NotNil(t, created.Spec.PrepareDataConfig)
				created.Status.Phase = dpv1alpha1.RestorePhaseCompleted
				require.NoError(t, cli.Status().Update(ctx, created))
			}
			if tc.stuckPost {
				seed(post, dpv1alpha1.RestorePhaseRunning)
			}
			wantErr := intctrlutil.ErrorTypeNeedWaiting
			if tc.preparePhase == dpv1alpha1.RestorePhaseFailed {
				wantErr = intctrlutil.ErrorTypeRestoreFailed
			}
			for range 2 {
				err := reconcile()
				require.True(t, intctrlutil.IsTargetError(err, wantErr), "unexpected result: %v", err)
			}
			list := &dpv1alpha1.RestoreList{}
			require.NoError(t, cli.List(ctx, list))
			var names []string
			for _, restore := range list.Items {
				names = append(names, restore.Name)
				if restore.Name == shortPost {
					require.NotNil(t, restore.Spec.ReadyConfig)
				}
			}
			require.ElementsMatch(t, tc.wantNames, names)
		})
	}
}
