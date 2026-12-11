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

package component

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

const (
	memberJoinFailureFingerprintAnnotationKey  = "apps.kubeblocks.io/member-join-failure-fingerprint"
	memberLeaveFailureFingerprintAnnotationKey = "apps.kubeblocks.io/member-leave-failure-fingerprint"
)

type componentWorkloadOps struct {
	transCtx       *componentTransformContext
	cli            client.Client
	apiReader      client.Reader
	component      *appsv1.Component
	synthesizeComp *component.SynthesizedComponent
	dag            *graph.DAG

	// runningITS is a snapshot of the InstanceSet that is already running
	runningITS *workloads.InstanceSet
	// protoITS is the InstanceSet object that is rebuilt from scratch during each reconcile process
	protoITS              *workloads.InstanceSet
	desiredCompPodNameSet sets.Set[string]
	runningItsPodNameSet  sets.Set[string]
}

func newComponentWorkloadOps(transCtx *componentTransformContext,
	cli client.Client,
	synthesizedComp *component.SynthesizedComponent,
	comp *appsv1.Component,
	runningITS *workloads.InstanceSet,
	protoITS *workloads.InstanceSet,
	dag *graph.DAG) (*componentWorkloadOps, error) {
	runningITSPodNames, err := component.GetCurrentPodNamesByITS(runningITS)
	if err != nil {
		return nil, err
	}
	protoITSPodNames, err := component.GetDesiredPodNamesByITS(runningITS, protoITS)
	if err != nil {
		return nil, err
	}
	return &componentWorkloadOps{
		transCtx:              transCtx,
		cli:                   cli,
		component:             comp,
		synthesizeComp:        synthesizedComp,
		runningITS:            runningITS,
		protoITS:              protoITS,
		dag:                   dag,
		desiredCompPodNameSet: sets.New(protoITSPodNames...),
		runningItsPodNameSet:  sets.New(runningITSPodNames...),
	}, nil
}

func (r *componentWorkloadOps) horizontalScale() error {
	var (
		in  = r.runningItsPodNameSet.Difference(r.desiredCompPodNameSet)
		out = r.desiredCompPodNameSet.Difference(r.runningItsPodNameSet)
	)
	if in.Len() == 0 && out.Len() == 0 {
		return r.postHorizontalScale() // TODO: how about consecutive horizontal scales?
	}

	if in.Len() > 0 {
		if err := r.scaleIn(); err != nil {
			return err
		}
	}

	if out.Len() > 0 {
		if err := r.scaleOut(); err != nil {
			return err
		}
	}

	r.transCtx.EventRecorder.Eventf(r.component,
		corev1.EventTypeNormal,
		"HorizontalScale",
		"start horizontal scale component %s of cluster %s from %d to %d",
		r.synthesizeComp.Name, r.synthesizeComp.ClusterName, int(*r.runningITS.Spec.Replicas), r.synthesizeComp.Replicas)

	return nil
}

func (r *componentWorkloadOps) scaleIn() error {
	if r.synthesizeComp.Replicas == 0 && len(r.synthesizeComp.VolumeClaimTemplates) > 0 {
		if r.synthesizeComp.PVCRetentionPolicy.WhenScaled != appsv1.RetainPersistentVolumeClaimRetentionPolicyType {
			return fmt.Errorf("when intending to scale-in to 0, only the \"Retain\" option is supported for the PVC retention policy")
		}
	}

	deleteReplicas := r.runningItsPodNameSet.Difference(r.desiredCompPodNameSet).UnsortedList()
	joinedReplicas := make([]string, 0)
	err := component.DeleteReplicasStatus(r.protoITS, deleteReplicas, func(s component.ReplicaStatus) {
		// has no member join defined or has joined successfully
		if needsMemberLeave(s) {
			joinedReplicas = append(joinedReplicas, s.Name)
		}
	})
	if err != nil {
		return err
	}

	// TODO: check the component definition to determine whether we need to call leave member before deleting replicas.
	if err := r.leaveMember4ScaleIn(deleteReplicas, joinedReplicas); err != nil {
		r.transCtx.Logger.Error(err, "leave member at scale-in error")
		return err
	}
	return nil
}

func needsMemberLeave(s component.ReplicaStatus) bool {
	return s.Provisioned && ptr.Deref(s.MemberJoined, true) && !ptr.Deref(s.MemberLeft, false)
}

