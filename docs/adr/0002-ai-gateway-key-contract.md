# ADR 0002: Envoy AI Gateway key contract

- **Status:** Accepted for M4 implementation
- **Decision owner:** provider-kserve
- **Date:** 2026-12-20
- **Applies to:** provider-kserve, plugin-user-management, and any other writer of AI Gateway key Secrets

## Context

The provider owns serving: an `Instance` and its `AIGatewayRoute` determine
whether a model exists and which model name it serves. Authentication keys
are independent Secret records that the provider's gateway-auth reconciler
turns into one gateway-level credential store and `SecurityPolicy`.

M3 already supports more than one labeled key Secret per model, and
`plugin-user-management` uses that compatibility path to reconcile
per-consumer keys. The previous proposal described the provider-only
one-key-per-model layout and the multi-key extension in separate sections,
which leaves writers to infer the canonical lifecycle and ownership contract.

## Decision

### Source of truth and responsibilities

- provider-kserve owns the serving state, route, aggregated gateway
  credentials, and effective authorization.
- A key writer owns the lifecycle of the Secret records it creates.
- plugin-user-management may create, rotate, and remove consumer keys. It is
  not on the request path and is optional.
- A key Secret created without the plugin remains usable when it satisfies this
  contract.
- Deleting a consumer key must never change the model or another consumer's
  key.

### Secret identity

One Secret represents one API key. The Secret must be in the namespace that
contains every model it names. Its keys are private to this provider, so
they sit under `kserve.providers.openeverest.io/`, the prefix of the
`kserve` Provider; releases before the OpenEverest 2.0 rename used
`openeverest.io/`, which core reserves for its own keys, and the provider no
longer reads those:

```yaml
apiVersion: v1
kind: Secret
type: Opaque
metadata:
  name: <writer-specific-name>
  namespace: <model-namespace>
  labels:
    kserve.providers.openeverest.io/ai-gateway-key: "true"
    kserve.providers.openeverest.io/ai-gateway-key-owner-kind: application
    kserve.providers.openeverest.io/ai-gateway-key-owner-name: invoice-service
    app.kubernetes.io/managed-by: <writer>
  annotations:
    kserve.providers.openeverest.io/ai-gateway-key-id: k_vy7...
    kserve.providers.openeverest.io/ai-gateway-models: team-a/chat,team-a/code
  ownerReferences:
    - <at least the Instance owner when the key is model-scoped>
data:
  api_key: <base64-encoded printable ASCII credential>
```

| Field | Contract |
|---|---|
| `kserve.providers.openeverest.io/ai-gateway-key=true` | Required selector. Other Secret records are ignored. |
| `kserve.providers.openeverest.io/ai-gateway-key-owner-kind` | Required producer metadata. Supported vocabulary: `instance`, `user`, `team`, or `application`. The renderer does not treat the owner as an OpenEverest user. |
| `kserve.providers.openeverest.io/ai-gateway-key-owner-name` | Required producer metadata. It must be a valid Kubernetes label value and identifies the owner within its kind. |
| `kserve.providers.openeverest.io/ai-gateway-key-id` | Required, stable, non-secret identity matching `^k_[a-z0-9]+$`. It must be random and unique among active keys. |
| `kserve.providers.openeverest.io/ai-gateway-models` | Required comma-separated `<namespace>/<instance>` refs, sorted and de-duplicated. Every ref must use the Secret's namespace. |
| `data.api_key` | Required key material. It must be printable ASCII without spaces and unique among active keys. |
| `app.kubernetes.io/managed-by` | Identifies the writer for update and deletion ownership. |
| `ownerReferences` | Model-scoped writers should set the referenced `Instance` as owner. The exact reference is writer-owned. |

The provider's key renderer currently enforces the selector, key ID syntax,
key value presence, model resolution, same-namespace rule, and collisions. A
producer is still responsible for complete owner metadata because the current
renderer only uses that metadata for external inventory and does not
authenticate by owner kind or name.

The legacy provider Secret remains canonical:

```yaml
metadata:
  name: <instance>-ai-gateway-key
  labels:
    kserve.providers.openeverest.io/ai-gateway-key: "true"
    kserve.providers.openeverest.io/ai-gateway-key-owner-kind: instance
    kserve.providers.openeverest.io/ai-gateway-key-owner-name: <instance>
    app.kubernetes.io/managed-by: provider-kserve
  annotations:
    kserve.providers.openeverest.io/ai-gateway-key-id: k_<16 base32 characters>
    kserve.providers.openeverest.io/ai-gateway-models: <namespace>/<instance>
data:
  api_key: <oe_sk_...>
```

Its name, key ID, key value, owner reference, route, and connection details
must survive an upgrade. The provider never renames or migrates this Secret.

