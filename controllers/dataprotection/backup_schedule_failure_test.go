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

const (
	continuousMethodA = "method-a"
	continuousMethodB = "method-b"
)

type scheduleFailureTestEnv struct {
	g          *WithT
	ctx        context.Context
	scheme     *runtime.Scheme
	cli        client.Client
	reconciler *BackupScheduleReconciler
	req        ctrl.Request
}

func newScheduleFailureTestEnv(t *testing.T, objects ...client.Object) *scheduleFailureTestEnv {
	g := NewWithT(t)
	ctx := context.Background()

	oldServiceAccount := viper.GetString(dptypes.CfgKeyWorkerServiceAccountName)
	oldClusterRole := viper.GetString(dptypes.CfgKeyWorkerClusterRoleName)
	viper.Set(dptypes.CfgKeyWorkerServiceAccountName, "worker")
	viper.Set(dptypes.CfgKeyWorkerClusterRoleName, "worker-role")
	t.Cleanup(func() {
		viper.Set(dptypes.CfgKeyWorkerServiceAccountName, oldServiceAccount)
		viper.Set(dptypes.CfgKeyWorkerClusterRoleName, oldClusterRole)
	})

	scheme := runtime.NewScheme()
	g.Expect(corev1.AddToScheme(scheme)).To(Succeed())
	g.Expect(rbacv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(kbappsv1.AddToScheme(scheme)).To(Succeed())
	g.Expect(dpv1alpha1.AddToScheme(scheme)).To(Succeed())
	g.Expect(opsv1alpha1.AddToScheme(scheme)).To(Succeed())

	cli := fake.NewClientBuilder().
		WithScheme(scheme).
		WithStatusSubresource(&dpv1alpha1.BackupSchedule{}, &dpv1alpha1.Backup{}).
		WithObjects(objects...).
		Build()
	reconciler := &BackupScheduleReconciler{
		Client:   cli,
		Scheme:   scheme,
		Recorder: record.NewFakeRecorder(10),
	}
	return &scheduleFailureTestEnv{
		g:          g,
		ctx:        ctx,
		scheme:     scheme,
		cli:        cli,
		reconciler: reconciler,
		req:        ctrl.Request{NamespacedName: client.ObjectKey{Namespace: "default", Name: "schedule"}},
	}
}

func scheduleFailureTestObjects(methods ...string) (*dpv1alpha1.ActionSet, *dpv1alpha1.BackupPolicy, *kbappsv1.Cluster, *dpv1alpha1.BackupSchedule) {
	const (
		namespace    = "default"
		policyName   = "policy"
		scheduleName = "schedule"
		clusterName  = "cluster"
	)
	actionSet := &dpv1alpha1.ActionSet{
		ObjectMeta: metav1.ObjectMeta{Name: "continuous-action"},
		Spec:       dpv1alpha1.ActionSetSpec{BackupType: dpv1alpha1.BackupTypeContinuous},
	}
	policy := &dpv1alpha1.BackupPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: policyName, Namespace: namespace},
		Status:     dpv1alpha1.BackupPolicyStatus{Phase: dpv1alpha1.AvailablePhase},
	}
	schedules := make([]dpv1alpha1.SchedulePolicy, 0, len(methods))
	for _, method := range methods {
		policy.Spec.BackupMethods = append(policy.Spec.BackupMethods,
			dpv1alpha1.BackupMethod{Name: method, ActionSetName: actionSet.Name})
		schedules = append(schedules, dpv1alpha1.SchedulePolicy{
			Name:           method,
			BackupMethod:   method,
			Enabled:        pointer.Bool(true),
			CronExpression: "0 0 * * *",
		})
	}
	cluster := &kbappsv1.Cluster{
		ObjectMeta: metav1.ObjectMeta{Name: clusterName, Namespace: namespace},
		Status:     kbappsv1.ClusterStatus{Phase: kbappsv1.RunningClusterPhase},
	}
	schedule := &dpv1alpha1.BackupSchedule{
		ObjectMeta: metav1.ObjectMeta{
			Name:      scheduleName,
			Namespace: namespace,
			UID:       "12345678",
		},
		Spec: dpv1alpha1.BackupScheduleSpec{
			BackupPolicyName: policyName,
			Schedules:        schedules,
		},
	}
	return actionSet, policy, cluster, schedule
}

