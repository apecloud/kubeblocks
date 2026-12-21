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
	"encoding/json"
	"fmt"
	"hash/fnv"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/rand"
	"k8s.io/klog/v2"
	"sigs.k8s.io/controller-runtime/pkg/client"

	kbappsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/common"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
	"github.com/apecloud/kubeblocks/pkg/generics"
	viper "github.com/apecloud/kubeblocks/pkg/viperx"
)

// componentRBACTransformer puts the RBAC objects at the beginning of the DAG
type componentRBACTransformer struct{}

var _ graph.Transformer = &componentRBACTransformer{}

const EventReasonRBACManager = "RBACManager"
const EventReasonServiceAccountRollback = "ServiceAccountRollback"

func (t *componentRBACTransformer) Transform(ctx graph.TransformContext, dag *graph.DAG) error {
	transCtx, _ := ctx.(*componentTransformContext)
	graphCli, _ := transCtx.Client.(model.GraphClient)
	synthesizedComp := transCtx.SynthesizeComponent
	comp := transCtx.Component
	if isCompDeleting(transCtx.ComponentOrig) {
		return nil
	}
	if common.IsCompactMode(transCtx.ComponentOrig.Annotations) {
		transCtx.V(1).Info("Component is in compact mode, no need to create rbac related objects",
			"component", client.ObjectKeyFromObject(transCtx.ComponentOrig))
		return nil
	}

	var serviceAccountName string
	sa := &corev1.ServiceAccount{}
	// If the user has disabled rbac manager or specified comp.Spec.ServiceAccountName, it is now
	// the user's responsibility to provide appropriate serviceaccount.
	if serviceAccountName = transCtx.Component.Spec.ServiceAccountName; serviceAccountName != "" {
		// if user provided serviceaccount does not exist, raise error
		if err := transCtx.Client.Get(transCtx.Context, types.NamespacedName{Namespace: synthesizedComp.Namespace, Name: serviceAccountName}, sa); err != nil {
			if errors.IsNotFound(err) {
				transCtx.EventRecorder.Event(transCtx.Component, corev1.EventTypeWarning, EventReasonRBACManager,
					fmt.Sprintf("serviceaccount %v not found", serviceAccountName))
			}
			return err
		}
	}
	if !viper.GetBool(constant.EnableRBACManager) {
		transCtx.EventRecorder.Event(transCtx.Component, corev1.EventTypeNormal, EventReasonRBACManager, "RBAC manager is disabled")
		return nil
	}

	// user managed sa
	if serviceAccountName != "" {
		return t.handleRBACNewRule(transCtx, dag, serviceAccountName)
	}

	if err := t.handleRBACNewRule(transCtx, dag, ""); err != nil {
		return err
	}
	newName := constant.GenerateDefaultServiceAccountNameNew(synthesizedComp.FullCompName)
	runningITS := transCtx.RunningWorkload
	// new code path
	if runningITS == nil ||
		(runningITS.Annotations != nil && runningITS.Annotations[constant.ServiceAccountInUseAnnotationKey] == newName) {
		delete(comp.Annotations, constant.ComponentLastServiceAccountNameAnnotationKey)
		delete(comp.Annotations, constant.ComponentLastServiceAccountRuleHashAnnotationKey)

		// to prevent when an instanceset is newly created, its controller doesn't have time
		// to add the annoation for it. Then the component's reconciliation will
		// fall into old code path.
		synthesizedComp.AnnotationsInjectedToWorkload[constant.ServiceAccountInUseAnnotationKey] = newName
		return nil
	}

	// old code path
	var err error
	lastServiceAccountName := comp.Annotations[constant.ComponentLastServiceAccountNameAnnotationKey]
	lastHash := comp.Annotations[constant.ComponentLastServiceAccountRuleHashAnnotationKey]
	if serviceAccountName == "" {
		rollback, err := needRollbackServiceAccount(transCtx)
		if err != nil {
			return err
		}

		serviceAccountName = constant.GenerateDefaultServiceAccountName(synthesizedComp.CompDefName)
		if serviceAccountName != lastServiceAccountName && rollback {
			transCtx.EventRecorder.Event(comp, corev1.EventTypeNormal, EventReasonServiceAccountRollback, "Change to serviceaccount has been rolled back to prevent pod restart")
			serviceAccountName = lastServiceAccountName
		}
		// if no rolebinding is needed, sa will be created anyway, because other modules may reference it.
		sa, err = createOrUpdateServiceAccount(transCtx, serviceAccountName, graphCli, dag)
		if err != nil {
			return err
		}

		hash, err := computeServiceAccountRuleHash(transCtx)
		if err != nil {
			return err
		}

		if lastServiceAccountName != serviceAccountName || lastHash != hash {
			comp.Annotations[constant.ComponentLastServiceAccountNameAnnotationKey] = serviceAccountName
			comp.Annotations[constant.ComponentLastServiceAccountRuleHashAnnotationKey] = hash
			graphCli.Update(dag, transCtx.ComponentOrig, transCtx.Component)
		}

		synthesizedComp.AnnotationsInjectedToWorkload[constant.ProposedServiceAccountNameAnnotationKey] = newName
	}

	synthesizedComp.PodSpec.ServiceAccountName = serviceAccountName

	role, err := createOrUpdateRole(transCtx, graphCli, dag)
	if err != nil {
		return err
	}

	rbs, err := createOrUpdateRoleBinding(transCtx, role, serviceAccountName, graphCli, dag)
	if err != nil {
		return err
	}

	objs := []client.Object{role}
	if sa != nil {
		objs = append(objs, sa)
		// serviceAccount should be created before roleBinding and role
		for _, rb := range rbs {
			objs = append(objs, rb)
			graphCli.DependOn(dag, rb, sa, role)
		}
		// serviceAccount should be created before workload
		itsList := graphCli.FindAll(dag, &workloads.InstanceSet{})
		for _, its := range itsList {
			graphCli.DependOn(dag, its, sa)
		}
	}

	t.rbacInstanceAssistantObjects(synthesizedComp, objs)

	return nil
}

