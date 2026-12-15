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

package operations

import (
	"context"
	"errors"
	"testing"

	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/tools/record"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	ops "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testops "github.com/apecloud/kubeblocks/pkg/testutil/operations"
)

func preemptionPair(t *testing.T, kind ops.OpsType) (*OpsRequestReconciler, *appsv1.Cluster, *ops.OpsRequest, *ops.OpsRequest) {
	t.Helper()
	scheme := runtime.NewScheme()
	for _, add := range []func(*runtime.Scheme) error{corev1.AddToScheme, batchv1.AddToScheme, appsv1.AddToScheme, ops.AddToScheme, workloads.AddToScheme} {
		if err := add(scheme); err != nil {
			t.Fatal(err)
		}
	}
	cluster := testapps.NewClusterFactory("default", "demo", "").AddComponent("db", "mysql").Get()
	cluster.UID = "cluster"
	cluster.Spec.ComponentSpecs[0].Replicas = 1
	cluster.Status.Phase = appsv1.RunningClusterPhase
	cluster.Status.Components = map[string]appsv1.ClusterComponentStatus{"db": {Phase: appsv1.RunningComponentPhase}}
	compDef := testapps.NewComponentDefinitionFactory("mysql").SetDefaultSpec().GetObject()
	a := testops.NewOpsRequestObj("restart-a", cluster.Namespace, cluster.Name, ops.RestartType)
	a.UID = "uid-a"
	a.Spec.RestartList = []ops.ComponentOps{{ComponentName: "db"}}
	b := testops.NewOpsRequestObj("request-b", cluster.Namespace, cluster.Name, kind)
	b.UID = "uid-b"
	if kind == ops.RestartType {
		b.Spec.RestartList = a.Spec.RestartList
		b.Spec.Force = true
	}
	for _, op := range []*ops.OpsRequest{a, b} {
		op.Finalizers = []string{constant.OpsRequestFinalizerName}
		op.Status.Phase = ops.OpsPendingPhase
	}
	a.Annotations = map[string]string{"keep": "a"}
	b.Annotations = map[string]string{"keep": "b"}
	base := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(cluster, a).WithObjects(cluster, compDef, a, b).Build()
	r := &OpsRequestReconciler{Client: base, Scheme: scheme, Recorder: record.NewFakeRecorder(100)}
	return r, cluster, a, b
}

func reconcilePreemptionTest(t *testing.T, r *OpsRequestReconciler, op *ops.OpsRequest) {
	t.Helper()
	if _, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(op)}); err != nil {
		t.Fatal(err)
	}
}

func reloadPreemption(t *testing.T, r *OpsRequestReconciler, objects ...client.Object) {
	t.Helper()
	for _, obj := range objects {
		if err := r.Get(t.Context(), client.ObjectKeyFromObject(obj), obj); err != nil {
			t.Fatal(err)
		}
	}
}

func sendPreemption(t *testing.T, r *OpsRequestReconciler, a, b *ops.OpsRequest) {
	t.Helper()
	for range 5 {
		result, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(b)})
		if err != nil {
			t.Fatal(err)
		}
		reloadPreemption(t, r, a, b)
		if a.IsComplete() || b.Status.Phase != ops.OpsCreatingPhase {
			t.Fatalf("sender advanced prematurely: A=%s B=%s", a.Status.Phase, b.Status.Phase)
		}
		if a.Annotations[constant.PreemptRequestPrefix+string(b.UID)] != "" {
			if result.RequeueAfter == 0 || b.Annotations[constant.PreemptWaitAnnotationKey] == "" {
				t.Fatal("request has no durable wait or retry")
			}
			return
		}
	}
	t.Fatal("no preemption request")
}

