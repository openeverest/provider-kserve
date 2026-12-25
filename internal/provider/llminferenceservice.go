package provider

import (
	"cmp"
	"fmt"
	"slices"
	"strconv"
	"strings"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	"sigs.k8s.io/yaml"

	kservev1alpha2 "github.com/kserve/kserve/pkg/apis/serving/v1alpha2"

	commonv1alpha1 "github.com/openeverest/openeverest/v2/api/common/v1alpha1"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

const (
	// computeProfileCPU is the VllmCustomSpec.ComputeProfile value that composes
	// the CPU-only LLMInferenceServiceConfig instead of the default GPU presets.
	computeProfileCPU = "cpu"

	// cpuProfileConfigName is the name of the bundled CPU LLMInferenceServiceConfig
	// rendered by the chart (templates/_kserve-objects.tpl). It must match the
	// chart's metadata.name.
	cpuProfileConfigName = "kserve-config-llm-cpu"

	// instanceConfigSuffix names the per-Instance LLMInferenceServiceConfig the
	// provider materializes from the inline Advanced config
	// (llmEngine.parameters.config).
	instanceConfigSuffix = "-config"

	// cpuKVCacheEnvVar is the vLLM knob for the CPU KV cache size (in GiB). Left
	// unset, vLLM auto-sizes the KV cache from the memory that is actually free at
	// startup, which adapts to the node far better than any value derived from the
	// container limit (the CPU runtime footprint dwarfs small models). The
	// provider only sets it when the user explicitly overrides it
	// (kvCacheSpaceGi), leaving the adaptive default otherwise.
	cpuKVCacheEnvVar = "VLLM_CPU_KVCACHE_SPACE"

	// vllmServingPort is the port the vLLM OpenAI-compatible API listens on and
	// the port KServe's workload Service targets.
	vllmServingPort = 8000

	nvidiaGPUResource = corev1.ResourceName("nvidia.com/gpu")

	// storageInitializerContainerName is KServe's model download init container;
	// KServe merges a same-named init container in the pod template into it.
	storageInitializerContainerName = "storage-initializer"

	// gpuLibraryPathEnvVar / gpuLibraryPathValue add the NVIDIA driver lib dir to
	// the compile-time linker search path for the GPU profile. See
	// gpuLibraryPathEnv for the full rationale.
	gpuLibraryPathEnvVar = "LIBRARY_PATH"
	gpuLibraryPathValue  = "/usr/lib/x86_64-linux-gnu:/usr/local/cuda/lib64"
)

// workloadPodSelector returns the label selector KServe stamps on an
// LLMInferenceService's model pods, so a provider-owned Service can front them.
// Keep in sync with KServe's GetWorkloadLabelSelector.
func workloadPodSelector(instance string) map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":    instance,
		"app.kubernetes.io/part-of": "llminferenceservice",
		"kserve.io/component":       "workload",
	}
}

// validateLLM checks the Instance spec for the llm topology.
func validateLLM(in *corev1alpha1.Instance) field.ErrorList {
	comp := in.Spec.Components[common.ComponentLlmEngine]
	paramsPath := llmEnginePath.Child("parameters")

	var errs field.ErrorList
	var params components.VllmCustomSpec
	decodeParameters(comp.Parameters, &params)
	if params.ModelURI == "" {
		errs = append(errs, field.Required(paramsPath.Child("modelURI"), ""))
	} else if _, err := apis.ParseURL(params.ModelURI); err != nil {
		errs = append(errs, field.Invalid(paramsPath.Child("modelURI"), params.ModelURI, err.Error()))
	} else {
		errs = append(errs, validateLLMModelSource(params, paramsPath)...)
	}
	if comp.Replicas != nil && *comp.Replicas < 0 {
		errs = append(errs, field.Invalid(llmEnginePath.Child("replicas"), *comp.Replicas, "must not be negative"))
	}
	if params.DataParallelSize != nil && *params.DataParallelSize > 1 &&
		params.PipelineParallelSize != nil && *params.PipelineParallelSize > 1 {
		errs = append(errs, field.Invalid(paramsPath.Child("dataParallelSize"), *params.DataParallelSize, "cannot be combined with pipelineParallelSize above 1; set only one"))
	}
	if strings.TrimSpace(params.Config) != "" {
		if _, err := parseLLMConfigSpec(params.Config); err != nil {
			errs = append(errs, field.Invalid(paramsPath.Child("config"), field.OmitValueType{}, err.Error()))
		}
	}
	errs = append(errs, validateEngine(params.Engine, paramsPath.Child("engine"))...)
	if comp.Service != nil {
		switch comp.Service.ServiceType {
		case "", corev1.ServiceTypeClusterIP, corev1.ServiceTypeLoadBalancer, corev1.ServiceTypeNodePort:
		default:
			errs = append(errs, field.NotSupported(llmEnginePath.Child("service", "serviceType"), comp.Service.ServiceType, []corev1.ServiceType{
				corev1.ServiceTypeClusterIP, corev1.ServiceTypeLoadBalancer, corev1.ServiceTypeNodePort,
			}))
		}
	}

	var topo llm.LlmTopologyParameters
	decodeParameters(in.GetTopologyParameters(), &topo)
	errs = append(errs, validateDisruptionBudget(params.DisruptionBudget,
		desiredLLMPodsForSpec(comp, params, topo), paramsPath.Child("disruptionBudget"))...)
	errs = append(errs, validateNetworkPolicy(topo.NetworkPolicy, topo.UsesAIGateway(),
		topologyParametersPath.Child("networkPolicy"))...)
	accessPath := topologyParametersPath.Child("externalAccess")
	switch topo.ExternalAccess {
	case "", llm.ExternalAccessClusterIP, llm.ExternalAccessLoadBalancer, llm.ExternalAccessNodePort, llm.ExternalAccessEnvoyAIGateway:
	default:
		errs = append(errs, field.NotSupported(accessPath, topo.ExternalAccess, []string{
			llm.ExternalAccessClusterIP, llm.ExternalAccessLoadBalancer, llm.ExternalAccessNodePort, llm.ExternalAccessEnvoyAIGateway,
		}))
	}
	if topo.UsesAIGateway() {
		errs = append(errs, validateAIGatewayChart(accessPath, topo.ExternalAccess)...)
	}
	errs = append(errs, validateGatewayLimits(topo.UsesAIGateway(), topo.TokenLimitPerHour, topo.RequestTimeoutSeconds)...)
	decode := decodeScaling(params)
	errs = append(errs, validateWorkloadScaling(
		decode,
		paramsPath.Child("minReplicas"),
		paramsPath.Child("maxReplicas"),
		paramsPath.Child("scalingActuator"),
	)...)
	// replicas is ignored while autoscaling is on (buildLLMInferenceService
	// uses spec.scaling instead). The UI always sends a replica count, so
	// rejecting the pair would make autoscaling impossible to turn on there.
	prefill := prefillScaling(topo)
	if prefill.enabled() && !topo.EnablePrefill {
		errs = append(errs, field.Invalid(topologyParametersPath.Child("enablePrefill"), false, "must be true for prefill autoscaling"))
	}
	errs = append(errs, validateWorkloadScaling(
		prefill,
		topologyParametersPath.Child("prefillMinReplicas"),
		topologyParametersPath.Child("prefillMaxReplicas"),
		topologyParametersPath.Child("prefillScalingActuator"),
	)...)
	if decode.enabled() && prefill.enabled() && resolvedActuator(decode.actuator) != resolvedActuator(prefill.actuator) {
		errs = append(errs, field.Invalid(topologyParametersPath.Child("prefillScalingActuator"), prefill.actuator,
			"must match the decode scalingActuator (KServe WVA)"))
	}
	errs = append(errs, validateWorkerGroup(
		params.WorkerCount,
		params.PipelineParallelSize,
		params.WorkerResources != nil,
		paramsPath.Child("workerCount"),
		paramsPath.Child("pipelineParallelSize"),
		paramsPath.Child("workerResources"),
	)...)
	cpuProfile := strings.EqualFold(params.ComputeProfile, computeProfileCPU)
	gpuPath := llmEnginePath.Child("resources")
	if params.GpuCount != nil {
		gpuPath = paramsPath.Child("gpuCount")
		switch {
		case cpuProfile:
			errs = append(errs, field.Invalid(gpuPath, *params.GpuCount, "is only valid for the GPU compute profile"))
		case *params.GpuCount < 1:
			errs = append(errs, field.Invalid(gpuPath, *params.GpuCount, "must be at least 1"))
		}
	}
	effRes := withGPUCount(comp.Resources, params.GpuCount, cpuProfile)
	normalizedHeadRes := effRes
	if cpuProfile {
		normalizedHeadRes = nil
		if effRes != nil {
			res := mirrorLimitsToRequests(*effRes)
			normalizedHeadRes = &res
		}
	}
	errs = append(errs, validateTensorGPU(effRes, params.TensorParallelSize, cpuProfile, gpuPath)...)
	if params.WorkerCount != nil {
		errs = append(errs, validateTensorGPU(overlayResources(effRes, params.WorkerResources), params.TensorParallelSize, cpuProfile, paramsPath.Child("workerResources"))...)
		errs = append(errs, validateWorkerResourceParity(
			normalizedHeadRes, overlayResources(normalizedHeadRes, params.WorkerResources),
			paramsPath.Child("workerResources"))...)
	}
	if (topo.PrefillWorkerCount != nil || topo.PrefillWorkerResources != nil) && !topo.EnablePrefill {
		errs = append(errs, field.Invalid(topologyParametersPath.Child("enablePrefill"), false, "must be true for prefill workers"))
	}
	errs = append(errs, validateWorkerGroup(
		topo.PrefillWorkerCount,
		topo.PrefillPipelineParallelSize,
		topo.PrefillWorkerResources != nil,
		topologyParametersPath.Child("prefillWorkerCount"),
		topologyParametersPath.Child("prefillPipelineParallelSize"),
		topologyParametersPath.Child("prefillWorkerResources"),
	)...)
	if topo.PrefillWorkerCount != nil {
		errs = append(errs, validateTensorGPU(overlayResources(effRes, topo.PrefillWorkerResources), params.TensorParallelSize, cpuProfile, topologyParametersPath.Child("prefillWorkerResources"))...)
		errs = append(errs, validateWorkerResourceParity(
			normalizedHeadRes, overlayResources(normalizedHeadRes, topo.PrefillWorkerResources),
			topologyParametersPath.Child("prefillWorkerResources"))...)
	}
	return append(errs, validateLoRAParams(in.Name, params, paramsPath)...)
}

