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
	"testing"

	. "github.com/onsi/gomega"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	opsv1alpha1 "github.com/apecloud/kubeblocks/apis/operations/v1alpha1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	opsutil "github.com/apecloud/kubeblocks/pkg/operations/util"
)

func TestStopAndVolumeExpansionPreserveQueueOrder(t *testing.T) {
	scheme := queueStopTestScheme(t)
	cluster := queueStopTestCluster()
	ve := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "volume-expansion", Namespace: cluster.Namespace},
		Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.VolumeExpansionType},
	}
	stop := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "stop", Namespace: cluster.Namespace},
		Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.StopType},
	}
	opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{{
		Name: ve.Name, Type: ve.Spec.Type, QueueBySelf: true,
	}})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster).Build()

	admitted, err := admitOpsRequest(context.Background(), cli, &OpsResource{Cluster: cluster, OpsRequest: stop}, OpsBehaviour{QueueByCluster: true})
	if err != nil {
		t.Fatalf("enqueue Stop after running VolumeExpansion: %v", err)
	}
	if admitted {
		t.Fatal("Stop bypassed VolumeExpansion")
	}
	queue, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
	if err != nil {
		t.Fatalf("read queue: %v", err)
	}
	if len(queue) != 2 || queue[0].Name != ve.Name || queue[1].Name != stop.Name {
		t.Fatalf("queue=%v, want VolumeExpansion before Stop", queue)
	}
}

func TestVolumeExpansionWaitsForStopButOtherQueueBySelfOpsRemainUnchanged(t *testing.T) {
	scheme := queueStopTestScheme(t)
	cluster := queueStopTestCluster()
	stop := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "stop", Namespace: cluster.Namespace},
		Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.StopType},
	}
	ve := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "volume-expansion", Namespace: cluster.Namespace},
		Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.VolumeExpansionType},
	}
	opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{{
		Name: stop.Name, Type: stop.Spec.Type,
	}})
	cli := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cluster).Build()

	admitted, err := admitOpsRequest(context.Background(), cli, &OpsResource{Cluster: cluster, OpsRequest: ve}, GetOpsManager().OpsMap[opsv1alpha1.VolumeExpansionType])
	if err != nil {
		t.Fatalf("enqueue VolumeExpansion after Stop: %v", err)
	}
	if admitted {
		t.Fatal("VolumeExpansion bypassed Stop")
	}

	other := &opsv1alpha1.OpsRequest{
		ObjectMeta: metav1.ObjectMeta{Name: "expose", Namespace: cluster.Namespace},
		Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: opsv1alpha1.ExposeType},
	}
	otherAdmitted, err := admitOpsRequest(context.Background(), cli, &OpsResource{Cluster: cluster, OpsRequest: other}, OpsBehaviour{QueueBySelf: true})
	if err != nil {
		t.Fatalf("enqueue other QueueBySelf operation after Stop: %v", err)
	}
	if !otherAdmitted {
		t.Fatal("Stop changed the queue relationship for other QueueBySelf operations")
	}
}

func TestStopQueueConflictIsScopedToVolumeExpansion(t *testing.T) {
	ve := opsv1alpha1.OpsRecorder{Name: "volume-expansion", Type: opsv1alpha1.VolumeExpansionType}
	other := opsv1alpha1.OpsRecorder{Name: "expose", Type: opsv1alpha1.ExposeType, QueueBySelf: true}
	stop := opsv1alpha1.OpsRecorder{Name: "stop", Type: opsv1alpha1.StopType}

	if !stopConflict(opsv1alpha1.StopType, ve.Type) {
		t.Fatal("Stop did not conflict with a preceding VolumeExpansion")
	}
	if stopConflict(opsv1alpha1.StopType, other.Type) {
		t.Fatal("Stop unexpectedly conflicted with another QueueBySelf operation")
	}
	if !stopConflict(opsv1alpha1.VolumeExpansionType, stop.Type) {
		t.Fatal("VolumeExpansion did not conflict with a preceding Stop")
	}
	if stopConflict(opsv1alpha1.ExposeType, stop.Type) {
		t.Fatal("another operation unexpectedly conflicted with Stop")
	}
}

