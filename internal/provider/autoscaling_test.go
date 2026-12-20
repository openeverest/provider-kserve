package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func autoscalingConfigMap() *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "inferenceservice-config", Namespace: "kserve-system"},
		Data: map[string]string{
			autoscalingConfigKey: `{"prometheus":{"url":"http://prometheus.monitoring.svc:9090"}}`,
		},
	}
}

func establishedCRD(name string) client.Object {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1",
		"kind":       "CustomResourceDefinition",
		"metadata":   map[string]any{"name": name},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Established", "status": "True"},
		}},
	}}
}

func availableAPIService() client.Object {
	return &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiregistration.k8s.io/v1",
		"kind":       "APIService",
		"metadata":   map[string]any{"name": "v1beta1.external.metrics.k8s.io"},
		"status": map[string]any{"conditions": []any{
			map[string]any{"type": "Available", "status": "True"},
		}},
	}}
}

func TestValidateAutoscalingDependencies(t *testing.T) {
	t.Setenv("KSERVE_NAMESPACE", "kserve-system")
	tests := []struct {
		name     string
		actuator string
		objects  []client.Object
		want     string
	}{
		{
			name: "missing WVA config", actuator: components.ScalingActuatorKEDA,
			want: "inferenceservice-config",
		},
		{
			name: "KEDA missing", actuator: components.ScalingActuatorKEDA,
			objects: []client.Object{autoscalingConfigMap()},
			want:    "scaledobjects.keda.sh",
		},
		{
			name: "KEDA ready", actuator: components.ScalingActuatorKEDA,
			objects: []client.Object{
				autoscalingConfigMap(), establishedCRD("scaledobjects.keda.sh"),
			},
		},
		{
			name: "HPA external metrics missing", actuator: components.ScalingActuatorHPA,
			objects: []client.Object{autoscalingConfigMap()},
			want:    "external metrics API",
		},
		{
			name: "HPA ready", actuator: components.ScalingActuatorHPA,
			objects: []client.Object{autoscalingConfigMap(), availableAPIService()},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tt.objects...).Build()
			instance := llmContext(t, nil, components.VllmCustomSpec{
				MaxReplicas: ptr.To(int32(4)), ScalingActuator: tt.actuator,
			}, llm.LlmTopologyParameters{}).Instance()
			c := controller.NewContext(t.Context(), cl, instance, common.ProviderName)

			errs, err := validateAutoscalingDependencies(c, components.VllmCustomSpec{
				MaxReplicas: ptr.To(int32(4)), ScalingActuator: tt.actuator,
			}, llm.LlmTopologyParameters{})
			require.NoError(t, err)
			if tt.want == "" {
				assert.Empty(t, errs)
				return
			}
			require.NotEmpty(t, errs)
			assert.Contains(t, errs.ToAggregate().Error(), tt.want)
		})
	}
}

func TestDesiredLLMPodsCountsServingGroups(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name   string
		params components.VllmCustomSpec
		topo   llm.LlmTopologyParameters
		want   int32
	}{
		{name: "single replica", want: 1},
		{
			name: "pipeline group", params: components.VllmCustomSpec{WorkerCount: ptr.To(int32(2))},
			want: 3,
		},
		{
			name: "autoscaling floor includes workers",
			params: components.VllmCustomSpec{
				MinReplicas: ptr.To(int32(2)), MaxReplicas: ptr.To(int32(4)), WorkerCount: ptr.To(int32(1)),
			},
			want: 4,
		},
		{
			name:   "prefill group",
			params: components.VllmCustomSpec{WorkerCount: ptr.To(int32(1))},
			topo: llm.LlmTopologyParameters{
				EnablePrefill: true, PrefillReplicas: ptr.To(int32(2)), PrefillWorkerCount: ptr.To(int32(1)),
			},
			want: 6,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			c := llmContext(t, nil, tt.params, tt.topo)
			assert.Equal(t, tt.want, desiredLLMPods(c, tt.params))
		})
	}
}
