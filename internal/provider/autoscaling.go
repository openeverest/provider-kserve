package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

const (
	autoscalingConfigKey = "autoscaling-wva-controller-config"

	// Labels KServe puts on the scalers of an LLMInferenceService; KEDA copies
	// them to the HPA it creates.
	partOfLabel               = "app.kubernetes.io/part-of"
	appNameLabel              = "app.kubernetes.io/name"
	llmInferenceServicePartOf = "llminferenceservice"
)

var (
	apiServiceGVK = schema.GroupVersionKind{
		Group: "apiregistration.k8s.io", Version: "v1", Kind: "APIService",
	}
	customResourceDefinitionGVK = schema.GroupVersionKind{
		Group: "apiextensions.k8s.io", Version: "v1", Kind: "CustomResourceDefinition",
	}
)

type autoscalingConfig struct {
	Prometheus struct {
		URL             string `json:"url"`
		AuthModes       string `json:"authModes,omitempty"`
		TriggerAuthName string `json:"triggerAuthName,omitempty"`
		TriggerAuthKind string `json:"triggerAuthKind,omitempty"`
	} `json:"prometheus"`
}

func validateAutoscalingDependencies(
	c *controller.Context,
	params components.VllmCustomSpec,
	topo llm.LlmTopologyParameters,
) (field.ErrorList, error) {
	decode := decodeScaling(params)
	prefill := prefillScaling(topo)
	if !decode.enabled() && !prefill.enabled() {
		return nil, nil
	}
	namespace := common.KServeNamespace()
	if namespace == "" {
		return field.ErrorList{field.Invalid(llmEnginePath.Child("parameters"), params,
			"KSERVE_NAMESPACE is not configured, so WVA autoscaling dependencies cannot be validated")}, nil
	}
	configMap := &corev1.ConfigMap{}
	if err := c.Client().Get(c.Context(), client.ObjectKey{
		Namespace: namespace, Name: "inferenceservice-config",
	}, configMap); err != nil {
		if apierrors.IsNotFound(err) {
			return autoscalingFieldErrors(decode, prefill, "KServe inferenceservice-config is missing"), nil
		}
		return nil, fmt.Errorf("getting inferenceservice-config for autoscaling: %w", err)
	}
	var config autoscalingConfig
	raw, ok := configMap.Data[autoscalingConfigKey]
	if !ok || strings.TrimSpace(raw) == "" {
		return autoscalingFieldErrors(decode, prefill,
			fmt.Sprintf("inferenceservice-config data key %q is not configured", autoscalingConfigKey)), nil
	}
	if err := json.Unmarshal([]byte(raw), &config); err != nil {
		return autoscalingFieldErrors(decode, prefill,
			fmt.Sprintf("inferenceservice-config key %q is invalid JSON: %v", autoscalingConfigKey, err)), nil
	}
	if strings.TrimSpace(config.Prometheus.URL) == "" {
		return autoscalingFieldErrors(decode, prefill,
			"inferenceservice-config autoscaling Prometheus URL is empty"), nil
	}

	var errs field.ErrorList
	for _, scaling := range []struct {
		workload workloadScaling
		path     *field.Path
	}{
		{decode, llmEnginePath.Child("parameters", "scalingActuator")},
		{prefill, topologyParametersPath.Child("prefillScalingActuator")},
	} {
		if !scaling.workload.enabled() {
			continue
		}
		actuator := resolvedActuator(scaling.workload.actuator)
		switch actuator {
		case components.ScalingActuatorKEDA:
			ready, err := crdEstablished(c, "scaledobjects.keda.sh")
			if err != nil {
				return nil, err
			}
			if !ready {
				errs = append(errs, field.Invalid(scaling.path, scaling.workload.actuator,
					"KEDA ScaledObject CRD scaledobjects.keda.sh is missing or not established"))
				continue
			}
			if config.Prometheus.TriggerAuthName != "" {
				ready, err := triggerAuthenticationReady(c, config)
				if err != nil {
					return nil, err
				}
				if !ready {
					errs = append(errs, field.Invalid(scaling.path, scaling.workload.actuator,
						"KEDA Prometheus TriggerAuthentication is missing"))
				}
			}
		case components.ScalingActuatorHPA:
			ready, err := apiServiceAvailable(c, "v1beta1.external.metrics.k8s.io")
			if err != nil {
				return nil, err
			}
			if !ready {
				errs = append(errs, field.Invalid(scaling.path, scaling.workload.actuator,
					"external metrics API v1beta1.external.metrics.k8s.io is missing or unavailable"))
			}
		}
	}
	return errs, nil
}

func autoscalingFieldErrors(decode, prefill workloadScaling, detail string) field.ErrorList {
	var errs field.ErrorList
	if decode.enabled() {
		errs = append(errs, field.Invalid(llmEnginePath.Child("parameters", "scalingActuator"), decode.actuator, detail))
	}
	if prefill.enabled() {
		errs = append(errs, field.Invalid(topologyParametersPath.Child("prefillScalingActuator"), prefill.actuator, detail))
	}
	return errs
}

func crdEstablished(c *controller.Context, name string) (bool, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(customResourceDefinitionGVK)
	if err := c.Client().Get(c.Context(), client.ObjectKey{Name: name}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("getting CRD %s: %w", name, err)
	}
	return conditionTrue(obj, "Established"), nil
}

