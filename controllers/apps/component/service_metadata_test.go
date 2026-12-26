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
	"fmt"
	"maps"
	"testing"

	. "github.com/onsi/gomega"
	corev1 "k8s.io/api/core/v1"
)

func TestRenderServiceMetadata(t *testing.T) {
	g := NewWithT(t)
	templates := map[string]string{
		"static":      "team",
		"member":      "$(name).$(ns).$(name)",
		"escaped":     "$$(unknown)",
		"single-pass": "$(nested)",
	}
	input := maps.Clone(templates)
	values, err := renderServiceMetadata(templates, map[string]string{
		"name": "member-2", "ns": "db", "nested": "$(name)",
	})
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(values).To(Equal(map[string]string{
		"static": "team", "member": "member-2.db.member-2", "escaped": "$(unknown)", "single-pass": "$(name)",
	}))
	g.Expect(templates).To(Equal(input))

	values, err = renderServiceMetadata(templates, nil)
	g.Expect(err).To(MatchError(ContainSubstring("unknown variable")))
	g.Expect(values).To(BeNil())
	g.Expect(templates).To(Equal(input))
	values, err = renderServiceMetadata(nil, nil)
	g.Expect(err).NotTo(HaveOccurred())
	g.Expect(values).To(BeNil())
}

func TestCorruptServiceMetadataNeverReleasesKeys(t *testing.T) {
	g := NewWithT(t)
	for _, raw := range []string{
		`{"labels":{"member":"%s"},"annotations":{"host":"bad"}}`,
		`{"labels":{"member":"%s"},"unexpected":{}}`,
	} {
		svc := &corev1.Service{}
		svc.Labels = map[string]string{"member": "node"}
		svc.Annotations = map[string]string{serviceMetadataKey: fmt.Sprintf(raw, templateValueDigest("node"))}
		before := svc.DeepCopy()
		g.Expect(reconcileServiceMetadata(svc, serviceMetadataRecord{})).To(HaveOccurred())
		g.Expect(svc).To(Equal(before))
	}
}

func TestReconcileTemplateKeys(t *testing.T) {
	const key = "example.org/member"
	tracked := func(value string) map[string]string {
		return map[string]string{key: templateValueDigest(value)}
	}
	for _, tc := range []struct {
		name           string
		live, old, new map[string]string
		conflict       bool
		remove         bool
	}{
		{name: "new", new: tracked("a")},
		{name: "adopt matching value", live: map[string]string{key: "a"}, new: tracked("a")},
		{name: "preserve pre-existing value", live: map[string]string{key: "b"}, new: tracked("a"), conflict: true},
		{name: "update", live: map[string]string{key: "a"}, old: tracked("a"), new: tracked("b")},
		{name: "update conflicts with external change", live: map[string]string{key: "c"}, old: tracked("a"), new: tracked("b"), conflict: true},
		{name: "opt out", live: map[string]string{key: "a", "other": "keep"}, old: tracked("a"), remove: true},
		{name: "opt out after external change", live: map[string]string{key: "b"}, old: tracked("a")},
		{name: "opt out of empty value", live: map[string]string{key: ""}, old: tracked(""), remove: true},
		{name: "already removed", old: tracked("a")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			want := maps.Clone(tc.live)
			if tc.remove {
				delete(want, key)
			}
			err := reconcileTemplateKeys(tc.live, tc.old, tc.new)
			if (err != nil) != tc.conflict || !maps.Equal(tc.live, want) {
				t.Fatalf("got %v, err %v, want %v, conflict %t", tc.live, err, want, tc.conflict)
			}
		})
	}
}
