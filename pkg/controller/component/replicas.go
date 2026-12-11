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
	"context"
	"encoding/json"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"github.com/go-logr/logr"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/kbagent"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

const (
	replicaStatusAnnotationKey = "apps.kubeblocks.io/replicas-status"

	// new replicas task & event
	newReplicaTask                           = "newReplica"
	defaultNewReplicaTaskReportPeriodSeconds = 60
)

type ReplicasStatus struct {
	Replicas int32           `json:"replicas"`
	Status   []ReplicaStatus `json:"status"`
}

type ReplicaStatus struct {
	Name              string     `json:"name"`
	Generation        string     `json:"generation"`
	CreationTimestamp time.Time  `json:"creationTimestamp"`
	DeletionTimestamp *time.Time `json:"deletionTimestamp,omitempty"`
	Message           string     `json:"message,omitempty"`
	Provisioned       bool       `json:"provisioned,omitempty"`
	DataLoaded        *bool      `json:"dataLoaded,omitempty"`
	MemberJoined      *bool      `json:"memberJoined,omitempty"`
	MemberLeft        *bool      `json:"memberLeft,omitempty"`
	Reconfigured      *string    `json:"reconfigured,omitempty"` // TODO: component status
}

// Find returns the existing entry for a replica.
func (s *ReplicasStatus) Find(name string) *ReplicaStatus {
	for i := range s.Status {
		if s.Status[i].Name == name {
			return &s.Status[i]
		}
	}
	return nil
}

func BuildReplicasStatus(running, proto *workloads.InstanceSet) {
	if running == nil || proto == nil {
		return
	}
	message, ok := running.Annotations[replicaStatusAnnotationKey]
	if !ok {
		delete(proto.Annotations, replicaStatusAnnotationKey)
		return
	}
	if proto.Annotations == nil {
		proto.Annotations = make(map[string]string)
	}
	proto.Annotations[replicaStatusAnnotationKey] = message
}

func NewReplicasStatus(its *workloads.InstanceSet, replicas []string, hasMemberJoin, hasDataAction bool) error {
	loaded := func() *bool {
		if hasDataAction {
			return ptr.To(false)
		}
		return nil
	}()
	joined := func() *bool {
		if hasMemberJoin {
			return ptr.To(false)
		}
		return nil
	}()
	return UpdateReplicasStatusFunc(its, func(status *ReplicasStatus) error {
		status.Replicas = *its.Spec.Replicas
		if status.Status == nil {
			status.Status = make([]ReplicaStatus, 0)
		}
		for _, name := range replicas {
			if slices.ContainsFunc(status.Status, func(s ReplicaStatus) bool {
				return s.Name == name
			}) {
				continue
			}
			status.Status = append(status.Status, ReplicaStatus{
				Name:              name,
				Generation:        compGenerationFromITS(its),
				CreationTimestamp: time.Now(),
				Provisioned:       false,
				DataLoaded:        loaded,
				MemberJoined:      joined,
			})
		}
		return nil
	})
}

func DeleteReplicasStatus(its *workloads.InstanceSet, replicas []string, f func(status ReplicaStatus)) error {
	return UpdateReplicasStatusFunc(its, func(status *ReplicasStatus) error {
		status.Replicas = *its.Spec.Replicas
		status.Status = slices.DeleteFunc(status.Status, func(s ReplicaStatus) bool {
			if slices.Contains(replicas, s.Name) {
				if f != nil {
					f(s)
				}
				return true
			}
			return false
		})
		return nil
	})
}

func StatusReplicasStatus(its *workloads.InstanceSet, replicas []string, hasMemberJoin, hasDataAction bool) error {
	loaded := func() *bool {
		if hasDataAction {
			return ptr.To(true)
		}
		return nil
	}()
	joined := func() *bool {
		if hasMemberJoin {
			return ptr.To(true)
		}
		return nil
	}()
	return UpdateReplicasStatusFunc(its, func(status *ReplicasStatus) error {
		status.Replicas = *its.Spec.Replicas
		if status.Status == nil {
			status.Status = make([]ReplicaStatus, 0)
		}
		for _, replica := range replicas {
			i := slices.IndexFunc(status.Status, func(s ReplicaStatus) bool {
				return s.Name == replica
			})
			if i >= 0 {
				status.Status[i].Provisioned = true
			} else {
				status.Status = append(status.Status, ReplicaStatus{
					Name:              replica,
					Generation:        compGenerationFromITS(its),
					CreationTimestamp: its.CreationTimestamp.Time,
					Provisioned:       true,
					DataLoaded:        loaded,
					MemberJoined:      joined,
				})
			}
		}
		return nil
	})
}

func UpdateReplicasStatusFunc(its *workloads.InstanceSet, f func(status *ReplicasStatus) error) error {
	if f == nil {
		return nil
	}

	status, err := GetReplicasStatus(its)
	if err != nil {
		return err
	}

	if err = f(&status); err != nil {
		return err
	}

	return setReplicasStatus(its, status)
}