func continuousBackupForSchedule(schedule *dpv1alpha1.BackupSchedule, method string) *dpv1alpha1.Backup {
	return &dpv1alpha1.Backup{
		ObjectMeta: metav1.ObjectMeta{
			Name:      dpbackup.GenerateCRNameByBackupSchedule(schedule, method),
			Namespace: schedule.Namespace,
			Labels: map[string]string{
				constant.AppInstanceLabelKey:   "cluster",
				dptypes.BackupScheduleLabelKey: schedule.Name,
				dptypes.BackupTypeLabelKey:     string(dpv1alpha1.BackupTypeContinuous),
			},
		},
		Spec: dpv1alpha1.BackupSpec{
			BackupPolicyName: schedule.Spec.BackupPolicyName,
			BackupMethod:     method,
		},
		Status: dpv1alpha1.BackupStatus{Phase: dpv1alpha1.BackupPhaseRunning},
	}
}

func reconfigureAnnotations(g *WithT, enable map[string][]opsv1alpha1.ParameterPair, lastApplied map[string]string) map[string]string {
	enableJSON, err := json.Marshal(map[string]map[string][]opsv1alpha1.ParameterPair{"enable": enable})
	g.Expect(err).ShouldNot(HaveOccurred())
	lastAppliedJSON, err := json.Marshal(lastApplied)
	g.Expect(err).ShouldNot(HaveOccurred())
	return map[string]string{
		dptypes.ReconfigureRefAnnotationKey:     string(enableJSON),
		dptypes.LastAppliedConfigsAnnotationKey: string(lastAppliedJSON),
	}
}

func paramsJSON(g *WithT, params []opsv1alpha1.ParameterPair) string {
	raw, err := json.Marshal(params)
	g.Expect(err).ShouldNot(HaveOccurred())
	return string(raw)
}

func scheduleOpsRequest(scheduleName, opsName, method string, phase opsv1alpha1.OpsPhase, params []opsv1alpha1.ParameterPair) *opsv1alpha1.OpsRequest {
	return &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{
			Name:      opsName,
			Namespace: "default",
			Labels: map[string]string{
				dptypes.BackupScheduleLabelKey: scheduleName,
				dptypes.BackupMethodLabelKey:   method,
			},
			CreationTimestamp: metav1.Now(),
		},
		Spec: opsv1alpha1.OpsRequestSpec{
			Type: opsv1alpha1.ReconfiguringType,
			SpecificOpsRequest: opsv1alpha1.SpecificOpsRequest{
				Reconfigures: []opsv1alpha1.Reconfigure{{Parameters: params}},
			},
		},
		Status: opsv1alpha1.OpsRequestStatus{Phase: phase},
	}
}

func TestBackupScheduleFailureIsolation(t *testing.T) {
	actionSet, policy, cluster, schedule := scheduleFailureTestObjects(continuousMethodA, continuousMethodB)
	g := NewWithT(t)
	params := []opsv1alpha1.ParameterPair{{Key: "param", Value: pointer.String("value")}}
	schedule.Annotations = reconfigureAnnotations(g,
		map[string][]opsv1alpha1.ParameterPair{
			continuousMethodA: params,
			continuousMethodB: params,
		},
		map[string]string{
			continuousMethodA: paramsJSON(g, params),
			continuousMethodB: paramsJSON(g, params),
		})
	failedOps := scheduleOpsRequest(schedule.Name, "schedule-enable-1", continuousMethodA, opsv1alpha1.OpsFailedPhase, params)
	backupA := continuousBackupForSchedule(schedule, continuousMethodA)
	backupB := continuousBackupForSchedule(schedule, continuousMethodB)

	env := newScheduleFailureTestEnv(t, actionSet, policy, cluster, schedule, failedOps, backupA, backupB)
	_, err := env.reconciler.Reconcile(env.ctx, env.req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule := &dpv1alpha1.BackupSchedule{}
	g.Expect(env.cli.Get(env.ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Phase).To(Equal(dpv1alpha1.BackupSchedulePhaseFailed))

	reqCtx := intctrlutil.RequestCtx{Ctx: env.ctx}
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).ShouldNot(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, env.cli)).To(Succeed())
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).To(MatchError(ContainSubstring(failedOps.Name)))

	g.Expect(storedSchedule.Status.Schedules).To(HaveKey(continuousMethodA))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodA].Phase).To(Equal(dpv1alpha1.ScheduleFailed))
	g.Expect(storedSchedule.Status.Schedules).To(HaveKey(continuousMethodB))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodB].Phase).To(Equal(dpv1alpha1.ScheduleRunning))

	// A shared failure is still reported for every method.
	sharedFailureSchedule := storedSchedule.DeepCopy()
	sharedFailureSchedule.Spec.Schedules[1].Name = sharedFailureSchedule.Spec.Schedules[0].Name
	g.Expect(env.cli.Update(env.ctx, sharedFailureSchedule)).To(Succeed())
	_, err = env.reconciler.Reconcile(env.ctx, env.req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule = &dpv1alpha1.BackupSchedule{}
	g.Expect(env.cli.Get(env.ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Phase).To(Equal(dpv1alpha1.BackupSchedulePhaseFailed))
	g.Expect(storedSchedule.Status.Schedules).To(BeEmpty())
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).ShouldNot(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, env.cli)).ShouldNot(Succeed())
}

