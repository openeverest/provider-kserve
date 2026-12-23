# Dependency Ownership and Installation Modes

This document defines who installs, upgrades, shares, and removes each
cluster-wide dependency used by `provider-kserve`.

Version pins are in [compatibility.md](compatibility.md). The chart preflight
enforces the cluster-level conflict and version checks described below before
the CRD mutation hook runs. Feature-specific prerequisites that depend on an
`Instance` (for example, KEDA or multi-node selection) still require runtime
validation.

The durable ownership decision and rejected alternatives are recorded in
[ADR 0001](adr/0001-kserve-resource-ownership.md).

## Principles

1. There must be exactly one active installer/controller for every cluster-wide
   API or controller.
2. The provider release owns only resources it creates or explicitly adopts.
3. A provider uninstall must not delete KServe CRDs or running model resources.
4. Platform-owned dependencies must be version compatible with the provider
   compatibility matrix before `provider-kserve` is installed.
5. Optional features are off until their prerequisites are installed and
   acknowledged.
6. CRD and controller upgrades require a compatibility check before mutation.
7. Air-gapped and GitOps installations must not depend on hook Jobs fetching
   charts from a public registry.
8. The provider never force-adopts fields owned by another server-side apply
   manager. A manager conflict is a blocking condition, not a takeover request.

## Supported installation modes

| Mode | CRDs | Controllers | Typical use | Current chart path |
|---|---|---|---|---|
| Provider-managed | `kserveCRDs.install=true` | KServe controllers enabled; optional dependencies enabled selectively | simplest fresh cluster install | default values, plus explicitly enabled optional components |
| Platform-managed | `kserveCRDs.install=false` | KServe and optional subcharts disabled | shared cluster, dedicated platform team, existing KServe/Envoy stack | disable all provider-managed cluster dependencies |
| Air-gapped/GitOps | pre-applied by the platform | platform-managed or prebuilt mirrored chart dependencies | disconnected or reconciler-only delivery | disable registry-backed KServe CRD hooks and mirror all controller/runtime images |

The provider itself is installed in all three modes. The modes describe
ownership of its cluster-wide dependencies, not of `Instance` reconciliation.

### Provider-managed mode

The default chart:

- installs the InferenceService and LLMInferenceService KServe controllers;
- fetches and applies KServe CRD charts in a pre-install/pre-upgrade hook;
- installs KServe serving runtimes and LLM presets in a post-install/post-upgrade
  hook;
- expects cert-manager to exist before installation.

The chart can additionally manage cert-manager, Envoy Gateway, Envoy AI Gateway,
or LWS when their chart values are enabled. They are off by default because
installing a second cluster-wide controller next to an existing one is unsafe.

This mode requires egress to `kserveCRDs.registry` and to every model/runtime
image registry used by the cluster.

### Platform-managed mode

The platform team owns the compatible CRDs and controllers. Before installing
the provider chart:

1. Install cert-manager with its CRDs.
2. Install the KServe CRD charts from the compatibility matrix.
3. Install the KServe controllers at the matrix versions.
4. Install matching Gateway API, Envoy Gateway, and Envoy AI Gateway resources
   if AI Gateway is required.
5. Install LWS if multi-node serving is required.
6. Install KEDA or Prometheus Adapter only when the matching scaling actuator is
   used.
7. Configure the provider chart with provider-managed copies disabled.

The baseline external-controller values are:

```yaml
kserveCRDs:
  install: false
kserveResources:
  enabled: false
kserveLlmisvcResources:
  enabled: false
cert-manager:
  enabled: false
envoy-gateway:
  enabled: false
envoy-ai-gateway:
  enabled: false
lws:
  enabled: false
```

`kserveRuntimeConfigs` and `llmPresets` remain independent choices. If the
platform owns all KServe shared objects, disable both. Otherwise the provider's
object hook continues to apply the vendored runtimes and presets through the
external controllers' webhooks.

### Air-gapped and GitOps mode

Air-gapped delivery uses the platform-managed mode with these additional rules:

1. Mirror every controller, runtime, storage initializer, model image, and hook
   image, including platform-specific images.
2. Mirror the KServe CRD charts if a local process applies them. The provider's
   `kserveCRDs` hook must be disabled when the cluster cannot reach the configured
   public registry.
3. Pre-apply CRDs in a separate GitOps resource and wait for them to become
   Established before applying controllers or providers.
4. Keep CRD application, controller release, shared runtime objects, and
   `provider-kserve` in ordered sync waves.
5. Pin the compatibility matrix in the deployment repository. Do not silently
   use a floating `latest` tag.
