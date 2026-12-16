# Persona 4 — Security & Compliance Engineers

**Who:** security and compliance engineers responsible for how models are
exposed and governed across teams.

**What they value:** every team reaches models through a controlled **LLM
gateway**, with guardrails, rate limits, and a shared model pool — so access is
auditable and safe by default.

**Guiding principle:** models are not reachable directly; the gateway is the
policy enforcement point.

> The provider now implements a shared AI Gateway path with per-model API keys
> and token quotas. Network isolation, consumer/team management, guardrails,
> persistent request audit, and judge enforcement remain incomplete. These
> gaps are captured separately below so gateway controls are not confused with
> production-grade policy and governance.

---

## 4.1 Force all model traffic through an LLM gateway

**Status:** Partial — `externalAccess: EnvoyAIGateway` provisions the shared
gateway route and authentication, but direct in-cluster access is still
possible.

As a security engineer, I want every request to a model to pass through a managed
LLM gateway, so that I have one place to apply auth, logging, and policy.

**Acceptance criteria**
- When gateway routing is enabled, the model is reachable **only** through the
  gateway (direct pod/Service access is restricted).
- The gateway terminates and authenticates client traffic.

**Provider mapping (today)**
```yaml
topology:
  type: llm
  parameters:
    externalAccess: EnvoyAIGateway
```

`enableGatewayRouting` controls KServe's Gateway API scheduler/routing path; it
does not by itself select the shared Envoy AI Gateway.

**Gap to close:** provider-emitted NetworkPolicy for a gateway-only mode, so
direct access to the KServe workload Service is denied.

---

## 4.2 Rate-limit and quota per team/consumer

**Status:** Partial — per-model token quotas exist; team/RPM/concurrency controls
do not.

As a compliance engineer, I want per-team rate limits and token/RPM quotas at the
gateway, so that one consumer cannot exhaust shared capacity or budget.

**Acceptance criteria**
- Limits are expressible per API key / team / route (RPM, tokens/min,
  concurrency).
- Exceeding a limit returns a standard 429 and is recorded.

**Provider mapping (today)**
```yaml
topology:
  type: llm
  parameters:
    externalAccess: EnvoyAIGateway
    tokenLimitPerHour: 100000
```

With Redis-compatible rate limiting configured on Envoy Gateway, the provider
creates a per-model policy keyed by API key ID and the served model. The
allowance counts input and output tokens and returns 429 when exhausted.

**Gap to close:** per-team/application identities, RPM/concurrency limits,
custom windows, shared budgets, and explicit Redis outage behavior.

---

## 4.3 Shared model pool behind one endpoint

**Status:** Partial — one Gateway can route multiple named models; consumer
scoping remains limited.

As a security engineer, I want teams to consume from a governed pool of models
behind a single gateway endpoint, so that access is centralized and models can be
swapped without changing clients.

**Acceptance criteria**
- Multiple backing models are addressable by `model` name through one gateway.
- Adding/removing a model from the pool does not change client configuration.
- Access to specific models can be scoped per consumer.

Each opted-in Instance gets an `AIGatewayRoute` for its served model name, so
clients keep one Gateway endpoint and choose a backend through the OpenAI
`model` field. The provider's current API key is owned by one model; the
`plugin-user-management` path is intended to own additional consumer keys and
multi-model grants.

**Gap to close:** complete cross-model grant management, key expiry/rotation,
and a first-class organization/team policy model.

---

## 4.4 Input/output guardrails for LLMs

**Status:** Gap.

As a compliance engineer, I want prompt and response guardrails (PII redaction,
toxicity, jailbreak, topic policy), so that unsafe content is blocked before it
reaches the model or the user.

**Acceptance criteria**
- Guardrail checks run on requests and responses at the gateway.
- A blocked request is rejected with a policy reason and audit record.
- Guardrail policy is configurable without redeploying the model.

**Gap to close:** a guardrails hook (e.g. a filter/extension on the Inference
Gateway) exposed as opt-in provider config referencing a guardrails service.

---

## 4.5 LLM-as-judge evaluation on the path

**Status:** Gap.

As a security engineer, I want an LLM judge to score or gate responses (safety,
policy adherence), so that risky outputs are caught in production, not just in
eval.

**Acceptance criteria**
- Responses can be routed through a judge model that scores against policy.
- The judge decision (allow/flag/block) is recorded and optionally enforced.
- The judge is itself a governed model in the pool.

**Gap to close:** a response-stage extension that calls a judge Instance and
enforces its verdict; reuse the guardrails hook from 4.4.

---

## 4.6 Restrict who and where can reach a model

**Status:** Partial.

As a security engineer, I want to constrain network access to a model, so that
only approved callers or CIDRs can reach it.

**Acceptance criteria**
- `LoadBalancer` exposure can be limited to allowed source CIDRs.
- In-cluster access can be constrained by NetworkPolicy.

**Provider mapping (today)**
```yaml
components:
  llmEngine:
    service:
      serviceType: LoadBalancer
      loadBalancerService:
        sourceRanges: [10.0.0.0/8]
```

**Gap to close:** provider-emitted NetworkPolicy so only the gateway (or named
namespaces) can reach `ClusterIP` workloads.

---

## 4.7 Auditability and traceability

**Status:** Partial — the authenticated API key ID reaches Gateway metrics, but
persistent call audit and access logs are not wired.

As a compliance engineer, I want every model call attributable to a consumer with
an audit trail, so that I can answer "who called which model with what" for
reviews and incidents.

**Acceptance criteria**
- Requests carry a consumer identity from gateway auth.
- Access logs (consumer, model, timestamp, decision) are emitted to a sink.
- Guardrail/judge decisions appear in the same trail.

**Gap to close:** structured access/audit logging tied to the key ID and model,
with retention and redaction. `plugin-audit` covers OpenEverest control-plane
events; inference calls need a separate data-plane pipeline.