func TestRestartPreemptionDuringRunningCommit(t *testing.T) {
	r, cluster, a, b := preemptionPair(t, ops.RestartType)
	reconcilePreemptionTest(t, r, a) // Pending -> Creating
	// Pause A after its Cluster update. Let B enter the queue and request
	// preemption before A attempts to publish Running.
	base := r.Client.(client.WithWatch)
	worker := *r
	worker.Client = interceptor.NewClient(base, interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if op, ok := obj.(*ops.OpsRequest); ok && op.Status.Phase == ops.OpsRunningPhase {
				sendPreemption(t, r, a, b)
			}
			return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
		},
	})
	_, err := worker.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
	if !apierrors.IsConflict(err) {
		t.Fatalf("stale Running write: %v", err)
	}
	reloadPreemption(t, r, a, b, cluster)
	if a.Status.Phase != ops.OpsCreatingPhase || cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] == "" {
		t.Fatal("expected A's action to have started without a status change by B")
	}

	reconcilePreemptionTest(t, r, a)
	reloadPreemption(t, r, a, cluster)
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil || len(queue) != 2 || !a.IsComplete() || a.Status.Phase != ops.OpsAbortedPhase || a.Status.CompletionTimestamp.IsZero() {
		t.Fatalf("A must commit Aborted before dequeue: %v %+v %+v", err, queue, a.Status)
	}
	completed := a.Status.CompletionTimestamp
	reconcilePreemptionTest(t, r, a)
	reloadPreemption(t, r, cluster)
	queue, err = opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil || len(queue) != 1 || queue[0].Name != b.Name {
		t.Fatalf("unexpected queue after exit: %v %+v", err, queue)
	}

	// No in-memory state survives. Even with A gone from the queue B
	// must not execute until A delivers its acknowledgement.
	r = &OpsRequestReconciler{Client: base, Scheme: r.Scheme, Recorder: r.Recorder}
	reconcilePreemptionTest(t, r, b)
	reloadPreemption(t, r, b)
	if b.Status.Phase != ops.OpsCreatingPhase || b.Annotations[constant.PreemptWaitAnnotationKey] == "" {
		t.Fatal("dequeue alone released B")
	}
	// Simulate a lost API response after the ack was persisted.
	lost := errors.New("ack response lost")
	worker.Client = interceptor.NewClient(base, interceptor.Funcs{
		Patch: func(ctx context.Context, cli client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
			if err := cli.Patch(ctx, obj, patch, opts...); err != nil {
				return err
			}
			if obj.GetName() == b.Name {
				return lost
			}
			return nil
		},
	})
	if _, err := worker.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)}); !errors.Is(err, lost) {
		t.Fatalf("expected lost ack response, got %v", err)
	}
	reloadPreemption(t, r, b)
	if b.Annotations[constant.PreemptAckPrefix+string(a.UID)] == "" {
		t.Fatal("A did not acknowledge its exit")
	}
	for range 3 {
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, a)
	}
	reloadPreemption(t, r, a, b, cluster)
	if a.Status.Phase != ops.OpsAbortedPhase || !completed.Equal(&a.Status.CompletionTimestamp) || b.Status.Phase != ops.OpsRunningPhase {
		t.Fatalf("unexpected result: A=%+v B=%+v", a.Status, b.Status)
	}
	if len(a.Annotations) != 1 || a.Annotations["keep"] != "a" || len(b.Annotations) != 1 || b.Annotations["keep"] != "b" {
		t.Fatalf("unexpected annotations: %v %v", a.Annotations, b.Annotations)
	}
}

