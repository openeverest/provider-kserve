// Package common defines shared constants used across the provider.
package common

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	corev1 "k8s.io/api/core/v1"
)

const (
	// ProviderName is the name of this provider's Provider custom resource:
	// the spec.providerRef.name of every Instance it serves, and the prefix
	// of its private label and annotation keys.
	ProviderName = "kserve"

	// ControllerName names this provider's controller where Kubernetes asks
	// who wrote an object: its server-side apply field manager, which is the
	// one provider-runtime's Context.Apply uses too, and the
	// app.kubernetes.io/managed-by value of the gateway objects it renders.
	// It is the repository, image and Deployment name, not the Provider's.
	ControllerName = "provider-" + ProviderName

	// PrivateKeyPrefix is the prefix of this provider's private label and
	// annotation keys, the one provider-runtime's controller.PrivateKey
	// builds.
	PrivateKeyPrefix = ProviderName + ".providers.openeverest.io/"

	// Component names — logical roles referenced by topologies and the
	// Instance spec (spec.components.<name>).
	ComponentLlmEngine = "llmEngine"
	ComponentPredictor = "predictor"

	// Component types — the software each component runs.
	ComponentTypeVllm        = "vllm"
	ComponentTypeModelServer = "modelServer"

	// Topology names — deployment architectures selected by spec.topology.type.
	TopologyLLM       = "llm"
	TopologyPredictor = "predictor"

	// DeploymentModeAnnotation and DeploymentModeStandard select KServe's
	// Standard mode (plain Kubernetes Deployment + HPA, no Knative). KServe
	// deprecated the old name for this mode, "RawDeployment", in favour of
	// "Standard"; the value is unchanged in behaviour.
	DeploymentModeAnnotation = "serving.kserve.io/deploymentMode"
	DeploymentModeStandard   = "Standard"

	// hfTokenSecretEnvVar names the environment variable (set by the Helm chart
	// from .Values.huggingface.tokenSecretName) holding the Secret that provides
	// the HuggingFace token for gated model downloads.
	hfTokenSecretEnvVar = "HF_TOKEN_SECRET_NAME"

	aiGatewayNameEnvVar      = "AI_GATEWAY_NAME"
	aiGatewayNamespaceEnvVar = "AI_GATEWAY_NAMESPACE"
	aiGatewayEnabledEnvVar   = "AI_GATEWAY_ENABLED"
	aiGatewaySchemeEnvVar    = "AI_GATEWAY_SCHEME"
	aiGatewayPortEnvVar      = "AI_GATEWAY_PORT"
	aiGatewayHostnameEnvVar  = "AI_GATEWAY_HOSTNAME"
	aiGatewayListenerEnvVar  = "AI_GATEWAY_LISTENER_NAME"
	rateLimitRedisURLEnvVar  = "AI_GATEWAY_RATE_LIMIT_REDIS_URL"

	monitoringNamespacesEnvVar = "MONITORING_NAMESPACES"

	aiGatewayAuthEnabledEnvVar           = "AI_GATEWAY_AUTH_ENABLED"
	aiGatewayAuthAllowInsecureHTTPEnvVar = "AI_GATEWAY_AUTH_ALLOW_INSECURE_HTTP"

	storageInitializerResourcesEnvVar = "STORAGE_INITIALIZER_RESOURCES"
	storageInitializerHomeEnvVar      = "STORAGE_INITIALIZER_HOME"

	// kserveNamespaceEnvVar names KServe's system namespace, where the chart
	// renders the shared LLMInferenceServiceConfig presets. KServe resolves a
	// baseRef there when the Instance's namespace has no config of that name.
	kserveNamespaceEnvVar = "KSERVE_NAMESPACE"
)

// KServeNamespace returns KServe's system namespace, or "" when not configured.
func KServeNamespace() string {
	return os.Getenv(kserveNamespaceEnvVar)
}

// HFTokenSecretName returns the configured HuggingFace token Secret name, or an
// empty string when gated-model support is disabled. The Secret must contain an
// HF_TOKEN key and live in the Instance's namespace.
func HFTokenSecretName() string {
	return os.Getenv(hfTokenSecretEnvVar)
}

// AIGatewayName returns the shared Gateway name configured by the chart.
func AIGatewayName() string {
	return os.Getenv(aiGatewayNameEnvVar)
}

// AIGatewayEnabled reports whether the optional gateway stack is configured.
func AIGatewayEnabled() bool {
	return os.Getenv(aiGatewayEnabledEnvVar) == "true"
}

// AIGatewayNamespace returns the namespace containing the shared Gateway.
func AIGatewayNamespace() string {
	return os.Getenv(aiGatewayNamespaceEnvVar)
}

// AIGatewayScheme returns the scheme used in published gateway URLs.
func AIGatewayScheme() string {
	if scheme := os.Getenv(aiGatewaySchemeEnvVar); scheme != "" {
		return scheme
	}
	return "http"
}

// AIGatewayPort returns the externally exposed Gateway listener port.
func AIGatewayPort() string {
	if port := os.Getenv(aiGatewayPortEnvVar); port != "" {
		return port
	}
	if AIGatewayScheme() == "https" {
		return "443"
	}
	return "80"
}

// AIGatewayHostname returns the public DNS name configured for Gateway TLS.
func AIGatewayHostname() string {
	return os.Getenv(aiGatewayHostnameEnvVar)
}

// AIGatewayListenerName returns the Gateway listener that serves model traffic.
// Empty means routes and policies attach to every listener.
func AIGatewayListenerName() string {
	return os.Getenv(aiGatewayListenerEnvVar)
}

// MonitoringNamespaces returns the namespaces whose pods may scrape models that
// accept traffic only from the shared Gateway.
func MonitoringNamespaces() []string {
	return strings.FieldsFunc(os.Getenv(monitoringNamespacesEnvVar), func(r rune) bool { return r == ',' || r == ' ' })
}

// RateLimitRedisURL returns the Redis-compatible global rate-limit backend.
func RateLimitRedisURL() string {
	return os.Getenv(rateLimitRedisURLEnvVar)
}

// AIGatewayAuthEnabled reports whether requests through the shared AI Gateway
// require an API key.
func AIGatewayAuthEnabled() bool {
	return AIGatewayEnabled() && os.Getenv(aiGatewayAuthEnabledEnvVar) == "true"
}

// AIGatewayAuthAllowInsecureHTTP reports whether API keys may be sent over a
// plain HTTP listener (local development only).
func AIGatewayAuthAllowInsecureHTTP() bool {
	return os.Getenv(aiGatewayAuthAllowInsecureHTTPEnvVar) == "true"
}

// StorageInitializerHome returns the home directory for model downloads, or ""
// to keep the image's own. The chart sets it on OpenShift, whose assigned users
// have no writable home.
func StorageInitializerHome() string {
	return os.Getenv(storageInitializerHomeEnvVar)
}

// StorageInitializerResources returns the chart-configured resources for
// KServe's model download init container, or nil to keep KServe's defaults.
func StorageInitializerResources() (*corev1.ResourceRequirements, error) {
	raw := os.Getenv(storageInitializerResourcesEnvVar)
	if raw == "" {
		return nil, nil
	}
	res := &corev1.ResourceRequirements{}
	if err := json.Unmarshal([]byte(raw), res); err != nil {
		return nil, fmt.Errorf("invalid storageInitializer.resources in the provider chart: %w", err)
	}
	if len(res.Limits) == 0 && len(res.Requests) == 0 {
		return nil, nil
	}
	return res, nil
}
