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
	"testing"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
)

func TestValidateExternalManagedConfigSources(t *testing.T) {
	const (
		namespace   = "default"
		clusterName = "test-cluster"
		compName    = "mysql"
		configName  = "mysql-config"
		sidecarName = "sidecar-config"
		cmName      = "mysql-cm"
	)

	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name                   string
		generation             int64
		config                 appsv1.ClusterComponentConfig
		compDefExternalManaged bool
		sidecarExternalManaged bool
		runningWorkload        *workloads.InstanceSet
		cm                     *corev1.ConfigMap
		wantErr                bool
	}{
		{
			name:                   "rejects external-managed configmap when referenced configmap is missing",
			generation:             1,
			config:                 externalManagedConfig(configName, cmName),
			compDefExternalManaged: true,
			wantErr:                true,
		},
		{
			name:                   "rejects external-managed configmap without kb component labels",
			generation:             1,
			config:                 externalManagedConfig(configName, cmName),
			compDefExternalManaged: true,
			cm:                     configMap(namespace, cmName, nil),
			wantErr:                true,
		},
		{
			name:                   "accepts existing external-managed configmap source already mounted by workload",
			generation:             2,
			config:                 externalManagedConfig(configName, cmName),
			compDefExternalManaged: true,
			runningWorkload:        workloadWithConfigVolume(configName+"-volume", cmName),
			cm:                     configMap(namespace, cmName, nil),
		},
		{
			name:                   "rejects changed external-managed configmap source without kb component labels",
			generation:             2,
			config:                 externalManagedConfig(configName, cmName),
			compDefExternalManaged: true,
			runningWorkload:        workloadWithConfigVolume(configName+"-volume", "old-"+cmName),
			cm:                     configMap(namespace, cmName, nil),
			wantErr:                true,
		},
		{
			name:                   "accepts external-managed configmap with only kb component labels",
			generation:             1,
			config:                 externalManagedConfig(configName, cmName),
			compDefExternalManaged: true,
			cm: configMap(namespace, cmName, map[string]string{
				constant.AppManagedByLabelKey:   constant.AppName,
				constant.AppInstanceLabelKey:    clusterName,
				constant.KBAppComponentLabelKey: compName,
			}),
		},
		{
			name:       "ignores user-specified configmap when config is not external-managed",
			generation: 1,
			config: appsv1.ClusterComponentConfig{
				Name: ptr.To(configName),
				ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{
					ConfigMap: &corev1.ConfigMapVolumeSource{
						LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
					},
				},
			},
			compDefExternalManaged: false,
		},
		{
			name:                   "rejects sidecar external-managed configmap without kb component labels",
			generation:             1,
			config:                 externalManagedConfig(sidecarName, cmName),
			sidecarExternalManaged: true,
			cm:                     configMap(namespace, cmName, nil),
			wantErr:                true,
		},
		{
			name:                   "accepts sidecar external-managed configmap with only kb component labels",
			generation:             1,
			config:                 externalManagedConfig(sidecarName, cmName),
			sidecarExternalManaged: true,
			cm: configMap(namespace, cmName, map[string]string{
				constant.AppManagedByLabelKey:   constant.AppName,
				constant.AppInstanceLabelKey:    clusterName,
				constant.KBAppComponentLabelKey: compName,
			}),
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var objs []client.Object
			if tt.cm != nil {
				objs = append(objs, tt.cm)
			}

			err := validateExternalManagedConfigSources(&componentTransformContext{
				Context: context.Background(),
				Client:  fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).Build(),
				Component: &appsv1.Component{
					ObjectMeta: metav1ObjectMeta(namespace,
						constant.GenerateClusterComponentName(clusterName, compName),
						tt.generation,
						constant.GetCompLabels(clusterName, compName)),
					Spec: appsv1.ComponentSpec{
						Configs: []appsv1.ClusterComponentConfig{tt.config},
					},
				},
				CompDef: &appsv1.ComponentDefinition{
					Spec: appsv1.ComponentDefinitionSpec{
						Configs: []appsv1.ComponentFileTemplate{{
							Name:            configName,
							ExternalManaged: ptr.To(tt.compDefExternalManaged),
						}},
					},
				},
				SynthesizeComponent: synthesizedComponentWithFileTemplates(
					configName, tt.compDefExternalManaged,
					sidecarName, tt.sidecarExternalManaged),
				RunningWorkload: tt.runningWorkload,
			})
			if tt.wantErr && err == nil {
				t.Fatal("expected error, got nil")
			}
			if !tt.wantErr && err != nil {
				t.Fatalf("expected no error, got %v", err)
			}
		})
	}
}

