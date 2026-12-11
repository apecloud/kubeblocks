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
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

func TestKC6TaskEventDuplicate(t *testing.T) {
	ctx := context.Background()
	its := kc6ReplicaITS(t)
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: constant.GetCompEnvCMName(its.Name), Namespace: its.Namespace}}
	store := kc6ReplicaStore(t, its, cm)
	patches := 0
	cli := interceptor.NewClient(store, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if _, ok := obj.(*workloads.InstanceSet); ok {
				return errors.New("task handler used cached ITS")
			}
			return c.Get(ctx, key, obj, opts...)
		},
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			patches++
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	handler := &KBAgentTaskEventHandler{APIReader: store}
	task := proto.TaskEvent{Instance: its.Name, Task: newReplicaTask, Replica: "db-0", Message: "loading"}
	handle := func() error {
		data, err := json.Marshal(task)
		require.NoError(t, err)
		handled, err := handler.Handle(cli, intctrlutil.RequestCtx{Ctx: ctx}, nil, &corev1.Event{
			ReportingController: proto.ProbeEventReportingController, Reason: "task", Message: string(data),
			InvolvedObject: corev1.ObjectReference{Namespace: its.Namespace, FieldPath: proto.ProbeEventFieldPath},
		})
		require.True(t, handled)
		return err
	}
	require.NoError(t, handle())
	require.Equal(t, 1, patches)
	require.NoError(t, handle())
	require.Equal(t, 1, patches)

	task.EndTime = time.Now()
	task.Code, task.Message = 1, "copy failed"
	require.NoError(t, handle())
	require.Equal(t, 2, patches)
	require.NoError(t, handle())
	require.Equal(t, 2, patches)
	failed := &workloads.InstanceSet{}
	require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(its), failed))
	failedStatus, err := GetReplicasStatus(failed)
	require.NoError(t, err)
	require.Equal(t, "copy failed", failedStatus.Status[0].Message)
	require.Equal(t, ptr.To(false), failedStatus.Status[0].DataLoaded)

	task.Code = 0
	require.NoError(t, handle())
	require.Equal(t, 3, patches)
	require.NoError(t, handle())
	require.Equal(t, 3, patches)
	live := &workloads.InstanceSet{}
	require.NoError(t, store.Get(ctx, client.ObjectKeyFromObject(its), live))
	status, err := GetReplicasStatus(live)
	require.NoError(t, err)
	require.Equal(t, ptr.To(true), status.Status[0].DataLoaded)
	require.True(t, status.Status[0].Provisioned)
	require.Empty(t, status.Status[0].Message)

	live.Spec.Replicas = ptr.To[int32](1)
	require.NoError(t, DeleteReplicasStatus(live, []string{task.Replica}, nil))
	require.NoError(t, store.Update(ctx, live))
	task.UID = "old-generation"
	require.ErrorContains(t, handle(), "replica db-0 not found")
	require.Equal(t, 3, patches)
	require.NoError(t, store.Delete(ctx, its))
	require.True(t, apierrors.IsNotFound(handle()))
	require.Equal(t, 3, patches)
}

func TestKC6TaskEventInPlacePointerChange(t *testing.T) {
	ctx := context.Background()
	its := kc6ReplicaITS(t)
	store := kc6ReplicaStore(t, its)
	key := client.ObjectKeyFromObject(its)
	require.NoError(t, updateReplicaStatusFunc(ctx, store, nil, key, "db-0", func(status *ReplicaStatus) error {
		*status.MemberJoined = true
		return nil
	}))
	live := &workloads.InstanceSet{}
	require.NoError(t, store.Get(ctx, key, live))
	status, err := GetReplicasStatus(live)
	require.NoError(t, err)
	require.Equal(t, ptr.To(true), status.Status[0].MemberJoined)
}
