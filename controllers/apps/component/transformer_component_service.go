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
	"fmt"
	"reflect"
	"slices"
	"strings"
	"time"

	"golang.org/x/exp/maps"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/validation"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/sets"
	"sigs.k8s.io/controller-runtime/pkg/client"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	workloadsv1 "github.com/apecloud/kubeblocks/apis/workloads/v1"
	appsutil "github.com/apecloud/kubeblocks/controllers/apps/util"
	"github.com/apecloud/kubeblocks/pkg/common"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/builder"
	"github.com/apecloud/kubeblocks/pkg/controller/component"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
	intctrlutil "github.com/apecloud/kubeblocks/pkg/controllerutil"
)

var (
	multiClusterServicePlacementInMirror = "mirror"
	multiClusterServicePlacementInUnique = "unique"
)

// componentServiceTransformer handles component services.
type componentServiceTransformer struct{}

var _ graph.Transformer = &componentServiceTransformer{}

func (t *componentServiceTransformer) Transform(ctx graph.TransformContext, dag *graph.DAG) error {
	transCtx, _ := ctx.(*componentTransformContext)

	if isCompDeleting(transCtx.ComponentOrig) {
		return nil
	}
	if common.IsCompactMode(transCtx.ComponentOrig.Annotations) {
		transCtx.V(1).Info("Component is in compact mode, no need to create service related objects", "component", client.ObjectKeyFromObject(transCtx.ComponentOrig))
		return nil
	}

	runningITS := transCtx.RunningWorkload
	protoITS, err := component.BuildInstanceSet(transCtx.SynthesizeComponent, transCtx.CompDef)
	if err != nil {
		return err
	}

	synthesizeComp := transCtx.SynthesizeComponent
	runningServices, err := t.listOwnedServices(transCtx.Context, transCtx.Client, transCtx.Component, synthesizeComp)
	if err != nil {
		return err
	}

	graphCli, _ := transCtx.Client.(model.GraphClient)
	// The controller executes the plan even on build errors. Publish Service
	// writes together only after all templates and existing keys are checked.
	serviceDAG := dag
	if slices.ContainsFunc(synthesizeComp.ComponentServices, hasServiceTemplates) ||
		slices.ContainsFunc(maps.Values(runningServices), hasServiceMetadata) {
		serviceDAG = graph.NewDAG()
		serviceDAG.AddVertex(dag.Root())
	}
	var delayedErr error
	for _, service := range synthesizeComp.ComponentServices {
		// component controller does not handle the default headless service; the default headless service is managed by the InstanceSet.
		if t.skipDefaultHeadlessSvc(synthesizeComp, &service) {
			continue
		}
		services, err := t.buildCompService(transCtx, &service, runningITS, protoITS)
		if err != nil {
			if !intctrlutil.IsDelayedRequeueError(err) {
				return err
			}
			delayedErr = err
		}
		for _, svc := range services {
			if err = t.createOrUpdateService(ctx, serviceDAG, graphCli, &service, svc, transCtx.ComponentOrig); err != nil {
				return err
			}
			delete(runningServices, svc.Name)
		}
		for _, svc := range services {
			component.AddInstanceAssistantObject(synthesizeComp, svc)
		}
	}

	if serviceDAG != dag {
		serviceDAG.RemoveVertex(dag.Root())
		dag.Merge(serviceDAG)
	}
	for svc := range runningServices {
		graphCli.Delete(dag, runningServices[svc])
	}

	return delayedErr
}

func (t *componentServiceTransformer) listOwnedServices(ctx context.Context, cli client.Reader,
	comp *appsv1.Component, synthesizedComp *component.SynthesizedComponent) (map[string]*corev1.Service, error) {
	services, err := component.ListOwnedServices(ctx, cli, synthesizedComp.Namespace, synthesizedComp.ClusterName, synthesizedComp.Name)
	if err != nil {
		return nil, err
	}
	owned := make(map[string]*corev1.Service)
	for i, svc := range services {
		if model.IsOwnerOf(comp, svc) && (!hasServiceMetadata(svc) || metav1.IsControlledBy(svc, comp)) {
			owned[svc.Name] = services[i]
		}
	}
	return owned, nil
}

