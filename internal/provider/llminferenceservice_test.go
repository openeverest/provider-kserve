package provider

import (
	"context"
	"encoding/json"
	"maps"
	"slices"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"k8s.io/utils/ptr"
	"knative.dev/pkg/apis"
	duckv1 "knative.dev/pkg/apis/duck/v1"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	kservev1alpha2 "github.com/kserve/kserve/pkg/apis/serving/v1alpha2"

	commonv1alpha1 "github.com/openeverest/openeverest/api/v2/common/v1alpha1"
	"github.com/openeverest/openeverest/api/v2/contract"
	corev1alpha1 "github.com/openeverest/openeverest/api/v2/core/v1alpha1"
	"github.com/openeverest/openeverest/provider-runtime/v2/controller"

	"github.com/openeverest/provider-kserve/definition/components"
	"github.com/openeverest/provider-kserve/definition/topologies/llm"
	"github.com/openeverest/provider-kserve/internal/common"
)

func loraCatalogEnv(t *testing.T) {
	t.Helper()
	t.Setenv("LORA_ADAPTER_CATALOG", `[{"label":"SQL","name":"sql-lora","uri":"hf://org/sql"},{"label":"Code","name":"code-style","uri":"s3://bucket/code"}]`)
	common.ResetLoRACatalogForTest()
}

func TestBuildModelLoRA(t *testing.T) {
	t.Run("nil when unset", func(t *testing.T) {
		got, err := buildModelLoRA(components.VllmCustomSpec{})
		if err != nil {
			t.Fatal(err)
		}
		if got != nil {
			t.Fatalf("buildModelLoRA() = %#v, want nil", got)
		}
	})

	t.Run("maps adapters and tuning", func(t *testing.T) {
		got, err := buildModelLoRA(components.VllmCustomSpec{
			LoRA: &components.LoRASpec{
				MaxRank:        ptr.To(int32(32)),
				MaxAdapters:    ptr.To(int32(4)),
				MaxCpuAdapters: ptr.To(int32(8)),
				Adapters: []components.LoRAAdapterSpec{
					{Name: "ft-v1", URI: "hf://org/adapter-v1"},
					{Name: "ft-v2", URI: "s3://bucket/adapters/v2"},
				},
			},
		})
		if err != nil {
			t.Fatal(err)
		}
		if got == nil {
			t.Fatal("expected non-nil LoRA spec")
		}
		if len(got.Adapters) != 2 {
			t.Fatalf("adapters = %d, want 2", len(got.Adapters))
		}
		if got.MaxRank == nil || *got.MaxRank != 32 {
			t.Fatalf("maxRank = %v, want 32", got.MaxRank)
		}
		if *got.Adapters[0].Name != "ft-v1" || got.Adapters[0].URI.String() != "hf://org/adapter-v1" {
			t.Fatalf("adapter[0] = %+v", got.Adapters[0])
		}
	})

	t.Run("maps catalog slots when deployment enabled", func(t *testing.T) {
		loraCatalogEnv(t)
		got, err := buildModelLoRA(components.VllmCustomSpec{
			LoraDeployment: components.LoraDeploymentEnabled,
			LoraSlot1:      "sql-lora",
			LoraSlot2:      "code-style",
		})
		if err != nil {
			t.Fatal(err)
		}
		if got == nil || len(got.Adapters) != 2 {
			t.Fatalf("adapters = %d, want 2", len(got.Adapters))
		}
		if *got.Adapters[0].Name != "sql-lora" || got.Adapters[0].URI.String() != "hf://org/sql" {
			t.Fatalf("adapter[0] = %+v", got.Adapters[0])
		}
		if *got.Adapters[1].Name != "code-style" || got.Adapters[1].URI.String() != "s3://bucket/code" {
			t.Fatalf("adapter[1] = %+v", got.Adapters[1])
		}
	})
}

