# ADR 0001: KServe CRD and shared-controller ownership

- **Status:** Accepted
- **Decision owner:** provider-kserve
- **Scope:** KServe CRDs, controller charts, shared serving objects, and optional
  cluster-scoped dependencies

## Context

The provider chart must work in a fresh standalone install while also respecting
clusters where the platform already owns KServe, Envoy Gateway, LWS, or
cert-manager. KServe's CRD charts are large enough that packaging them in Helm's
`crds/` directory is undesirable, and Helm does not upgrade CRDs from that
directory. Cluster-scoped CRDs and controllers cannot have two active owners.

The provider previously used server-side apply with `--force-conflicts` for
KServe CRDs and shared serving objects. That made a missing conflict visible only
after Helm had entered its mutating install/upgrade phase and allowed the
provider to take fields from another manager.

## Decision

Keep two explicit ownership modes:

### Provider-managed mode

The provider chart owns:

- the KServe CRD hook and its `provider-kserve-crds` field manager;
- both bundled KServe controller charts when their values are enabled;
- the KServe shared serving objects applied with the `provider-kserve` field
  manager when `kserveRuntimeConfigs` or `llmPresets` are enabled;
- optionally, cert-manager, Envoy Gateway, Envoy AI Gateway, and LWS when their
  chart toggles are enabled.

The chart keeps the CRD hook instead of introducing a separate bootstrap chart.
This avoids another release to coordinate, remains compatible with Helm and
GitOps values, and avoids the 1 MiB release-Secret pressure from packaging all
CRDs with the chart.

### Platform-managed mode

The platform owns the same resources and the provider chart is configured with
the corresponding toggles disabled:

- `kserveCRDs.install=false`;
- `kserveResources.enabled=false`;
- `kserveLlmisvcResources.enabled=false`;
- `kserveRuntimeConfigs.enabled=false` and `llmPresets.enabled=false` when the
  platform owns shared objects;
- optional controller toggles disabled.

The provider's preflight verifies that required APIs/controllers exist at the
supported versions before the provider can install.

## Enforcement

1. The pre-install/pre-upgrade hook checks CRD field-manager ownership and
   controller identity before the KServe CRD hook runs.
2. KServe CRD apply uses strict server-side apply and does not use
   `--force-conflicts`.
   - A manager conflict fails the hook.
   - The field manager never silently takes fields owned by a platform release.
3. KServe shared serving objects use client-side `kubectl apply`. They are a
   provider-owned catalog, but KServe's webhook legitimately defaults fields
   inside `LLMInferenceServiceConfig` after creation. Client-side apply avoids
   competing with that webhook manager while still reconciling the catalog.
4. On a Helm upgrade, optional controllers whose CRDs are installed only through
   a chart's `crds/` directory must already have those CRDs. The preflight blocks
   an attempted enablement until the operator applies them explicitly.
5. CRDs are retained on provider uninstall.
6. Running `InferenceService`, `LLMInferenceService`, `Instance`, credential,
   and connection resources are retained when the provider release is removed.
7. Air-gapped delivery uses platform-managed mode or a mirrored
   `kserveCRDs.registry`; the hook does not imply public-registry access.

## Upgrade sequencing

Provider-managed upgrades use:

1. read-only compatibility and ownership preflight;
2. KServe CRD server-side apply with the existing field manager;
3. controller chart rollout;
4. provider rollout;
5. shared runtime/preset client-side apply after webhooks are ready.

Optional Envoy/LWS CRDs installed by Helm's `crds/` behavior must be applied
before step 1 when being enabled on an existing release.

## Rejected alternatives

### Bundle CRDs in `charts/provider-kserve/crds/`

Rejected because the chart would exceed the practical Helm release size, and
Helm does not upgrade CRDs from this directory.

### Introduce a separate KServe CRD bootstrap chart now

Rejected for this phase. It improves ownership separation for large fleets, but
adds another release, version, and install order for the same KServe resources.
The existing preflight plus strict field-manager ownership closes the immediate
safety gap. A bootstrap chart may be revisited if CRD lifecycle becomes shared
across multiple providers.

### Continue force-adopting fields

Rejected. It creates a hidden takeover path and makes the preflight policy
non-authoritative.

## Consequences

- Existing provider-managed upgrades continue to use the existing field
  managers and do not need migration.
- A cluster with externally owned CRDs must select platform-managed mode; it can
  no longer rely on the hook taking ownership implicitly.
- Enabling Gateway/LWS/cert-manager features on an existing release may require a
  one-time explicit CRD application, which is now a blocking and actionable
  preflight result.
- M1.3 and M1.4 still need to prove the complete old-release upgrade and rollback
  path; this ADR defines ownership, not version skew support.
