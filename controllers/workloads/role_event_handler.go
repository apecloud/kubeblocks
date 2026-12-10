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

package workloads

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strconv"
	"strings"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/tools/record"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/instanceset"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

type roleEventBranch string

const (
	roleEventBranchUnknown     roleEventBranch = "unknown"
	roleEventBranchInstanceSet roleEventBranch = "instanceset"
	roleEventBranchInstance    roleEventBranch = "instance"

	instanceKind = "Instance"
)

// roleProbeOutput is the parsed view of a kbagent roleProbe stdout payload.
type roleProbeOutput struct {
	role                    string
	authoritativeVersion    uint64
	hasAuthoritativeVersion bool
}

type roleEventResult struct {
	Event          types.NamespacedName
	EventUID       types.UID
	EventPodUID    types.UID
	Pod            types.NamespacedName
	PodUID         types.UID
	Role           string
	Version        string
	Branch         roleEventBranch
	Result         string
	Reason         string
	WorkloadName   string
	PreviousRole   string
	RoleDefined    bool
	Handled        bool
	ExclusiveClean bool
	ProbeFailed    bool
	ProbeFailCode  int32
	ProbeFailMsg   string
	parsed         roleProbeOutput
}

type RoleEventHandler struct{}

func (h *RoleEventHandler) Handle(cli client.Client, reqCtx intctrlutil.RequestCtx, recorder record.EventRecorder, event *corev1.Event) (bool, error) {
	if !isRoleProbeEvent(event) {
		return false, nil
	}

	result := &roleEventResult{
		Event:       client.ObjectKeyFromObject(event),
		EventUID:    event.UID,
		EventPodUID: event.InvolvedObject.UID,
		Pod: types.NamespacedName{
			Namespace: event.InvolvedObject.Namespace,
			Name:      event.InvolvedObject.Name,
		},
		Branch:  roleEventBranchUnknown,
		Result:  "ignored",
		Reason:  "notHandled",
		Version: fmt.Sprintf("%d", event.EventTime.UnixMicro()),
	}
	handled, err := h.handleRoleProbeEvent(reqCtx.Ctx, cli, event, result)
	result.Handled = handled
	if result.ProbeFailed {
		h.emitRoleProbeFailureEvents(reqCtx.Ctx, cli, recorder, reqCtx.Log, event, result)
	}
	logRoleProbeEvent(reqCtx.Log, result, err)
	return handled, err
}

func (h *RoleEventHandler) handleRoleProbeEvent(ctx context.Context, cli client.Client, event *corev1.Event, result *roleEventResult) (bool, error) {
	probeEvent := &proto.ProbeEvent{}
	if err := json.Unmarshal([]byte(event.Message), probeEvent); err != nil {
		result.Result = "skipped"
		result.Reason = "invalidProbeEventMessage"
		return true, nil
	}

	if probeEvent.Code != 0 {
		result.Result = "skipped"
		result.Reason = fmt.Sprintf("roleProbeFailed:%s", probeEvent.Message)
		result.ProbeFailed = true
		result.ProbeFailCode = probeEvent.Code
		result.ProbeFailMsg = probeEvent.Message
		return true, nil
	}

	parsed, parseErr := parseRoleProbeOutput(probeEvent.Output)
	if parseErr != nil {
		result.Result = "skipped"
		result.Reason = "malformedRoleProbeOutput"
		return true, nil
	}
	result.Role = parsed.role
	result.parsed = parsed

	pod := &corev1.Pod{}
	if err := cli.Get(ctx, result.Pod, pod); err != nil {
		if apierrors.IsNotFound(err) {
			result.Result = "skipped"
			result.Reason = "podNotFound"
			return true, nil
		}
		result.Result = "failed"
		result.Reason = "getPodError"
		return false, err
	}
	result.PodUID = pod.UID
	result.PreviousRole = pod.Labels[constant.RoleLabelKey]

	if string(pod.UID) != string(event.InvolvedObject.UID) {
		result.Result = "skipped"
		result.Reason = "stalePodUID"
		return true, nil
	}

	if branch, workloadName, ok := resolveRoleEventBranchByControllerRef(pod); ok {
		result.Branch = branch
		result.WorkloadName = workloadName
		switch branch {
		case roleEventBranchInstanceSet:
			return h.handleInstanceSetRoleProbe(ctx, cli, pod, workloadName, result)
		case roleEventBranchInstance:
			return h.handleInstanceRoleProbe(ctx, cli, pod, workloadName, result)
		}
	}

	itsName, instName := pod.Labels[instanceset.WorkloadsInstanceLabelKey], pod.Labels[constant.KBAppInstanceNameLabelKey]
	switch {
	case itsName != "" && instName != "":
		result.Result = "skipped"
		result.Reason = "ambiguousPodOwner"
		result.WorkloadName = fmt.Sprintf("%s,%s", itsName, instName)
		return true, nil
	case itsName != "":
		result.Branch = roleEventBranchInstanceSet
		result.WorkloadName = itsName
		return h.handleInstanceSetRoleProbe(ctx, cli, pod, itsName, result)
	case instName != "":
		result.Branch = roleEventBranchInstance
		result.WorkloadName = instName
		return h.handleInstanceRoleProbe(ctx, cli, pod, instName, result)
	default:
		result.Result = "ignored"
		result.Reason = "unknownPodOwner"
		return false, nil
	}
}

