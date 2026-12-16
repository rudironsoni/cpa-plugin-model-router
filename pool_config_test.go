package main

import (
	"net/http"
	"reflect"
	"strings"
	"testing"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

const samplePoolConfig = `
credential_pools:
  - alias: " Chat "
    targets:
      - provider: " CoPilot "
        auth_index: " account-X "
        requires_model: " eligible "
        models: [" A ", B]
        priority: -10
        bucket: " shared "
        qualified_only: true
      - provider: codex
        native: true
        models: [C]
pool_approvals:
  - {provider: Copilot, auth_index: account-X, model: A, context_tokens: 64000}
`

func TestCredentialPoolStandalone(t *testing.T) {
	cfg, err := decodeRouterConfig([]byte(samplePoolConfig))
	if err != nil {
		t.Fatal(err)
	}
	want := credentialPool{Alias: "Chat", Strategy: "quality-first", CooldownSeconds: 60, AffinitySeconds: 3600, MaxAttempts: 8,
		Targets: []poolTarget{
			{Provider: "copilot", AuthIndex: "account-X", RequiresModel: "eligible", Models: []string{"A", "B"}, Priority: -10, Bucket: "shared", QualifiedOnly: true},
			{Provider: "codex", Native: true, Models: []string{"C"}},
		},
	}
	if len(cfg.Routes) != 0 || !reflect.DeepEqual(cfg.Pools, map[string]credentialPool{"chat": want}) {
		t.Fatalf("unexpected config %#v", cfg)
	}
	if !reflect.DeepEqual(cfg.Approvals, []poolApproval{{Provider: "copilot", AuthIndex: "account-X", Model: "A", ContextTokens: 64000}}) {
		t.Fatalf("unexpected approvals %#v", cfg.Approvals)
	}
	for _, strategy := range []string{"quota-aware", "latency-first"} {
		raw := strings.Replace(samplePoolConfig, "    targets:", "    strategy: "+strategy+"\n    cooldown_seconds: 12\n    affinity_seconds: 99\n    max_attempts: 2\n    targets:", 1)
		cfg, err = decodeRouterConfig([]byte(raw + "routes: [{alias: separate, models: [A]}]\n"))
		p := cfg.Pools["chat"]
		if err != nil || p.Strategy != strategy || p.CooldownSeconds != 12 || p.AffinitySeconds != 99 || p.MaxAttempts != 2 || len(cfg.Routes) != 1 {
			t.Fatalf("config=%#v, err=%v", cfg, err)
		}
	}
}

func TestCredentialPoolInvalid(t *testing.T) {
	const prefix = "credential_pools:\n  - alias: chat\n"
	const target = "    targets: [{provider: codex, models: [A]}]\n"
	const valid = prefix + target
	cases := []string{
		"credential_pools: {chat: []}",
		prefix, prefix + "    targets: []",
		strings.Replace(valid, "chat", "Chat(high)", 1),
		strings.Replace(valid, "chat", "CLAUDE-SONNET-5", 1),
		strings.Replace(valid, "codex", "model-router", 1),
		strings.Replace(valid, "codex", "''", 1),
		strings.Replace(valid, "[A]", "[]", 1),
		strings.Replace(valid, "[A]", "[A, ' ']", 1),
		strings.Replace(valid, "[A]", "[A, A]", 1),
		strings.Replace(valid, "[A]", "[CHAT(high)]", 1),
		strings.Replace(valid, "[A]", "[A, chat]", 1),
		strings.Replace(valid, "[A]", "[CHAT]", 1),
		valid + "  - alias: Chat\n" + target,
		valid + "  - alias: A\n    targets: [{provider: other, models: [chat]}]",
		valid + "routes: [{alias: A, models: [Z]}]",
		valid + "model-routes: [{alias: CHAT, models: [Z]}]",
		valid + "routes: [{alias: Z, models: [chat(high)]}]",
		valid + "routes: [{alias: Z, targets: [{group: chat}]}]",
		valid + "pool_approvals: [{provider: codex, auth_index: x, model: A, context_tokens: 0}]",
		valid + "pool_approvals: [{provider: codex, model: A, context_tokens: 10}]",
		samplePoolConfig + "  - {provider: copilot, auth_index: account-X, model: A, context_tokens: 1}",
	}
	for _, field := range []string{"strategy: fastest", "affinity_seconds: 0", "cooldown_seconds: -1", "max_attempts: 0", "unknown: 1", "cooldown_seconds: 9223372036854775807"} {
		cases = append(cases, prefix+"    "+field+"\n"+target)
	}
	for _, field := range []string{"qualified_only: true", "requires_model: a", "bucket: b", "auth_index: x", "unknown: x"} {
		cases = append(cases, strings.Replace(valid, "provider: codex", "provider: codex, native: true, "+field, 1))
	}
	for _, raw := range cases {
		if _, err := decodeRouterConfig([]byte(raw)); err == nil {
			t.Errorf("accepted invalid config %s", raw)
		}
	}
}

func TestCredentialPoolManagement(t *testing.T) {
	for _, flag := range []string{"true", "false"} {
		cfg, err := decodeRouterConfig([]byte(samplePoolConfig + "enabled: " + flag + "\n"))
		if err != nil {
			t.Fatal(err)
		}
		if flag == "false" && cfg.Pools != nil {
			t.Fatal("disabled routing contains active pools")
		}
		plugin := &modelRouterPlugin{config: cfg}
		for body, status := range map[string]int{
			`{"routes":[]}`:                                             200,
			`{"credential_pools":[]}`:                                   400,
			`{"pool_approvals":[]}`:                                     400,
			`{"routes":[{"alias":"chat","models":["X"]}]}`:              400,
			`{"enabled":false,"routes":[{"alias":"a","models":["X"]}]}`: 400,
			`{"routes":[{"alias":"Z","models":["Chat"]}]}`:              400,
		} {
			r := handleModelRouterManagement(plugin, pluginapi.ManagementRequest{Method: http.MethodPost, Path: modelRouterValidationPath, Body: []byte(body)})
			if r.StatusCode != status {
				t.Errorf("%s returned %d, %s", body, r.StatusCode, r.Body)
			}
		}
		path := modelRouterManagementPath + "/pools"
		r := handleModelRouterManagement(plugin, pluginapi.ManagementRequest{Method: http.MethodGet, Path: path})
		if r.StatusCode != 200 || strings.Contains(string(r.Body), "account-X") || !strings.Contains(string(r.Body), `"model_count":3`) || !strings.Contains(string(r.Body), `"approval_count":1`) {
			t.Errorf("unexpected summary %s", r.Body)
		}
		r = handleModelRouterManagement(plugin, pluginapi.ManagementRequest{Method: http.MethodPatch, Path: path})
		if r.StatusCode != 405 {
			t.Errorf("pool endpoint accepted PATCH: %d", r.StatusCode)
		}
	}
}
