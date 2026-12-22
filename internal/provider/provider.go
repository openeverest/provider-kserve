package provider

import (
	"fmt"

	autoscalingv2 "k8s.io/api/autoscaling/v2"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	policyv1 "k8s.io/api/policy/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/predicate"

	kservev1alpha2 "github.com/kserve/kserve/pkg/apis/serving/v1alpha2"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/internal/common"
)

// Compile-time check that Provider implements the required interface.
var _ controller.ProviderInterface = (*Provider)(nil)

// Provider implements controller.ProviderInterface for the provider-kserve provider.
type Provider struct {
	controller.BaseProvider
	client client.Client
}

// New creates a new Provider instance.
func New() *Provider {
	p := &Provider{}
	watches := []controller.WatchConfig{
		controller.WatchOwned(&kservev1alpha2.LLMInferenceService{}),
		controller.WatchOwned(&kservev1alpha2.LLMInferenceServiceConfig{}),
		controller.WatchOwned(unstructuredObject(inferenceServiceGVK)),
		controller.WatchOwned(&corev1.Service{}),
		controller.WatchOwned(&policyv1.PodDisruptionBudget{}),
		controller.WatchOwned(&networkingv1.NetworkPolicy{}),
		controller.WatchExternal(&autoscalingv2.HorizontalPodAutoscaler{}, handler.EnqueueRequestsFromMapFunc(instanceForHPA)),
		controller.WatchExternal(&corev1.Secret{},
			handler.EnqueueRequestsFromMapFunc(p.enqueueCredentialInstances())),
		controller.WatchExternal(&corev1.ServiceAccount{},
			handler.EnqueueRequestsFromMapFunc(p.enqueueCredentialInstances())),
		controller.WatchExternal(unstructuredWithGVK(localModelCacheGVK),
			handler.EnqueueRequestsFromMapFunc(p.enqueueModelCacheInstances())),
		controller.WatchExternal(unstructuredWithGVK(localModelNamespaceCacheGVK),
			handler.EnqueueRequestsFromMapFunc(p.enqueueModelCacheInstances())),
	}
	if common.AIGatewayEnabled() {
		watches = append(watches,
			controller.WatchOwned(unstructuredObject(aiGatewayRouteGVK)),
			// Regenerates a deleted API key Secret promptly (key rotation).
			controller.WatchOwned(&corev1.Secret{}, predicate.NewPredicateFuncs(isAIGatewayKeySecret)),
		)
	}

	p.BaseProvider = controller.BaseProvider{
		ProviderName: common.ProviderName,
		SchemeFuncs: []func(*runtime.Scheme) error{
			autoscalingv2.AddToScheme,
			policyv1.AddToScheme,
			networkingv1.AddToScheme,
			kservev1alpha2.AddToScheme,
		},
		WatchConfigs: watches,
	}
	return p
}

func unstructuredObject(gvk schema.GroupVersionKind) *unstructured.Unstructured {
	obj := &unstructured.Unstructured{}
	obj.SetGroupVersionKind(gvk)
	return obj
}

func unstructuredWithGVK(gvk schema.GroupVersionKind) *unstructured.Unstructured {
	return unstructuredObject(gvk)
}

// Sync ensures the KServe resource for the Instance exists and is up to date.
func (p *Provider) Sync(c *controller.Context) error {
	l := log.FromContext(c.Context())
	l.Info("Syncing instance", "name", c.Name())

	switch c.Instance().GetTopologyType() {
	case common.TopologyLLM:
		return p.syncLLM(c)
	case common.TopologyPredictor:
		return p.syncPredictor(c)
	default:
		return fmt.Errorf("unsupported topology %q", c.Instance().GetTopologyType())
	}
}

// Status translates the KServe resource status into the provider-runtime Status.
func (p *Provider) Status(c *controller.Context) (controller.Status, error) {
	l := log.FromContext(c.Context())
	l.Info("Computing status", "name", c.Name())

	switch c.Instance().GetTopologyType() {
	case common.TopologyLLM:
		return p.statusLLM(c)
	case common.TopologyPredictor:
		return p.statusPredictor(c)
	default:
		msg := fmt.Sprintf("unsupported topology %q", c.Instance().GetTopologyType())
		return controller.Progressing(msg).WithTerminalProblem("UnsupportedTopology", msg), nil
	}
}

// Cleanup deletes the KServe resource for the Instance. Owner references
// normally handle garbage collection; the delete is issued explicitly to be safe.
func (p *Provider) Cleanup(c *controller.Context) error {
	l := log.FromContext(c.Context())
	l.Info("Cleaning up instance", "name", c.Name())

	switch c.Instance().GetTopologyType() {
	case common.TopologyLLM:
		if err := c.Delete(&kservev1alpha2.LLMInferenceService{ObjectMeta: c.ObjectMeta(c.Name())}); err != nil {
			return err
		}
		// The inline Advanced config is owner-ref garbage-collected; delete it
		// explicitly too (no-op when absent).
		if err := c.Delete(&kservev1alpha2.LLMInferenceServiceConfig{ObjectMeta: c.ObjectMeta(instanceConfigName(c.Name()))}); err != nil {
			return err
		}
		if err := c.Delete(&policyv1.PodDisruptionBudget{
			ObjectMeta: c.ObjectMeta(disruptionBudgetName(c.Name(), common.ComponentLlmEngine)),
		}); err != nil {
			return err
		}
		if err := c.Delete(&networkingv1.NetworkPolicy{
			ObjectMeta: c.ObjectMeta(networkPolicyName(c.Name(), common.ComponentLlmEngine)),
		}); err != nil {
			return err
		}
		return c.Delete(&corev1.Secret{ObjectMeta: c.ObjectMeta(aiGatewayKeySecretName(c.Name()))})
	case common.TopologyPredictor:
		isvc := unstructuredObject(inferenceServiceGVK)
		isvc.SetName(c.Name())
		isvc.SetNamespace(c.Namespace())
		if err := c.Delete(isvc); err != nil {
			return err
		}
		if err := c.Delete(&policyv1.PodDisruptionBudget{
			ObjectMeta: c.ObjectMeta(disruptionBudgetName(c.Name(), common.ComponentPredictor)),
		}); err != nil {
			return err
		}
		if err := c.Delete(&networkingv1.NetworkPolicy{
			ObjectMeta: c.ObjectMeta(networkPolicyName(c.Name(), common.ComponentPredictor)),
		}); err != nil {
			return err
		}
		return c.Delete(&corev1.Secret{ObjectMeta: c.ObjectMeta(aiGatewayKeySecretName(c.Name()))})
	default:
		return nil
	}
}