func TestValidateLoRAParams(t *testing.T) {
	base := components.VllmCustomSpec{
		ModelURI:  "hf://org/base",
		ModelName: "base-model",
	}

	t.Run("duplicate adapter names", func(t *testing.T) {
		err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI: base.ModelURI,
			LoRA: &components.LoRASpec{
				Adapters: []components.LoRAAdapterSpec{
					{Name: "dup", URI: "hf://org/a"},
					{Name: "dup", URI: "hf://org/b"},
				},
			},
		}, field.NewPath("parameters")).ToAggregate()
		if err == nil {
			t.Fatal("expected error for duplicate adapter name")
		}
	})

	t.Run("adapter name matches base model", func(t *testing.T) {
		err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI:  base.ModelURI,
			ModelName: "base-model",
			LoRA: &components.LoRASpec{
				Adapters: []components.LoRAAdapterSpec{
					{Name: "base-model", URI: "hf://org/a"},
				},
			},
		}, field.NewPath("parameters")).ToAggregate()
		if err == nil {
			t.Fatal("expected error when adapter name equals base model name")
		}
	})

	t.Run("hf adapter with storage initializer disabled", func(t *testing.T) {
		err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI:                  base.ModelURI,
			DisableStorageInitializer: ptr.To(true),
			LoRA: &components.LoRASpec{
				Adapters: []components.LoRAAdapterSpec{
					{Name: "ft", URI: "hf://org/a"},
				},
			},
		}, field.NewPath("parameters")).ToAggregate()
		if err == nil {
			t.Fatal("expected error when hf adapter needs storage initializer")
		}
	})

	t.Run("valid", func(t *testing.T) {
		if err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI: base.ModelURI,
			LoRA: &components.LoRASpec{
				Adapters: []components.LoRAAdapterSpec{
					{Name: "ft-v1", URI: "hf://org/a"},
				},
			},
		}, field.NewPath("parameters")).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("enabled deployment requires slot", func(t *testing.T) {
		loraCatalogEnv(t)
		err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI:       base.ModelURI,
			LoraDeployment: components.LoraDeploymentEnabled,
		}, field.NewPath("parameters")).ToAggregate()
		if err == nil {
			t.Fatal("expected error when enabled with no slots")
		}
	})

	t.Run("unknown catalog adapter in slot", func(t *testing.T) {
		loraCatalogEnv(t)
		err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI:       base.ModelURI,
			LoraDeployment: components.LoraDeploymentEnabled,
			LoraSlot1:      "missing",
		}, field.NewPath("parameters")).ToAggregate()
		if err == nil {
			t.Fatal("expected error for unknown catalog adapter")
		}
	})

	t.Run("duplicate slots", func(t *testing.T) {
		loraCatalogEnv(t)
		err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI:       base.ModelURI,
			LoraDeployment: components.LoraDeploymentEnabled,
			LoraSlot1:      "sql-lora",
			LoraSlot2:      "sql-lora",
		}, field.NewPath("parameters")).ToAggregate()
		if err == nil {
			t.Fatal("expected error for duplicate slot selection")
		}
	})

	t.Run("valid catalog slots", func(t *testing.T) {
		loraCatalogEnv(t)
		if err := validateLoRAParams("inst", components.VllmCustomSpec{
			ModelURI:       base.ModelURI,
			LoraDeployment: components.LoraDeploymentEnabled,
			LoraSlot1:      "sql-lora",
		}, field.NewPath("parameters")).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})
}

func rawJSON(t *testing.T, v any) *runtime.RawExtension {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return &runtime.RawExtension{Raw: b}
}

func llmContext(t *testing.T, replicas *int32, params components.VllmCustomSpec, topo llm.LlmTopologyParameters) *controller.Context {
	t.Helper()
	if params.ModelURI == "" {
		params.ModelURI = "hf://org/model"
	}
	inst := &corev1alpha1.Instance{
		ObjectMeta: metav1.ObjectMeta{Name: "llama", Namespace: "ns"},
		Spec: corev1alpha1.InstanceSpec{
			Topology: &corev1alpha1.TopologySpec{
				Type:       common.TopologyLLM,
				Parameters: rawJSON(t, topo),
			},
			Components: map[string]corev1alpha1.ComponentSpec{
				common.ComponentLlmEngine: {
					Type:       common.ComponentTypeVllm,
					Replicas:   replicas,
					Parameters: rawJSON(t, params),
				},
			},
		},
	}
	return controller.NewContext(context.Background(), nil, inst, common.ProviderName)
}