// workloadScaling is the min/max/actuator triple shared by decode and prefill.
type workloadScaling struct {
	min      *int32
	max      *int32
	actuator string
}

func (s workloadScaling) enabled() bool {
	return s.min != nil || s.max != nil || s.actuator != ""
}

func decodeScaling(params components.VllmCustomSpec) workloadScaling {
	return workloadScaling{min: params.MinReplicas, max: params.MaxReplicas, actuator: params.ScalingActuator}
}

func prefillScaling(topo llm.LlmTopologyParameters) workloadScaling {
	return workloadScaling{min: topo.PrefillMinReplicas, max: topo.PrefillMaxReplicas, actuator: topo.PrefillScalingActuator}
}

func resolvedActuator(actuator string) string {
	if strings.EqualFold(strings.TrimSpace(actuator), components.ScalingActuatorHPA) {
		return components.ScalingActuatorHPA
	}
	return components.ScalingActuatorKEDA
}

func validateWorkloadScaling(s workloadScaling, minPath, maxPath, actuatorPath *field.Path) field.ErrorList {
	if !s.enabled() {
		return nil
	}
	var errs field.ErrorList
	switch {
	case s.max == nil:
		errs = append(errs, field.Required(maxPath, "autoscaling needs a ceiling"))
	case *s.max < 1:
		errs = append(errs, field.Invalid(maxPath, *s.max, "must be at least 1"))
	}
	if s.min != nil {
		switch {
		case *s.min < 1:
			errs = append(errs, field.Invalid(minPath, *s.min, "must be at least 1: KServe WVA does not scale to zero"))
		case s.max != nil && *s.min > *s.max:
			errs = append(errs, field.Invalid(minPath, *s.min, "must not exceed "+maxPath.String()))
		}
	}
	switch strings.ToLower(strings.TrimSpace(s.actuator)) {
	case "", components.ScalingActuatorHPA, components.ScalingActuatorKEDA:
	default:
		errs = append(errs, field.NotSupported(actuatorPath, s.actuator, []string{components.ScalingActuatorHPA, components.ScalingActuatorKEDA}))
	}
	return errs
}

func validateWorkerGroup(count, pipeline *int32, resourcesSet bool, countPath, pipelinePath, resourcesPath *field.Path) field.ErrorList {
	if count == nil {
		if resourcesSet {
			return field.ErrorList{field.Forbidden(resourcesPath, "requires "+countPath.String())}
		}
		return nil
	}
	switch {
	case *count < 1:
		return field.ErrorList{field.Invalid(countPath, *count, "must be at least 1")}
	case pipeline == nil:
		return field.ErrorList{field.Required(pipelinePath, "must equal "+countPath.String()+" + 1")}
	case *pipeline != *count+1:
		return field.ErrorList{field.Invalid(pipelinePath, *pipeline, fmt.Sprintf("must equal %s + 1 (%d)", countPath, *count+1))}
	}
	return nil
}

