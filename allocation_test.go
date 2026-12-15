package main

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/router-for-me/CLIProxyAPI/v8/sdk/pluginapi"
)

func TestAllocationModes(t *testing.T) {
	now := time.Now().UTC()
	raw := `{"schema_version":1,"generated_at":"` + now.Format(time.RFC3339Nano) + `","providers":{},"allocation":{"mode":"shadow","rows":[
 {"provider":"codex","auth_index":"idx-A","state":"unknown","score":0},
 {"provider":"codex","auth_index":"idx-A","state":"ready","models":["a"],"score":35},
 {"provider":"codex","auth_index":"idx-A","state":"ready","models":["b"],"score":96},
 {"provider":"xai","auth_index":"idx-B","state":"ready","score":80},
 {"provider":"xai","auth_index":"idx-A","state":"blocked"},
 {"provider":"codex","auth_index":"idx-B","state":"blocked"}
 ]}}`
	snapshot, err := decodePilot(strings.NewReader(raw), now)
	if err != nil {
		t.Fatal(err)
	}
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   strategy: quota-optimized
   affinity_seconds: 60
   targets:
    - {provider: codex, models: [a,b]}
    - {provider: xai, models: [x]}
    - {provider: nim, models: [n], native: true, priority: -10}`)
	pool := p.config.Pools["chat"]
	accounts := []poolAccount{testAccount("codex", "A", "a", "b"), testAccount("xai", "B", "x"), testAccount("nim", "C", "n")}
	rt := newPoolRuntime(func() time.Time { return now })
	rt.pilot.load = func() (*pilotSnapshot, error) { return snapshot, nil }
	run := routeExecution{plugin: p}
	pick := func(id sessionKey, want string) []poolCandidate {
		t.Helper()
		plan := rt.pilotPlan(run.planPool(pool, accounts), accounts, id, pool)
		got := ""
		for _, c := range plan {
			got += c.model
			if c.provider == "nim" && c.authID != "" {
				t.Fatal("native pin")
			}
		}
		if got != want {
			t.Fatalf("got %s, want %s", got, want)
		}
		return plan
	}
	pick(sessionKey{}, "abxn")
	status := rt.pilotStatus()
	b, _ := json.Marshal(status)
	if status["mode"] != "shadow" || status["comparisons"] != uint64(1) || status["differences"] != uint64(1) || status["recommended"] != (allocationChoice{"codex", "b"}) || status["actual"] != (allocationChoice{"codex", "a"}) || strings.Contains(string(b), "idx-") {
		t.Fatal(string(b))
	}
	snapshot.mode = "active"
	plan := pick(sessionKey{}, "bxan")
	rt.record(pool, plan[0], sessionKey{1}, time.Second, nil)
	key := pilotKey{"codex", "idx-A"}
	limit := float64(20)
	snapshot.rows[key] = append(snapshot.rows[key], allocationRow{State: "ready", Score: &limit})
	pick(sessionKey{1}, "baxn")
	pick(sessionKey{}, "xabn")
	snapshot.rows[key] = append(snapshot.rows[key], allocationRow{State: "blocked", Models: []string{"b"}})
	pick(sessionKey{1}, "axn")
	snapshot.rows[key] = append(snapshot.rows[key], allocationRow{State: "blocked"})
	pick(sessionKey{1}, "xn")
	snapshot.rows[pilotKey{"xai", "idx-B"}] = []allocationRow{{State: "blocked"}}
	pick(sessionKey{}, "n")
	snapshot.rows[pilotKey{"nim", "idx-C"}] = []allocationRow{{State: "blocked"}}
	pick(sessionKey{}, "")
	if rt.pilotStatus()["comparisons"] != uint64(1) {
		t.Fatal(rt.pilotStatus())
	}
	pool.Strategy = "quota-pilot"
	if len(rt.pilotPlan(run.planPool(pool, accounts), accounts, sessionKey{}, pool)) != 4 {
		t.Fatal("legacy allocation leakage")
	}
}

func TestAllocationFairness(t *testing.T) {
	for _, tc := range []struct {
		score float64
		turns int
	}{{99, 2}, {0, 12}} {
		r := newPoolRuntime(time.Now)
		a := rotationCandidate("p", "A", "a", 0, 0)
		b := rotationCandidate("q", "B", "b", 0, 0)
		low := rotationCandidate("f", "C", "c", -5, 0)
		reserve := rotationCandidate("r", "D", "d", 0, 0)
		top := float64(100)
		snap := &pilotSnapshot{rows: map[pilotKey][]allocationRow{
			{"p", ""}: {{State: "ready", Score: &top}},
			{"q", ""}: {{State: "ready", Score: &tc.score}},
			{"f", ""}: {{State: "ready", Score: &top}},
			{"r", ""}: {{State: "reserve", Score: &top}},
		}}
		counts := map[string]int{}
		for i := range tc.turns {
			plan := r.optimize(snap, []poolCandidate{low, reserve, a, b}, dispatchKey{}, nil, "chat")
			if i == 0 && plan[0] != a {
				t.Fatal(plan)
			}
			counts[plan[0].model]++
		}
		if counts["a"] == 0 || counts["b"] == 0 || len(counts) != 2 {
			t.Fatal(counts)
		}
	}
}

func TestAllocationExpiresAndCools(t *testing.T) {
	now := time.Now()
	p := testRouterPluginFromConfig(t, `credential_pools:
 - alias: chat
   strategy: quota-optimized
   targets: [{provider: codex, models: [m]}]`)
	p.pools = newPoolRuntime(func() time.Time { return now })
	p.inventory = func() ([]poolAccount, error) { return []poolAccount{testAccount("codex", "A", "m")}, nil }
	count := 0
	p.pools.pilot.load = func() (*pilotSnapshot, error) {
		count++
		if count == 1 {
			return &pilotSnapshot{expires: now.Add(time.Second), mode: "active"}, nil
		}
		return nil, errors.New("offline")
	}
	p.pools.record(p.config.Pools["chat"], rotationCandidate("codex", "A", "m", 0, 0), sessionKey{}, 0, statusError{status: 429})
	for range 2 {
		_, err := p.executeWithHost(pluginapi.ExecutorRequest{Model: "chat"}, &fakeModelHost{})
		if statusFromError(err) != 429 {
			t.Fatal(err)
		}
		now = now.Add(2 * time.Second)
	}
	if count != 2 || p.pools.pilotStatus()["mode"] != "fallback" {
		t.Fatal(p.pools.pilotStatus())
	}
}