func TestValidateWorkloadScaling(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name    string
		s       workloadScaling
		wantErr bool
	}{
		{name: "unset", s: workloadScaling{}},
		{name: "max only", s: workloadScaling{max: ptr.To(int32(4))}},
		{name: "min and max", s: workloadScaling{min: ptr.To(int32(1)), max: ptr.To(int32(4))}},
		{name: "missing max", s: workloadScaling{min: ptr.To(int32(1))}, wantErr: true},
		{name: "min zero", s: workloadScaling{min: ptr.To(int32(0)), max: ptr.To(int32(4))}, wantErr: true},
		{name: "min exceeds max", s: workloadScaling{min: ptr.To(int32(8)), max: ptr.To(int32(4))}, wantErr: true},
		{name: "bad actuator", s: workloadScaling{max: ptr.To(int32(4)), actuator: "knative"}, wantErr: true},
		{name: "hpa", s: workloadScaling{max: ptr.To(int32(4)), actuator: components.ScalingActuatorHPA}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateWorkloadScaling(tc.s, field.NewPath("minReplicas"), field.NewPath("maxReplicas"), field.NewPath("scalingActuator")).ToAggregate()
			if tc.wantErr != (err != nil) {
				t.Fatalf("validateWorkloadScaling() error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestBuildScalingSpec(t *testing.T) {
	t.Parallel()

	if got := buildScalingSpec(workloadScaling{}); got != nil {
		t.Fatalf("unset = %#v, want nil", got)
	}

	keda := buildScalingSpec(workloadScaling{min: ptr.To(int32(1)), max: ptr.To(int32(4))})
	if keda == nil || keda.MaxReplicas != 4 || keda.MinReplicas == nil || *keda.MinReplicas != 1 {
		t.Fatalf("keda bounds = %#v", keda)
	}
	if keda.WVA == nil || keda.WVA.KEDA == nil || keda.WVA.HPA != nil {
		t.Fatalf("default actuator should be keda: %#v", keda.WVA)
	}

	hpa := buildScalingSpec(workloadScaling{max: ptr.To(int32(2)), actuator: "HPA"})
	if hpa == nil || hpa.WVA == nil || hpa.WVA.HPA == nil || hpa.WVA.KEDA != nil {
		t.Fatalf("hpa actuator = %#v", hpa)
	}
}

func TestBuildLLMInferenceServiceScaling(t *testing.T) {
	t.Parallel()

	t.Run("static replicas", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, ptr.To(int32(2)), components.VllmCustomSpec{}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Replicas == nil || *got.Spec.Replicas != 2 {
			t.Fatalf("replicas = %v, want 2", got.Spec.Replicas)
		}
		if got.Spec.Scaling != nil {
			t.Fatalf("scaling = %#v, want nil", got.Spec.Scaling)
		}
	})

	t.Run("scaling wins over replicas", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, ptr.To(int32(2)), components.VllmCustomSpec{
			MaxReplicas: ptr.To(int32(8)),
			MinReplicas: ptr.To(int32(1)),
		}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Replicas != nil {
			t.Fatalf("replicas = %v, want nil when scaling is set", got.Spec.Replicas)
		}
		if got.Spec.Scaling == nil || got.Spec.Scaling.MaxReplicas != 8 || got.Spec.Scaling.WVA == nil || got.Spec.Scaling.WVA.KEDA == nil {
			t.Fatalf("scaling = %#v", got.Spec.Scaling)
		}
	})

	t.Run("prefill scaling", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{
			EnablePrefill:      true,
			PrefillReplicas:    ptr.To(int32(3)),
			PrefillMaxReplicas: ptr.To(int32(6)),
			PrefillMinReplicas: ptr.To(int32(2)),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Prefill == nil || got.Spec.Prefill.Replicas != nil {
			t.Fatalf("prefill replicas should be omitted: %#v", got.Spec.Prefill)
		}
		if got.Spec.Prefill.Scaling == nil || got.Spec.Prefill.Scaling.MaxReplicas != 6 {
			t.Fatalf("prefill scaling = %#v", got.Spec.Prefill.Scaling)
		}
	})
}

func TestBuildLLMInferenceServicePodLabels(t *testing.T) {
	t.Parallel()
	c := llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{EnablePrefill: true})
	got, err := buildLLMInferenceService(c)
	if err != nil {
		t.Fatal(err)
	}

	want := map[string]string{
		contract.ProviderLabel:    common.ProviderName,
		controller.InstanceLabel:  "llama",
		controller.ComponentLabel: common.ComponentLlmEngine,
	}
	if !maps.Equal(got.Spec.Labels, want) {
		t.Fatalf("decode pod labels = %v, want %v", got.Spec.Labels, want)
	}
	if got.Spec.Prefill == nil || !maps.Equal(got.Spec.Prefill.Labels, want) {
		t.Fatalf("prefill pod labels = %#v, want %v", got.Spec.Prefill, want)
	}
	if !slices.Equal(c.LabelledComponents(), []string{common.ComponentLlmEngine}) {
		t.Fatalf("labelled components = %v, want [%s]", c.LabelledComponents(), common.ComponentLlmEngine)
	}
}