// ReplicasStatusPatchResult identifies the snapshot read or returned by the API server.
// BaseRV is set only for the attempt whose patch succeeded.
type ReplicasStatusPatchResult struct {
	LatestITS *workloads.InstanceSet
	Patched   bool
	BaseRV    string
}

// PatchReplicasStatusFunc applies a delta to the latest replicas-status annotation.
// mutate can run again after a conflict and must have no external side effects.
func PatchReplicasStatusFunc(ctx context.Context, cli client.Client, reader client.Reader, key client.ObjectKey,
	mutate func(*ReplicasStatus) (bool, error)) (ReplicasStatusPatchResult, error) {
	if reader == nil {
		reader = cli
	}
	var result ReplicasStatusPatchResult
	attempts := 0
	backoff := wait.Backoff{Steps: 5, Duration: 50 * time.Millisecond, Factor: 2.0, Jitter: 0.1}
	err := wait.ExponentialBackoffWithContext(ctx, backoff, func(ctx context.Context) (bool, error) {
		attempts++
		latest := &workloads.InstanceSet{}
		if err := reader.Get(ctx, key, latest); err != nil {
			return false, err
		}
		if latest.ResourceVersion == "" {
			return false, fmt.Errorf("cannot patch replicas status of %s without a resourceVersion", key)
		}
		status, err := GetReplicasStatus(latest)
		if err != nil {
			return false, err
		}
		changed, err := mutate(&status)
		if err != nil {
			return false, err
		}
		if !changed {
			result.LatestITS = latest
			return true, nil
		}
		base := latest.DeepCopy()
		if err := setReplicasStatus(latest, status); err != nil {
			return false, err
		}
		patch := client.MergeFromWithOptions(base, client.MergeFromWithOptimisticLock{})
		if err := cli.Patch(ctx, latest, patch); err != nil {
			if apierrors.IsConflict(err) && attempts < backoff.Steps {
				return false, nil
			}
			return false, err
		}
		result = ReplicasStatusPatchResult{LatestITS: latest, Patched: true, BaseRV: base.ResourceVersion}
		return true, nil
	})
	return result, err
}

func GetReplicasStatusFunc(its *workloads.InstanceSet, f func(ReplicaStatus) bool) ([]string, error) {
	if f == nil {
		return nil, nil
	}
	status, err := GetReplicasStatus(its)
	if err != nil {
		return nil, err
	}
	replicas := make([]string, 0)
	for _, s := range status.Status {
		if f(s) {
			replicas = append(replicas, s.Name)
		}
	}
	return replicas, nil
}

func NewReplicaTask(compName, uid string, source *corev1.Pod, replicas []string) (map[string]string, error) {
	port, err := intctrlutil.GetPortByName(*source, kbagent.ContainerName, kbagent.DefaultStreamingPortName)
	if err != nil {
		return nil, err
	}
	task := proto.Task{
		Instance:            compName,
		Task:                newReplicaTask,
		UID:                 uid,
		Replicas:            strings.Join(replicas, ","),
		NotifyAtFinish:      true,
		ReportPeriodSeconds: defaultNewReplicaTaskReportPeriodSeconds,
		NewReplica: &proto.NewReplicaTask{
			Remote:   intctrlutil.PodFQDN(source.Namespace, compName, source.Name),
			Port:     port,
			Replicas: strings.Join(replicas, ","),
		},
	}
	return buildKBAgentTaskEnv(task)
}

func compGenerationFromITS(its *workloads.InstanceSet) string {
	if its == nil {
		return ""
	}
	annotations := its.Annotations
	if annotations == nil {
		return ""
	}
	return annotations[constant.KubeBlocksGenerationKey]
}

// GetReplicasStatus reads the replica count and ordered entries from an InstanceSet.
func GetReplicasStatus(its *workloads.InstanceSet) (ReplicasStatus, error) {
	if its == nil {
		return ReplicasStatus{}, nil
	}
	annotations := its.GetAnnotations()
	if annotations == nil {
		return ReplicasStatus{}, nil
	}
	message, ok := annotations[replicaStatusAnnotationKey]
	if !ok {
		return ReplicasStatus{}, nil
	}
	status := &ReplicasStatus{}
	err := json.Unmarshal([]byte(message), &status)
	if err != nil {
		return ReplicasStatus{}, err
	}
	return *status, nil
}

func setReplicasStatus(its *workloads.InstanceSet, status ReplicasStatus) error {
	if its == nil {
		return nil
	}
	out, err := json.Marshal(&status)
	if err != nil {
		return err
	}
	annotations := its.GetAnnotations()
	if annotations == nil {
		annotations = make(map[string]string)
	}
	annotations[replicaStatusAnnotationKey] = string(out)
	its.SetAnnotations(annotations)
	return nil
}

