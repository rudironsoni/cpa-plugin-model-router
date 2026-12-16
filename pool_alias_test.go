package main

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestOAuthPrimaryPolicy(t *testing.T) {
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   strategy: quota-optimized
   targets:
    - {provider: codex, models: [chat], qualified_only: true}
    - {provider: other, models: [backup]}
pool_approvals:
 - {provider: codex, auth_index: idx-A, model: source, context_tokens: 2000}
 - {provider: codex, auth_index: idx-A, model: chat, context_tokens: 2000}
 - {provider: codex, auth_index: idx-B, model: source, context_tokens: 2000}`)
	now := time.Now()
	p.pools = newPoolRuntime(func() time.Time { return now })
	p.inventory = func() ([]poolAccount, error) {
		return []poolAccount{testAccount("codex", "A", "chat"), testAccount("codex", "B", "chat", "source"), testAccount("other", "C", "backup")}, nil
	}
	p.pools.pilot.load = func() (*pilotSnapshot, error) {
		raw := fmt.Sprintf(`{"schema_version":1,"generated_at":"%s","providers":{},"allocation":{"mode":"active","rows":[{"provider":"codex","auth_index":"idx-A","models":["source"],"state":"ready","score":99},{"provider":"codex","auth_index":"idx-B","models":["source"],"state":"blocked"},{"provider":"other","auth_index":"idx-C","models":["backup"],"state":"ready","score":80}]}}`, now.UTC().Format(time.RFC3339Nano))
		return decodePilot(strings.NewReader(raw), now)
	}
	changeDuringPlan := false
	local := `{"model_aliases":[{"alias":"chat","name":"source"}]}`
	global := "new"
	p.aliases.account = func(index string) (json.RawMessage, error) {
		data := local
		if index == "idx-A" && changeDuringPlan {
			local = `{}`
		}
		if index == "idx-B" {
			data = `{}`
		}
		return json.Marshal(map[string]any{"auth_index": index, "json": json.RawMessage(data)})
	}
	p.aliases.channels = func() (map[string][]pluginapi.ModelAlias, error) {
		return decodeChannels(strings.NewReader(fmt.Sprintf(`{"oauth-model-alias":{"codex":[{"alias":"chat","name":%q}]}}`, global)))
	}
	check := func(id, model string) {
		t.Helper()
		h := &fakeModelHost{execute: func(r pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
			return pluginapi.HostModelExecutionResponse{StatusCode: 200, Body: []byte("{}")}, nil
		}}
		_, err := p.executeWithHost(pluginapi.ExecutorRequest{Model: "chat", Payload: []byte(`{"max_tokens":20}`)}, h)
		if err != nil || len(h.executeCalls) != 1 || h.executeCalls[0].AuthID != id || h.executeCalls[0].Model != model {
			t.Fatalf("expected %s/%s, got %v, error %v", id, model, h.executeCalls, err)
		}
	}
	check("A", "chat")
	changeDuringPlan = true
	check("C", "backup")
	changeDuringPlan = false
	local = `{}`
	check("C", "backup")
	global = "source"
	check("A", "chat")
	local = `{"model_aliases":[{"alias":"chat","name":"new"}]}`
	check("C", "backup")
	local = `null`
	check("C", "backup")
}

func TestOAuthAliasResolutionFailsClosed(t *testing.T) {
	for _, raw := range []string{`{`, `{"auth_index":"other","json":{}}`, `{"auth_index":"idx-A","json":{"model_aliases":[{"alias":"chat","name":"one"},{"alias":"chat","name":"two"}]}}`, `{"auth_index":"idx-A","json":{"model_aliases":[{"alias":"chat","name":"chat"}]}}`} {
		sources := aliasSources{account: func(string) (json.RawMessage, error) { return json.RawMessage(raw), nil }, channels: func() (map[string][]pluginapi.ModelAlias, error) { t.Fatal("unexpected fallback"); return nil, nil }}
		if got := sources.resolver("chat")(testAccount("codex", "A", "chat")); got != "" {
			t.Fatal(got)
		}
	}
}