// withGPUCount returns res with the nvidia.com/gpu limit derived from gpuCount
// for the GPU profile. gpuCount is the number of GPUs each vLLM pod (head and
// every worker) requests; the bundled presets set no GPU limit, so without this
// the pod is scheduled with no GPU and vLLM cannot find a device. An explicit
// gpuCount wins; otherwise an existing GPU limit is preserved and the GPU
// profile defaults to 1. The CPU profile is left untouched.
func withGPUCount(res *corev1.ResourceRequirements, gpuCount *int32, cpuProfile bool) *corev1.ResourceRequirements {
	if cpuProfile {
		return res
	}
	out := &corev1.ResourceRequirements{}
	if res != nil {
		out = res.DeepCopy()
	}
	if out.Limits == nil {
		out.Limits = corev1.ResourceList{}
	}
	switch {
	case gpuCount != nil:
		count := int64(*gpuCount)
		if count < 1 {
			count = 1
		}
		out.Limits[nvidiaGPUResource] = *resource.NewQuantity(count, resource.DecimalSI)
	default:
		if _, ok := out.Limits[nvidiaGPUResource]; !ok {
			out.Limits[nvidiaGPUResource] = *resource.NewQuantity(1, resource.DecimalSI)
		}
	}
	return out
}

func validateTensorGPU(res *corev1.ResourceRequirements, tp *int32, cpuProfile bool, path *field.Path) field.ErrorList {
	if cpuProfile || tp == nil || *tp < 1 || res == nil {
		return nil
	}
	q, ok := res.Limits[nvidiaGPUResource]
	if !ok {
		return nil
	}
	if q.Value() < int64(*tp) {
		return field.ErrorList{field.Invalid(path, field.OmitValueType{},
			fmt.Sprintf("limits.nvidia.com/gpu (%d) must be >= tensorParallelSize (%d)", q.Value(), *tp))}
	}
	return nil
}

// overlayResources copies head, then applies overlay keys (UI may set only CPU/memory).
func overlayResources(head, overlay *corev1.ResourceRequirements) *corev1.ResourceRequirements {
	if overlay == nil {
		return head
	}
	if head == nil {
		return overlay
	}
	out := head.DeepCopy()
	if len(overlay.Limits) > 0 {
		if out.Limits == nil {
			out.Limits = corev1.ResourceList{}
		}
		for k, v := range overlay.Limits {
			out.Limits[k] = v
		}
	}
	if len(overlay.Requests) > 0 {
		if out.Requests == nil {
			out.Requests = corev1.ResourceList{}
		}
		for k, v := range overlay.Requests {
			out.Requests[k] = v
		}
	}
	return out
}

func buildWorkerPodSpec(res *corev1.ResourceRequirements, gpu bool) *corev1.PodSpec {
	c := corev1.Container{Name: "main"}
	if res != nil {
		c.Resources = *res
	}
	if gpu {
		c.Env = append(c.Env, gpuLibraryPathEnv())
	}
	return &corev1.PodSpec{Containers: []corev1.Container{c}}
}

// gpuLibraryPathEnv returns the LIBRARY_PATH env var that makes libcuda.so.1
// discoverable to the compile-time linker (gcc/ld) that vLLM's Triton and
// Inductor JIT steps invoke on GPU nodes. The NVIDIA GPU Operator injects the
// driver into the Debian multiarch dir, which the CUDA runtime image's ld does
// not search by default, so without it GPU models crash at engine warm-up with
// "cannot find -l:libcuda.so.1". gcc honors LIBRARY_PATH for -l link-time
// lookups (the compile-time analog of LD_LIBRARY_PATH).
func gpuLibraryPathEnv() corev1.EnvVar {
	return corev1.EnvVar{Name: gpuLibraryPathEnvVar, Value: gpuLibraryPathValue}
}

func buildScalingSpec(s workloadScaling) *kservev1alpha2.ScalingSpec {
	if !s.enabled() || s.max == nil {
		return nil
	}
	spec := &kservev1alpha2.ScalingSpec{
		MinReplicas: s.min,
		MaxReplicas: *s.max,
		WVA:         &kservev1alpha2.WVASpec{},
	}
	if resolvedActuator(s.actuator) == components.ScalingActuatorHPA {
		spec.WVA.HPA = &kservev1alpha2.HPAScalingSpec{}
	} else {
		spec.WVA.KEDA = &kservev1alpha2.KEDAScalingSpec{}
	}
	return spec
}

// validateLoRAParams checks llmEngine LoRA settings before sync.
func validateLoRAParams(instanceName string, params components.VllmCustomSpec, path *field.Path) field.ErrorList {
	if errs := validateLoRASlots(params, path); len(errs) > 0 {
		return errs
	}

	adapters, err := resolvedLoRAAdapters(params)
	if err != nil {
		return field.ErrorList{field.InternalError(path, err)}
	}
	if len(adapters) == 0 {
		return nil
	}

	var errs field.ErrorList
	adaptersPath := path.Child("lora", "adapters")
	baseName := servedModelName(instanceName, params.ModelName)
	seen := make(map[string]struct{}, len(adapters))
	for i, adapter := range adapters {
		namePath := adaptersPath.Index(i).Child("name")
		name := strings.TrimSpace(adapter.Name)
		switch name {
		case "":
			errs = append(errs, field.Required(namePath, ""))
		case ".", "..":
			errs = append(errs, field.Invalid(namePath, adapter.Name, "is not a valid adapter name"))
		case baseName:
			errs = append(errs, field.Invalid(namePath, adapter.Name, fmt.Sprintf("must differ from the base served model name %q", baseName)))
		default:
			if _, ok := seen[name]; ok {
				errs = append(errs, field.Duplicate(namePath, adapter.Name))
			}
			seen[name] = struct{}{}
		}

		uriPath := adaptersPath.Index(i).Child("uri")
		if strings.TrimSpace(adapter.URI) == "" {
			errs = append(errs, field.Required(uriPath, ""))
		} else if _, err := apis.ParseURL(adapter.URI); err != nil {
			errs = append(errs, field.Invalid(uriPath, adapter.URI, err.Error()))
		}
	}

	if params.LoRA != nil {
		for _, limit := range []struct {
			name  string
			value *int32
		}{
			{"maxRank", params.LoRA.MaxRank},
			{"maxAdapters", params.LoRA.MaxAdapters},
			{"maxCpuAdapters", params.LoRA.MaxCpuAdapters},
		} {
			if limit.value != nil && *limit.value < 1 {
				errs = append(errs, field.Invalid(path.Child("lora", limit.name), *limit.value, "must be at least 1"))
			}
		}
	}

	if params.DisableStorageInitializer != nil && *params.DisableStorageInitializer {
		for i, adapter := range adapters {
			scheme, _, ok := strings.Cut(adapter.URI, "://")
			if ok && (scheme == "hf" || scheme == "s3") {
				errs = append(errs, field.Invalid(adaptersPath.Index(i).Child("uri"), adapter.URI,
					"needs the storage initializer; set disableStorageInitializer to false"))
			}
		}
	}
	return errs
}