func (r *componentWorkloadOps) leaveMember4ScaleIn(deleteReplicas, joinedReplicas []string) error {
	pods, err := component.ListOwnedInstances(r.transCtx.Context, r.cli,
		r.component, r.runningITS, r.protoITS)
	if err != nil {
		return err
	}

	joinedReplicasSet := sets.New(joinedReplicas...).Intersection(sets.New(deleteReplicas...))
	actions := r.synthesizeComp.LifecycleActions.ComponentLifecycleActions
	hasMemberLeaveDefined := actions != nil && actions.MemberLeave != nil
	if actions != nil && (actions.MemberLeave.Defined() || actions.Switchover.Defined()) {
		if err := r.recheckMemberCandidates(pods, joinedReplicasSet, nil, needsMemberLeave); err != nil {
			return err
		}
	}
	r.transCtx.Logger.Info("leave member at scaling-in", "delete replicas", deleteReplicas,
		"joined replicas", joinedReplicas, "has member-leave action defined", hasMemberLeaveDefined)

	leaveErrors := make([]error, 0)
	for _, pod := range pods {
		if !joinedReplicasSet.Has(pod.Name) {
			continue
		}
		joinedReplicasSet.Delete(pod.Name)
		if err := r.leaveMemberForPod(pod, pods); err != nil {
			leaveErrors = append(leaveErrors, err)
		} else if hasMemberLeaveDefined {
			// A successful patch can also reveal that another candidate already left.
			if err := retainMemberCandidates(joinedReplicasSet, r.runningITS, needsMemberLeave); err != nil {
				return err
			}
		}
	}

	if hasMemberLeaveDefined && len(joinedReplicasSet) > 0 {
		leaveErrors = append(leaveErrors,
			fmt.Errorf("some replicas have joined but not leaved since the Pod object is not exist: %v", sets.List(joinedReplicasSet)))
	}
	if len(leaveErrors) > 0 {
		return intctrlutil.NewRequeueError(time.Second, fmt.Sprintf("%v", leaveErrors))
	}
	return nil
}

func (r *componentWorkloadOps) leaveMemberForPod(pod *corev1.Pod, pods []*corev1.Pod) error {
	var (
		synthesizedComp  = r.synthesizeComp
		lifecycleActions = synthesizedComp.LifecycleActions
	)

	switchover := func(lfa lifecycle.Lifecycle, pod *corev1.Pod) error {
		if lifecycleActions.Switchover == nil {
			return nil
		}
		err := lfa.Switchover(r.transCtx.Context, r.cli, nil, "")
		if err == nil {
			r.transCtx.Logger.Info("succeed to call switchover action", "pod", pod.Name)
		} else if !errors.Is(err, lifecycle.ErrActionNotDefined) {
			r.transCtx.Logger.Info("failed to call switchover action, ignore it", "pod", pod.Name, "error", err)
		}
		return nil
	}

	leaveMember := func(lfa lifecycle.Lifecycle, pod *corev1.Pod) error {
		if lifecycleActions.MemberLeave == nil {
			return nil
		}
		err := lfa.MemberLeave(r.transCtx.Context, r.cli, nil)
		if err != nil {
			if errors.Is(err, lifecycle.ErrActionNotDefined) {
				r.clearMemberActionFailureFingerprint(pod, memberLeaveFailureFingerprintAnnotationKey)
				return nil
			}
			r.reportMemberActionFailure(pod, memberLeaveFailureFingerprintAnnotationKey,
				memberLeaveFailedEventReason, "memberLeave", fmt.Errorf("pod %s: %w", pod.Name, err))
			return err
		}
		r.clearMemberActionFailureFingerprint(pod, memberLeaveFailureFingerprintAnnotationKey)
		r.transCtx.Logger.Info("succeed to call leave member action", "pod", pod.Name)
		// scaleIn already removed the entries from protoITS for the pending spec update.
		if err := r.persistMemberStatus(pod.Name, nil, func(s *component.ReplicaStatus) bool {
			if ptr.Deref(s.MemberLeft, false) {
				return false
			}
			s.MemberLeft = ptr.To(true)
			return true
		}); err != nil {
			return fmt.Errorf("persist memberLeft for pod %s: %w", pod.Name, err)
		}
		return nil
	}

	if lifecycleActions.ComponentLifecycleActions == nil ||
		(lifecycleActions.Switchover == nil && lifecycleActions.MemberLeave == nil) {
		return nil
	}

	lfa, err := lifecycle.New(synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name,
		lifecycleActions.ComponentLifecycleActions, synthesizedComp.TemplateVars, pod, pods)
	if err != nil {
		return err
	}

	if err = switchover(lfa, pod); err != nil {
		return err
	}
	if err = leaveMember(lfa, pod); err != nil {
		return err
	}
	return nil
}