func TestValidateLLMScaling(t *testing.T) {
	t.Parallel()

	t.Run("valid decode scaling", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			MaxReplicas: ptr.To(int32(4)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	// The UI always sends a replica count; autoscaling ignores it.
	t.Run("decode replicas with scaling are accepted", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, ptr.To(int32(2)), components.VllmCustomSpec{
			MaxReplicas: ptr.To(int32(4)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("prefill replicas with scaling are accepted", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{
			EnablePrefill:      true,
			PrefillReplicas:    ptr.To(int32(3)),
			PrefillMaxReplicas: ptr.To(int32(6)),
		}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("prefill scaling without enablePrefill", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{
			PrefillMaxReplicas: ptr.To(int32(4)),
		}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("actuator mismatch", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			MaxReplicas:     ptr.To(int32(4)),
			ScalingActuator: components.ScalingActuatorHPA,
		}, llm.LlmTopologyParameters{
			EnablePrefill:          true,
			PrefillMaxReplicas:     ptr.To(int32(4)),
			PrefillScalingActuator: components.ScalingActuatorKEDA,
		}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected actuator mismatch error")
		}
	})
}

func llmContextWithResources(t *testing.T, replicas *int32, res *corev1.ResourceRequirements, params components.VllmCustomSpec, topo llm.LlmTopologyParameters) *controller.Context {
	t.Helper()
	c := llmContext(t, replicas, params, topo)
	comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
	comp.Resources = res
	c.Instance().Spec.Components[common.ComponentLlmEngine] = comp
	return c
}

func gpuResources(n string) *corev1.ResourceRequirements {
	return &corev1.ResourceRequirements{
		Limits: corev1.ResourceList{nvidiaGPUResource: resource.MustParse(n)},
	}
}

func TestValidateWorkerGroup(t *testing.T) {
	t.Parallel()
	cases := []struct {
		name         string
		count        *int32
		pp           *int32
		resourcesSet bool
		wantErr      bool
	}{
		{name: "unset"},
		{name: "valid", count: ptr.To(int32(1)), pp: ptr.To(int32(2))},
		{name: "resources without count", resourcesSet: true, wantErr: true},
		{name: "missing pp", count: ptr.To(int32(1)), wantErr: true},
		{name: "mismatch", count: ptr.To(int32(1)), pp: ptr.To(int32(4)), wantErr: true},
		{name: "zero count", count: ptr.To(int32(0)), pp: ptr.To(int32(1)), wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := validateWorkerGroup(tc.count, tc.pp, tc.resourcesSet, field.NewPath("workerCount"), field.NewPath("pipelineParallelSize"), field.NewPath("workerResources")).ToAggregate()
			if tc.wantErr != (err != nil) {
				t.Fatalf("error = %v, wantErr %v", err, tc.wantErr)
			}
		})
	}
}

func TestValidateTensorGPU(t *testing.T) {
	t.Parallel()
	if err := validateTensorGPU(nil, ptr.To(int32(8)), false, field.NewPath("res")).ToAggregate(); err != nil {
		t.Fatal(err)
	}
	if err := validateTensorGPU(gpuResources("8"), ptr.To(int32(8)), false, field.NewPath("res")).ToAggregate(); err != nil {
		t.Fatal(err)
	}
	if err := validateTensorGPU(gpuResources("1"), ptr.To(int32(8)), false, field.NewPath("res")).ToAggregate(); err == nil {
		t.Fatal("expected GPU < TP error")
	}
	if err := validateTensorGPU(gpuResources("1"), ptr.To(int32(8)), true, field.NewPath("res")).ToAggregate(); err != nil {
		t.Fatal(err)
	}
	// Limits govern scheduling; requests-only GPU is not compared to tensorParallelSize.
	if err := validateTensorGPU(&corev1.ResourceRequirements{
		Requests: corev1.ResourceList{nvidiaGPUResource: resource.MustParse("1")},
	}, ptr.To(int32(8)), false, field.NewPath("res")).ToAggregate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateLLMWorkers(t *testing.T) {
	t.Parallel()

	t.Run("valid decode workers", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			WorkerCount:          ptr.To(int32(1)),
			PipelineParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("pp alone ok", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			PipelineParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("gpu vs tp", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContextWithResources(t, nil, gpuResources("1"), components.VllmCustomSpec{
			TensorParallelSize: ptr.To(int32(8)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected GPU/TP error")
		}
	})

	t.Run("prefill workers need enablePrefill", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{
			PrefillWorkerCount:          ptr.To(int32(1)),
			PrefillPipelineParallelSize: ptr.To(int32(2)),
		}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected error")
		}
	})

	t.Run("prefill PP-only without enablePrefill is ignored", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{
			PrefillPipelineParallelSize: ptr.To(int32(2)),
		}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("cpu profile skips GPU vs TP", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContextWithResources(t, nil, gpuResources("1"), components.VllmCustomSpec{
			ComputeProfile:     "cpu",
			TensorParallelSize: ptr.To(int32(8)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})

	t.Run("UI worker CPU keeps head GPU for TP check", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContextWithResources(t, nil, gpuResources("1"), components.VllmCustomSpec{
			TensorParallelSize:   ptr.To(int32(8)),
			WorkerCount:          ptr.To(int32(1)),
			PipelineParallelSize: ptr.To(int32(2)),
			WorkerResources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
			},
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected GPU/TP error on overlaid worker resources")
		}
	})
}

func TestBuildLLMInferenceServiceWorkers(t *testing.T) {
	t.Parallel()

	t.Run("pp alone does not set worker", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{
			PipelineParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Worker != nil {
			t.Fatalf("worker = %#v, want nil", got.Spec.Worker)
		}
	})

	t.Run("workerCount sets spec.worker and copies head resources", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContextWithResources(t, nil, gpuResources("2"), components.VllmCustomSpec{
			WorkerCount:          ptr.To(int32(1)),
			PipelineParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Worker == nil || len(got.Spec.Worker.Containers) != 1 {
			t.Fatalf("worker = %#v", got.Spec.Worker)
		}
		q := got.Spec.Worker.Containers[0].Resources.Limits[nvidiaGPUResource]
		if q.Value() != 2 {
			t.Fatalf("copied GPU = %s", q.String())
		}
	})

	t.Run("prefill workers", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContextWithResources(t, nil, gpuResources("2"), components.VllmCustomSpec{
			TensorParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{
			EnablePrefill:               true,
			PrefillWorkerCount:          ptr.To(int32(1)),
			PrefillPipelineParallelSize: ptr.To(int32(2)),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Prefill == nil || got.Spec.Prefill.Worker == nil {
			t.Fatalf("prefill.worker = %#v", got.Spec.Prefill)
		}
		if got.Spec.Prefill.Parallelism == nil || got.Spec.Prefill.Parallelism.Pipeline == nil || *got.Spec.Prefill.Parallelism.Pipeline != 2 {
			t.Fatalf("prefill parallelism = %#v", got.Spec.Prefill.Parallelism)
		}
		if got.Spec.Prefill.Parallelism.Tensor != nil {
			t.Fatal("prefill must not copy decode tensorParallelSize")
		}
		if got.Spec.Prefill.Template == nil || len(got.Spec.Prefill.Template.Containers) != 1 {
			t.Fatalf("prefill template = %#v", got.Spec.Prefill.Template)
		}
	})

	t.Run("worker overlay keeps head GPU", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContextWithResources(t, nil, gpuResources("2"), components.VllmCustomSpec{
			WorkerCount:          ptr.To(int32(1)),
			PipelineParallelSize: ptr.To(int32(2)),
			WorkerResources: &corev1.ResourceRequirements{
				Limits: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
			},
		}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		res := got.Spec.Worker.Containers[0].Resources
		gpu := res.Limits[nvidiaGPUResource]
		cpu := res.Limits[corev1.ResourceCPU]
		if gpu.Value() != 2 {
			t.Fatalf("GPU = %s, want 2 from head", gpu.String())
		}
		if cpu.Cmp(resource.MustParse("4")) != 0 {
			t.Fatalf("CPU = %s", cpu.String())
		}
	})
}

func TestBuildLLMInferenceServiceGPULibraryPath(t *testing.T) {
	t.Parallel()

	hasLibraryPath := func(c corev1.Container) bool {
		for _, e := range c.Env {
			if e.Name == "LIBRARY_PATH" && e.Value == "/usr/lib/x86_64-linux-gnu:/usr/local/cuda/lib64" {
				return true
			}
		}
		return false
	}

	t.Run("gpu decode sets LIBRARY_PATH", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Template == nil || len(got.Spec.Template.Containers) != 1 {
			t.Fatalf("template = %#v", got.Spec.Template)
		}
		if !hasLibraryPath(got.Spec.Template.Containers[0]) {
			t.Fatalf("gpu main missing LIBRARY_PATH: %#v", got.Spec.Template.Containers[0].Env)
		}
	})

	t.Run("cpu profile omits LIBRARY_PATH", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{
			ComputeProfile: "cpu",
		}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Template != nil {
			for _, c := range got.Spec.Template.Containers {
				if hasLibraryPath(c) {
					t.Fatalf("cpu profile should not set LIBRARY_PATH: %#v", c.Env)
				}
			}
		}
	})

	t.Run("gpu worker and prefill set LIBRARY_PATH", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContextWithResources(t, nil, gpuResources("2"), components.VllmCustomSpec{
			WorkerCount:          ptr.To(int32(1)),
			PipelineParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{
			EnablePrefill:               true,
			PrefillWorkerCount:          ptr.To(int32(1)),
			PrefillPipelineParallelSize: ptr.To(int32(2)),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Worker == nil || !hasLibraryPath(got.Spec.Worker.Containers[0]) {
			t.Fatalf("worker missing LIBRARY_PATH: %#v", got.Spec.Worker)
		}
		if got.Spec.Prefill == nil || got.Spec.Prefill.Template == nil || !hasLibraryPath(got.Spec.Prefill.Template.Containers[0]) {
			t.Fatalf("prefill main missing LIBRARY_PATH: %#v", got.Spec.Prefill)
		}
		if got.Spec.Prefill.Worker == nil || !hasLibraryPath(got.Spec.Prefill.Worker.Containers[0]) {
			t.Fatalf("prefill worker missing LIBRARY_PATH: %#v", got.Spec.Prefill.Worker)
		}
	})
}

func TestBuildLLMInferenceServiceScheduling(t *testing.T) {
	t.Parallel()
	gpuTaint := corev1.Toleration{Key: "nvidia.com/gpu", Operator: corev1.TolerationOpExists, Effect: corev1.TaintEffectNoSchedule}
	userToleration := corev1.Toleration{Key: "dedicated", Operator: corev1.TolerationOpEqual, Value: "llm", Effect: corev1.TaintEffectNoSchedule}
	nodeSelector := map[string]string{"pool": "gpu"}
	withPolicy := func(c *controller.Context, policy *commonv1alpha1.SchedulingPolicy) *controller.Context {
		comp := c.Instance().Spec.Components[common.ComponentLlmEngine]
		comp.SchedulingPolicy = policy
		c.Instance().Spec.Components[common.ComponentLlmEngine] = comp
		return c
	}
	allPods := func(got *kservev1alpha2.LLMInferenceService) map[string]*corev1.PodSpec {
		pods := map[string]*corev1.PodSpec{"template": got.Spec.Template, "worker": got.Spec.Worker}
		if got.Spec.Prefill != nil {
			pods["prefill"] = got.Spec.Prefill.Template
			pods["prefill worker"] = got.Spec.Prefill.Worker
		}
		return pods
	}
	multiNode := components.VllmCustomSpec{WorkerCount: ptr.To(int32(1)), PipelineParallelSize: ptr.To(int32(2))}
	prefillWorkers := llm.LlmTopologyParameters{EnablePrefill: true, PrefillWorkerCount: ptr.To(int32(1)), PrefillPipelineParallelSize: ptr.To(int32(2))}

	t.Run("GPU pods tolerate the GPU taint", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, multiNode, prefillWorkers))
		if err != nil {
			t.Fatal(err)
		}
		for name, pod := range allPods(got) {
			if pod == nil || !slices.Equal(pod.Tolerations, []corev1.Toleration{gpuTaint}) {
				t.Fatalf("%s tolerations = %#v, want [%v]", name, pod, gpuTaint)
			}
		}
	})

	t.Run("CPU profile adds no GPU toleration", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{ComputeProfile: "cpu"}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Template != nil && len(got.Spec.Template.Tolerations) > 0 {
			t.Fatalf("tolerations = %#v, want none", got.Spec.Template.Tolerations)
		}
	})

	t.Run("schedulingPolicy reaches every pod and keeps user tolerations", func(t *testing.T) {
		t.Parallel()
		affinity := &corev1.Affinity{NodeAffinity: &corev1.NodeAffinity{
			RequiredDuringSchedulingIgnoredDuringExecution: &corev1.NodeSelector{NodeSelectorTerms: []corev1.NodeSelectorTerm{{
				MatchExpressions: []corev1.NodeSelectorRequirement{{Key: "gpu", Operator: corev1.NodeSelectorOpExists}},
			}}},
		}}
		c := withPolicy(llmContext(t, nil, multiNode, prefillWorkers), &commonv1alpha1.SchedulingPolicy{
			SchedulerName: "custom",
			NodeSelector:  nodeSelector,
			Affinity:      affinity,
			Tolerations:   []corev1.Toleration{userToleration},
		})
		got, err := buildLLMInferenceService(c)
		if err != nil {
			t.Fatal(err)
		}
		for name, pod := range allPods(got) {
			if pod == nil {
				t.Fatalf("%s pod spec is nil", name)
			}
			if pod.SchedulerName != "custom" || !maps.Equal(pod.NodeSelector, nodeSelector) || pod.Affinity != affinity {
				t.Fatalf("%s placement = scheduler %q, nodeSelector %v, affinity %v", name, pod.SchedulerName, pod.NodeSelector, pod.Affinity)
			}
			if !slices.Equal(pod.Tolerations, []corev1.Toleration{userToleration, gpuTaint}) {
				t.Fatalf("%s tolerations = %#v", name, pod.Tolerations)
			}
		}
	})

	t.Run("CPU profile honours schedulingPolicy", func(t *testing.T) {
		t.Parallel()
		c := withPolicy(llmContext(t, nil, components.VllmCustomSpec{ComputeProfile: "cpu"}, llm.LlmTopologyParameters{}),
			&commonv1alpha1.SchedulingPolicy{NodeSelector: nodeSelector})
		got, err := buildLLMInferenceService(c)
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Template == nil || !maps.Equal(got.Spec.Template.NodeSelector, nodeSelector) || len(got.Spec.Template.Tolerations) > 0 {
			t.Fatalf("template = %#v", got.Spec.Template)
		}
	})
}

func TestBuildLLMInferenceServiceGPUCount(t *testing.T) {
	t.Parallel()

	gpuLimit := func(c corev1.Container) int64 {
		q := c.Resources.Limits[nvidiaGPUResource]
		return q.Value()
	}

	t.Run("gpu profile defaults to 1 gpu", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Template == nil || gpuLimit(got.Spec.Template.Containers[0]) != 1 {
			t.Fatalf("main gpu = %#v, want 1", got.Spec.Template)
		}
	})

	t.Run("gpuCount sets head, worker and prefill", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{
			GpuCount:             ptr.To(int32(4)),
			WorkerCount:          ptr.To(int32(1)),
			PipelineParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{
			EnablePrefill:               true,
			PrefillWorkerCount:          ptr.To(int32(1)),
			PrefillPipelineParallelSize: ptr.To(int32(2)),
		}))
		if err != nil {
			t.Fatal(err)
		}
		if gpuLimit(got.Spec.Template.Containers[0]) != 4 {
			t.Fatalf("head gpu = %d, want 4", gpuLimit(got.Spec.Template.Containers[0]))
		}
		if got.Spec.Worker == nil || gpuLimit(got.Spec.Worker.Containers[0]) != 4 {
			t.Fatalf("worker gpu = %#v, want 4", got.Spec.Worker)
		}
		if got.Spec.Prefill == nil || got.Spec.Prefill.Template == nil || gpuLimit(got.Spec.Prefill.Template.Containers[0]) != 4 {
			t.Fatalf("prefill gpu = %#v, want 4", got.Spec.Prefill)
		}
		if got.Spec.Prefill.Worker == nil || gpuLimit(got.Spec.Prefill.Worker.Containers[0]) != 4 {
			t.Fatalf("prefill worker gpu = %#v, want 4", got.Spec.Prefill.Worker)
		}
	})

	t.Run("cpu profile sets no gpu", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{
			ComputeProfile: "cpu",
		}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.Template != nil {
			for _, container := range got.Spec.Template.Containers {
				if _, ok := container.Resources.Limits[nvidiaGPUResource]; ok {
					t.Fatal("cpu profile must not request a GPU")
				}
			}
		}
	})
}

func TestValidateLLMGpuCount(t *testing.T) {
	t.Parallel()

	t.Run("gpuCount on cpu profile errors", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			ComputeProfile: "cpu",
			GpuCount:       ptr.To(int32(1)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected error for gpuCount on cpu profile")
		}
	})

	t.Run("gpuCount below tensorParallelSize errors", func(t *testing.T) {
		t.Parallel()
		err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			GpuCount:           ptr.To(int32(1)),
			TensorParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate()
		if err == nil {
			t.Fatal("expected GPU/TP error")
		}
	})

	t.Run("gpuCount meets tensorParallelSize", func(t *testing.T) {
		t.Parallel()
		if err := validateLLM(llmContext(t, nil, components.VllmCustomSpec{
			GpuCount:           ptr.To(int32(2)),
			TensorParallelSize: ptr.To(int32(2)),
		}, llm.LlmTopologyParameters{}).Instance()).ToAggregate(); err != nil {
			t.Fatal(err)
		}
	})
}

func TestApplyStorageInitializerOverrides(t *testing.T) {
	t.Parallel()

	res := &corev1.ResourceRequirements{
		Limits: corev1.ResourceList{corev1.ResourceMemory: resource.MustParse("4Gi")},
	}
	storageInit := func(pod *corev1.PodSpec) *corev1.Container {
		if pod == nil {
			return nil
		}
		for i := range pod.InitContainers {
			if pod.InitContainers[i].Name == "storage-initializer" {
				return &pod.InitContainers[i]
			}
		}
		return nil
	}

	tests := []struct {
		name     string
		params   components.VllmCustomSpec
		res      *corev1.ResourceRequirements
		home     string
		prefill  bool
		wantInit bool
	}{
		{name: "home without resources", params: components.VllmCustomSpec{ModelURI: "hf://org/model"}, home: "/tmp", wantInit: true},
		{name: "hf model", params: components.VllmCustomSpec{ModelURI: "hf://org/model"}, res: res, wantInit: true},
		{name: "s3 model with prefill", params: components.VllmCustomSpec{ModelURI: "s3://bucket/model"}, res: res, prefill: true, wantInit: true},
		{name: "not configured", params: components.VllmCustomSpec{ModelURI: "hf://org/model"}, wantInit: true},
		{name: "pvc model", params: components.VllmCustomSpec{ModelURI: "pvc://claim/model"}, res: res},
		{name: "oci model", params: components.VllmCustomSpec{ModelURI: "oci://registry/model"}, res: res},
		{name: "storage initializer disabled", params: components.VllmCustomSpec{ModelURI: "hf://org/model", DisableStorageInitializer: ptr.To(true)}, res: res},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			spec := kservev1alpha2.LLMInferenceServiceSpec{}
			spec.Template = &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}
			spec.Worker = &corev1.PodSpec{Containers: []corev1.Container{{Name: "main"}}}
			if tt.prefill {
				spec.Prefill = &kservev1alpha2.WorkloadSpec{}
			}
			applyStorageInitializerOverrides(&spec, tt.params, tt.res, tt.home)

			pods := []*corev1.PodSpec{spec.Template, spec.Worker}
			if tt.prefill {
				pods = append(pods, spec.Prefill.Template)
			}
			for _, pod := range pods {
				got := storageInit(pod)
				if !tt.wantInit {
					if got != nil {
						t.Fatalf("unexpected storage-initializer override: %#v", got)
					}
					continue
				}
				if got == nil {
					t.Fatalf("missing storage-initializer override in %#v", pod)
				}
				wantEnv := []corev1.EnvVar{{Name: "HF_HUB_DISABLE_XET", Value: "1"}}
				if tt.home != "" {
					wantEnv = append(wantEnv, corev1.EnvVar{Name: "HOME", Value: tt.home})
				}
				if !slices.Equal(got.Env, wantEnv) {
					t.Fatalf("env = %v, want %v", got.Env, wantEnv)
				}
				if tt.res == nil {
					continue
				}
				if mem := got.Resources.Limits[corev1.ResourceMemory]; mem.Cmp(resource.MustParse("4Gi")) != 0 {
					t.Fatalf("memory limit = %s, want 4Gi", mem.String())
				}
			}
		})
	}
}

