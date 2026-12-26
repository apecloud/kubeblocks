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
	"encoding/json"
	"testing"

	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/pointer"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	dpbackup "github.com/apecloud/kubeblocks/pkg/dataprotection/backup"
	dptypes "github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

func TestBackupScheduleFailureIsolation(t *testing.T) {
	g := NewWithT(t)
	ctx := context.Background()

	oldServiceAccount := viper.GetString(dptypes.CfgKeyWorkerServiceAccountName)
	oldClusterRole := viper.GetString(dptypes.CfgKeyWorkerClusterRoleName)
	viper.Set(dptypes.CfgKeyWorkerServiceAccountName, "worker")
	viper.Set(dptypes.CfgKeyWorkerClusterRoleName, "worker-role")
	defer func() {
		viper.Set(dptypes.CfgKeyWorkerServiceAccountName, oldServiceAccount)
		viper.Set(dptypes.CfgKeyWorkerClusterRoleName, oldClusterRole)
	}()

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(kbappsv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(dpv1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(opsv1alpha1.AddToScheme(scheme)).To(Succeed())

	const (
		namespace         = "default"
		policyName        = "policy"
		scheduleName      = "schedule"
		clusterName       = "cluster"
		continuousMethodA = "method-a"
		continuousMethodB = "method-b"
	)
	actionSet := &dpv1alpha1.ActionSet{
		ObjectMeta: metav1.ObjectMeta{Name: "continuous-action"},
		Spec:       dpv1alpha1.ActionSetSpec{BackupType: dpv1alpha1.BackupTypeContinuous},
	}
	policy := &dpv1alpha1.BackupPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: policyName, Namespace: namespace},
		Spec: dpv1alpha1.BackupPolicySpec{
			BackupMethods: []dpv1alpha1.BackupMethod{
				{Name: continuousMethodA, ActionSetName: actionSet.Name},
				{Name: continuousMethodB, ActionSetName: actionSet.Name},
			},
		},
		Status: dpv1alpha1.BackupPolicyStatus{Phase: dpv1alpha1.AvailablePhase},
	}
	cluster := &kbappsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
		Status:     kbappsv1.ClusterStatus{Phase: kbappsv1.RunningClusterPhase},
	}
	params := []opsv1alpha1.ParameterPair{{Key: "param", Value: pointer.String("value")}}
	enableJSON, err := json.Marshal(map[string]map[string][]opsv1alpha1.ParameterPair{
		"enable": {continuousMethodA: params},
	})
	g.Expect(err).ShouldNot(HaveOccurred())
	paramsJSON, err := json.Marshal(params)
	g.Expect(err).ShouldNot(HaveOccurred())
	lastAppliedJSON, err := json.Marshal(map[string]string{continuousMethodA: string(paramsJSON)})
	g.Expect(err).ShouldNot(HaveOccurred())
	schedule := &dpv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      scheduleName,
			Namespace: namespace,
			UID:       "12345678",
			Annotations: map[string]string{
				dptypes.ReconfigureRefAnnotationKey:     string(enableJSON),
				dptypes.LastAppliedConfigsAnnotationKey: string(lastAppliedJSON),
			},
		},
		Spec: dpv1alpha1.BackupScheduleSpec{
			BackupPolicyName: policyName,
			Schedules: []dpv1alpha1.SchedulePolicy{
				{
					Name:           continuousMethodA,
					BackupMethod:   continuousMethodA,
					Enabled:        pointer.Bool(true),
					CronExpression: "0 0 * * *",
				},
				{
					Name:           continuousMethodB,
					BackupMethod:   continuousMethodB,
					Enabled:        pointer.Bool(true),
					CronExpression: "0 0 * * *",
				},
			},
		},
	}
	failedOps := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name:              "schedule-enable-1",
			Namespace:         namespace,
			Labels:            map[string]string{dptypes.BackupScheduleLabelKey: scheduleName},
			CreationTimestamp: metav1.Now(),
		},
		Status: opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsFailedPhase},
	}
	newContinuousBackup := func(method string) *dpv1alpha1.Backup {
		return &dpv1alpha1.Backup{
			ObjectMeta: metav1.ObjectMeta{
				Name:      dpbackup.GenerateCRNameByBackupSchedule(schedule, method),
				Namespace: namespace,
				Labels: map[string]string{
					constant.AppInstanceLabelKey:   clusterName,
					dptypes.BackupScheduleLabelKey: scheduleName,
					dptypes.BackupTypeLabelKey:     string(dpv1alpha1.BackupTypeContinuous),
				},
			},
			Spec: dpv1alpha1.BackupSpec{
				BackupPolicyName: policyName,
				BackupMethod:     method,
			},
			Status: dpv1alpha1.BackupStatus{Phase: dpv1alpha1.BackupPhaseRunning},
		}
	}
	backupA := newContinuousBackup(continuousMethodA)
	backupB := newContinuousBackup(continuousMethodB)

	cli := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&dpv1alpha1.BackupSchedule{}, &dpv1alpha1.Backup{}).
		WithObjects(actionSet, policy, cluster, schedule, failedOps, backupA, backupB).
		Build()
	reconciler := &BackupScheduleReconciler{
		Client:   cli,
		Scheme:   scheme,
		Recorder: record.NewFakeRecorder(10),
	}
	req := ctrl.Request{NamespacedName: client.ObjectKeyFromObject(schedule)}
	_, err = reconciler.Reconcile(ctx, req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule := &dpv1alpha1.BackupSchedule{}
	g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Phase).To(Equal(dpv1alpha1.BackupSchedulePhaseFailed))

	reqCtx := intctrlutil.RequestCtx{Ctx: ctx}
	g.Expect(validateContinuousBackup(backupA, reqCtx, cli)).ShouldNot(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, cli)).To(Succeed())
	g.Expect(validateContinuousBackup(backupA, reqCtx, cli)).To(MatchError(ContainSubstring(failedOps.Name)))

	g.Expect(storedSchedule.Status.Schedules).To(HaveKey(continuousMethodA))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodA].Phase).To(Equal(dpv1alpha1.ScheduleFailed))
	g.Expect(storedSchedule.Status.Schedules).To(HaveKey(continuousMethodB))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodB].Phase).To(Equal(dpv1alpha1.ScheduleRunning))

	// A shared failure is still reported for every method.
	sharedFailureSchedule := storedSchedule.DeepCopy()
	sharedFailureSchedule.Spec.Schedules[1].Name = sharedFailureSchedule.Spec.Schedules[0].Name
	g.Expect(cli.Update(ctx, sharedFailureSchedule)).To(Succeed())
	_, err = reconciler.Reconcile(ctx, req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule = &dpv1alpha1.BackupSchedule{}
	g.Expect(cli.Get(ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Phase).To(Equal(dpv1alpha1.BackupSchedulePhaseFailed))
	g.Expect(storedSchedule.Status.Schedules).To(BeEmpty())
	g.Expect(validateContinuousBackup(backupA, reqCtx, cli)).ShouldNot(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, cli)).ShouldNot(Succeed())
}