func TestStopPreemptsStartBeforeWaitingForRestart(t *testing.T) {
	r, cluster, restart, stop := preemptionPair(t, ops.StopType)
	start := stop.DeepCopy()
	start.Name, start.UID, start.ResourceVersion = "start", "uid-start", ""
	start.Spec.Type = ops.StartType
	start.Labels[constant.OpsRequestTypeLabelKey] = string(ops.StartType)
	if err := r.Create(t.Context(), start); err != nil {
		t.Fatal(err)
	}
	stop.Spec.Force = true
	if err := r.Update(t.Context(), stop); err != nil {
		t.Fatal(err)
	}
	// Start has been admitted but has not yet run its action.
	reconcilePreemptionTest(t, r, start)
	reconcilePreemptionTest(t, r, restart)
	reconcilePreemptionTest(t, r, stop)
	reloadPreemption(t, r, start, restart, stop)
	if start.Status.Phase != ops.OpsCreatingPhase || restart.Status.Phase != ops.OpsPendingPhase || stop.Status.Phase != ops.OpsCreatingPhase {
		t.Fatalf("unexpected admission: %s %s %s", start.Status.Phase, restart.Status.Phase, stop.Status.Phase)
	}
	// Run Start again at the first point where Stop yields for Restart.
	reconcilePreemptionTest(t, r, stop)
	reconcilePreemptionTest(t, r, start)
	reloadPreemption(t, r, start, stop, cluster)
	if start.Status.Phase != ops.OpsAbortedPhase || stop.Status.Phase != ops.OpsCreatingPhase || ptr.Deref(cluster.Spec.ComponentSpecs[0].Stop, false) {
		t.Fatalf("Stop lost the handoff or acted too early: start=%s stop=%s", start.Status.Phase, stop.Status.Phase)
	}
	checkStopHandoff(t, r, cluster, restart, stop)
}

func TestStopPreemptsFollowingPendingRestart(t *testing.T) {
	r, cluster, a, b := preemptionPair(t, ops.StopType)
	reconcilePreemptionTest(t, r, b)
	reconcilePreemptionTest(t, r, a)
	checkStopHandoff(t, r, cluster, a, b)
}

func checkStopHandoff(t *testing.T, r *OpsRequestReconciler, cluster *appsv1.Cluster, a, b *ops.OpsRequest) {
	t.Helper()
	sendPreemption(t, r, a, b)
	reloadPreemption(t, r, cluster)
	if a.Status.Phase != ops.OpsPendingPhase || ptr.Deref(cluster.Spec.ComponentSpecs[0].Stop, false) {
		t.Fatal("Stop did not wait for the Pending restart")
	}
	for range 6 {
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, b)
		reloadPreemption(t, r, b)
		if b.Status.Phase == ops.OpsRunningPhase {
			break
		}
	}
	reloadPreemption(t, r, a, cluster)
	if a.Status.Phase != ops.OpsAbortedPhase || !ptr.Deref(cluster.Spec.ComponentSpecs[0].Stop, false) ||
		b.Status.Phase != ops.OpsRunningPhase || cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" {
		t.Fatalf("handoff failed: A=%+v B=%+v", a.Status, b.Status)
	}
}

// Replay an informer read from before the latest commit while the Cluster
// already reflects dequeue. Even a rejected Running write would be too late
// to protect a Cluster update.
func checkStalePreemptionRead(t *testing.T, r *OpsRequestReconciler, stale *ops.OpsRequest) {
	t.Helper()
	worker := *r
	worker.apiReader = r.Client
	worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			if op, ok := obj.(*ops.OpsRequest); ok && key == client.ObjectKeyFromObject(stale) {
				stale.DeepCopyInto(op)
				return nil
			}
			return cli.Get(ctx, key, obj, opts...)
		},
		Update: func(context.Context, client.WithWatch, client.Object, ...client.UpdateOption) error {
			return errors.New("stale reconcile attempted a Cluster update")
		},
		SubResourcePatch: func(context.Context, client.Client, string, client.Object, client.Patch, ...client.SubResourcePatchOption) error {
			return errors.New("stale reconcile attempted a status change")
		},
	})
	result, err := worker.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(stale)})
	if err != nil || result.RequeueAfter == 0 {
		t.Fatalf("stale %s should retry without writing: result=%v err=%v", stale.Name, result, err)
	}
}

func TestRestartPreemptionAfterDequeue(t *testing.T) {
	t.Run("preserves natural completion", func(t *testing.T) {
		checkInterruptedCompletion(t, true)
	})
	t.Run("exits if readiness is lost", func(t *testing.T) {
		checkInterruptedCompletion(t, false)
	})
}

