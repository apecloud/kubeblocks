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

package lifecycle

import (
	"context"
	"fmt"
	"math/rand"
	"strconv"
	"strings"
	"time"

	"github.com/pkg/errors"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	kbagt "github.com/apecloud/kubeblocks/pkg/kbagent"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

type lifecycleAction interface {
	name() string
	parameters(ctx context.Context, cli client.Reader) (map[string]string, error)
}

type kbagent struct {
	namespace        string
	clusterName      string
	compName         string
	lifecycleActions *appsv1.ComponentLifecycleActions
	templateVars     map[string]string
	pods             []*corev1.Pod // available pods to execute action, typically all pods of the component
	pod              *corev1.Pod   // target pod the action will be effective on. Some actions, like postprovision, does not care about this field.
}

var _ Lifecycle = &kbagent{}

func (a *kbagent) PostProvision(ctx context.Context, cli client.Reader, opts *Options) error {
	lfa := &postProvision{
		namespace:   a.namespace,
		clusterName: a.clusterName,
		compName:    a.compName,
		action:      a.lifecycleActions.PostProvision,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, lfa.action, lfa, opts))
}

func (a *kbagent) PreTerminate(ctx context.Context, cli client.Reader, opts *Options) error {
	lfa := &preTerminate{
		namespace:   a.namespace,
		clusterName: a.clusterName,
		compName:    a.compName,
		action:      a.lifecycleActions.PreTerminate,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, lfa.action, lfa, opts))
}

func (a *kbagent) RoleProbe(ctx context.Context, cli client.Reader, opts *Options) ([]byte, error) {
	return a.checkedCallProbe(ctx, cli, a.lifecycleActions.RoleProbe, &roleProbe{}, opts)
}

func (a *kbagent) Switchover(ctx context.Context, cli client.Reader, opts *Options, candidate string) error {
	spec := a.lifecycleActions.Switchover
	if opts != nil && opts.switchover != nil && spec.Defined() {
		return a.automaticSwitchover(ctx, cli, opts.switchover)
	}
	return a.switchover(ctx, cli, opts, a.pod.Labels[constant.RoleLabelKey], candidate)
}

func (a *kbagent) switchover(ctx context.Context, cli client.Reader, opts *Options, roleName, candidate string) error {
	lfa := &switchover{
		namespace:    a.namespace,
		clusterName:  a.clusterName,
		compName:     a.compName,
		role:         roleName,
		currentPod:   a.pod.Name,
		candidatePod: candidate,
	}
	spec := a.lifecycleActions.Switchover
	if cli == nil && spec != nil && spec.PreCondition != nil && *spec.PreCondition != appsv1.ImmediatelyPreConditionType && (opts == nil || !opts.Query) {
		return ErrPreconditionFailed
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, spec, lfa, opts))
}

func (a *kbagent) MemberJoin(ctx context.Context, cli client.Reader, opts *Options) error {
	lfa := &memberJoin{
		namespace:   a.namespace,
		clusterName: a.clusterName,
		compName:    a.compName,
		pod:         a.pod,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, a.lifecycleActions.MemberJoin, lfa, opts))
}

func (a *kbagent) MemberLeave(ctx context.Context, cli client.Reader, opts *Options) error {
	lfa := &memberLeave{
		namespace:   a.namespace,
		clusterName: a.clusterName,
		compName:    a.compName,
		pod:         a.pod,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, a.lifecycleActions.MemberLeave, lfa, opts))
}

func (a *kbagent) Reconfigure(ctx context.Context, cli client.Reader, opts *Options, args map[string]string) error {
	lfa := &reconfigure{
		args: args,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, a.lifecycleActions.Reconfigure, lfa, opts))
}

func (a *kbagent) AccountProvision(ctx context.Context, cli client.Reader, opts *Options, statement, user, password string) error {
	lfa := &accountProvision{
		statement: statement,
		user:      user,
		password:  password,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, a.lifecycleActions.AccountProvision, lfa, opts))
}

func (a *kbagent) UserDefined(ctx context.Context, cli client.Reader, opts *Options, name string, action *appsv1.Action, args map[string]string) error {
	lfa := &udf{
		uname: name,
		args:  args,
	}
	return a.ignoreOutput(a.checkedCallAction(ctx, cli, action, lfa, opts))
}