func handleNewReplicaTaskEvent(logger logr.Logger, ctx context.Context, cli client.Client, reader client.Reader, namespace string, event proto.TaskEvent) error {
	key := types.NamespacedName{
		Namespace: namespace,
		Name:      event.Instance,
	}
	var err error
	finished := !event.EndTime.IsZero()
	switch {
	case finished && event.Code == 0:
		err = handleNewReplicaTaskEvent4Finished(ctx, cli, reader, key, event)
	case finished:
		err = handleNewReplicaTaskEvent4Failed(ctx, cli, reader, key, event)
	default:
		err = handleNewReplicaTaskEvent4Unfinished(ctx, cli, reader, key, event)
	}
	if err != nil {
		logger.Error(err, "handle new replica task event failed",
			"code", event.Code, "finished", finished, "message", event.Message)
	} else {
		logger.Info("handle new replica task event success",
			"code", event.Code, "finished", finished, "message", event.Message)
	}
	return err
}

func handleNewReplicaTaskEvent4Finished(ctx context.Context, cli client.Client, reader client.Reader, key client.ObjectKey, event proto.TaskEvent) error {
	// A late event for a deleted workload must not change the task ConfigMap.
	if reader == nil {
		reader = cli
	}
	if err := reader.Get(ctx, key, &workloads.InstanceSet{}); err != nil {
		return err
	}
	if err := func() error {
		envKey := types.NamespacedName{
			Namespace: key.Namespace,
			Name:      constant.GetCompEnvCMName(key.Name),
		}
		obj := &corev1.ConfigMap{}
		err := cli.Get(ctx, envKey, obj)
		if err != nil {
			return err
		}

		parameters, err := updateKBAgentTaskEnv(obj.Data, func(task proto.Task) *proto.Task {
			if task.Task == newReplicaTask {
				replicas := strings.Split(task.Replicas, ",")
				replicas = slices.DeleteFunc(replicas, func(r string) bool {
					return r == event.Replica
				})
				if len(replicas) == 0 {
					return nil
				}
				task.Replicas = strings.Join(replicas, ",")
				if task.NewReplica != nil {
					task.NewReplica.Replicas = task.Replicas
				}
			}
			return &task
		})
		if err != nil {
			return err
		}
		if parameters == nil {
			return nil // do nothing
		}

		if obj.Data == nil {
			obj.Data = make(map[string]string)
		}
		for k, v := range parameters {
			obj.Data[k] = v
		}
		return cli.Update(ctx, obj)
	}(); err != nil {
		return err
	}
	return updateReplicaStatusFunc(ctx, cli, reader, key, event.Replica, func(status *ReplicaStatus) error {
		status.Message = ""
		status.Provisioned = true
		status.DataLoaded = ptr.To(true)
		return nil
	})
}

func handleNewReplicaTaskEvent4Unfinished(ctx context.Context, cli client.Client, reader client.Reader, key client.ObjectKey, event proto.TaskEvent) error {
	return updateReplicaStatusFunc(ctx, cli, reader, key, event.Replica, func(status *ReplicaStatus) error {
		status.Message = event.Message
		status.Provisioned = true
		status.DataLoaded = ptr.To(false)
		return nil
	})
}

func handleNewReplicaTaskEvent4Failed(ctx context.Context, cli client.Client, reader client.Reader, key client.ObjectKey, event proto.TaskEvent) error {
	return updateReplicaStatusFunc(ctx, cli, reader, key, event.Replica, func(status *ReplicaStatus) error {
		status.Message = event.Message
		status.Provisioned = true
		return nil
	})
}

func updateReplicaStatusFunc(ctx context.Context, cli client.Client, reader client.Reader, key client.ObjectKey,
	replicaName string, f func(*ReplicaStatus) error) error {
	_, err := PatchReplicasStatusFunc(ctx, cli, reader, key, func(status *ReplicasStatus) (bool, error) {
		replica := status.Find(replicaName)
		if replica == nil {
			return false, fmt.Errorf("replica %s not found", replicaName)
		}
		if f == nil {
			return false, nil
		}
		before := replica.deepCopy()
		if err := f(replica); err != nil {
			return false, err
		}
		return !reflect.DeepEqual(before, *replica), nil
	})
	return err
}

func (s ReplicaStatus) deepCopy() ReplicaStatus {
	s.DeletionTimestamp = clonePointer(s.DeletionTimestamp)
	s.DataLoaded = clonePointer(s.DataLoaded)
	s.MemberJoined = clonePointer(s.MemberJoined)
	s.MemberLeft = clonePointer(s.MemberLeft)
	s.Reconfigured = clonePointer(s.Reconfigured)
	return s
}

func clonePointer[T any](p *T) *T {
	if p == nil {
		return nil
	}
	return ptr.To(*p)
}
