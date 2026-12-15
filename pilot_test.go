package main

import (
	"errors"
	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
	"strings"
	"testing"
	"time"
)

func TestPilotSnapshot(t *testing.T) {
	now := time.Now().UTC()
	raw := `{"schema_version":1,"generated_at":"` + now.Format(time.RFC3339Nano) + `","providers":{"codex":{"credentials":[{"auth_index":"idx-A","order":2,"tier":1},{"auth_index":"idx-B","order":1,"tier":1}]}}}`
	ranks, err := decodePilot(strings.NewReader(raw), now)
	if err != nil || ranks.ranks[pilotKey{"codex", "idx-B"}].Order != 1 {
		t.Fatal(err, ranks)
	}
	if _, err = decodePilot(strings.NewReader(raw), now.Add(time.Hour)); err == nil {
		t.Fatal("accepted old snapshot")
	}
	if _, err = decodePilot(strings.NewReader(strings.Replace(raw, "version\":1", "version\":2", 1)), now); err == nil {
		t.Fatal("unknown schema")
	}
	count := 0
	rt := newPoolRuntime(func() time.Time { return now })
	rt.pilot.load = func() (*pilotSnapshot, error) {
		count++
		if count == 1 {
			return ranks, nil
		}
		return nil, errors.New("offline")
	}
	accounts := []poolAccount{testAccount("codex", "A", "m"), testAccount("codex", "B", "m"), testAccount("xai", "C", "m")}
	check := func(id sessionKey, want string) {
		t.Helper()
		plan := []poolCandidate{rotationCandidate("codex", "A", "m", 0, 0), rotationCandidate("codex", "B", "m", 0, 4), rotationCandidate("xai", "C", "m", 0, 0)}
		plan = rt.pilotPlan(plan, accounts, id, credentialPool{Alias: "chat", Strategy: "quota-pilot"})
		got := ""
		for _, c := range plan {
			got += c.authID
		}
		if got != want {
			t.Fatalf("got %s want %s", got, want)
		}
	}
	check(sessionKey{}, "BAC")
	rt.record(credentialPool{AffinitySeconds: 60}, rotationCandidate("codex", "B", "m", 0, 0), sessionKey{1}, time.Second, nil)
	check(sessionKey{1}, "BCA")
	check(sessionKey{}, "CBA")
	ranks.ranks[pilotKey{"codex", "idx-B"}] = pilotAccount{Order: 1, Unavailable: true}
	check(sessionKey{1}, "AC")
	ranks.ranks[pilotKey{"codex", "idx-A"}] = pilotAccount{Order: 2, Tier: 3}
	check(sessionKey{}, "CA")
	if count != 1 {
		t.Fatal(count)
	}
	now = now.Add(16 * time.Second)
	check(sessionKey{}, "ABC")
	if count != 2 || rt.pilotAvailable {
		t.Fatal("offline fallback")
	}
}

func TestPilotCooling(t *testing.T) {
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   strategy: quota-pilot
   targets: [{provider: codex, models: [m]}]`)
	p.pools = newPoolRuntime(time.Now)
	p.pools.pilot.load = func() (*pilotSnapshot, error) { return nil, errors.New("offline") }
	p.inventory = func() ([]poolAccount, error) { return []poolAccount{testAccount("codex", "A", "m")}, nil }
	p.pools.record(p.config.Pools["chat"], rotationCandidate("codex", "A", "m", 0, 0), sessionKey{}, 0, statusError{status: 429})
	_, err := p.executeWithHost(pluginapi.ExecutorRequest{Model: "chat"}, &fakeModelHost{})
	if statusFromError(err) != 429 {
		t.Fatal(err)
	}
}