func (a *kbagent) ignoreOutput(_ []byte, err error) error {
	return err
}

func (a *kbagent) checkedCallAction(ctx context.Context, cli client.Reader, spec *appsv1.Action, lfa lifecycleAction, opts *Options) ([]byte, error) {
	if !spec.Defined() {
		return nil, errors.Wrap(ErrActionNotDefined, lfa.name())
	}
	if opts != nil && opts.Query {
		// Queries cannot start a request, including after the agent loses its
		// cached result, so startup preconditions must not gate observation.
		return a.callAction(ctx, cli, spec, lfa, opts)
	}
	if err := a.precondition(ctx, cli, spec, func() client.MatchingLabels {
		if opts == nil || opts.PreConditionObjectSelector == nil {
			return nil
		}
		return opts.PreConditionObjectSelector
	}()); err != nil {
		return nil, err
	}
	// TODO: exactly once
	return a.callAction(ctx, cli, spec, lfa, opts)
}

func (a *kbagent) checkedCallProbe(ctx context.Context, cli client.Reader, spec *appsv1.Probe, lfa lifecycleAction, opts *Options) ([]byte, error) {
	if !spec.Action.Defined() {
		return nil, errors.Wrap(ErrActionNotDefined, lfa.name())
	}
	return a.checkedCallAction(ctx, cli, &spec.Action, lfa, opts)
}

func (a *kbagent) precondition(ctx context.Context, cli client.Reader, spec *appsv1.Action, labels client.MatchingLabels) error {
	if spec.PreCondition == nil {
		return nil
	}
	switch *spec.PreCondition {
	case appsv1.ImmediatelyPreConditionType:
		return nil
	case appsv1.RuntimeReadyPreConditionType:
		return a.runtimeReadyCheck(ctx, cli, labels)
	case appsv1.ComponentReadyPreConditionType:
		return a.compReadyCheck(ctx, cli, labels)
	case appsv1.ClusterReadyPreConditionType:
		return a.clusterReadyCheck(ctx, cli, labels)
	default:
		return fmt.Errorf("unknown precondition type %s", *spec.PreCondition)
	}
}

func (a *kbagent) clusterReadyCheck(ctx context.Context, cli client.Reader, labels client.MatchingLabels) error {
	ready := func(object client.Object) bool {
		cluster := object.(*appsv1.Cluster)
		return cluster.Status.Phase == appsv1.RunningClusterPhase
	}
	return a.readyCheck(ctx, cli, a.clusterName, "cluster", &appsv1.Cluster{}, &appsv1.ClusterList{}, ready, labels)
}

func (a *kbagent) compReadyCheck(ctx context.Context, cli client.Reader, labels client.MatchingLabels) error {
	ready := func(object client.Object) bool {
		comp := object.(*appsv1.Component)
		return comp.Status.Phase == appsv1.RunningComponentPhase
	}
	compName := constant.GenerateClusterComponentName(a.clusterName, a.compName)
	return a.readyCheck(ctx, cli, compName, "component", &appsv1.Component{}, &appsv1.ComponentList{}, ready, labels)
}

func (a *kbagent) runtimeReadyCheck(ctx context.Context, cli client.Reader, labels client.MatchingLabels) error {
	name := constant.GenerateWorkloadNamePattern(a.clusterName, a.compName)
	ready := func(object client.Object) bool {
		its := object.(*workloads.InstanceSet)
		return its.IsInstancesReady()
	}
	return a.readyCheck(ctx, cli, name, "runtime", &workloads.InstanceSet{}, &workloads.InstanceSetList{}, ready, labels)
}