func queueStopTestScheme(t *testing.T) *runtime.Scheme {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := appsv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	if err := opsv1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return scheme
}

func queueStopTestCluster() *appsv1.Cluster {
	return &appsv1.Cluster{ObjectMeta: metav1.ObjectMeta{Name: "cluster", Namespace: "default"}}
}

func TestOpsQueueStopOrderThroughBackup(t *testing.T) {
	for _, tc := range []struct {
		name string
		deps string
		wait bool
	}{
		{"earlier stop", "", true},
		{"stop needs volume", "volume", false},
		{"stop needs later stop", "last", true},
		{"cycle", "first", false},
		{"duplicate dependencies", "last,volume,last", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			cluster := queueStopTestCluster()
			builder := fake.NewClientBuilder().WithScheme(queueStopTestScheme(t))
			newOp := func(name string, kind opsv1alpha1.OpsType, deps string) *opsv1alpha1.OpsRequest {
				op := &opsv1alpha1.OpsRequest{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cluster.Namespace, Annotations: map[string]string{constant.OpsDependentOnSuccessfulOpsAnnoKey: deps}},
					Spec:       opsv1alpha1.OpsRequestSpec{Type: kind, ClusterName: cluster.Name},
					Status:     opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase},
				}
				builder.WithObjects(op)
				return op
			}
			newOp("first", opsv1alpha1.StopType, "backup")
			newOp("backup", opsv1alpha1.BackupType, tc.deps)
			volume := newOp("volume", opsv1alpha1.VolumeExpansionType, "")
			newOp("last", opsv1alpha1.StopType, "")
			queue := []opsv1alpha1.OpsRecorder{
				{Name: "first", Type: opsv1alpha1.StopType, InQueue: true},
				{Name: "volume", Type: volume.Spec.Type, QueueBySelf: true, InQueue: true},
				{Name: "last", Type: opsv1alpha1.StopType, InQueue: true},
			}
			opsutil.SetOpsRequestToCluster(cluster, queue)
			cli := builder.WithObjects(cluster).Build()
			reconcile := func() {
				admitted, err := admitOpsRequest(t.Context(), cli, &OpsResource{Cluster: cluster, OpsRequest: volume}, GetOpsManager().OpsMap[volume.Spec.Type])
				g.Expect(err).NotTo(HaveOccurred())
				g.Expect(admitted).To(Equal(!tc.wait))
			}
			reconcile()
			rv := cluster.ResourceVersion
			reconcile()
			g.Expect(cluster.ResourceVersion).To(Equal(rv))
			got, err := opsutil.GetOpsRequestSliceFromCluster(cluster)
			g.Expect(err).NotTo(HaveOccurred())
			queue[1].InQueue = tc.wait
			g.Expect(got).To(Equal(queue))
		})
	}
}

func TestOpsQueueConcurrentScopes(t *testing.T) {
	cluster := queueStopTestCluster()
	cli := fake.NewClientBuilder().WithScheme(queueStopTestScheme(t)).WithObjects(cluster).Build()
	for _, tc := range []struct {
		name                        string
		kind                        opsv1alpha1.OpsType
		force, enqueueOnForce, wait bool
	}{
		{"restart", opsv1alpha1.RestartType, false, false, false},
		{"volume", opsv1alpha1.VolumeExpansionType, false, false, false},
		{"expose", opsv1alpha1.ExposeType, false, false, false},
		{"next-expose", opsv1alpha1.ExposeType, false, false, true},
		{"start", opsv1alpha1.StartType, true, false, true},
		{"forced-queue", opsv1alpha1.RestartType, true, true, true},
		{"forced-restart", opsv1alpha1.RestartType, true, false, false},
		{"forced-stop", opsv1alpha1.StopType, true, false, true},
		{"forced-volume", opsv1alpha1.VolumeExpansionType, true, false, true},
	} {
		g := NewWithT(t)
		op := &opsv1alpha1.OpsRequest{
			ObjectMeta: metav1.ObjectMeta{Name: tc.name, Namespace: cluster.Namespace},
			Spec:       opsv1alpha1.OpsRequestSpec{Type: tc.kind, ClusterName: cluster.Name, Force: tc.force, EnqueueOnForce: tc.enqueueOnForce},
			Status:     opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase},
		}
		g.Expect(cli.Create(t.Context(), op)).To(Succeed())
		for range 2 {
			admitted, err := admitOpsRequest(t.Context(), cli, &OpsResource{Cluster: cluster, OpsRequest: op}, GetOpsManager().OpsMap[tc.kind])
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(admitted).To(Equal(!tc.wait), tc.name)
		}
	}
}