func checkInterruptedCompletion(t *testing.T, ready bool) {
	t.Helper()
	r, cluster, a, b := preemptionPair(t, ops.RestartType)
	reconcilePreemptionTest(t, r, a)
	reconcilePreemptionTest(t, r, a)
	reloadPreemption(t, r, a, cluster)
	// Restart completion here requires a ready Pod created after the restart began.
	labels := constant.GetCompLabels(cluster.Name, "db")
	labels[constant.RoleLabelKey] = "primary"
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Namespace: a.Namespace, Name: "demo-db-0", Labels: labels, CreationTimestamp: metav1.Now()},
		Status:     corev1.PodStatus{Phase: corev1.PodRunning, Conditions: []corev1.PodCondition{{Type: corev1.PodReady, Status: corev1.ConditionTrue}}},
	}
	if err := r.Create(t.Context(), pod); err != nil {
		t.Fatal(err)
	}
	reconcilePreemptionTest(t, r, b)
	reloadPreemption(t, r, b)
	beforeWait := b.DeepCopy()
	// A has read Running. Deliver B's request before A reads the Cluster,
	// then interrupt natural completion between the queue and status writes.
	worker := *r
	interrupted := errors.New("interrupted after dequeue")
	worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		Get: func(ctx context.Context, cli client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			err := cli.Get(ctx, key, obj, opts...)
			if key == client.ObjectKeyFromObject(a) {
				sendPreemption(t, r, a, b)
			}
			return err
		},
		SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if op, ok := obj.(*ops.OpsRequest); ok && op.Status.Phase == ops.OpsSucceedPhase {
				return interrupted
			}
			return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
		},
	})
	if _, err := worker.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)}); !errors.Is(err, interrupted) {
		t.Fatalf("expected interrupted completion, got %v", err)
	}
	reloadPreemption(t, r, a, cluster)
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil || len(queue) != 1 || queue[0].Name != b.Name || a.Status.Phase != ops.OpsRunningPhase {
		t.Fatalf("unexpected interruption state: %v %+v %v", err, queue, a.Status.Phase)
	}
	t.Run("sender before wait", func(t *testing.T) {
		checkStalePreemptionRead(t, r, beforeWait)
	})
	reconcilePreemptionTest(t, r, b)
	reloadPreemption(t, r, b)
	if b.Status.Phase != ops.OpsCreatingPhase {
		t.Fatal("B proceeded during incomplete terminal write")
	}
	wantPhase, wantProgress := ops.OpsSucceedPhase, "1/1"
	if !ready {
		wantPhase, wantProgress = ops.OpsAbortedPhase, "0/1"
		pod.Status.Conditions[0].Status = corev1.ConditionFalse
		if err := r.Status().Update(t.Context(), pod); err != nil {
			t.Fatal(err)
		}
	}
	beforeCompletion := a.DeepCopy()
	reconcilePreemptionTest(t, r, a)
	reloadPreemption(t, r, a)
	if a.Status.Phase != wantPhase || a.Status.Progress != wantProgress || a.Status.CompletionTimestamp.IsZero() {
		t.Fatalf("expected %s with progress %s, got %+v", wantPhase, wantProgress, a.Status)
	}
	t.Run("receiver before completion", func(t *testing.T) {
		checkStalePreemptionRead(t, r, beforeCompletion)
	})
	for range 4 {
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, b)
		reloadPreemption(t, r, b)
		if b.Status.Phase == ops.OpsRunningPhase {
			break
		}
	}
	reloadPreemption(t, r, a)
	if a.Status.Phase != wantPhase || b.Status.Phase != ops.OpsRunningPhase {
		t.Fatalf("handoff after dequeue failed: A=%s B=%s", a.Status.Phase, b.Status.Phase)
	}
}

