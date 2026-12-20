package provider

import (
	"fmt"
	"strings"

	policyv1 "k8s.io/api/policy/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/validation/field"
	knativekmeta "knative.dev/pkg/kmeta"

	corev1alpha1 "github.com/openeverest/openeverest/v2/api/core/v1alpha1"
	"github.com/openeverest/openeverest/v2/provider-runtime/controller"

	"github.com/openeverest/provider-kserve/definition/components"
)

func validateDisruptionBudget(
	budget *components.DisruptionBudgetSpec,
	desired int32,
	path *field.Path,
) field.ErrorList {
	if budget == nil {
		return nil
	}
	min := budget.MinAvailable
	if min == 0 {
		min = 1
	}
	if min < 1 {
		return field.ErrorList{field.Invalid(path.Child("minAvailable"), min, "must be at least 1")}
	}
	if min > desired {
		return field.ErrorList{field.Invalid(path.Child("minAvailable"), min,
			fmt.Sprintf("must not exceed the desired pod count %d", desired))}
	}
	return nil
}

func disruptionBudgetMinAvailable(spec *components.DisruptionBudgetSpec) int32 {
	if spec == nil || spec.MinAvailable == 0 {
		return 1
	}
	return spec.MinAvailable
}

func disruptionBudgetName(instance, component string) string {
	return knativekmeta.ChildName(instance, "-"+strings.ToLower(component)+"-pdb")
}

func reconcileDisruptionBudget(
	c *controller.Context,
	component string,
	spec *components.DisruptionBudgetSpec,
) error {
	name := disruptionBudgetName(c.Name(), component)
	if spec == nil {
		return c.Delete(&policyv1.PodDisruptionBudget{ObjectMeta: c.ObjectMeta(name)})
	}
	min := intstr.FromInt32(disruptionBudgetMinAvailable(spec))
	return c.Apply(&policyv1.PodDisruptionBudget{
		ObjectMeta: c.ObjectMeta(name),
		Spec: policyv1.PodDisruptionBudgetSpec{
			MinAvailable: &min,
			Selector: &metav1.LabelSelector{
				MatchLabels: c.PodLabels(component),
			},
		},
	})
}

func desiredPredictorPodsForSpec(comp corev1alpha1.ComponentSpec, params components.ModelServerCustomSpec) int32 {
	if params.MinReplicas != nil {
		return *params.MinReplicas
	}
	if comp.Replicas != nil {
		return *comp.Replicas
	}
	return 1
}
