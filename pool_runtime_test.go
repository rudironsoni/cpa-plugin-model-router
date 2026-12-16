package main

import (
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func testAccount(provider, id string, models ...string) poolAccount {
	return poolAccount{HostAuthModels: pluginapi.HostAuthModels{Provider: provider, ID: id, AuthIndex: "idx-" + id, Models: models}}
}

func TestPoolStickyFallback(t *testing.T) {
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   cooldown_seconds: 10
   affinity_seconds: 60
   targets:
    - {provider: p, requires_model: paid, models: [a,b]}
    - {provider: p, models: [b]}
    - {provider: q, models: [last]}`)
	now := time.Now()
	p.pools = newPoolRuntime(func() time.Time { return now })
	p.inventory = func() ([]poolAccount, error) {
		return []poolAccount{testAccount("p", "A", "a", "b", "paid"), testAccount("p", "B", "b"), testAccount("q", "C", "last")}, nil
	}
	var calls []string
	host := &fakeModelHost{execute: func(r pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
		calls = append(calls, r.AuthID+r.Model)
		if len(calls) <= 2 {
			return pluginapi.HostModelExecutionResponse{StatusCode: 429}, nil
		}
		return pluginapi.HostModelExecutionResponse{StatusCode: 200, Body: []byte("{}")}, nil
	}}
	ask := func(scope string) {
		t.Helper()
		req := pluginapi.ExecutorRequest{Model: "chat", Metadata: map[string]any{pluginapi.CallerScopeMetadataKey: scope}, Headers: http.Header{"X-Session-Id": {"abc"}}}
		if _, err := p.executeWithHost(req, host); err != nil {
			t.Fatal(err)
		}
	}
	ask("one")
	now = now.Add(11 * time.Second)
	ask("one")
	ask("two")
	now = now.Add(61 * time.Second)
	ask("one")
	if !slices.Equal(calls, []string{"Aa", "Ab", "Bb", "Bb", "Aa", "Aa"}) {
		t.Fatal(calls)
	}
}

func TestPoolScope(t *testing.T) {
	now := time.Now()
	a := poolCandidate{dispatchKey: dispatchKey{"A", "p", "m"}, bucket: "family"}
	for _, tt := range []struct {
		err  statusError
		want []bool
	}{
		{statusError{status: 503}, []bool{true, false, false, false, false}},
		{statusError{status: 429}, []bool{true, true, false, false, false}},
		{statusError{status: 429, credentialScoped: true}, []bool{true, true, true, false, false}},
		{statusError{status: 401}, []bool{true, true, true, false, false}},
		{statusError{status: 503, code: "provider_unavailable"}, []bool{true, true, true, true, false}},
	} {
		r := newPoolRuntime(func() time.Time { return now })
		tt.err.retryAfter = 20
		r.record(credentialPool{CooldownSeconds: 1}, a, sessionKey{}, 0, tt.err)
		b, c, d, e := a, a, a, a
		b.model = "sibling"
		c.model, c.bucket = "other", "other"
		d.authID = "B"
		e.provider = "q"
		for i, x := range []poolCandidate{a, b, c, d, e} {
			if (r.wait(x) == 20*time.Second) != tt.want[i] {
				t.Fatalf("%+v at %d got %v", tt.err, i, r.wait(x))
			}
		}
	}
}

func TestPoolApprovalsAndDedup(t *testing.T) {
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   max_attempts: 2
   targets:
    - {provider: free, models: [foo], qualified_only: true, dedup_key: foo}
    - {provider: other, models: [vendor/foo], dedup_key: foo}
    - {provider: p, models: [backup,extra], native: true}
pool_approvals: [{provider: free, auth_index: idx-A, model: foo, context_tokens: 100}]`)
	p.pools = newPoolRuntime(time.Now)
	p.inventory = func() ([]poolAccount, error) {
		return []poolAccount{testAccount("free", "B", "foo"), testAccount("free", "A", "foo"), testAccount("other", "C", "vendor/foo"), testAccount("p", "D", "backup", "extra")}, nil
	}
	host := &fakeModelHost{execute: func(r pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
		return pluginapi.HostModelExecutionResponse{StatusCode: 503}, nil
	}}
	_, err := p.executeWithHost(pluginapi.ExecutorRequest{Model: "chat", Payload: []byte("{}")}, host)
	calls := host.executeCalls
	if err == nil || len(calls) != 2 || calls[0].AuthID != "A" || calls[1].AuthID != "" || calls[1].Model != "backup" {
		t.Fatal(calls, err)
	}
	for _, raw := range []string{`{"max_tokens":101}`, `{"content":[{"type":"image"}]}`} {
		run := routeExecution{plugin: p, body: executionBody{body: []byte(raw)}}
		accounts, _ := p.inventory()
		plan := run.planPool(p.config.Pools["chat"], accounts)
		if plan[0].authID != "C" {
			t.Fatal(plan)
		}
	}
}