func (t *componentRBACTransformer) handleRBACNewRule(transCtx *componentTransformContext, dag *graph.DAG, userDefinedSAName string) error {
	synthesizedComp := transCtx.SynthesizeComponent
	graphCli, _ := transCtx.Client.(model.GraphClient)
	saName := userDefinedSAName
	var sa *corev1.ServiceAccount
	var err error
	if userDefinedSAName == "" {
		saName = constant.GenerateDefaultServiceAccountNameNew(synthesizedComp.FullCompName)
		// if no rolebinding is needed, sa will be created anyway, because other modules may reference it.
		sa, err = createOrUpdateServiceAccount(transCtx, saName, graphCli, dag)
		if err != nil {
			return err
		}
	}
	synthesizedComp.PodSpec.ServiceAccountName = saName
	rbs, err := createOrUpdateRoleBindingNew(transCtx, transCtx.CompDef, saName, graphCli, dag)
	if err != nil {
		return err
	}
	objs := []client.Object{sa}
	if sa != nil {
		// serviceAccount should be created before roleBinding and role
		for _, rb := range rbs {
			objs = append(objs, rb)
			graphCli.DependOn(dag, rb, sa)
		}
		// serviceAccount should be created before workload
		itsList := graphCli.FindAll(dag, &workloads.InstanceSet{})
		for _, its := range itsList {
			graphCli.DependOn(dag, its, sa)
		}
	}

	t.rbacInstanceAssistantObjects(synthesizedComp, objs)

	return nil
}

func reconcileRoleBinding(transCtx *componentTransformContext, rb *rbacv1.RoleBinding, graphCli model.GraphClient, dag *graph.DAG) error {
	if err := intctrlutil.SetOwnership(transCtx.Component, rb, model.GetScheme(), ""); err != nil {
		return err
	}
	old := &rbacv1.RoleBinding{}
	if err := graphCli.Get(transCtx.Context, client.ObjectKeyFromObject(rb), old); err != nil {
		if errors.IsNotFound(err) {
			graphCli.Create(dag, rb)
			return nil
		}
		return err
	}

	if model.IsObjectDeleting(old) {
		return intctrlutil.NewRequeueError(appsutil.RequeueDuration, fmt.Sprintf("waiting for RoleBinding %s to be deleted", rb.Name))
	}
	if old.RoleRef != rb.RoleRef {
		// roleRef is immutable. Only replace a binding owned by this Component.
		if !metav1.IsControlledBy(old, transCtx.Component) {
			return fmt.Errorf("cannot replace RoleBinding %s: not owned by Component %s", rb.Name, transCtx.Component.Name)
		}
		preconditions := client.Preconditions{UID: &old.UID, ResourceVersion: &old.ResourceVersion}
		graphCli.Delete(dag, old, model.WithClientOption(preconditions))
		return intctrlutil.NewRequeueError(appsutil.RequeueDuration, fmt.Sprintf("replacing RoleBinding %s", rb.Name))
	}

	if !labelAndAnnotationEqual(old, rb) || !equality.Semantic.DeepEqual(old.Subjects, rb.Subjects) || metav1.GetControllerOf(old) == nil {
		graphCli.Update(dag, old, rb)
	}
	return nil
}

