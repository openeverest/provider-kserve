#!/usr/bin/env bash

set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
baseline_version="${UPGRADE_BASELINE_VERSION:-0.6.0}"
candidate_chart="${UPGRADE_CANDIDATE_CHART:-$root/charts/provider-kserve}"
candidate_image_repository="${UPGRADE_IMAGE_REPOSITORY:?set UPGRADE_IMAGE_REPOSITORY}"
candidate_image_tag="${UPGRADE_IMAGE_TAG:?set UPGRADE_IMAGE_TAG}"
release_namespace="${UPGRADE_RELEASE_NAMESPACE:-default}"
fixture_namespace="${UPGRADE_FIXTURE_NAMESPACE:-provider-kserve-upgrade-test}"
instance_name=upgrade-custom-predictor
release_name=provider-kserve
kserve_version="$(jq -r '.current.kserve.chart' "$root/compatibility.json")"
snapshot_dir="$(mktemp -d)"
trap 'rm -f "$snapshot_dir"/*; rmdir "$snapshot_dir"' EXIT

snapshot_instance() {
  kubectl -n "$fixture_namespace" get "instance/$instance_name" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_inference_service() {
  kubectl -n "$fixture_namespace" get "inferenceservice/$instance_name" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_workload() {
  local deployment
  deployment="$(kubectl -n "$fixture_namespace" get deployment \
    -l "serving.kserve.io/inferenceservice=$instance_name" \
    -o jsonpath='{.items[0].metadata.name}')"
  test -n "$deployment"
  kubectl -n "$fixture_namespace" get "deployment/$deployment" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_connection_secret() {
  local secret
  secret="$(kubectl -n "$fixture_namespace" get "instance/$instance_name" \
    -o jsonpath='{.status.connectionSecretRef.name}')"
  test -n "$secret"
  kubectl -n "$fixture_namespace" get "secret/$secret" -o json |
    jq -S '{uid: .metadata.uid, type: .type, data: .data}'
}

snapshot_shared_objects() {
  kubectl get clusterservingruntime,clusterstoragecontainer \
    -o json | jq -S '[.items[] | {kind, name: .metadata.name, uid: .metadata.uid}] | sort_by(.kind, .name)' \
    > "$snapshot_dir/shared-objects.json"
  kubectl get llminferenceserviceconfig -n "$release_namespace" \
    -o json | jq -S '[.items[] | {name: .metadata.name, uid: .metadata.uid}] | sort_by(.name)' \
    > "$snapshot_dir/llm-presets.json"
  kubectl get clusterinstancepreset \
    -o json | jq -S '[.items[] | select(.spec.providerRef.name == "provider-kserve") | {name: .metadata.name, spec}] | sort_by(.name)' \
    > "$snapshot_dir/presets.json"
}

expected_llm_preset_names() {
  for file in \
    "$root/charts/provider-kserve/files/llmisvcconfigs/resources.yaml" \
    "$root/charts/provider-kserve/files/llmisvcconfigs/worker-pipeline-parallel.yaml"; do
    awk '
      /^kind: LLMInferenceServiceConfig$/ { in_config = 1; next }
      in_config && /^  name: / { print $2; in_config = 0 }
      /^---$/ { in_config = 0 }
    ' "$file"
  done
  echo kserve-config-llm-cpu
}

assert_kserve_runtime_versions() {
  local image
  while IFS= read -r image; do
    case "$image" in
      kserve/*)
        [[ "$image" == *":$kserve_version" || "$image" == *":${kserve_version}-gpu" ]]
        ;;
    esac
  done < <(
    kubectl get clusterservingruntime,clusterstoragecontainer -o json |
      jq -r '.. | objects | .image? // empty'
  )
}

echo "Installing released provider-kserve $baseline_version"
echo "Installing platform-owned KServe CRDs $kserve_version"
helm upgrade --install kserve-crd \
  oci://ghcr.io/kserve/charts/kserve-crd \
  --version "$kserve_version" \
  --wait \
  --timeout 5m
helm upgrade --install kserve-llmisvc-crd \
  oci://ghcr.io/kserve/charts/kserve-llmisvc-crd \
  --version "$kserve_version" \
  --wait \
  --timeout 5m
helm upgrade --install "$release_name" \
  "oci://ghcr.io/openeverest/charts/provider-kserve" \
  --version "$baseline_version" \
  --namespace "$release_namespace" \
  --create-namespace \
  --set cert-manager.enabled=false \
  --set kserveCRDs.install=false \
  --set-string storageInitializer.resources.limits.memory=5Gi \
  --wait \
  --timeout 15m

kubectl create namespace "$fixture_namespace" --dry-run=client -o yaml | kubectl apply -f -
kubectl -n "$fixture_namespace" apply -f "$root/test/upgrade/fixture.yaml"
kubectl -n "$fixture_namespace" wait "instance/$instance_name" \
  --for=condition=Ready \
  --timeout=8m
kubectl -n "$fixture_namespace" wait "inferenceservice/$instance_name" \
  --for=condition=Ready \
  --timeout=5m

snapshot_instance > "$snapshot_dir/instance-before.json"
snapshot_inference_service > "$snapshot_dir/inference-service-before.json"
snapshot_workload > "$snapshot_dir/workload-before.json"
snapshot_connection_secret > "$snapshot_dir/connection-secret-before.json"
snapshot_shared_objects
cp "$snapshot_dir/shared-objects.json" "$snapshot_dir/shared-objects-before.json"
cp "$snapshot_dir/llm-presets.json" "$snapshot_dir/llm-presets-before.json"
cp "$snapshot_dir/presets.json" "$snapshot_dir/presets-before.json"

echo "Upgrading to candidate chart"
helm upgrade "$release_name" "$candidate_chart" \
  --namespace "$release_namespace" \
  --reset-then-reuse-values \
  --set image.repository="$candidate_image_repository" \
  --set image.tag="$candidate_image_tag" \
  --set image.pullPolicy=Never \
  --wait \
  --timeout 15m

kubectl rollout status "deployment/$release_name" -n "$release_namespace" --timeout=5m
kubectl -n "$fixture_namespace" annotate "instance/$instance_name" \
  openeverest.io/upgrade-test="$(date +%s)" --overwrite
kubectl -n "$fixture_namespace" wait "instance/$instance_name" \
  --for=condition=Ready \
  --timeout=5m

snapshot_instance > "$snapshot_dir/instance-after.json"
snapshot_inference_service > "$snapshot_dir/inference-service-after.json"
snapshot_workload > "$snapshot_dir/workload-after.json"
snapshot_connection_secret > "$snapshot_dir/connection-secret-after.json"
snapshot_shared_objects

cmp "$snapshot_dir/instance-before.json" "$snapshot_dir/instance-after.json"
cmp "$snapshot_dir/inference-service-before.json" "$snapshot_dir/inference-service-after.json"
cmp "$snapshot_dir/workload-before.json" "$snapshot_dir/workload-after.json"
cmp "$snapshot_dir/connection-secret-before.json" "$snapshot_dir/connection-secret-after.json"
cmp "$snapshot_dir/shared-objects-before.json" "$snapshot_dir/shared-objects.json"
cmp "$snapshot_dir/llm-presets-before.json" "$snapshot_dir/llm-presets.json"
cmp "$snapshot_dir/presets-before.json" "$snapshot_dir/presets.json"
expected_llm_preset_names | sort -u > "$snapshot_dir/llm-presets-expected-names"
jq -r '.[].name' "$snapshot_dir/llm-presets.json" | sort -u \
  > "$snapshot_dir/llm-presets-actual-names"
cmp "$snapshot_dir/llm-presets-expected-names" "$snapshot_dir/llm-presets-actual-names"
assert_kserve_runtime_versions

values="$(helm get values "$release_name" -n "$release_namespace" --all -o json)"
test "$(jq -r '.storageInitializer.resources.limits.memory' <<<"$values")" = 5Gi
test "$(jq -r '.preflight.enabled' <<<"$values")" = true
test "$(jq -r '.kserveCRDs.install' <<<"$values")" = false

echo "Chart upgrade preserved the Instance, KServe resources, workload, connection Secret, presets, and Helm values."