### Lifecycle contract

M4.1 uses these optional annotations:

| Annotation | Value |
|---|---|
| `kserve.providers.openeverest.io/ai-gateway-key-state` | `active` or `revoked`; absent means `active` for legacy compatibility. |
| `kserve.providers.openeverest.io/ai-gateway-key-expires-at` | RFC 3339 UTC timestamp. At or after this instant the key is inactive. |

The provider renderer consumes these fields on every reconciliation. Missing
state is equivalent to `active`, and missing expiry is unbounded. A `revoked`
record or an expired record does not reach the aggregated gateway credentials.

Revocation has two supported forms:

1. Immediate removal: delete the Secret. It becomes inactive on the next
   gateway-auth reconcile.
2. Retained revocation: set the state to `revoked`. Keep the Secret only when
   its writer needs an audit record; key material remains a Secret and must be
   scrubbed by the writer when no longer needed.

Rotation with overlap is represented by two independent Secret records:

1. Create the replacement key with a new random ID and value.
2. Keep the old key active and set a future expiry on it.
3. Optionally revoke or delete the old key earlier, never the replacement.

There is no implicit overlap. Missing `expires-at` means the old key remains
active until explicitly revoked or deleted. An in-place value update, such as
the existing plugin reset flow, keeps its stable key ID but cannot provide
overlap; the old value stops working when the gateway-auth reconcile observes
the update.

### Resolution and fail-closed behavior

- Only routes attached to the configured shared Gateway supply model
  identities.
- A Secret grants access only to `AIGatewayRoute` model names resolved from its
  Instance refs.
- A ref in another namespace is denied. Cross-namespace grant support needs a
  future explicit authorization mechanism; it is never inferred from labels.
- An unresolved model ref grants nothing.
- A served model name owned by multiple routes grants nothing.
- Any ID or key-value collision among otherwise renderable records excludes
  every colliding key. It must never invalidate the whole Gateway policy.
- Missing, malformed, revoked, expired, or colliding keys fail closed.
- Raw key material is never included in status, logs, events, warnings, or
  rendered metadata.

### Plugin boundary and RBAC

plugin-user-management stores the desired consumer as an `InstanceUser` and
copies the generated or user-supplied credential into a key Secret in the
same namespace. The key Secret is owned by the model `Instance` and labeled
with the consumer name as owner metadata.

The plugin controller requires:

- OpenEverest API authorization to operate on the target Instance;
- get access to the Instance for ownership information;
- get/list/watch and create/update/delete access to Secrets;
- get access to the model's connection Secret; and
- read access to key Secrets so it can discover non-plugin consumers without
  taking ownership of them.

The provider requires cluster-wide read/watch access to key Secrets and routes
and write access to its generated gateway credentials and
`SecurityPolicy`. Only the provider renders effective gateway authorization.

## Compatibility examples

### Pre-M4 provider key

The existing `<instance>-ai-gateway-key` has no lifecycle annotations. The
missing state is interpreted as `active`, and the missing expiry is
unbounded. It therefore keeps exactly the same key, route, connection details,
and effective authorization after M4.

### Plugin-managed consumer

The plugin writes `<instance>-api-key-<hash>`, sets
`owner-kind=user`, `owner-name=<InstanceUser username>`,
`managed-by=plugin-user-management`, and owns the Secret through the
`Instance`. Resetting the user's credential updates the key value in place
while retaining the key ID. Deleting the `InstanceUser` deletes only that key.

### Independently written key

An external controller may use any name that does not collide with the
provider's reserved `<instance>-ai-gateway-key` name. It must set all required
contract metadata and either own the Secret correctly or define its lifecycle
outside the provider. The provider neither adopts nor rewrites that Secret.

## Consequences

- The request path is unchanged: Envoy authenticates the key and forwards a
  non-secret key ID; KServe remains behind the Gateway.
- Existing one-key-per-model Instances require no migration.
- Consumers can be added or removed without changing the model route.
- Provider status and connection details continue to expose the model's
  legacy provider key. Consumer key IDs and values belong to their writer and
  are not copied into `Instance` status.
- Full cross-namespace grants are deliberately out of scope.
- Quota and audit identities remain the stable key ID, never key material or
  an assumed user identity.

## Rejected alternatives

- **One Secret containing several keys:** increases conflict and revocation
  coupling and makes ownership unclear.
- **Putting the consumer identity in the API key value:** exposes identity
  through a secret and requires parsing untrusted material.
- **Granting by served model name in the key Secret:** lets a model rename
  change authorization accidentally.
- **Implicit cross-namespace access:** turns Secret write access in one
  namespace into a grant for another tenant.
- **Provider-owned migration of every external key Secret:** would take
  ownership away from plugin and application controllers and blur the
  lifecycle boundary.
