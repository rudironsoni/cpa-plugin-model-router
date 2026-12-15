# Qualify one credential and physical model at a time

Use Python 3.9+ with the standard library. Run the offline suite from the repository root with `python3 -B -m unittest discover -s tools -v`. It uses a temporary loopback HTTP server and a fake client key.

Create a private `targets.json` array with exact router catalog identities. Use the credential index, never a provider token, API key or management key. The manifest fields appear in the generated config and report.

```json
[
  {"provider":"example","auth_index":"0123456789abcdef","model":"model-one"},
  {"provider":"example","auth_index":"0123456789abcdef","model":"model-two"}
]
```

Generate a plugin config fragment offline.

```sh
umask 077
python3 tools/qualify.py generate targets.json > probes.json
```

Use the generated `credential_pools` under `plugins.configs.model-router` on an isolated local CPA instance. Each generated alias has one exact credential, one physical model and one router attempt. Check for collisions and confirm the loaded routes before running. Keep existing production pools separate. The utility never edits CPA.

To spend inference quota, supply a local client key through the `CPA_API_KEY` environment variable. Replace the alias with one from the fragment and specify the instance's port. Repeat `--alias` for each additional target to allow. The client only contacts 127.0.0.1 over HTTP and follows no redirects. CPA itself can contact external providers.

```sh
python3 tools/qualify.py run targets.json --port 8318 --allow-inference \
  --alias pool-probe-REPLACE --context-chars 8192 > report.json
```

Each alias receives up to four synthetic Messages requests in order. The checks require a complete SSE reply, a forced tool call with exact arguments, recall of a random simulated tool result, and retrieval of a random marker before filler. No tool runs. Padding is measured in characters (1,024 to 1,000,000). Passing establishes recall for that sample only. Increase it to exercise longer inputs.

Exit 0 means every selected target passed. Exit 1 means at least one failed, with `failed_at` identifying its first failing stage. Exit 2 indicates invalid input. Treat missing, incomplete or stale results as unqualified. Before manually approving an `eligible: true` tuple, confirm its provider, auth index and physical model in the router trace. The API echoes the alias and cannot independently attest the physical target. These checks do not qualify Auto Mode reviewers or establish comparative quality. Remove temporary pools after testing.