func TestRestartPreemptionRejectsRecreatedSender(t *testing.T) {
	r, _, a, b := preemptionPair(t, ops.RestartType)
	reconcilePreemptionTest(t, r, a)
	sendPreemption(t, r, a, b)
	if err := r.Delete(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	reconcilePreemptionTest(t, r, b)
	// The replacement legitimately targets the same component, but has not
	// sent a request. The old request must not authorize an abort.
	b.UID, b.ResourceVersion, b.Status = "replacement", "", ops.OpsRequestStatus{Phase: ops.OpsPendingPhase}
	b.Annotations = nil
	if err := r.Create(t.Context(), b); err != nil {
		t.Fatal(err)
	}
	reconcilePreemptionTest(t, r, b)
	reconcilePreemptionTest(t, r, a)
	reconcilePreemptionTest(t, r, a)
	reloadPreemption(t, r, a, b)
	if a.Status.Phase != ops.OpsRunningPhase || len(a.Annotations) != 1 || b.Status.Phase != ops.OpsCreatingPhase {
		t.Fatalf("stale request survived name reuse: A=%s B=%s annotations=%v", a.Status.Phase, b.Status.Phase, a.Annotations)
	}
}

func TestRestartPreemptionChain(t *testing.T) {
	r, cluster, a, b := preemptionPair(t, ops.RestartType)
	reconcilePreemptionTest(t, r, a)
	sendPreemption(t, r, a, b)

	// C must wait for both A and B. B must handle the incoming request
	// even while its own request to A is outstanding.
	c := b.DeepCopy()
	c.Name, c.UID, c.ResourceVersion = "restart-c", "uid-c", ""
	c.Status = ops.OpsRequestStatus{Phase: ops.OpsPendingPhase}
	c.Annotations = nil
	if err := r.Create(t.Context(), c); err != nil {
		t.Fatal(err)
	}
	sendPreemption(t, r, b, c)
	reloadPreemption(t, r, a)
	for _, uid := range []string{string(b.UID), string(c.UID)} {
		if a.Annotations[constant.PreemptRequestPrefix+uid] == "" {
			t.Fatalf("lost request from %s", uid)
		}
	}
	for range 4 {
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, c)
	}
	reloadPreemption(t, r, a, b, c, cluster)
	if b.Status.Phase != ops.OpsAbortedPhase || b.Annotations[constant.PreemptWaitAnnotationKey] != "" ||
		a.Status.Phase != ops.OpsCreatingPhase || c.Status.Phase != ops.OpsCreatingPhase ||
		cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" {
		t.Fatalf("partial exit did not keep C waiting: A=%s B=%s C=%s", a.Status.Phase, b.Status.Phase, c.Status.Phase)
	}
	for range 5 {
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, c)
		reloadPreemption(t, r, c)
		if c.Status.Phase == ops.OpsRunningPhase {
			break
		}
	}
	reloadPreemption(t, r, a, cluster)
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil || len(queue) != 1 || queue[0].Name != c.Name || a.Status.Phase != ops.OpsAbortedPhase ||
		c.Status.Phase != ops.OpsRunningPhase || len(c.Annotations) != 0 || len(a.Annotations) != 1 {
		t.Fatalf("chain did not drain: %v queue=%+v A=%s C=%s", err, queue, a.Status.Phase, c.Status.Phase)
	}
}

// interruptCreating simulates interruption after the validation failure
// dequeues A but neither the Failed write nor its fallback reaches storage.
func interruptCreating(t *testing.T, r *OpsRequestReconciler, cluster *appsv1.Cluster, a *ops.OpsRequest) {
	t.Helper()
	reloadPreemption(t, r, cluster)
	cluster.Spec.ComponentSpecs[0].Name = "other"
	if err := r.Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
	interruptRestartStatus(t, r, a, ops.OpsFailedPhase)
	reloadPreemption(t, r, cluster)
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range queue {
		if record.Name == a.Name {
			t.Fatal("Restart still queued after interrupted failure")
		}
	}
	cluster.Spec.ComponentSpecs[0].Name = "db"
	if err := r.Update(t.Context(), cluster); err != nil {
		t.Fatal(err)
	}
}

func interruptRestartStatus(t *testing.T, r *OpsRequestReconciler, a *ops.OpsRequest, phase ops.OpsPhase) {
	t.Helper()
	lost := errors.New("interrupted status update")
	worker := *r
	worker.Client = interceptor.NewClient(r.Client.(client.WithWatch), interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, cli client.Client, name string, obj client.Object, patch client.Patch, opts ...client.SubResourcePatchOption) error {
			if op, ok := obj.(*ops.OpsRequest); ok && op.Name == a.Name && op.Status.Phase == phase {
				return lost
			}
			return cli.SubResource(name).Patch(ctx, obj, patch, opts...)
		},
	})
	_, err := worker.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
	reloadPreemption(t, r, a)
	if !errors.Is(err, lost) || a.Status.Phase != ops.OpsCreatingPhase {
		t.Fatalf("expected interrupted %s, phase=%s err=%v", phase, a.Status.Phase, err)
	}
}

