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

// Switchovers records unfinished calls by source Pod UID. During scale-in an
// empty entry marks a completed switchover until the whole batch is ready.
type Switchovers map[types.UID]*switchoverTargets

type switchoverTargets struct {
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

// NonBlockingSwitchover accounts for requests in flight and agents still
// running the previous action definition during a rolling update.
func NonBlockingSwitchover(spec *appsv1.Action, pending bool, pods ...*corev1.Pod) bool {
	return spec.Defined() && (pending || spec.NonBlocking || slices.ContainsFunc(pods, func(p *corev1.Pod) bool {
		return kbagt.IsActionNonBlocking(p, "switchover")
	}))
}

func (c *switchoverTargets) querying() bool {
	return slices.ContainsFunc(c.Pods, func(p ActionTargetPod) bool { return p.Query })
}

// Pending reports whether an automatic switchover must still be awaited.
// As with a blocking switchover, a terminal failure is best effort.
func (s Switchovers) Pending(ctx context.Context, cli client.Reader, logger logr.Logger, lfa Lifecycle, pod *corev1.Pod) bool {
	role := pod.Labels[constant.RoleLabelKey]
	call := s[pod.UID]
	// A role change invalidates all completed targets, including those
	// already dropped from a partial retry. Finish outstanding queries first.
	if call == nil || (call.Role != role && !call.querying()) {
		call = &switchoverTargets{Role: role}
	} else if len(call.Pods) == 0 {
		return false
	}
	err := lfa.Switchover(ctx, cli, &Options{switchover: call}, "")
	if errors.Is(err, ErrActionInProgress) {
		s[pod.UID] = call
		return true
	}
	if call.Role != role {
		delete(s, pod.UID)
		return true
	}
	s[pod.UID] = &switchoverTargets{Role: role}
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
	selector, role := resolveTargetPodSelector(spec)
	if !querying {
		call.Role = a.pod.Labels[constant.RoleLabelKey]
		call.TemplateVars = a.templateVars
		// Busy and missing results permit a fresh Execute. A role selector
		// must not keep dispatching to an agent that lost its role.
		if selector == appsv1.RoleSelector {
			call.Pods = slices.DeleteFunc(call.Pods, func(target ActionTargetPod) bool {
				return !slices.ContainsFunc(a.pods, func(p *corev1.Pod) bool { return p.Name == target.Name && p.Labels[constant.RoleLabelKey] == role })
			})
		}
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
	frozen := *a
	frozen.templateVars = call.TemplateVars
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
			if NonBlockingSwitchover(spec, querying, a.pods[idx]) {
				// The agent may have accepted Execute before its response was lost.
				pending = !terminalActionError(err) && !errors.Is(err, ErrActionNotImplemented) && !errors.Is(err, ErrPreconditionFailed)
				p.Query = pending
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
		if !call.querying() {
			call.TemplateVars = nil
		}
		failures = append(failures, ErrActionInProgress)
	}
	return errors.Join(failures...)
}
