package provider

import (
	"context"
	"fmt"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/internal/common"
)

func (p *Provider) enqueueCredentialInstances() handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		if p.client == nil {
			log.FromContext(ctx).Error(fmt.Errorf("provider client is not initialized"), "cannot enqueue model credential consumers")
			return nil
		}
		instances := &corev1alpha1.InstanceList{}
		if err := p.client.List(ctx, instances); err != nil {
			log.FromContext(ctx).Error(err, "cannot list Instances for model credential event",
				"object", client.ObjectKeyFromObject(obj))
			return nil
		}
		var requests []reconcile.Request
		for i := range instances.Items {
			instance := &instances.Items[i]
			if instance.Spec.ProviderRef.Name != common.ProviderName || !credentialEventMatches(instance, obj) {
				continue
			}
			requests = append(requests, reconcile.Request{NamespacedName: client.ObjectKeyFromObject(instance)})
		}
		return requests
	}
}

func credentialEventMatches(instance *corev1alpha1.Instance, obj client.Object) bool {
	if obj.GetNamespace() != instance.Namespace {
		return false
	}
	switch instance.GetTopologyType() {
	case common.TopologyLLM:
		var params components.VllmCustomSpec
		decodeParameters(instance.Spec.Components[common.ComponentLlmEngine].Parameters, &params)
		return credentialRefMatches(obj, params.Credentials, "", params.ImagePullSecret, params.ModelURI)
	case common.TopologyPredictor:
		var params components.ModelServerCustomSpec
		decodeParameters(instance.Spec.Components[common.ComponentPredictor].Parameters, &params)
		return credentialRefMatches(obj, params.Credentials, params.ServiceAccountName, params.ImagePullSecret, params.StorageURI)
	default:
		return false
	}
}

func credentialRefMatches(
	obj client.Object,
	ref *components.ModelCredentialsRef,
	legacyServiceAccount, legacyImagePullSecret, modelURI string,
) bool {
	name := obj.GetName()
	switch obj.(type) {
	case *corev1.ServiceAccount:
		return name == effectiveServiceAccount(ref, legacyServiceAccount)
	case *corev1.Secret:
		if name == credentialSecretName(ref, legacyImagePullSecret, modelURI) {
			return true
		}
		return isOCIModel(modelURI) && name == effectiveRegistrySecret(ref, legacyImagePullSecret, modelURI)
	default:
		return false
	}
}
