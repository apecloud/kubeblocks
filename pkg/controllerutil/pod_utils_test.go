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

package controllerutil

import (
	"encoding/json"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	testapps "github.com/apecloud/kubeblocks/pkg/testutil/apps"
	testk8s "github.com/apecloud/kubeblocks/pkg/testutil/k8s"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

type TestResourceUnit struct {
	pvc               corev1.PersistentVolumeClaimSpec
	container         corev1.Container
	expectMemorySize  int64
	expectCPU         int
	expectStorageSize int64
}

func TestGetPodFailure(t *testing.T) {
	g := NewWithT(t)
	now := metav1.Now()
	pod := &corev1.Pod{Status: corev1.PodStatus{
		ContainerStatuses: []corev1.ContainerStatus{{State: corev1.ContainerState{
			Waiting: &corev1.ContainerStateWaiting{Message: "restart"},
		}}},
		Conditions: []corev1.PodCondition{{Type: corev1.ContainersReady, LastTransitionTime: now}},
	}}
	failed, deadline, message := GetPodFailure(pod)
	g.Expect(failed).To(BeTrue())
	g.Expect(deadline).To(Equal(now.Add(PodContainerFailedTimeout)))
	g.Expect(message).To(Equal("restart"))

	// Init failures use PodInitialized, never the regular container deadline.
	pod.Status.InitContainerStatuses = []corev1.ContainerStatus{{State: corev1.ContainerState{
		Terminated: &corev1.ContainerStateTerminated{ExitCode: 1, Message: "init failed"},
	}}}
	failed, deadline, message = GetPodFailure(pod)
	g.Expect(failed).To(BeTrue())
	g.Expect(deadline.IsZero()).To(BeTrue())
	g.Expect(message).To(Equal("init failed"))
	pod.Status.Conditions = append(pod.Status.Conditions, corev1.PodCondition{
		Type: corev1.PodInitialized, LastTransitionTime: metav1.NewTime(now.Add(-time.Minute)),
	})
	_, deadline, _ = GetPodFailure(pod)
	g.Expect(deadline).To(Equal(now.Add(-time.Minute + PodContainerFailedTimeout)))
}

func TestPodIsReady(t *testing.T) {
	pod := testk8s.NewFakePod("foo", 1)
	pod.Status.Conditions = []corev1.PodCondition{
		{
			Type:   corev1.PodReady,
			Status: corev1.ConditionTrue,
		},
	}
	pod.Labels = map[string]string{constant.RoleLabelKey: "leader"}
	if !PodIsReadyWithLabel(*pod) {
		t.Errorf("isReady returned false negative")
	}

	pod.DeletionTimestamp = &metav1.Time{Time: time.Now()}
	if PodIsReadyWithLabel(*pod) {
		t.Errorf("isReady returned false positive")
	}

	pod.Labels = nil
	if PodIsReadyWithLabel(*pod) {
		t.Errorf("isReady returned false positive")
	}

	pod.Status.Conditions = nil
	if PodIsReadyWithLabel(*pod) {
		t.Errorf("isReady returned false positive")
	}

	pod.Status.Conditions = []corev1.PodCondition{}
	if PodIsReadyWithLabel(*pod) {
		t.Errorf("isReady returned false positive")
	}
}

func TestGetPodRevision(t *testing.T) {
	pod := testk8s.NewFakePod("foo", 1)
	if GetPodRevision(pod) != "" {
		t.Errorf("revision should be empty")
	}

	pod.Labels = make(map[string]string, 0)
	pod.Labels[appsv1.StatefulSetRevisionLabel] = "bar"

	if GetPodRevision(pod) != "bar" {
		t.Errorf("revision not matched")
	}
}

func TestPodUtilitySmallHelpers(t *testing.T) {
	pod := corev1.Pod{
		Spec: corev1.PodSpec{
			Hostname:  "mysql-0",
			Subdomain: "mysql-headless",
			Containers: []corev1.Container{{
				Name:  "mysql",
				Ports: []corev1.ContainerPort{{Name: "mysql", ContainerPort: 3306}},
			}},
		},
		Status: corev1.PodStatus{PodIP: "10.0.0.1"},
	}
	if got := BuildPodHostDNS(&pod); got != "mysql-0.mysql-headless" {
		t.Fatalf("expected host dns, got %q", got)
	}
	pod.Spec.Subdomain = ""
	if got := BuildPodHostDNS(&pod); got != "10.0.0.1" {
		t.Fatalf("expected pod ip dns fallback, got %q", got)
	}
	if got := BuildPodHostDNS(nil); got != "" {
		t.Fatalf("expected empty dns for nil pod, got %q", got)
	}

	port, err := GetPortByName(pod, "mysql", "mysql")
	if err != nil || port != 3306 {
		t.Fatalf("expected mysql port 3306, got %d %v", port, err)
	}
	if _, err = GetPortByName(pod, "mysql", "missing"); err == nil {
		t.Fatalf("expected missing port error")
	}
	if vm := GetVolumeMountByVolume(&corev1.Container{VolumeMounts: []corev1.VolumeMount{{Name: "config"}}}, "config"); vm == nil || vm.Name != "config" {
		t.Fatalf("expected config volume mount")
	}
	if vm := GetVolumeMountByVolume(&corev1.Container{}, "missing"); vm != nil {
		t.Fatalf("expected nil volume mount")
	}

	if container := GetPodContainer(&pod, ""); container == nil || container.Name != "mysql" {
		t.Fatalf("expected first container")
	}
	if container := GetPodContainer(&pod, "missing"); container != nil {
		t.Fatalf("expected nil for missing container")
	}
}

func TestPodFailureAndDefaultResolution(t *testing.T) {
	oldMode := int32(0644)
	newSpec := corev1.PodSpec{
		Volumes: []corev1.Volume{{
			Name: "config",
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{
				DefaultMode: &oldMode,
			}},
		}},
		Containers: []corev1.Container{{
			Name:                     "mysql",
			ImagePullPolicy:          corev1.PullIfNotPresent,
			TerminationMessagePath:   "/dev/termination-log",
			TerminationMessagePolicy: corev1.TerminationMessageReadFile,
			LivenessProbe: &corev1.Probe{
				TimeoutSeconds:   3,
				PeriodSeconds:    4,
				SuccessThreshold: 1,
				FailureThreshold: 5,
				ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
					Scheme: corev1.URISchemeHTTP,
				}},
			},
		}},
		RestartPolicy:                 corev1.RestartPolicyAlways,
		DNSPolicy:                     corev1.DNSClusterFirst,
		TerminationGracePeriodSeconds: ptrInt64(30),
	}
	proto := corev1.PodSpec{
		Volumes: []corev1.Volume{{
			Name:         "config",
			VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{}},
		}},
		Containers: []corev1.Container{{
			Name:          "mysql",
			LivenessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{}}},
		}},
	}

	ResolvePodSpecDefaultFields(newSpec, &proto)
	if proto.RestartPolicy != corev1.RestartPolicyAlways ||
		proto.DNSPolicy != corev1.DNSClusterFirst ||
		*proto.TerminationGracePeriodSeconds != 30 ||
		*proto.Volumes[0].ConfigMap.DefaultMode != oldMode {
		t.Fatalf("expected pod defaults to be copied")
	}
	if proto.Containers[0].ImagePullPolicy != corev1.PullIfNotPresent ||
		proto.Containers[0].LivenessProbe.TimeoutSeconds != 3 ||
		proto.Containers[0].LivenessProbe.HTTPGet.Scheme != corev1.URISchemeHTTP {
		t.Fatalf("expected container defaults to be copied")
	}

	pod := &corev1.Pod{Status: corev1.PodStatus{
		InitContainerStatuses: []corev1.ContainerStatus{{
			Name: "init",
			State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{
				Message: "init failed",
			}},
		}},
		Conditions: []corev1.PodCondition{{
			Type:               corev1.PodInitialized,
			LastTransitionTime: metav1.NewTime(time.Now().Add(-PodContainerFailedTimeout - time.Second)),
		}},
	}}
	failed, timedOut, message := IsPodFailedAndTimedOut(pod)
	if !failed || !timedOut || message != "init failed" {
		t.Fatalf("expected timed out init failure, got failed=%v timedOut=%v message=%q", failed, timedOut, message)
	}
}

