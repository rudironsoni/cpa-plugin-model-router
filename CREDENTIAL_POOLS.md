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

## Native primary and model fallback

For a provider with a native alias, the first model in a target may be the exact pool alias. For example, with a native mapping from `primary-chat` to `primary-source`, use `models: [primary-chat, shared]` in the `primary-chat` pool. The gateway resolves the first entry on the selected provider. The plugin can still try `shared` after a retryable failure before output. The provider catalog must advertise the alias.

For a first entry equal to the pool alias, `quota-optimized` or `qualified_only` uses the physical OAuth model for scoring, approval, cooldown and deduplication. Keep physical IDs in approval records and sibling targets. The host receives the published alias and the selected credential. This requires pinned selection. Do not set `native: true` on this optimized primary.

CLIProxyAPI 8.1.27 lists only published IDs. For these primaries, the plugin calls `host.auth.get` for each matching credential. This callback exposes the complete credential JSON to the plugin in memory. It reads only the index and alias metadata, clears the response buffers and does not persist the record. Use only with a trusted plugin. Channel lookup uses the same local management key and loopback address as Quota Pilot for `GET /v0/management/oauth-model-alias`. An account rule takes precedence. An unreadable account, conflicting rules or an unresolved source excludes the primary. Keep explicit physical targets for runtime-only credentials and plugin-generated aliases.

The plugin checks the source again before dispatch. Host reload and execution are separate operations. Drain traffic during mapping changes to avoid a race with host reload. A native alias can also remain callable when the plugin is disabled. Apply provider restrictions in the gateway before enabling a native alias.

## Selection

Use the gateway's OAuth Model Aliases editor for a one-to-one mapping. Keep that alias out of credential pools. For a single unrestricted `quality-first` target with one model, the router now delegates credential choice, retries, cooldowns and affinity to CLIProxyAPI in one host call. Account filters, qualification, quota buckets and model-aware strategies keep their pool policy.

- Use registered provider keys and exact upstream IDs. The plugin reads the credential model catalog and supplemental health on each request. CPA retains final authority over availability. Missing inventory fails closed. A target can specify a quoted `auth_index` or require a catalog marker via `requires_model`. A marker is a capability hint and cannot establish a subscription tier.
- Other pools pin a credential and provider by default. In quality-first mode, new sessions use descending priority, then target order, then stable credential index and model order. Put equally acceptable sibling models together. Split lower-quality options into lower priority targets. There is no automatic quality assessment.
- A valid successful binding wins first, followed by siblings on its account. The key hashes caller scope and alias with the session, parent and agent identities from the CLIProxyAPI SDK. The SDK gives Claude Code session headers precedence over body metadata. An account ID alone does not bind a session. Anonymous requests without a session do not bind. Expiry is sliding. A restart or pool/approval edit clears state. Each in-memory table holds at most 16,384 entries.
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

## Quota Pilot and provider rotation

Set `strategy: quota-pilot` on a pool to rotate new sessions across distinct eligible providers at each priority. For example, two Codex accounts and two Antigravity accounts get one provider turn each alongside a single xAI account. Follow-ups keep the successful model and credential without consuming another turn. Rotation is independent for each alias, in memory, and resets on a pool edit or restart. The number of successful requests can differ between providers because session lengths and fallback rates vary.

The plugin reads Quota Pilot's account order, availability and rest state from the local schema 1 snapshot. Quota Pilot 0.4.1 ranks Codex and Claude accounts only. Within a supported provider, it prefers usable accounts according to its quota windows and reset order. Blocked accounts are excluded. Resting and low-quota accounts move to the end for new sessions. Other providers use recent request counts within their turn. Native targets still delegate account selection to CPA. The router does not call Quota Pilot's scheduler on behalf of pinned targets or import its session bindings.

This opt-in strategy assumes a trusted local CPA listening at `127.0.0.1:8317`. It reads `~/.config/cliproxyapi/management.key` to authenticate to `/v0/management/quota-pilot/snapshot`. Use it only when that listener is your CPA service. It ignores proxy settings and refuses redirects. Successful reads are cached for 15 seconds. Missing credentials, invalid snapshots and timeouts fall back to rotation and recent load, with a new read on demand after five seconds. The management pools endpoint reports the last read status and matched account count. An unavailable snapshot does not disable CPA's own health checks.

Set `max_attempts` high enough to reach the intended fallback tiers. Each failed dispatch consumes an attempt. A higher limit can increase worst-case latency. Existing qualifications, cooldowns and no-replay stream rules still apply.

## Quota-aware allocation across providers

Set `strategy: quota-optimized` to consume the optional `allocation` object in a schema 1 Quota Pilot snapshot. The same endpoint, authentication, 750 ms timeout and fallback apply. Snapshots expire at most one minute after generation. The router uses the original Quota Pilot plan if the allocation is missing, empty or has an unsupported mode.

- Set `allocation.mode` to `shadow` in the snapshot producer to compare the proposed first choice with the original routing decision. Only the original plan runs. This comparison never sends an extra request.
- Set it to `active` to dispatch the optimized plan. Return the pool strategy to `quota-pilot` to ignore the allocation entirely. Allow up to 15 seconds for a cached snapshot to expire.

Each row matches an exact `provider` and `auth_index`. Missing or empty `models` means every model on that account. Otherwise the list contains exact upstream model IDs. The router applies every matching constraint, including account and model limits from different buckets. A `blocked` row removes the candidate even on a bound session. A `reserve` row moves it behind normal candidates within its priority tier for new sessions. The lowest valid score (0–100) among ready and reserve rows wins. Unknown rows contribute no limit. Without any known score the router uses 50. For `native: true`, the router can exclude a model if every account is blocked, but CPA still controls which individual account serves a dispatch.

The router keeps eligible bindings and then tries sibling models on that credential. For new sessions, explicit priority outranks quota score. Within the selected tier, each eligible provider gains ten points per missed turn until selected. A provider with many models gains the same credit as a provider with one. Equal scores retain Quota Pilot's rotation and account order. These credits apply per alias, provider and priority in memory. Qualification, cooldown, deduplication and attempt limits remain in force.

The authenticated pools response includes `quota_pilot.mode` and cumulative in-memory shadow counts `comparisons` and `differences`. A difference includes a changed credential even if provider and model match. The `recommended` and `actual` objects show only the provider and model of the last proposed and selected first choices, before dispatch retries. An empty choice means no eligible candidate. The mode reports `fallback` after a missing or unsupported allocation and `quota-pilot` before the first optimized plan.