func (r *componentWorkloadOps) scaleOut() error {
	if err := r.buildDataReplicationTask(); err != nil {
		return err
	}

	// replicas to be created
	newReplicas := r.desiredCompPodNameSet.Difference(r.runningItsPodNameSet).UnsortedList()
	hasMemberJoinDefined, hasDataActionDefined := hasMemberJoinNDataActionDefined(r.synthesizeComp.LifecycleActions.ComponentLifecycleActions)
	return component.NewReplicasStatus(r.protoITS, newReplicas, hasMemberJoinDefined, hasDataActionDefined)
}

func (r *componentWorkloadOps) buildDataReplicationTask() error {
	_, hasDataActionDefined := hasMemberJoinNDataActionDefined(r.synthesizeComp.LifecycleActions.ComponentLifecycleActions)
	if !hasDataActionDefined {
		return nil
	}

	// replicas to be provisioned
	newReplicas := r.desiredCompPodNameSet.Difference(r.runningItsPodNameSet).UnsortedList()
	// replicas in provisioning that the data has not been loaded
	provisioningReplicas, err := component.GetReplicasStatusFunc(r.protoITS, func(s component.ReplicaStatus) bool {
		return s.DataLoaded != nil && !*s.DataLoaded
	})
	if err != nil {
		return err
	}

	if len(newReplicas) == 0 && len(provisioningReplicas) == 0 {
		return nil
	}

	// the source replica
	source, err := r.sourceReplica(r.synthesizeComp.LifecycleActions.DataDump, provisioningReplicas)
	if err != nil {
		return err
	}

	replicas := append(slices.Clone(newReplicas), provisioningReplicas...)
	parameters, err := component.NewReplicaTask(r.synthesizeComp.FullCompName, r.synthesizeComp.Generation, source, replicas)
	if err != nil {
		return err
	}
	// apply the updated env to the env CM
	transCtx := &componentTransformContext{
		Context:             r.transCtx.Context,
		Client:              model.NewGraphClient(r.cli),
		SynthesizeComponent: r.synthesizeComp,
		Component:           r.component,
	}
	return createOrUpdateEnvConfigMap(transCtx, r.dag, nil, parameters)
}

func (r *componentWorkloadOps) sourceReplica(dataDump *appsv1.Action, provisioningReplicas []string) (*corev1.Pod, error) {
	pods, err := component.ListOwnedInstances(r.transCtx.Context, r.cli,
		r.component, r.runningITS, r.protoITS)
	if err != nil {
		return nil, err
	}
	if len(provisioningReplicas) > 0 {
		// exclude provisioning replicas
		pods = slices.DeleteFunc(pods, func(pod *corev1.Pod) bool {
			return slices.Contains(provisioningReplicas, pod.Name)
		})
	}
	if len(pods) > 0 {
		if len(dataDump.TargetPodSelector) == 0 && (dataDump.Exec == nil || len(dataDump.Exec.TargetPodSelector) == 0) {
			dataDump.TargetPodSelector = appsv1.AnyReplica
		}
		// TODO: idempotence for provisioning replicas
		pods, err = lifecycle.SelectTargetPods(pods, nil, dataDump)
		if err != nil {
			return nil, err
		}
		if len(pods) > 0 {
			return pods[0], nil
		}
	}
	return nil, fmt.Errorf("no available pod to dump data")
}

func (r *componentWorkloadOps) postHorizontalScale() error {
	if err := r.postScaleOut(); err != nil {
		return err
	}
	return nil
}

func (r *componentWorkloadOps) postScaleOut() error {
	if err := r.buildDataReplicationTask(); err != nil {
		return err
	}
	if err := r.joinMember4ScaleOut(); err != nil {
		return err
	}
	return nil
}

func needsMemberJoin(s component.ReplicaStatus) bool {
	return s.MemberJoined != nil && !*s.MemberJoined
}

func markMemberJoined(s *component.ReplicaStatus) bool {
	if s.Provisioned && ptr.Deref(s.MemberJoined, false) {
		return false
	}
	s.Provisioned = true
	s.MemberJoined = ptr.To(true)
	return true
}

