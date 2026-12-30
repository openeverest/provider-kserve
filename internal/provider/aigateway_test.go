package provider

import (
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/api/v2/contract"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func TestAIGatewayInstanceReferencesGeneratedRoute(t *testing.T) {
	got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{
		ExternalAccess: llm.ExternalAccessEnvoyAIGateway,
	}))
	if err != nil {
		t.Fatal(err)
	}
	if got.Spec.Router == nil || got.Spec.Router.Route == nil || got.Spec.Router.Route.HTTP == nil ||
		len(got.Spec.Router.Route.HTTP.Refs) != 1 || got.Spec.Router.Route.HTTP.Refs[0].Name != "llama-ai-gateway" {
		t.Fatalf("router = %#v, want a ref to the llama-ai-gateway HTTPRoute", got.Spec.Router)
	}
	if got.Spec.Router.Gateway != nil || got.Spec.Router.Route.HTTP.Spec != nil {
		t.Fatalf("router = %#v, want no managed gateway or route spec", got.Spec.Router)
	}
}

func TestServedModelName(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name       string
		instance   string
		configured string
		expected   string
	}{
		{name: "configured name", instance: "instance", configured: "model", expected: "model"},
		{name: "instance fallback", instance: "instance", expected: "instance"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := servedModelName(tt.instance, tt.configured); got != tt.expected {
				t.Fatalf("servedModelName() = %q, want %q", got, tt.expected)
			}
		})
	}
}

func TestGatewayRoutingEnabled(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name     string
		params   llm.LlmTopologyParameters
		expected bool
	}{
		{name: "disabled", params: llm.LlmTopologyParameters{}},
		{
			name: "kserve routing",
			params: llm.LlmTopologyParameters{
				EnableGatewayRouting: true,
			},
			expected: true,
		},
		{
			name: "ai gateway implies routing",
			params: llm.LlmTopologyParameters{
				EnableAIGateway: true,
			},
			expected: true,
		},
		{
			name: "externalAccess EnvoyAIGateway implies routing",
			params: llm.LlmTopologyParameters{
				ExternalAccess: llm.ExternalAccessEnvoyAIGateway,
			},
			expected: true,
		},
		{
			name: "externalAccess ClusterIP ignores legacy enableAIGateway",
			params: llm.LlmTopologyParameters{
				ExternalAccess:  llm.ExternalAccessClusterIP,
				EnableAIGateway: true,
			},
			expected: false,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := gatewayRoutingEnabled(tt.params); got != tt.expected {
				t.Fatalf("gatewayRoutingEnabled() = %t, want %t", got, tt.expected)
			}
		})
	}
}

func TestRoutingConfigRefs(t *testing.T) {
	t.Parallel()

	if got := routingConfigRefs(llm.LlmTopologyParameters{}); got != nil {
		t.Fatalf("routingConfigRefs() = %#v, want nil", got)
	}

	aiGateway := routingConfigRefs(llm.LlmTopologyParameters{EnableAIGateway: true})
	if len(aiGateway) != 1 || aiGateway[0] != "kserve-config-llm-scheduler" {
		t.Fatalf("AI Gateway refs = %#v, want scheduler only", aiGateway)
	}
	kserveGateway := routingConfigRefs(llm.LlmTopologyParameters{EnableGatewayRouting: true})
	if len(kserveGateway) != 2 ||
		kserveGateway[0] != "kserve-config-llm-scheduler" ||
		kserveGateway[1] != "kserve-config-llm-router-route" {
		t.Fatalf("KServe gateway refs = %#v, want scheduler and route", kserveGateway)
	}
}

