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

package instanceconfig

import (
	"encoding/json"
	"maps"
	"slices"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
)

// ToPod initializes the applied hashes on a desired Pod.
func ToPod(configs []workloads.ConfigTemplate, pod *corev1.Pod) error {
	if len(configs) == 0 {
		return nil
	}
	hashes := make(map[string]string, len(configs))
	for _, config := range configs {
		hashes[config.Name] = ptr.Deref(config.ConfigHash, "")
	}
	return writeHashes(pod, hashes)
}

func writeHashes(pod *corev1.Pod, hashes map[string]string) error {
	data, err := json.Marshal(hashes)
	if err != nil {
		return err
	}
	if pod.Annotations == nil {
		pod.Annotations = make(map[string]string)
	}
	pod.Annotations[constant.CMInsConfigurationHashLabelKey] = string(data)
	return nil
}

func readHashes(pod *corev1.Pod) (map[string]string, error) {
	var hashes map[string]string
	if raw := pod.Annotations[constant.CMInsConfigurationHashLabelKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &hashes); err != nil {
			return nil, err
		}
	}
	if hashes == nil {
		hashes = make(map[string]string)
	}
	return hashes, nil
}

func invalidateHashes(hashes map[string]string, configs []workloads.ConfigTemplate) bool {
	before := len(hashes)
	for _, config := range configs {
		if synchronousReload(config) {
			delete(hashes, config.Name)
		}
	}
	return len(hashes) != before
}

// FromPod returns only configurations with an applied hash.
func FromPod(pod *corev1.Pod) ([]workloads.InstanceConfigStatus, error) {
	hashes, err := readHashes(pod)
	if err != nil {
		return nil, err
	}
	var configs []workloads.InstanceConfigStatus
	for _, name := range slices.Sorted(maps.Keys(hashes)) {
		configs = append(configs, workloads.InstanceConfigStatus{Name: name, ConfigHash: ptr.To(hashes[name])})
	}
	return configs, nil
}

// ToUpdate distinguishes a missing entry from an applied empty hash.
func ToUpdate(desired []workloads.ConfigTemplate, pod *corev1.Pod) ([]workloads.ConfigTemplate, error) {
	if len(desired) == 0 {
		return nil, nil
	}
	hashes, err := readHashes(pod)
	if err != nil {
		return nil, err
	}
	var pending []workloads.ConfigTemplate
	for _, config := range desired {
		if hash, ok := hashes[config.Name]; !ok || hash != ptr.Deref(config.ConfigHash, "") {
			pending = append(pending, config)
		}
	}
	return pending, nil
}

// HasRestart reports pending configurations that require Pod replacement.
func HasRestart(configs []workloads.ConfigTemplate, pod *corev1.Pod) (bool, []string, error) {
	pending, err := ToUpdate(configs, pod)
	if err != nil {
		return false, nil, err
	}
	var names []string
	for _, config := range pending {
		if ptr.Deref(config.Restart, false) {
			names = append(names, config.Name)
		}
	}
	return len(names) > 0, names, nil
}
