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
	"slices"
	"testing"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
)

var _ = Describe("replicas", func() {
	var (
		its      *workloads.InstanceSet
		replicas []string
	)

	cleanEnv := func() {
		// must wait till resources deleted and no longer existed before the testcases start,
		// otherwise if later it needs to create some new resource objects with the same name,
		// in race conditions, it will find the existence of old objects, resulting failure to
		// create the new objects.
		By("clean resources")
	}

	BeforeEach(func() {
		cleanEnv()
	})

	AfterEach(func() {
		cleanEnv()
	})

	Context("status", func() {
		BeforeEach(func() {
			its = &workloads.InstanceSet{
				ObjectMeta: metav1.ObjectMeta{
					Namespace:         testCtx.DefaultNamespace,
					Name:              "test-cluster-its",
					CreationTimestamp: metav1.Now(),
					Annotations: map[string]string{
						constant.KubeBlocksGenerationKey: "1",
					},
				},
				Spec: workloads.InstanceSetSpec{
					Replicas: ptr.To[int32](3),
				},
			}
			replicas = []string{"test-cluster-its-0", "test-cluster-its-1", "test-cluster-its-2"}
		})

		It("status init replicas", func() {
			Expect(StatusReplicasStatus(its, replicas, true, true)).Should(Succeed())
			Expect(its.Annotations).Should(HaveKey(replicaStatusAnnotationKey))

			status, err := GetReplicasStatus(its)
			Expect(err).Should(BeNil())
			Expect(status.Replicas).Should(Equal(int32(3)))
			Expect(status.Status).Should(HaveLen(int(status.Replicas)))
			for _, s := range status.Status {
				Expect(replicas).Should(ContainElement(s.Name))
				Expect(s.Generation).Should(Equal("1"))
				Expect(s.CreationTimestamp.Equal(its.CreationTimestamp.Time)).Should(BeTrue())
				Expect(s.Provisioned).Should(BeTrue())
				Expect(s.DataLoaded).ShouldNot(BeNil())
				Expect(*s.DataLoaded).Should(BeTrue())
				Expect(s.MemberJoined).ShouldNot(BeNil())
				Expect(*s.MemberJoined).Should(BeTrue())
			}
		})

		It("new replicas", func() {
			Expect(StatusReplicasStatus(its, replicas, true, true)).Should(Succeed())

			its.Annotations[constant.KubeBlocksGenerationKey] = "2"
			its.Spec.Replicas = ptr.To[int32](5)
			newReplicas := []string{"test-cluster-its-3", "test-cluster-its-4"}
			Expect(NewReplicasStatus(its, newReplicas, true, true)).Should(Succeed())

			status, err := GetReplicasStatus(its)
			Expect(err).Should(BeNil())
			Expect(status.Replicas).Should(Equal(int32(5)))
			Expect(status.Status).Should(HaveLen(int(status.Replicas)))
			for _, s := range status.Status {
				if slices.Contains(newReplicas, s.Name) {
					Expect(s.Generation).Should(Equal("2"))
					Expect(s.CreationTimestamp.Equal(its.CreationTimestamp.Time)).Should(BeFalse())
					Expect(s.Provisioned).Should(BeFalse())
					Expect(s.DataLoaded).ShouldNot(BeNil())
					Expect(*s.DataLoaded).Should(BeFalse())
					Expect(s.MemberJoined).ShouldNot(BeNil())
					Expect(*s.MemberJoined).Should(BeFalse())
				}
			}
		})

		It("delete replicas", func() {
			Expect(StatusReplicasStatus(its, replicas, true, true)).Should(Succeed())

			its.Annotations[constant.KubeBlocksGenerationKey] = "2"
			its.Spec.Replicas = ptr.To[int32](2)
			deleteReplicas := []string{"test-cluster-its-2"}
			Expect(DeleteReplicasStatus(its, deleteReplicas, func(s ReplicaStatus) {
				Expect(s.Provisioned).Should(BeTrue())
				Expect(s.DataLoaded).ShouldNot(BeNil())
				Expect(*s.DataLoaded).Should(BeTrue())
				Expect(s.MemberJoined).ShouldNot(BeNil())
				Expect(*s.MemberJoined).Should(BeTrue())
			})).Should(Succeed())

			status, err := GetReplicasStatus(its)
			Expect(err).Should(BeNil())
			Expect(status.Replicas).Should(Equal(int32(2)))
			Expect(status.Status).Should(HaveLen(int(status.Replicas)))
		})

		It("status new replicas", func() {
			Expect(StatusReplicasStatus(its, replicas, true, true)).Should(Succeed())

			its.Annotations[constant.KubeBlocksGenerationKey] = "2"
			its.Spec.Replicas = ptr.To[int32](5)
			newReplicas := []string{"test-cluster-its-3", "test-cluster-its-4"}
			Expect(NewReplicasStatus(its, newReplicas, true, true)).Should(Succeed())

			replicas = append(replicas, "test-cluster-its-3")
			Expect(StatusReplicasStatus(its, replicas, true, true)).Should(Succeed())

			status, err := GetReplicasStatus(its)
			Expect(err).Should(BeNil())
			for _, s := range status.Status {
				if s.Name == "test-cluster-its-3" {
					Expect(s.Provisioned).Should(BeTrue()) // provisioned
					Expect(s.DataLoaded).ShouldNot(BeNil())
					Expect(*s.DataLoaded).Should(BeFalse()) // not loaded
					Expect(s.MemberJoined).ShouldNot(BeNil())
					Expect(*s.MemberJoined).Should(BeFalse()) // not joined
				}
			}
		})

		It("delete new replicas", func() {
			Expect(StatusReplicasStatus(its, replicas, true, true)).Should(Succeed())

			its.Annotations[constant.KubeBlocksGenerationKey] = "2"
			its.Spec.Replicas = ptr.To[int32](5)
			newReplicas := []string{"test-cluster-its-3", "test-cluster-its-4"}
			Expect(NewReplicasStatus(its, newReplicas, true, true)).Should(Succeed())

			its.Annotations[constant.KubeBlocksGenerationKey] = "3"
			its.Spec.Replicas = ptr.To[int32](4)
			deleteReplicas := []string{"test-cluster-its-4"}
			Expect(DeleteReplicasStatus(its, deleteReplicas, func(s ReplicaStatus) {
				Expect(s.Provisioned).Should(BeFalse())
				Expect(s.DataLoaded).ShouldNot(BeNil())
				Expect(*s.DataLoaded).Should(BeFalse())
				Expect(s.MemberJoined).ShouldNot(BeNil())
				Expect(*s.MemberJoined).Should(BeFalse())
			})).Should(Succeed())
		})
	})
})