func (r *componentWorkloadOps) joinMember4ScaleOut() error {
	notJoined, err := component.GetReplicasStatusFunc(r.protoITS, needsMemberJoin)
	if err != nil || len(notJoined) == 0 {
		return err
	}
	pods, err := component.ListOwnedInstances(r.transCtx.Context, r.cli,
		r.component, r.runningITS, r.protoITS)
	if err != nil {
		return err
	}

	candidates := sets.New(notJoined...)
	actions := r.synthesizeComp.LifecycleActions.ComponentLifecycleActions
	if actions != nil && actions.MemberJoin.Defined() {
		if err := r.recheckMemberCandidates(pods, candidates, r.protoITS, needsMemberJoin); err != nil {
			return err
		}
	}

	var joinErrors []error
	var unpersisted []string
	for _, pod := range pods {
		if !candidates.Has(pod.Name) {
			continue
		}
		// Only the annotation delta is retried after a conflict.
		if err := r.joinMemberForPod(pod, pods); err != nil {
			joinErrors = append(joinErrors, fmt.Errorf("pod %s: %w", pod.Name, err))
			continue
		}
		if err := r.persistMemberStatus(pod.Name, r.protoITS, markMemberJoined); err != nil {
			r.transCtx.Logger.Error(err, "failed to persist memberJoined", "pod", pod.Name)
			joinErrors = append(joinErrors, fmt.Errorf("persist memberJoined for pod %s: %w", pod.Name, err))
			unpersisted = append(unpersisted, pod.Name)
			continue
		}
		if err := retainMemberCandidates(candidates, r.runningITS, needsMemberJoin); err != nil {
			return err
		}
	}

	// Keep the persistence diagnostic distinct from waiting for a Pod to join.
	// Apply these in-memory marks after the last sync, which could otherwise undo them.
	if len(unpersisted) > 0 {
		if err := component.UpdateReplicasStatusFunc(r.protoITS, func(s *component.ReplicasStatus) error {
			for _, name := range unpersisted {
				if replica := s.Find(name); replica != nil {
					markMemberJoined(replica)
				}
			}
			return nil
		}); err != nil {
			return err
		}
	}
	notJoined, err = component.GetReplicasStatusFunc(r.protoITS, needsMemberJoin)
	if err != nil {
		return err
	}
	if len(notJoined) > 0 {
		joinErrors = append(joinErrors, fmt.Errorf("some replicas have not joined: %v", notJoined))
	}
	if len(joinErrors) > 0 {
		return intctrlutil.NewRequeueError(time.Second, fmt.Sprintf("%v", joinErrors))
	}
	return nil
}

// recheckMemberCandidates reads through the API server once before issuing any external
// actions. A cache snapshot may predate the preceding reconcile's successful patch.
func (r *componentWorkloadOps) recheckMemberCandidates(pods []*corev1.Pod, candidates sets.Set[string],
	proto *workloads.InstanceSet, eligible func(component.ReplicaStatus) bool) error {
	if r.apiReader == nil || !slices.ContainsFunc(pods, func(pod *corev1.Pod) bool { return candidates.Has(pod.Name) }) {
		return nil
	}
	latest := &workloads.InstanceSet{}
	if err := r.apiReader.Get(r.transCtx.Context, client.ObjectKeyFromObject(r.runningITS), latest); err != nil {
		return err
	}
	if err := syncReplicasStatusAfterPatch(r.runningITS, proto, component.ReplicasStatusPatchResult{LatestITS: latest}); err != nil {
		return err
	}
	return retainMemberCandidates(candidates, latest, eligible)
}

func retainMemberCandidates(candidates sets.Set[string], latest *workloads.InstanceSet, eligible func(component.ReplicaStatus) bool) error {
	names, err := component.GetReplicasStatusFunc(latest, eligible)
	if err != nil {
		return err
	}
	stillEligible := sets.New(names...)
	for name := range candidates {
		if !stillEligible.Has(name) {
			candidates.Delete(name)
		}
	}
	return nil
}

func (r *componentWorkloadOps) persistMemberStatus(name string, proto *workloads.InstanceSet, mark func(*component.ReplicaStatus) bool) error {
	result, err := component.PatchReplicasStatusFunc(r.transCtx.Context, r.cli, r.apiReader,
		client.ObjectKeyFromObject(r.runningITS), func(s *component.ReplicasStatus) (bool, error) {
			replica := s.Find(name)
			if replica == nil {
				return false, nil // removed while the action was running
			}
			return mark(replica), nil
		})
	if err != nil {
		return err
	}
	return syncReplicasStatusAfterPatch(r.runningITS, proto, result)
}

