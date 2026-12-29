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
	"testing"

	"github.com/go-logr/logr"
	"github.com/stretchr/testify/require"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
)

func TestMergeClusterBackupStartingDeadline(t *testing.T) {
	const method = "full"

	tests := []struct {
		name     string
		cluster  *int64
		existing *int64
		expected *int64
	}{
		{name: "set on a schedule without a deadline", cluster: ptr.To[int64](10), expected: ptr.To[int64](10)},
		{name: "changed on an existing schedule", cluster: ptr.To[int64](20), existing: ptr.To[int64](10), expected: ptr.To[int64](20)},
		{name: "unset keeps the deadline of the schedule", existing: ptr.To[int64](10), expected: ptr.To[int64](10)},
		{name: "unset everywhere"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			builder := &backupPolicyAndScheduleBuilder{
				Context:       context.Background(),
				Logger:        logr.Discard(),
				EventRecorder: record.NewFakeRecorder(10),
				Cluster: &appsv1.Cluster{
					ObjectMeta: metav1.ObjectMeta{Name: "test-cluster", Namespace: "default"},
					Spec: appsv1.ClusterSpec{
						Backup: &appsv1.ClusterBackup{
							Enabled:                 ptr.To(true),
							Method:                  method,
							CronExpression:          "0 1 * * *",
							StartingDeadlineMinutes: tt.cluster,
						},
					},
				},
			}
			policy := &dpv1alpha1.BackupPolicy{
				Spec: dpv1alpha1.BackupPolicySpec{BackupMethods: []dpv1alpha1.BackupMethod{{Name: method}}},
			}
			// the controller always passes a schedule: the one built from the
			// backup policy template, or the one that already exists.
			schedule := &dpv1alpha1.BackupSchedule{
				Spec: dpv1alpha1.BackupScheduleSpec{StartingDeadlineMinutes: tt.existing},
			}

			got := builder.mergeClusterBackup(policy, schedule)

			require.Len(t, got.Spec.Schedules, 1)
			require.Equal(t, tt.expected, got.Spec.StartingDeadlineMinutes)
		})
	}
}
