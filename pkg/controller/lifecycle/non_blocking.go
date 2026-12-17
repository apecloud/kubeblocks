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
	"encoding/json"
	"errors"
	"fmt"
	"slices"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	kbagt "github.com/apecloud/kubeblocks/pkg/kbagent"
)

// ActionTargetPod pins a non-blocking call to the agent that accepted it.
type ActionTargetPod struct {
	Name  string `json:"name"`
	Query bool   `json:"query,omitempty"`
}

// Call advances one target. Persist Query before retrying so a missing result
// goes through startup preconditions again on the next reconcile.
func (p *ActionTargetPod) Call(call func(*Options) error) (pending bool, err error) {
	err = IgnoreNotDefined(call(&Options{TargetPodName: p.Name, Query: p.Query}))
	switch {
	case err == nil:
		p.Query = true
	case errors.Is(err, ErrActionInProgress):
		p.Query = true
		return true, nil
	case errors.Is(err, ErrActionBusy):
		return true, nil
	case errors.Is(err, ErrActionResultNotFound):
		p.Query = false
		return true, nil
	case terminalActionError(err):
		p.Query = false
	}
	return false, err
}

func terminalActionError(err error) bool {
	return errors.Is(err, ErrActionFailed) || errors.Is(err, ErrActionTimedOut) || errors.Is(err, ErrActionInternalError)
}

const switchoverAnnotation = "apps.kubeblocks.io/switchover-executions"

// Switchovers tracks calls by source Pod UID, including completed scale-in calls.
type Switchovers map[types.UID]*switchoverTargets

type switchoverTargets struct {
	Name         string            `json:"name,omitempty"`
	Role         string            `json:"role,omitempty"`
	TemplateVars map[string]string `json:"templateVars,omitempty"`
	Pods         []ActionTargetPod `json:"pods,omitempty"`
}

func LoadSwitchovers(owner client.Object) (Switchovers, error) {
	s := Switchovers{}
	if raw := owner.GetAnnotations()[switchoverAnnotation]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &s); err != nil || s == nil {
			return nil, fmt.Errorf("invalid %s on %s", switchoverAnnotation, owner.GetName())
		}
	}
	return s, nil
}

// Save reports whether the owning controller needs to persist a metadata change.
func (s Switchovers) Save(owner client.Object) (bool, error) {
	annotations := owner.GetAnnotations()
	if len(s) == 0 {
		_, found := annotations[switchoverAnnotation]
		delete(annotations, switchoverAnnotation)
		return found, nil
	}
	data, err := json.Marshal(s)
	if err != nil {
		return false, err
	}
	if string(data) == annotations[switchoverAnnotation] {
		return false, nil
	}
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[switchoverAnnotation] = string(data)
	owner.SetAnnotations(annotations)
	return true, nil
}

// Retain drops requests whose source Pod was replaced or is no longer selected.
func (s Switchovers) Retain(pods []*corev1.Pod) {
	for uid := range s {
		if !slices.ContainsFunc(pods, func(pod *corev1.Pod) bool { return pod.UID == uid }) {
			delete(s, uid)
		}
	}
}

// PrepareUpdate determines whether to wait for switchover before reloading
// configuration. Only agents selected for this Pod can affect the order.
func (s Switchovers) PrepareUpdate(spec *appsv1.Action, source *corev1.Pod, pods []*corev1.Pod) bool {
	if !spec.Defined() {
		return false
	}
	if spec.NonBlocking {
		return true
	}
	selector, _ := resolveTargetPodSelector(spec)
	if call := s[source.UID]; call != nil {
		// A blocking replacement cannot answer the old agent's Query. Retry
		// on the current role holders after any other queries finish.
		for i, target := range call.Pods {
			if selector != appsv1.RoleSelector || !target.Query {
				continue
			}
			idx := slices.IndexFunc(pods, func(p *corev1.Pod) bool { return p.Name == target.Name })
			if idx >= 0 {
				async, found := kbagt.ActionNonBlocking(pods[idx], "switchover")
				call.Pods[i].Query = !found || async
			}
		}
		if call.querying() {
			return true
		}
		if selector == appsv1.RoleSelector {
			delete(s, source.UID)
		}
		// Any retries on the same agent. Its current mode determines reload order.
		if selector == appsv1.AnyReplica && len(call.Pods) == 1 {
			return slices.ContainsFunc(pods, func(p *corev1.Pod) bool {
				return p.Name == call.Pods[0].Name && asyncSwitchoverAgent(p)
			})
		}
	}
	targets, _ := SelectTargetPods(pods, source, spec)
	if selector == appsv1.AnyReplica && len(targets) > 0 {
		// Reuse the random selection when executing the action.
		s[source.UID] = &switchoverTargets{Role: source.Labels[constant.RoleLabelKey], Pods: []ActionTargetPod{{Name: targets[0].Name}}}
	}
	return slices.ContainsFunc(targets, asyncSwitchoverAgent)
}