func createOrUpdateRoleBindingNew(transCtx *componentTransformContext,
	cmpd *kbappsv1.ComponentDefinition, serviceAccountName string, graphCli model.GraphClient, dag *graph.DAG) ([]*rbacv1.RoleBinding, error) {
	res := make([]*rbacv1.RoleBinding, 0)

	if len(cmpd.Spec.PolicyRules) != 0 {
		// cluster role is handled by cmpd controller
		cmpdRoleBinding := buildRoleBinding(transCtx.SynthesizeComponent, serviceAccountName, &rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "ClusterRole",
			Name:     constant.GenerateDefaultRoleName(cmpd.Name),
		}, serviceAccountName)
		if err := reconcileRoleBinding(transCtx, cmpdRoleBinding, graphCli, dag); err != nil {
			return nil, err
		}
		res = append(res, cmpdRoleBinding)
	}

	if isLifecycleActionsEnabled(transCtx.CompDef) {
		clusterPodRoleBinding := buildRoleBinding(
			transCtx.SynthesizeComponent,
			fmt.Sprintf("%v-pod", serviceAccountName),
			&rbacv1.RoleRef{
				APIGroup: rbacv1.GroupName,
				Kind:     "ClusterRole",
				Name:     constant.RBACRoleName,
			},
			serviceAccountName,
		)
		if err := reconcileRoleBinding(transCtx, clusterPodRoleBinding, graphCli, dag); err != nil {
			return nil, err
		}
		res = append(res, clusterPodRoleBinding)
	}

	return res, nil
}

func (t *componentRBACTransformer) rbacInstanceAssistantObjects(synthesizedComp *component.SynthesizedComponent, objs []client.Object) {
	for _, obj := range objs {
		component.AddInstanceAssistantObject(synthesizedComp, obj)
	}
}

func computeServiceAccountRuleHash(transCtx *componentTransformContext) (string, error) {
	hash := fnv.New32a()
	data, err := json.Marshal(transCtx.SynthesizeComponent.PolicyRules)
	if err != nil {
		return "", err
	}
	hash.Write(data)
	enabled := transCtx.SynthesizeComponent.LifecycleActions.ComponentLifecycleActions != nil
	fmt.Fprint(hash, enabled)
	return rand.SafeEncodeString(fmt.Sprintf("%d", hash.Sum32())), nil
}

func needRollbackServiceAccount(transCtx *componentTransformContext) (rollback bool, err error) {
	hash, err := computeServiceAccountRuleHash(transCtx)
	if err != nil {
		return false, err
	}

	lastHash, ok := transCtx.Component.Annotations[constant.ComponentLastServiceAccountRuleHashAnnotationKey]
	if !ok {
		return false, nil
	}

	return hash == lastHash, nil
}

func labelAndAnnotationEqual(old, new metav1.Object) bool {
	// exclude component labels, since they are different for each component
	compLabels := constant.GetCompLabels("", "")
	oldLabels := make(map[string]string)
	for k, v := range old.GetLabels() {
		if _, ok := compLabels[k]; !ok {
			oldLabels[k] = v
		}
	}
	newLabels := make(map[string]string)
	for k, v := range new.GetLabels() {
		if _, ok := compLabels[k]; !ok {
			newLabels[k] = v
		}
	}
	return equality.Semantic.DeepEqual(oldLabels, newLabels) &&
		equality.Semantic.DeepEqual(old.GetAnnotations(), new.GetAnnotations())
}

func createOrUpdate[T any, PT generics.PObject[T]](transCtx *componentTransformContext,
	obj PT, graphCli model.GraphClient, dag *graph.DAG, cmpFn func(oldObj, newObj PT) bool) (PT, error) {
	oldObj := PT(new(T))
	if err := transCtx.Client.Get(transCtx.Context, client.ObjectKeyFromObject(obj), oldObj); err != nil {
		if errors.IsNotFound(err) {
			graphCli.Create(dag, obj)
			return obj, nil
		}
		return nil, err
	}
	// adopt any orphaned object
	if !cmpFn(oldObj, obj) || metav1.GetControllerOf(oldObj) == nil {
		transCtx.Logger.V(1).Info("updating rbac resources",
			"name", klog.KObj(obj).String(), "obj", fmt.Sprintf("%#v", obj))
		graphCli.Update(dag, oldObj, obj)
	}
	return obj, nil
}

func createOrUpdateServiceAccount(transCtx *componentTransformContext,
	serviceAccountName string, graphCli model.GraphClient, dag *graph.DAG) (*corev1.ServiceAccount, error) {
	synthesizedComp := transCtx.SynthesizeComponent

	sa := buildServiceAccount(synthesizedComp, serviceAccountName)
	if err := intctrlutil.SetOwnership(transCtx.Component, sa, model.GetScheme(), ""); err != nil {
		return nil, err
	}

	return createOrUpdate(transCtx, sa, graphCli, dag, func(old, new *corev1.ServiceAccount) bool {
		return labelAndAnnotationEqual(old, new) &&
			equality.Semantic.DeepEqual(old.ImagePullSecrets, new.ImagePullSecrets) &&
			equality.Semantic.DeepEqual(old.AutomountServiceAccountToken, new.AutomountServiceAccountToken)
	})
}

