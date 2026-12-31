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
	"fmt"
	"maps"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"sigs.k8s.io/controller-runtime/pkg/client"

	dpv1alpha1 "github.com/apecloud/kubeblocks/apis/dataprotection/v1alpha1"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/types"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/utils"
	"github.com/apecloud/kubeblocks/pkg/dataprotection/utils/boolptr"
)

// ArchiveTarget describes an archive sharing its target's PVCs. A nil result
// leaves target selection and failure handling to the regular backup path.
type ArchiveTarget struct {
	Current   *corev1.Pod
	Stopping  bool
	Failed    bool
	sts       *appsv1.StatefulSet
	preferred labels.Selector
}

// Prefers reports whether the selected Pod outranks the current fallback.
func (a *ArchiveTarget) Prefers(pod *corev1.Pod) bool {
	return a.Current != nil && a.preferred != nil && a.Current.Name != pod.Name && a.preferred.Matches(labels.Set(pod.Labels))
}

// Stop scales down the StatefulSet observed during target validation.
func (a *ArchiveTarget) Stop(r *Request) error {
	a.Stopping = true
	a.Failed = archiveWorkerFailed(r.Backup, a.sts, "")
	return stopBackupStatefulSet(r.Ctx, r.Client, a.sts)
}

// HasArchiveTargetPVC restricts target Pod notifications to continuous workers
// that actually use data claims. The repository PVC alone is not a target claim.
// On readiness loss, failedTarget limits the check to the failed worker of that Pod.
func HasArchiveTargetPVC(ctx context.Context, cli client.Client, backup *dpv1alpha1.Backup, failedTarget string) (bool, error) {
	method := backup.Status.BackupMethod
	if method == nil || method.TargetVolumes == nil {
		return false, nil
	}
	targets := backup.Status.Targets
	if backup.Status.Target != nil {
		targets = []dpv1alpha1.BackupStatusTarget{*backup.Status.Target}
	}
	for i := range targets {
		target := &targets[i]
		if target.PodSelector == nil || target.PodSelector.Strategy != dpv1alpha1.PodSelectionStrategyAny {
			continue
		}
		sts := &appsv1.StatefulSet{}
		key := client.ObjectKey{Namespace: backup.Namespace, Name: GenerateBackupStatefulSetName(backup, target.Name, BackupDataJobNamePrefix)}
		exists, err := intctrlutil.CheckResourceExists(ctx, cli, key, sts)
		if err != nil {
			return false, err
		}
		if !exists || !metav1.IsControlledBy(sts, backup) {
			continue
		}
		if failedTarget != "" && !archiveWorkerFailed(backup, sts, failedTarget) {
			continue
		}
		if len(targetClaims(&corev1.Pod{Spec: sts.Spec.Template.Spec}, method.TargetVolumes)) > 0 {
			return true, nil
		}
	}
	return false, nil
}

func archiveWorkerFailed(backup *dpv1alpha1.Backup, sts *appsv1.StatefulSet, targetPod string) bool {
	for _, act := range backup.Status.Actions {
		ref := act.ObjectRef
		if act.ActionType == dpv1alpha1.ActionTypeStatefulSet && act.Phase == dpv1alpha1.ActionPhaseFailed &&
			(targetPod == "" || act.TargetPodName == targetPod) &&
			ref != nil && ref.Name == sts.Name && (ref.UID == "" || ref.UID == sts.UID) {
			return true
		}
	}
	return false
}

