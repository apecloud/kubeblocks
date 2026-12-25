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
		{"stop needs later stop", "last", false},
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

// A later grant is outside a positional Action's scan, even before it
// advances to Creating. Do not serialize unrelated targets or kinds.
func TestOpsQueueForceAgainstLaterGrant(t *testing.T) {
	makeOp := func(name string, kind opsv1alpha1.OpsType, target string) *opsv1alpha1.OpsRequest {
		op := &opsv1alpha1.OpsRequest{
			ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "default"},
			Spec:       opsv1alpha1.OpsRequestSpec{ClusterName: "cluster", Type: kind},
			Status:     opsv1alpha1.OpsRequestStatus{Phase: opsv1alpha1.OpsPendingPhase},
		}
		component := opsv1alpha1.ComponentOps{ComponentName: target}
		switch kind {
		case opsv1alpha1.RestartType:
			op.Spec.RestartList = []opsv1alpha1.ComponentOps{component}
		case opsv1alpha1.HorizontalScalingType:
			op.Spec.HorizontalScalingList = []opsv1alpha1.HorizontalScaling{{ComponentOps: component}}
		case opsv1alpha1.VerticalScalingType:
			op.Spec.VerticalScalingList = []opsv1alpha1.VerticalScaling{{ComponentOps: component}}
		case opsv1alpha1.UpgradeType:
			op.Spec.Upgrade = &opsv1alpha1.Upgrade{Components: []opsv1alpha1.UpgradeComponent{{ComponentOps: component}}}
		case opsv1alpha1.StartType:
			op.Spec.StartList = []opsv1alpha1.ComponentOps{component}
		}
		return op
	}
	check := func(early, later opsv1alpha1.OpsType, target string, want bool) {
		t.Helper()
		g := NewWithT(t)
		cluster := queueStopTestCluster()
		op := makeOp("forced", early, "db")
		op.Spec.Force = true
		holder := makeOp("later", later, target)
		opsutil.SetOpsRequestToCluster(cluster, []opsv1alpha1.OpsRecorder{
			{Name: op.Name, Type: early, InQueue: true}, {Name: holder.Name, Type: later},
		})
		cli := fake.NewClientBuilder().WithScheme(queueStopTestScheme(t)).WithObjects(cluster, op, holder).Build()
		admitted, err := admitOpsRequest(t.Context(), cli, &OpsResource{Cluster: cluster, OpsRequest: op}, GetOpsManager().OpsMap[early])
		g.Expect(err).NotTo(HaveOccurred())
		g.Expect(admitted).To(Equal(want), "%s before %s on %s", early, later, target)
	}
	for _, kind := range []opsv1alpha1.OpsType{opsv1alpha1.RestartType, opsv1alpha1.HorizontalScalingType, opsv1alpha1.VerticalScalingType, opsv1alpha1.UpgradeType} {
		check(kind, kind, "db", false)
		check(kind, kind, "aux", true)
	}
	check(opsv1alpha1.HorizontalScalingType, opsv1alpha1.StartType, "aux", false)
	check(opsv1alpha1.HorizontalScalingType, opsv1alpha1.VerticalScalingType, "db", true)
	check(opsv1alpha1.StopType, opsv1alpha1.RestartType, "db", true)
}