func createOrUpdateRole(transCtx *componentTransformContext, graphCli model.GraphClient, dag *graph.DAG) (*rbacv1.Role, error) {
	role := buildRole(transCtx.SynthesizeComponent, transCtx.CompDef)
	if role == nil {
		return nil, nil
	}
	if err := intctrlutil.SetOwnership(transCtx.Component, role, model.GetScheme(), ""); err != nil {
		return nil, err
	}
	return createOrUpdate(transCtx, role, graphCli, dag, func(old, new *rbacv1.Role) bool {
		return labelAndAnnotationEqual(old, new) &&
			equality.Semantic.DeepEqual(old.Rules, new.Rules)
	})
}

func createOrUpdateRoleBinding(transCtx *componentTransformContext,
	cmpdRole *rbacv1.Role, serviceAccountName string, graphCli model.GraphClient, dag *graph.DAG) ([]*rbacv1.RoleBinding, error) {
	res := make([]*rbacv1.RoleBinding, 0)

	if cmpdRole != nil {
		cmpdRoleBinding := buildRoleBinding(transCtx.SynthesizeComponent, serviceAccountName, &rbacv1.RoleRef{
			APIGroup: rbacv1.GroupName,
			Kind:     "Role",
			Name:     cmpdRole.Name,
		}, serviceAccountName)
		if err := reconcileRoleBinding(transCtx, cmpdRoleBinding, graphCli, dag); err != nil {
			return nil, err
		}
		res = append(res, cmpdRoleBinding)
	}

	if isLifecycleActionsEnabled(transCtx.CompDef) {
		clusterPodRoleBinding := buildRoleBinding(
			transCtx.SynthesizeComponent,
			fmt.Sprintf("%v-pod", serviceAccountName),
			&rbacv1.RoleRef{
				APIGroup: rbacv1.GroupName,
				Kind:     "ClusterRole",
				Name:     constant.RBACRoleName,
			},
			serviceAccountName,
		)
		if err := reconcileRoleBinding(transCtx, clusterPodRoleBinding, graphCli, dag); err != nil {
			return nil, err
		}
		res = append(res, clusterPodRoleBinding)
	}

	return res, nil
}

func buildServiceAccount(synthesizedComp *component.SynthesizedComponent, saName string) *corev1.ServiceAccount {
	return builder.NewServiceAccountBuilder(synthesizedComp.Namespace, saName).
		AddLabelsInMap(synthesizedComp.StaticLabels).
		AddLabelsInMap(constant.GetCompLabels(synthesizedComp.ClusterName, synthesizedComp.Name)).
		AddAnnotationsInMap(synthesizedComp.StaticAnnotations).
		SetImagePullSecrets(intctrlutil.BuildImagePullSecrets()).
		GetObject()
}

func buildRoleBinding(synthesizedComp *component.SynthesizedComponent, name string, roleRef *rbacv1.RoleRef, saName string) *rbacv1.RoleBinding {
	return builder.NewRoleBindingBuilder(synthesizedComp.Namespace, name).
		AddLabelsInMap(synthesizedComp.StaticLabels).
		AddLabelsInMap(constant.GetCompLabels(synthesizedComp.ClusterName, synthesizedComp.Name)).
		AddAnnotationsInMap(synthesizedComp.StaticAnnotations).
		SetRoleRef(*roleRef).
		AddSubjects(rbacv1.Subject{
			Kind:      rbacv1.ServiceAccountKind,
			Namespace: synthesizedComp.Namespace,
			Name:      saName,
		}).
		GetObject()
}

func buildRole(synthesizedComp *component.SynthesizedComponent, cmpd *kbappsv1.ComponentDefinition) *rbacv1.Role {
	rules := cmpd.Spec.PolicyRules
	if len(rules) == 0 {
		return nil
	}
	// Legacy Components share a Role named after their ServiceAccount. When the
	// rules are unchanged, keep both names until the workload migrates.
	return builder.NewRoleBuilder(synthesizedComp.Namespace, synthesizedComp.PodSpec.ServiceAccountName).
		AddLabelsInMap(synthesizedComp.StaticLabels).
		AddLabelsInMap(constant.GetCompLabels(synthesizedComp.ClusterName, synthesizedComp.Name)).
		AddAnnotationsInMap(synthesizedComp.StaticAnnotations).
		AddPolicyRules(rules).
		GetObject()
}

func isLifecycleActionsEnabled(compDef *kbappsv1.ComponentDefinition) bool {
	return compDef.Spec.LifecycleActions != nil
}
