{{/*
KServe objects the bundled controllers' admission webhooks validate: the LLM
presets (LLMInferenceServiceConfig), the ClusterServingRuntimes and the
ClusterStorageContainer. They are not release templates: Helm resolves every
kind before running hooks, so with them in the release a first install fails
before the CRD hook can create their CRDs, and the webhooks are not serving yet
anyway. The kserve-objects hook Job applies this document once the KServe
controllers are up, on every install and upgrade.

The LLM presets and runtimes/storage container are vendored from KServe by
`make sync-kserve-objects`. KServe hardcodes the presets to the "kserve"
namespace; the llmisvc controller resolves presets from the instance namespace
or its own POD_NAMESPACE (the release namespace), so they are rewritten to the
release namespace. Their `{{ }}` markers are KServe controller templates, so
.Files.Get emits them unevaluated. worker-pipeline-parallel.yaml is maintained
here: KServe has no multi-node pipeline-parallel preset.

The CPU profile config (kserve-config-llm-cpu) layers a CPU-only vLLM image over
kserve-config-llm-template; the llm topology adds it to baseRefs for
computeProfile: cpu. Its name must match cpuProfileConfigName in
internal/provider/llminferenceservice.go. All configs use apiVersion
serving.kserve.io/v1alpha2 (the storage version), so no conversion webhook runs.
*/}}
{{- define "provider-kserve.kserveObjects" -}}
{{- $ns := printf "namespace: %s\n" .Release.Namespace }}
{{- if .Values.llmPresets.enabled }}
{{- /* Without --max-model-len, vLLM exits when the model's full context does not
fit in GPU memory; auto lowers it to what fits. It comes before
VLLM_ADDITIONAL_ARGS and the container args, so either can override it. */}}
{{- $args := "${VLLM_ADDITIONAL_ARGS} \\\n" }}
{{- $autoArgs := printf "--max-model-len=auto %s" $args }}
{{- /* The presets name llm-d-cuda, which llm-d no longer publishes. Unlike it, the
vLLM image defaults to root, which runAsNonRoot rejects, so set its vllm user. */}}
{{- $cuda := "(?s)image: ghcr\\.io/llm-d/llm-d-cuda:\\S+(.*?\n)( +)runAsNonRoot: true\n" }}
{{- $vllm := printf "image: %s${1}${2}runAsNonRoot: true\n" .Values.llmPresets.image }}
{{- if not (include "provider-kserve.isOpenShift" .) }}
{{- $vllm = printf "%s${2}runAsUser: 2000\n" $vllm }}
{{- end }}
{{ regexReplaceAll $cuda (.Files.Get "files/llmisvcconfigs/resources.yaml") $vllm | replace "namespace: kserve\n" $ns | replace $args $autoArgs }}
---
{{ regexReplaceAll $cuda (.Files.Get "files/llmisvcconfigs/worker-pipeline-parallel.yaml") $vllm | replace "namespace: kserve\n" $ns | replace $args $autoArgs }}
{{- if .Values.cpuProfile.enabled }}
---
apiVersion: serving.kserve.io/v1alpha2
kind: LLMInferenceServiceConfig
metadata:
  name: kserve-config-llm-cpu
  namespace: {{ .Release.Namespace }}
spec:
  template:
    containers:
    - name: main
      image: {{ .Values.cpuProfile.image | quote }}
      # On the CPU backend vLLM reuses --gpu-memory-utilization to cap the
      # fraction of host RAM reserved for KV-cache.  The default (0.92) is too
      # aggressive for small dev nodes, so we lower it here.
      env:
      - name: VLLM_ADDITIONAL_ARGS
        value: "--gpu-memory-utilization {{ .Values.cpuProfile.gpuMemoryUtilization | default 0.25 }}"
      # The published CPU vLLM images run as root, but the base preset sets
      # runAsNonRoot: true, so the kubelet refuses to start the container.
      # Override the container securityContext to allow root for this profile.
      # OpenShift assigns a non-root user instead, which the image also supports.
      {{- if not (include "provider-kserve.isOpenShift" .) }}
      securityContext:
        runAsNonRoot: false
        runAsUser: 0
      {{- end }}
{{- with .Values.cpuProfile.defaultArgs }}
      # Default vLLM args for CPU serving. Flow into the base command via `$@`.
      # A per-instance Advanced inline config `args` on `main` replaces this list.
      args:
{{ toYaml . | indent 8 }}
{{- end }}
{{- end }}
{{- end }}
{{- if .Values.kserveRuntimeConfigs.enabled }}
---
{{- $runtimes := .Files.Get "files/kserve/clusterservingruntimes.yaml" }}
{{- if include "provider-kserve.isOpenShift" . }}
{{- $runtimes = regexReplaceAll "(?m)^ +runAsUser: [0-9]+\\n" $runtimes "" }}
{{- end }}
{{ $runtimes }}
{{- end }}
{{- if .Values.kserveResources.enabled }}
---
{{- $csc := .Files.Get "files/kserve/clusterstoragecontainer.yaml" | fromYaml }}
{{- with .Values.storageInitializer.resources }}
{{- $_ := set $csc.spec.container "resources" (mergeOverwrite (deepCopy $csc.spec.container.resources) .) }}
{{- end }}
{{- /* Xet downloads buffer gigabytes in memory; the provider sets the same for llm models. */}}
{{- $env := list (dict "name" "HF_HUB_DISABLE_XET" "value" "1") }}
{{- if include "provider-kserve.isOpenShift" . }}
{{- /* The assigned user has no home directory, and Hugging Face downloads cache under $HOME. */}}
{{- $env = append $env (dict "name" "HOME" "value" "/tmp") }}
{{- end }}
{{- $_ := set $csc.spec.container "env" $env }}
{{ toYaml $csc }}
{{- end }}
{{- end }}
