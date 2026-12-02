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

package instanceset

import (
	"testing"

	"k8s.io/utils/ptr"
)

func TestDirectConfigOverridesValidateInactiveTemplate(t *testing.T) {
	its, tree, _, _ := newDirectConfigFixture(t, "named")
	its.Spec.Instances[0].Replicas = ptr.To[int32](0)
	its.Spec.Instances[0].Configs[0].Volume.VolumeName = "missing"
	if _, err := NewValidationReconciler().Reconcile(tree); err == nil {
		t.Fatal("inactive template's invalid binding was accepted")
	}
}

func TestDirectConfigBindingValidatesEmptyInstanceSet(t *testing.T) {
	its, tree, _, _ := newDirectConfigFixture(t, "named")
	its.Spec.Replicas = ptr.To[int32](0)
	its.Spec.Instances = nil
	its.Spec.Configs[0].Volume.ConfigMapName = "different"
	if _, err := NewValidationReconciler().Reconcile(tree); err == nil {
		t.Fatal("invalid base binding was accepted without instance templates")
	}
}