func TestBackupScheduleRequeuePersistsPerScheduleStatus(t *testing.T) {
	actionSet, policy, cluster, schedule := scheduleFailureTestObjects(continuousMethodA, continuousMethodB)
	g := NewWithT(t)
	paramsB := []opsv1alpha1.ParameterPair{{Key: "param-b", Value: pointer.String("value-b")}}
	schedule.Annotations = reconfigureAnnotations(g,
		map[string][]opsv1alpha1.ParameterPair{continuousMethodB: paramsB},
		map[string]string{continuousMethodB: paramsJSON(g, paramsB)})
	schedule.Status = dpv1alpha1.BackupScheduleStatus{
		Phase: dpv1alpha1.BackupSchedulePhaseFailed,
		Schedules: map[string]dpv1alpha1.ScheduleStatus{
			continuousMethodA: {Phase: dpv1alpha1.ScheduleFailed, FailureReason: "stale failure"},
			continuousMethodB: {Phase: dpv1alpha1.ScheduleRunning},
		},
	}
	runningOps := scheduleOpsRequest(schedule.Name, "schedule-enable-2", continuousMethodB, opsv1alpha1.OpsRunningPhase, paramsB)
	backupA := continuousBackupForSchedule(schedule, continuousMethodA)
	backupB := continuousBackupForSchedule(schedule, continuousMethodB)

	env := newScheduleFailureTestEnv(t, actionSet, policy, cluster, schedule, runningOps, backupA, backupB)
	_, err := env.reconciler.Reconcile(env.ctx, env.req)
	g.Expect(err).ShouldNot(HaveOccurred())

	storedSchedule := &dpv1alpha1.BackupSchedule{}
	g.Expect(env.cli.Get(env.ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Schedules).To(HaveKey(continuousMethodA))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodA].Phase).To(Equal(dpv1alpha1.ScheduleRunning))
	g.Expect(storedSchedule.Status.Schedules).To(HaveKey(continuousMethodB))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodB].Phase).To(Equal(dpv1alpha1.ScheduleRunning))

	reqCtx := intctrlutil.RequestCtx{Ctx: env.ctx}
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).To(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, env.cli)).To(Succeed())
}

func TestBackupScheduleRequeueDoesNotHideOtherFailures(t *testing.T) {
	actionSet, policy, cluster, schedule := scheduleFailureTestObjects(continuousMethodA)
	g := NewWithT(t)
	schedule.Spec.Schedules = append(schedule.Spec.Schedules, dpv1alpha1.SchedulePolicy{
		Name:           "invalid-method",
		BackupMethod:   "missing-method",
		Enabled:        pointer.Bool(true),
		CronExpression: "0 0 * * *",
	})
	paramsA := []opsv1alpha1.ParameterPair{{Key: "param-a", Value: pointer.String("value-a")}}
	schedule.Annotations = reconfigureAnnotations(g,
		map[string][]opsv1alpha1.ParameterPair{continuousMethodA: paramsA},
		map[string]string{continuousMethodA: paramsJSON(g, paramsA)})
	runningOps := scheduleOpsRequest(schedule.Name, "schedule-enable-1", continuousMethodA, opsv1alpha1.OpsRunningPhase, paramsA)
	backupA := continuousBackupForSchedule(schedule, continuousMethodA)
	backupB := continuousBackupForSchedule(schedule, "missing-method")

	env := newScheduleFailureTestEnv(t, actionSet, policy, cluster, schedule, runningOps, backupA, backupB)
	_, err := env.reconciler.Reconcile(env.ctx, env.req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule := &dpv1alpha1.BackupSchedule{}
	g.Expect(env.cli.Get(env.ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Schedules[continuousMethodA].Phase).To(Equal(dpv1alpha1.ScheduleRunning))
	g.Expect(storedSchedule.Status.Schedules["invalid-method"].Phase).To(Equal(dpv1alpha1.ScheduleFailed))

	reqCtx := intctrlutil.RequestCtx{Ctx: env.ctx}
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).To(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, env.cli)).ShouldNot(Succeed())
}