func asyncSwitchoverAgent(pod *corev1.Pod) bool {
	async, _ := kbagt.ActionNonBlocking(pod, "switchover")
	return async
}

func (c *switchoverTargets) querying() bool {
	return slices.ContainsFunc(c.Pods, func(p ActionTargetPod) bool { return p.Query })
}

// PendingUpdate waits for the accepted call before retrying a changed source role.
func (s Switchovers) PendingUpdate(ctx context.Context, logger logr.Logger, lfa Lifecycle, pod *corev1.Pod) bool {
	if s.Pending(ctx, nil, logger, lfa, pod) {
		return true
	}
	role := s[pod.UID].Role
	delete(s, pod.UID)
	return role != pod.Labels[constant.RoleLabelKey]
}

// Pending reports whether an automatic switchover must still be awaited.
// As with a blocking switchover, a terminal failure is best effort.
func (s Switchovers) Pending(ctx context.Context, cli client.Reader, logger logr.Logger, lfa Lifecycle, pod *corev1.Pod) bool {
	call := s[pod.UID]
	if call == nil {
		call = &switchoverTargets{Role: pod.Labels[constant.RoleLabelKey]}
	}
	err := lfa.Switchover(ctx, cli, &Options{switchover: call}, "")
	if errors.Is(err, ErrActionInProgress) {
		// A rejected request alone must not pin the next retry to async ordering.
		if len(call.Pods) > 0 {
			s[pod.UID] = call
		} else {
			delete(s, pod.UID)
		}
		return true
	}
	s[pod.UID] = &switchoverTargets{Role: call.Role}
	if err == nil {
		logger.Info("succeed to call switchover action", "pod", pod.Name)
	} else if !errors.Is(err, ErrActionNotDefined) {
		logger.Info("failed to call switchover action, ignore it", "pod", pod.Name, "error", err)
	}
	return false
}

func (a *kbagent) automaticSwitchover(ctx context.Context, cli client.Reader, call *switchoverTargets) error {
	spec := a.lifecycleActions.Switchover
	// A query must use the accepted request's fingerprint. Finish those queries
	// before retrying Busy or ResultNotFound targets with current parameters.
	querying := call.querying()
	selector, _ := resolveTargetPodSelector(spec)
	frozen := *a
	frozen.templateVars = call.TemplateVars
	if !querying {
		// Revisit all targets after a source role change. AnyReplica can
		// keep its original agent, which serializes Execute retries.
		if call.Role != a.pod.Labels[constant.RoleLabelKey] && selector != appsv1.AnyReplica {
			call.Pods = nil
		}
		call.Role = a.pod.Labels[constant.RoleLabelKey]
		call.TemplateVars = a.templateVars
		frozen.templateVars = a.templateVars
		if len(call.Pods) == 0 {
			pods, err := a.selectTargetPods(spec, nil)
			if err != nil {
				return err
			}
			if len(pods) == 0 {
				return fmt.Errorf("no available pod to execute switchover")
			}
			for _, pod := range pods {
				call.Pods = append(call.Pods, ActionTargetPod{Name: pod.Name})
			}
		}
	}
	var remaining []ActionTargetPod
	var failures []error
	for _, p := range call.Pods {
		if querying && !p.Query {
			remaining = append(remaining, p)
			continue
		}
		idx := slices.IndexFunc(a.pods, func(pod *corev1.Pod) bool { return pod.Name == p.Name })
		if idx < 0 {
			failures = append(failures, fmt.Errorf("switchover target %s disappeared", p.Name))
			continue
		}
		pending, err := p.Call(func(opts *Options) error {
			return frozen.switchover(ctx, cli, opts, call.Role, "")
		})
		if err != nil {
			failures = append(failures, err)
			if querying || spec.NonBlocking || asyncSwitchoverAgent(a.pods[idx]) {
				pending = errors.Is(err, errActionTransport)
				// A role can move before the retry. Query the original request
				// before selecting another holder after a lost Execute response.
				if pending && selector == appsv1.RoleSelector {
					p.Query = true
				}
			} else if selector != appsv1.AllReplicas {
				break
			}
		}
		if pending {
			remaining = append(remaining, p)
		}
	}
	call.Pods = remaining
	if len(remaining) > 0 {
		// After Busy or ResultNotFound, retry on the current role holders.
		if selector == appsv1.RoleSelector && !call.querying() {
			call.Pods = nil
		}
		failures = append(failures, ErrActionInProgress)
	}
	return errors.Join(failures...)
}