// ReconcileArchiveTarget releases stale data volumes before a replacement
// target is selected. Updating the template alone can leave an unready worker
// blocking its own StatefulSet rollout.
func (r *Request) ReconcileArchiveTarget(target *dpv1alpha1.BackupTarget) (*ArchiveTarget, error) {
	volumes := r.BackupMethod.TargetVolumes
	if target.PodSelector == nil || target.PodSelector.Strategy != dpv1alpha1.PodSelectionStrategyAny ||
		volumes == nil || (len(volumes.Volumes) == 0 && len(volumes.VolumeMounts) == 0) ||
		!r.backupActionSetExists() ||
		r.ActionSet.Spec.Backup.BackupData == nil ||
		!boolptr.IsSetToTrue(r.ActionSet.Spec.Backup.BackupData.RunOnTargetPodNode) {
		return nil, nil
	}
	key := client.ObjectKey{Namespace: r.Namespace, Name: GenerateBackupStatefulSetName(r.Backup, target.Name, BackupDataJobNamePrefix)}
	archive := &ArchiveTarget{}
	sts := &appsv1.StatefulSet{}
	if exists, err := intctrlutil.CheckResourceExists(r.Ctx, r.Client, key, sts); err != nil || !exists {
		return archive, err
	}
	if !metav1.IsControlledBy(sts, r.Backup) {
		return nil, fmt.Errorf("StatefulSet %s is not owned by backup %s", key, r.Name)
	}
	key.Name += "-0"
	worker := &corev1.Pod{}
	exists, err := intctrlutil.CheckResourceExists(r.Ctx, r.Client, key, worker)
	if err != nil {
		return nil, err
	}
	if exists && !metav1.IsControlledBy(worker, sts) {
		return nil, fmt.Errorf("archive Pod %s is not owned by StatefulSet %s", key, sts.Name)
	}
	if !exists {
		// The controller may recreate a missing worker from its old template.
		worker.Spec = sts.Spec.Template.Spec
	}
	claims := targetClaims(worker, volumes)
	if len(claims) == 0 {
		return nil, nil
	}
	archive.sts = sts
	if sts.Spec.Replicas != nil && *sts.Spec.Replicas == 0 {
		archive.Stopping = exists || sts.Status.Replicas > 0
		archive.Failed = archive.Stopping && archiveWorkerFailed(r.Backup, sts, "")
		return archive, nil
	}
	current, err := r.archiveTargetPod(worker, target.PodSelector, claims, archive)
	if err != nil {
		return nil, err
	}
	// Keep a valid Ready template target while the worker is being created.
	if current == nil || (!exists && !intctrlutil.IsPodReady(current)) {
		return archive, archive.Stop(r)
	}
	archive.Current = current
	return archive, nil
}

// Only compare the target's volume names and claims, excluding the backup repository.
func targetClaims(pod *corev1.Pod, volumes *dpv1alpha1.TargetVolumeInfo) map[string]string {
	claims := map[string]string{}
	for _, v := range getVolumesByVolumeInfo(pod, volumes) {
		if v.PersistentVolumeClaim != nil {
			claims[v.Name] = v.PersistentVolumeClaim.ClaimName
		}
	}
	return claims
}

func (r *Request) archiveTargetPod(worker *corev1.Pod, selector *dpv1alpha1.PodSelector, claims map[string]string, archive *ArchiveTarget) (*corev1.Pod, error) {
	container := intctrlutil.GetPodContainer(worker, BackupDataContainerName)
	if container == nil {
		return nil, fmt.Errorf("missing archive container %s", BackupDataContainerName)
	}
	name := utils.CovertEnvToMap(container.Env)[types.DPTargetPodName]
	if name == "" {
		return nil, fmt.Errorf("missing archive target %s", types.DPTargetPodName)
	}
	pod := &corev1.Pod{}
	key := client.ObjectKey{Namespace: r.Namespace, Name: name}
	if exists, err := intctrlutil.CheckResourceExists(r.Ctx, r.Client, key, pod); err != nil || !exists {
		return nil, err
	}
	// A worker may still be waiting to be scheduled on its target's node.
	node := worker.Spec.NodeName
	if node == "" {
		node = worker.Spec.NodeSelector[corev1.LabelHostname]
	}
	if !pod.DeletionTimestamp.IsZero() || pod.Status.Phase == corev1.PodFailed || pod.Status.Phase == corev1.PodSucceeded ||
		pod.Spec.NodeName != node || !maps.Equal(claims, targetClaims(pod, r.BackupMethod.TargetVolumes)) {
		return nil, nil
	}
	primary, err := metav1.LabelSelectorAsSelector(selector.LabelSelector)
	if err != nil {
		return nil, err
	}
	if primary.Matches(labels.Set(pod.Labels)) {
		return pod, nil
	}
	fallback, err := metav1.LabelSelectorAsSelector(selector.FallbackLabelSelector)
	if err != nil || !fallback.Matches(labels.Set(pod.Labels)) {
		return nil, err
	}
	// GetTargetPods will select the best Ready candidate after repository validation.
	archive.preferred = primary
	return pod, nil
}