func TestBackupScheduleMissingPolicyClearsPerScheduleStatus(t *testing.T) {
	actionSet, _, cluster, schedule := scheduleFailureTestObjects(continuousMethodA, continuousMethodB)
	g := NewWithT(t)
	schedule.Status = dpv1alpha1.BackupScheduleStatus{
		Phase: dpv1alpha1.BackupSchedulePhaseAvailable,
		Schedules: map[string]dpv1alpha1.ScheduleStatus{
			continuousMethodA: {Phase: dpv1alpha1.ScheduleRunning},
			continuousMethodB: {Phase: dpv1alpha1.ScheduleRunning},
		},
	}
	backupA := continuousBackupForSchedule(schedule, continuousMethodA)
	backupB := continuousBackupForSchedule(schedule, continuousMethodB)

	env := newScheduleFailureTestEnv(t, actionSet, cluster, schedule, backupA, backupB)
	_, err := env.reconciler.Reconcile(env.ctx, env.req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule := &dpv1alpha1.BackupSchedule{}
	g.Expect(env.cli.Get(env.ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Phase).To(Equal(dpv1alpha1.BackupSchedulePhaseFailed))
	g.Expect(storedSchedule.Status.Schedules).To(BeEmpty())

	reqCtx := intctrlutil.RequestCtx{Ctx: env.ctx}
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).ShouldNot(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, env.cli)).ShouldNot(Succeed())
}

func TestBackupScheduleValidationFailureIsolated(t *testing.T) {
	actionSet, policy, cluster, schedule := scheduleFailureTestObjects(continuousMethodA)
	g := NewWithT(t)
	schedule.Spec.Schedules = append(schedule.Spec.Schedules, dpv1alpha1.SchedulePolicy{
		Name:           "invalid-method",
		BackupMethod:   "missing-method",
		Enabled:        pointer.Bool(true),
		CronExpression: "0 0 * * *",
	})
	backupA := continuousBackupForSchedule(schedule, continuousMethodA)
	backupB := continuousBackupForSchedule(schedule, "missing-method")

	env := newScheduleFailureTestEnv(t, actionSet, policy, cluster, schedule, backupA, backupB)
	_, err := env.reconciler.Reconcile(env.ctx, env.req)
	g.Expect(err).Should(HaveOccurred())

	storedSchedule := &dpv1alpha1.BackupSchedule{}
	g.Expect(env.cli.Get(env.ctx, client.ObjectKeyFromObject(schedule), storedSchedule)).To(Succeed())
	g.Expect(storedSchedule.Status.Phase).To(Equal(dpv1alpha1.BackupSchedulePhaseFailed))
	g.Expect(storedSchedule.Status.Schedules[continuousMethodA].Phase).To(Equal(dpv1alpha1.ScheduleRunning))
	g.Expect(storedSchedule.Status.Schedules["invalid-method"].Phase).To(Equal(dpv1alpha1.ScheduleFailed))

	reqCtx := intctrlutil.RequestCtx{Ctx: env.ctx}
	g.Expect(validateContinuousBackup(backupA, reqCtx, env.cli)).To(Succeed())
	g.Expect(validateContinuousBackup(backupB, reqCtx, env.cli)).ShouldNot(Succeed())
}

func TestValidateContinuousBackupChecksAllSchedulesForMethod(t *testing.T) {
	actionSet, policy, cluster, schedule := scheduleFailureTestObjects(continuousMethodA)
	schedule.Spec.Schedules = append(schedule.Spec.Schedules, dpv1alpha1.SchedulePolicy{
		Name:           "second",
		BackupMethod:   continuousMethodA,
		Enabled:        pointer.Bool(true),
		CronExpression: "0 0 * * *",
	})
	schedule.Status = dpv1alpha1.BackupScheduleStatus{
		Phase: dpv1alpha1.BackupSchedulePhaseFailed,
		Schedules: map[string]dpv1alpha1.ScheduleStatus{
			continuousMethodA: {Phase: dpv1alpha1.ScheduleRunning},
			"second":          {Phase: dpv1alpha1.ScheduleFailed, FailureReason: "second schedule failed"},
		},
	}
	backup := continuousBackupForSchedule(schedule, continuousMethodA)
	env := newScheduleFailureTestEnv(t, actionSet, policy, cluster, schedule)

	reqCtx := intctrlutil.RequestCtx{Ctx: env.ctx}
	env.g.Expect(validateContinuousBackup(backup, reqCtx, env.cli)).To(MatchError(ContainSubstring("second schedule failed")))
}
