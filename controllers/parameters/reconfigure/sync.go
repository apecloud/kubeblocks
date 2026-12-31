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

package reconfigure

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path/filepath"
	"reflect"
	"slices"
	"sort"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/utils/ptr"

	appsv1 "github.com/apecloud/kubeblocks/apis/apps/v1"
	parametersv1alpha1 "github.com/apecloud/kubeblocks/apis/parameters/v1alpha1"
	workloads "github.com/apecloud/kubeblocks/apis/workloads/v1"
	"github.com/apecloud/kubeblocks/pkg/parameters"
	"github.com/apecloud/kubeblocks/pkg/parameters/core"
)

const configFilesUpdated = "KB_CONFIG_FILES_UPDATED"

func init() {
	registerPolicy(NonePolicy, func(ctx Context) (Status, error) {
		return submit(ctx, nil, false)
	})
	registerPolicy(SyncDynamicReloadPolicy, syncPolicy)
	registerPolicy(DynamicReloadAndRestartPolicy, syncNRestartPolicy)
}

var (
	syncPolicy         = createSyncPolicy(false)
	syncNRestartPolicy = createSyncPolicy(true)
)

// IsSyncExec identifies actions whose final result can be observed by Parameters.
func IsSyncExec(action *appsv1.Action) bool {
	return action != nil && action.Exec != nil && !action.NonBlocking
}

// IsSyncExecTarget reports whether a published target requires a template Exec result.
func IsSyncExecTarget(tpl *appsv1.ComponentFileTemplate, target *appsv1.ClusterComponentConfig) bool {
	return tpl != nil && IsSyncExec(tpl.Reconfigure) && target != nil && ptr.Deref(target.Reconfigure, false) &&
		target.ReconfigureAction == nil && len(target.ReconfigureArgs) != 0
}

// FileParameters returns the reload arguments and reports static removals
// skipped by the policy walker, including those that require only a restart.
func (c Context) FileParameters() (parametersv1alpha1.ComponentParameters, bool) {
	pd := c.ParametersDef
	reloadStatic := parameters.ReloadStaticParameters(pd)
	dynamicOnly := parameters.NeedDynamicReloadAction(pd) && !reloadStatic
	templateExec := pd.ReloadAction == nil && IsSyncExec(c.ConfigTemplate.Reconfigure)
	removedStatic := false
	params := make(parametersv1alpha1.ComponentParameters)
	for _, file := range core.GenerateVisualizedParamsList(c.Patch, []parametersv1alpha1.ComponentConfigDescription{*c.ConfigDescription}) {
		if file.UpdateType != core.UpdatedType {
			continue
		}
		for _, p := range file.Parameters {
			dynamic := core.IsDynamicParameter(p.Key, pd)
			if !dynamic && p.Value == nil {
				removedStatic = true
			}
			if dynamicOnly && !dynamic {
				continue
			}
			if p.Value != nil || (templateExec && (dynamic || reloadStatic)) {
				params[p.Key] = p.Value
			}
		}
	}
	return params, removedStatic
}

func createSyncPolicy(restart bool) func(Context) (Status, error) {
	return func(ctx Context) (Status, error) {
		params := ctx.ReloadParameters
		if params == nil {
			params, _ = ctx.FileParameters()
		}
		if len(params) == 0 {
			// Legacy reload generation in release-1.1 only happened when there were
			// reloadable params left after filtering. Keep the same gate here for
			// compatibility, even though "should invoke reload action" is not purely
			// equivalent to "has reloadable params" as an abstract rule.
			//
			// No reloadable params, but a restart can still be required (static params
			// change or merge-reload-and-restart). Keep the same release-1.1 fallback:
			// when no reload task is generated, we still submit the restart.
			if restart {
				return submit(ctx, nil, true)
			}
			return makeStatus(StatusNone, withReason("has NO updated parameters")), nil
		}
		if shouldBuildLegacyReconfigureAction(ctx, params, restart) {
			if err := ValidateLegacyConfigManagerRuntime(ctx.ITS); err != nil {
				return makeStatus(StatusFailed, withReason(err.Error())), nil
			}
		}
		return submit(ctx, params, restart)
	}
}

