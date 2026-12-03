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
	"slices"
	"strings"
	"text/template"
	"text/template/parse"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
)

// ResolveInstanceTemplateVars resolves variables for an InstanceTemplate.
// References that resolve only to the current Component use the template's
// effective resources, storage, and service version. A nil instance uses Component values.
func ResolveInstanceTemplateVars(ctx context.Context, cli client.Reader, synthesizedComp *SynthesizedComponent,
	definedVars []appsv1.EnvVar, instance *appsv1.InstanceTemplate) (map[string]string, error) {
	vars, _, err := resolveTemplateNEnvVars(ctx, cli, synthesizedComp, definedVars, instance)
	return vars, err
}

// InstanceTemplateVarScope identifies variables bound to fields declared in the InstanceTemplate.
func InstanceTemplateVarScope(synthesizedComp *SynthesizedComponent,
	definedVars []appsv1.EnvVar, instance *appsv1.InstanceTemplate) sets.Set[string] {
	scoped := sets.New[string]()
	for _, v := range definedVars {
		if ref := instanceTemplateVarReference(v.ValueFrom, instance); ref != nil {
			names, err := resolveReferentComponents(synthesizedComp, *ref)
			if err == nil && len(names) == 1 && names[0] == synthesizedComp.Name {
				scoped.Insert(v.Name)
			}
		}
	}
	addScopedVarReferences(scoped, definedVars)
	for _, v := range definedVars {
		if len(scoped) == 0 || v.Expression == nil || *v.Expression == "" {
			continue
		}
		// The value resolver evaluates expressions in declaration order.
		tpl, err := template.New("vars").Funcs(varTemplateFuncs).Parse(*v.Expression)
		if err != nil {
			continue // evaluation reports errors for expressions that can run
		}
		names := sets.New[string]()
		for name := range scoped {
			names.Insert(strings.ReplaceAll(name, "-", "_"))
		}
		if TemplateUsesVars(tpl, names) {
			scoped.Insert(v.Name)
		} else {
			scoped.Delete(v.Name)
		}
	}
	addScopedVarReferences(scoped, definedVars)
	return scoped
}

func instanceTemplateVarReference(source *appsv1.VarSource, instance *appsv1.InstanceTemplate) *appsv1.ClusterObjectReference {
	if source == nil || instance == nil {
		return nil
	}
	if ref := source.ResourceVarRef; ref != nil {
		var requests, limits corev1.ResourceList
		if instance.Resources != nil {
			requests, limits = instance.Resources.Requests, instance.Resources.Limits
		}
		_, cpu := requests[corev1.ResourceCPU]
		_, cpuLimit := limits[corev1.ResourceCPU]
		_, memory := requests[corev1.ResourceMemory]
		_, memoryLimit := limits[corev1.ResourceMemory]
		var overridden bool
		switch {
		case ref.CPU != nil:
			overridden = cpu
		case ref.CPULimit != nil:
			overridden = cpuLimit
		case ref.Memory != nil:
			overridden = memory
		case ref.MemoryLimit != nil:
			overridden = memoryLimit
		case ref.Storage != nil:
			overridden = slices.ContainsFunc(instance.VolumeClaimTemplates, func(claim appsv1.PersistentVolumeClaimTemplate) bool {
				return claim.Name == ref.Storage.Name
			})
		}
		if overridden {
			return &ref.ClusterObjectReference
		}
	}
	if ref := source.ComponentVarRef; ref != nil && ref.ServiceVersion != nil && instance.ServiceVersion != "" {
		return &ref.ClusterObjectReference
	}
	return nil
}

func addScopedVarReferences(scoped sets.Set[string], vars []appsv1.EnvVar) {
	inherited := sets.New[string]()
	for _, v := range vars {
		value := v.Value
		if v.Expression != nil && *v.Expression != "" {
			value = *v.Expression
		}
		for _, match := range varReferenceRegExp.FindAllStringSubmatchIndex(value, -1) {
			if (match[0] == 0 || value[match[0]-1] != '$') && scoped.Has(value[match[2]:match[3]]) {
				inherited.Insert(v.Name)
				break
			}
		}
	}
	for name := range inherited {
		scoped.Insert(name)
	}
}