func TestBuildLLMInferenceServiceRolloutStrategy(t *testing.T) {
	t.Parallel()

	noSurge := func(t *testing.T, rs *kservev1alpha2.RolloutStrategy) {
		t.Helper()
		if rs == nil || rs.MaxSurge == nil || rs.MaxSurge.IntValue() != 0 ||
			rs.MaxUnavailable == nil || rs.MaxUnavailable.IntValue() != 1 {
			t.Fatalf("rolloutStrategy = %#v, want maxSurge 0, maxUnavailable 1", rs)
		}
	}

	t.Run("gpu decode and prefill never surge", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{EnablePrefill: true}))
		if err != nil {
			t.Fatal(err)
		}
		noSurge(t, got.Spec.RolloutStrategy)
		noSurge(t, got.Spec.Prefill.RolloutStrategy)
	})

	t.Run("cpu profile keeps Kubernetes warm-surge default", func(t *testing.T) {
		t.Parallel()
		got, err := buildLLMInferenceService(llmContext(t, nil, components.VllmCustomSpec{ComputeProfile: "cpu"}, llm.LlmTopologyParameters{}))
		if err != nil {
			t.Fatal(err)
		}
		if got.Spec.RolloutStrategy != nil {
			t.Fatalf("cpu rolloutStrategy = %#v, want nil", got.Spec.RolloutStrategy)
		}
	})
}

