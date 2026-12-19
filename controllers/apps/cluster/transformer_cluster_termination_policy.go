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

package cluster

import (
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/controller/controllerutil"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	"github.com/apecloud/kubeblocks/pkg/constant"
	"github.com/apecloud/kubeblocks/pkg/controller/graph"
	"github.com/apecloud/kubeblocks/pkg/controller/model"
)

type clusterTerminationPolicyTransformer struct{}

var _ graph.Transformer = &clusterTerminationPolicyTransformer{}

func (t *clusterTerminationPolicyTransformer) Transform(ctx graph.TransformContext, dag *graph.DAG) error {
	transCtx, _ := ctx.(*clusterTransformContext)
	cluster := transCtx.OrigCluster

	compList := &appsv1.ComponentList{}
	ml := client.MatchingLabels{constant.AppInstanceLabelKey: cluster.Name}
	if err := transCtx.Client.List(transCtx.Context, compList, client.InNamespace(cluster.Namespace), ml); err != nil {
		return err
	}

	var hasUpdate, policyChanged bool
	graphCli, _ := transCtx.Client.(model.GraphClient)
	for i := range compList.Items {
		comp := &compList.Items[i]
		// Remove the finalizer left by 1.0 and 1.1 even if GC has already started deletion.
		legacy := metav1.IsControlledBy(comp, cluster) && controllerutil.ContainsFinalizer(comp, constant.DBClusterFinalizerName)
		syncPolicy := cluster.IsDeleting() && cluster.Spec.TerminationPolicy != comp.Spec.TerminationPolicy
		if !legacy && !syncPolicy {
			continue
		}
		obj := comp.DeepCopy()
		if legacy {
			controllerutil.RemoveFinalizer(obj, constant.DBClusterFinalizerName)
		}
		if syncPolicy {
			obj.Spec.TerminationPolicy = cluster.Spec.TerminationPolicy
			policyChanged = true
		}
		graphCli.Update(dag, comp, obj)
		hasUpdate = true
	}

	if hasUpdate {
		transCtx.migratingComponentFinalizers = !policyChanged
		return graph.ErrPrematureStop
	}
	return nil
}
