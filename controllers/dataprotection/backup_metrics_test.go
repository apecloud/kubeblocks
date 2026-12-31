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

package dataprotection

import (
	"context"
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sruntime "k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
)

func TestBackupMetrics(t *testing.T) {
	const (
		namespace    = "default"
		scheduleName = "pg-backup-schedule"
	)
	now := time.Now().Truncate(time.Second)

	newSchedule := func(policies ...dpv1alpha1.SchedulePolicy) *dpv1alpha1.BackupSchedule {
		return &dpv1alpha1.BackupSchedule{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      scheduleName,
				Labels:    map[string]string{constant.AppInstanceLabelKey: "pg"},
			},
			Spec: dpv1alpha1.BackupScheduleSpec{BackupPolicyName: "pg-backup-policy", Schedules: policies},
		}
	}
	enabled := func(method, name string) dpv1alpha1.SchedulePolicy {
		return dpv1alpha1.SchedulePolicy{BackupMethod: method, Name: name, Enabled: ptr.To(true)}
	}
	newBackup := func(name, schedule, method string, phase dpv1alpha1.BackupPhase, completedAt time.Time) *dpv1alpha1.Backup {
		return &dpv1alpha1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: namespace,
				Name:      name,
				Labels:    map[string]string{dptypes.BackupScheduleLabelKey: schedule},
			},
			Spec:   dpv1alpha1.BackupSpec{BackupMethod: method},
			Status: dpv1alpha1.BackupStatus{Phase: phase, CompletionTimestamp: &metav1.Time{Time: completedAt}},
		}
	}
	policy := &dpv1alpha1.BackupPolicy{
		ObjectMeta: metav1.ObjectMeta{Namespace: namespace, Name: "pg-backup-policy"},
		Spec: dpv1alpha1.BackupPolicySpec{BackupMethods: []dpv1alpha1.BackupMethod{
			{Name: "full", ActionSetName: "pg-full"},
			{Name: "archive", ActionSetName: "pg-archive"},
			{Name: "snapshot", SnapshotVolumes: ptr.To(true)},
		}},
	}
	fullActionSet := &dpv1alpha1.ActionSet{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-full"},
		Spec:       dpv1alpha1.ActionSetSpec{BackupType: dpv1alpha1.BackupTypeFull},
	}
	archiveActionSet := &dpv1alpha1.ActionSet{
		ObjectMeta: metav1.ObjectMeta{Name: "pg-archive"},
		Spec:       dpv1alpha1.ActionSetSpec{BackupType: dpv1alpha1.BackupTypeContinuous},
	}

	scheme := k8sruntime.NewScheme()
	if err := dpv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	electedCh := make(chan struct{})
	close(electedCh)

	tests := []struct {
		name       string
		objects    []client.Object
		notElected bool
		listErr    error
		want       map[string]float64 // backup method -> timestamp
	}{
		{
			name: "latest completed backup of each method",
			objects: []client.Object{
				newSchedule(enabled("full", ""), enabled("snapshot", "")), policy, fullActionSet,
				newBackup("full-1", scheduleName, "full", dpv1alpha1.BackupPhaseCompleted, now.Add(-48*time.Hour)),
				newBackup("full-2", scheduleName, "full", dpv1alpha1.BackupPhaseCompleted, now.Add(-24*time.Hour)),
				newBackup("full-3", scheduleName, "full", dpv1alpha1.BackupPhaseFailed, now),
				newBackup("snapshot-1", scheduleName, "snapshot", dpv1alpha1.BackupPhaseCompleted, now.Add(-time.Hour)),
			},
			want: map[string]float64{
				"full":     float64(now.Add(-24 * time.Hour).Unix()),
				"snapshot": float64(now.Add(-time.Hour).Unix()),
			},
		},
		{
			name: "no successful backup",
			objects: []client.Object{
				newSchedule(enabled("full", "")), policy, fullActionSet,
				newBackup("full-1", scheduleName, "full", dpv1alpha1.BackupPhaseFailed, now),
				newBackup("manual", "", "full", dpv1alpha1.BackupPhaseCompleted, now),
				newBackup("other", "mysql-backup-schedule", "full", dpv1alpha1.BackupPhaseCompleted, now),
			},
			want: map[string]float64{"full": 0},
		},
		{
			name: "disabled and continuous schedules are not reported",
			objects: []client.Object{
				newSchedule(dpv1alpha1.SchedulePolicy{BackupMethod: "full"}, enabled("archive", "")),
				policy, fullActionSet, archiveActionSet,
			},
			want: map[string]float64{},
		},
		{
			name: "schedules sharing a method are reported once",
			objects: []client.Object{
				newSchedule(enabled("full", "daily"), enabled("full", "weekly")), policy, fullActionSet,
				newBackup("full-1", scheduleName, "full", dpv1alpha1.BackupPhaseCompleted, now),
			},
			want: map[string]float64{"full": float64(now.Unix())},
		},
		{
			name:    "schedule without a backup policy is still reported",
			objects: []client.Object{newSchedule(enabled("full", ""))},
			want:    map[string]float64{"full": 0},
		},
		{
			name:       "only the leader reports",
			objects:    []client.Object{newSchedule(enabled("full", "")), policy, fullActionSet},
			notElected: true,
			want:       map[string]float64{},
		},
		{
			name:    "a read error does not fail the scrape",
			objects: []client.Object{newSchedule(enabled("full", "")), policy, fullActionSet},
			listErr: errors.New("cache is not ready"),
			want:    map[string]float64{},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tt.objects...).
				WithInterceptorFuncs(interceptor.Funcs{
					List: func(ctx context.Context, cli client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
						if tt.listErr != nil {
							return tt.listErr
						}
						return cli.List(ctx, list, opts...)
					},
				}).Build()
			collector := &backupCollector{reader: cli, elected: electedCh}
			if tt.notElected {
				collector.elected = make(chan struct{})
			}
			registry := prometheus.NewRegistry()
			registry.MustRegister(collector)

			families, err := registry.Gather()
			if err != nil {
				t.Fatalf("gather the metrics: %v", err)
			}
			got := map[string]float64{}
			for _, family := range families {
				for _, metric := range family.GetMetric() {
					labels := map[string]string{}
					for _, label := range metric.GetLabel() {
						labels[label.GetName()] = label.GetValue()
					}
					method := labels["backup_method"]
					wantLabels := map[string]string{
						"namespace": namespace, "cluster": "pg", "backup_schedule": scheduleName, "backup_method": method,
					}
					if !reflect.DeepEqual(labels, wantLabels) {
						t.Errorf("labels = %v, want %v", labels, wantLabels)
					}
					got[method] = metric.GetGauge().GetValue()
				}
			}
			if !reflect.DeepEqual(got, tt.want) {
				t.Errorf("metrics = %v, want %v", got, tt.want)
			}
		})
	}
}