func kc6ReplicaStore(t *testing.T, objects ...client.Object) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	require.NoError(t, workloads.AddToScheme(scheme))
	require.NoError(t, corev1.AddToScheme(scheme))
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build()
}

func kc6ReplicaITS(t *testing.T) *workloads.InstanceSet {
	t.Helper()
	its := &workloads.InstanceSet{ObjectMeta: metav1.ObjectMeta{Name: "db", Namespace: "test", ResourceVersion: "10"}}
	require.NoError(t, setReplicasStatus(its, ReplicasStatus{
		Replicas: 2,
		Status:   []ReplicaStatus{{Name: "db-0", MemberJoined: ptr.To(false)}, {Name: "db-1"}},
	}))
	return its
}

func TestKC6PatchReplicasStatusConflict(t *testing.T) {
	for _, tt := range []struct {
		name         string
		writerJoined bool
		wantPatches  int
	}{
		{"merge concurrent progress", false, 2},
		{"concurrent writer already joined", true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx := context.Background()
			its := kc6ReplicaITS(t)
			key := client.ObjectKeyFromObject(its)
			store := kc6ReplicaStore(t, its)
			gets, patches := 0, 0
			reader := interceptor.NewClient(store, interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					gets++
					return c.Get(ctx, key, obj, opts...)
				},
			})
			cli := interceptor.NewClient(store, interceptor.Funcs{
				Get: func(context.Context, client.WithWatch, client.ObjectKey, client.Object, ...client.GetOption) error {
					return errors.New("unexpected cached Get")
				},
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					patches++
					body, err := patch.Data(obj)
					require.NoError(t, err)
					want, err := json.Marshal(map[string]any{"metadata": map[string]any{
						"resourceVersion": obj.GetResourceVersion(),
						"annotations":     map[string]string{replicaStatusAnnotationKey: obj.GetAnnotations()[replicaStatusAnnotationKey]},
					}})
					require.NoError(t, err)
					require.JSONEq(t, string(want), string(body))
					if patches == 1 {
						concurrent := its.DeepCopy()
						concurrent.Annotations["owner"] = "other-controller"
						require.NoError(t, UpdateReplicasStatusFunc(concurrent, func(s *ReplicasStatus) error {
							s.Status[0].Message = "loading"
							s.Status[0].DataLoaded = ptr.To(false)
							s.Status[0].MemberJoined = ptr.To(tt.writerJoined)
							s.Status[1].Provisioned = true
							return nil
						}))
						require.NoError(t, c.Update(ctx, concurrent))
					}
					err = c.Patch(ctx, obj, patch, opts...)
					if patches == 1 {
						require.True(t, apierrors.IsConflict(err), "first stale patch: %v", err)
					}
					return err
				},
			})
			result, err := PatchReplicasStatusFunc(ctx, cli, reader, key, func(s *ReplicasStatus) (bool, error) {
				if *s.Status[0].MemberJoined {
					return false, nil
				}
				s.Status[0].MemberJoined = ptr.To(true)
				return true, nil
			})
			require.NoError(t, err)
			require.Equal(t, 2, gets)
			require.Equal(t, tt.wantPatches, patches)
			require.Equal(t, !tt.writerJoined, result.Patched)
			if result.Patched {
				require.Equal(t, "11", result.BaseRV)
				require.Equal(t, "12", result.LatestITS.ResourceVersion)
			} else {
				require.Empty(t, result.BaseRV)
			}
			live := &workloads.InstanceSet{}
			require.NoError(t, store.Get(ctx, key, live))
			require.Equal(t, live.ResourceVersion, result.LatestITS.ResourceVersion)
			require.Equal(t, live.Annotations, result.LatestITS.Annotations)
			require.Equal(t, "other-controller", live.Annotations["owner"])
			s, err := GetReplicasStatus(live)
			require.NoError(t, err)
			require.Equal(t, "loading", s.Status[0].Message)
			require.Equal(t, ptr.To(false), s.Status[0].DataLoaded)
			require.Equal(t, ptr.To(true), s.Status[0].MemberJoined)
			require.True(t, s.Status[1].Provisioned)
		})
	}
}