func (h *RoleEventHandler) emitRoleProbeFailureEvents(ctx context.Context, cli client.Client, recorder record.EventRecorder,
	logger logr.Logger, event *corev1.Event, result *roleEventResult) {
	if recorder == nil {
		return
	}
	pod := &corev1.Pod{}
	if err := cli.Get(ctx, result.Pod, pod); err != nil {
		logger.V(1).Info("failed to get Pod for role probe failure event", "pod", result.Pod, "error", err)
		return
	}
	if pod.UID != event.InvolvedObject.UID {
		return
	}

	clusterName := pod.Labels[constant.AppInstanceLabelKey]
	compName := pod.Labels[constant.KBAppComponentLabelKey]
	if clusterName == "" || compName == "" {
		logger.V(1).Info("failed to find Component for role probe failure event", "pod", result.Pod)
		return
	}
	comp := &appsv1.Component{}
	compKey := types.NamespacedName{
		Namespace: pod.Namespace,
		Name:      constant.GenerateClusterComponentName(clusterName, compName),
	}
	if err := cli.Get(ctx, compKey, comp); err != nil {
		logger.V(1).Info("failed to get Component for role probe failure event", "component", compKey, "error", err)
		return
	}

	actionErr := fmt.Errorf("pod %s reported failure code %d", pod.Name, result.ProbeFailCode)
	if result.ProbeFailMsg != "" {
		actionErr = fmt.Errorf("%w: %s", actionErr, result.ProbeFailMsg)
	}
	message := fmt.Sprintf("Failed to execute roleProbe lifecycle action for Component %s: %v", comp.Name, actionErr)
	intctrlutil.SendEvent(recorder, comp, corev1.EventTypeWarning, "RoleProbeFailed", message)
}