func submit(ctx Context, parameters parametersv1alpha1.ComponentParameters, restart bool) (Status, error) {
	var sources [][]appsv1.ClusterComponentConfig
	if ctx.ClusterComponent != nil {
		sources = append(sources, ctx.ClusterComponent.Configs)
	}
	if ctx.Component != nil {
		sources = append(sources, ctx.Component.Spec.Configs)
	}
	for _, configs := range sources {
		for _, config := range configs {
			if ptr.Deref(config.Name, "") == ctx.ConfigTemplate.Name && config.ConfigMap != nil &&
				ctx.ConfigMapName != "" && config.ConfigMap.Name != ctx.ConfigMapName {
				err := fmt.Errorf("configuration %q source changed from ConfigMap %q to %q", ctx.ConfigTemplate.Name, ctx.ConfigMapName, config.ConfigMap.Name)
				return makeStatus(StatusFailedAndRetry, withReason(err.Error())), err
			}
		}
	}
	configs := ctx.targetConfigs()
	var config *appsv1.ClusterComponentConfig
	for i, cfg := range *configs {
		if ptr.Deref(cfg.Name, "") == ctx.ConfigTemplate.Name {
			config = &(*configs)[i]
			break
		}
	}
	if config == nil {
		// Ordinary Component targets leave source unset in Cluster because apps
		// preserves the Component's existing binding when merging the target.
		*configs = append(*configs, appsv1.ClusterComponentConfig{
			Name: ptr.To(ctx.ConfigTemplate.Name),
		})
		config = &(*configs)[len(*configs)-1]
	}
	if ctx.Component != nil && configs == &ctx.Component.Spec.Configs && config.ConfigMap == nil && ctx.ConfigMapName != "" {
		// Shard targets are written directly to Component, so persist the source
		// with the hash and action for later Cluster reconciliation to inherit.
		config.ConfigMap = &corev1.ConfigMapVolumeSource{
			LocalObjectReference: corev1.LocalObjectReference{Name: ctx.ConfigMapName},
		}
	}
	if !ptr.Equal(config.ConfigHash, ctx.getTargetConfigHash()) {
		return applyChanges(ctx, config, parameters, restart), nil
	}
	if ctx.ReloadParameters != nil && (!ptr.Deref(config.Reconfigure, false) ||
		ptr.Deref(config.Restart, false) != restart || !reflect.DeepEqual(config.ReconfigureArgs, buildReconfigureArgs(parameters)) ||
		config.Variables[configFilesUpdated] != buildUpdatedConfigFileChecksums(ctx)[configFilesUpdated]) {
		return applyChanges(ctx, config, parameters, restart), nil
	}
	return ObserveTarget(ctx, config), nil
}

func applyChanges(ctx Context, config *appsv1.ClusterComponentConfig, params parametersv1alpha1.ComponentParameters, restart bool) Status {
	if !shouldBuildLegacyReconfigureAction(ctx, params, restart) && shouldRejectTemplateReconfigureAction(ctx, params, restart) {
		return makeStatus(StatusFailed, withReason("parameter update reconfigure currently supports only exec actions"))
	}
	var systemParams map[string]string
	if shouldUseTemplateReconfigureAction(ctx, params, restart) {
		systemParams = buildUpdatedConfigFileChecksums(ctx)
	}
	config.ConfigHash = ctx.getTargetConfigHash()
	// Keep restart explicit so an old persisted `restart: true` is actively cleared.
	config.Restart = ptr.To(restart)
	config.Reconfigure = ptr.To(false)
	config.ReconfigureArgs = nil
	config.Variables = clearReconfigureSystemParameters(config.Variables)
	switch {
	case shouldBuildLegacyReconfigureAction(ctx, params, restart):
		config.Reconfigure = ptr.To(true)
		config.ReconfigureAction = reloadActionToReconfigureAction(ctx, params)
	case shouldUseTemplateReconfigureAction(ctx, params, restart):
		config.Reconfigure = ptr.To(true)
		config.ReconfigureAction = nil
		config.ReconfigureArgs = buildReconfigureArgs(params)
		config.Variables = mergeReconfigureSystemParameters(config.Variables, systemParams)
	default:
		config.ReconfigureAction = nil
	}
	return makeStatus(StatusRetry, withReason("apply configuration changes"), withExpected(int32(ctx.getTargetReplicas())), withSucceed(0))
}

func buildReconfigureArgs(params parametersv1alpha1.ComponentParameters) [][]string {
	if len(params) == 0 {
		return nil
	}
	keys := make([]string, 0, len(params))
	for key := range params {
		keys = append(keys, key)
	}
	sort.Strings(keys)
	args := make([][]string, 0, len(keys))
	for _, key := range keys {
		arg := []string{key}
		if value := params[key]; value != nil {
			arg = append(arg, *value)
		}
		args = append(args, arg)
	}
	return args
}

func clearReconfigureSystemParameters(vars map[string]string) map[string]string {
	if len(vars) == 0 {
		return vars
	}
	delete(vars, configFilesUpdated)
	return vars
}

