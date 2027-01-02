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
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"

	apps "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/validation"
	metavalidation "k8s.io/apimachinery/pkg/apis/meta/v1/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	"github.com/apecloud/kubeblocks/pkg/common"
	"github.com/apecloud/kubeblocks/pkg/constant"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

const serviceMetadataKey = "apps.kubeblocks.io/per-pod-service-metadata"

// Store only the digests of the rendered keys, alongside the Service they describe.
type serviceMetadataRecord struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
}

// renderServiceMetadata expands values without modifying the shared input map.
func renderServiceMetadata(templates, bindings map[string]string) (map[string]string, error) {
	if len(templates) == 0 {
		return nil, nil
	}
	values := make(map[string]string, len(templates))
	for key, pattern := range templates {
		var err error
		values[key] = common.Expand(pattern, func(name string) string {
			v, ok := bindings[name]
			if !ok && err == nil {
				err = fmt.Errorf("key %q references unknown variable %q", key, name)
			}
			return v
		})
		if err != nil {
			return nil, err
		}
	}
	return values, nil
}

func templateValueDigest(value string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(value)))
}

// reconcileTemplateKeys compares the live values with the previous and next
// template digests on a copy before the normal metadata merge.
// Only release a key if its value still matches our last write. The merge
// will restore any key that is now provided by a literal instead.
func reconcileTemplateKeys(live, previous, next map[string]string) error {
	for key, desired := range next {
		if value, exists := live[key]; exists {
			digest := templateValueDigest(value)
			if digest != previous[key] && digest != desired {
				return fmt.Errorf("key %q conflicts with an existing value", key)
			}
		}
	}
	for key, digest := range previous {
		if _, keep := next[key]; keep {
			continue
		}
		if value, exists := live[key]; exists && templateValueDigest(value) == digest {
			delete(live, key)
		}
	}
	return nil
}

func hasServiceTemplates(service appsv1.ComponentService) bool {
	return len(service.PerPodLabelsTemplate) > 0 || len(service.PerPodAnnotationsTemplate) > 0
}

func hasServiceMetadata(svc *corev1.Service) bool {
	_, ok := svc.Annotations[serviceMetadataKey]
	return ok
}

func reservedServiceKey(key string) bool {
	prefix, _, found := strings.Cut(key, "/")
	return found && (prefix == "kubeblocks.io" || strings.HasSuffix(prefix, ".kubeblocks.io"))
}

func reservedServiceLabel(key string) bool {
	return reservedServiceKey(key) || key == apps.ControllerRevisionHashLabelKey ||
		key == constant.AppManagedByLabelKey || key == constant.AppInstanceLabelKey
}

func applyServiceTemplates(svc *corev1.Service, service *appsv1.ComponentService, cluster, component string) error {
	bindings := map[string]string{
		constant.KBEnvClusterName: cluster,
		constant.KBEnvCompName:    component,
		constant.KBEnvNamespace:   svc.Namespace,
		"KB_SERVICE_NAME":         svc.Name,
		"KB_POD_NAME":             svc.Spec.Selector[constant.KBAppPodNameLabelKey],
	}
	labels, err := renderServiceMetadata(service.PerPodLabelsTemplate, bindings)
	if err != nil {
		return fmt.Errorf("perPodLabelsTemplate: %w", err)
	}
	annotations, err := renderServiceMetadata(service.PerPodAnnotationsTemplate, bindings)
	if err != nil {
		return fmt.Errorf("perPodAnnotationsTemplate: %w", err)
	}
	if errs := metavalidation.ValidateLabels(labels, field.NewPath("perPodLabelsTemplate")); len(errs) > 0 {
		return errs.ToAggregate()
	}
	if errs := validation.ValidateAnnotations(annotations, field.NewPath("perPodAnnotationsTemplate")); len(errs) > 0 {
		return errs.ToAggregate()
	}
	for key := range labels {
		_, selector := svc.Spec.Selector[key]
		if _, exists := svc.Labels[key]; exists || selector || reservedServiceLabel(key) {
			return fmt.Errorf("label %q is reserved or already configured", key)
		}
	}
	for key := range annotations {
		if _, exists := svc.Annotations[key]; exists || reservedServiceKey(key) {
			return fmt.Errorf("annotation %q is reserved or already configured", key)
		}
	}
	intctrlutil.MergeMetadataMapInplace(labels, &svc.Labels)
	intctrlutil.MergeMetadataMapInplace(annotations, &svc.Annotations)
	return nil
}

func templateDigests(templates, rendered map[string]string) map[string]string {
	if len(templates) == 0 {
		return nil
	}
	digests := make(map[string]string, len(templates))
	for key := range templates {
		digests[key] = templateValueDigest(rendered[key])
	}
	return digests
}

// Write the record and its values in the same Service operation.
func recordServiceMetadata(svc *corev1.Service, service *appsv1.ComponentService) (serviceMetadataRecord, error) {
	next := serviceMetadataRecord{
		Labels:      templateDigests(service.PerPodLabelsTemplate, svc.Labels),
		Annotations: templateDigests(service.PerPodAnnotationsTemplate, svc.Annotations),
	}
	if len(next.Labels)+len(next.Annotations) == 0 {
		return next, nil
	}
	raw, err := json.Marshal(next)
	if err != nil {
		return next, err
	}
	if svc.Annotations == nil {
		svc.Annotations = make(map[string]string)
	}
	svc.Annotations[serviceMetadataKey] = string(raw)
	return next, validation.ValidateAnnotationsSize(svc.Annotations)
}

// Only accept a complete record in the format written by this controller.
// A partial decode could release some keys and lose ownership of the rest.
func (r *serviceMetadataRecord) decode(raw string) error {
	if err := json.Unmarshal([]byte(raw), r); err != nil {
		return err
	}
	encoded, err := json.Marshal(r)
	if err != nil || string(encoded) != raw || len(r.Labels)+len(r.Annotations) == 0 {
		return fmt.Errorf("unexpected record format")
	}
	for key, digest := range r.Labels {
		if reservedServiceLabel(key) || !validTemplateDigest(digest) {
			return fmt.Errorf("invalid label record for %q", key)
		}
	}
	for key, digest := range r.Annotations {
		if reservedServiceKey(key) || !validTemplateDigest(digest) {
			return fmt.Errorf("invalid annotation record for %q", key)
		}
	}
	return nil
}

func validTemplateDigest(digest string) bool {
	decoded, err := hex.DecodeString(digest)
	return err == nil && len(decoded) == sha256.Size
}

func reconcileServiceMetadata(current *corev1.Service, next serviceMetadataRecord) error {
	var previous serviceMetadataRecord
	if raw, ok := current.Annotations[serviceMetadataKey]; ok {
		if err := previous.decode(raw); err != nil {
			return fmt.Errorf("invalid %s: %w", serviceMetadataKey, err)
		}
	}
	if err := reconcileTemplateKeys(current.Labels, previous.Labels, next.Labels); err != nil {
		return fmt.Errorf("labels: %w", err)
	}
	if err := reconcileTemplateKeys(current.Annotations, previous.Annotations, next.Annotations); err != nil {
		return fmt.Errorf("annotations: %w", err)
	}
	delete(current.Annotations, serviceMetadataKey)
	return nil
}