func (a *kbagent) readyCheck(ctx context.Context, cli client.Reader, name, kind string,
	obj client.Object, objList client.ObjectList, ready func(object client.Object) bool, labels client.MatchingLabels) error {
	objs := make([]client.Object, 0)
	if len(labels) == 0 {
		key := types.NamespacedName{
			Namespace: a.namespace,
			Name:      name,
		}
		if err := cli.Get(ctx, key, obj); err != nil {
			return errors.Wrap(err, fmt.Sprintf("precondition check error for %s ready", kind))
		}
		objs = append(objs, obj)
	} else {
		listObjs := func() error {
			if err := cli.List(ctx, objList, client.InNamespace(a.namespace), labels); err != nil {
				return err
			}
			items, err := meta.ExtractList(objList)
			if err != nil {
				return err
			}
			for _, item := range items {
				objs = append(objs, item.(client.Object))
			}
			return nil
		}

		if err := listObjs(); err != nil {
			return errors.Wrap(err, fmt.Sprintf("precondition check error for %s ready", kind))
		}
	}
	if len(objs) == 0 {
		return fmt.Errorf("%w: no %s found", ErrPreconditionFailed, kind)
	}

	for _, o := range objs {
		if !ready(o) {
			return fmt.Errorf("%w: %s is not ready", ErrPreconditionFailed, kind)
		}
	}

	return nil
}

func (a *kbagent) callAction(ctx context.Context, cli client.Reader, spec *appsv1.Action, lfa lifecycleAction, opts *Options) ([]byte, error) {
	req, err1 := a.buildActionRequest(ctx, cli, lfa, opts)
	if err1 != nil {
		return nil, err1
	}
	return a.callActionWithSelector(ctx, spec, lfa, req, opts)
}

// BuildKBAgentRetryPolicy normalizes the API retry policy into the kbagent wire contract.
func BuildKBAgentRetryPolicy(retryPolicy *appsv1.RetryPolicy) *proto.RetryPolicy {
	if retryPolicy == nil {
		return nil
	}

	interval := retryPolicy.RetryInterval
	if retryPolicy.RetryIntervalSeconds != nil {
		seconds := *retryPolicy.RetryIntervalSeconds
		interval = 0
		if seconds > 0 {
			const maxDuration = time.Duration(1<<63 - 1)
			if seconds > int64(maxDuration/time.Second) {
				interval = maxDuration
			} else {
				interval = time.Duration(seconds) * time.Second
			}
		}
	}

	return &proto.RetryPolicy{
		MaxRetries:    retryPolicy.MaxRetries,
		RetryInterval: interval,
	}
}

func (a *kbagent) buildActionRequest(ctx context.Context, cli client.Reader, lfa lifecycleAction, opts *Options) (*proto.ActionRequest, error) {
	parameters, err := a.parameters(ctx, cli, lfa)
	if err != nil {
		return nil, err
	}
	req := &proto.ActionRequest{
		Action:     lfa.name(),
		Parameters: parameters,
	}
	if opts != nil {
		req.Query = opts.Query
		if opts.TimeoutSeconds != nil {
			req.TimeoutSeconds = opts.TimeoutSeconds
		}
		if opts.RetryPolicy != nil {
			req.RetryPolicy = BuildKBAgentRetryPolicy(opts.RetryPolicy)
		}
		if len(opts.Arguments) > 0 {
			req.Arguments = opts.Arguments
		}
	}
	return req, nil
}

func (a *kbagent) parameters(ctx context.Context, cli client.Reader, lfa lifecycleAction) (map[string]string, error) {
	m, err := a.templateVarsParameters()
	if err != nil {
		return nil, err
	}
	sys, err := lfa.parameters(ctx, cli)
	if err != nil {
		return nil, err
	}

	for k, v := range sys {
		// template vars take precedence
		if _, ok := m[k]; !ok {
			m[k] = v
		}
	}
	addShellSafeParameterAliases(m)
	return m, nil
}

func addShellSafeParameterAliases(m map[string]string) {
	for k, v := range m {
		alias := shellSafeParameterAlias(k)
		if alias == "" || alias == k {
			continue
		}
		if existing, ok := m[alias]; !ok || existing == "" {
			m[alias] = v
		}
	}
}

func shellSafeParameterAlias(name string) string {
	if name == "" {
		return ""
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		c := name[i]
		switch {
		case c >= 'a' && c <= 'z':
			b.WriteByte(c - 'a' + 'A')
		case c >= 'A' && c <= 'Z':
			b.WriteByte(c)
		case c >= '0' && c <= '9':
			if b.Len() == 0 {
				b.WriteByte('_')
			}
			b.WriteByte(c)
		default:
			b.WriteByte('_')
		}
	}
	return b.String()
}

