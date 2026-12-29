#!/usr/bin/env bash

set -euo pipefail

root="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
baseline_version="${UPGRADE_BASELINE_VERSION:-0.7.0}"
candidate_chart="${UPGRADE_CANDIDATE_CHART:-$root/charts/provider-kserve}"
candidate_image_repository="${UPGRADE_IMAGE_REPOSITORY:?set UPGRADE_IMAGE_REPOSITORY}"
candidate_image_tag="${UPGRADE_IMAGE_TAG:?set UPGRADE_IMAGE_TAG}"
release_namespace="${UPGRADE_RELEASE_NAMESPACE:-default}"
fixture_namespace="${UPGRADE_FIXTURE_NAMESPACE:-provider-kserve-upgrade-test}"
predictor_instance_name=upgrade-custom-predictor
llm_instance_name=upgrade-lightweight-llm
release_name=provider-kserve
kserve_version="$(jq -r '.current.kserve.chart' "$root/compatibility.json")"
snapshot_dir="$(mktemp -d)"
trap 'rm -f "$snapshot_dir"/*; rmdir "$snapshot_dir"' EXIT

# provider_name prints the Provider a chart registers (values provider.name).
provider_name() {
  helm show values "$@" |
    awk '/^provider:/ { p = 1; next } p && /^[^ #]/ { exit } p && /^  name:/ { print $2; exit }'
}

candidate_provider="$(provider_name "$candidate_chart")"
baseline_provider="$(provider_name oci://ghcr.io/openeverest/charts/provider-kserve --version "$baseline_version")"
test -n "$candidate_provider"
test -n "$baseline_provider"
# Renaming the Provider (provider-kserve to kserve before OpenEverest 2.0)
# has no upgrade path: Instances name the Provider in spec.providerRef, so
# users reinstall. Until the baseline is a release with the candidate's name
# there is no upgrade to test.
if [[ "$baseline_provider" != "$candidate_provider" ]]; then
  echo "::notice::Skipping the upgrade test: released $baseline_version registers Provider $baseline_provider, the candidate registers $candidate_provider; a Provider rename has no upgrade path. Set UPGRADE_BASELINE_VERSION to a release that registers $candidate_provider."
  exit 0
fi