func (h *RoleEventHandler) handleInstanceSetRoleProbe(ctx context.Context, cli client.Client, pod *corev1.Pod, itsName string, result *roleEventResult) (bool, error) {
	its := &workloads.InstanceSet{}
	if err := cli.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: itsName}, its); err != nil {
		if apierrors.IsNotFound(err) {
			result.Result = "skipped"
			result.Reason = "instanceSetNotFound"
			return true, nil
		}
		result.Result = "failed"
		result.Reason = "getInstanceSetError"
		return false, err
	}

	roleMap := composeRoleMap(its.Spec.Roles)
	role, defined := roleMap[result.Role]
	result.RoleDefined = defined

	exclusive := defined && role.IsExclusive
	cleanupRetry := !acceptRoleProbeEvent(pod, result.Version, result.parsed)
	if cleanupRetry && !isSameExclusiveRoleCleanupRetry(pod, result.Role, exclusive, result.Version, result.parsed) {
		result.Result = "skipped"
		result.Reason = "staleRoleEventVersion"
		return true, nil
	}

	if exclusive {
		if !result.parsed.hasAuthoritativeVersion {
			if !cleanupRetry && !acceptSingleTokenExclusiveClaim(pod, result.Version) {
				result.Result = "skipped"
				result.Reason = "staleExclusiveRoleStripVersion"
				return true, nil
			}
			held, err := versionedPeerHoldsExclusiveRole(ctx, cli, *its, pod.Name, result.Role)
			if err != nil {
				result.Result = "failed"
				result.Reason = "checkVersionedExclusiveRoleError"
				return false, err
			}
			if held {
				result.Result = "skipped"
				result.Reason = "versionedPeerHeldExclusiveRole"
				return true, nil
			}
		} else {
			stale, err := newerOrEqualVersionedExclusiveRoleHeldByPeer(ctx, cli, *its, pod.Name, result.Role, result.parsed.authoritativeVersion)
			if err != nil {
				result.Result = "failed"
				result.Reason = "checkPeerRoleVersionError"
				return false, err
			}
			if stale {
				result.Result = "skipped"
				result.Reason = "stalePeerRoleVersion"
				return true, nil
			}
		}
	}

	if !cleanupRetry {
		if err := updatePodRoleLabel(ctx, cli, pod, result.Role, defined, result.Version, result.parsed); err != nil {
			result.Result = "failed"
			result.Reason = "updatePodRoleLabelError"
			return false, err
		}
	}

	if exclusive {
		result.ExclusiveClean = true
		if err := removeExclusiveRoleLabels(ctx, cli, *its, pod.Name, result.Role, result.Version, result.parsed); err != nil {
			result.Result = "failed"
			result.Reason = "removeExclusiveRoleLabelsError"
			return false, err
		}
	}
	result.Result = "handled"
	result.Reason = "updated"
	return true, nil
}

func (h *RoleEventHandler) handleInstanceRoleProbe(ctx context.Context, cli client.Client, pod *corev1.Pod, instName string, result *roleEventResult) (bool, error) {
	if !acceptRoleProbeEvent(pod, result.Version, result.parsed) {
		result.Result = "skipped"
		result.Reason = "staleRoleEventVersion"
		return true, nil
	}

	inst := &workloads.Instance{}
	if err := cli.Get(ctx, types.NamespacedName{Namespace: pod.Namespace, Name: instName}, inst); err != nil {
		if apierrors.IsNotFound(err) {
			result.Result = "skipped"
			result.Reason = "instanceNotFound"
			return true, nil
		}
		result.Result = "failed"
		result.Reason = "getInstanceError"
		return false, err
	}

	_, defined := composeRoleMap(inst.Spec.Roles)[result.Role]
	result.RoleDefined = defined
	if err := updatePodRoleLabel(ctx, cli, pod, result.Role, defined, result.Version, result.parsed); err != nil {
		result.Result = "failed"
		result.Reason = "updatePodRoleLabelError"
		return false, err
	}
	result.Result = "handled"
	result.Reason = "updated"
	return true, nil
}

func isRoleProbeEvent(event *corev1.Event) bool {
	return event.ReportingController == proto.ProbeEventReportingController &&
		event.Reason == "roleProbe" &&
		event.InvolvedObject.FieldPath == proto.ProbeEventFieldPath
}

// parseRoleProbeOutput parses kbagent roleProbe stdout into a role name plus
// an optional authoritative role version. The grammar splits stdout on any
// whitespace (spaces, tabs, newlines) into:
//
//	<role>                  // single-token form
//	<role> <uint64-version> // versioned form
//
// A probe script that emits a non-uint64 second token or three or more tokens
// is a parse error. Falling back to EventTime would let a typo bypass the
// authoritative-version ordering the probe script meant to use.
func parseRoleProbeOutput(stdout []byte) (roleProbeOutput, error) {
	if len(stdout) == 0 {
		return roleProbeOutput{}, nil
	}
	tokens := strings.Fields(string(stdout))
	switch len(tokens) {
	case 0:
		return roleProbeOutput{}, nil
	case 1:
		return roleProbeOutput{
			role: strings.ToLower(tokens[0]),
		}, nil
	case 2:
		v, err := strconv.ParseUint(tokens[1], 10, 64)
		if err != nil {
			return roleProbeOutput{
				role: strings.ToLower(tokens[0]),
			}, fmt.Errorf("invalid role version %q: %w", tokens[1], err)
		}
		return roleProbeOutput{
			role:                    strings.ToLower(tokens[0]),
			authoritativeVersion:    v,
			hasAuthoritativeVersion: true,
		}, nil
	default:
		return roleProbeOutput{
			role: strings.ToLower(tokens[0]),
		}, fmt.Errorf("invalid role probe output: expected one or two tokens, got %d", len(tokens))
	}
}

