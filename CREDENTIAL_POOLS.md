# Credential pools

This fork adds an opt-in executor to CPA Model Router. It runs inside stock CLIProxyAPI using host callbacks. Build with `make build` on the target architecture. The fork uses the same plugin ID as upstream. Keep one copy of the binary and a backup of the existing config. An upstream store update can replace this build.

Start with a unique staging alias under `plugins.configs.model-router`. Keep your existing `routes` and management settings. Confirm behavior on a separate local instance before moving a live alias. Avoid registering the same alias through multiple routers or leaving native aliases that could bypass the pool. To roll back, remove the new fields and restore the old binary and mappings.

```yaml
credential_pools:
  - alias: staged-sonnet
    strategy: quality-first
    cooldown_seconds: 60
    affinity_seconds: 3600
    max_attempts: 8
    targets:
      - provider: codex
        requires_model: gpt-6.1-terra
        models: [gpt-6.1-terra, gpt-5.6-terra]
      - provider: antigravity
        models: [gemini-4-hydrogen-medium, gemini-4-hydrogen]
      - provider: copilot
        models: [copilot/fusion-standard]
        priority: -5
        qualified_only: true
      - provider: openai-compatible-example
        native: true
        priority: -10
        models: [vendor/large, vendor/small]
      - provider: freehub
        priority: -20
        qualified_only: true
        dedup_key: flash
        models: [deepseek-v4.1-flash-free]
      - provider: cpa-freetier-plugin
        priority: -20
        qualified_only: true
        dedup_key: flash
        models: [deepseek-v4.1-flash-free]
pool_approvals: []
```

## Selection

- Use registered provider keys and exact upstream IDs. The plugin reads the credential model catalog and supplemental health on each request. CPA retains final authority over availability. Missing inventory fails closed. A target can specify a quoted `auth_index` or require a catalog marker via `requires_model`. A marker is a capability hint and cannot establish a subscription tier.
- The default pins a credential and provider. In quality-first mode, new sessions use descending priority, then target order, then stable credential index and model order. Put equally acceptable sibling models together. Split lower-quality options into lower priority targets. There is no automatic quality assessment.
- A valid successful binding wins first, followed by siblings on its account. The key hashes caller scope, alias, session, parent and agent identity when available. Anonymous requests without a session do not bind. Expiry is sliding. A restart or pool/approval edit clears state. Each in-memory table holds at most 16,384 entries.
- Within a priority, `quota-aware` prefers fewer recent CPA requests after cooldown filtering. Missing counters count as zero. This estimates load, without predicting remaining tokens or the earliest reset. `latency-first` explores unmeasured candidates and ranks completed durations using a 25% moving average. Long streams include generation time.
- Set `native: true` to delegate account selection to CPA and its scheduler plugins, including Quota Pilot if installed. Only the provider and model are sticky here. Pinned targets override native credential selection. Native targets cannot enforce account filters, approvals or buckets. Never rely on a scheduler plugin to override a pin.
- Every distinct provider, credential and model is attempted at most once per request. Give equivalent single-model catalog entries a shared `dedup_key` to spend one attempt across them. Cooling and unapproved entries spend no attempts. Distinct accounts otherwise remain independent. The attempt cap counts plugin dispatches. CPA may have its own retry policy.
- Ordinary retryable failures cool the credential/model pair. A 429 can cool a named `bucket` on that credential, shared across aliases. A credential-scoped 429, 401 or 402 cools the pinned credential. Explicit `provider_unavailable` cools a provider. Host retry hints override the configured interval up to 30 days. Fallback follows existing status rules and never replays emitted payloads.
- The classifier name `claude-sonnet-5` is reserved for the existing reviewer. Pools are terminal and cannot reference other router aliases. Review eligibility and parallel reviews stay with Auto Mode Review. CPA usage hooks may observe physical model names. Verify integrations that depend on the original alias separately.

## Qualification

Use the [loopback probe utility](tools/README.md) with an isolated gateway. For each confirmed tuple, add an entry like the following under `pool_approvals` and choose a conservative context limit supported by the upstream. Probe padding in characters does not measure tokens.

```yaml
pool_approvals:
  - provider: copilot
    auth_index: "REPLACE_WITH_VERIFIED_INDEX"
    model: copilot/fusion-standard
    context_tokens: 8192
```

The opt-in gate matches the exact tuple. It budgets one token per raw JSON byte plus the largest explicit output limit, rejects recognized media, and does not account for hidden provider overhead. Keep approvals private and remove stale entries when access or model behavior changes. Apply the gate consistently to every route that must be restricted. It does not govern direct model requests.

The authenticated management route `GET /plugins/model-router/pools` returns configuration counts without credential IDs. Edit pools in YAML. The existing dashboard editor manages classic routes. Run `make check`, `python3 -B -m unittest discover -s tools -v` and `CPA_SOURCE=/path/to/CLIProxyAPI go test -tags integration -run '^TestCredentialPoolsWithCLIProxyAPI$'` to verify the fork with mock upstreams.
