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
	"fmt"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/utils"
)

const backupTimeLayout = "20060102150405"

type BackupOpsHandler struct{}

var _ OpsHandler = BackupOpsHandler{}

func init() {
	// ToClusterPhase is not defined, because 'backup' does not affect the cluster phase.
	backupBehaviour := OpsBehaviour{
		FromClusterPhases: []appsv1.ClusterPhase{appsv1.RunningClusterPhase,
			appsv1.UpdatingClusterPhase, appsv1.AbnormalClusterPhase},
		OpsHandler: BackupOpsHandler{},
	}

	opsMgr := GetOpsManager()
	opsMgr.RegisterOps(opsv1alpha1.BackupType, backupBehaviour)
}

// ActionStartedCondition the started condition when handling the backup request.
func (b BackupOpsHandler) ActionStartedCondition(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (*metav1.Condition, error) {
	return opsv1alpha1.NewBackupCondition(opsRes.OpsRequest), nil
}

func backupName(ops *opsv1alpha1.OpsRequest) string {
	if spec := ops.Spec.GetBackup(); spec != nil && spec.BackupName != "" {
		return spec.BackupName
	}
	// The same request must use the same name even before the cache observes Create.
	return fmt.Sprintf("backup-%s-%s-%s", ops.Namespace, ops.Spec.ClusterName, ops.Status.StartTimestamp.UTC().Format(backupTimeLayout))
}

// Select by UID alone so a change to spec.backup.backupName is visible.
func findOpsBackup(ctx context.Context, cli client.Reader, ops *opsv1alpha1.OpsRequest) (*dpv1alpha1.Backup, error) {
	backups := &dpv1alpha1.BackupList{}
	if err := cli.List(ctx, backups, client.InNamespace(ops.Namespace), client.MatchingLabels{constant.OpsRequestUIDLabelKey: string(ops.UID)}); err != nil {
		return nil, err
	}
	if len(backups.Items) == 0 {
		return nil, nil
	}
	if len(backups.Items) > 1 {
		return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "multiple backups found for OpsRequest %s", ops.Name)
	}
	backup := &backups.Items[0]
	if name := backupName(ops); backup.Name != name {
		return nil, intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "changing backup name from %q to %q is not supported", backup.Name, name)
	}
	return backup, nil
}

func (b BackupOpsHandler) Action(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	ops := opsRes.OpsRequest
	if existing, err := findOpsBackup(reqCtx.Ctx, cli, ops); err != nil || existing != nil {
		return err
	}
	backup, err := buildBackup(reqCtx, cli, ops, opsRes.Cluster)
	if err != nil {
		return err
	}
	createErr := cli.Create(reqCtx.Ctx, backup)
	if createErr != nil && !apierrors.IsAlreadyExists(createErr) {
		return createErr
	}

	// Before entering Running, let the cache observe the new object. It may
	// still contain a deleted Backup with the same name.
	existing := &dpv1alpha1.Backup{}
	err = cli.Get(reqCtx.Ctx, client.ObjectKeyFromObject(backup), existing)
	if err != nil && !apierrors.IsNotFound(err) {
		return err
	}
	if apierrors.IsNotFound(err) || (createErr == nil && existing.UID != backup.UID) {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeNeedWaiting, "waiting for backup %s to appear", backup.Name)
	}
	if existing.Labels[constant.OpsRequestUIDLabelKey] != string(ops.UID) {
		return intctrlutil.NewErrorf(intctrlutil.ErrorTypeFatal, "backup %q already exists and does not belong to this OpsRequest", backup.Name)
	}
	return nil
}

func (b BackupOpsHandler) ReconcileAction(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) (opsv1alpha1.OpsPhase, time.Duration, error) {
	backup, err := findOpsBackup(reqCtx.Ctx, cli, opsRes.OpsRequest)
	if err != nil {
		return opsv1alpha1.OpsRunningPhase, 0, err
	}
	if backup == nil {
		return opsv1alpha1.OpsFailedPhase, 0, fmt.Errorf("backup not found")
	}
	switch backup.Status.Phase {
	case dpv1alpha1.BackupPhaseCompleted:
		return opsv1alpha1.OpsSucceedPhase, 0, nil
	case dpv1alpha1.BackupPhaseFailed:
		return opsv1alpha1.OpsFailedPhase, 0, fmt.Errorf("backup failed")
	}
	return opsv1alpha1.OpsRunningPhase, 0, nil
}

// SaveLastConfiguration records last configuration to the OpsRequest.status.lastConfiguration
func (b BackupOpsHandler) SaveLastConfiguration(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRes *OpsResource) error {
	return nil
}