snapshot_instance() {
  local instance=$1
  kubectl -n "$fixture_namespace" get "instance/$instance" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_inference_service() {
  kubectl -n "$fixture_namespace" get "inferenceservice/$predictor_instance_name" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_workload() {
  local deployment
  deployment="$(kubectl -n "$fixture_namespace" get deployment \
    -l "serving.kserve.io/inferenceservice=$predictor_instance_name" \
    -o jsonpath='{.items[0].metadata.name}')"
  test -n "$deployment"
  kubectl -n "$fixture_namespace" get "deployment/$deployment" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_llm_inference_service() {
  kubectl -n "$fixture_namespace" get "llminferenceservice/$llm_instance_name" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_llm_workload() {
  local deployment
  deployment="$(kubectl -n "$fixture_namespace" get deployment \
    -l "core.openeverest.io/instance=$llm_instance_name,core.openeverest.io/component=llmEngine,kserve.io/component=workload" \
    -o jsonpath='{.items[0].metadata.name}')"
  test -n "$deployment"
  kubectl -n "$fixture_namespace" get "deployment/$deployment" -o json |
    jq -S '{uid: .metadata.uid, spec: .spec}'
}

snapshot_connection_secret() {
  local instance=$1
  local secret
  secret="$(kubectl -n "$fixture_namespace" get "instance/$instance" \
    -o jsonpath='{.status.connectionSecretRef.name}')"
  test -n "$secret"
  kubectl -n "$fixture_namespace" get "secret/$secret" -o json |
    jq -S '{uid: .metadata.uid, type: .type, data: .data}'
}

snapshot_crds() {
  kubectl get customresourcedefinitions -o json |
    jq -S '[.items[] |
      select(.spec.group == "serving.kserve.io" or
        .spec.group == "inference.networking.k8s.io" or
        .spec.group == "inference.networking.x-k8s.io" or
        .spec.group == "llm-d.ai" or
        .metadata.name == "instances.core.openeverest.io") |
      {name: .metadata.name, uid: .metadata.uid}] | sort_by(.name)'
}

snapshot_model_state() {
  local suffix=$1
  snapshot_instance "$predictor_instance_name" > "$snapshot_dir/predictor-instance-$suffix.json"
  snapshot_inference_service > "$snapshot_dir/inference-service-$suffix.json"
  snapshot_workload > "$snapshot_dir/workload-$suffix.json"
  snapshot_connection_secret "$predictor_instance_name" > "$snapshot_dir/connection-secret-$suffix.json"
  snapshot_instance "$llm_instance_name" > "$snapshot_dir/llm-instance-$suffix.json"
  snapshot_llm_inference_service > "$snapshot_dir/llm-inference-service-$suffix.json"
  snapshot_llm_workload > "$snapshot_dir/llm-workload-$suffix.json"
  snapshot_connection_secret "$llm_instance_name" > "$snapshot_dir/llm-connection-secret-$suffix.json"
}

assert_model_state_matches() {
  local expected=$1 actual=$2
  local snapshot
  for snapshot in \
    predictor-instance \
    inference-service \
    workload \
    connection-secret \
    llm-instance \
    llm-inference-service \
    llm-workload \
    llm-connection-secret; do
    cmp "$snapshot_dir/$snapshot-$expected.json" "$snapshot_dir/$snapshot-$actual.json"
  done
}

assert_provider_object_labels() {
  local resource
  for resource in \
    "inferenceservice/$predictor_instance_name" \
    "llminferenceservice/$llm_instance_name" \
    "llminferenceserviceconfig/${llm_instance_name}-config"; do
    kubectl -n "$fixture_namespace" get "$resource" -o json |
      jq -e --arg provider "$candidate_provider" \
        --arg instance "$(cut -d/ -f2 <<<"$resource" | sed -E 's/-config$//')" \
        '.metadata.labels["app.kubernetes.io/managed-by"] == "everest" and
         .metadata.labels["app.kubernetes.io/instance"] == $instance and
         .metadata.labels["core.openeverest.io/provider"] == $provider' >/dev/null
  done
}

assert_shared_object_labels() {
  local selector="core.openeverest.io/provider=$candidate_provider,app.kubernetes.io/managed-by=Helm"
  kubectl get clusterservingruntime,clusterstoragecontainer \
    -l "$selector" -o json |
    jq -e '.items | length > 0 and all(.[]; .metadata.labels["app.kubernetes.io/name"] == "provider-kserve")' \
      >/dev/null
  kubectl get llminferenceserviceconfig -n "$release_namespace" \
    -l "$selector" -o json |
    jq -e '.items | length > 0 and all(.[]; .metadata.labels["app.kubernetes.io/instance"] == "provider-kserve")' \
      >/dev/null
}

assert_serving() {
  local instance=$1
  local authority local_port log_file port_forward_pid remote_port secret service uri
  secret="$(kubectl -n "$fixture_namespace" get "instance/$instance" \
    -o jsonpath='{.status.connectionSecretRef.name}')"
  uri="$(kubectl -n "$fixture_namespace" get "secret/$secret" \
    -o jsonpath='{.data.uri}' | base64 -d)"
  authority="${uri#*://}"
  authority="${authority%%/*}"
  service="${authority%%.*}"
  if [[ "$authority" == *:* ]]; then
    remote_port="${authority##*:}"
  else
    remote_port=80
  fi
  local_port="$(python3 -c 'import socket; s=socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')"
  log_file="$snapshot_dir/port-forward-$instance.log"
  echo "Checking $instance at $uri"
  kubectl -n "$fixture_namespace" port-forward "service/$service" \
    "$local_port:$remote_port" >"$log_file" 2>&1 &
  port_forward_pid=$!
  local served=false
  for _ in $(seq 1 30); do
    if curl --connect-timeout 3 --max-time 10 -sS -f "http://127.0.0.1:$local_port/"; then
      served=true
      break
    fi
    sleep 2
  done
  kill "$port_forward_pid" 2>/dev/null || true
  wait "$port_forward_pid" 2>/dev/null || true
  if [[ "$served" != true ]]; then
    cat "$log_file"
    exit 1
  fi
}

snapshot_shared_objects() {
  kubectl get clusterservingruntime,clusterstoragecontainer \
    -o json | jq -S '[.items[] | {kind, name: .metadata.name, uid: .metadata.uid}] | sort_by(.kind, .name)' \
    > "$snapshot_dir/shared-objects.json"
  kubectl get llminferenceserviceconfig -n "$release_namespace" \
    -o json | jq -S '[.items[] | {name: .metadata.name, uid: .metadata.uid}] | sort_by(.name)' \
    > "$snapshot_dir/llm-presets.json"
  kubectl get clusterinstancepreset \
    -o json | jq -S --arg provider "$candidate_provider" '[.items[] | select(.spec.providerRef.name == $provider) | {name: .metadata.name, spec}] | sort_by(.name)' \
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
helm upgrade --install kserve-localmodel-crd \
  oci://ghcr.io/kserve/charts/kserve-localmodel-crd \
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
kubectl -n "$fixture_namespace" apply -f "$root/test/upgrade/llm-fixture.yaml"
kubectl -n "$fixture_namespace" wait "instance/$predictor_instance_name" \
  --for=condition=Ready \
  --timeout=8m
assert_serving "$predictor_instance_name"
kubectl -n "$fixture_namespace" wait "instance/$llm_instance_name" \
  --for=condition=Ready \
  --timeout=8m
assert_serving "$llm_instance_name"
kubectl -n "$fixture_namespace" wait "inferenceservice/$predictor_instance_name" \
  --for=condition=Ready \
  --timeout=5m
kubectl -n "$fixture_namespace" wait "llminferenceservice/$llm_instance_name" \
  --for=condition=Ready \
  --timeout=5m

baseline_revision="$(helm history "$release_name" -n "$release_namespace" -o json | jq -r '.[0].revision')"
snapshot_instance "$predictor_instance_name" > "$snapshot_dir/predictor-instance-before.json"
snapshot_inference_service > "$snapshot_dir/inference-service-before.json"
snapshot_workload > "$snapshot_dir/workload-before.json"
snapshot_connection_secret "$predictor_instance_name" > "$snapshot_dir/connection-secret-before.json"
snapshot_instance "$llm_instance_name" > "$snapshot_dir/llm-instance-before.json"
snapshot_llm_inference_service > "$snapshot_dir/llm-inference-service-before.json"
snapshot_llm_workload > "$snapshot_dir/llm-workload-before.json"
snapshot_connection_secret "$llm_instance_name" > "$snapshot_dir/llm-connection-secret-before.json"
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
for instance in "$predictor_instance_name" "$llm_instance_name"; do
  kubectl -n "$fixture_namespace" annotate "instance/$instance" \
    openeverest.io/upgrade-test="$(date +%s)" --overwrite
  kubectl -n "$fixture_namespace" wait "instance/$instance" \
    --for=condition=Ready \
    --timeout=5m
  assert_serving "$instance"
done

snapshot_instance "$predictor_instance_name" > "$snapshot_dir/predictor-instance-after.json"
snapshot_inference_service > "$snapshot_dir/inference-service-after.json"
snapshot_workload > "$snapshot_dir/workload-after.json"
snapshot_connection_secret "$predictor_instance_name" > "$snapshot_dir/connection-secret-after.json"
snapshot_instance "$llm_instance_name" > "$snapshot_dir/llm-instance-after.json"
snapshot_llm_inference_service > "$snapshot_dir/llm-inference-service-after.json"
snapshot_llm_workload > "$snapshot_dir/llm-workload-after.json"
snapshot_connection_secret "$llm_instance_name" > "$snapshot_dir/llm-connection-secret-after.json"
snapshot_shared_objects

cmp "$snapshot_dir/predictor-instance-before.json" "$snapshot_dir/predictor-instance-after.json"
cmp "$snapshot_dir/inference-service-before.json" "$snapshot_dir/inference-service-after.json"
cmp "$snapshot_dir/workload-before.json" "$snapshot_dir/workload-after.json"
cmp "$snapshot_dir/connection-secret-before.json" "$snapshot_dir/connection-secret-after.json"
cmp "$snapshot_dir/llm-instance-before.json" "$snapshot_dir/llm-instance-after.json"
cmp "$snapshot_dir/llm-inference-service-before.json" "$snapshot_dir/llm-inference-service-after.json"
cmp "$snapshot_dir/llm-workload-before.json" "$snapshot_dir/llm-workload-after.json"
cmp "$snapshot_dir/llm-connection-secret-before.json" "$snapshot_dir/llm-connection-secret-after.json"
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

echo "Rolling back to released chart revision $baseline_revision"
helm rollback "$release_name" "$baseline_revision" \
  --namespace "$release_namespace" \
  --wait \
  --timeout 15m
kubectl rollout status "deployment/$release_name" -n "$release_namespace" --timeout=5m
for instance in "$predictor_instance_name" "$llm_instance_name"; do
  kubectl -n "$fixture_namespace" annotate "instance/$instance" \
    openeverest.io/rollback-test="$(date +%s)" --overwrite
  kubectl -n "$fixture_namespace" wait "instance/$instance" \
    --for=condition=Ready \
    --timeout=5m
  assert_serving "$instance"
done

snapshot_instance "$predictor_instance_name" > "$snapshot_dir/predictor-instance-rollback.json"
snapshot_inference_service > "$snapshot_dir/inference-service-rollback.json"
snapshot_workload > "$snapshot_dir/workload-rollback.json"
snapshot_connection_secret "$predictor_instance_name" > "$snapshot_dir/connection-secret-rollback.json"
snapshot_instance "$llm_instance_name" > "$snapshot_dir/llm-instance-rollback.json"
snapshot_llm_inference_service > "$snapshot_dir/llm-inference-service-rollback.json"
snapshot_llm_workload > "$snapshot_dir/llm-workload-rollback.json"
snapshot_connection_secret "$llm_instance_name" > "$snapshot_dir/llm-connection-secret-rollback.json"
snapshot_shared_objects

cmp "$snapshot_dir/predictor-instance-before.json" "$snapshot_dir/predictor-instance-rollback.json"
cmp "$snapshot_dir/inference-service-before.json" "$snapshot_dir/inference-service-rollback.json"
cmp "$snapshot_dir/workload-before.json" "$snapshot_dir/workload-rollback.json"
cmp "$snapshot_dir/connection-secret-before.json" "$snapshot_dir/connection-secret-rollback.json"
cmp "$snapshot_dir/llm-instance-before.json" "$snapshot_dir/llm-instance-rollback.json"
cmp "$snapshot_dir/llm-inference-service-before.json" "$snapshot_dir/llm-inference-service-rollback.json"
cmp "$snapshot_dir/llm-workload-before.json" "$snapshot_dir/llm-workload-rollback.json"
cmp "$snapshot_dir/llm-connection-secret-before.json" "$snapshot_dir/llm-connection-secret-rollback.json"
cmp "$snapshot_dir/shared-objects-before.json" "$snapshot_dir/shared-objects.json"
cmp "$snapshot_dir/llm-presets-before.json" "$snapshot_dir/llm-presets.json"
cmp "$snapshot_dir/presets-before.json" "$snapshot_dir/presets.json"
assert_kserve_runtime_versions

echo "Upgrading to candidate again before uninstall recovery"
helm upgrade "$release_name" "$candidate_chart" \
  --namespace "$release_namespace" \
  --reset-then-reuse-values \
  --set image.repository="$candidate_image_repository" \
  --set image.tag="$candidate_image_tag" \
  --set image.pullPolicy=Never \
  --wait \
  --timeout 15m
kubectl rollout status "deployment/$release_name" -n "$release_namespace" --timeout=5m
for instance in "$predictor_instance_name" "$llm_instance_name"; do
  kubectl -n "$fixture_namespace" wait "instance/$instance" \
    --for=condition=Ready \
    --timeout=5m
  assert_serving "$instance"
done

snapshot_model_state recovery-before
assert_model_state_matches before recovery-before
snapshot_shared_objects
cp "$snapshot_dir/shared-objects.json" "$snapshot_dir/shared-objects-recovery-before.json"
cp "$snapshot_dir/llm-presets.json" "$snapshot_dir/llm-presets-recovery-before.json"
cp "$snapshot_dir/presets.json" "$snapshot_dir/presets-recovery-before.json"
snapshot_crds > "$snapshot_dir/crds-recovery-before.json"
assert_provider_object_labels
assert_shared_object_labels

echo "Uninstalling candidate while both models are serving"
helm uninstall "$release_name" \
  --namespace "$release_namespace" \
  --wait \
  --timeout 15m
if kubectl -n "$release_namespace" get "deployment/$release_name" >/dev/null 2>&1; then
  echo "provider deployment still exists after uninstall" >&2
  exit 1
fi
for instance in "$predictor_instance_name" "$llm_instance_name"; do
  kubectl -n "$fixture_namespace" get "instance/$instance" >/dev/null
  assert_serving "$instance"
done

snapshot_model_state uninstalled
assert_model_state_matches recovery-before uninstalled
snapshot_shared_objects
cmp "$snapshot_dir/shared-objects-recovery-before.json" "$snapshot_dir/shared-objects.json"
cmp "$snapshot_dir/llm-presets-recovery-before.json" "$snapshot_dir/llm-presets.json"
kubectl get clusterinstancepreset -o json |
  jq -e --arg provider "$candidate_provider" '[.items[] | select(.spec.providerRef.name == $provider)] | length == 0' \
    >/dev/null
snapshot_crds > "$snapshot_dir/crds-uninstalled.json"
cmp "$snapshot_dir/crds-recovery-before.json" "$snapshot_dir/crds-uninstalled.json"
assert_shared_object_labels

echo "Reinstalling candidate and adopting surviving resources"
helm upgrade --install "$release_name" "$candidate_chart" \
  --namespace "$release_namespace" \
  --create-namespace \
  --set cert-manager.enabled=false \
  --set kserveCRDs.install=false \
  --set-string storageInitializer.resources.limits.memory=5Gi \
  --set image.repository="$candidate_image_repository" \
  --set image.tag="$candidate_image_tag" \
  --set image.pullPolicy=Never \
  --wait \
  --timeout 15m
kubectl rollout status "deployment/$release_name" -n "$release_namespace" --timeout=5m
for instance in "$predictor_instance_name" "$llm_instance_name"; do
  kubectl -n "$fixture_namespace" annotate "instance/$instance" \
    openeverest.io/reinstall-test="$(date +%s)" --overwrite
  kubectl -n "$fixture_namespace" wait "instance/$instance" \
    --for=condition=Ready \
    --timeout=5m
  assert_serving "$instance"
done

snapshot_model_state reinstalled
assert_model_state_matches recovery-before reinstalled
snapshot_shared_objects
cmp "$snapshot_dir/shared-objects-recovery-before.json" "$snapshot_dir/shared-objects.json"
cmp "$snapshot_dir/llm-presets-recovery-before.json" "$snapshot_dir/llm-presets.json"
cmp "$snapshot_dir/presets-recovery-before.json" "$snapshot_dir/presets.json"
snapshot_crds > "$snapshot_dir/crds-reinstalled.json"
cmp "$snapshot_dir/crds-recovery-before.json" "$snapshot_dir/crds-reinstalled.json"
assert_provider_object_labels
assert_shared_object_labels

for instance in "$predictor_instance_name" "$llm_instance_name"; do
  kubectl -n "$fixture_namespace" delete "instance/$instance" --wait=true --timeout=5m
done
kubectl -n "$fixture_namespace" wait "inferenceservice/$predictor_instance_name" \
  --for=delete --timeout=3m
kubectl -n "$fixture_namespace" wait "llminferenceservice/$llm_instance_name" \
  --for=delete --timeout=3m

echo "Upgrade, rollback, uninstall, and reinstall preserved both serving paths and resource identity."