func TestPoolStrategies(t *testing.T) {
	rt := newPoolRuntime(time.Now)
	a := poolCandidate{dispatchKey: dispatchKey{model: "a"}, recent: 10}
	b := poolCandidate{dispatchKey: dispatchKey{model: "b"}, order: 1}
	rt.latency[a.dispatchKey] = time.Second
	rt.latency[b.dispatchKey] = time.Millisecond
	for _, s := range []string{"quality-first", "quota-aware", "latency-first"} {
		plan := []poolCandidate{a, b}
		rt.rank(plan, sessionKey{}, s)
		if (plan[0].model == "a") != (s == "quality-first") {
			t.Fatal(s, plan)
		}
	}
}

func TestStockSessionIdentity(t *testing.T) {
	if poolSession(pluginapi.ExecutorRequest{}, []byte(`{"metadata":{"user_id":"account"}}`), "chat") != (sessionKey{}) {
		t.Fatal("account identity is not a conversation")
	}
	req := pluginapi.ExecutorRequest{Headers: http.Header{"X-Session-Affinity": {"abc"}}}
	if poolSession(req, nil, "chat") == (sessionKey{}) {
		t.Fatal("ignored stock affinity header")
	}
	req.Headers = http.Header{"X-Claude-Code-Session-Id": {"s"}}
	parent := poolSession(req, nil, "chat")
	req.Headers.Set("X-Claude-Code-Agent-Id", "child")
	if poolSession(req, nil, "chat") == parent {
		t.Fatal("merged Claude agent and parent")
	}
}

func TestStockSingleModelOwnsCredentialRetry(t *testing.T) {
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   targets:
    - {provider: p, models: [m]}`)
	p.pools = newPoolRuntime(time.Now)
	p.inventory = func() ([]poolAccount, error) {
		return []poolAccount{testAccount("p", "A", "m"), testAccount("p", "B", "m")}, nil
	}
	host := &fakeModelHost{execute: func(r pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
		return pluginapi.HostModelExecutionResponse{StatusCode: 429}, nil
	}}
	for i := 0; i < 2; i++ {
		_, err := p.executeWithHost(pluginapi.ExecutorRequest{Model: "chat", Payload: []byte("{}")}, host)
		if err == nil || len(host.executeCalls) != i+1 || host.executeCalls[i].AuthID != "" || host.executeCalls[i].ForcedProvider != "p" {
			t.Fatalf("want one native provider dispatch per request, got %d calls", len(host.executeCalls))
		}
	}
}

func TestSingleModelRespectsAccountPolicy(t *testing.T) {
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   targets:
    - {provider: p, auth_index: idx-B, models: [m]}`)
	p.pools = newPoolRuntime(time.Now)
	p.inventory = func() ([]poolAccount, error) {
		return []poolAccount{testAccount("p", "A", "m"), testAccount("p", "B", "m")}, nil
	}
	host := &fakeModelHost{execute: func(r pluginapi.HostModelExecutionRequest) (pluginapi.HostModelExecutionResponse, error) {
		return pluginapi.HostModelExecutionResponse{StatusCode: 200, Body: []byte("{}")}, nil
	}}
	_, err := p.executeWithHost(pluginapi.ExecutorRequest{Model: "chat", Payload: []byte("{}")}, host)
	if err != nil || len(host.executeCalls) != 1 || host.executeCalls[0].AuthID != "B" {
		t.Fatalf("explicit account lost: %v", err)
	}
}
