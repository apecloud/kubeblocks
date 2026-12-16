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

// Switchovers records the remaining targets for each source Pod. An empty
// target list lets a failed member leave retry without switching over again.
type Switchovers map[types.UID]*switchoverTargets

type switchoverTargets struct {
	Role         string            `json:"role"`
	TemplateVars map[string]string `json:"templateVars,omitempty"`
	Pods         []ActionTargetPod `json:"pods"`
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

// Pending reports whether an automatic switchover must still be awaited.
// As with a blocking switchover, a terminal failure is best effort.
func (s Switchovers) Pending(ctx context.Context, cli client.Reader, logger logr.Logger, lfa Lifecycle, pod *corev1.Pod) bool {
	err := lfa.Switchover(ctx, cli, &Options{switchovers: s}, "")
	if errors.Is(err, ErrActionInProgress) {
		return true
	}
	if err == nil {
		logger.Info("succeed to call switchover action", "pod", pod.Name)
	} else if !errors.Is(err, ErrActionNotDefined) {
		logger.Info("failed to call switchover action, ignore it", "pod", pod.Name, "error", err)
	}
	return false
}

func (a *kbagent) automaticSwitchover(ctx context.Context, cli client.Reader, calls Switchovers) error {
	spec := a.lifecycleActions.Switchover
	targets := calls[a.pod.UID]
	resuming := targets != nil
	if !resuming {
		pods, err := a.selectTargetPods(spec, nil)
		if err != nil {
			return err
		}
		if len(pods) == 0 {
			return fmt.Errorf("no available pod to execute switchover")
		}
		targets = &switchoverTargets{Role: a.pod.Labels[constant.RoleLabelKey], TemplateVars: a.templateVars}
		for _, pod := range pods {
			targets.Pods = append(targets.Pods, ActionTargetPod{Name: pod.Name})
		}
		if spec.NonBlocking {
			calls[a.pod.UID] = targets
			return ErrActionInProgress
		}
	}

	// The source role can change before the first query. Both it and the
	// template variables participate in the agent's request fingerprint.
	frozen := *a
	frozen.templateVars = targets.TemplateVars
	var failures []error
	selector, _ := resolveTargetPodSelector(spec)
	remaining := targets.Pods[:0]
	for i := range targets.Pods {
		p := &targets.Pods[i]
		// Never follow a role change to a different agent. A departed target
		// can no longer execute the hook or supply its cached result.
		if !slices.ContainsFunc(a.pods, func(pod *corev1.Pod) bool { return pod.Name == p.Name }) {
			failures = append(failures, fmt.Errorf("switchover target %s disappeared", p.Name))
			continue
		}
		pending, err := p.Call(func(opts *Options) error {
			return frozen.switchover(ctx, cli, opts, targets.Role, "")
		})
		if err != nil {
			failures = append(failures, err)
			if resuming {
				// A transport failure does not establish that the action finished.
				pending = !terminalActionError(err) && !errors.Is(err, ErrActionNotImplemented) && !errors.Is(err, ErrPreconditionFailed)
			} else if selector != appsv1.AllReplicas {
				break
			}
		}
		if pending {
			remaining = append(remaining, *p)
		}
	}
	targets.Pods = remaining
	if len(targets.Pods) > 0 {
		// During a rollout the old agent can still be non-blocking even
		// when the desired action is blocking. Follow its actual response.
		calls[a.pod.UID] = targets
		failures = append(failures, ErrActionInProgress)
	}
	return errors.Join(failures...)
}
