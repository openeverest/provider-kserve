package provider

import (
	"context"
	"fmt"
	"slices"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/handler"
	"sigs.k8s.io/controller-runtime/pkg/log"
	"sigs.k8s.io/controller-runtime/pkg/reconcile"

	"github.com/kserve/kserve/pkg/constants"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/internal/common"
)

func applyModelCacheMetadata(
	c *controller.Context,
	obj client.Object,
	ref *components.ModelCacheRef,
) error {
	if ref == nil {
		return nil
	}
	cache, err := getModelCache(c, ref)
	if err != nil {
		return err
	}
	sourceURI, nodeGroups, err := modelCacheSource(cache)
	if err != nil {
		return err
	}
	if len(nodeGroups) == 0 {
		return fmt.Errorf("cache %s has no node groups", cacheReferenceName(ref.Name, ref.Namespace))
	}

	labels := obj.GetLabels()
	if labels == nil {
		labels = map[string]string{}
	}
	labels[constants.LocalModelLabel] = ref.Name
	if ref.Namespace == "" {
		delete(labels, constants.LocalModelNamespaceLabel)
	} else {
		labels[constants.LocalModelNamespaceLabel] = ref.Namespace
	}
	obj.SetLabels(labels)

	annotations := obj.GetAnnotations()
	if annotations == nil {
		annotations = map[string]string{}
	}
	annotations[constants.LocalModelSourceUriAnnotationKey] = sourceURI
	annotations[constants.LocalModelPVCNameAnnotationKey] = ref.Name + "-" + nodeGroups[0]
	obj.SetAnnotations(annotations)
	return nil
}

func modelCacheStatus(c *controller.Context, ref *components.ModelCacheRef) (controller.Status, bool, error) {
	if ref == nil {
		return controller.Status{}, false, nil
	}
	cache, err := getModelCache(c, ref)
	if err != nil {
		if !apierrors.IsNotFound(err) {
			return controller.Status{}, false, err
		}
		name := cacheReferenceName(ref.Name, ref.Namespace)
		return controller.Progressing("Waiting for model cache "+name).
			WithProblem("ModelCacheUnavailable", fmt.Sprintf("Model cache %s is unavailable: %v", name, err)), true, nil
	}

	available, failed, total, nodeFound, err := cacheCopyStatus(cache)
	if err != nil {
		return controller.Status{}, false, fmt.Errorf("decoding model cache %s status: %w",
			cacheReferenceName(ref.Name, ref.Namespace), err)
	}
	name := cacheReferenceName(ref.Name, ref.Namespace)
	if available > 0 {
		return controller.Status{}, false, nil
	}
	if failed > 0 {
		return controller.Progressing(fmt.Sprintf("Waiting for model cache %s", name)).
			WithProblem("ModelCacheDownloadFailed",
				fmt.Sprintf("Model cache %s has no available copies; %d of %d downloads failed", name, failed, total)), true, nil
	}
	message := fmt.Sprintf("Waiting for model cache %s to become available", name)
	if nodeFound {
		message = fmt.Sprintf("Model cache %s has no downloaded copy yet (%d nodes expected)", name, total)
	}
	return controller.Progressing(message).
		WithOperation("ModelCache", "ModelCacheDownloading", message), true, nil
}

func cacheCopyStatus(cache *unstructured.Unstructured) (
	available, failed, total int64, nodeStatusFound bool, err error,
) {
	available, availableFound, err := unstructured.NestedInt64(cache.Object, "status", "copies", "available")
	if err != nil {
		return 0, 0, 0, false, err
	}
	failed, failedFound, err := unstructured.NestedInt64(cache.Object, "status", "copies", "failed")
	if err != nil {
		return 0, 0, 0, false, err
	}
	total, totalFound, err := unstructured.NestedInt64(cache.Object, "status", "copies", "total")
	if err != nil {
		return 0, 0, 0, false, err
	}
	nodeStatus, nodeStatusFound, err := unstructured.NestedMap(cache.Object, "status", "nodeStatus")
	if err != nil {
		return 0, 0, 0, false, err
	}
	if availableFound || failedFound || totalFound {
		return available, failed, total, nodeStatusFound, nil
	}

	for _, raw := range nodeStatus {
		status, ok := raw.(string)
		if !ok {
			return 0, 0, 0, nodeStatusFound, fmt.Errorf("node status %v is not a string", raw)
		}
		total++
		switch status {
		case "NodeDownloaded":
			available++
		case "NodeDownloadError":
			failed++
		}
	}
	return available, failed, total, nodeStatusFound, nil
}

func (p *Provider) SetClient(c client.Client) {
	p.client = c
}

func (p *Provider) enqueueModelCacheInstances() handler.MapFunc {
	return func(ctx context.Context, obj client.Object) []reconcile.Request {
		if p.client == nil {
			log.FromContext(ctx).Error(fmt.Errorf("provider client is not initialized"), "cannot enqueue model cache consumers")
			return nil
		}
		instances := &corev1alpha1.InstanceList{}
		if err := p.client.List(ctx, instances); err != nil {
			log.FromContext(ctx).Error(err, "cannot list Instances for model cache event",
				"cache", client.ObjectKeyFromObject(obj))
			return nil
		}
		var requests []reconcile.Request
		for i := range instances.Items {
			instance := &instances.Items[i]
			if instance.Spec.ProviderRef.Name != common.ProviderName {
				continue
			}
			if modelCacheEventMatches(instance, obj) {
				requests = append(requests, reconcile.Request{
					NamespacedName: client.ObjectKeyFromObject(instance),
				})
			}
		}
		return slices.Compact(requests)
	}
}

func modelCacheEventMatches(instance *corev1alpha1.Instance, cache client.Object) bool {
	var ref *components.ModelCacheRef
	switch instance.GetTopologyType() {
	case common.TopologyLLM:
		var params components.VllmCustomSpec
		decodeParameters(instance.Spec.Components[common.ComponentLlmEngine].Parameters, &params)
		ref = params.ModelCacheRef
	case common.TopologyPredictor:
		var params components.ModelServerCustomSpec
		decodeParameters(instance.Spec.Components[common.ComponentPredictor].Parameters, &params)
		ref = params.ModelCacheRef
	}
	if ref == nil || ref.Name != cache.GetName() {
		return false
	}
	return (ref.Namespace == "" && cache.GetNamespace() == "") ||
		(ref.Namespace == cache.GetNamespace())
}
