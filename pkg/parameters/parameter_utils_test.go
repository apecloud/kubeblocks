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

package parameters

import (
	. "github.com/onsi/ginkgo/v2"
	. "github.com/onsi/gomega"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/pointer"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	configv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	cfgutil "github.com/apecloud/kubeblocks/pkg/parameters/util"
	testparameters "github.com/apecloud/kubeblocks/pkg/testutil/parameters"
)

var _ = Describe("Managed parameter inputs", func() {
	It("selects and groups original entries using logical field names", func() {
		inputs := &configv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"@hosts": pointer.String("db"), "port": nil, "@@hosts": pointer.String("other")},
			Updates: []configv1alpha1.ParameterUpdate{
				{Key: "hosts", Type: configv1alpha1.ParameterUpdateRemove},
				{Key: "port", Type: configv1alpha1.ParameterUpdateSet, Value: pointer.String("3306")},
				{Key: "@@hosts", Type: configv1alpha1.ParameterUpdateRemove},
				{Key: "@hosts", Type: configv1alpha1.ParameterUpdateSet, Value: pointer.String("peer")},
			},
			Templates: map[string]configv1alpha1.ConfigTemplateExtension{"config": {}},
		}
		selected := SelectManagedParameterInputs(inputs, map[string]bool{"hosts": true, "port": true})
		Expect(selected.Assignments).To(Equal(map[string]*string{"@hosts": pointer.String("db"), "port": nil}))
		Expect(selected.Updates).To(Equal([]configv1alpha1.ParameterUpdate{inputs.Updates[0], inputs.Updates[1], inputs.Updates[3]}))
		Expect(selected.Templates).To(BeEmpty())

		grouped := GroupManagedParameterInputs(inputs)
		Expect(grouped).To(HaveLen(3))
		Expect(grouped["hosts"].Updates).To(Equal([]configv1alpha1.ParameterUpdate{inputs.Updates[0], inputs.Updates[3]}))
		Expect(grouped["hosts"].Assignments).To(HaveKeyWithValue("@hosts", pointer.String("db")))
		Expect(grouped["@hosts"].Updates).To(Equal(inputs.Updates[2:3]))
		*selected.Assignments["@hosts"] = "changed"
		*grouped["hosts"].Updates[1].Value = "changed"
		Expect(*inputs.Assignments["@hosts"]).To(Equal("db"))
		Expect(*inputs.Updates[3].Value).To(Equal("peer"))
	})

	It("replaces only selected fields and preserves unrelated settings on retry", func() {
		current := &configv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"hosts": pointer.String("bad"), "port": pointer.String("3307")},
			Updates: []configv1alpha1.ParameterUpdate{
				{Key: "@hosts", Type: configv1alpha1.ParameterUpdateRemove},
				{Key: "log", Type: configv1alpha1.ParameterUpdateRemove},
			},
			Templates:        map[string]configv1alpha1.ConfigTemplateExtension{"config": {}},
			UnmanagedUpdates: []configv1alpha1.UnmanagedParameterUpdate{{Template: "config", File: "db.cnf"}},
		}
		saved := &configv1alpha1.ParameterInputs{
			Assignments: map[string]*string{"@hosts": nil, "port": pointer.String("3306")},
			Updates: []configv1alpha1.ParameterUpdate{
				{Key: "hosts", Type: configv1alpha1.ParameterUpdateRemove},
				{Key: "@hosts", Type: configv1alpha1.ParameterUpdateSet, Value: pointer.String("db")},
			},
		}
		fields := map[string]bool{"hosts": true}
		want := current.DeepCopy()
		delete(want.Assignments, "hosts")
		want.Assignments["@hosts"] = nil
		want.Updates = append(want.Updates[1:], saved.Updates...)
		got := ReplaceManagedParameterInputs(current, saved, fields)
		Expect(got).To(Equal(want))
		Expect(ReplaceManagedParameterInputs(got, saved, fields)).To(Equal(want))
		Expect(current.Assignments).To(HaveKey("hosts"))
		Expect(ReplaceManagedParameterInputs(current, saved, nil)).To(Equal(current))
	})

	It("clears missing fields and keeps templates and unmanaged updates", func() {
		fields := map[string]bool{"host": true}
		inputs := &configv1alpha1.ParameterInputs{Assignments: map[string]*string{"host": pointer.String("db")}}
		Expect(SelectManagedParameterInputs(nil, fields)).To(Equal(&configv1alpha1.ParameterInputs{}))
		Expect(ReplaceManagedParameterInputs(nil, inputs, fields)).To(Equal(inputs))
		Expect(ReplaceManagedParameterInputs(inputs, nil, fields)).To(BeNil())
		inputs.Templates = map[string]configv1alpha1.ConfigTemplateExtension{"config": {}}
		Expect(ReplaceManagedParameterInputs(inputs, nil, fields).Templates).To(Equal(inputs.Templates))
	})
})