// acceptRoleProbeEvent decides whether to accept a parsed roleProbe event for
// a particular Pod. Each output form is gated by its own staleness anchor:
//
//   - Versioned result (`<role> <uint64>`) is accepted iff its version is
//     strictly greater than the Pod's recorded authoritative role version.
//   - Single-token result (`<role>`) is accepted iff its EventTime micros are
//     strictly greater than the recorded single-token EventTime anchor.
//     A single-token result is also rejected once the same Pod has accepted
//     any versioned result, avoiding downgrade from authoritative ordering.
//
// Versioned results do not consult the single-token anchor. The two anchors
// stay independent; the only cross-anchor rule is the same-Pod
// versioned-to-single-token downgrade block described above.
func acceptRoleProbeEvent(pod *corev1.Pod, eventVersion string, parsed roleProbeOutput) bool {
	if parsed.hasAuthoritativeVersion {
		last := podAnnotation(pod, constant.LastRoleAuthoritativeVersionAnnotationKey)
		if last == "" {
			return true
		}
		lastV, err := strconv.ParseUint(last, 10, 64)
		if err != nil || parsed.authoritativeVersion > lastV {
			return true
		}
		return false
	}

	if podAnnotation(pod, constant.LastRoleAuthoritativeVersionAnnotationKey) != "" {
		return false
	}
	return acceptEventTimeAfter(eventVersion, podAnnotation(pod, constant.LastRoleEventVersionAnnotationKey))
}

func acceptSingleTokenExclusiveClaim(pod *corev1.Pod, eventVersion string) bool {
	return acceptEventTimeAfter(eventVersion, podAnnotation(pod, constant.LastRoleExclusiveStripVersionAnnotationKey))
}

func acceptEventTimeAfter(eventVersion, last string) bool {
	if last == "" {
		return true
	}
	lastV, err := strconv.ParseUint(last, 10, 64)
	if err != nil {
		return true
	}
	eventV, parseErr := strconv.ParseUint(eventVersion, 10, 64)
	if parseErr != nil {
		return true
	}
	return eventV > lastV
}

// The Pod update and the peer updates are separate writes. An exact replay
// may finish cleanup only while the Pod still holds the accepted exclusive role.
func isSameExclusiveRoleCleanupRetry(pod *corev1.Pod, roleName string, isExclusive bool, eventVersion string, parsed roleProbeOutput) bool {
	if !isExclusive || pod.Labels[constant.RoleLabelKey] != roleName {
		return false
	}
	lastAuthoritative := podAnnotation(pod, constant.LastRoleAuthoritativeVersionAnnotationKey)
	if parsed.hasAuthoritativeVersion {
		return lastAuthoritative == strconv.FormatUint(parsed.authoritativeVersion, 10)
	}
	return lastAuthoritative == "" && podAnnotation(pod, constant.LastRoleEventVersionAnnotationKey) == eventVersion
}

func composeRoleMap(roles []workloads.ReplicaRole) map[string]workloads.ReplicaRole {
	roleMap := make(map[string]workloads.ReplicaRole)
	for _, role := range roles {
		roleMap[strings.ToLower(role.Name)] = role
	}
	return roleMap
}