func (a *kbagent) templateVarsParameters() (map[string]string, error) {
	m := map[string]string{}
	for k, v := range a.templateVars {
		m[k] = v
	}
	return m, nil
}

// Only failures from the RPC itself can hide an accepted Execute.
var errActionTransport = errors.New("http error occurred")

func (a *kbagent) callActionWithSelector(ctx context.Context, spec *appsv1.Action, lfa lifecycleAction,
	req *proto.ActionRequest, opts *Options) ([]byte, error) {
	pods, err := a.selectTargetPods(spec, opts)
	if err != nil {
		return nil, err
	}
	if len(pods) == 0 {
		return nil, fmt.Errorf("no available pod to execute action %s", lfa.name())
	}
	selector, _ := resolveTargetPodSelector(spec)
	aggregateErrors := (opts == nil || opts.TargetPodName == "") && selector == appsv1.AllReplicas

	// TODO: impl
	//  - back-off to retry
	//  - timeout
	var output []byte
	var actionErrors []error
	for _, pod := range pods {
		endpoint := func() (string, int32, error) {
			host, port, err := a.serverEndpoint(pod)
			if err != nil {
				return "", 0, errors.Wrapf(err, "pod %s is unavailable to execute action %s", pod.Name, lfa.name())
			}
			return host, port, nil
		}
		var cli kbacli.Client
		_, err := rest.InClusterConfig()
		if err != nil {
			// If kb is not run in a k8s cluster, using pod ip to call kb-agent would fail.
			// So we use a client that utilizes k8s' portforward ability.
			cli, err = kbacli.NewPortForwardClient(pod, endpoint)
		} else {
			cli, err = kbacli.NewClient(endpoint)
		}
		if err != nil {
			if !aggregateErrors {
				return nil, err // mock client error
			}
			actionErrors = append(actionErrors, errors.Wrapf(err, "error creating client to execute action %s at pod %s", lfa.name(), pod.Name))
			continue
		}
		if cli == nil {
			continue // not kb-agent container and port defined, for test only
		}

		rsp, err := cli.Action(ctx, *req)
		_ = cli.Close()

		if err != nil {
			actionErr := fmt.Errorf("%w when executing action %s at pod %s: %w", errActionTransport, lfa.name(), pod.Name, err)
			if !aggregateErrors {
				return nil, actionErr
			}
			actionErrors = append(actionErrors, actionErr)
			continue
		}
		if len(rsp.Error) > 0 {
			actionErr := a.formatError(lfa, rsp, pod.Name)
			if !aggregateErrors {
				return nil, actionErr
			}
			actionErrors = append(actionErrors, actionErr)
			continue
		}
		// take first non-nil output
		if output == nil && rsp.Output != nil {
			output = rsp.Output
		}
	}
	if len(actionErrors) > 0 {
		return nil, newActionAggregateError(actionErrors)
	}
	return output, nil
}

func (a *kbagent) selectTargetPods(spec *appsv1.Action, opts *Options) ([]*corev1.Pod, error) {
	if opts != nil && opts.TargetPodName != "" {
		for _, pod := range a.pods {
			if pod.Name == opts.TargetPodName {
				return []*corev1.Pod{pod}, nil
			}
		}
		return nil, fmt.Errorf("target pod %s is not available to execute action", opts.TargetPodName)
	}
	return SelectTargetPods(a.pods, a.pod, spec)
}

func (a *kbagent) serverEndpoint(pod *corev1.Pod) (string, int32, error) {
	port, err := intctrlutil.GetPortByName(*pod, kbagt.ContainerName, kbagt.DefaultHTTPPortName)
	if err != nil {
		// has no kb-agent defined
		return "", 0, nil
	}
	host := pod.Status.PodIP
	if host == "" {
		return "", 0, fmt.Errorf("pod %v has no ip", pod.Name)
	}
	return host, port, nil
}