func TestBuildImagePullSecrets(t *testing.T) {
	defer viper.Set(constant.KBImagePullSecrets, "")
	viper.Set(constant.KBImagePullSecrets, `[{"name":"regcred"}]`)
	secrets := BuildImagePullSecrets()
	if len(secrets) != 1 || secrets[0].Name != "regcred" {
		t.Fatalf("expected regcred image pull secret, got %#v", secrets)
	}
}

func TestIsMatchConfigVersion(t *testing.T) {
	pod := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"config-hash": "v1"}}}
	if !IsMatchConfigVersion(pod, "config-hash", "v1") {
		t.Fatalf("expected matching config version")
	}
	if IsMatchConfigVersion(pod, "config-hash", "v2") {
		t.Fatalf("expected mismatched config version")
	}
	if IsMatchConfigVersion(&corev1.Pod{}, "config-hash", "v1") {
		t.Fatalf("expected missing labels not to match")
	}
}

func ptrInt64(v int64) *int64 {
	return &v
}

var _ = Describe("pod utils", func() {
	var (
		statefulSet     *appsv1.StatefulSet
		pod             *corev1.Pod
		configTemplates = []kbappsv1.ComponentFileTemplate{
			{
				Name:       "xxxxx",
				VolumeName: "config1",
			},
			{
				Name:       "xxxxx2",
				VolumeName: "config2",
			},
		}

		foundInitContainerConfigTemplates = []kbappsv1.ComponentFileTemplate{
			{
				Name:       "xxxxx",
				VolumeName: "config1_init_container",
			},
			{
				Name:       "xxxxx2",
				VolumeName: "config2_init_container",
			},
		}

		notFoundConfigTemplates = []kbappsv1.ComponentFileTemplate{
			{
				Name:       "xxxxx",
				VolumeName: "config1_not_fount",
			},
			{
				Name:       "xxxxx2",
				VolumeName: "config2_not_fount",
			},
		}
	)

	const (
		testContainers = `
{
  "name": "mysql",
  "imagePullPolicy": "IfNotPresent",
  "ports": [
    {
      "containerPort": 3306,
      "protocol": "TCP",
      "name": "mysql"
    },
    {
      "containerPort": 13306,
      "protocol": "TCP",
      "name": "paxos"
    }
  ],
  "volumeMounts": [
    {
      "mountPath": "/data/config",
      "name": "config1"
    },
    {
      "mountPath": "/data/config",
      "name": "config2"
    },
    {
      "mountPath": "/data",
      "name": "data"
    },
    {
      "mountPath": "/log",
      "name": "log"
    }
  ],
  "env": []
}
`
	)

	BeforeEach(func() {
		// Add any steup steps that needs to be executed before each test
		statefulSet = &appsv1.StatefulSet{}
		statefulSet.ObjectMeta.Name = "stateful_test"
		statefulSet.ObjectMeta.Namespace = "stateful_test_ns"

		container := corev1.Container{}
		if err := json.Unmarshal([]byte(testContainers), &container); err != nil {
			Fail("convert container failed!")
		}

		container2 := container.DeepCopy()
		container2.Name = "mysql2"
		container2.VolumeMounts[1].Name += "_not_found"
		container3 := container.DeepCopy()
		container3.Name = "mysql3"
		container3.VolumeMounts[0].Name += "_not_found"
		container3.EnvFrom = []corev1.EnvFromSource{
			{
				ConfigMapRef: &corev1.ConfigMapEnvSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "test-config-env"},
				},
			},
		}

		container4 := container.DeepCopy()
		container4.Name = "mysql4"
		container4.VolumeMounts = nil
		container4.EnvFrom = []corev1.EnvFromSource{
			{
				ConfigMapRef: &corev1.ConfigMapEnvSource{
					LocalObjectReference: corev1.LocalObjectReference{Name: "test-config-env"},
				},
			},
		}

		statefulSet.Spec.Template.Spec.Containers = []corev1.Container{
			*container2, *container3, container}

		// init container
		initContainer := container.DeepCopy()
		initContainer.Name = "init_mysql"
		initContainer2 := container.DeepCopy()
		initContainer2.Name = "init_mysql_2"
		initContainer3 := container.DeepCopy()
		initContainer3.Name = "init_mysql_3"
		initContainer.VolumeMounts[0].Name += "_init_container"
		initContainer.VolumeMounts[1].Name += "_init_container"
		statefulSet.Spec.Template.Spec.InitContainers = []corev1.Container{
			*initContainer, *initContainer2, *initContainer3}

		// init pod
		pod = &corev1.Pod{}
		pod.ObjectMeta.Name = "pod_test"
		pod.ObjectMeta.Namespace = "pod_test_ns"
		pod.Spec.Containers = []corev1.Container{container, *container2, *container3, *container4}
		pod.Spec.Volumes = []corev1.Volume{
			{
				Name: "config1",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "stateful_test-config1"},
					},
				},
			},
			{
				Name: "config2",
				VolumeSource: corev1.VolumeSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: "stateful_test-config2"},
					},
				},
			},
		}

	})

	// for test GetContainerByConfigSpec
	Context("GetContainerByConfigSpec test", func() {
		// found name: mysql3
		It("Should succeed with no error", func() {
			podSpec := &statefulSet.Spec.Template.Spec
			Expect(GetContainerByConfigSpec(podSpec, configTemplates)).To(Equal(&podSpec.Containers[2]))
		})
		// found name: init_mysql
		It("Should succeed with no error", func() {
			podSpec := &statefulSet.Spec.Template.Spec
			Expect(GetContainerByConfigSpec(podSpec, foundInitContainerConfigTemplates)).To(Equal(&podSpec.InitContainers[0]))
		})
		// not found container
		It("Should fail", func() {
			podSpec := &statefulSet.Spec.Template.Spec
			Expect(GetContainerByConfigSpec(podSpec, notFoundConfigTemplates)).To(BeNil(), "get container is nil!")
		})
	})

	// for test GetVolumeMountName
	Context("GetPodContainerWithVolumeMount test", func() {
		It("Should succeed with no error", func() {
			mountedContainers := GetPodContainerWithVolumeMount(&pod.Spec, "config1")
			Expect(len(mountedContainers)).To(Equal(2))
			Expect(mountedContainers[0].Name).To(Equal("mysql"))
			Expect(mountedContainers[1].Name).To(Equal("mysql2"))

			//
			mountedContainers = GetPodContainerWithVolumeMount(&pod.Spec, "config2")
			Expect(len(mountedContainers)).To(Equal(2))
			Expect(mountedContainers[0].Name).To(Equal("mysql"))
			Expect(mountedContainers[1].Name).To(Equal("mysql3"))
		})
		It("Should fail", func() {
			Expect(len(GetPodContainerWithVolumeMount(&pod.Spec, "not_exist_cm"))).To(Equal(0))

			emptyPod := corev1.Pod{}
			emptyPod.ObjectMeta.Name = "empty_test"
			emptyPod.ObjectMeta.Namespace = "empty_test_ns"
			Expect(GetPodContainerWithVolumeMount(&emptyPod.Spec, "not_exist_cm")).To(BeNil())

		})
	})

	// for test GetContainerWithVolumeMount
	Context("GetVolumeMountName test", func() {
		It("Should succeed with no error", func() {
			volume := GetVolumeMountName(pod.Spec.Volumes, "stateful_test-config1")
			Expect(volume).NotTo(BeNil())
			Expect(volume.Name).To(Equal("config1"))

			Expect(GetVolumeMountName(pod.Spec.Volumes, "stateful_test-config1")).To(Equal(&pod.Spec.Volumes[0]))
		})
		It("Should fail", func() {
			Expect(GetVolumeMountName(pod.Spec.Volumes, "not_exist_resource")).To(BeNil())
		})
	})

	// for test MemorySize or CoreNum
	Context("Get Resource test", func() {
		It("Resource exists limit", func() {
			testResources := []TestResourceUnit{
				// memory unit: Gi
				{
					container: corev1.Container{
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceMemory:  resource.MustParse("10Gi"),
								corev1.ResourceCPU:     resource.MustParse("6"),
								corev1.ResourceStorage: resource.MustParse("100G"),
							},
						},
					},
					expectMemorySize: 10 * 1024 * 1024 * 1024,
					expectCPU:        6,
				},
				// memory unit: G
				{
					container: corev1.Container{
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceMemory:  resource.MustParse("10G"),
								corev1.ResourceCPU:     resource.MustParse("16"),
								corev1.ResourceStorage: resource.MustParse("100G"),
							},
						},
					},
					expectMemorySize: 10 * 1000 * 1000 * 1000,
					expectCPU:        16,
				},
				// memory unit: no
				{
					container: corev1.Container{
						Resources: corev1.ResourceRequirements{
							Limits: corev1.ResourceList{
								corev1.ResourceMemory:  resource.MustParse("1024000"),
								corev1.ResourceCPU:     resource.MustParse("26"),
								corev1.ResourceStorage: resource.MustParse("100G"),
							},
						},
					},
					expectMemorySize: 1024000,
					expectCPU:        26,
				},
			}

			for i := range testResources {
				Expect(GetMemorySize(testResources[i].container)).To(BeEquivalentTo(testResources[i].expectMemorySize))
				Expect(GetCoreNum(testResources[i].container)).To(BeEquivalentTo(testResources[i].expectCPU))
			}
		})
		It("Resource not limit", func() {
			container := corev1.Container{}
			Expect(GetMemorySize(container)).To(BeEquivalentTo(0))
			Expect(GetCoreNum(container)).To(BeEquivalentTo(0))
		})
	})

	// for test MemorySize or CoreNum
	Context("Get pvc test", func() {
		It("Resource exists request", func() {
			testResources := []TestResourceUnit{
				// memory unit: Gi
				{
					pvc: corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("100Gi"),
							},
						},
					},
					expectStorageSize: 100 * 1024 * 1024 * 1024,
				},
				// memory unit: G
				{
					pvc: corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("100G"),
							},
						},
					},
					expectStorageSize: 100 * 1000 * 1000 * 1000,
				},
				// memory unit: no
				{
					pvc: corev1.PersistentVolumeClaimSpec{
						Resources: corev1.VolumeResourceRequirements{
							Requests: corev1.ResourceList{
								corev1.ResourceStorage: resource.MustParse("10000"),
							},
						},
					},
					expectStorageSize: 10000,
				},
			}

			for i := range testResources {
				Expect(GetStorageSizeFromPersistentVolume(corev1.PersistentVolumeClaimTemplate{
					Spec: testResources[i].pvc,
				})).To(BeEquivalentTo(testResources[i].expectStorageSize))
			}
		})
		It("Resource not request", func() {
			pvcTpl := corev1.PersistentVolumeClaimTemplate{}
			Expect(GetStorageSizeFromPersistentVolume(pvcTpl)).To(BeEquivalentTo(-1))
		})
	})

	Context("common funcs test", func() {
		It("GetContainersByConfigmap Should succeed with no error", func() {
			type args struct {
				containers []corev1.Container
				volumeName string
				envFrom    string
				filters    []containerNameFilter
			}
			tests := []struct {
				name string
				args args
				want []string
			}{{
				name: "test1",
				args: args{
					containers: pod.Spec.Containers,
					volumeName: "config1",
				},
				want: []string{"mysql", "mysql2"},
			}, {
				name: "test1",
				args: args{
					containers: pod.Spec.Containers,
					volumeName: "config1",
					filters: []containerNameFilter{
						func(name string) bool {
							return name != "mysql"
						},
					},
				},
				want: []string{"mysql"},
			}, {
				name: "test1",
				args: args{
					containers: pod.Spec.Containers,
					volumeName: "config2",
					filters: []containerNameFilter{
						func(name string) bool {
							return strings.HasPrefix(name, "mysql")
						},
					},
				},
				want: []string{},
			}, {
				name: "test_env",
				args: args{
					containers: pod.Spec.Containers,
					volumeName: "not-config2",
					envFrom:    "test-config-env",
					filters: []containerNameFilter{
						func(name string) bool {
							return false
						},
					},
				},
				want: []string{"mysql3", "mysql4"},
			}}
			for _, tt := range tests {
				Expect(GetContainersByConfigmap(tt.args.containers, tt.args.volumeName, tt.args.envFrom, tt.args.filters...)).Should(BeEquivalentTo(tt.want))
			}

		})
	})

	Context("test sort by pod name", func() {
		It("Should succeed with no error", func() {
			pods := []corev1.Pod{{
				ObjectMeta: metav1.ObjectMeta{Name: "pod-2"},
			}, {
				ObjectMeta: metav1.ObjectMeta{Name: "pod-3"},
			}, {
				ObjectMeta: metav1.ObjectMeta{Name: "pod-0"},
			}, {
				ObjectMeta: metav1.ObjectMeta{Name: "pod-1"},
			}}
			sort.Sort(ByPodName(pods))
			Expect(pods[0].Name).Should(Equal("pod-0"))
			Expect(pods[3].Name).Should(Equal("pod-3"))
		})
	})

	Context("ResolvePodSpecDefaultFields", func() {
		It("test sync pod spec default values set by k8s", func() {
			var (
				clusterName = "cluster"
				compName    = "component"
				podName     = "pod"
				role        = "leader"
			)
			pod := testapps.MockInstanceSetPod(&testCtx, nil, clusterName, compName, podName, role)
			ppod := testapps.NewPodFactory(testCtx.DefaultNamespace, "pod").
				AddAppInstanceLabel(clusterName).
				AddAppComponentLabel(compName).
				AddAppManagedByLabel().
				AddRoleLabel(role).
				AddControllerRevisionHashLabel("").
				AddVolume(corev1.Volume{
					Name: testapps.DataVolumeName,
					VolumeSource: corev1.VolumeSource{
						PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{
							ClaimName: fmt.Sprintf("%s-%s", testapps.DataVolumeName, podName),
						},
					},
				}).
				AddContainer(corev1.Container{
					Name:  testapps.DefaultMySQLContainerName,
					Image: testapps.ApeCloudMySQLImage,
					LivenessProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							HTTPGet: &corev1.HTTPGetAction{
								Path: "/hello",
								Port: intstr.FromInt(1024),
							},
						},
						TimeoutSeconds:   1,
						PeriodSeconds:    1,
						FailureThreshold: 1,
					},
					StartupProbe: &corev1.Probe{
						ProbeHandler: corev1.ProbeHandler{
							TCPSocket: &corev1.TCPSocketAction{
								Port: intstr.FromInt(1024),
							},
						},
					},
					VolumeMounts: []corev1.VolumeMount{
						{Name: testapps.DataVolumeName, MountPath: "/test"},
					},
				}).
				GetObject()
			ResolvePodSpecDefaultFields(pod.Spec, &ppod.Spec)
			Expect(reflect.DeepEqual(pod.Spec, ppod.Spec)).Should(BeTrue())
		})
	})
})

func TestBuildImagePullSecretsByEnv(t *testing.T) {
	tests := []struct {
		value    string
		expected []corev1.LocalObjectReference
	}{
		{
			value:    "",
			expected: nil,
		},
		{
			value: "[{\"name\":\"test\"}]",
			expected: []corev1.LocalObjectReference{
				{
					Name: "test",
				},
			},
		},
	}

	Context("test BuildImagePullSecrets", func() {
		It("Should succeed with no error", func() {
			for _, t := range tests {
				viper.Set(constant.KBImagePullSecrets, t.value)
				secrets := BuildImagePullSecrets()
				if t.value == "" {
					Expect(len(secrets)).To(Equal(0))
				} else {
					Expect(secrets).To(Equal(t.expected))
				}
			}
		})
	})
}
