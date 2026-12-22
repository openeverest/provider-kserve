package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	networkingv1 "k8s.io/api/networking/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func TestValidateNetworkPolicy(t *testing.T) {
	t.Parallel()
	selector := &metav1.LabelSelector{MatchLabels: map[string]string{"monitoring": "allowed"}}
	tests := []struct {
		name    string
		spec    *components.NetworkPolicySpec
		gateway bool
		want    string
	}{
		{name: "unset"},
		{name: "open", spec: &components.NetworkPolicySpec{Mode: components.NetworkPolicyOpen}},
		{
			name: "gateway only", gateway: true,
			spec: &components.NetworkPolicySpec{Mode: components.NetworkPolicyGatewayOnly},
		},
		{
			name: "gateway only without gateway",
			spec: &components.NetworkPolicySpec{Mode: components.NetworkPolicyGatewayOnly},
			want: "requires externalAccess EnvoyAIGateway",
		},
		{
			name: "open with peers",
			spec: &components.NetworkPolicySpec{
				Mode:         components.NetworkPolicyOpen,
				AllowedPeers: []components.NetworkPolicyPeer{{NamespaceSelector: selector}},
			},
			want: "requires mode gatewayOnly",
		},
		{
			name: "explicit empty peer", gateway: true,
			spec: &components.NetworkPolicySpec{
				Mode:         components.NetworkPolicyGatewayOnly,
				AllowedPeers: []components.NetworkPolicyPeer{{}},
			},
			want: "set namespaceSelector and/or podSelector",
		},
		{
			name: "invalid mode",
			spec: &components.NetworkPolicySpec{Mode: "private"},
			want: "Unsupported value",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			errs := validateNetworkPolicy(tt.spec, tt.gateway, topologyParametersPath.Child("networkPolicy"))
			if tt.want == "" {
				assert.Empty(t, errs)
				return
			}
			require.NotEmpty(t, errs)
			assert.Contains(t, errs.ToAggregate().Error(), tt.want)
		})
	}
}

func TestReconcileNetworkPolicy(t *testing.T) {
	t.Setenv("AI_GATEWAY_NAMESPACE", "envoy-gateway-system")
	t.Setenv("MONITORING_NAMESPACES", "monitoring,observability")
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	instance := llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{}).Instance()
	instance.UID = types.UID("uid-1")
	c := controller.NewContext(t.Context(), cl, instance, common.ProviderName)
	peer := components.NetworkPolicyPeer{
		NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{"monitoring": "true"}},
	}

	got, err := buildNetworkPolicy(c, common.ComponentLlmEngine,
		&components.NetworkPolicySpec{
			Mode: components.NetworkPolicyGatewayOnly, AllowedPeers: []components.NetworkPolicyPeer{peer},
		}, true, vllmServingPort)
	require.NoError(t, err)
	assert.Equal(t, c.PodLabels(common.ComponentLlmEngine), got.Spec.PodSelector.MatchLabels)
	require.Len(t, got.Spec.Ingress, 4)
	assert.Equal(t, map[string]string{"kubernetes.io/metadata.name": "envoy-gateway-system"},
		got.Spec.Ingress[1].From[0].NamespaceSelector.MatchLabels)
	require.Len(t, got.Spec.Ingress[1].Ports, 1)
	assert.Equal(t, int32(vllmServingPort), got.Spec.Ingress[1].Ports[0].Port.IntVal)
	assert.Equal(t, []string{"monitoring", "observability"},
		got.Spec.Ingress[2].From[0].NamespaceSelector.MatchExpressions[0].Values)
	assert.Equal(t, map[string]string{"monitoring": "true"},
		got.Spec.Ingress[3].From[0].NamespaceSelector.MatchLabels)

	key := types.NamespacedName{Namespace: "ns", Name: got.Name}
	require.NoError(t, cl.Create(t.Context(), got))
	require.NoError(t, reconcileNetworkPolicy(c, common.ComponentLlmEngine,
		&components.NetworkPolicySpec{Mode: components.NetworkPolicyOpen}, false, vllmServingPort))
	assert.True(t, apierrors.IsNotFound(cl.Get(t.Context(), key, &networkingv1.NetworkPolicy{})))
}