func TestUnservedWorkload(t *testing.T) {
	t.Parallel()
	observed := func(kind, name string, ready *int32) *kservev1alpha2.ObservedWorkloadStatus {
		return &kservev1alpha2.ObservedWorkloadStatus{
			TypedLocalObjectReference: corev1.TypedLocalObjectReference{Kind: kind, Name: name},
			ReadyReplicas:             ready,
		}
	}
	tests := []struct {
		name string
		ws   *kservev1alpha2.WorkloadStatus
		want string
	}{
		{name: "no workload status trusts Ready", ws: nil, want: ""},
		{name: "primary has a ready pod", ws: &kservev1alpha2.WorkloadStatus{
			Primary: observed("Deployment", "m-kserve", ptr.To[int32](1)),
		}, want: ""},
		{name: "primary has no ready pod", ws: &kservev1alpha2.WorkloadStatus{
			Primary: observed("Deployment", "m-kserve", ptr.To[int32](0)),
		}, want: "Waiting for Deployment m-kserve to have a ready pod"},
		{name: "primary not observed yet", ws: &kservev1alpha2.WorkloadStatus{
			Primary: observed("LeaderWorkerSet", "m-kserve-mn", nil),
		}, want: "Waiting for LeaderWorkerSet m-kserve-mn to have a ready pod"},
		{name: "prefill has no ready pod", ws: &kservev1alpha2.WorkloadStatus{
			Primary: observed("Deployment", "m-kserve", ptr.To[int32](1)),
			Prefill: observed("Deployment", "m-kserve-prefill", ptr.To[int32](0)),
		}, want: "Waiting for Deployment m-kserve-prefill to have a ready pod"},
		{name: "scheduler is not a model workload", ws: &kservev1alpha2.WorkloadStatus{
			Primary:   observed("Deployment", "m-kserve", ptr.To[int32](1)),
			Scheduler: observed("Deployment", "m-kserve-router-scheduler", ptr.To[int32](0)),
		}, want: ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			t.Parallel()
			if got := unservedWorkload(tt.ws); got != tt.want {
				t.Fatalf("unservedWorkload() = %q, want %q", got, tt.want)
			}
		})
	}
}

