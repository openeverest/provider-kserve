package provider

import (
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	policyv1 "k8s.io/api/policy/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/utils/ptr"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func TestReconcileDisruptionBudget(t *testing.T) {
	t.Parallel()
	cl := fake.NewClientBuilder().WithScheme(testScheme(t)).Build()
	instance := llmContext(t, ptr.To(int32(2)), components.VllmCustomSpec{}, llm.LlmTopologyParameters{}).Instance()
	instance.UID = types.UID("uid-1")
	c := controller.NewContext(t.Context(), cl, instance, common.ProviderName)

	require.NoError(t, reconcileDisruptionBudget(c, common.ComponentLlmEngine,
		&components.DisruptionBudgetSpec{MinAvailable: 2}))
	got := &policyv1.PodDisruptionBudget{}
	key := types.NamespacedName{Namespace: "ns", Name: disruptionBudgetName("llama", common.ComponentLlmEngine)}
	require.NoError(t, cl.Get(t.Context(), key, got))
	require.NotNil(t, got.Spec.MinAvailable)
	assert.Equal(t, int32(2), got.Spec.MinAvailable.IntVal)
	assert.Equal(t, c.PodLabels(common.ComponentLlmEngine), got.Spec.Selector.MatchLabels)

	require.NoError(t, reconcileDisruptionBudget(c, common.ComponentLlmEngine, nil))
	err := cl.Get(t.Context(), key, &policyv1.PodDisruptionBudget{})
	assert.True(t, apierrors.IsNotFound(err))
}

func TestValidateDisruptionBudget(t *testing.T) {
	t.Parallel()
	assert.Empty(t, validateDisruptionBudget(&components.DisruptionBudgetSpec{MinAvailable: 1}, 2,
		llmEnginePath.Child("parameters", "disruptionBudget")))
	errs := validateDisruptionBudget(&components.DisruptionBudgetSpec{MinAvailable: 3}, 2,
		llmEnginePath.Child("parameters", "disruptionBudget"))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Detail, "desired pod count 2")
}
