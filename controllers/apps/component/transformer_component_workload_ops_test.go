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
	"errors"
	"testing"

	"github.com/go-logr/logr/funcr"
	"github.com/golang/mock/gomock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	kbacli "github.com/apecloud/kubeblocks/pkg/kbagent/client"
	"github.com/apecloud/kubeblocks/pkg/kbagent/proto"
)

func kc6WorkloadITS(t *testing.T, rv string, replicas int32, rows ...component.ReplicaStatus) *workloads.InstanceSet {
	t.Helper()
	its := &workloads.InstanceSet{
		ObjectMeta: metav1.ObjectMeta{Name: "db-mysql", Namespace: "default", ResourceVersion: rv},
		Spec:       workloads.InstanceSetSpec{Replicas: ptr.To(replicas)},
	}
	require.NoError(t, component.UpdateReplicasStatusFunc(its, func(s *component.ReplicasStatus) error {
		s.Replicas, s.Status = replicas, rows
		return nil
	}))
	return its
}

func kc6Status(t *testing.T, its *workloads.InstanceSet) component.ReplicasStatus {
	t.Helper()
	s, err := component.GetReplicasStatus(its)
	require.NoError(t, err)
	return s
}

func TestKC6SyncReplicasStatusAfterPatch(t *testing.T) {
	running := kc6WorkloadITS(t, "10", 3, component.ReplicaStatus{Name: "a"}, component.ReplicaStatus{Name: "deleted"})
	protoITS := kc6WorkloadITS(t, "", 5,
		component.ReplicaStatus{Name: "deleted"}, component.ReplicaStatus{Name: "local-1"},
		component.ReplicaStatus{Name: "a", Provisioned: true}, component.ReplicaStatus{Name: "local-2"})
	live := kc6WorkloadITS(t, "12", 3, component.ReplicaStatus{Name: "remote"},
		component.ReplicaStatus{Name: "a", Message: "latest progress", MemberJoined: ptr.To(true), DataLoaded: ptr.To(false)})
	live.Annotations["other-controller"] = "concurrent"
	require.NoError(t, syncReplicasStatusAfterPatch(running, protoITS, component.ReplicasStatusPatchResult{
		LatestITS: live, Patched: true, BaseRV: "11",
	}))
	require.Equal(t, kc6Status(t, live), kc6Status(t, running))
	require.NotContains(t, running.Annotations, "other-controller")
	require.Equal(t, "10", running.ResourceVersion)
	require.Equal(t, component.ReplicasStatus{Replicas: 5, Status: []component.ReplicaStatus{
		{Name: "remote"}, {Name: "a", Message: "latest progress", MemberJoined: ptr.To(true), DataLoaded: ptr.To(false), Provisioned: true},
		{Name: "local-1"}, {Name: "local-2"},
	}}, kc6Status(t, protoITS))
}

func TestKC6SyncReplicasStatusResourceVersion(t *testing.T) {
	running := kc6WorkloadITS(t, "10", 1)
	for _, tt := range []struct {
		base, latest, want string
		patched            bool
	}{
		{"10", "11", "11", true},
		{"11", "12", "12", true},
		{"13", "14", "12", true},
		{"12", "15", "12", false},
		{"", "16", "12", false},
		{"", "17", "12", true},
	} {
		live := kc6WorkloadITS(t, tt.latest, 1, component.ReplicaStatus{Name: tt.latest})
		require.NoError(t, syncReplicasStatusAfterPatch(running, nil, component.ReplicasStatusPatchResult{
			LatestITS: live, Patched: tt.patched, BaseRV: tt.base,
		}))
		require.Equal(t, tt.want, running.ResourceVersion)
		require.Equal(t, kc6Status(t, live), kc6Status(t, running))
	}
}

const kc6PodA = "db-mysql-0"
const kc6PodB = "db-mysql-1"

type kc6MemberFixture struct {
	ops              *componentWorkloadOps
	store            client.WithWatch
	apiGets, patches int
	beforePatch      func() error
}

