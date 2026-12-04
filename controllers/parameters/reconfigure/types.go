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

package reconfigure

import (
	"fmt"
	"slices"

	"k8s.io/utils/ptr"

	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/parameters/core"
)

const (
	StatusNone           string = "None"           // finished and quit
	StatusRetry          string = "Retry"          // running
	StatusFailed         string = "Failed"         // failed and exited
	StatusFailedAndRetry string = "FailedAndRetry" // failed but can be retried
)

type Status struct {
	Status        string
	Reason        string
	ExpectedCount int32
	SucceedCount  int32
}

func makeStatus(status string, ops ...func(status *Status)) Status {
	ret := Status{
		Status:        status,
		ExpectedCount: core.Unconfirmed,
		SucceedCount:  core.Unconfirmed,
	}
	for _, o := range ops {
		o(&ret)
	}
	return ret
}

func withReason(reason string) func(status *Status) {
	return func(status *Status) {
		status.Reason = reason
	}
}

func withSucceed(succeedCount int32) func(status *Status) {
	return func(status *Status) {
		status.SucceedCount = succeedCount
	}
}

func withExpected(expectedCount int32) func(status *Status) {
	return func(status *Status) {
		status.ExpectedCount = expectedCount
	}
}

type Context struct {
	intctrlutil.RequestCtx
	Client client.Client

	InstanceTemplateName string
	ConfigTemplate       appsv1.ComponentFileTemplate
	ConfigMapName        string
	ConfigHash           *string // the hash of the new configuration content
	ConfigData           map[string]string

	Cluster          *appsv1.Cluster
	ClusterComponent *appsv1.ClusterComponentSpec
	Component        *appsv1.Component
	ITS              *workloads.InstanceSet // TODO: use cluster or component API?

	ConfigDescription *parametersv1alpha1.ComponentConfigDescription
	ParametersDef     *parametersv1alpha1.ParametersDefinitionSpec
	Patch             *core.ConfigPatchInfo
}

func (c *Context) getTargetConfigHash() *string {
	return c.ConfigHash
}

func (c *Context) getTargetReplicas() int {
	if c.InstanceTemplateName != "" {
		if c.ClusterComponent != nil {
			for _, instance := range c.ClusterComponent.Instances {
				if instance.Name == c.InstanceTemplateName {
					return int(ptr.Deref(instance.Replicas, 1))
				}
			}
		}
		return 0
	}
	if c.Component == nil || c.Component.Labels[constant.KBAppShardingNameLabelKey] == "" {
		return int(c.ClusterComponent.Replicas)
	}
	return int(c.Component.Spec.Replicas)
}

func (c *Context) targetConfigs() *[]appsv1.ClusterComponentConfig {
	if c.InstanceTemplateName != "" {
		if c.ClusterComponent != nil {
			return instanceConfigs(c.ClusterComponent.Instances, c.InstanceTemplateName)
		}
		return nil
	}
	if c.Component == nil || c.Component.Labels[constant.KBAppShardingNameLabelKey] == "" {
		return &c.ClusterComponent.Configs
	}
	return &c.Component.Spec.Configs
}

func instanceConfigs(instances []appsv1.InstanceTemplate, name string) *[]appsv1.ClusterComponentConfig {
	index := slices.IndexFunc(instances, func(instance appsv1.InstanceTemplate) bool { return instance.Name == name })
	if index == -1 {
		return nil
	}
	return &instances[index].Configs
}

func (c *Context) TargetConfig() *appsv1.ClusterComponentConfig {
	configs := c.targetConfigs()
	if configs == nil {
		return nil
	}
	index := slices.IndexFunc(*configs, func(config appsv1.ClusterComponentConfig) bool {
		return ptr.Deref(config.Name, "") == c.ConfigTemplate.Name
	})
	if index == -1 {
		return nil
	}
	return &(*configs)[index]
}

// Policy defines the policy of reconfiguring.
type Policy string

const (
	NonePolicy                    Policy = "none"
	RestartPolicy                 Policy = "restart"
	AsyncDynamicReloadPolicy      Policy = "asyncReload"
	SyncDynamicReloadPolicy       Policy = "syncReload"
	DynamicReloadAndRestartPolicy Policy = "dynamicReloadBeginRestart"
)

var (
	policyMap = map[Policy]func(Context) (Status, error){}
)

func registerPolicy(policy Policy, fn func(Context) (Status, error)) {
	policyMap[policy] = fn
}

type Task struct {
	Policy Policy
	Ctx    Context
}

func (t Task) Reconfigure() (Status, error) {
	if policy, ok := policyMap[t.Policy]; ok {
		return policy(t.Ctx)
	}
	return Status{}, fmt.Errorf("not support reload action[%s]", t.Policy)
}