func resolveRoleEventBranchByControllerRef(pod *corev1.Pod) (roleEventBranch, string, bool) {
	ownerRef := metav1.GetControllerOf(pod)
	if ownerRef == nil {
		return roleEventBranchUnknown, "", false
	}
	groupVersion, err := schema.ParseGroupVersion(ownerRef.APIVersion)
	if err != nil || groupVersion.Group != workloads.GroupVersion.Group {
		return roleEventBranchUnknown, "", false
	}
	switch ownerRef.Kind {
	case workloads.InstanceSetKind:
		return roleEventBranchInstanceSet, ownerRef.Name, true
	case instanceKind:
		return roleEventBranchInstance, ownerRef.Name, true
	default:
		return roleEventBranchUnknown, "", false
	}
}

// updatePodRoleLabel writes the new role label (or removes it when the role
// is not in the workload's role list) and advances the path-specific
// annotation for the accepted event. Versioned results stamp
// LastRoleAuthoritativeVersionAnnotationKey only; single-token results stamp
// LastRoleEventVersionAnnotationKey only. The other key is left untouched so
// that a migration window does not silently downgrade either stream's anchor.
func updatePodRoleLabel(ctx context.Context, cli client.Client, pod *corev1.Pod, roleName string, roleDefined bool, eventVersion string, parsed roleProbeOutput) error {
	newPod := pod.DeepCopy()
	if newPod.Labels == nil {
		newPod.Labels = make(map[string]string)
	}
	if roleDefined {
		newPod.Labels[constant.RoleLabelKey] = roleName
	} else {
		delete(newPod.Labels, constant.RoleLabelKey)
	}
	if newPod.Annotations == nil {
		newPod.Annotations = map[string]string{}
	}
	if parsed.hasAuthoritativeVersion {
		newPod.Annotations[constant.LastRoleAuthoritativeVersionAnnotationKey] = strconv.FormatUint(parsed.authoritativeVersion, 10)
	} else {
		newPod.Annotations[constant.LastRoleEventVersionAnnotationKey] = eventVersion
	}
	if reflect.DeepEqual(newPod.Labels, pod.Labels) && reflect.DeepEqual(newPod.Annotations, pod.Annotations) {
		return nil
	}
	return cli.Update(ctx, newPod)
}

// removeExclusiveRoleLabels strips eligible peers without advancing their own
// probe versions. Single-token cleanup records a separate watermark so a peer
// can still report its demotion while delayed exclusive claims are rejected.
func removeExclusiveRoleLabels(ctx context.Context, cli client.Client, its workloads.InstanceSet, newPodName, roleName string, eventVersion string, parsed roleProbeOutput) error {
	selector := labels.SelectorFromSet(labels.Set{
		constant.AppManagedByLabelKey:          constant.AppName,
		instanceset.WorkloadsManagedByLabelKey: workloads.InstanceSetKind,
		instanceset.WorkloadsInstanceLabelKey:  its.Name,
		constant.RoleLabelKey:                  roleName,
	})
	var pods corev1.PodList
	if err := cli.List(ctx, &pods, client.InNamespace(its.Namespace), client.MatchingLabelsSelector{Selector: selector}); err != nil {
		return err
	}

	var errs []error
	for i := range pods.Items {
		peer := &pods.Items[i]
		if peer.Name == newPodName {
			continue
		}

		firstAttempt := true
		err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
			current := peer
			if !firstAttempt {
				current = &corev1.Pod{}
				if err := cli.Get(ctx, client.ObjectKeyFromObject(peer), current); err != nil {
					return client.IgnoreNotFound(err)
				}
				if current.UID != peer.UID || !selector.Matches(labels.Set(current.Labels)) {
					return nil
				}
			}
			firstAttempt = false
			if !acceptRoleProbeEvent(current, eventVersion, parsed) {
				return nil
			}
			newPod := current.DeepCopy()
			delete(newPod.Labels, constant.RoleLabelKey)
			if !parsed.hasAuthoritativeVersion {
				if newPod.Annotations == nil {
					newPod.Annotations = map[string]string{}
				}
				newPod.Annotations[constant.LastRoleExclusiveStripVersionAnnotationKey] = eventVersion
			}
			return client.IgnoreNotFound(cli.Update(ctx, newPod))
		})
		if err != nil {
			errs = append(errs, err)
		}
	}
	return errors.Join(errs...)
}

