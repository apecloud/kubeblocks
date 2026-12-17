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

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
)

type Options struct {
	// Query observes an existing non-blocking request without executing it.
	Query bool

	// TargetPodName, when set, executes the Action only on the named Pod and
	// overrides the Action's targetPodSelector. The Pod must be present in the
	// lifecycle's Pod list; an unavailable target returns an error without fallback.
	TargetPodName              string
	TimeoutSeconds             *int32
	RetryPolicy                *appsv1.RetryPolicy
	Arguments                  [][]string
	PreConditionObjectSelector client.MatchingLabels

	switchover *switchoverTargets
}

type Lifecycle interface {
	PostProvision(ctx context.Context, cli client.Reader, opts *Options) error

	PreTerminate(ctx context.Context, cli client.Reader, opts *Options) error

	RoleProbe(ctx context.Context, cli client.Reader, opts *Options) ([]byte, error)

	Switchover(ctx context.Context, cli client.Reader, opts *Options, candidate string) error

	MemberJoin(ctx context.Context, cli client.Reader, opts *Options) error

	MemberLeave(ctx context.Context, cli client.Reader, opts *Options) error

	// Readonly(ctx context.Context, cli client.Reader, opts *Options) error

	// Readwrite(ctx context.Context, cli client.Reader, opts *Options) error

	Reconfigure(ctx context.Context, cli client.Reader, opts *Options, args map[string]string) error

	AccountProvision(ctx context.Context, cli client.Reader, opts *Options, statement, user, password string) error

	UserDefined(ctx context.Context, cli client.Reader, opts *Options, name string, action *appsv1.Action, args map[string]string) error
}

func New(namespace, clusterName, compName string, lifecycleActions *appsv1.ComponentLifecycleActions,
	templateVars map[string]string, pod *corev1.Pod, pods []*corev1.Pod) (Lifecycle, error) {
	if len(pods) == 0 {
		return nil, fmt.Errorf("pods must be provided to call lifecycle actions")
	}
	if pod == nil {
		pod = pods[0]
	}
	return &kbagent{
		namespace:        namespace,
		clusterName:      clusterName,
		compName:         compName,
		lifecycleActions: lifecycleActions,
		templateVars:     templateVars,
		pods:             pods,
		pod:              pod,
	}, nil
}