func TestUnservedServingGroups(t *testing.T) {
	t.Parallel()
	observed := func(ready int32) *kservev1alpha2.ObservedWorkloadStatus {
		return &kservev1alpha2.ObservedWorkloadStatus{ReadyReplicas: ptr.To(ready)}
	}
	params := components.VllmCustomSpec{
		WorkerCount: ptr.To(int32(1)), PipelineParallelSize: ptr.To(int32(2)),
	}
	topo := llm.LlmTopologyParameters{
		EnablePrefill: true, PrefillWorkerCount: ptr.To(int32(2)),
	}
	c := llmContext(t, ptr.To(int32(2)), params, topo)
	status := &kservev1alpha2.WorkloadStatus{
		Primary: observed(1),
		Prefill: observed(0),
	}
	got := unservedServingGroups(status, c, params)
	assert.Contains(t, got, "primary serving group (head + 1 worker pods)")
	assert.Contains(t, got, "1 ready")

	status.Primary = observed(2)
	got = unservedServingGroups(status, c, params)
	assert.Contains(t, got, "prefill serving group (head + 2 worker pods)")
}

func TestValidateWorkerResourceParity(t *testing.T) {
	t.Parallel()
	res := &corev1.ResourceRequirements{
		Requests: corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("2")},
		Limits:   corev1.ResourceList{corev1.ResourceCPU: resource.MustParse("4")},
	}
	other := res.DeepCopy()
	other.Limits[corev1.ResourceCPU] = resource.MustParse("2")

	assert.Empty(t, validateWorkerResourceParity(res, res.DeepCopy(), llmEnginePath.Child("parameters", "workerResources")))
	errs := validateWorkerResourceParity(res, other, llmEnginePath.Child("parameters", "workerResources"))
	require.Len(t, errs, 1)
	assert.Contains(t, errs[0].Detail, "must match the head")
}