func mergeReconfigureSystemParameters(vars map[string]string, params map[string]string) map[string]string {
	if len(params) == 0 {
		return vars
	}
	if vars == nil {
		vars = make(map[string]string, len(params))
	}
	for k, v := range params {
		vars[k] = v
	}
	return vars
}

func buildUpdatedConfigFileChecksums(ctx Context) map[string]string {
	var sums []string
	for file, content := range ctx.ConfigData {
		if ctx.ConfigDescription != nil && ctx.ConfigDescription.Name != file {
			continue
		}
		if path := resolveMountedConfigFilePath(ctx, file); file != "" && path != "" {
			sums = append(sums, fmt.Sprintf("%s:%x", path, sha256.Sum256([]byte(content))))
		}
	}
	if len(sums) == 0 {
		return nil
	}
	sort.Strings(sums)
	return map[string]string{configFilesUpdated: strings.Join(sums, ",")}
}

func resolveMountedConfigFilePath(ctx Context, file string) string {
	volumeName := ctx.ConfigTemplate.VolumeName
	if volumeName == "" || ctx.ITS == nil {
		return ""
	}
	for _, container := range ctx.ITS.Spec.Template.Spec.Containers {
		for _, mount := range container.VolumeMounts {
			if mount.Name == volumeName {
				return filepath.Join(mount.MountPath, file)
			}
		}
	}
	return ""
}

// shouldBuildLegacyReconfigureAction returns true only when this change should be translated
// into a config-manager gRPC proxy call. This excludes auto-triggered legacy reloads and the
// merged-restart case where release-1.1 would restart without issuing a separate sync reload.
func shouldBuildLegacyReconfigureAction(ctx Context, params parametersv1alpha1.ComponentParameters, restart bool) bool {
	if len(params) == 0 {
		// This compatibility path intentionally follows the legacy task-generation
		// rule from release-1.1: without reloadable params, no standalone reload task
		// was produced. Keep that behavior here so the new reconfigure action matches
		// the old reload-action trigger conditions.
		return false
	}
	if ctx.ParametersDef == nil || ctx.ParametersDef.ReloadAction == nil {
		return false
	}
	if ctx.ParametersDef.ReloadAction.AutoTrigger != nil {
		return false
	}
	if ctx.ParametersDef.ReloadAction.ShellTrigger == nil {
		return false
	}
	if restart && !parameters.NeedDynamicReloadAction(ctx.ParametersDef) {
		return false
	}
	return true
}

func shouldUseTemplateReconfigureAction(ctx Context, params parametersv1alpha1.ComponentParameters, restart bool) bool {
	return shouldInvokeTemplateReconfigureAction(ctx, params, restart) && ctx.ConfigTemplate.Reconfigure.Exec != nil
}

func shouldRejectTemplateReconfigureAction(ctx Context, params parametersv1alpha1.ComponentParameters, restart bool) bool {
	return shouldInvokeTemplateReconfigureAction(ctx, params, restart) && ctx.ConfigTemplate.Reconfigure.Exec == nil
}

func shouldInvokeTemplateReconfigureAction(ctx Context, params parametersv1alpha1.ComponentParameters, restart bool) bool {
	if len(params) == 0 || ctx.ConfigTemplate.Reconfigure == nil {
		return false
	}
	if !restart || ctx.ReloadParameters != nil {
		return true
	}
	if ctx.ParametersDef == nil {
		return false
	}
	return parameters.ReloadStaticParameters(ctx.ParametersDef) || parameters.NeedDynamicReloadAction(ctx.ParametersDef)
}

func reloadActionToReconfigureAction(ctx Context, params parametersv1alpha1.ComponentParameters) *appsv1.Action {
	pd := ctx.ParametersDef
	if pd == nil || pd.ReloadAction == nil || pd.ReloadAction.ShellTrigger == nil {
		return nil
	}
	request, err := legacyConfigManagerRequestParams(ctx, params)
	if err != nil {
		ctx.Log.Error(err, "failed to build config-manager proxy request")
		return nil
	}
	return &appsv1.Action{
		GRPC: &appsv1.GRPCAction{
			Port:    strconv.Itoa(resolveLegacyConfigManagerPort(ctx.ITS)),
			Service: legacyConfigManagerGRPCService,
			Method:  legacyConfigManagerGRPCMethod,
			Request: request,
			Response: appsv1.GRPCResponse{
				Status: "errMessage",
			},
		},
	}
}

func legacyConfigManagerRequestParams(ctx Context, params parametersv1alpha1.ComponentParameters) (appsv1.GRPCRequest, error) {
	paramsData, err := json.Marshal(params)
	if err != nil {
		return nil, err
	}
	return appsv1.GRPCRequest{
		"configSpec": ctx.ConfigTemplate.Name,
		"configFile": resolveConfigFile(ctx.ConfigDescription),
		"params":     string(paramsData),
	}, nil
}