func (t *componentServiceTransformer) buildCompService(transCtx *componentTransformContext,
	service *appsv1.ComponentService, runningITS, protoITS *workloadsv1.InstanceSet) ([]*corev1.Service, error) {
	if service.DisableAutoProvision != nil && *service.DisableAutoProvision {
		return nil, nil
	}

	if t.isPodService(service) {
		return t.buildPodService(transCtx, service, runningITS, protoITS)
	}
	return t.buildServices(transCtx.Component, transCtx.SynthesizeComponent, []*appsv1.ComponentService{service})
}

func (t *componentServiceTransformer) isPodService(service *appsv1.ComponentService) bool {
	return service.PodService != nil && *service.PodService
}

func (t *componentServiceTransformer) buildPodService(transCtx *componentTransformContext,
	service *appsv1.ComponentService, runningITS, protoITS *workloadsv1.InstanceSet) ([]*corev1.Service, error) {
	pods, pendingScaleIn, err := t.podsNameNSuffix(transCtx, runningITS, protoITS)
	if err != nil {
		return nil, err
	}

	services := make([]*appsv1.ComponentService, 0)
	for podName, suffix := range pods {
		svc := service.DeepCopy()
		svc.Name = fmt.Sprintf("%s-%s", service.Name, suffix)
		if len(service.ServiceName) == 0 {
			svc.ServiceName = suffix
		} else {
			svc.ServiceName = fmt.Sprintf("%s-%s", service.ServiceName, suffix)
		}
		if svc.Spec.Selector == nil {
			svc.Spec.Selector = make(map[string]string)
		}
		svc.Spec.Selector[constant.KBAppPodNameLabelKey] = podName
		services = append(services, svc)
	}
	serviceObjects, err := t.buildServices(transCtx.Component, transCtx.SynthesizeComponent, services)
	if err != nil {
		return nil, err
	}
	if pendingScaleIn {
		// Return the Services to retain along with a retry, so memberLeave and the
		// workload update can proceed while their eventual cleanup is still pending.
		return serviceObjects, intctrlutil.NewDelayedRequeueError(time.Second, "waiting for scaled-in instances to disappear before deleting pod services")
	}
	return serviceObjects, nil
}

func (t *componentServiceTransformer) podsNameNSuffix(transCtx *componentTransformContext, runningITS, protoITS *workloadsv1.InstanceSet) (map[string]string, bool, error) {
	desiredPodNames, err := component.GetDesiredPodNamesByITS(runningITS, protoITS)
	if err != nil {
		return nil, false, err
	}
	podNames := sets.New(desiredPodNames...)
	// The running workload still owns replicas whose memberLeave has not completed,
	// including replicas whose Pods are temporarily absent.
	if runningITS != nil {
		currentPodNames, err := component.GetCurrentPodNamesByITS(runningITS)
		if err != nil {
			return nil, false, err
		}
		podNames.Insert(currentPodNames...)
	}
	// Updating the InstanceSet does not synchronously remove its Pods. Keep their
	// addresses through termination, until the Pod objects have actually disappeared.
	instances, err := component.ListOwnedInstances(transCtx.Context, transCtx.Client, transCtx.Component, runningITS, protoITS)
	if err != nil {
		return nil, false, err
	}
	for _, pod := range instances {
		podNames.Insert(pod.Name)
	}
	pods := make(map[string]string)
	prefix := fmt.Sprintf("%s-", transCtx.SynthesizeComponent.FullCompName)
	for podName := range podNames {
		suffix, found := strings.CutPrefix(podName, prefix)
		if !found || len(suffix) == 0 {
			return nil, false, fmt.Errorf("invalid pod name when building pod services: %s", podName)
		}
		pods[podName] = suffix
	}
	return pods, podNames.Len() > len(desiredPodNames), nil
}