func newKC6MemberFixture(t *testing.T, joined bool, names []string, pods ...string) *kc6MemberFixture {
	t.Helper()
	comp, synth, scheme := componentConfigFixture(t)
	synth.LifecycleActions.MemberJoin = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"join"}}}
	synth.LifecycleActions.MemberLeave = &appsv1.Action{Exec: &appsv1.ExecAction{Command: []string{"leave"}}}
	var rows []component.ReplicaStatus
	for _, name := range names {
		rows = append(rows, component.ReplicaStatus{Name: name, Provisioned: joined, MemberJoined: ptr.To(joined)})
	}
	its := kc6WorkloadITS(t, "10", int32(len(rows)), rows...)
	objects := []client.Object{its}
	for _, name := range pods {
		objects = append(objects, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: its.Namespace, Labels: comp.Labels}})
	}
	f := &kc6MemberFixture{store: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()}
	reader := interceptor.NewClient(f.store, interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			f.apiGets++
			return c.Get(ctx, key, obj, opts...)
		},
	})
	cli := interceptor.NewClient(f.store, interceptor.Funcs{
		Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			f.patches++
			if f.beforePatch != nil {
				if err := f.beforePatch(); err != nil {
					return err
				}
			}
			return c.Patch(ctx, obj, patch, opts...)
		},
	})
	f.ops = &componentWorkloadOps{
		transCtx: &componentTransformContext{Context: context.Background()},
		cli:      cli, apiReader: reader, component: comp, synthesizeComp: synth,
		runningITS: its.DeepCopy(), protoITS: its.DeepCopy(),
		runningItsPodNameSet: sets.New(names...), desiredCompPodNameSet: sets.New(names...),
	}
	if joined {
		f.ops.desiredCompPodNameSet = sets.New[string]()
		f.ops.protoITS.Spec.Replicas = ptr.To[int32](0)
		synth.Replicas = 0
	}
	return f
}

func (f *kc6MemberFixture) live(t *testing.T) *workloads.InstanceSet {
	t.Helper()
	live := &workloads.InstanceSet{}
	require.NoError(t, f.store.Get(context.Background(), client.ObjectKeyFromObject(f.ops.runningITS), live))
	return live
}

func (f *kc6MemberFixture) conflictOnce(t *testing.T) {
	t.Helper()
	f.beforePatch = func() error {
		if f.patches != 1 {
			return nil
		}
		// Make the first patch's RV stale, just as an unrelated update would.
		live := f.live(t)
		live.Spec.MinReadySeconds++
		return f.store.Update(context.Background(), live)
	}
}

func kc6MockActions(t *testing.T, count int, action func(proto.ActionRequest) proto.ActionResponse) {
	t.Helper()
	mock := kbacli.NewMockClient(gomock.NewController(t))
	mock.EXPECT().Action(gomock.Any(), gomock.Any()).Times(count).DoAndReturn(func(_ context.Context, req proto.ActionRequest) (proto.ActionResponse, error) {
		return action(req), nil
	})
	kbacli.SetMockClient(mock, nil)
	t.Cleanup(kbacli.UnsetMockClient)
}

func TestKC6JoinPersistsPerPod(t *testing.T) {
	for _, partial := range []bool{false, true} {
		names := []string{kc6PodA}
		name := "conflict"
		if partial {
			names = append(names, kc6PodB)
			name = "second pod missing"
		}
		t.Run(name, func(t *testing.T) {
			f := newKC6MemberFixture(t, false, names, kc6PodA)
			f.conflictOnce(t)
			kc6MockActions(t, 1, func(req proto.ActionRequest) proto.ActionResponse {
				require.Equal(t, "memberJoin", req.Action)
				require.Equal(t, kc6PodA, req.Parameters["KB_JOIN_MEMBER_POD_NAME"])
				return proto.ActionResponse{}
			})
			err := f.ops.joinMember4ScaleOut()
			if partial {
				require.True(t, intctrlutil.IsRequeueError(err), "%v", err)
				require.ErrorContains(t, err, kc6PodB)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, 2, f.patches)
			require.Equal(t, 3, f.apiGets) // one preflight, two attempts
			require.Equal(t, "10", f.ops.runningITS.ResourceVersion)
			live := f.live(t)
			require.Equal(t, int32(1), live.Spec.MinReadySeconds)
			s := kc6Status(t, live)
			require.Equal(t, ptr.To(true), s.Status[0].MemberJoined)
			require.True(t, s.Status[0].Provisioned)
			require.Equal(t, s, kc6Status(t, f.ops.runningITS))
			require.Equal(t, s, kc6Status(t, f.ops.protoITS))
		})
	}
}