func TestRestartCreatingAfterDequeue(t *testing.T) {
	t.Run("replays without a second restart", func(t *testing.T) {
		r, cluster, a, _ := preemptionPair(t, ops.RestartType)
		reconcilePreemptionTest(t, r, a)
		interruptRestartStatus(t, r, a, ops.OpsRunningPhase)
		reloadPreemption(t, r, cluster)
		stamp := cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey]
		if stamp == "" {
			t.Fatal("restart was not applied")
		}
		interruptCreating(t, r, cluster, a)
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, a, cluster)
		if a.Status.Phase != ops.OpsRunningPhase ||
			cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != stamp {
			t.Fatal("did not resume original restart")
		}
		result, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
		if err != nil || result.RequeueAfter <= 0 {
			t.Fatalf("no progress check after dequeue: %v %v", result, err)
		}
	})
	t.Run("does not bypass a previous target that also dequeued", func(t *testing.T) {
		r, cluster, a, b := preemptionPair(t, ops.RestartType)
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, b)
		interruptCreating(t, r, cluster, b)
		interruptCreating(t, r, cluster, a)
		reconcilePreemptionTest(t, r, b)
		reloadPreemption(t, r, b, cluster, a)
		if b.Status.Phase != ops.OpsCreatingPhase || cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" ||
			a.Annotations[constant.PreemptRequestPrefix+string(b.UID)] != "" {
			t.Fatal("B bypassed or notified A without a queue position")
		}
		if err := r.Delete(t.Context(), a); err != nil {
			t.Fatal(err)
		}
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, b)
		reloadPreemption(t, r, b)
		if b.Status.Phase != ops.OpsRunningPhase {
			t.Fatal("B did not resume after A was deleted")
		}
	})
	t.Run("does not wait for dependent requests holding queue locks", func(t *testing.T) {
		r, cluster, a, b := preemptionPair(t, ops.StopType)
		reconcilePreemptionTest(t, r, a)
		interruptCreating(t, r, cluster, a)
		// B depends on A. A forced C also acquires the queue lock, but waits on B.
		b.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = a.Name
		if err := r.Update(t.Context(), b); err != nil {
			t.Fatal(err)
		}
		c := b.DeepCopy()
		c.Name, c.UID, c.ResourceVersion = "stop-c", "uid-c", ""
		c.Spec.Force = true
		c.Annotations[constant.OpsDependentOnSuccessfulOpsAnnoKey] = b.Name
		if err := r.Create(t.Context(), c); err != nil {
			t.Fatal(err)
		}
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, c)
		reloadPreemption(t, r, b, c, cluster)
		queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
		if err != nil || len(queue) != 2 || queue[0].InQueue || queue[1].InQueue ||
			b.Status.Phase != ops.OpsPendingPhase || c.Status.Phase != ops.OpsPendingPhase {
			t.Fatalf("missing pending dependencies: B=%s C=%s queue=%v err=%v", b.Status.Phase, c.Status.Phase, queue, err)
		}
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, a, cluster)
		if a.Status.Phase != ops.OpsRunningPhase || cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] == "" {
			t.Fatalf("did not resume Restart, phase=%s", a.Status.Phase)
		}
	})
	t.Run("honors a request delivered after dequeue", func(t *testing.T) {
		r, cluster, a, b := preemptionPair(t, ops.RestartType)
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, b)
		interruptCreating(t, r, cluster, a)
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, cluster, a, b)
		if b.Annotations[constant.PreemptWaitAnnotationKey] == "" || a.Status.Phase != ops.OpsCreatingPhase ||
			cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" {
			t.Fatal("A bypassed B's pending request")
		}
		sendPreemption(t, r, a, b)
		for range 5 {
			reconcilePreemptionTest(t, r, a)
			reconcilePreemptionTest(t, r, b)
			reloadPreemption(t, r, b)
			if b.Status.Phase == ops.OpsRunningPhase {
				break
			}
		}
		reloadPreemption(t, r, a, cluster)
		if a.Status.Phase != ops.OpsAbortedPhase || b.Status.Phase != ops.OpsRunningPhase ||
			cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] == "" {
			t.Fatalf("handoff stalled: A=%s B=%s", a.Status.Phase, b.Status.Phase)
		}
	})
	t.Run("preserves validation failure before a late request", func(t *testing.T) {
		r, cluster, a, b := preemptionPair(t, ops.RestartType)
		reconcilePreemptionTest(t, r, a)
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, b)
		interruptCreating(t, r, cluster, a)
		sendPreemption(t, r, a, b)
		reloadPreemption(t, r, cluster)
		cluster.Spec.ComponentSpecs[0].Name = "other"
		if err := r.Update(t.Context(), cluster); err != nil {
			t.Fatal(err)
		}
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, a)
		if a.Status.Phase != ops.OpsFailedPhase {
			t.Fatalf("expected failed validation, got %s", a.Status.Phase)
		}
	})
	t.Run("respects a Stop admitted before deadline setup", func(t *testing.T) {
		r, cluster, a, b := preemptionPair(t, ops.StopType)
		reconcilePreemptionTest(t, r, a)
		interruptCreating(t, r, cluster, a)
		b.Spec.PreConditionDeadlineSeconds = ptr.To(int32(60))
		if err := r.Update(t.Context(), b); err != nil {
			t.Fatal(err)
		}
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, b, cluster, a)
		if b.Status.Phase != ops.OpsPendingPhase || b.Annotations[constant.QueueEndTimeAnnotationKey] == "" ||
			a.Status.Phase != ops.OpsCreatingPhase || cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" {
			t.Fatal("A bypassed the lock held by a Pending Stop")
		}
	})
	t.Run("waits while the component is stopped", func(t *testing.T) {
		r, cluster, a, _ := preemptionPair(t, ops.StopType)
		reconcilePreemptionTest(t, r, a)
		interruptCreating(t, r, cluster, a)
		cluster.Spec.ComponentSpecs[0].Stop = ptr.To(true)
		if err := r.Update(t.Context(), cluster); err != nil {
			t.Fatal(err)
		}
		result, err := r.Reconcile(t.Context(), reconcile.Request{NamespacedName: client.ObjectKeyFromObject(a)})
		reloadPreemption(t, r, cluster, a)
		if err != nil || result.RequeueAfter <= 0 || a.Status.Phase != ops.OpsCreatingPhase ||
			cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" {
			t.Fatalf("unsafe replay while stopped: %s %v %v", a.Status.Phase, result, err)
		}
		cluster.Spec.ComponentSpecs[0].Stop = nil
		if err := r.Update(t.Context(), cluster); err != nil {
			t.Fatal(err)
		}
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, a)
		if a.Status.Phase != ops.OpsRunningPhase {
			t.Fatal("did not recover after start")
		}
	})
	t.Run("cannot preempt a later restart", func(t *testing.T) {
		r, cluster, a, b := preemptionPair(t, ops.RestartType)
		reconcilePreemptionTest(t, r, a)
		interruptCreating(t, r, cluster, a)
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, a, b, cluster)
		if a.Status.Phase != ops.OpsCreatingPhase || b.Status.Phase != ops.OpsCreatingPhase || a.Annotations[constant.PreemptWaitAnnotationKey] != "" ||
			cluster.Spec.ComponentSpecs[0].Annotations[constant.RestartAnnotationKey] != "" {
			t.Fatal("A acted ahead of B")
		}
		if err := r.Delete(t.Context(), b); err != nil {
			t.Fatal(err)
		}
		reconcilePreemptionTest(t, r, b)
		reconcilePreemptionTest(t, r, a)
		reloadPreemption(t, r, a)
		if a.Status.Phase != ops.OpsRunningPhase {
			t.Fatal("A did not recover after B was deleted")
		}
	})
}