func (t *componentServiceTransformer) buildServices(comp *appsv1.Component,
	synthesizeComp *component.SynthesizedComponent, compServices []*appsv1.ComponentService) ([]*corev1.Service, error) {
	services := make([]*corev1.Service, 0, len(compServices))
	for _, compService := range compServices {
		svc, err := t.buildService(comp, synthesizeComp, compService)
		if err != nil {
			return nil, err
		}
		services = append(services, svc)
	}
	return services, nil
}

func (t *componentServiceTransformer) buildService(comp *appsv1.Component,
	synthesizeComp *component.SynthesizedComponent, service *appsv1.ComponentService) (*corev1.Service, error) {
	var (
		namespace   = synthesizeComp.Namespace
		clusterName = synthesizeComp.ClusterName
		compName    = synthesizeComp.Name
	)

	serviceFullName := constant.GenerateComponentServiceName(synthesizeComp.ClusterName, synthesizeComp.Name, service.ServiceName)
	builder := builder.NewServiceBuilder(namespace, serviceFullName).
		// Priority: static < dynamic < built-in
		AddLabelsInMap(synthesizeComp.StaticLabels).
		AddLabelsInMap(synthesizeComp.DynamicLabels).
		AddLabelsInMap(constant.GetCompLabels(clusterName, compName)).
		AddAnnotationsInMap(synthesizeComp.StaticAnnotations).
		AddAnnotationsInMap(synthesizeComp.DynamicAnnotations).
		AddAnnotationsInMap(service.Annotations).
		SetSpec(&service.Spec).
		AddSelectorsInMap(t.builtinSelector(comp)).
		Optimize4ExternalTraffic()

	// explicitly set the service type to ClusterIP if not specified
	if service.Spec.Type == "" {
		builder.SetType(corev1.ServiceTypeClusterIP)
	}

	if len(service.RoleSelector) > 0 && (service.PodService == nil || !*service.PodService) {
		if err := t.checkRoleSelector(synthesizeComp, service.Name, service.RoleSelector); err != nil {
			return nil, err
		}
		builder.AddSelector(constant.RoleLabelKey, service.RoleSelector)
	}

	svcObj := builder.GetObject()
	if _, reserved := svcObj.Annotations[serviceMetadataKey]; reserved {
		return nil, fmt.Errorf("service %s: annotation %q is reserved", serviceFullName, serviceMetadataKey)
	}
	if hasServiceTemplates(*service) {
		if !t.isPodService(service) {
			return nil, fmt.Errorf("service %s: metadata templates require podService", serviceFullName)
		}
		if err := applyServiceTemplates(svcObj, service, clusterName, compName); err != nil {
			return nil, fmt.Errorf("service %s: %w", serviceFullName, err)
		}
	}
	if err := setCompOwnershipNFinalizer(comp, svcObj); err != nil {
		return nil, err
	}
	return svcObj, nil
}

func (t *componentServiceTransformer) builtinSelector(comp *appsv1.Component) map[string]string {
	selectors := map[string]string{
		constant.AppManagedByLabelKey:   "",
		constant.AppInstanceLabelKey:    "",
		constant.KBAppComponentLabelKey: "",
		constant.KBAppReleasePhaseKey:   constant.ReleasePhaseStable,
	}
	for _, key := range maps.Keys(selectors) {
		if val, ok := comp.Labels[key]; ok {
			selectors[key] = val
		}
	}
	return selectors
}

func (t *componentServiceTransformer) checkRoleSelector(synthesizeComp *component.SynthesizedComponent,
	name string, roleSelector string) error {
	definedRoles := make(map[string]bool)
	for _, role := range synthesizeComp.Roles {
		definedRoles[strings.ToLower(role.Name)] = true
	}
	if !definedRoles[strings.ToLower(roleSelector)] {
		return fmt.Errorf("role selector for service is not defined, service: %s, role: %s", name, roleSelector)
	}
	return nil
}

