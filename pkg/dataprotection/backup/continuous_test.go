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

package backup

import (
	"context"
	"testing"

	"github.com/stretchr/testify/require"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/action"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/utils/boolptr"
)

func TestReconcileArchiveTarget(t *testing.T) {
	for _, tc := range []struct {
		name        string
		node, claim string
		stop        bool
	}{
		{"same placement while not ready", "node-0", "data-pvc", false},
		{"rescheduled", "node-1", "data-pvc", true},
		{"not scheduled yet", "", "data-pvc", true},
		{"different claim on the same node", "node-0", "replacement", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			require.NoError(t, corev1.AddToScheme(scheme))
			require.NoError(t, dpv1alpha1.AddToScheme(scheme))
			require.NoError(t, appsv1.AddToScheme(scheme))
			pod := &corev1.Pod{
				ObjectMeta: metav1.ObjectMeta{Name: "db-0", Namespace: "ns", Labels: map[string]string{constant.RoleLabelKey: "leader"}},
				Spec: corev1.PodSpec{
					NodeName:   "node-0",
					Containers: []corev1.Container{{Name: "db"}},
					Volumes: []corev1.Volume{{Name: "data", VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: "data-pvc"},
					}}},
				},
			}
			r := &Request{
				Client:       fake.NewClientBuilder().WithScheme(scheme).Build(),
				Backup:       &dpv1alpha1.Backup{ObjectMeta: metav1.ObjectMeta{Name: "backup", Namespace: pod.Namespace, UID: "1234567890abcdef"}},
				BackupPolicy: &dpv1alpha1.BackupPolicy{},
				BackupRepo:   &dpv1alpha1.BackupRepo{},
				BackupMethod: &dpv1alpha1.BackupMethod{},
				Target:       &dpv1alpha1.BackupTarget{Name: "target"},
				TargetPods:   []*corev1.Pod{pod},
			}
			r.Ctx = context.Background()
			r.Req.Namespace = r.Namespace
			r.Target.PodSelector = &dpv1alpha1.PodSelector{
				Strategy:      dpv1alpha1.PodSelectionStrategyAny,
				LabelSelector: &metav1.LabelSelector{MatchLabels: map[string]string{constant.RoleLabelKey: "leader"}},
			}
			r.BackupMethod.TargetVolumes = &dpv1alpha1.TargetVolumeInfo{Volumes: []string{"data"}}
			r.ActionSet = &dpv1alpha1.ActionSet{Spec: dpv1alpha1.ActionSetSpec{
				BackupType: dpv1alpha1.BackupTypeContinuous,
				Backup: &dpv1alpha1.BackupActionSpec{BackupData: &dpv1alpha1.BackupDataActionSpec{
					JobActionSpec: dpv1alpha1.JobActionSpec{RunOnTargetPodNode: boolptr.True()},
				}},
			}}
			archive, err := r.buildBackupDataAction(pod, "archive")
			require.NoError(t, err)
			act := archive.(*action.StatefulSetAction)
			sts := &appsv1.StatefulSet{ObjectMeta: act.ObjectMeta}
			sts.UID = "sts"
			sts.Spec.Replicas = act.Replicas
			require.NoError(t, controllerutil.SetControllerReference(r.Backup, sts, scheme))
			worker := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: sts.Name + "-0", Namespace: sts.Namespace}, Spec: *act.PodSpec.DeepCopy()}
			worker.Spec.NodeName = pod.Spec.NodeName
			require.NoError(t, controllerutil.SetControllerReference(sts, worker, scheme))

			// A restart may see only the recreated target and an already updated
			// template, while the original worker still holds the old claim.
			pod.Spec.NodeName = tc.node
			pod.Spec.Volumes[0].PersistentVolumeClaim.ClaimName = tc.claim
			updated, err := r.buildBackupDataAction(pod, "archive")
			require.NoError(t, err)
			sts.Spec.Template.Spec = *updated.(*action.StatefulSetAction).PodSpec
			for _, obj := range []client.Object{pod, sts, worker} {
				require.NoError(t, r.Client.Create(r.Ctx, obj))
			}
			state, err := r.ReconcileArchiveTarget(r.Target)
			require.NoError(t, err)
			require.Equal(t, tc.stop, state.Stopping)
			require.NoError(t, r.Client.Get(r.Ctx, client.ObjectKeyFromObject(sts), sts))
			if tc.stop {
				require.Nil(t, state.Current)
				require.Zero(t, *sts.Spec.Replicas)
			} else {
				require.NotNil(t, state.Current)
				require.Equal(t, pod.Name, state.Current.Name)
				require.Equal(t, int32(1), *sts.Spec.Replicas)
			}
		})
	}
}