func TestKC6JoinPersistenceFailure(t *testing.T) {
	f := newKC6MemberFixture(t, false, []string{kc6PodA, kc6PodB}, kc6PodA, kc6PodB)
	f.beforePatch = func() error {
		if f.patches == 1 {
			return errors.New("write denied")
		}
		return nil
	}
	var logs string
	f.ops.transCtx.Logger = funcr.New(func(_, line string) { logs += line }, funcr.Options{})
	kc6MockActions(t, 2, func(proto.ActionRequest) proto.ActionResponse { return proto.ActionResponse{} })
	err := f.ops.joinMember4ScaleOut()
	require.True(t, intctrlutil.IsRequeueError(err), "%v", err)
	require.ErrorContains(t, err, kc6PodA)
	require.ErrorContains(t, err, "write denied")
	require.NotContains(t, err.Error(), "some replicas have not joined")
	require.Contains(t, logs, "write denied")
	require.Contains(t, logs, kc6PodA)
	require.Equal(t, 2, f.patches)
	require.Equal(t, ptr.To(false), kc6Status(t, f.live(t)).Status[0].MemberJoined)
	require.Equal(t, ptr.To(true), kc6Status(t, f.live(t)).Status[1].MemberJoined)
	require.Equal(t, ptr.To(true), kc6Status(t, f.ops.protoITS).Status[0].MemberJoined)
}

func TestKC6JoinDoesNotResurrectDeletedReplica(t *testing.T) {
	f := newKC6MemberFixture(t, false, []string{kc6PodA}, kc6PodA)
	kc6MockActions(t, 1, func(proto.ActionRequest) proto.ActionResponse {
		live := f.live(t)
		require.NoError(t, component.DeleteReplicasStatus(live, []string{kc6PodA}, nil))
		require.NoError(t, f.store.Update(context.Background(), live))
		return proto.ActionResponse{}
	})
	require.NoError(t, f.ops.joinMember4ScaleOut())
	require.Zero(t, f.patches)
	require.Empty(t, kc6Status(t, f.live(t)).Status)
	require.Empty(t, kc6Status(t, f.ops.protoITS).Status)
	require.Equal(t, "10", f.ops.runningITS.ResourceVersion)
}

func TestKC6WorkloadReaderIsPerReconciler(t *testing.T) {
	f := newKC6MemberFixture(t, false, []string{kc6PodA}, kc6PodA)
	live := f.live(t)
	require.NoError(t, component.UpdateReplicasStatusFunc(live, func(s *component.ReplicasStatus) error {
		s.Status[0].MemberJoined = ptr.To(true)
		return nil
	}))
	require.NoError(t, f.store.Update(context.Background(), live))
	other := newKC6MemberFixture(t, false, []string{kc6PodA}, kc6PodA)
	first := (&ComponentReconciler{Client: f.ops.cli, APIReader: f.ops.apiReader}).workloadTransformer()
	second := (&ComponentReconciler{Client: other.ops.cli, APIReader: other.ops.apiReader}).workloadTransformer()
	otherLive := other.live(t)
	component.BuildReplicasStatus(live, otherLive)
	require.NoError(t, other.store.Update(context.Background(), otherLive))
	kc6MockActions(t, 0, nil)
	run := func() error {
		return first.handleWorkloadUpdate(f.ops.transCtx, nil, f.ops.synthesizeComp, f.ops.component, f.ops.runningITS, f.ops.protoITS)
	}
	require.NoError(t, run()) // stale cached candidate, live already joined
	require.Equal(t, 1, f.apiGets)
	require.Zero(t, other.apiGets)
	require.NoError(t, second.handleWorkloadUpdate(other.ops.transCtx, nil, other.ops.synthesizeComp, other.ops.component, other.ops.runningITS, other.ops.protoITS))
	require.Equal(t, 1, other.apiGets)
	require.NoError(t, run()) // no candidate
	require.Equal(t, 1, f.apiGets)
	require.Zero(t, f.patches)
	require.Equal(t, "10", f.ops.runningITS.ResourceVersion)
}