6. Mirror KServe, Envoy, cert-manager, LWS, model, and runtime images referenced
   by the selected values. This is a content requirement; changing only chart
   repositories is insufficient.

## Dependency ownership

| Dependency/resource | Scope | Default owner | External ownership allowed? | Upgrade owner | Uninstall behavior |
|---|---|---|---|---|---|
| OpenEverest core CRDs/controller | cluster + release namespaces | OpenEverest chart/platform | yes; required | OpenEverest owner | never removed by provider uninstall |
| KServe, Gateway Inference Extension, and llm-d serving CRDs | cluster | provider KServe CRD hook | yes | hook owner or platform | retained |
| KServe controllers/webhooks | cluster | provider chart subcharts | yes | same owner as controller Helm releases | bundled controllers are removed; external controllers remain |
| KServe `ClusterServingRuntime` and `ClusterStorageContainer` | cluster | provider object hook | yes | provider or platform, never both | currently retained by uninstall |
| KServe `LLMInferenceServiceConfig` presets | release namespace | provider object hook | yes | provider or platform | removed by cleanup only when no `LLMInferenceService` still uses them |
| `inferenceservice-config` and webhook issuer | release namespace | KServe controller chart | yes | controller chart owner | follow controller chart lifecycle |
| cert-manager CRDs/controller | cluster | platform/external | yes | platform | never removed unless cert-manager was deliberately bundled |
| Gateway API CRDs | cluster | platform or Envoy CRD package | yes | platform | retained |
| Envoy Gateway controller/webhooks | cluster | external; chart is optional | yes | selected Envoy release owner | bundled release cleanup removes its cluster leftovers; external remains |
| Envoy AI Gateway CRDs/controller | cluster | external; chart is optional | yes | selected AI Gateway release owner | bundled regular-template CRDs follow the chart uninstall; external CRDs remain |
| shared AI Gateway `Gateway`/`GatewayClass` | cluster + provider namespace | provider chart | no; they are provider-owned names | provider chart | removed by pre-delete cleanup where provider-managed Gateway was enabled |
| LWS CRD/controller/webhooks | cluster | external; chart is optional | yes | LWS release owner | follow LWS owner; existing LWS prevents a second bundled controller |
| KEDA / Prometheus Adapter | cluster | platform/external | yes | platform | never removed by provider uninstall |
| Provider Deployment, ServiceAccount, RBAC, admission webhook | provider namespace/cluster RBAC | provider chart | no | provider chart | removed by provider uninstall |
| `Instance` and KServe workload objects | user namespaces | OpenEverest/provider | no | reconciled from Instances | Instances and serving resources are not explicitly deleted by provider uninstall |

## Sharing and conflict policy

### cert-manager

- **Sharing:** supported. Most clusters should use an existing installation.
- **Policy:** `cert-manager.enabled` must remain false when cert-manager is
  already installed.
- **Current behavior:** a simultaneous install can race cert-manager webhook
  readiness during the KServe resource install.
- **Preflight:** requires an existing cert-manager API/controller and warns when
  its version is not the one in the compatibility matrix.

### KServe CRDs and controllers

- **Sharing:** the CRDs can be shared, but there must be one controller/webhook
  owner for the KServe APIs.
- **Policy:** if controllers are external, set
  `kserveResources.enabled=false`, `kserveLlmisvcResources.enabled=false`, and
  `kserveCRDs.install=false`.
- **Shared-object policy:** choose either the provider object hook or the
  platform for `ClusterServingRuntime`s, `ClusterStorageContainer`s, and LLM
  presets.
- **Current behavior:** the CRD hook uses server-side apply with the
  `provider-kserve-crds` field manager and fails on conflicts instead of
  force-adopting another manager's fields. It extracts the Gateway Inference
  Extension and llm-d CRDs from KServe's controller resources chart and marks
  them as retained because they are shared APIs, not controller-owned
  resources. The shared serving-object hook uses client-side apply because
  KServe's webhook owns/defaults fields inside the
  `LLMInferenceServiceConfig` catalog.
- **Preflight:** blocks a chart-owned install when another KServe controller is
  active or a CRD is not owned by the provider's KServe field manager. External
  mode requires the supported controller images and all KServe CRDs.

### Envoy Gateway and Gateway API

- **Sharing:** an existing Envoy Gateway is allowed only when the required
  Gateway API, Backend, EnvoyPatchPolicy, and extension-manager features match
  the AI Gateway values.
- **Policy:** if Envoy Gateway already exists, disable the provider
  `envoy-gateway` subchart and configure the external controller with the
  extension-manager contract in `values.yaml`.