// TemplateUsesVars reports whether the template can read any of the named variables.
// Passing the context to a function or a subtemplate can expose any variable in it.
func TemplateUsesVars(tpl *template.Template, names sets.Set[string]) bool {
	if len(names) == 0 || tpl.Tree == nil {
		return false
	}
	var usesVar func(parse.Node, bool) bool
	usesBranch := func(branch *parse.BranchNode, rootDot, keepDot bool) bool {
		return usesVar(branch.Pipe, rootDot) || usesVar(branch.List, rootDot && keepDot) || usesVar(branch.ElseList, rootDot)
	}
	isContext := func(node parse.Node, rootDot bool) bool {
		switch n := node.(type) {
		case *parse.DotNode:
			return rootDot
		case *parse.VariableNode:
			return slices.Equal(n.Ident, []string{"$"})
		}
		return false
	}
	usesVar = func(node parse.Node, rootDot bool) bool {
		uses := func(node parse.Node) bool { return usesVar(node, rootDot) }
		switch n := node.(type) {
		case *parse.ListNode:
			return n != nil && slices.ContainsFunc(n.Nodes, uses)
		case *parse.ActionNode:
			return uses(n.Pipe)
		case *parse.IfNode:
			return usesBranch(&n.BranchNode, rootDot, true)
		case *parse.RangeNode:
			return usesBranch(&n.BranchNode, rootDot, false)
		case *parse.WithNode:
			return usesBranch(&n.BranchNode, rootDot, false)
		case *parse.TemplateNode:
			return uses(n.Pipe)
		case *parse.PipeNode:
			return n != nil && slices.ContainsFunc(n.Cmds, func(command *parse.CommandNode) bool { return uses(command) })
		case *parse.CommandNode:
			if len(n.Args) == 3 && isContext(n.Args[1], rootDot) {
				fn, identifier := n.Args[0].(*parse.IdentifierNode)
				key, literal := n.Args[2].(*parse.StringNode)
				if identifier && literal && (fn.Ident == "index" || fn.Ident == "get" || fn.Ident == "hasKey") {
					return names.Has(key.Text)
				}
			}
			return slices.ContainsFunc(n.Args, uses)
		case *parse.FieldNode:
			return rootDot && names.Has(n.Ident[0])
		case *parse.VariableNode:
			return n.Ident[0] == "$" && (len(n.Ident) == 1 || names.Has(n.Ident[1]))
		case *parse.DotNode:
			return rootDot
		case *parse.ChainNode:
			return uses(n.Node)
		}
		return false
	}
	return usesVar(tpl.Tree.Root, true)
}

func componentWithInstanceTemplateOverrides(component *appsv1.Component, instance *appsv1.InstanceTemplate) *appsv1.Component {
	comp := component.DeepCopy()
	if instance.Resources != nil {
		merge := func(src corev1.ResourceList, dst *corev1.ResourceList) {
			for _, name := range []corev1.ResourceName{corev1.ResourceCPU, corev1.ResourceMemory} {
				if value, ok := src[name]; ok {
					if *dst == nil {
						*dst = make(corev1.ResourceList)
					}
					(*dst)[name] = value.DeepCopy()
				}
			}
		}
		merge(instance.Resources.Requests, &comp.Spec.Resources.Requests)
		merge(instance.Resources.Limits, &comp.Spec.Resources.Limits)
	}
	for _, claim := range instance.VolumeClaimTemplates {
		found := false
		for i := range comp.Spec.VolumeClaimTemplates {
			if comp.Spec.VolumeClaimTemplates[i].Name == claim.Name {
				comp.Spec.VolumeClaimTemplates[i] = *claim.DeepCopy()
				found = true
				break
			}
		}
		if !found {
			comp.Spec.VolumeClaimTemplates = append(comp.Spec.VolumeClaimTemplates, *claim.DeepCopy())
		}
	}
	if instance.ServiceVersion != "" {
		comp.Spec.ServiceVersion = instance.ServiceVersion
	}
	return comp
}