func (a *kbagent) formatError(lfa lifecycleAction, rsp proto.ActionResponse, podName string) error {
	wrapError := func(err error) error {
		wrapped := errors.Wrapf(err, "action: %s, executed on pod: %s, error: %s", lfa.name(), podName, rsp.Message)
		return &actionError{error: wrapped, message: rsp.Message}
	}
	err := proto.Type2Error(rsp.Error)
	switch {
	case err == nil:
		return nil
	case errors.Is(err, proto.ErrNotDefined):
		return wrapError(ErrActionNotDefined)
	case errors.Is(err, proto.ErrNotImplemented):
		return wrapError(ErrActionNotImplemented)
	case errors.Is(err, proto.ErrPreconditionFailed):
		return wrapError(ErrPreconditionFailed)
	case errors.Is(err, proto.ErrBadRequest):
		return wrapError(ErrActionInternalError)
	case errors.Is(err, proto.ErrInProgress):
		return wrapError(ErrActionInProgress)
	case errors.Is(err, proto.ErrBusy):
		return wrapError(ErrActionBusy)
	case errors.Is(err, proto.ErrResultNotFound):
		return wrapError(ErrActionResultNotFound)
	case errors.Is(err, proto.ErrTimedOut):
		return wrapError(ErrActionTimedOut)
	case errors.Is(err, proto.ErrFailed):
		return wrapError(ErrActionFailed)
	case errors.Is(err, proto.ErrInternalError):
		return wrapError(ErrActionInternalError)
	default:
		return wrapError(err)
	}
}

func SelectTargetPods(pods []*corev1.Pod, pod *corev1.Pod, spec *appsv1.Action) ([]*corev1.Pod, error) {
	selector, matchingKey := resolveTargetPodSelector(spec)
	if len(selector) == 0 {
		return []*corev1.Pod{pod}, nil
	}

	anyPod := func() []*corev1.Pod {
		i := rand.Int() % len(pods)
		return []*corev1.Pod{pods[i]}
	}

	allPods := func() []*corev1.Pod {
		return pods
	}

	podsWithRole := func() []*corev1.Pod {
		roleName := matchingKey
		var rolePods []*corev1.Pod
		for i, pod := range pods {
			if len(pod.Labels) != 0 {
				if pod.Labels[constant.RoleLabelKey] == roleName {
					rolePods = append(rolePods, pods[i])
				}
			}
		}
		return rolePods
	}

	podsWithOrdinal := func() ([]*corev1.Pod, error) {
		ordinal, err := strconv.Atoi(matchingKey)
		if err != nil || ordinal < 0 {
			return nil, fmt.Errorf("invalid ordinal matchingKey: %s", matchingKey)
		}

		var ordinalPods []*corev1.Pod
		for i, pod := range pods {
			idx := strings.LastIndex(pod.Name, "-")
			if idx < 0 || idx == len(pod.Name)-1 {
				continue
			}
			podOrdinal, err := strconv.Atoi(pod.Name[idx+1:])
			if err != nil {
				continue
			}
			if podOrdinal == ordinal {
				ordinalPods = append(ordinalPods, pods[i])
			}
		}
		if len(ordinalPods) > 1 {
			var podNames []string
			for _, pod := range ordinalPods {
				podNames = append(podNames, pod.Name)
			}
			return nil, fmt.Errorf("ambiguous ordinal selector matchingKey %s matches multiple pods: %s",
				matchingKey, strings.Join(podNames, ","))
		}
		return ordinalPods, nil
	}

	switch selector {
	case appsv1.AnyReplica:
		return anyPod(), nil
	case appsv1.AllReplicas:
		return allPods(), nil
	case appsv1.RoleSelector:
		return podsWithRole(), nil
	case appsv1.OrdinalSelector:
		return podsWithOrdinal()
	default:
		return nil, fmt.Errorf("unknown pod selector: %s", selector)
	}
}

func resolveTargetPodSelector(spec *appsv1.Action) (appsv1.TargetPodSelector, string) {
	selector := spec.TargetPodSelector
	matchingKey := spec.MatchingKey
	if len(selector) == 0 && spec.Exec != nil && len(spec.Exec.TargetPodSelector) > 0 {
		// back-off to use spec.Exec
		selector = spec.Exec.TargetPodSelector
		matchingKey = spec.Exec.MatchingKey
	}
	return selector, matchingKey
}