// An edited dependency may leave a later grant behind a forced waiter.
// Pending holders count even before their transition to Creating.
func TestOpsQueueForceAgainstLaterGrant(t *testing.T) {
	const (
		horizontal = opsv1alpha1.HorizontalScalingType
		vertical   = opsv1alpha1.VerticalScalingType
		stop       = opsv1alpha1.StopType
		restart    = opsv1alpha1.RestartType
	)
	for _, tc := range []struct {
		name         string
		early, later opsv1alpha1.OpsType
		target, ha   string
		admit        bool
	}{
		{"different components", restart, restart, "aux", "", false},
		{"scaling during start", horizontal, opsv1alpha1.StartType, "db", "", false},
		{"scale out and up", horizontal, vertical, "db", "", true},
		{"scale up and out", vertical, horizontal, "db", "", true},
		{"shared HA", vertical, horizontal, "db", "ha", false},
		{"stop supersedes restart", stop, restart, "db", "", true},
		{"stop outside target", stop, restart, "aux", "", false},
		{"stop with shared HA", stop, restart, "db", "ha", false},
		{"stop during upgrade", stop, opsv1alpha1.UpgradeType, "db", "", false},
		{"stop during rebuild", stop, opsv1alpha1.RebuildInstanceType, "db", "", false},
		{"reconfigure during restart", opsv1alpha1.ReconfiguringType, restart, "db", "", false},
		{"reconfigure", opsv1alpha1.ReconfiguringType, opsv1alpha1.ReconfiguringType, "db", "", false},
		{"expose", opsv1alpha1.ExposeType, opsv1alpha1.ExposeType, "db", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			g := NewWithT(t)
			cluster := queueStopTestCluster()
			makeOp := func(name string, kind opsv1alpha1.OpsType, target string) *opsv1alpha1.OpsRequest {
				op := &opsv1alpha1.OpsRequest{
					ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: cluster.Namespace, Annotations: map[string]string{constant.DisableHAAnnotationKey: tc.ha}},
					Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: cluster.Name, Type: kind},
					Status:     opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase},
				}
				if kind == stop {
					op.Spec.StopList = []opsv1alpha1.ComponentOps{{ComponentName: target}}
				}
				if kind == restart {
					op.Spec.RestartList = []opsv1alpha1.ComponentOps{{ComponentName: target}}
				}
				return op
			}
			op := makeOp("forced", tc.early, "db")
			op.Spec.Force = true
			holder := makeOp("later", tc.later, tc.target)
			behaviours := GetOpsManager().OpsMap
			opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{
				{Name: op.Name, Type: tc.early, QueueBySelf: behaviours[tc.early].QueueBySelf, InQueue: true},
				{Name: holder.Name, Type: tc.later, QueueBySelf: behaviours[tc.later].QueueBySelf},
			})
			cli := fake.NewClientBuilder().WithScheme(queueStopTestScheme(t)).WithObjects(cluster, op, holder).Build()
			admitted, err := admitOpsRequest(t.Context(), cli, &OpsResource{Cluster: cluster, OpsRequest: op}, behaviours[tc.early])
			g.Expect(err).NotTo(HaveOccurred())
			g.Expect(admitted).To(Equal(tc.admit))
		})
	}
}