- **Preflight:** verifies the Gateway API/Envoy Gateway CRDs and external
  controller before enabling `aiGateway.enabled`, and warns when the controller
  is not the tested version. On an upgrade that
  enables the bundled Envoy Gateway, the CRDs must already exist because Helm
  does not install subchart CRDs on upgrade.

### Envoy AI Gateway

- **Sharing:** one compatible AI Gateway controller may serve the shared
  Gateway. A second provider-bundled controller is not allowed.
- **Policy:** if it is external, disable `envoy-ai-gateway.enabled`; keep
  `aiGateway.enabled=true` only to make the provider render routes and
  credentials for the configured Gateway.
- **Preflight:** verifies the `AIGatewayRoute`, `AIServiceBackend`, and expected
  policy APIs when the controller is external.

### LWS

- **Sharing:** supported through a single external or provider-bundled
  installation. Its webhook configurations and controller are cluster-wide.
- **Policy:** keep `lws.enabled=false` when the cluster already has LWS.
- **Preflight:** blocks a second LWS controller when the chart manages LWS and
  requires the LWS CRD before enabling the bundled controller on upgrade.
  Instance-level validation of `workerCount` is a separate follow-up.

### KEDA and Prometheus Adapter

- **Sharing:** platform-owned and shared.
- **Policy:** the provider does not install them. Selecting the corresponding
  actuator does not make their absence valid.
- **Follow-up:** validate actuator CRDs, controller availability, and metric
  reachability when an Instance selects autoscaling.

## Lifecycle and uninstall

### Install ordering

The provider-managed path relies on this order:

1. OpenEverest core and its CRDs.
2. cert-manager with CRDs.
3. KServe CRDs through the pre-install hook.
4. KServe and optional controller subcharts.
5. provider admission and reconciliation Deployment.
6. KServe shared objects through the post-install hook after controllers are
   available.

The provider-generated `Instance` resources can be created only after the
`Provider` registration and KServe shared objects are ready.

### Upgrade ordering

The current provider-managed upgrade performs:

1. a pre-upgrade KServe CRD hook at the chart's pinned KServe version;
2. controller chart updates;
3. provider chart updates;
4. a post-upgrade shared-object hook.

This ordering is deterministic, but it is not yet a supported compatibility or
rollback guarantee. M1.4 will add upgrade/rollback E2E evidence.

### Uninstall ordering

The chart's uninstall hooks are best-effort:

- remove a provider-managed AI Gateway `Gateway` and `GatewayClass` before
  Envoy Gateway stops, allowing the proxy and LoadBalancer to be removed;
- remove LLM presets after the KServe controller stops, unless
  `LLMInferenceService` objects still use them;
- remove leftover Envoy Gateway cluster RBAC/webhook resources;
- retain KServe CRDs, `ClusterServingRuntime`s, `ClusterStorageContainer`s,
  Instances, and serving resources.

After uninstall:

- existing workloads are not automatically deleted;
- they stop receiving provider-owned reconciliation;
- a reinstall must be able to adopt and reconcile the surviving resources;
- platform-owned dependencies continue to run.

Do not interpret uninstall retention as a backup or rollback mechanism. Backup,
restore, and cross-version recovery are separate contracts.

## Preflight coverage

The chart's read-only preflight hook consumes the compatibility matrix and
enforces these checks:

| Check | Blocking condition |
|---|---|
| Kubernetes | older than the documented minimum |
| OpenEverest | required CRDs or controllers are missing |
| KServe CRDs | missing in external mode or already owned by another manager in provider-managed mode |
| KServe controllers | second controller installation or incompatible version |
| cert-manager | missing CRDs/webhook when KServe controllers need certificates |
| Gateway API | AI Gateway enabled without the required API version/features |
| Envoy Gateway | AI Gateway enabled with a second controller, no controller, or missing Gateway API |
| Envoy AI Gateway | required route/backend/policy APIs missing |
| LWS | bundled controller collides with another LWS controller |
| Provider catalog | an existing Instance cannot be represented by the target Provider spec |

Other version differences (newer Kubernetes, another OpenEverest, cert-manager, Envoy
Gateway or Envoy AI Gateway version) are warnings: they were not tested with the
release, which does not mean they fail. External KServe controllers must match,
because the provider is built against their API.

KEDA/HPA reachability, LWS selection on an individual Instance, and actual
air-gap registry reachability are follow-up runtime/installation checks rather
than claims made by the current hook.

Errors must name the detected resource/version, required version, ownership
choice, and remediation. Warnings should be reserved for choices that can run
safely but are not covered by provider-kserve E2E evidence.