func validateLoRASlots(params components.VllmCustomSpec, path *field.Path) field.ErrorList {
	switch strings.TrimSpace(params.LoraDeployment) {
	case "", components.LoraDeploymentDisabled:
		return nil
	case components.LoraDeploymentEnabled:
	default:
		return field.ErrorList{field.NotSupported(path.Child("loraDeployment"), params.LoraDeployment,
			[]string{components.LoraDeploymentDisabled, components.LoraDeploymentEnabled})}
	}
	if len(loraSlotNames(params)) == 0 {
		return field.ErrorList{field.Required(path.Child("loraSlot1"), "loraDeployment enabled needs at least one adapter slot")}
	}
	var errs field.ErrorList
	seen := make(map[string]string, 3)
	for _, slot := range []struct {
		param string
		name  string
	}{
		{"loraSlot1", params.LoraSlot1},
		{"loraSlot2", params.LoraSlot2},
		{"loraSlot3", params.LoraSlot3},
	} {
		name := strings.TrimSpace(slot.name)
		if name == "" {
			continue
		}
		if prev, ok := seen[name]; ok {
			errs = append(errs, field.Invalid(path.Child(slot.param), slot.name, "selects the same adapter as "+prev))
			continue
		}
		seen[name] = slot.param
		if _, ok := common.LookupLoRAAdapter(name); !ok {
			errs = append(errs, field.Invalid(path.Child(slot.param), slot.name, "is not in the chart's loraAdapters catalog"))
		}
	}
	return errs
}

func loraSlotNames(params components.VllmCustomSpec) []string {
	var slots []string
	for _, slot := range []string{params.LoraSlot1, params.LoraSlot2, params.LoraSlot3} {
		if name := strings.TrimSpace(slot); name != "" {
			slots = append(slots, name)
		}
	}
	return slots
}

// resolvedLoRAAdapters returns adapters from UI catalog slots or explicit lora.adapters YAML.
func resolvedLoRAAdapters(params components.VllmCustomSpec) ([]components.LoRAAdapterSpec, error) {
	if params.LoraDeployment == components.LoraDeploymentEnabled {
		var adapters []components.LoRAAdapterSpec
		for _, name := range loraSlotNames(params) {
			entry, ok := common.LookupLoRAAdapter(name)
			if !ok {
				return nil, fmt.Errorf("unknown lora adapter %q (not in chart loraAdapters catalog)", name)
			}
			adapters = append(adapters, components.LoRAAdapterSpec{Name: entry.Name, URI: entry.URI})
		}
		return adapters, nil
	}
	if params.LoRA != nil {
		return params.LoRA.Adapters, nil
	}
	return nil, nil
}

// buildModelLoRA maps provider LoRA parameters onto LLMInferenceService.spec.model.lora.
func buildModelLoRA(params components.VllmCustomSpec) (*kservev1alpha2.LoRASpec, error) {
	adapters, err := resolvedLoRAAdapters(params)
	if err != nil {
		return nil, err
	}
	if len(adapters) == 0 {
		return nil, nil
	}

	out := &kservev1alpha2.LoRASpec{
		Adapters: make([]kservev1alpha2.LLMModelSpec, 0, len(adapters)),
	}
	if params.LoRA != nil {
		out.MaxRank = params.LoRA.MaxRank
		out.MaxAdapters = params.LoRA.MaxAdapters
		out.MaxCpuAdapters = params.LoRA.MaxCpuAdapters
	}

	for _, adapter := range adapters {
		uri, err := apis.ParseURL(adapter.URI)
		if err != nil {
			return nil, fmt.Errorf("invalid lora adapter URI %q: %w", adapter.URI, err)
		}
		out.Adapters = append(out.Adapters, kservev1alpha2.LLMModelSpec{
			Name: ptr.To(strings.TrimSpace(adapter.Name)),
			URI:  *uri,
		})
	}
	return out, nil
}

// parseLLMConfigSpec decodes the inline Advanced config (YAML spec body) into an
// LLMInferenceServiceSpec. Parsing is lenient (unknown fields are ignored) so a
// config authored against a newer KServe than the one vendored here still loads.
func parseLLMConfigSpec(raw string) (kservev1alpha2.LLMInferenceServiceSpec, error) {
	var spec kservev1alpha2.LLMInferenceServiceSpec
	if err := yaml.Unmarshal([]byte(raw), &spec); err != nil {
		return spec, fmt.Errorf("parsing YAML: %w", err)
	}
	return spec, nil
}

// instanceConfigName is the name of the Instance-owned LLMInferenceServiceConfig
// materialized from the inline Advanced config.
func instanceConfigName(instance string) string {
	return instance + instanceConfigSuffix
}

// servedModelName returns the model name advertised in the OpenAI API.
func servedModelName(instanceName, configuredName string) string {
	if configuredName != "" {
		return configuredName
	}
	return instanceName
}

// gatewayRoutingEnabled returns true when either Gateway API routing or the
// Envoy AI Gateway is enabled (the AI Gateway implies gateway routing).
func gatewayRoutingEnabled(topo llm.LlmTopologyParameters) bool {
	return topo.EnableGatewayRouting || topo.UsesAIGateway()
}

// routingConfigRefs returns the LLMInferenceServiceConfig baseRefs needed for
// Gateway API routing (scheduler + optional route config).
func routingConfigRefs(topo llm.LlmTopologyParameters) []string {
	if !gatewayRoutingEnabled(topo) {
		return nil
	}

	refs := []string{
		"kserve-config-llm-scheduler",
	}
	if topo.EnableGatewayRouting {
		refs = append(refs, "kserve-config-llm-router-route")
	}
	return refs
}

