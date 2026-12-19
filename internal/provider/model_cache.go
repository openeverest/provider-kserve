package provider

import (
	"fmt"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
)

var (
	localModelCacheGVK = schema.GroupVersionKind{
		Group: "serving.kserve.io", Version: "v1alpha1", Kind: "LocalModelCache",
	}
	localModelNamespaceCacheGVK = schema.GroupVersionKind{
		Group: "serving.kserve.io", Version: "v1alpha1", Kind: "LocalModelNamespaceCache",
	}
)

func validateModelCache(
	c *controller.Context,
	path *field.Path,
	ref *components.ModelCacheRef,
	modelURI string,
) (field.ErrorList, error) {
	if ref == nil {
		return nil, nil
	}

	var errs field.ErrorList
	if msgs := validation.IsDNS1123Subdomain(ref.Name); len(msgs) > 0 {
		errs = append(errs, field.Invalid(path.Child("name"), ref.Name, strings.Join(msgs, "; ")))
	}
	if ref.Namespace != "" && ref.Namespace != c.Namespace() {
		errs = append(errs, field.Invalid(path.Child("namespace"), ref.Namespace, "must equal the Instance namespace"))
	}
	if ref.Namespace != "" {
		if msgs := validation.IsDNS1123Label(ref.Namespace); len(msgs) > 0 {
			errs = append(errs, field.Invalid(path.Child("namespace"), ref.Namespace, strings.Join(msgs, "; ")))
		}
	}
	if len(errs) > 0 || ref.Name == "" || modelURI == "" {
		return errs, nil
	}

	cache, err := getModelCache(c, ref)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return field.ErrorList{field.NotFound(path, cacheReferenceName(ref.Name, ref.Namespace))}, nil
		}
		return nil, err
	}
	sourceURI, nodeGroups, err := modelCacheSource(cache)
	if err != nil {
		return field.ErrorList{field.Invalid(path, ref.Name, err.Error())}, nil
	}
	if !matchesCacheURI(sourceURI, modelURI) {
		errs = append(errs, field.Invalid(path, ref.Name,
			fmt.Sprintf("cache source %q does not match model URI %q", sourceURI, modelURI)))
	}
	if len(nodeGroups) == 0 {
		errs = append(errs, field.Invalid(path, ref.Name, "cache has no node groups"))
	}
	if len(errs) > 0 {
		return errs, nil
	}

	selected, err := selectedModelCache(c, modelURI)
	if err != nil {
		return nil, err
	}
	if selected == nil {
		return field.ErrorList{field.Invalid(path, ref.Name, "KServe does not select this cache for the model URI")}, nil
	}
	if selected.name != ref.Name || selected.namespace != ref.Namespace {
		return field.ErrorList{field.Invalid(path, ref.Name,
			fmt.Sprintf("KServe selects %s instead; cache references must resolve unambiguously",
				cacheReferenceName(selected.name, selected.namespace)))}, nil
	}
	return nil, nil
}

func getModelCache(c *controller.Context, ref *components.ModelCacheRef) (*unstructured.Unstructured, error) {
	cache := &unstructured.Unstructured{}
	if ref.Namespace == "" {
		cache.SetGroupVersionKind(localModelCacheGVK)
		if err := c.Client().Get(c.Context(), client.ObjectKey{Name: ref.Name}, cache); err != nil {
			return nil, fmt.Errorf("getting LocalModelCache %q: %w", ref.Name, err)
		}
		return cache, nil
	}
	cache.SetGroupVersionKind(localModelNamespaceCacheGVK)
	key := client.ObjectKey{Namespace: ref.Namespace, Name: ref.Name}
	if err := c.Client().Get(c.Context(), key, cache); err != nil {
		return nil, fmt.Errorf("getting LocalModelNamespaceCache %q: %w", cacheReferenceName(ref.Name, ref.Namespace), err)
	}
	return cache, nil
}

func modelCacheSource(cache *unstructured.Unstructured) (string, []string, error) {
	sourceURI, found, err := unstructured.NestedString(cache.Object, "spec", "sourceModelUri")
	if err != nil {
		return "", nil, fmt.Errorf("decoding sourceModelUri: %w", err)
	}
	if !found || sourceURI == "" {
		return "", nil, fmt.Errorf("cache has no sourceModelUri")
	}
	nodeGroups, found, err := unstructured.NestedStringSlice(cache.Object, "spec", "nodeGroups")
	if err != nil {
		return "", nil, fmt.Errorf("decoding nodeGroups: %w", err)
	}
	if !found {
		return sourceURI, nil, nil
	}
	return sourceURI, nodeGroups, nil
}

type cacheSelection struct {
	name      string
	namespace string
}

// selectedModelCache mirrors KServe's cache selection order: namespace-scoped
// caches take precedence, then cluster-scoped caches, with the first match and
// the first node group selected when the workload has no node-group annotation.
func selectedModelCache(c *controller.Context, modelURI string) (*cacheSelection, error) {
	namespaceCaches := &unstructured.UnstructuredList{}
	namespaceCaches.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   localModelNamespaceCacheGVK.Group,
		Version: localModelNamespaceCacheGVK.Version,
		Kind:    "LocalModelNamespaceCacheList",
	})
	if err := c.Client().List(c.Context(), namespaceCaches, client.InNamespace(c.Namespace())); err != nil {
		return nil, fmt.Errorf("listing LocalModelNamespaceCaches: %w", err)
	}
	if selected := firstMatchingCache(namespaceCaches.Items, modelURI, true); selected != nil {
		return selected, nil
	}

	clusterCaches := &unstructured.UnstructuredList{}
	clusterCaches.SetGroupVersionKind(schema.GroupVersionKind{
		Group:   localModelCacheGVK.Group,
		Version: localModelCacheGVK.Version,
		Kind:    "LocalModelCacheList",
	})
	if err := c.Client().List(c.Context(), clusterCaches); err != nil {
		return nil, fmt.Errorf("listing LocalModelCaches: %w", err)
	}
	return firstMatchingCache(clusterCaches.Items, modelURI, false), nil
}

func firstMatchingCache(caches []unstructured.Unstructured, modelURI string, namespaced bool) *cacheSelection {
	for i := range caches {
		sourceURI, nodeGroups, err := modelCacheSource(&caches[i])
		if err != nil || len(nodeGroups) == 0 || !matchesCacheURI(sourceURI, modelURI) {
			continue
		}
		selected := &cacheSelection{name: caches[i].GetName()}
		if namespaced {
			selected.namespace = caches[i].GetNamespace()
		}
		return selected
	}
	return nil
}

func matchesCacheURI(sourceURI, modelURI string) bool {
	sourceURI = strings.TrimSuffix(sourceURI, "/")
	return modelURI == sourceURI || strings.HasPrefix(modelURI, sourceURI+"/")
}

func cacheReferenceName(name, namespace string) string {
	if namespace == "" {
		return name
	}
	return namespace + "/" + name
}