func TestValidateNonBlockingReconfigureActions(t *testing.T) {
	tests := []struct {
		name    string
		comp    *appsv1.Component
		wantErr bool
	}{
		{
			name: "rejects config reconfigure action",
			comp: &appsv1.Component{Spec: appsv1.ComponentSpec{
				Configs: []appsv1.ClusterComponentConfig{{
					ReconfigureAction: &appsv1.Action{NonBlocking: true},
				}},
			}},
			wantErr: true,
		},
		{
			name: "does not validate custom actions owned by higher-level APIs",
			comp: &appsv1.Component{Spec: appsv1.ComponentSpec{
				CustomActions: []appsv1.CustomAction{{
					Name:   "custom",
					Action: &appsv1.Action{NonBlocking: true},
				}},
			}},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := validateNonBlockingReconfigureActions(tt.comp)
			if (err != nil) != tt.wantErr {
				t.Fatalf("validateNonBlockingReconfigureActions() error = %v, wantErr %v", err, tt.wantErr)
			}
		})
	}
}

func externalManagedConfig(name, cmName string) appsv1.ClusterComponentConfig {
	return appsv1.ClusterComponentConfig{
		Name: ptr.To(name),
		ClusterComponentConfigSource: appsv1.ClusterComponentConfigSource{
			ConfigMap: &corev1.ConfigMapVolumeSource{
				LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
			},
		},
	}
}

func configMap(namespace, name string, labels map[string]string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1ObjectMeta(namespace, name, 0, labels),
		Data:       map[string]string{"config": "value"},
	}
}

func synthesizedComponentWithFileTemplates(configName string, compDefExternalManaged bool, sidecarName string, sidecarExternalManaged bool) *component.SynthesizedComponent {
	return &component.SynthesizedComponent{
		FileTemplates: []component.SynthesizedFileTemplate{
			{
				ComponentFileTemplate: appsv1.ComponentFileTemplate{
					Name:            configName,
					VolumeName:      configName + "-volume",
					ExternalManaged: ptr.To(compDefExternalManaged),
				},
				Config: true,
			},
			{
				ComponentFileTemplate: appsv1.ComponentFileTemplate{
					Name:            sidecarName,
					VolumeName:      sidecarName + "-volume",
					ExternalManaged: ptr.To(sidecarExternalManaged),
				},
				Config: true,
			},
		},
	}
}

func workloadWithConfigVolume(volumeName, cmName string) *workloads.InstanceSet {
	return &workloads.InstanceSet{
		Spec: workloads.InstanceSetSpec{
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					Volumes: []corev1.Volume{{
						Name: volumeName,
						VolumeSource: corev1.VolumeSource{
							ConfigMap: &corev1.ConfigMapVolumeSource{
								LocalObjectReference: corev1.LocalObjectReference{Name: cmName},
							},
						},
					}},
				},
			},
		},
	}
}

func metav1ObjectMeta(namespace, name string, generation int64, labels map[string]string) metav1.ObjectMeta {
	return metav1.ObjectMeta{
		Namespace:  namespace,
		Name:       name,
		Generation: generation,
		Labels:     labels,
	}
}

func TestInstanceTemplateExternalConfigSources(t *testing.T) {
	for _, scenario := range []string{"missing", "labels missing", "valid", "published", "disabled"} {
		t.Run(scenario, func(t *testing.T) {
			comp, synthesized, scheme := componentConfigFixture(t)
			config := externalManagedConfig("main", "rendered")
			config.ExternalManaged = ptr.To(true)
			synthesized.Instances = []appsv1.InstanceTemplate{{Name: "hot", Configs: []appsv1.ClusterComponentConfig{config}}}
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "rendered", Namespace: comp.Namespace}}
			var objects []client.Object
			if scenario != "missing" && scenario != "disabled" {
				objects = append(objects, cm)
			}
			if scenario == "valid" {
				cm.Labels = constant.GetCompLabels("db", "mysql")
			}
			var running *workloads.InstanceSet
			if scenario == "published" {
				running = &workloads.InstanceSet{Spec: workloads.InstanceSetSpec{Instances: []workloads.InstanceTemplate{{
					Name: "hot", Configs: []workloads.ConfigTemplate{{Name: "main", Volume: &workloads.ConfigVolumeBinding{ConfigMapName: cm.Name}}},
				}}}}
			}
			if scenario == "disabled" {
				synthesized.Instances[0].Replicas = ptr.To(int32(0))
			}
			err := validateExternalManagedConfigSources(&componentTransformContext{
				Context: context.Background(), Client: fake.NewClientBuilder().WithScheme(scheme).WithObjects(objects...).Build(),
				Component: comp, SynthesizeComponent: synthesized, RunningWorkload: running,
			})
			wantError := scenario == "missing" || scenario == "labels missing"
			if (err != nil) != wantError {
				t.Fatalf("source validation error = %v, want error %t", err, wantError)
			}
		})
	}
}