func (t *componentServiceTransformer) skipDefaultHeadlessSvc(synthesizeComp *component.SynthesizedComponent, service *appsv1.ComponentService) bool {
	svcName := constant.GenerateComponentServiceName(synthesizeComp.ClusterName, synthesizeComp.Name, service.ServiceName)
	defaultHeadlessSvcName := constant.GenerateDefaultComponentHeadlessServiceName(synthesizeComp.ClusterName, synthesizeComp.Name)
	return svcName == defaultHeadlessSvcName
}

func (t *componentServiceTransformer) createOrUpdateService(ctx graph.TransformContext, dag *graph.DAG,
	graphCli model.GraphClient, compService *appsv1.ComponentService, service *corev1.Service, owner client.Object) error {
	var (
		kind       string
		podService = t.isPodService(compService)
	)

	if service.Annotations != nil {
		kind = service.Annotations[constant.KBAppMultiClusterServicePlacementKey]
		delete(service.Annotations, constant.KBAppMultiClusterServicePlacementKey)
	}
	if podService && len(kind) > 0 && kind != multiClusterServicePlacementInMirror && kind != multiClusterServicePlacementInUnique {
		return fmt.Errorf("invalid multi-cluster pod-service placement kind %s for service %s", kind, service.Name)
	}

	if podService && kind == multiClusterServicePlacementInUnique {
		service.Annotations[constant.KBAppMultiClusterObjectProvisionPolicyKey] = constant.KBAppMultiClusterObjectProvisionOrdinal
	}

	next, err := recordServiceMetadata(service, compService)
	if err != nil {
		return fmt.Errorf("service %s: %w", service.Name, err)
	}

	createOrUpdateService := func(service *corev1.Service) error {
		key := types.NamespacedName{
			Namespace: service.Namespace,
			Name:      service.Name,
		}
		originSvc := &corev1.Service{}
		if err := ctx.GetClient().Get(ctx.GetContext(), key, originSvc); err != nil {
			if apierrors.IsNotFound(err) {
				graphCli.Create(dag, service)
				return nil
			}
			return err
		}

		// don't update service not owned by the component, to keep compatible with existed cluster
		if !model.IsOwnerOf(owner, originSvc) {
			return nil
		}

		newSvc := originSvc.DeepCopy()
		managed := hasServiceMetadata(service) || hasServiceMetadata(originSvc)
		if managed {
			if !metav1.IsControlledBy(originSvc, owner) {
				return nil
			}
			if err := reconcileServiceMetadata(newSvc, next); err != nil {
				return fmt.Errorf("service %s: %w", service.Name, err)
			}
		}
		intctrlutil.MergeMetadataMapInplace(service.Labels, &newSvc.Labels)
		intctrlutil.MergeMetadataMapInplace(service.Annotations, &newSvc.Annotations)
		if managed {
			if err := validation.ValidateAnnotationsSize(newSvc.Annotations); err != nil {
				return fmt.Errorf("service %s: %w", service.Name, err)
			}
		}

		// if skip immutable check, update the service directly
		if skipImmutableCheckForComponentService(originSvc) {
			newSvc.Spec = service.Spec
			appsutil.ResolveServiceDefaultFields(&originSvc.Spec, &newSvc.Spec)
			if !reflect.DeepEqual(originSvc, newSvc) {
				graphCli.Update(dag, originSvc, newSvc)
			}
			return nil
		}
		// otherwise only support to update the override params defined in cluster.spec.componentSpec[].services
		overrideMutableParams := func() {
			// other fields are immutable, we can't update the service
			newSvc.Spec.Type = service.Spec.Type
			newSvc.Spec.Selector = service.Spec.Selector
		}
		overrideMutableParams()
		if !reflect.DeepEqual(originSvc, newSvc) {
			graphCli.Update(dag, originSvc, newSvc)
		}
		return nil
	}
	return createOrUpdateService(service)
}

func skipImmutableCheckForComponentService(svc *corev1.Service) bool {
	if svc.Annotations == nil {
		return false
	}
	skip, ok := svc.Annotations[constant.SkipImmutableCheckAnnotationKey]
	return ok && strings.ToLower(skip) == "true"
}
