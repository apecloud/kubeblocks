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
	"github.com/apecloud/kubeblocks/pkg/constant"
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
	previous, err := lifecycle.LoadSwitchovers(r.component)
	if err != nil {
		return err
	}
	if in.Len() > 0 || len(previous) > 0 {
		if err := r.scaleIn(in, previous); err != nil {
			return err
		}
	}
	if in.Len() == 0 && out.Len() == 0 {
		return r.postHorizontalScale() // TODO: how about consecutive horizontal scales?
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

func (r *componentWorkloadOps) scaleIn(in sets.Set[string], previous lifecycle.Switchovers) error {
	if in.Len() == 0 {
		return r.leaveMember4ScaleIn(nil, previous)
	}
	if r.synthesizeComp.Replicas == 0 && len(r.synthesizeComp.VolumeClaimTemplates) > 0 {
		if r.synthesizeComp.PVCRetentionPolicy.WhenScaled != appsv1.RetainPersistentVolumeClaimRetentionPolicyType {
			return fmt.Errorf("when intending to scale-in to 0, only the \"Retain\" option is supported for the PVC retention policy")
		}
	}

	joinedReplicas := sets.New[string]()
	err := component.DeleteReplicasStatus(r.protoITS, in.UnsortedList(), func(s component.ReplicaStatus) {
		// has no member join defined or has joined successfully
		if s.Provisioned && (s.MemberJoined == nil || *s.MemberJoined) {
			joinedReplicas.Insert(s.Name)
		}
	})
	if err != nil {
		return err
	}

	// TODO: check the component definition to determine whether we need to call leave member before deleting replicas.
	return r.leaveMember4ScaleIn(joinedReplicas, previous)
}

// Persist only the Component metadata while waiting. The desired InstanceSet
// already excludes the departing replicas and must not be published yet.
func (r *componentWorkloadOps) saveSwitchovers(calls lifecycle.Switchovers) error {
	changed, err := calls.Save(r.component)
	if err != nil || !changed {
		return err
	}
	cli := r.transCtx.Client.(model.GraphClient)
	cli.Update(r.dag, r.transCtx.ComponentOrig, r.component)
	return intctrlutil.NewRequeueError(time.Second, "persisting switchover targets")
}

func (r *componentWorkloadOps) leaveMember4ScaleIn(joined sets.Set[string], previous lifecycle.Switchovers) error {
	actions := r.synthesizeComp.LifecycleActions.ComponentLifecycleActions
	if actions == nil || (actions.Switchover == nil && actions.MemberLeave == nil) {
		return r.saveSwitchovers(nil)
	}
	pods, err := component.ListOwnedInstances(r.transCtx.Context, r.cli,
		r.component, r.runningITS, r.protoITS)
	if err != nil {
		return err
	}

	calls := lifecycle.Switchovers{}
	// Membership follows the replica name, even after Pod replacement.
	for uid, saved := range previous {
		if saved == nil || saved.Name == "" {
			continue
		}
		if joined.Has(saved.Name) {
			joined.Delete(saved.Name)
			calls[uid] = saved
			continue
		}
		if !r.desiredCompPodNameSet.Has(saved.Name) || !r.runningItsPodNameSet.Has(saved.Name) ||
			!actions.MemberLeave.Defined() || !actions.MemberJoin.Defined() {
			continue
		}
		// Scale-in was cancelled. Persist each rejoin before trying another.
		idx := slices.IndexFunc(pods, func(p *corev1.Pod) bool { return p.Name == saved.Name })
		if idx < 0 || !intctrlutil.IsPodReady(pods[idx]) {
			return intctrlutil.NewRequeueError(time.Second, "waiting to rejoin "+saved.Name)
		}
		if err := r.joinMemberForPod(pods[idx], pods); err != nil {
			return intctrlutil.NewRequeueError(time.Second, err.Error())
		}
		delete(previous, uid)
		return r.saveSwitchovers(previous)
	}

	retainedRoles := sets.New[string]()
	var departing, unstarted []*corev1.Pod
	for _, pod := range pods {
		if !joined.Has(pod.Name) {
			if role := pod.Labels[constant.RoleLabelKey]; role != "" && r.desiredCompPodNameSet.Has(pod.Name) {
				retainedRoles.Insert(role)
			}
			continue
		}
		joined.Delete(pod.Name)
		if saved := previous[pod.UID]; saved != nil && actions.Switchover.Defined() {
			calls[pod.UID] = saved
			if len(saved.Pods) > 0 {
				departing = append([]*corev1.Pod{pod}, departing...)
			} else {
				departing = append(departing, pod)
			}
		} else {
			unstarted = append(unstarted, pod)
		}
	}

	if len(calls) < len(previous) {
		return r.saveSwitchovers(calls)
	}
	// Resume the active call and recheck completed members before a new
	// call can suspend the batch, regardless of Pod list order.
	departing = append(departing, unstarted...)
	err = r.leaveMembers(departing, pods, calls)
	if actions.MemberLeave == nil && len(previous) > 0 && len(retainedRoles) > 0 {
		// Only completed calls and calls started from this Pod list reflect
		// the current batch. A pending query can still carry a former role.
		handledRoles := sets.New[string]()
		for uid, call := range calls {
			if len(call.Pods) == 0 || previous[uid] == nil {
				handledRoles.Insert(call.Role)
			}
		}
		for _, pod := range departing {
			call := calls[pod.UID]
			if call == nil || len(call.Pods) != 0 {
				continue
			}
			role := pod.Labels[constant.RoleLabelKey]
			// Once a role has moved to a retained Pod, retire it even if
			// the old holder is still waiting for its next role label.
			if retainedRoles.Has(call.Role) && (role == "" || handledRoles.Has(role)) {
				call.Role = role
			}
		}
	}
	if err == nil && actions.MemberLeave != nil && len(joined) > 0 {
		err = intctrlutil.NewRequeueError(time.Second, fmt.Sprintf("waiting for joined replicas to leave: %v", sets.List(joined)))
	}
	// Persist the last departure too, before the InstanceSet update can conflict.
	if len(previous) > 0 || errors.Is(err, lifecycle.ErrActionInProgress) {
		if saveErr := r.saveSwitchovers(calls); saveErr != nil {
			return saveErr
		}
	}
	if errors.Is(err, lifecycle.ErrActionInProgress) {
		return intctrlutil.NewRequeueError(time.Second, "waiting for switchover")
	}
	return err
}

func (r *componentWorkloadOps) leaveMembers(departing, pods []*corev1.Pod, calls lifecycle.Switchovers) error {
	comp := r.synthesizeComp
	actions := comp.LifecycleActions.ComponentLifecycleActions
	// Role labels can lag a transfer. Resume the active call before deciding
	// whether a completed member has taken on a new role.
	completedRoles := sets.New[string]()
	for _, call := range calls {
		if len(call.Pods) == 0 {
			completedRoles.Insert(call.Role)
		}
	}

	// Leave each member before switching the next one, so it cannot take over again.
	var leaveErrors []error
	for _, pod := range departing {
		if call := calls[pod.UID]; actions.MemberLeave == nil && call != nil && len(call.Pods) == 0 &&
			completedRoles.Has(pod.Labels[constant.RoleLabelKey]) {
			continue
		}
		lfa, err := lifecycle.New(comp.Namespace, comp.ClusterName, comp.Name, actions, comp.TemplateVars, pod, pods)
		if err != nil {
			return err
		}
		if actions.Switchover != nil && calls.Pending(r.transCtx.Context, r.cli, r.transCtx.Logger, lfa, pod) {
			return lifecycle.ErrActionInProgress
		}
		if actions.MemberLeave == nil {
			continue
		}
		if call := calls[pod.UID]; call != nil && call.Role != pod.Labels[constant.RoleLabelKey] {
			delete(calls, pod.UID)
			return lifecycle.ErrActionInProgress
		}
		if err := r.leaveMemberForPod(pod, lfa, calls); err != nil {
			delete(calls, pod.UID)
			leaveErrors = append(leaveErrors, err)
		}
	}
	if len(leaveErrors) > 0 {
		return intctrlutil.NewRequeueError(time.Second, fmt.Sprintf("%v", leaveErrors))
	}
	return nil
}

func (r *componentWorkloadOps) leaveMemberForPod(pod *corev1.Pod, lfa lifecycle.Lifecycle, calls lifecycle.Switchovers) error {
	err := lfa.MemberLeave(r.transCtx.Context, r.cli, nil)
	if err != nil && !errors.Is(err, lifecycle.ErrActionNotDefined) {
		r.reportMemberActionFailure(pod, memberLeaveFailureFingerprintAnnotationKey,
			memberLeaveFailedEventReason, "memberLeave", fmt.Errorf("pod %s: %w", pod.Name, err))
		return err
	}
	r.clearMemberActionFailureFingerprint(pod, memberLeaveFailureFingerprintAnnotationKey)
	if err == nil {
		if call := calls[pod.UID]; call != nil {
			call.Name = pod.Name
		}
		r.transCtx.Logger.Info("succeed to call leave member action", "pod", pod.Name)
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

func (r *componentWorkloadOps) joinMember4ScaleOut() error {
	pods, err := component.ListOwnedInstances(r.transCtx.Context, r.cli,
		r.component, r.runningITS, r.protoITS)
	if err != nil {
		return err
	}

	joinErrors := make([]error, 0)
	if err = component.UpdateReplicasStatusFunc(r.protoITS, func(replicas *component.ReplicasStatus) error {
		for _, pod := range pods {
			i := slices.IndexFunc(replicas.Status, func(r component.ReplicaStatus) bool {
				return r.Name == pod.Name
			})
			if i < 0 {
				continue // the pod is not in the replicas status?
			}

			status := replicas.Status[i]
			if status.MemberJoined == nil || *status.MemberJoined {
				continue // no need to join or already joined
			}

			// TODO: should wait for the data to be loaded before joining the member?

			if err := r.joinMemberForPod(pod, pods); err != nil {
				joinErrors = append(joinErrors, fmt.Errorf("pod %s: %w", pod.Name, err))
			} else {
				replicas.Status[i].MemberJoined = ptr.To(true)
			}
		}

		notJoinedReplicas := make([]string, 0)
		for _, r := range replicas.Status {
			if r.MemberJoined != nil && !*r.MemberJoined {
				notJoinedReplicas = append(notJoinedReplicas, r.Name)
			}
		}
		if len(notJoinedReplicas) > 0 {
			joinErrors = append(joinErrors, fmt.Errorf("some replicas have not joined: %v", notJoinedReplicas))
		}
		return nil
	}); err != nil {
		return err
	}

	if len(joinErrors) > 0 {
		return intctrlutil.NewRequeueError(time.Second, fmt.Sprintf("%v", joinErrors))
	}
	return nil
}

func (r *componentWorkloadOps) joinMemberForPod(pod *corev1.Pod, pods []*corev1.Pod) error {
	synthesizedComp := r.synthesizeComp
	lfa, err := lifecycle.New(synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name,
		synthesizedComp.LifecycleActions.ComponentLifecycleActions, synthesizedComp.TemplateVars, pod, pods)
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