func TestStatusLLMPresetsNotCombined(t *testing.T) {
	cases := []struct {
		reason string
		want   controller.Problem
	}{
		{"ConfigNotFound", controller.Problem{Reason: "ConfigNotFound", Message: "msg"}},
		{"LoRAMountPathCollision", controller.Problem{Reason: "LoRAMountPathCollision", Message: "msg", Terminal: true}},
		{"", controller.Problem{Reason: "PresetsNotCombined", Message: "msg"}},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			llmisvc := &kservev1alpha2.LLMInferenceService{ObjectMeta: metav1.ObjectMeta{Name: "llama", Namespace: "ns"}}
			llmisvc.Status.Conditions = duckv1.Conditions{
				{Type: kservev1alpha2.PresetsCombined, Status: corev1.ConditionFalse, Reason: tc.reason, Message: "msg"},
				{Type: apis.ConditionReady, Status: corev1.ConditionFalse},
			}
			scheme := testScheme(t)
			if err := kservev1alpha2.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			cl := fake.NewClientBuilder().WithScheme(scheme).WithObjects(llmisvc).WithStatusSubresource(llmisvc).Build()
			c := llmContext(t, nil, components.VllmCustomSpec{}, llm.LlmTopologyParameters{})
			c = controller.NewContext(context.Background(), cl, c.Instance(), common.ProviderName)

			got, err := (&Provider{}).statusLLM(c)
			if err != nil {
				t.Fatal(err)
			}
			if got.Converged || len(got.Problems) != 1 || got.Problems[0] != tc.want {
				t.Fatalf("status = %+v, want problem %+v", got, tc.want)
			}
		})
	}
}
