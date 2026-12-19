package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func modelCache(namespaced bool, namespace, name, uri string) client.Object {
	obj := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "serving.kserve.io/v1alpha1",
		"kind":       "LocalModelCache",
		"metadata": map[string]any{
			"name": name,
		},
		"spec": map[string]any{
			"sourceModelUri": uri,
			"modelSize":      "1Gi",
			"nodeGroups":     []any{"default"},
		},
	}}
	if namespaced {
		obj.SetGroupVersionKind(localModelNamespaceCacheGVK)
		obj.SetNamespace(namespace)
	} else {
		obj.SetGroupVersionKind(localModelCacheGVK)
	}
	return obj
}

func TestValidateModelCache(t *testing.T) {
	t.Parallel()
	const uri = "hf://org/model"
	tests := []struct {
		name    string
		ref     *components.ModelCacheRef
		objects []client.Object
		want    string
	}{
		{
			name:    "cluster cache",
			ref:     &components.ModelCacheRef{Name: "shared-model"},
			objects: []client.Object{modelCache(false, "", "shared-model", uri)},
		},
		{
			name: "namespace cache",
			ref:  &components.ModelCacheRef{Name: "private-model", Namespace: "ns"},
			objects: []client.Object{
				modelCache(true, "ns", "private-model", uri),
			},
		},
		{
			name: "missing cache",
			ref:  &components.ModelCacheRef{Name: "missing"},
			want: "Not found",
		},
		{
			name:    "wrong model",
			ref:     &components.ModelCacheRef{Name: "other-model"},
			objects: []client.Object{modelCache(false, "", "other-model", "hf://org/other")},
			want:    "does not match model URI",
		},
		{
			name: "namespace cache in another namespace",
			ref:  &components.ModelCacheRef{Name: "model", Namespace: "other"},
			want: "must equal the Instance namespace",
		},
		{
			name: "namespace cache shadows requested cluster cache",
			ref:  &components.ModelCacheRef{Name: "cluster-model"},
			objects: []client.Object{
				modelCache(false, "", "cluster-model", uri),
				modelCache(true, "ns", "namespace-model", uri),
			},
			want: "KServe selects ns/namespace-model instead",
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(tt.objects...).Build()
			in := llmContext(t, nil, components.VllmCustomSpec{
				ModelURI: uri, ModelCacheRef: tt.ref,
			}, llm.LlmTopologyParameters{}).Instance()
			c := controller.NewContext(t.Context(), cl, in, common.ProviderName)

			errs, err := validateModelCache(
				c, llmEnginePath.Child("parameters", "modelCacheRef"), tt.ref, uri,
			)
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
