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
	"time"

	"github.com/prometheus/client_golang/prometheus"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/metrics"

	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	dputils "github.com/apecloud/kubeblocks/pkg/dataprotection/utils"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/utils/boolptr"
)

const backupMetricsTimeout = 5 * time.Second

var lastSuccessfulBackupDesc = prometheus.NewDesc(
	"kubeblocks_backup_schedule_last_success_timestamp_seconds",
	"Completion time of the latest successful backup created by an enabled schedule, or 0 if there is none.",
	[]string{"namespace", "cluster", "backup_schedule", "backup_method"}, nil)

// backupCollector reports the latest successful backup of every enabled schedule.
// It reads the objects from the cache on each scrape, so there is no state to maintain.
type backupCollector struct {
	reader  client.Reader
	elected <-chan struct{}
}

type scheduledMethod struct {
	namespace, schedule, method string
}

// RegisterBackupMetrics exposes the backup metrics on the metrics endpoint of the manager.
func RegisterBackupMetrics(mgr ctrl.Manager) error {
	return metrics.Registry.Register(&backupCollector{reader: mgr.GetClient(), elected: mgr.Elected()})
}

func (c *backupCollector) Describe(ch chan<- *prometheus.Desc) {
	ch <- lastSuccessfulBackupDesc
}

func (c *backupCollector) Collect(ch chan<- prometheus.Metric) {
	select {
	case <-c.elected:
	default:
		// only the leader reports, otherwise each replica would export the same series.
		return
	}

	ctx, cancel := context.WithTimeout(context.Background(), backupMetricsTimeout)
	defer cancel()

	schedules := &dpv1alpha1.BackupScheduleList{}
	backups := &dpv1alpha1.BackupList{}
	for _, list := range []client.ObjectList{schedules, backups} {
		if err := c.reader.List(ctx, list, client.UnsafeDisableDeepCopy); err != nil {
			// do not report an invalid metric, it fails the whole scrape.
			log.Log.Error(err, "failed to collect the backup metrics")
			return
		}
	}

	lastSuccess := map[scheduledMethod]float64{}
	for i := range backups.Items {
		backup := &backups.Items[i]
		if backup.Status.Phase != dpv1alpha1.BackupPhaseCompleted || backup.Status.CompletionTimestamp == nil {
			continue
		}
		key := scheduledMethod{backup.Namespace, backup.Labels[dptypes.BackupScheduleLabelKey], backup.Spec.BackupMethod}
		lastSuccess[key] = max(lastSuccess[key], float64(backup.Status.CompletionTimestamp.Unix()))
	}

	reported := map[scheduledMethod]bool{}
	for i := range schedules.Items {
		schedule := &schedules.Items[i]
		for _, policy := range schedule.Spec.Schedules {
			key := scheduledMethod{schedule.Namespace, schedule.Name, policy.BackupMethod}
			// schedules with different names can share a backup method.
			if reported[key] || !boolptr.IsSetToTrue(policy.Enabled) || c.isContinuous(ctx, schedule, policy.BackupMethod) {
				continue
			}
			reported[key] = true
			ch <- prometheus.MustNewConstMetric(lastSuccessfulBackupDesc, prometheus.GaugeValue, lastSuccess[key],
				key.namespace, schedule.Labels[constant.AppInstanceLabelKey], key.schedule, key.method)
		}
	}
}

// isContinuous checks if the method is a continuous backup, which keeps running instead of completing on a schedule.
// A schedule whose policy or action set is missing cannot create backups, so it is still reported.
func (c *backupCollector) isContinuous(ctx context.Context, schedule *dpv1alpha1.BackupSchedule, methodName string) bool {
	policy := &dpv1alpha1.BackupPolicy{}
	if err := c.reader.Get(ctx, client.ObjectKey{Namespace: schedule.Namespace, Name: schedule.Spec.BackupPolicyName}, policy); err != nil {
		return false
	}
	method := dputils.GetBackupMethodByName(methodName, policy)
	if method == nil || method.ActionSetName == "" {
		return false
	}
	actionSet := &dpv1alpha1.ActionSet{}
	if err := c.reader.Get(ctx, client.ObjectKey{Name: method.ActionSetName}, actionSet); err != nil {
		return false
	}
	return actionSet.Spec.BackupType == dpv1alpha1.BackupTypeContinuous
}