func TestKC6LeavePersistsOnlyOnSuccess(t *testing.T) {
	for _, tt := range []struct {
		name          string
		defined       bool
		responseError error
		wantPatches   int
	}{
		{"undefined", false, nil, 0},
		{"agent reports not defined", true, proto.ErrNotDefined, 0},
		{"failed", true, proto.ErrFailed, 0},
		{"success after conflict", true, nil, 2},
	} {
		t.Run(tt.name, func(t *testing.T) {
			f := newKC6MemberFixture(t, true, []string{kc6PodA}, kc6PodA)
			if !tt.defined {
				f.ops.synthesizeComp.LifecycleActions.MemberLeave = nil
				kc6MockActions(t, 0, nil)
			} else {
				kc6MockActions(t, 1, func(req proto.ActionRequest) proto.ActionResponse {
					require.Equal(t, "memberLeave", req.Action)
					require.Equal(t, kc6PodA, req.Parameters["KB_LEAVE_MEMBER_POD_NAME"])
					if tt.responseError != nil {
						return proto.ActionResponse{Error: proto.Error2Type(tt.responseError)}
					}
					return proto.ActionResponse{}
				})
			}
			f.conflictOnce(t)
			err := f.ops.scaleIn()
			if tt.responseError == proto.ErrFailed {
				require.True(t, intctrlutil.IsRequeueError(err), "%v", err)
			} else {
				require.NoError(t, err)
			}
			require.Equal(t, tt.wantPatches, f.patches)
			if !tt.defined {
				require.Zero(t, f.apiGets)
			}
			s := kc6Status(t, f.live(t))
			if tt.wantPatches > 0 {
				require.Equal(t, ptr.To(true), s.Status[0].MemberLeft)
			} else {
				require.Nil(t, s.Status[0].MemberLeft)
			}
			require.Empty(t, kc6Status(t, f.ops.protoITS).Status)
			require.Equal(t, s, kc6Status(t, f.ops.runningITS))
		})
	}
}

func TestKC6LeavePartialSuccessSkipsReplay(t *testing.T) {
	f := newKC6MemberFixture(t, true, []string{kc6PodA, kc6PodB}, kc6PodA, kc6PodB)
	stale := f.ops.runningITS.DeepCopy()
	f.conflictOnce(t)
	var called []string
	kc6MockActions(t, 3, func(req proto.ActionRequest) proto.ActionResponse {
		name := req.Parameters["KB_LEAVE_MEMBER_POD_NAME"]
		called = append(called, name)
		if name == kc6PodB && len(called) == 2 {
			return proto.ActionResponse{Error: proto.Error2Type(proto.ErrFailed), Message: "still busy"}
		}
		return proto.ActionResponse{}
	})
	err := f.ops.scaleIn()
	require.True(t, intctrlutil.IsRequeueError(err), "%v", err)
	require.Equal(t, ptr.To(true), kc6Status(t, f.live(t)).Status[0].MemberLeft)
	require.Nil(t, kc6Status(t, f.live(t)).Status[1].MemberLeft)
	require.Empty(t, kc6Status(t, f.ops.protoITS).Status)
	f.ops.runningITS, f.ops.protoITS = stale, stale.DeepCopy()
	f.ops.protoITS.Spec.Replicas = ptr.To[int32](0)
	require.NoError(t, f.ops.scaleIn())
	require.Equal(t, []string{kc6PodA, kc6PodB, kc6PodB}, called)
	require.Equal(t, 3, f.patches)
	require.Equal(t, 5, f.apiGets) // two preflights, three patch attempts
	require.Empty(t, kc6Status(t, f.ops.protoITS).Status)
	f.ops.protoITS = f.live(t)
	f.ops.protoITS.Spec.Replicas = ptr.To[int32](0)
	require.NoError(t, f.ops.scaleIn())
	require.Equal(t, 5, f.apiGets) // both already left
}

func TestKC6JoinWithoutExecutablePod(t *testing.T) {
	t.Run("pod not created", func(t *testing.T) {
		f := newKC6MemberFixture(t, false, []string{kc6PodA})
		kc6MockActions(t, 0, nil)
		err := f.ops.joinMember4ScaleOut()
		require.True(t, intctrlutil.IsRequeueError(err), "%v", err)
		require.ErrorContains(t, err, kc6PodA)
		require.Zero(t, f.apiGets)
		require.Zero(t, f.patches)
	})
	t.Run("lifecycle actions removed", func(t *testing.T) {
		f := newKC6MemberFixture(t, false, []string{kc6PodA}, kc6PodA)
		f.ops.synthesizeComp.LifecycleActions.ComponentLifecycleActions = nil
		kc6MockActions(t, 0, nil)
		require.NoError(t, f.ops.joinMember4ScaleOut())
		require.Equal(t, 1, f.apiGets) // no preflight for an undefined action
		require.Equal(t, ptr.To(true), kc6Status(t, f.live(t)).Status[0].MemberJoined)
	})
}
