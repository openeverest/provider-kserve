package provider

import (
	"fmt"
	"strings"

	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	knativekmeta "knative.dev/pkg/kmeta"

	"github.com/openeverest/openeverest/api/v2/contract"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/internal/common"
)

func validateNetworkPolicy(
	spec *components.NetworkPolicySpec,
	gatewayEnabled bool,
	path *field.Path,
) field.ErrorList {
	if spec == nil {
		return nil
	}
	mode := strings.TrimSpace(spec.Mode)
	var errs field.ErrorList
	switch mode {
	case "", components.NetworkPolicyOpen:
		if len(spec.AllowedPeers) > 0 {
			errs = append(errs, field.Forbidden(path.Child("allowedPeers"), "requires mode gatewayOnly"))
		}
	case components.NetworkPolicyGatewayOnly:
		if !gatewayEnabled {
			errs = append(errs, field.Forbidden(path.Child("mode"),
				"gatewayOnly requires externalAccess EnvoyAIGateway"))
		}
	default:
		errs = append(errs, field.NotSupported(path.Child("mode"), spec.Mode,
			[]string{components.NetworkPolicyOpen, components.NetworkPolicyGatewayOnly}))
	}
	for i, peer := range spec.AllowedPeers {
		peerPath := path.Child("allowedPeers").Index(i)
		if peer.NamespaceSelector == nil && peer.PodSelector == nil {
			errs = append(errs, field.Required(peerPath, "set namespaceSelector and/or podSelector"))
		}
		if peer.NamespaceSelector != nil {
			if _, err := metav1.LabelSelectorAsSelector(peer.NamespaceSelector); err != nil {
				errs = append(errs, field.Invalid(peerPath.Child("namespaceSelector"), field.OmitValueType{}, err.Error()))
			}
		}
		if peer.PodSelector != nil {
			if _, err := metav1.LabelSelectorAsSelector(peer.PodSelector); err != nil {
				errs = append(errs, field.Invalid(peerPath.Child("podSelector"), field.OmitValueType{}, err.Error()))
			}
		}
	}
	return errs
}

func networkPolicyName(instance, component string) string {
	return knativekmeta.ChildName(instance, "-"+strings.ToLower(component)+"-network")
}

func reconcileNetworkPolicy(
	c *controller.Context,
	component string,
	spec *components.NetworkPolicySpec,
	gatewayEnabled bool,
	port int32,
) error {
	name := networkPolicyName(c.Name(), component)
	if spec == nil || spec.Mode == "" || spec.Mode == components.NetworkPolicyOpen {
		return c.Delete(&networkingv1.NetworkPolicy{ObjectMeta: c.ObjectMeta(name)})
	}
	policy, err := buildNetworkPolicy(c, component, spec, gatewayEnabled, port)
	if err != nil {
		return err
	}
	return common.Apply(c.Context(), c.Client(), c.Instance(), policy)
}

func buildNetworkPolicy(
	c *controller.Context,
	component string,
	spec *components.NetworkPolicySpec,
	gatewayEnabled bool,
	port int32,
) (*networkingv1.NetworkPolicy, error) {
	labels := c.PodLabels(component)
	rules := []networkingv1.NetworkPolicyIngressRule{{
		From: []networkingv1.NetworkPolicyPeer{{
			PodSelector: &metav1.LabelSelector{
				MatchLabels: map[string]string{
					controller.InstanceLabel: c.Name(),
					contract.ProviderLabel:   common.ProviderName,
				},
			},
		}},
	}}
	if gatewayEnabled {
		namespace := common.AIGatewayNamespace()
		if namespace == "" {
			return nil, fmt.Errorf("AI_GATEWAY_NAMESPACE is required for gatewayOnly network policy")
		}
		rules = append(rules, networkPolicyRuleWithPort(
			[]networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchLabels: map[string]string{
					"kubernetes.io/metadata.name": namespace,
				}},
			}},
			port,
		))
	}
	if namespaces := common.MonitoringNamespaces(); len(namespaces) > 0 {
		rules = append(rules, networkingv1.NetworkPolicyIngressRule{
			From: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: &metav1.LabelSelector{MatchExpressions: []metav1.LabelSelectorRequirement{{
					Key:      "kubernetes.io/metadata.name",
					Operator: metav1.LabelSelectorOpIn,
					Values:   namespaces,
				}}},
			}},
		})
	}
	for _, peer := range spec.AllowedPeers {
		rules = append(rules, networkingv1.NetworkPolicyIngressRule{
			From: []networkingv1.NetworkPolicyPeer{{
				NamespaceSelector: peer.NamespaceSelector,
				PodSelector:       peer.PodSelector,
			}},
		})
	}
	return &networkingv1.NetworkPolicy{
		ObjectMeta: c.ObjectMeta(networkPolicyName(c.Name(), component)),
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: labels},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     rules,
		},
	}, nil
}

func networkPolicyRuleWithPort(from []networkingv1.NetworkPolicyPeer, port int32) networkingv1.NetworkPolicyIngressRule {
	protocol := corev1.ProtocolTCP
	return networkingv1.NetworkPolicyIngressRule{
		From: from,
		Ports: []networkingv1.NetworkPolicyPort{{
			Protocol: &protocol,
			Port:     &intstr.IntOrString{Type: intstr.Int, IntVal: port},
		}},
	}
}