// buildLLMInferenceService translates an Instance into an LLMInferenceService.
func buildLLMInferenceService(c *controller.Context) (*kservev1alpha2.LLMInferenceService, error) {
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]

	var params components.VllmCustomSpec
	c.TryDecodeComponentParameters(comp, &params)

	if params.ModelURI == "" {
		return nil, fmt.Errorf("%s.parameters.modelURI is required", common.ComponentLlmEngine)
	}
	uri, err := apis.ParseURL(params.ModelURI)
	if err != nil {
		return nil, fmt.Errorf("invalid modelURI %q: %w", params.ModelURI, err)
	}

	spec := kservev1alpha2.LLMInferenceServiceSpec{
		Model: kservev1alpha2.LLMModelSpec{URI: *uri},
	}
	spec.Model.Name = ptr.To(servedModelName(c.Name(), params.ModelName))
	spec.Labels = c.PodLabels(common.ComponentLlmEngine)

	lora, err := buildModelLoRA(params)
	if err != nil {
		return nil, err
	}
	spec.Model.LoRA = lora

	// Static replicas, or WVA autoscaling (mutually exclusive on the CR).
	if decode := decodeScaling(params); decode.enabled() {
		spec.Scaling = buildScalingSpec(decode)
	} else if comp.Replicas != nil {
		spec.Replicas = comp.Replicas
	}

	// Runtime parallelism. KServe rejects pipeline and data parallelism set
	// together, and requires dataLocal whenever data is set. Treat data
	// parallelism as requested only when dataParallelSize > 1 (1 is a no-op) so
	// the default UI value never displaces pipeline parallelism. For a
	// single-node data-parallel layout dataLocal mirrors data.
	expertParallel := strings.EqualFold(params.ExpertParallel, components.ExpertParallelEnabled)
	dataParallel := params.DataParallelSize != nil && *params.DataParallelSize > 1
	if params.TensorParallelSize != nil || params.PipelineParallelSize != nil ||
		dataParallel || expertParallel {
		p := &kservev1alpha2.ParallelismSpec{
			Tensor: params.TensorParallelSize,
			Expert: expertParallel,
		}
		if dataParallel {
			p.Data = params.DataParallelSize
			p.DataLocal = params.DataParallelSize
		} else {
			p.Pipeline = params.PipelineParallelSize
		}
		spec.Parallelism = p
	}

	isCPUProfile := strings.EqualFold(params.ComputeProfile, computeProfileCPU)
	effRes := withGPUCount(comp.Resources, params.GpuCount, isCPUProfile)
	if !isCPUProfile {
		spec.RolloutStrategy = gpuRolloutStrategy()
	}

	if params.WorkerCount != nil {
		workerRes := overlayResources(effRes, params.WorkerResources)
		if isCPUProfile {
			workerRes = normalizeCPUResources(workerRes)
		}
		spec.Worker = buildWorkerPodSpec(workerRes, !isCPUProfile)
		applyLLMScheduling(spec.Worker, comp.SchedulingPolicy, spec.Labels, workerRes)
	}

	// Optional pod resource requirements from the component spec. KServe
	// strategic-merges the Instance spec last, so a "main" container override
	// here wins over the preset and any baseRefs.
	mainContainer := corev1.Container{Name: "main"}
	haveMainOverride := false
	if effRes != nil {
		res := *effRes
		// For the CPU profile, mirror limits into requests (Guaranteed QoS).
		if isCPUProfile {
			res = mirrorLimitsToRequests(res)
		}
		mainContainer.Resources = res
		haveMainOverride = true
	}

	// vLLM CPU auto-sizes its KV cache from host-free memory when
	// VLLM_CPU_KVCACHE_SPACE is unset.
	if isCPUProfile && params.KVCacheSpaceGi != nil {
		kv := int(*params.KVCacheSpaceGi)
		if kv < 1 {
			kv = 1
		}
		mainContainer.Env = append(mainContainer.Env, corev1.EnvVar{Name: cpuKVCacheEnvVar, Value: strconv.Itoa(kv)})
		haveMainOverride = true
	}

	// GPU profile: put the NVIDIA driver lib dir on the compile-time linker path
	// so vLLM's Triton/Inductor JIT steps can link libcuda.so.1 (see
	// gpuLibraryPathEnv). Without it every GPU model crashes at engine warm-up.
	if !isCPUProfile {
		mainContainer.Env = append(mainContainer.Env, gpuLibraryPathEnv())
		haveMainOverride = true
	}

	if haveMainOverride {
		spec.Template = &corev1.PodSpec{
			Containers: []corev1.Container{mainContainer},
		}
	}

	serviceAccountName := effectiveServiceAccount(params.Credentials, "")
	if usesGlobalHFSecret(params.Credentials, "", params.ModelURI) {
		serviceAccountName = modelPullerSAName(c.Name())
	}

	if comp.SchedulingPolicy != nil || requestsGPU(effRes) {
		if spec.Template == nil {
			spec.Template = &corev1.PodSpec{}
		}
		applyLLMScheduling(spec.Template, comp.SchedulingPolicy, spec.Labels, effRes)
	}

	// Config inheritance. The CPU compute profile composes the bundled CPU-only
	// LLMInferenceServiceConfig ahead of any user baseRefs.
	if isCPUProfile {
		spec.BaseRefs = append(spec.BaseRefs, corev1.LocalObjectReference{Name: cpuProfileConfigName})
	}
	var topo llm.LlmTopologyParameters
	c.TryDecodeTopologyParameters(&topo)
	for _, name := range routingConfigRefs(topo) {
		spec.BaseRefs = append(spec.BaseRefs, corev1.LocalObjectReference{Name: name})
	}
	// KServe only reports the InferencePool ready for Gateways reached through
	// an HTTPRoute it knows, so reference the one the AI Gateway generates.
	if topo.UsesAIGateway() {
		spec.Router = &kservev1alpha2.RouterSpec{
			Route: &kservev1alpha2.GatewayRoutesSpec{
				HTTP: &kservev1alpha2.HTTPRouteSpec{
					Refs: []corev1.LocalObjectReference{{Name: aiGatewayRouteName(c.Name())}},
				},
			},
		}
	}
	for _, ref := range params.BaseRefs {
		spec.BaseRefs = append(spec.BaseRefs, corev1.LocalObjectReference{Name: ref})
	}
	// The inline Advanced config (materialized by ensureLLMConfig) is attached last.
	if strings.TrimSpace(params.Config) != "" {
		spec.BaseRefs = append(spec.BaseRefs, corev1.LocalObjectReference{Name: instanceConfigName(c.Name())})
	}

	// Storage initializer toggle.
	if params.DisableStorageInitializer != nil {
		spec.StorageInitializer = &kservev1alpha2.StorageInitializerSpec{
			Enabled: ptr.To(!*params.DisableStorageInitializer),
		}
	}

	if topo.EnablePrefill {
		prefill := &kservev1alpha2.WorkloadSpec{}
		// Prefill pods serve the same model, so they count towards llmEngine.
		prefill.Labels = c.PodLabels(common.ComponentLlmEngine)
		if !isCPUProfile {
			prefill.RolloutStrategy = gpuRolloutStrategy()
		}
		if scale := prefillScaling(topo); scale.enabled() {
			prefill.Scaling = buildScalingSpec(scale)
		} else if topo.PrefillReplicas != nil {
			prefill.Replicas = topo.PrefillReplicas
		}
		if topo.PrefillPipelineParallelSize != nil {
			prefill.Parallelism = &kservev1alpha2.ParallelismSpec{
				Pipeline: topo.PrefillPipelineParallelSize,
			}
		}
		prefillMain := corev1.Container{Name: "main"}
		havePrefillMain := false
		if effRes != nil {
			res := *effRes
			if isCPUProfile {
				res = mirrorLimitsToRequests(res)
			}
			prefillMain.Resources = res
			havePrefillMain = true
		}
		if !isCPUProfile {
			prefillMain.Env = append(prefillMain.Env, gpuLibraryPathEnv())
			havePrefillMain = true
		}
		if havePrefillMain {
			prefill.Template = &corev1.PodSpec{
				Containers: []corev1.Container{prefillMain},
			}
		}
		if comp.SchedulingPolicy != nil || requestsGPU(effRes) {
			if prefill.Template == nil {
				prefill.Template = &corev1.PodSpec{}
			}
			applyLLMScheduling(prefill.Template, comp.SchedulingPolicy, prefill.Labels, effRes)
		}
		if topo.PrefillWorkerCount != nil {
			workerRes := overlayResources(effRes, topo.PrefillWorkerResources)
			if isCPUProfile {
				workerRes = normalizeCPUResources(workerRes)
			}
			prefill.Worker = buildWorkerPodSpec(workerRes, !isCPUProfile)
			applyLLMScheduling(prefill.Worker, comp.SchedulingPolicy, prefill.Labels, workerRes)
		}
		spec.Prefill = prefill
	}

	storageInitResources, err := common.StorageInitializerResources()
	if err != nil {
		return nil, err
	}
	applyStorageInitializerOverrides(&spec, params, storageInitResources, common.StorageInitializerHome())
	applyModelcarUser(&spec, params.ModelURI)
	applyImagePullSecret(&spec, effectiveRegistrySecret(params.Credentials, params.ImagePullSecret, params.ModelURI))
	applyServiceAccount(&spec, serviceAccountName)

	if flags := engineArgs(params.Engine); len(flags) > 0 {
		var inline *kservev1alpha2.LLMInferenceServiceSpec
		if strings.TrimSpace(params.Config) != "" {
			parsed, err := parseLLMConfigSpec(params.Config)
			if err != nil {
				return nil, fmt.Errorf("%s.parameters.config: %w", common.ComponentLlmEngine, err)
			}
			inline = &parsed
		}
		inherited, err := resolveInheritedArgs(c, spec.BaseRefs, inline)
		if err != nil {
			return nil, err
		}
		applyEngineArgs(&spec, inherited, flags)
	}

	// Distributed tracing. A present-but-empty TracingSpec enables KServe's
	// default OTLP instrumentation; an endpoint override is applied when set.
	if topo.EnableTracing {
		tracing := &kservev1alpha2.TracingSpec{}
		if ep := strings.TrimSpace(topo.TracingEndpoint); ep != "" {
			tracing.ExporterEndpoint = ptr.To(ep)
		}
		spec.Tracing = tracing
	}

	// No deploymentMode annotation here: the llmisvc controller has no
	// Knative path and never reads it (grep DeploymentMode under
	// pkg/controller/v1alpha1/llmisvc — no hits). Only InferenceService uses it.
	llmisvc := &kservev1alpha2.LLMInferenceService{
		ObjectMeta: c.ObjectMeta(c.Name()),
		Spec:       spec,
	}
	applyStorageCredentialAnnotation(llmisvc, params.Credentials, params.ModelURI)
	if err := applyModelCacheMetadata(c, llmisvc, params.ModelCacheRef); err != nil {
		return nil, err
	}
	return llmisvc, nil
}

