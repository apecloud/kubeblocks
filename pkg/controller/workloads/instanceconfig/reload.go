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

package instanceconfig

import (
	"errors"
	"fmt"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/kubebuilderx"
	"github.com/apecloud/kubeblocks/pkg/controller/lifecycle"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	kbagt "github.com/apecloud/kubeblocks/pkg/kbagent"
)

type actionFactory func(*kbappsv1.Action) (lifecycle.Lifecycle, error)

func synchronousReload(config workloads.ConfigTemplate) bool {
	action := config.Reconfigure
	return action != nil && action.Exec != nil && !action.NonBlocking
}

// Reconcile runs mounted configuration changes in spec order. The Pod update
// policy decides whether success is published in place or by a replacement.
func Reconcile(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, pending []workloads.ConfigTemplate,
	recreate bool, observed *[]workloads.InstanceConfigStatus, newAction actionFactory) (kubebuilderx.Result, error) {
	if res, err := selectPodReloads(pending, pod); err != nil || res != kubebuilderx.Continue {
		return res, err
	}
	configs, hasReload := configsForPass(pending, recreate)
	var hashes map[string]string
	if hasReload {
		var err error
		hashes, err = readHashes(pod)
		if err != nil {
			return kubebuilderx.Continue, err
		}
		// A batch can fail after changing some values. Commit invalidation
		// before the first call, even when the old Pod is due for replacement.
		if invalidateHashes(hashes, configs) {
			if observed != nil {
				discardInvalidated(observed, hashes)
			}
			return updateHashes(tree, pod, hashes)
		}
	}

	for _, config := range configs {
		if config.Reconfigure == nil {
			continue
		}
		res, err := runAction(tree, pod, config, recreate, observed, newAction)
		if err != nil || res != kubebuilderx.Continue {
			return res, err
		}
	}

	// Publishing hashes on an old Pod could cancel a policy-required replacement.
	if recreate || !hasReload {
		return kubebuilderx.Continue, nil
	}
	for _, config := range configs {
		hashes[config.Name] = ptr.Deref(config.ConfigHash, "")
	}
	return updateHashes(tree, pod, hashes)
}

// Commit each in-place reload before processing the next configuration. All
// actions preceding a replacement must finish in the pass that deletes the Pod.
func configsForPass(pending []workloads.ConfigTemplate, recreate bool) ([]workloads.ConfigTemplate, bool) {
	for i, config := range pending {
		if synchronousReload(config) {
			if recreate {
				return pending, true
			}
			return pending[:i+1], true
		}
	}
	return pending, false
}

func runAction(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, config workloads.ConfigTemplate,
	recreate bool, observed *[]workloads.InstanceConfigStatus, newAction actionFactory) (kubebuilderx.Result, error) {
	if !synchronousReload(config) {
		err := invoke(tree, config, newAction, "")
		if errors.Is(err, lifecycle.ErrPreconditionFailed) {
			return kubebuilderx.Continue, intctrlutil.NewDelayedRequeueError(time.Second,
				fmt.Sprintf("replicas not up-to-date when reconfiguring: %s", err.Error()))
		}
		if errors.Is(err, lifecycle.ErrActionNotDefined) {
			return kubebuilderx.Continue, nil
		}
		return kubebuilderx.Continue, err
	}

	// Lifecycle skips Pods without an agent. Allow a planned replacement to
	// install the agent, but never confirm a skipped in-place action.
	if _, err := intctrlutil.GetPortByName(*pod, kbagt.ContainerName, kbagt.DefaultHTTPPortName); err != nil {
		if recreate {
			return kubebuilderx.Continue, nil
		}
		return kubebuilderx.RetryAfter(time.Second), nil
	}
	err := invoke(tree, config, newAction, pod.Name)
	if errors.Is(err, lifecycle.ErrPreconditionFailed) {
		return kubebuilderx.RetryAfter(time.Second), nil
	}
	if observed != nil {
		updateReloadError(observed, config, err)
	}
	if err != nil {
		// Returning the action error would discard the status change at Commit.
		return kubebuilderx.RetryAfter(5 * time.Second), nil
	}
	return kubebuilderx.Continue, nil
}

func updateHashes(tree *kubebuilderx.ObjectTree, pod *corev1.Pod, hashes map[string]string) (kubebuilderx.Result, error) {
	updated := pod.DeepCopy()
	if err := writeHashes(updated, hashes); err != nil {
		return kubebuilderx.Continue, err
	}
	return kubebuilderx.RetryAfter(0), tree.Update(updated)
}

func invoke(tree *kubebuilderx.ObjectTree, config workloads.ConfigTemplate, newAction actionFactory, podName string) error {
	action, err := newAction(config.Reconfigure)
	if err != nil {
		return err
	}
	opts := reconfigureOptions(config, podName)
	if config.ReconfigureActionName == "" {
		return action.Reconfigure(tree.Context, nil, opts, config.Parameters)
	}
	return action.UserDefined(tree.Context, nil, opts, config.ReconfigureActionName, config.Reconfigure, config.Parameters)
}

func reconfigureOptions(config workloads.ConfigTemplate, podName string) *lifecycle.Options {
	opts := &lifecycle.Options{Arguments: config.ReconfigureArgs}
	selector := reloadSelector(config.Reconfigure)
	if podName != "" && (selector == kbappsv1.AnyReplica || selector == kbappsv1.AllReplicas || selectiveReload(config)) {
		// Run on the admitted Pod whose hash and status we update.
		opts.TargetPodName = podName
	} else if len(opts.Arguments) == 0 {
		return nil
	}
	return opts
}