func TestKC6PatchReplicasStatusRetryLimits(t *testing.T) {
	conflict := apierrors.NewConflict(schema.GroupResource{Resource: "instancesets"}, "db", errors.New("stale version"))
	for _, tt := range []struct {
		name     string
		patchErr error
		cancel   bool
		attempts int
	}{
		{"conflicts exhausted", conflict, false, 5},
		{"other error", errors.New("access denied"), false, 1},
		{"timeout returned by writer after conflict", wait.ErrWaitTimeout, false, 2},
		{"cancelled after conflict", conflict, true, 1},
	} {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			its := kc6ReplicaITS(t)
			gets, patches := 0, 0
			cli := interceptor.NewClient(kc6ReplicaStore(t, its), interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					gets++
					return c.Get(ctx, key, obj, opts...)
				},
				Patch: func(context.Context, client.WithWatch, client.Object, client.Patch, ...client.PatchOption) error {
					patches++
					if tt.cancel {
						cancel()
					}
					if tt.patchErr == wait.ErrWaitTimeout && patches == 1 {
						return conflict
					}
					return tt.patchErr
				},
			})
			_, err := PatchReplicasStatusFunc(ctx, cli, nil, client.ObjectKeyFromObject(its), func(s *ReplicasStatus) (bool, error) {
				s.Status[0].Provisioned = true
				return true, nil
			})
			if tt.cancel {
				require.ErrorIs(t, err, context.Canceled)
			} else {
				require.ErrorIs(t, err, tt.patchErr)
			}
			require.Equal(t, tt.attempts, gets)
			require.Equal(t, tt.attempts, patches)
		})
	}
}

func TestKC6PatchReplicasStatusNilAnnotationsAndEmptyRV(t *testing.T) {
	for _, rv := range []string{"10", ""} {
		t.Run("rv="+rv, func(t *testing.T) {
			its := kc6ReplicaITS(t)
			its.Annotations = nil
			patches := 0
			cli := interceptor.NewClient(kc6ReplicaStore(t, its), interceptor.Funcs{
				Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
					err := c.Get(ctx, key, obj, opts...)
					obj.SetResourceVersion(rv)
					return err
				},
				Patch: func(ctx context.Context, c client.WithWatch, obj client.Object, patch client.Patch, opts ...client.PatchOption) error {
					patches++
					return c.Patch(ctx, obj, patch, opts...)
				},
			})
			result, err := PatchReplicasStatusFunc(context.Background(), cli, nil, client.ObjectKeyFromObject(its), func(s *ReplicasStatus) (bool, error) {
				s.Replicas = 1
				return true, nil
			})
			if rv == "" {
				require.Error(t, err)
				require.Zero(t, patches)
				return
			}
			require.NoError(t, err)
			require.True(t, result.Patched)
			require.Equal(t, 1, patches)
			require.Contains(t, result.LatestITS.Annotations, replicaStatusAnnotationKey)
		})
	}
}

func TestKC6MemberLeftJSON(t *testing.T) {
	var old ReplicaStatus
	require.NoError(t, json.Unmarshal([]byte(`{"name":"db-0","memberJoined":true}`), &old))
	require.Nil(t, old.MemberLeft)
	for _, left := range []*bool{nil, ptr.To(false), ptr.To(true)} {
		old.MemberLeft = left
		data, err := json.Marshal(old)
		require.NoError(t, err)
		var fields map[string]any
		require.NoError(t, json.Unmarshal(data, &fields))
		if left == nil {
			require.NotContains(t, fields, "memberLeft")
		} else {
			require.Equal(t, *left, fields["memberLeft"])
		}
		var current ReplicaStatus
		require.NoError(t, json.Unmarshal(data, &current))
		require.Equal(t, old, current)
		var legacy struct {
			MemberJoined *bool `json:"memberJoined"`
		}
		require.NoError(t, json.Unmarshal(data, &legacy))
		require.Equal(t, ptr.To(true), legacy.MemberJoined)
	}
}