// gpuRolloutStrategy replaces pods one at a time without surging: a surge pod
// would wait for a GPU still held by the pod it replaces.
func gpuRolloutStrategy() *kservev1alpha2.RolloutStrategy {
	return &kservev1alpha2.RolloutStrategy{
		MaxSurge:       ptr.To(intstr.FromInt32(0)),
		MaxUnavailable: ptr.To(intstr.FromInt32(1)),
	}
}

// applyLLMScheduling places one LLM pod template the way predictor pods are
// placed: the component's schedulingPolicy, plus a toleration for the taint
// named after each GPU resource the pod requests.
func applyLLMScheduling(pod *corev1.PodSpec, policy *commonv1alpha1.SchedulingPolicy, podLabels map[string]string, res *corev1.ResourceRequirements) {
	if policy != nil {
		pod.SchedulerName = policy.SchedulerName
		pod.NodeSelector = policy.NodeSelector
		pod.Affinity = policy.Affinity
		pod.Tolerations = policy.Tolerations
		pod.TopologySpreadConstraints = controller.TopologySpreadConstraints(policy, podLabels)
	}
	if requestsGPU(res) {
		pod.Tolerations = withGPUTolerations(pod.Tolerations, res)
	}
}

// applyStorageInitializerOverrides sets the storage-initializer resources and
// home directory in every pod KServe downloads the model into, and turns off
// Hugging Face Xet downloads: KServe enables their high-performance mode, which
// buffers over 16 GiB in memory for large models. Only hf:// and
// s3:// models get it: for other schemes KServe adds no storage-initializer of
// its own, so the override would remain as an image-less init container.
func applyStorageInitializerOverrides(spec *kservev1alpha2.LLMInferenceServiceSpec, params components.VllmCustomSpec, res *corev1.ResourceRequirements, home string) {
	if ptr.Deref(params.DisableStorageInitializer, false) {
		return
	}
	if !strings.HasPrefix(params.ModelURI, "hf://") && !strings.HasPrefix(params.ModelURI, "s3://") {
		return
	}
	if spec.Template == nil {
		spec.Template = &corev1.PodSpec{}
	}
	override := corev1.Container{
		Name: storageInitializerContainerName,
		Env:  []corev1.EnvVar{{Name: "HF_HUB_DISABLE_XET", Value: "1"}},
	}
	if res != nil {
		override.Resources = *res
	}
	if home != "" {
		override.Env = append(override.Env, corev1.EnvVar{Name: "HOME", Value: home})
	}
	pods := []*corev1.PodSpec{spec.Template, spec.Worker}
	if spec.Prefill != nil {
		if spec.Prefill.Template == nil {
			spec.Prefill.Template = &corev1.PodSpec{}
		}
		pods = append(pods, spec.Prefill.Template, spec.Prefill.Worker)
	}
	for _, pod := range pods {
		if pod != nil {
			pod.InitContainers = append(pod.InitContainers, *override.DeepCopy())
		}
	}
}

// applyModelcarUser names the user of every vLLM container that serves an
// oci:// model. KServe runs those as uid 1010, which the vLLM image has no
// passwd entry for, and PyTorch looks the user name up at import, so vLLM
// crashes with "getpwuid(): uid not found: 1010" unless USER is set.
func applyModelcarUser(spec *kservev1alpha2.LLMInferenceServiceSpec, modelURI string) {
	if !strings.HasPrefix(modelURI, ociScheme+"://") {
		return
	}
	if spec.Template == nil {
		spec.Template = &corev1.PodSpec{}
	}
	pods := []*corev1.PodSpec{spec.Template, spec.Worker}
	if spec.Prefill != nil {
		if spec.Prefill.Template == nil {
			spec.Prefill.Template = &corev1.PodSpec{}
		}
		pods = append(pods, spec.Prefill.Template, spec.Prefill.Worker)
	}
	user := corev1.EnvVar{Name: "USER", Value: "vllm"}
	for _, pod := range pods {
		if pod == nil {
			continue
		}
		i := slices.IndexFunc(pod.Containers, func(c corev1.Container) bool { return c.Name == "main" })
		if i < 0 {
			pod.Containers = append(pod.Containers, corev1.Container{Name: "main"})
			i = len(pod.Containers) - 1
		}
		pod.Containers[i].Env = append(pod.Containers[i].Env, user)
	}
}

