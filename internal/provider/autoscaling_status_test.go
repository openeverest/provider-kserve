package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func TestAutoscalingProblem(t *testing.T) {
	t.Parallel()

	hpa := func(model string, active corev1.ConditionStatus, metric string) *autoscalingv2.HorizontalPodAutoscaler {
		h := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{
			Namespace: "ns", Name: "keda-hpa-" + model,
			Labels: map[string]string{partOfLabel: llmInferenceServicePartOf, appNameLabel: model},
		}}
		if active != "" {
			h.Status.Conditions = []autoscalingv2.HorizontalPodAutoscalerCondition{{Type: autoscalingv2.ScalingActive, Status: active}}
		}
		if metric != "" {
			h.Status.CurrentMetrics = []autoscalingv2.MetricStatus{{External: &autoscalingv2.ExternalMetricStatus{
				Current: autoscalingv2.MetricValueStatus{AverageValue: ptr.To(resource.MustParse(metric))},
			}}}
		}
		return h
	}
	decode := components.VllmCustomSpec{MaxReplicas: ptr.To(int32(2))}

	cases := []struct {
		name    string
		params  components.VllmCustomSpec
		topo    llm.LlmTopologyParameters
		hpa     *autoscalingv2.HorizontalPodAutoscaler
		problem bool
	}{
		{name: "fixed replicas", hpa: hpa("llama", corev1.ConditionTrue, "0")},
		{name: "no HPA yet", params: decode},
		{name: "HPA not evaluated yet", params: decode, hpa: hpa("llama", "", "")},
		{name: "one replica wanted, two running", params: decode, hpa: hpa("llama", corev1.ConditionTrue, "500m")},
		{name: "KEDA finds no metric", params: decode, hpa: hpa("llama", corev1.ConditionTrue, "0"), problem: true},
		{name: "HPA cannot read the metric", params: decode, hpa: hpa("llama", corev1.ConditionFalse, ""), problem: true},
		{name: "prefill only", topo: llm.LlmTopologyParameters{EnablePrefill: true, PrefillMaxReplicas: ptr.To(int32(2))}, hpa: hpa("llama", corev1.ConditionTrue, "0"), problem: true},
		{name: "another model", params: decode, hpa: hpa("mistral", corev1.ConditionTrue, "0")},
	}
	for _, tc := range cases {
		builder := fake.NewClientBuilder().WithScheme(testScheme(t))
		if tc.hpa != nil {
			builder.WithObjects(tc.hpa)
		}
		c := controller.NewContext(t.Context(), builder.Build(), llmContext(t, nil, tc.params, tc.topo).Instance(), common.ProviderName)
		got, err := autoscalingProblem(c, tc.params, tc.topo)
		require.NoError(t, err, tc.name)
		assert.Equal(t, tc.problem, got != "", "%s: %q", tc.name, got)
	}
}

func TestInstanceForHPA(t *testing.T) {
	t.Parallel()

	hpa := &autoscalingv2.HorizontalPodAutoscaler{ObjectMeta: metav1.ObjectMeta{Namespace: "ns", Name: "keda-hpa-llama-kserve-keda"}}
	assert.Empty(t, instanceForHPA(t.Context(), hpa))
	hpa.Labels = map[string]string{partOfLabel: llmInferenceServicePartOf, appNameLabel: "llama"}
	require.Len(t, instanceForHPA(t.Context(), hpa), 1)
	assert.Equal(t, client.ObjectKey{Namespace: "ns", Name: "llama"}, instanceForHPA(t.Context(), hpa)[0].NamespacedName)
}