var _ = Describe("resource Fetcher", func() {
	var compDefObj *appsv1.ComponentDefinition
	var paramDef1, paramDef2 *configv1alpha1.ParametersDefinition
	var configDescs []configv1alpha1.ComponentConfigDescription

	BeforeEach(func() {
		paramDef1 = testparameters.NewParametersDefinitionFactory("param_def1").
			SetConfigFile("file1").
			Schema(`
#Parameter: {
  param1: string
  param2: string
  param3: string
  param4: string
}`).GetObject()
		paramDef2 = testparameters.NewParametersDefinitionFactory("param_def2").
			SetConfigFile("file2").
			Schema(`
#Parameter: {
  param11: string
  param12: string
  param13: string
  param14: string
}`).GetObject()

		configDescs = []configv1alpha1.ComponentConfigDescription{
			{Name: "file1", TemplateName: configTemplateName, FileFormatConfig: &configv1alpha1.FileFormatConfig{Format: configv1alpha1.Ini}},
			{Name: "file2", TemplateName: configTemplateName, FileFormatConfig: &configv1alpha1.FileFormatConfig{Format: configv1alpha1.Ini}},
		}

		compDefObj = allFieldsCompDefObj(false)
		// clusterObj, _, _ = newAllFieldsClusterObj(compDefObj, false)
	})

	Context("ClassifyParamsFromConfigTemplate", func() {
		It("Should succeed with no error with one paramDef", func() {
			parameters := configv1alpha1.ComponentParameters{
				"param1": pointer.String("value1"),
				"param2": pointer.String("value2"),
			}

			paramItems, err := ClassifyParamsFromConfigTemplate(parameters, compDefObj, []*configv1alpha1.ParametersDefinition{paramDef1}, map[string]*corev1.ConfigMap{
				configTemplateName: {
					Data: map[string]string{
						"file1": "",
					}}}, configDescs)
			Expect(err).NotTo(HaveOccurred())
			Expect(paramItems).Should(HaveLen(1))
			Expect(paramItems[0].ConfigFileParams).Should(HaveLen(1))
			Expect(paramItems[0].ConfigFileParams).Should(HaveKey("file1"))
			Expect(paramItems[0].ConfigFileParams["file1"].Parameters).Should(HaveKey("param1"))
			Expect(paramItems[0].ConfigFileParams["file1"].Parameters).Should(HaveKey("param2"))
		})

		It("Should succeed with no error with multi paramDef", func() {

			parameters := configv1alpha1.ComponentParameters{
				"param1":  cfgutil.ToPointer("value1"),
				"param12": cfgutil.ToPointer("value2"),
			}

			paramItems, err := ClassifyParamsFromConfigTemplate(parameters, compDefObj, []*configv1alpha1.ParametersDefinition{paramDef1, paramDef2}, map[string]*corev1.ConfigMap{
				configTemplateName: {
					Data: map[string]string{
						"file1": "",
						"file2": "",
					}}}, configDescs)
			Expect(err).NotTo(HaveOccurred())
			Expect(paramItems).Should(HaveLen(1))
			Expect(paramItems[0].ConfigFileParams).Should(HaveLen(2))
			Expect(paramItems[0].ConfigFileParams).Should(HaveKey("file1"))
			Expect(paramItems[0].ConfigFileParams).Should(HaveKey("file2"))
			Expect(paramItems[0].ConfigFileParams["file1"].Parameters).Should(HaveKey("param1"))
			Expect(paramItems[0].ConfigFileParams["file2"].Parameters).Should(HaveKey("param12"))
		})
	})

})