func resolveConfigFile(desc *parametersv1alpha1.ComponentConfigDescription) string {
	if desc == nil {
		return ""
	}
	return desc.Name
}

// ObserveTarget checks the published Apps target against the current workload.
// The rendered ConfigMap in ctx can already describe a newer target.
func ObserveTarget(ctx Context, target *appsv1.ClusterComponentConfig) Status {
	var (
		replicas   = int32(ctx.getTargetReplicas())
		configHash = target.ConfigHash
	)
	syncExec := IsSyncExecTarget(&ctx.ConfigTemplate, target)
	// Apps preserves a mandatory template restart even for a reload-only request.
	restart := ptr.Deref(ctx.ConfigTemplate.RestartOnFileChange, false) || ptr.Deref(target.Restart, false)
	if syncExec && (ctx.ITS == nil || ctx.ITS.Status.ObservedGeneration != ctx.ITS.Generation ||
		!slices.ContainsFunc(ctx.ITS.Spec.Configs, func(cfg workloads.ConfigTemplate) bool {
			return cfg.Name == ctx.ConfigTemplate.Name && ptr.Equal(cfg.ConfigHash, configHash) &&
				ptr.Deref(cfg.Restart, false) == restart && IsSyncExec(cfg.Reconfigure) &&
				reflect.DeepEqual(cfg.ReconfigureArgs, target.ReconfigureArgs) &&
				cfg.Parameters[configFilesUpdated] == target.Variables[configFilesUpdated]
		})) {
		return makeStatus(StatusRetry, withReason("waiting for reconfigure target propagation"), withExpected(replicas), withSucceed(0))
	}
	var failed, unknown []string
	updated := int32(0)
	if ctx.ITS != nil {
		for _, inst := range ctx.ITS.ActivePresentInstanceStatuses() {
			idx := slices.IndexFunc(inst.Configs, func(cfg workloads.InstanceConfigStatus) bool {
				return cfg.Name == ctx.ConfigTemplate.Name
			})
			if idx < 0 {
				continue
			}
			cfg := inst.Configs[idx]
			if failure := cfg.Reconfigure; syncExec && failure != nil && failure.ConfigHash == ptr.Deref(configHash, "") {
				// Workloads supplies the user-facing diagnostic. Never reconstruct it
				// from the arguments or infer the result from the text.
				detail := inst.PodName
				if msg := strings.TrimSpace(failure.Message); msg != "" {
					detail += ": " + msg
				}
				switch failure.Result {
				case workloads.ReconfigureFailed:
					failed = append(failed, detail)
				case workloads.ReconfigureUnknown:
					unknown = append(unknown, detail)
				}
			} else if ptr.Equal(cfg.ConfigHash, configHash) && (!syncExec || inst.UpToDate) {
				// A restored hash can predate the current reload when instance observations lag.
				updated++
			}
		}
	}
	if len(unknown) > 0 {
		reason := "reload outcome unknown on " + reloadDiagnostics(unknown)
		if len(failed) > 0 {
			reason += ", failed on " + reloadDiagnostics(failed)
		}
		return makeStatus(parametersv1alpha1.ExecResultOutcomeUnknown, withReason(reason), withExpected(replicas), withSucceed(updated))
	}
	if len(failed) > 0 {
		return makeStatus(parametersv1alpha1.ExecResultActionFailed, withReason("reload failed on "+reloadDiagnostics(failed)), withExpected(replicas), withSucceed(updated))
	}
	if updated == replicas {
		return makeStatus(StatusNone, withReason("reconfigure completed"), withExpected(replicas), withSucceed(updated))
	}
	return makeStatus(StatusRetry, withReason("reconfiguring"), withExpected(replicas), withSucceed(updated))
}

// Each outcome gets its own budget so a long diagnostic cannot hide the
// other outcome. Both groups and their labels fit in 4 KiB per revision.
func reloadDiagnostics(details []string) string {
	const limit = 2000
	sort.Strings(details)
	message := strings.Join(details, "; ")
	if len(message) <= limit {
		return message
	}
	// Share space across Pods before clipping the whole group. Keep enough
	// space for a Pod name even when the group is too large to show in full.
	truncate := func(s string, n int) string {
		if len(s) <= n {
			return s
		}
		return strings.ToValidUTF8(s[:n-3], "") + "..."
	}
	perPod := max(256, limit/len(details)-len("; "))
	for i, detail := range details {
		details[i] = truncate(detail, perPod)
	}
	return truncate(strings.Join(details, "; "), limit)
}
