package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kserve/kserve/pkg/constants"
	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func TestApplyModelCacheMetadata(t *testing.T) {
	t.Parallel()
	ref := &components.ModelCacheRef{Name: "shared-model"}
	cache := modelCache(false, "", ref.Name, "hf://org/model")
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cache).Build()
	instance := llmContext(t, nil, components.VllmCustomSpec{
		ModelURI: "hf://org/model", ModelCacheRef: ref,
	}, llm.LlmTopologyParameters{}).Instance()
	c := controller.NewContext(t.Context(), cl, instance, common.ProviderName)
	obj := &unstructured.Unstructured{}
	obj.SetLabels(map[string]string{"keep": "yes"})

	require.NoError(t, applyModelCacheMetadata(c, obj, ref))
	assert.Equal(t, ref.Name, obj.GetLabels()[constants.LocalModelLabel])
	assert.Equal(t, "hf://org/model", obj.GetAnnotations()[constants.LocalModelSourceUriAnnotationKey])
	assert.Equal(t, "shared-model-default", obj.GetAnnotations()[constants.LocalModelPVCNameAnnotationKey])
	assert.Equal(t, "yes", obj.GetLabels()["keep"])
}

func TestBuildLLMInferenceServiceModelCache(t *testing.T) {
	t.Parallel()
	ref := &components.ModelCacheRef{Name: "shared-model"}
	cache := modelCache(false, "", ref.Name, "hf://org/model")
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cache).Build()
	base := llmContext(t, nil, components.VllmCustomSpec{
		ModelURI: "hf://org/model", ModelCacheRef: ref,
	}, llm.LlmTopologyParameters{}).Instance()
	c := controller.NewContext(t.Context(), cl, base, common.ProviderName)

	got, err := buildLLMInferenceService(c)
	require.NoError(t, err)
	assert.Equal(t, ref.Name, got.Labels[constants.LocalModelLabel])
	assert.Equal(t, "shared-model-default", got.Annotations[constants.LocalModelPVCNameAnnotationKey])
}

func TestModelCacheStatus(t *testing.T) {
	t.Parallel()
	tests := []struct {
		name      string
		copies    map[string]any
		nodeState map[string]any
		pending   bool
		reason    string
	}{
		{
			name:   "ready",
			copies: map[string]any{"available": int64(1), "failed": int64(0), "total": int64(1)},
		},
		{
			name:    "downloading",
			copies:  map[string]any{"available": int64(0), "failed": int64(0), "total": int64(2)},
			pending: true,
			reason:  "ModelCacheDownloading",
		},
		{
			name:    "failed",
			copies:  map[string]any{"available": int64(0), "failed": int64(2), "total": int64(2)},
			pending: true,
			reason:  "ModelCacheDownloadFailed",
		},
		{
			name:      "node status fallback",
			nodeState: map[string]any{"node-a": "NodeDownloadError"},
			pending:   true,
			reason:    "ModelCacheDownloadFailed",
		},
		{
			name:   "partial cache remains available",
			copies: map[string]any{"available": int64(1), "failed": int64(1), "total": int64(2)},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			cache := modelCache(false, "", "shared-model", "hf://org/model").(*unstructured.Unstructured)
			status := map[string]any{}
			if tt.copies != nil {
				status["copies"] = tt.copies
			}
			if tt.nodeState != nil {
				status["nodeStatus"] = tt.nodeState
			}
			cache.Object["status"] = status
			cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(cache).Build()
			instance := llmContext(t, nil, components.VllmCustomSpec{
				ModelURI:      "hf://org/model",
				ModelCacheRef: &components.ModelCacheRef{Name: "shared-model"},
			}, llm.LlmTopologyParameters{}).Instance()
			c := controller.NewContext(t.Context(), cl, instance, common.ProviderName)

			got, pending, err := modelCacheStatus(c, &components.ModelCacheRef{Name: "shared-model"})
			require.NoError(t, err)
			assert.Equal(t, tt.pending, pending)
			if tt.reason == "" {
				assert.Empty(t, got.Operations)
				assert.Empty(t, got.Problems)
				return
			}
			if len(got.Problems) > 0 {
				assert.Equal(t, tt.reason, got.Problems[0].Reason)
			} else {
				require.NotEmpty(t, got.Operations)
				assert.Equal(t, tt.reason, got.Operations[0].Reason)
			}
		})
	}
}

func TestEnqueueModelCacheInstances(t *testing.T) {
	t.Parallel()
	clusterRef := llmContext(t, nil, components.VllmCustomSpec{
		ModelURI:      "hf://org/model",
		ModelCacheRef: &components.ModelCacheRef{Name: "shared-model"},
	}, llm.LlmTopologyParameters{}).Instance()
	clusterRef.Name = "cluster-user"
	clusterRef.Spec.ProviderRef.Name = common.ProviderName
	namespaceRef := clusterRef.DeepCopy()
	namespaceRef.Name = "namespace-user"
	namespaceRef.Spec.Components[common.ComponentLlmEngine] = corev1alpha1.ComponentSpec{
		Type: common.ComponentTypeVllm,
		Parameters: rawJSON(t, components.VllmCustomSpec{
			ModelURI:      "hf://org/model",
			ModelCacheRef: &components.ModelCacheRef{Name: "private-model", Namespace: "ns"},
		}),
	}
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).WithObjects(clusterRef, namespaceRef).Build()
	p := &Provider{}
	p.SetClient(cl)

	requests := p.enqueueModelCacheInstances()(t.Context(), modelCache(false, "", "shared-model", "hf://org/model"))
	require.Len(t, requests, 1)
	assert.Equal(t, types.NamespacedName{Namespace: "ns", Name: "cluster-user"}, requests[0].NamespacedName)

	requests = p.enqueueModelCacheInstances()(t.Context(), modelCache(true, "ns", "private-model", "hf://org/model"))
	require.Len(t, requests, 1)
	assert.Equal(t, types.NamespacedName{Namespace: "ns", Name: "namespace-user"}, requests[0].NamespacedName)
}
