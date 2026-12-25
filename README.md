# KServe Provider

> [!WARNING]
> **Pre-alpha.** OpenEverest v2 and this provider are under active development. CRD schemas,
> chart values and defaults change frequently, including in breaking ways, and there is no
> supported upgrade path between versions yet. Not for production use.

<!-- Remove the pre-alpha banner and the status badge at v2 GA. -->

[![Status](https://img.shields.io/badge/status-pre--alpha-orange)](https://github.com/openeverest/openeverest)
[![Release](https://img.shields.io/github/v/release/openeverest/provider-kserve)](https://github.com/openeverest/provider-kserve/releases)
[![CI](https://github.com/openeverest/provider-kserve/actions/workflows/build.yaml/badge.svg?branch=main)](https://github.com/openeverest/provider-kserve/actions/workflows/build.yaml)
[![Go Reference](https://pkg.go.dev/badge/github.com/openeverest/provider-kserve.svg)](https://pkg.go.dev/github.com/openeverest/provider-kserve)
[![License](https://img.shields.io/badge/license-Apache%202.0-blue)](LICENSE)

Serve **Large Language Models and predictive models** on Kubernetes through
[OpenEverest](https://github.com/openeverest/openeverest), backed by
[KServe](https://kserve.github.io/website/).

## What this is

OpenEverest providers translate a single, technology-agnostic `Instance` custom resource into
the native custom resources of an upstream Kubernetes operator — for databases, but equally
for caches, message queues, object storage, or model-serving runtimes. This repository is the
provider for **KServe**: it owns the technology-specific knowledge — topologies, versions,
parameters, gateway wiring — so that users, the API server, and the UI stay
technology-agnostic.

> [!IMPORTANT]
> **This provider is not standalone.** It requires an OpenEverest installation (core CRDs and
> controller) in the cluster. Installing this chart on its own does nothing.
> See [Install OpenEverest](https://openeverest.io/docs/next/quick-install).

```mermaid
flowchart LR
    U([User / API / UI]) -->|creates| I["Instance<br/>core.openeverest.io"]
    I --> P["provider-kserve<br/>(this repository)"]
    P -->|reconciles into| O["LLMInferenceService / InferenceService<br/>serving.kserve.io"]
    O --> W["KServe controllers"]
    W --> R[("Deployments, HPAs,<br/>Services, Routes")]
    P -->|status, endpoints| I
```

The provider watches `Instance` resources whose `spec.providerRef.name` is `provider-kserve`,
and reports workload health back onto `Instance.status`. It never manages pods directly — all
lifecycle work is delegated to the KServe controllers. Everything is created in
KServe's **Standard** mode (plain Deployments plus HPA, no Knative dependency); KServe
formerly called this mode `RawDeployment`.

See the generated [provider reference](docs/reference.md) for versions, topologies and parameters.

## Compatibility

Releases and their changelogs are on
[GitHub Releases](https://github.com/openeverest/provider-kserve/releases); `helm install`
without `--version` takes the latest.

The full, generated [compatibility matrix](docs/compatibility.md) is the source for:

- exact OpenEverest, provider-sdk, KServe, Kubernetes and optional dependency pins;
- which optional integrations are tested by this repository;
- the release history and the pre-GA support policy.

`compatibility.json` is the machine-readable source of truth. CI checks that it
matches `go.mod`, `Chart.yaml`, `values.yaml`, the version catalog, vendored
KServe runtime files and the test bundle.

Each chart also names the OpenEverest it is built for, in the `openeverest.io/contract-version`
annotation of its `Chart.yaml`, which `make generate` writes. A Helm install on an OpenEverest
that does not serve that version fails, and a build applied any other way waits, unready, until
OpenEverest serves it; see [Installation and operations](docs/installation.md).

## Capabilities

What you can do to a running instance through the `Instance` API. Upgrading the
provider itself is covered under [Installation and operations](docs/installation.md).

| Capability | Status | Notes |
|---|---|---|
| Provisioning | ✅ | |
| Horizontal scaling | ✅ | `predictor`: `minReplicas` / `maxReplicas` (≥ 1; no scale-to-zero in KServe Standard mode). `llm`: static `replicas`, or WVA `minReplicas` / `maxReplicas` + `scalingActuator` (`hpa` \| `keda`) on decode and prefill. LLM min is ≥ 1 (no scale-to-zero). With `workerCount`, one replica is a full head+worker ring. |
| Vertical scaling (CPU / memory) | ✅ | `spec.components.<name>.resources`; limits are mirrored into requests (Guaranteed QoS) |
| Version upgrades | ✅ | of the deployed serving runtime version — change `spec.version`; see [Versions](docs/instance-reference.md#versions) |
| Custom configuration | ✅ | structured parameters, plus inline spec config for both `llm` and `predictor` |
| Monitoring | ✅ | vLLM and model server metrics endpoints published through the [monitoring contract](docs/instance-reference.md#observability); gateway token/cost metrics when the AI Gateway is enabled |
| TLS | ✅ | optional HTTPS on the shared Envoy AI Gateway, issued by cert-manager |

Models are pulled from the URI given in the component parameters (`hf://`, `s3://`, `pvc://`,
and container images via `oci://`; `predictor` also takes `gs://` and the other storage URIs
KServe supports), so this provider manages no persistent volumes and has no backup story.

## Start here

1. Install a compatible [OpenEverest](https://openeverest.io/docs/next/)
   release and cert-manager.
2. Install this provider from GHCR:

   ```bash
   helm install provider-kserve \
     oci://ghcr.io/openeverest/charts/provider-kserve \
     --namespace everest-system
   ```

3. Verify registration, then create an `Instance` with the `llm` or `predictor`
   topology:

   ```bash
   kubectl get provider provider-kserve
   ```

The chart installs the KServe controllers, runtimes, CRD bootstrap hook, and
provider. Optional Envoy Gateway, Envoy AI Gateway, and LeaderWorkerSet support
is enabled according to the selected topology and chart values.

For prerequisites, dependency ownership, upgrades, uninstall behavior, and CRD
lifecycle, see [Installation and operations](docs/installation.md).

## Examples

```yaml
apiVersion: core.openeverest.io/v1alpha1
kind: Instance
metadata:
  name: llama-31-8b
spec:
  providerRef:
    name: provider-kserve
  topology:
    type: llm
  components:
    llmEngine:
      type: vllm
      replicas: 1
      parameters:
        modelURI: hf://meta-llama/Llama-3.1-8B-Instruct
```

Complete manifests are in [examples/](examples/):

- [LLM](examples/instance-llm.yaml) and [CPU LLM](examples/instance-llm-cpu.yaml)
- [predictor](examples/instance-predictor.yaml), including
  [embeddings](examples/instance-predictor-embeddings.yaml)
- [custom containers](examples/instance-predictor-custom-container.yaml) and
  [OCI model images](examples/instance-llm-oci.yaml)

`spec.topology.type` is required. Use `llm` for vLLM-based generative models and
`predictor` for conventional or embedding model servers.

## Documentation

**Using the provider**

- [Serve an LLM through the AI Gateway](https://openeverest.io/docs/next/how-tos/kserve/serve-llm-with-ai-gateway)
- [Serve one model across GPU nodes](https://openeverest.io/docs/next/how-tos/kserve/serve-model-across-gpu-nodes)
- [Add a Valkey semantic cache](https://openeverest.io/docs/next/how-tos/kserve/add-semantic-cache)
- [Instance reference](docs/instance-reference.md): topologies, versions, parameters,
  model sources, runtime tuning, access, status, and observability
- [Installation and operations](docs/installation.md): dependencies, installation modes,
  upgrades, uninstall and recovery, bundled controllers, CRDs, and troubleshooting

**Optional integrations**

- [Envoy AI Gateway setup](docs/ai-gateway-setup.md) and
  [TLS](docs/ai-gateway-tls.md)
- [Gateway networking and load balancers](docs/deployment-guide.md)
- [Multi-node LLMs](docs/llm-multi-node.md)
- [Observability](docs/observability.md), including
  [gateway metrics](docs/observability-gateway.md)
- [Compatibility matrix](docs/compatibility.md)

The provider definition is the API source of truth. Inspect the installed schemas with
`kubectl get provider provider-kserve -o yaml`, or read [definition/](definition/).


## Development

Requires Go (see [go.mod](go.mod)), Docker, Helm, kubectl, and a Kubernetes cluster you can
reach. For local development we recommend [k3d](https://k3d.io) — `make dev-up` creates the
cluster for you. On Linux it loads the `br_netfilter` kernel module first (it may ask for
`sudo`): without it, Pods cannot reach a Service whose backend runs on the same k3d node,
and DNS, webhooks and Gateway traffic fail depending on Pod placement.

With `ENABLE_AI_GATEWAY=true` (see [dev/.env.example](dev/.env.example)) Tilt also deploys a
Redis for token quotas and exposes the Gateway as a `ClusterIP` Service, since k3d has no
`LoadBalancer` controller. Reach it with
`kubectl port-forward service/<envoy-service> 8080:80`; the Service carries the label
`gateway.envoyproxy.io/owning-gateway-name=provider-kserve-ai-gateway`.

```bash
make dev-up             # local k3d cluster + Tilt dev environment
make generate           # RBAC, provider spec, vendored presets, Helm chart sync, OpenEverest stamp
make run                # run the provider locally against the cluster
make test               # unit tests
make test-reconcile     # fast chainsaw suites under test/reconcile/
make test-upgrade       # released chart -> current chart -> rollback (running cluster)
make test-e2e           # slow chainsaw suites under test/e2e/ (real models)
make test-e2e-ai-gateway  # gateway suite; needs a cluster from ENABLE_AI_GATEWAY=true
make dev-down
```

To work against a cluster you already have — kind, GKE, a shared dev cluster — skip
`make dev-up` and point Tilt at it:

```bash
cp dev/.env.example dev/.env   # set K8S_CONTEXT, and DOCKER_REGISTRY_URL for a remote registry
tilt up -f dev/Tiltfile
```

`make help` lists every target. `make verify` fails when generated files are stale or the chart
is not stamped with the OpenEverest the provider is built against — run `make generate` and
commit the result.

The provider contract (`Validate` / `Sync` / `Status` / `Cleanup`), RBAC markers, watches,
and code generation are documented once for all providers in
[PROVIDER_DEVELOPMENT.md](https://github.com/openeverest/provider-sdk/blob/main/PROVIDER_DEVELOPMENT.md).

> **Note:** `go.mod` requires the published `github.com/kserve/kserve` module tag directly (no
> local `replace`). The accompanying alignment directives pin `controller-runtime` and
> `k8s.io` versions to match KServe's (KEDA v2.18 compatibility).

### Releasing

The release lives in the chart's `appVersion` and is stamped into the generated provider spec,
so it is committed before tagging, never rewritten by CI:

1. For a new minor, make `X.Y.x` the current series in `compatibility.json`
   (`currentProviderSeries`, `current.providerSeries` and a `releases` row on top); CI checks
   that the chart version belongs to it.
2. `make bump VERSION=X.Y.Z` — sets `version` and `appVersion` in `Chart.yaml` and regenerates.
3. Commit the result through a pull request and merge it.
4. Tag that commit `vX.Y.Z` and push the tag; the release workflow builds the images and the chart.

A pre-release (`vX.Y.Z-rc1`) needs its own bump commit too. The release workflow runs
`go tool provider-sdk verify --release --version X.Y.Z` before building anything and fails
when the tagged commit is not stamped with the tag's version.

### Layout

| Path | Purpose |
|---|---|
| `cmd/provider/` | Entry point |
| `internal/provider/` | `ProviderInterface` implementation, AI Gateway wiring, RBAC markers |
| `internal/common/` | Component name constants |
| `definition/` | Provider identity, component types, versions, topologies |
| `charts/provider-kserve/` | Helm chart (`generated/`, `files/`, the `Chart.yaml` stamp, `templates/_openeverest_contract.tpl` and `templates/openeverest-compat-check.yaml` are produced by `make generate`) |
| `config/rbac/role.yaml` | Generated `ClusterRole` — do not edit |
| `docs/` | Deployment, TLS, observability, and [multi-node LLM](docs/llm-multi-node.md) guides; Grafana dashboards |
| `test/reconcile/` | Fast chainsaw suites (`llm`, `predictor`): the CR the provider derives, and its garbage collection |
| `test/upgrade/` | Released-chart to candidate-chart upgrade fixture and invariant checks |
| `test/e2e/` | Slow chainsaw suites: a real model served end to end. Manually gated, not run per PR |
| `test/vars.sh` | Pinned KServe and workload versions used by tests |
| `examples/` | Example `Instance` resources |
| `dev/` | Tilt dev environment, `.env` configuration, k3d cluster config |
| `hack/` | Helper scripts used by the Makefile |
| `.github/workflows/` | CI: lint, build, unit and integration tests, release |

### Testing

- **Unit tests** — `make test`.
- **Reconcile tests** — chainsaw suites under [test/reconcile/](test/reconcile/), one per
  topology. They assert what the provider deterministically controls: the spec of the KServe
  CR it derives from an `Instance`, and that the CR is garbage collected when the `Instance`
  is deleted. The `admission` suite covers the admission webhook. Fast, and run on every pull
  request.
- **Upgrade tests** — [.github/workflows/upgrade.yaml](.github/workflows/upgrade.yaml)
  installs the latest published provider chart, creates serving predictor and LLM
  Instances, upgrades with `--reset-then-reuse-values`, rolls back to the baseline revision,
  then uninstalls and reinstalls the candidate. It compares Instance and KServe identities
  and specs, workloads, connection Secrets, serving endpoints, CRDs, shared objects, and
  presets after each transition, verifies deletion, and checks that user Helm values
  survive.
- **Published chart** — [.github/workflows/published-chart.yaml](.github/workflows/published-chart.yaml)
  installs the latest published chart with the documented command and the latest
  cert-manager every Monday, then serves the sklearn model. It catches upstream releases
  that break an install, which the pinned workflows cannot see.
- **E2E tests** — chainsaw suites under [test/e2e/](test/e2e/) exercise real predictor
  serving and the CPU `SmolLM2-135M-Instruct` vLLM path. The LLM suite uses a pinned
  Hugging Face revision, reads the connection Secret, verifies `/v1/models` and chat
  completions, then proves Pod restart and resource rollout preserve the Secret and
  endpoint. Separate fixtures verify that model-download and runtime-image failures appear
  as `Instance` status conditions. The Envoy AI Gateway suite puts two OpenAI-compatible
  simulator backends behind the shared Gateway and checks routing, API-key auth (401),
  per-model access (403), key rotation, route recreation, and per-key token quotas (429)
  through the real Envoy proxy, with a Redis rate-limit backend. It needs the stack installed
  with `ENABLE_AI_GATEWAY=true`. Run the gates locally with `make test-e2e-llm-cpu` and
  `make test-e2e-ai-gateway`, or every suite with `make test-e2e`. Both gates run, each on its
  own k3d cluster, on `main`, before tagged releases, and on PRs labeled `run-e2e`; the
  complete suite remains available through workflow dispatch.
- **CI** — [.github/workflows/build.yaml](.github/workflows/build.yaml),
  [.github/workflows/upgrade.yaml](.github/workflows/upgrade.yaml), and
  [.github/workflows/test.yaml](.github/workflows/test.yaml) run lint, build, unit tests,
  generated-file verification, Helm lint, and each reconcile suite on every pull request. The
  pinned CPU LLM and AI Gateway gates run on `main`, before release publication, and when a
  PR is labeled `run-e2e`; the complete E2E suite is manually dispatched.
## Troubleshooting

Start with `kubectl describe instance <name>` and the provider logs:

```bash
kubectl logs -n everest-system deployment/provider-kserve -f
```

See [Installation and operations](docs/installation.md#troubleshooting) for the
common hook, certificate, GPU, model-download, preset, and rollout checks.


## Contributing

Issues and pull requests are welcome. See
[PROVIDER_DEVELOPMENT.md](https://github.com/openeverest/provider-sdk/blob/main/PROVIDER_DEVELOPMENT.md)
and the [OpenEverest Code of Conduct](https://github.com/openeverest/openeverest/blob/main/CODE_OF_CONDUCT.md).

## Security

Report vulnerabilities per the
[OpenEverest security policy](https://github.com/openeverest/openeverest/blob/main/SECURITY.md).
Please do not open public issues for security reports.

## License

Apache License 2.0 — see [LICENSE](LICENSE) for details.