func podAnnotation(pod *corev1.Pod, key string) string {
	if pod.Annotations == nil {
		return ""
	}
	return pod.Annotations[key]
}

// versionedPeerHoldsExclusiveRole reports whether any peer pod in the
// InstanceSet currently holds the exclusive role label and carries a
// LastRoleAuthoritativeVersionAnnotationKey value. It is used to keep a
// single-token roleProbe event from displacing an exclusive role that
// a versioned peer already owns: the single-token gate consults only
// the EventTime anchor, so a versioned peer's anchor is
// invisible to it; without this guard a single-token fallback event
// from a probe script could strip the role label off the
// authoritative primary and the versioned peer's next same-version event
// would then be rejected by the strict-newer gate and the role label could
// not be restored.
func versionedPeerHoldsExclusiveRole(ctx context.Context, cli client.Client, its workloads.InstanceSet, selfName, roleName string) (bool, error) {
	labels := map[string]string{
		constant.AppManagedByLabelKey:          constant.AppName,
		instanceset.WorkloadsManagedByLabelKey: workloads.InstanceSetKind,
		instanceset.WorkloadsInstanceLabelKey:  its.Name,
		constant.RoleLabelKey:                  roleName,
	}
	var pods corev1.PodList
	if err := cli.List(ctx, &pods, client.InNamespace(its.Namespace), client.MatchingLabels(labels)); err != nil {
		return false, err
	}
	for _, p := range pods.Items {
		if p.Name == selfName {
			continue
		}
		if podAnnotation(&p, constant.LastRoleAuthoritativeVersionAnnotationKey) != "" {
			return true, nil
		}
	}
	return false, nil
}

// newerOrEqualVersionedExclusiveRoleHeldByPeer reports whether any peer pod
// already holds the same exclusive role with an authoritative role version
// that is at least as new as the incoming versioned event. The caller must run this
// before writing the current pod's role label; otherwise a stale delayed
// versioned event can label itself while peer cleanup correctly refuses to
// strip the newer peer, leaving two pods with the exclusive role.
func newerOrEqualVersionedExclusiveRoleHeldByPeer(ctx context.Context, cli client.Client, its workloads.InstanceSet, selfName, roleName string, incomingVersion uint64) (bool, error) {
	labels := map[string]string{
		constant.AppManagedByLabelKey:          constant.AppName,
		instanceset.WorkloadsManagedByLabelKey: workloads.InstanceSetKind,
		instanceset.WorkloadsInstanceLabelKey:  its.Name,
		constant.RoleLabelKey:                  roleName,
	}
	var pods corev1.PodList
	if err := cli.List(ctx, &pods, client.InNamespace(its.Namespace), client.MatchingLabels(labels)); err != nil {
		return false, err
	}
	for _, p := range pods.Items {
		if p.Name == selfName {
			continue
		}
		last := podAnnotation(&p, constant.LastRoleAuthoritativeVersionAnnotationKey)
		if last == "" {
			continue
		}
		lastV, err := strconv.ParseUint(last, 10, 64)
		if err != nil {
			continue
		}
		if lastV >= incomingVersion {
			return true, nil
		}
	}
	return false, nil
}

func logRoleProbeEvent(logger logr.Logger, result *roleEventResult, err error) {
	values := []any{
		"eventName", result.Event.String(),
		"eventUID", result.EventUID,
		"eventPodUID", result.EventPodUID,
		"podName", result.Pod.String(),
		"podUID", result.PodUID,
		"role", result.Role,
		"eventVersion", result.Version,
		"branch", result.Branch,
		"result", result.Result,
		"reason", result.Reason,
		"workload", result.WorkloadName,
		"previousRole", result.PreviousRole,
		"roleDefined", result.RoleDefined,
		"handled", result.Handled,
		"exclusiveClean", result.ExclusiveClean,
	}
	if err != nil {
		logger.Error(err, "role probe event processed", values...)
		return
	}
	logger.Info("role probe event processed", values...)
}