// syncLLM creates or updates the LLMInferenceService.
func (p *Provider) syncLLM(c *controller.Context) error {
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
	var params components.VllmCustomSpec
	c.TryDecodeComponentParameters(comp, &params)
	// Provision the HuggingFace token ServiceAccount before the workload so
	// KServe finds it when it reconciles the storage-initializer.
	if usesGlobalHFSecret(params.Credentials, "", params.ModelURI) {
		if err := ensureModelPullerServiceAccount(c); err != nil {
			return err
		}
	}

	// Materialize the inline Advanced config before the workload.
	if err := ensureLLMConfig(c); err != nil {
		return err
	}

	llmisvc, err := buildLLMInferenceService(c)
	if err != nil {
		return err
	}
	if err := common.Apply(c.Context(), c.Client(), c.Instance(), llmisvc); err != nil {
		return err
	}
	if err := reconcileDisruptionBudget(c, common.ComponentLlmEngine, params.DisruptionBudget); err != nil {
		return err
	}

	var topo llm.LlmTopologyParameters
	c.TryDecodeTopologyParameters(&topo)
	if err := reconcileNetworkPolicy(c, common.ComponentLlmEngine, topo.NetworkPolicy,
		topo.UsesAIGateway(), vllmServingPort); err != nil {
		return err
	}

	if err := deleteLegacyPodMonitor(c); err != nil {
		return err
	}

	// Publish the model externally when requested (LoadBalancer/NodePort).
	// When the AI Gateway is enabled, it takes over external access and any
	// previously created external Service is cleaned up.
	if topo.UsesAIGateway() {
		// Remove any legacy external Service (AI Gateway replaces it).
		stale := &corev1.Service{ObjectMeta: c.ObjectMeta(externalServiceName(c.Name()))}
		if err := c.Delete(stale); err != nil {
			return err
		}
		comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
		var params components.VllmCustomSpec
		c.TryDecodeComponentParameters(comp, &params)
		return syncAIGateway(c, servedModelName(c.Name(), params.ModelName), topo.TokenLimitPerHour, topo.RequestTimeoutSeconds, inferencePoolBackendRef(c.Name()))
	}

	// AI Gateway not enabled — clean up any leftover AI Gateway resources.
	if common.AIGatewayEnabled() {
		if err := cleanupAIGateway(c); err != nil {
			return err
		}
	}

	// Reconcile the external Service for LoadBalancer/NodePort.
	return ensureExternalService(c)
}

// ensureExternalService reconciles the provider-owned external Service for the
// llm workload. It creates a LoadBalancer/NodePort Service selecting the KServe
// workload pods when the user picks that expose type, and deletes any stale one
// when the expose type is ClusterIP (the default) so switching back cleans up.
func ensureExternalService(c *controller.Context) error {
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]

	var topo llm.LlmTopologyParameters
	c.TryDecodeTopologyParameters(&topo)

	svcType := resolveServiceType(topo.ResolvedServiceType(), comp.Service)
	return reconcileExternalService(c, comp.Service, svcType, workloadPodSelector(c.Name()), vllmServingPort, vllmServingPort)
}

// ensureLLMConfig materializes the inline Advanced config
// (llmEngine.parameters.config) as an Instance-owned LLMInferenceServiceConfig.
func ensureLLMConfig(c *controller.Context) error {
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]

	var params components.VllmCustomSpec
	c.TryDecodeComponentParameters(comp, &params)
	if strings.TrimSpace(params.Config) == "" {
		return nil
	}

	spec, err := parseLLMConfigSpec(params.Config)
	if err != nil {
		return fmt.Errorf("%s.parameters.config: %w", common.ComponentLlmEngine, err)
	}

	cfg := &kservev1alpha2.LLMInferenceServiceConfig{
		ObjectMeta: c.ObjectMeta(instanceConfigName(c.Name())),
		Spec:       spec,
	}
	return common.Apply(c.Context(), c.Client(), c.Instance(), cfg)
}

// modelPullerSAName is the ServiceAccount the provider creates to carry the
// HuggingFace token Secret for an Instance's llm workload.
func modelPullerSAName(instance string) string {
	return instance + "-model-puller"
}

// mirrorLimitsToRequests returns a copy of res whose Requests mirror any Limit
// that lacks an explicit request, yielding a Guaranteed-QoS container.
func mirrorLimitsToRequests(res corev1.ResourceRequirements) corev1.ResourceRequirements {
	if len(res.Limits) == 0 {
		return res
	}
	reqs := corev1.ResourceList{}
	for name, qty := range res.Requests {
		reqs[name] = qty
	}
	for name, qty := range res.Limits {
		if _, ok := reqs[name]; !ok {
			reqs[name] = qty.DeepCopy()
		}
	}
	res.Requests = reqs
	return res
}

func normalizeCPUResources(res *corev1.ResourceRequirements) *corev1.ResourceRequirements {
	if res == nil {
		return nil
	}
	out := mirrorLimitsToRequests(*res)
	return &out
}

func validateWorkerResourceParity(
	head, worker *corev1.ResourceRequirements,
	path *field.Path,
) field.ErrorList {
	if worker == nil || workerResourceRequirementsEqual(head, worker) {
		return nil
	}
	return field.ErrorList{field.Invalid(path, field.OmitValueType{},
		"worker resources must match the head pod for a complete pipeline serving group")}
}

func workerResourceRequirementsEqual(a, b *corev1.ResourceRequirements) bool {
	if a == nil || b == nil {
		return a == b
	}
	return resourceListsEqual(a.Limits, b.Limits) && resourceListsEqual(a.Requests, b.Requests)
}

func resourceListsEqual(a, b corev1.ResourceList) bool {
	if len(a) != len(b) {
		return false
	}
	for name, quantity := range a {
		other, ok := b[name]
		if !ok || quantity.Cmp(other) != 0 {
			return false
		}
	}
	return true
}

// ensureModelPullerServiceAccount creates/updates a ServiceAccount referencing
// the configured HuggingFace token Secret.
func ensureModelPullerServiceAccount(c *controller.Context) error {
	sa := &corev1.ServiceAccount{
		ObjectMeta: c.ObjectMeta(modelPullerSAName(c.Name())),
		Secrets: []corev1.ObjectReference{
			{Name: common.HFTokenSecretName()},
		},
	}
	return common.Apply(c.Context(), c.Client(), c.Instance(), sa)
}