func TestBuildAIGatewayRoute(t *testing.T) {
	t.Parallel()

	route := buildAIGatewayRoute("chat", "models", "llama", "shared", "gateway-system", nil, inferencePoolBackendRef("chat"))
	if route.GetName() != "chat-ai-gateway" {
		t.Fatalf("route name = %q, want chat-ai-gateway", route.GetName())
	}
	gvks, _, err := runtime.NewScheme().ObjectKinds(route)
	if err != nil || len(gvks) != 1 || gvks[0] != aiGatewayRouteGVK {
		t.Fatalf("route GVKs = %v, err %v", gvks, err)
	}

	parents, found, err := unstructured.NestedSlice(route.Object, "spec", "parentRefs")
	if err != nil || !found || len(parents) != 1 {
		t.Fatalf("parentRefs = %#v, found %t, err %v", parents, found, err)
	}
	parent := parents[0].(map[string]any)
	if parent["namespace"] != "gateway-system" {
		t.Fatalf("parent namespace = %v, want gateway-system", parent["namespace"])
	}

	rules, found, err := unstructured.NestedSlice(route.Object, "spec", "rules")
	if err != nil || !found || len(rules) != 1 {
		t.Fatalf("rules = %#v, found %t, err %v", rules, found, err)
	}
	rule := rules[0].(map[string]any)
	backends := rule["backendRefs"].([]any)
	backend := backends[0].(map[string]any)
	if backend["name"] != "chat-inference-pool" {
		t.Fatalf("backend name = %v, want chat-inference-pool", backend["name"])
	}

	costs, found, err := unstructured.NestedSlice(route.Object, "spec", "llmRequestCosts")
	if err != nil || !found || len(costs) != 3 {
		t.Fatalf("llmRequestCosts = %#v, found %t, err %v", costs, found, err)
	}
}

func TestSetInstanceObjectLabels(t *testing.T) {
	t.Parallel()

	route := buildAIGatewayRoute("llama", "ns", "llama", "shared", "gateway-system", nil, inferencePoolBackendRef("llama"))
	setInstanceObjectLabels(keyContext(t, nil), route)

	labels := route.GetLabels()
	if labels[managedByLabel] != "openeverest" ||
		labels[controller.InstanceLabel] != "llama" ||
		labels[contract.ProviderLabel] != common.ProviderName {
		t.Fatalf("ownership labels = %v", labels)
	}
}

func TestBuildTokenRateLimitPolicy(t *testing.T) {
	t.Parallel()

	limit := int32(2500)
	policy := buildTokenRateLimitPolicy("chat", "models", "llama", limit)

	rules, found, err := unstructured.NestedSlice(
		policy.Object,
		"spec",
		"rateLimit",
		"global",
		"rules",
	)
	if err != nil || !found || len(rules) != 1 {
		t.Fatalf("rules = %#v, found %t, err %v", rules, found, err)
	}
	rule := rules[0].(map[string]any)
	gotLimit := rule["limit"].(map[string]any)["requests"]
	if gotLimit != int64(limit) {
		t.Fatalf("token limit = %v, want %d", gotLimit, limit)
	}
	requestCost := rule["cost"].(map[string]any)["request"].(map[string]any)["number"]
	if requestCost != int64(0) {
		t.Fatalf("request cost = %v, want 0", requestCost)
	}
}

func TestTokenRateLimitBucketsByKeyWhenAuthEnabled(t *testing.T) {
	tests := []struct {
		name        string
		authEnabled string
		wantHeader  string
	}{
		{name: "auth enabled", authEnabled: "true", wantHeader: aiGatewayKeyIDHeader},
		{name: "auth disabled", authEnabled: "false", wantHeader: legacyUserIDHeader},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Setenv("AI_GATEWAY_ENABLED", "true")
			t.Setenv("AI_GATEWAY_AUTH_ENABLED", tt.authEnabled)

			policy := buildTokenRateLimitPolicy("chat", "models", "llama", 1000)
			rules, _, _ := unstructured.NestedSlice(policy.Object, "spec", "rateLimit", "global", "rules")
			selectors := rules[0].(map[string]any)["clientSelectors"].([]any)
			headers := selectors[0].(map[string]any)["headers"].([]any)
			if got := headers[0].(map[string]any)["name"]; got != tt.wantHeader {
				t.Fatalf("quota bucket header = %v, want %s", got, tt.wantHeader)
			}
		})
	}
}

func TestGatewayConnectionDetails(t *testing.T) {
	t.Setenv("AI_GATEWAY_SCHEME", "https")
	t.Setenv("AI_GATEWAY_PORT", "8443")
	t.Setenv("AI_GATEWAY_HOSTNAME", "llm.example.com")

	details := gatewayConnectionDetails("gateway.example.com", openAIBasePath)
	if details.Host != "llm.example.com" || details.Port != "8443" {
		t.Fatalf("connection address = %s:%s", details.Host, details.Port)
	}
	if details.URI != "https://llm.example.com:8443/v1" {
		t.Fatalf("connection URI = %q, want https://llm.example.com:8443/v1", details.URI)
	}
}