func buildBackup(reqCtx intctrlutil.RequestCtx, cli client.Client, opsRequest *opsv1alpha1.OpsRequest, cluster *appsv1.Cluster) (*dpv1alpha1.Backup, error) {
	var backupSpec opsv1alpha1.Backup
	if spec := opsRequest.Spec.GetBackup(); spec != nil {
		backupSpec = *spec
	}

	policyName, err := getDefaultBackupPolicy(reqCtx, cli, cluster, backupSpec.BackupPolicyName)
	if err != nil {
		return nil, err
	}

	backupPolicyList := &dpv1alpha1.BackupPolicyList{}
	if err := cli.List(reqCtx.Ctx, backupPolicyList, client.InNamespace(cluster.Namespace),
		client.MatchingLabels(map[string]string{
			constant.AppInstanceLabelKey: cluster.Name,
		})); err != nil {
		return nil, err
	}
	defaultBackupMethod, backupMethodMap := utils.GetBackupMethodsFromBackupPolicy(backupPolicyList, policyName)
	if backupSpec.BackupMethod == "" {
		if defaultBackupMethod == "" {
			return nil, fmt.Errorf("failed to find default backup method, please check cluster's backup policy")
		}
		backupSpec.BackupMethod = defaultBackupMethod
	}
	if _, ok := backupMethodMap[backupSpec.BackupMethod]; !ok {
		return nil, fmt.Errorf("backup method %s is not supported, please check cluster's backup policy", backupSpec.BackupMethod)
	}

	backup := &dpv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      backupName(opsRequest),
			Namespace: cluster.Namespace,
			Labels: map[string]string{
				constant.AppInstanceLabelKey:    cluster.Name,
				constant.OpsRequestNameLabelKey: opsRequest.Name,
				constant.OpsRequestTypeLabelKey: string(opsv1alpha1.BackupType),
				constant.OpsRequestUIDLabelKey:  string(opsRequest.UID),
			},
		},
		Spec: dpv1alpha1.BackupSpec{
			BackupPolicyName: policyName,
			BackupMethod:     backupSpec.BackupMethod,
			Parameters:       backupSpec.Parameters,
		},
	}

	if backupSpec.DeletionPolicy != "" {
		backup.Spec.DeletionPolicy = dpv1alpha1.BackupDeletionPolicy(backupSpec.DeletionPolicy)
	}
	if backupSpec.RetentionPeriod != "" {
		retentionPeriod := dpv1alpha1.RetentionPeriod(backupSpec.RetentionPeriod)
		if _, err := retentionPeriod.ToDuration(); err != nil {
			return nil, err
		}
		backup.Spec.RetentionPeriod = retentionPeriod
	}
	if backupSpec.ParentBackupName != "" {
		parentBackup := dpv1alpha1.Backup{}
		if err := cli.Get(reqCtx.Ctx, client.ObjectKey{Name: backupSpec.ParentBackupName, Namespace: cluster.Namespace}, &parentBackup); err != nil {
			return nil, err
		}
		// check parent backup exists and completed
		if parentBackup.Status.Phase != dpv1alpha1.BackupPhaseCompleted {
			return nil, fmt.Errorf("parent backup %s is not completed", backupSpec.ParentBackupName)
		}
		// check parent backup belongs to the cluster of the backup
		if parentBackup.Labels[constant.AppInstanceLabelKey] != cluster.Name {
			return nil, fmt.Errorf("parent backup %s is not belong to cluster %s", backupSpec.ParentBackupName, cluster.Name)
		}
		backup.Spec.ParentBackupName = backupSpec.ParentBackupName
	}

	return backup, nil
}

func getDefaultBackupPolicy(reqCtx intctrlutil.RequestCtx, cli client.Client, cluster *appsv1.Cluster, backupPolicy string) (string, error) {
	// if backupPolicy is not empty, return it directly
	if backupPolicy != "" {
		return backupPolicy, nil
	}

	backupPolicyList := &dpv1alpha1.BackupPolicyList{}
	if err := cli.List(reqCtx.Ctx, backupPolicyList, client.InNamespace(cluster.Namespace),
		client.MatchingLabels(map[string]string{
			constant.AppInstanceLabelKey: cluster.Name,
		})); err != nil {
		return "", err
	}
	defaultBackupPolices := &dpv1alpha1.BackupPolicyList{}
	for _, backupPolicy := range backupPolicyList.Items {
		if backupPolicy.GetAnnotations()[dptypes.DefaultBackupPolicyAnnotationKey] == "true" {
			defaultBackupPolices.Items = append(defaultBackupPolices.Items, backupPolicy)
		}
	}

	if len(defaultBackupPolices.Items) == 0 {
		return "", fmt.Errorf(`not found any default backup policy for cluster "%s"`, cluster.Name)
	}
	if len(defaultBackupPolices.Items) > 1 {
		return "", fmt.Errorf(`cluster "%s" has multiple default backup policies`, cluster.Name)
	}

	return defaultBackupPolices.Items[0].GetName(), nil
}