func syncReplicasStatusAfterPatch(running, proto *workloads.InstanceSet, result component.ReplicasStatusPatchResult) error {
	oldRunningRV := running.ResourceVersion
	if proto != nil {
		before, err := component.GetReplicasStatus(running)
		if err != nil {
			return err
		}
		latest, err := component.GetReplicasStatus(result.LatestITS)
		if err != nil {
			return err
		}
		persistedNames := sets.New[string]()
		for _, s := range before.Status {
			persistedNames.Insert(s.Name)
		}
		if err := component.UpdateReplicasStatusFunc(proto, func(local *component.ReplicasStatus) error {
			provisioned := make(map[string]bool, len(local.Status))
			for _, s := range local.Status {
				provisioned[s.Name] = s.Provisioned
			}
			merged := latest.Status
			for i := range merged {
				name := merged[i].Name
				merged[i].Provisioned = merged[i].Provisioned || provisioned[name]
				persistedNames.Insert(name)
			}
			for _, s := range local.Status {
				// An entry absent from latest survives only if created locally this round.
				if !persistedNames.Has(s.Name) {
					merged = append(merged, s)
				}
			}
			local.Status = merged
			return nil
		}); err != nil {
			return err
		}
	}
	component.BuildReplicasStatus(result.LatestITS, running)
	// Only our own write can advance the RV of the full object used by the DAG.
	if result.Patched && result.BaseRV != "" && result.BaseRV == oldRunningRV {
		running.ResourceVersion = result.LatestITS.ResourceVersion
	}
	return nil
}

func (r *componentWorkloadOps) joinMemberForPod(pod *corev1.Pod, pods []*corev1.Pod) error {
	synthesizedComp := r.synthesizeComp
	actions := synthesizedComp.LifecycleActions.ComponentLifecycleActions
	if actions == nil {
		r.clearMemberActionFailureFingerprint(pod, memberJoinFailureFingerprintAnnotationKey)
		return nil
	}
	lfa, err := lifecycle.New(synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name,
		actions, synthesizedComp.TemplateVars, pod, pods)
	if err != nil {
		return err
	}
	if err = lfa.MemberJoin(r.transCtx.Context, r.cli, nil); err != nil {
		if !errors.Is(err, lifecycle.ErrActionNotDefined) {
			r.reportMemberActionFailure(pod, memberJoinFailureFingerprintAnnotationKey,
				memberJoinFailedEventReason, "memberJoin", fmt.Errorf("pod %s: %w", pod.Name, err))
			return err
		}
	}
	r.clearMemberActionFailureFingerprint(pod, memberJoinFailureFingerprintAnnotationKey)
	r.transCtx.Logger.Info("succeed to join member for pod", "pod", pod.Name)
	return nil
}

func (r *componentWorkloadOps) reportMemberActionFailure(pod *corev1.Pod, annotationKey, reason, action string, actionErr error) {
	if !lifecycle.IsActionFailure(actionErr) {
		r.clearMemberActionFailureFingerprint(pod, annotationKey)
		return
	}
	if r.transCtx.EventRecorder == nil {
		return
	}

	fingerprint := fmt.Sprintf("%x", sha256.Sum256([]byte(actionErr.Error())))
	if pod.Annotations[annotationKey] == fingerprint {
		return
	}

	emitLifecycleActionFailureEvent(r.transCtx, reason, action, actionErr)
	r.setMemberActionFailureFingerprint(pod, annotationKey, fingerprint)
}

func (r *componentWorkloadOps) clearMemberActionFailureFingerprint(pod *corev1.Pod, annotationKey string) {
	if pod.Annotations == nil || pod.Annotations[annotationKey] == "" {
		return
	}
	r.setMemberActionFailureFingerprint(pod, annotationKey, "")
}

func (r *componentWorkloadOps) setMemberActionFailureFingerprint(pod *corev1.Pod, annotationKey, fingerprint string) {
	graphCli, ok := r.transCtx.Client.(model.GraphClient)
	if !ok {
		r.transCtx.Logger.V(1).Info("failed to persist lifecycle action event fingerprint", "pod", pod.Name)
		return
	}

	podCopy := pod.DeepCopy()
	if podCopy.Annotations == nil {
		podCopy.Annotations = map[string]string{}
	}
	if fingerprint == "" {
		delete(podCopy.Annotations, annotationKey)
	} else {
		podCopy.Annotations[annotationKey] = fingerprint
	}
	graphCli.Patch(r.dag, pod, podCopy, &model.ReplaceIfExistingOption{})
}