func TestGatewayConnectionDetailsTypeSafeBasePath(t *testing.T) {
	t.Setenv("AI_GATEWAY_SCHEME", "https")
	t.Setenv("AI_GATEWAY_PORT", "443")
	t.Setenv("AI_GATEWAY_HOSTNAME", "")

	details := gatewayConnectionDetails("gateway.example.com", typeSafeBasePath)
	if details.URI != "https://gateway.example.com/typesafe" {
		t.Fatalf("connection URI = %q, want https://gateway.example.com/typesafe", details.URI)
	}
}

func TestGatewayConnectionDetailsUsesGatewayAddressWithoutConfiguredHostname(t *testing.T) {
	t.Setenv("AI_GATEWAY_SCHEME", "http")
	t.Setenv("AI_GATEWAY_PORT", "80")
	t.Setenv("AI_GATEWAY_HOSTNAME", "")

	details := gatewayConnectionDetails("gateway.example.com", openAIBasePath)
	if details.Host != "gateway.example.com" || details.URI != "http://gateway.example.com/v1" {
		t.Fatalf("connection details = %#v", details)
	}
}

func TestAIGatewayRouteTimeout(t *testing.T) {
	t.Parallel()

	for want, seconds := range map[string]*int32{"3600s": nil, "7200s": ptr.To(int32(7200))} {
		route := buildAIGatewayRoute("chat", "models", "llama", "shared", "gateway-system", seconds, inferencePoolBackendRef("chat"))
		rules, _, _ := unstructured.NestedSlice(route.Object, "spec", "rules")
		if got := rules[0].(map[string]any)["timeouts"].(map[string]any)["request"]; got != want {
			t.Errorf("request timeout = %v, want %s", got, want)
		}
	}
}

func TestValidateGatewayLimits(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name           string
		gateway        bool
		limit, timeout *int32
		wantErr        string
	}{
		{name: "unset without the gateway"},
		{name: "in range", gateway: true, limit: ptr.To(int32(1)), timeout: ptr.To(maxRequestTimeoutSeconds)},
		{name: "zero limit", gateway: true, limit: ptr.To(int32(0)), wantErr: "tokenLimitPerHour"},
		{name: "zero timeout", gateway: true, timeout: ptr.To(int32(0)), wantErr: "requestTimeoutSeconds"},
		{name: "timeout too long for a Gateway API duration", gateway: true, timeout: ptr.To(maxRequestTimeoutSeconds + 1), wantErr: "requestTimeoutSeconds"},
		{name: "timeout without the gateway", timeout: ptr.To(int32(60)), wantErr: "requires externalAccess EnvoyAIGateway"},
	}
	for _, tc := range cases {
		err := validateGatewayLimits(tc.gateway, tc.limit, tc.timeout).ToAggregate()
		if tc.wantErr == "" && err != nil || tc.wantErr != "" && (err == nil || !strings.Contains(err.Error(), tc.wantErr)) {
			t.Errorf("%s: err = %v, want %q", tc.name, err, tc.wantErr)
		}
	}
}

// A model has no quota unless its Instance sets one, and clearing the limit
// removes the policy.
func TestSyncAIGatewayTokenLimit(t *testing.T) {
	for key, value := range map[string]string{
		"AI_GATEWAY_ENABLED": "true", "AI_GATEWAY_NAME": "gw", "AI_GATEWAY_NAMESPACE": "gw-ns",
		"AI_GATEWAY_RATE_LIMIT_REDIS_URL": "redis:6379",
	} {
		t.Setenv(key, value)
	}
	mapper := meta.NewDefaultRESTMapper(nil)
	mapper.Add(aiGatewayRouteGVK, meta.RESTScopeNamespace)
	mapper.Add(backendTrafficPolicyGVK, meta.RESTScopeNamespace)
	c := keyContext(t, fake.NewClientBuilder().WithScheme(testScheme(t)).WithRESTMapper(mapper).Build())

	for _, limit := range []*int32{nil, ptr.To(int32(500)), nil} {
		if err := syncAIGateway(c, "llama", limit, nil, inferencePoolBackendRef("llama")); err != nil {
			t.Fatal(err)
		}
		policy := unstructuredObject(backendTrafficPolicyGVK)
		err := c.Client().Get(t.Context(), client.ObjectKey{Namespace: "ns", Name: "llama-token-limit"}, policy)
		if client.IgnoreNotFound(err) != nil {
			t.Fatal(err)
		}
		if exists := err == nil; exists != (limit != nil) {
			t.Fatalf("limit set = %t, policy exists = %t", limit != nil, exists)
		}
	}
}