func apiServiceAvailable(c *controller.Context, name string) (bool, error) {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(apiServiceGVK)
	if err := c.Client().Get(c.Context(), client.ObjectKey{Name: name}, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("getting APIService %s: %w", name, err)
	}
	return conditionTrue(obj, "Available"), nil
}

func conditionTrue(obj *unstructured.Unstructured, conditionType string) bool {
	conditions, _, _ := unstructured.NestedSlice(obj.Object, "status", "conditions")
	for _, raw := range conditions {
		condition, ok := raw.(map[string]any)
		if ok && condition["type"] == conditionType && condition["status"] == "True" {
			return true
		}
	}
	return false
}

func triggerAuthenticationReady(c *controller.Context, config autoscalingConfig) (bool, error) {
	cluster := config.Prometheus.TriggerAuthKind == "ClusterTriggerAuthentication"
	gvk := schema.GroupVersionKind{Group: "keda.sh", Version: "v1alpha1", Kind: "TriggerAuthentication"}
	key := client.ObjectKey{Namespace: c.Namespace(), Name: config.Prometheus.TriggerAuthName}
	if cluster {
		gvk.Kind = "ClusterTriggerAuthentication"
		key.Namespace = ""
	}
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	if err := c.Client().Get(c.Context(), key, obj); err != nil {
		if apierrors.IsNotFound(err) {
			return false, nil
		}
		return false, fmt.Errorf("getting KEDA %s %s: %w", gvk.Kind, key, err)
	}
	return true, nil
}

// autoscalingProblem explains why autoscaling that is turned on cannot scale.
// KEDA and HPA only carry out what the llm-d Workload Variant Autoscaler (WVA)
// decides, and KServe reports scaling as ready without checking that WVA runs.
// Both leave an HPA: KEDA feeds it 0 when Prometheus has no metric, while WVA
// never publishes less than one replica.
func autoscalingProblem(c *controller.Context, params components.VllmCustomSpec, topo llm.LlmTopologyParameters) (string, error) {
	if !decodeScaling(params).enabled() && !prefillScaling(topo).enabled() {
		return "", nil
	}
	hpas := &autoscalingv2.HorizontalPodAutoscalerList{}
	if err := c.Client().List(c.Context(), hpas, client.InNamespace(c.Namespace()), client.MatchingLabels{
		partOfLabel: llmInferenceServicePartOf, appNameLabel: c.Name(),
	}); err != nil {
		return "", fmt.Errorf("listing the model's HPAs: %w", err)
	}
	for i := range hpas.Items {
		if hpaHasNoInput(&hpas.Items[i]) {
			return fmt.Sprintf("The model serves but does not autoscale: HPA %s gets no wva_desired_replicas metric. "+
				"Check that the llm-d Workload Variant Autoscaler runs and that Prometheus scrapes it", hpas.Items[i].Name), nil
		}
	}
	return "", nil
}

func hpaHasNoInput(hpa *autoscalingv2.HorizontalPodAutoscaler) bool {
	for _, condition := range hpa.Status.Conditions {
		if condition.Type == autoscalingv2.ScalingActive && condition.Status == corev1.ConditionFalse {
			return true
		}
	}
	for _, metric := range hpa.Status.CurrentMetrics {
		if metric.External != nil && metric.External.Current.AverageValue != nil && metric.External.Current.AverageValue.IsZero() {
			return true
		}
	}
	return false
}

// instanceForHPA maps the HPA that scales an LLMInferenceService, which KEDA
// also creates, to the Instance of the same name.
func instanceForHPA(_ context.Context, obj client.Object) []reconcile.Request {
	labels := obj.GetLabels()
	if labels[partOfLabel] != llmInferenceServicePartOf || labels[appNameLabel] == "" {
		return nil
	}
	return []reconcile.Request{{NamespacedName: client.ObjectKey{Namespace: obj.GetNamespace(), Name: labels[appNameLabel]}}}
}

func desiredLLMPods(c *controller.Context, params components.VllmCustomSpec) int32 {
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
	var topo llm.LlmTopologyParameters
	c.TryDecodeTopologyParameters(&topo)
	return desiredLLMPodsForSpec(comp, params, topo)
}

func desiredLLMPodsForSpec(
	comp corev1alpha1.ComponentSpec,
	params components.VllmCustomSpec,
	topo llm.LlmTopologyParameters,
) int32 {
	decodeGroups := ptrOrDefault(comp.Replicas, 1)
	if scaling := decodeScaling(params); scaling.enabled() {
		decodeGroups = ptrOrDefault(scaling.min, 1)
	}
	decodePods := decodeGroups * (ptrOrDefault(params.WorkerCount, 0) + 1)

	if !topo.EnablePrefill {
		return decodePods
	}
	prefillGroups := ptrOrDefault(topo.PrefillReplicas, 1)
	if scaling := prefillScaling(topo); scaling.enabled() {
		prefillGroups = ptrOrDefault(scaling.min, 1)
	}
	return decodePods + prefillGroups*(ptrOrDefault(topo.PrefillWorkerCount, 0)+1)
}

func ptrOrDefault(value *int32, fallback int32) int32 {
	if value == nil {
		return fallback
	}
	return *value
}