// statusLLM translates the LLMInferenceService status into a provider Status.
func (p *Provider) statusLLM(c *controller.Context) (controller.Status, error) {
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
	var params components.VllmCustomSpec
	c.TryDecodeComponentParameters(comp, &params)
	report := func(status controller.Status) controller.Status {
		return status.WithDesiredReplicas(common.ComponentLlmEngine, desiredLLMPods(c, params))
	}
	if status, pending, err := modelCacheStatus(c, params.ModelCacheRef); err != nil {
		return controller.Status{}, err
	} else if pending {
		return report(status), nil
	}

	llmisvc := &kservev1alpha2.LLMInferenceService{}
	if err := c.Get(llmisvc, c.Name()); err != nil {
		return report(controller.Progressing("Waiting for LLMInferenceService")), nil
	}

	if presets := llmisvc.Status.GetCondition(kservev1alpha2.PresetsCombined); presets != nil && presets.IsFalse() {
		s := controller.Progressing(presets.Message)
		if terminalPresetsReasons[presets.Reason] {
			return report(s.WithTerminalProblem(presets.Reason, presets.Message)), nil
		}
		return report(s.WithProblem(cmp.Or(presets.Reason, "PresetsNotCombined"), presets.Message)), nil
	}

	ready := llmisvc.Status.GetCondition(apis.ConditionReady)
	if ready != nil && ready.IsTrue() {
		if waiting := unservedServingGroups(llmisvc.Status.Workloads, c, params); waiting != "" {
			return report(controller.Progressing(waiting)), nil
		}

		var topo llm.LlmTopologyParameters
		c.TryDecodeTopologyParameters(&topo)

		notScaling, err := autoscalingProblem(c, params, topo)
		if err != nil {
			return controller.Status{}, err
		}
		serving := func(status controller.Status) controller.Status {
			if notScaling != "" {
				status = status.WithProblem("AutoscalingInactive", notScaling)
			}
			return report(status)
		}

		// When the AI Gateway is enabled, connection details come from the
		// Gateway's external address rather than the direct workload URL.
		if topo.UsesAIGateway() {
			comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
			var params components.VllmCustomSpec
			c.TryDecodeComponentParameters(comp, &params)
			details, waiting, err := aiGatewayConnectionDetails(c, servedModelName(c.Name(), params.ModelName), openAIBasePath)
			if err != nil {
				return controller.Status{}, err
			}
			if waiting != "" {
				return report(controller.Progressing(waiting)), nil
			}
			return serving(controller.ReadyWithConnectionDetails(details)), nil
		}

		// Otherwise surface connection details from the external Service or
		// direct KServe workload URL.
		details, err := p.llmConnectionDetails(c, llmisvc)
		if err != nil {
			return report(controller.Progressing(err.Error())), nil
		}
		if details != nil {
			return serving(controller.ReadyWithConnectionDetails(*details)), nil
		}
		return serving(controller.Ready()), nil
	}

	return report(controller.Progressing(conditionMessage(ready, "LLMInferenceService is being created"))), nil
}

// terminalPresetsReasons are the PresetsCombined failures that only a change
// to the Instance resolves: two LoRA adapters on one mount path, or a merged
// spec the API server rejects. A missing LLMInferenceServiceConfig
// (ConfigNotFound) clears once the presets are installed.
var terminalPresetsReasons = map[string]bool{
	"LoRAMountPathCollision": true,
	"InvalidRenderedConfig":  true,
}

// unservedWorkload names the first model workload without a ready pod. KServe
// derives Ready from the Deployment's Available condition, which tolerates
// maxUnavailable: with the GPU rollout (maxUnavailable 1) a single-replica
// model is "Available" before its pod has even started.
func unservedWorkload(ws *kservev1alpha2.WorkloadStatus) string {
	if ws == nil {
		return ""
	}

	for _, w := range []*kservev1alpha2.ObservedWorkloadStatus{ws.Primary, ws.Prefill} {
		if w != nil && ptr.Deref(w.ReadyReplicas, 0) == 0 {
			return fmt.Sprintf("Waiting for %s %s to have a ready pod", w.Kind, w.Name)
		}
	}
	return ""
}

func unservedServingGroups(ws *kservev1alpha2.WorkloadStatus, c *controller.Context, params components.VllmCustomSpec) string {
	if ws == nil {
		return ""
	}
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
	var topo llm.LlmTopologyParameters
	c.TryDecodeTopologyParameters(&topo)
	primaryDesired := ptrOrDefault(comp.Replicas, 1)
	if scaling := decodeScaling(params); scaling.enabled() {
		primaryDesired = ptrOrDefault(scaling.min, 1)
	}
	if waiting := unservedGroup("primary", ws.Primary, primaryDesired, ptrOrDefault(params.WorkerCount, 0)); waiting != "" {
		return waiting
	}
	if topo.EnablePrefill {
		prefillDesired := ptrOrDefault(topo.PrefillReplicas, 1)
		if scaling := prefillScaling(topo); scaling.enabled() {
			prefillDesired = ptrOrDefault(scaling.min, 1)
		}
		return unservedGroup("prefill", ws.Prefill, prefillDesired, ptrOrDefault(topo.PrefillWorkerCount, 0))
	}
	return ""
}

func unservedGroup(
	role string,
	workload *kservev1alpha2.ObservedWorkloadStatus,
	desiredGroups, workers int32,
) string {
	if workload == nil || ptr.Deref(workload.ReadyReplicas, 0) >= desiredGroups {
		return ""
	}
	group := role + " serving group"
	if workers > 0 {
		group = fmt.Sprintf("%s (head + %d worker pods)", group, workers)
	}
	return fmt.Sprintf("Waiting for %s to reach %d ready replica groups; %d ready",
		group, desiredGroups, ptr.Deref(workload.ReadyReplicas, 0))
}

// llmConnectionDetails resolves how to reach a Ready model based on its expose
// type. It returns nil (Ready without details) when an external address is
// requested but not yet available.
func (p *Provider) llmConnectionDetails(c *controller.Context, llmisvc *kservev1alpha2.LLMInferenceService) (*controller.ConnectionDetails, error) {
	// Gateway API routing publishes an external URL directly on the status.
	if llmisvc.Status.URL != nil {
		d := connectionDetails(llmisvc.Status.URL)
		return &d, nil
	}

	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
	var topo llm.LlmTopologyParameters
	c.TryDecodeTopologyParameters(&topo)

	svcType := resolveServiceType(topo.ResolvedServiceType(), comp.Service)

	switch svcType {
	case corev1.ServiceTypeLoadBalancer, corev1.ServiceTypeNodePort:
		return externalServiceConnectionDetails(c, svcType, vllmServingPort), nil
	default:
		// ClusterIP: reachable in-cluster via the KServe workload Service DNS.
		host := workloadServiceHost(c, llmisvc)
		d := kserveConnectionDetails(host, strconv.Itoa(vllmServingPort))
		return &d, nil
	}
}

// workloadServiceHost returns the in-cluster DNS name of the KServe workload
// Service.
func workloadServiceHost(c *controller.Context, llmisvc *kservev1alpha2.LLMInferenceService) string {
	name := c.Name() + "-kserve-workload-svc"
	if ws := llmisvc.Status.Workloads; ws != nil && ws.Service != nil && ws.Service.Name != "" {
		name = ws.Service.Name
	}
	return fmt.Sprintf("%s.%s.svc.cluster.local", name, c.Namespace())
}
