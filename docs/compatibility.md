# Compatibility

<!-- This file is generated from compatibility.json. Do not edit directly. -->

> [!WARNING]
> This provider is **pre-alpha**. No supported upgrade path exists before OpenEverest v2 GA.

This document defines version compatibility. See [dependency ownership and installation modes](dependency-ownership.md) for controller sharing, upgrade ownership, uninstall behavior, and air-gapped delivery.

## Current baseline

| Component | Version or range | Status |
|---|---|---|
| provider-kserve | `0.10.x` | pre-alpha |
| OpenEverest | `v2.0.0-rc.1` | exact provider pin |
| provider-sdk | `v2.0.0-rc.1` | exact provider pin |
| KServe API module | `v0.21.0-rc1` | exact provider pin |
| KServe charts/controllers | `v0.21.0` | exact chart pin |
| Kubernetes | `1.32` – `1.37` | supported range; patch-level CI pin pending |
| KServe default bundle | `0.21` | advertised in the Provider spec |
| LLM GPU runtime | `vllm/vllm-openai:v0.34.0` | default GPU image |
| LLM CPU runtime | `vllm/vllm-openai-cpu:v0.31.0` | optional CPU profile |

The supported range is based on KServe and Kubernetes API compatibility. Exact patch-level CI coverage is not yet pinned.

v0.21.0 exceeds the Go module size limit; its v1alpha2 API is identical to rc1.

## Dependencies and test coverage

| Dependency | Version | Ownership | Tested by provider-kserve? | Notes |
|---|---|---|---|---|
| cert-manager | `v1.16.2` | required externally by default; may be installed by the chart | Yes | CRDs are required for KServe admission webhook certificates. An existing cert-manager can be another version; v1.22.0 was checked by hand. |
| KServe InferenceService controllers | `v0.21.0` | provider-managed by default; may be managed externally | Yes | Reconciles predictor InferenceService resources. |
| KServe LLMInferenceService controllers | `v0.21.0` | provider-managed by default; may be managed externally | Yes | Real CPU vLLM serving, OpenAI traffic, rollout/restart preservation, and workload failure status are covered by the main/release E2E suite. |
| Gateway API | `v1.6` | required when AI Gateway is enabled; installed from the Envoy Gateway CRD chart in platform-managed flows | Yes | Required by Envoy Gateway v1.9 and the AI Gateway integration. |
| Envoy Gateway | `v1.9.2` | optional and off by default; may be provider-managed or external | Yes | Required for the optional AI Gateway access path. |
| Envoy AI Gateway CRDs | `v1.2.0` | optional and off by default; may be provider-managed or external | Yes | Provides the Agent Router/Envoy AI Gateway API group. |
| Envoy AI Gateway | `v1.2.0` | optional and off by default; may be provider-managed or external | Yes | Provides shared model routing, auth, and token accounting. The E2E suite covers routing, API keys, token quotas, long streamed responses, and gateway-only isolation. |
| LeaderWorkerSet | `0.8.0` | optional and off by default; may be provider-managed or external | No | Required for multi-node LLM worker groups. |
| llm-d Workload Variant Autoscaler | `v0.9.0` | external; not installed by this chart | No | Required for llm autoscaling: it decides the replica count. Checked by hand; not in the E2E suite. |
| KEDA | `>=2.18 <3` | external; not installed by this chart | No | Required only when llm autoscaling uses the keda actuator. Checked by hand with KEDA 2.21; not in the E2E suite. |
| Prometheus Adapter | `external, not pinned` | external; not installed by this chart | No | Required only when KServe WVA uses the HPA actuator with Prometheus metrics. |

Supported describes an intended compatibility contract. Tested means the repository has repeatable coverage for that combination. Optional dependencies that are not marked tested may be supported by the upstream projects but are not production claims from this repository.

## Release history

| provider-kserve | OpenEverest | KServe | Kubernetes | Status |
|---|---|---|---|---|
| `0.10.x` | `2.0.0-rc.1` | `v0.21.0` | `1.32-1.37` | pre-alpha |
| `0.9.x` | `2.0.0-alpha.2` | `v0.21.0` | `1.32-1.37` | pre-alpha |
| `0.8.x` | `2.0.0-alpha.2` | `v0.21.0` | `1.32-1.37` | pre-alpha |
| `0.7.x` | `2.0.0-alpha.2` | `v0.21.0` | `1.32-1.36` | pre-alpha |
| `0.6.x` | `2.0.0-alpha.1` | `v0.21.0` | `1.32-1.36` | pre-alpha |
| `0.5.x` | `>=2.0.0-dev.4` | `v0.21.0` | `1.30-1.36` | pre-alpha |
| `0.4.x` | `>=2.0.0-dev.4` | `v0.21.0` | `1.30-1.36` | pre-alpha |
| `0.2.3-0.3.0` | `>=2.0.0-dev.4` | `v0.21.0-rc1` | `1.30-1.36` | pre-alpha |
| `0.2.0-0.2.2` | `>=2.0.0-dev.2` | `v0.21.0-rc1` | `1.30-1.36` | pre-alpha |
| `0.1.x` | `>=2.0.0-dev.2` | `v0.20.0` | `1.30-1.34` | pre-alpha |

- **0.10.x:** Breaking: the Provider is kserve (it was provider-kserve), and the chart is stamped for contract 2.0.0-rc.1, a fresh install with no upgrade path from 0.9.x. An Instance without a topology runs llm. The preflight finds OpenEverest through its CRDs, so core's Deployment names and namespace don't matter.
- **0.9.x:** GPU LLM Instances run vLLM 0.34.0 (it was 0.26.0). The upgrade restarts them once and pulls a new image of about 10 GB.
- **0.8.x:** Breaking: gateway models have no token quota unless tokenLimitPerHour is set (it was 1000 per hour). Responses may take up to requestTimeoutSeconds, 3600 by default (it was 60 seconds). A model whose autoscaling cannot scale reports Ready=False. 0.8.0 refuses to install on Kubernetes 1.37 or with a cert-manager other than v1.16.2; use 0.8.1 or later.
- **0.7.x:** The chart is stamped for contract 2.0.0-alpha.2: Helm refuses to install it on an OpenEverest that does not serve that contract, and the provider waits unready until one does.
- **0.6.x:** Monitoring contract, ClusterInstancePresets, and fact-based Instance status require the exact core release.
- **0.2.3-0.3.0:** Per-component status and scheduling policies require the named core API level.

## Support policy

- **Before GA:** Install the exact provider release documented for the selected OpenEverest release.
- **After GA:** Support the latest two provider minor releases once a provider release declares GA support.
- **Upgrade policy:** no cross-release upgrade path is implied by a successful install. Use a tested upgrade path once one is published.

## Maintaining this matrix

`compatibility.json` is the source of truth. When a dependency changes:

1. Update the pin in its owning file and the matching matrix entry.
2. Run `make generate` to render this document.
3. Run `make verify-compatibility` or `make test` to check repository pins.
4. Update the tested flag only when repeatable CI or release evidence covers the combination.
