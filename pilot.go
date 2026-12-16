package main

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

// This is an opt-in, same-machine integration. Never derive the destination
// from an inference request, proxy environment or management config.
const pilotEndpoint = "http://127.0.0.1:8317/v0/management/quota-pilot/snapshot"

type pilotKey struct{ provider, index string }
type pilotAccount struct {
	Index       string `json:"auth_index"`
	Order       int    `json:"order"`
	Tier        int    `json:"tier"`
	Unavailable bool   `json:"unavailable"`
	Disabled    bool   `json:"disabled"`
	Rest        *struct {
		Until time.Time `json:"until"`
	} `json:"rest"`
}
type pilotSnapshot struct {
	expires time.Time
	ranks   map[pilotKey]pilotAccount
	mode    string
	rows    map[pilotKey][]allocationRow
}

func decodePilot(r io.Reader, now time.Time) (*pilotSnapshot, error) {
	var doc struct {
		Allocation struct {
			Mode string          `json:"mode"`
			Rows []allocationRow `json:"rows"`
		} `json:"allocation"`
		Schema    int       `json:"schema_version"`
		Generated time.Time `json:"generated_at"`
		Providers map[string]struct {
			Credentials []pilotAccount `json:"credentials"`
		} `json:"providers"`
	}
	if err := json.NewDecoder(r).Decode(&doc); err != nil {
		return nil, err
	}
	if doc.Schema != 1 || doc.Providers == nil || now.Sub(doc.Generated) > time.Minute || doc.Generated.Sub(now) > time.Minute {
		return nil, errors.New("invalid or stale Quota Pilot snapshot")
	}
	ranks := make(map[pilotKey]pilotAccount)
	for provider, p := range doc.Providers {
		for _, a := range p.Credentials {
			if a.Index != "" && a.Order > 0 {
				ranks[pilotKey{provider, a.Index}] = a
			}
		}
	}
	snapshot := &pilotSnapshot{ranks: ranks, expires: doc.Generated.Add(time.Minute)}
	if doc.Allocation.Mode == "active" || doc.Allocation.Mode == "shadow" {
		snapshot.rows = make(map[pilotKey][]allocationRow)
		for _, row := range doc.Allocation.Rows {
			if row.Provider == "" || row.Index == "" {
				continue
			}
			key := pilotKey{row.Provider, row.Index}
			snapshot.rows[key] = append(snapshot.rows[key], row)
		}
		if len(snapshot.rows) > 0 {
			snapshot.mode = doc.Allocation.Mode
		}
	}
	return snapshot, nil
}

func fetchPilot() (*pilotSnapshot, error) {
	body, err := managementRead(pilotEndpoint)
	if err != nil {
		return nil, err
	}
	defer body.Close()
	return decodePilot(io.LimitReader(body, 8<<20), time.Now())
}

func managementRead(endpoint string) (io.ReadCloser, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return nil, err
	}
	key, err := os.ReadFile(filepath.Join(home, ".config", "cliproxyapi", "management.key"))
	if err != nil {
		return nil, err
	}
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "Bearer "+strings.TrimSpace(string(key)))
	client := http.Client{Timeout: 750 * time.Millisecond, Transport: &http.Transport{DisableKeepAlives: true}, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	res, err := client.Do(req)
	if err != nil {
		return nil, err
	}
	if res.StatusCode != http.StatusOK {
		res.Body.Close()
		return nil, errors.New("management endpoint unavailable")
	}
	return res.Body, nil
}

type pilotCache struct {
	mu    sync.Mutex
	load  func() (*pilotSnapshot, error)
	ranks *pilotSnapshot
	next  time.Time
}

func (c *pilotCache) get(now time.Time) *pilotSnapshot {
	c.mu.Lock()
	defer c.mu.Unlock()
	if now.Before(c.next) {
		return c.ranks
	}
	ranks, err := c.load()
	c.next = now.Add(15 * time.Second)
	if err != nil {
		ranks = nil
		c.next = now.Add(5 * time.Second)
	}
	if ranks != nil && !ranks.expires.IsZero() && ranks.expires.Before(c.next) {
		c.next = ranks.expires
	}
	c.ranks = ranks
	return ranks
}

func (r *poolRuntime) pilotPlan(plan []poolCandidate, accounts []poolAccount, id sessionKey, pool credentialPool) []poolCandidate {
	alias := pool.Alias
	now := r.now()
	snapshot := r.pilot.get(now)
	orders := map[string]int{}
	blocked := map[string]bool{}
	reserve := map[string]bool{}
	matches := 0
	for _, a := range accounts {
		if snapshot == nil {
			break
		}
		key := pilotKey{routeKey(a.Provider), a.AuthIndex}
		q, ok := snapshot.ranks[key]
		if ok || (pool.Strategy == "quota-optimized" && len(snapshot.rows[key]) > 0) {
			matches++
		}
		if !ok {
			continue
		}
		orders[a.ID] = q.Order
		blocked[a.ID] = q.Unavailable || q.Disabled
		reserve[a.ID] = q.Tier == 3 || (q.Rest != nil && now.Before(q.Rest.Until))
	}
	ready := plan[:0]
	for _, c := range plan {
		if !blocked[c.authID] {
			ready = append(ready, c)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	var sticky dispatchKey
	if b := r.bindings[id]; now.Before(b.expires) {
		sticky = b.key
	}
	// Keep a low but usable account on existing threads. For new
	// bindings it is a last resort, even if it is the only account in its provider.
	normal := ready[:0]
	var last []poolCandidate
	for _, c := range ready {
		if reserve[c.authID] && c.authID != sticky.authID {
			last = append(last, c)
		} else {
			normal = append(normal, c)
		}
	}
	rotation := r.rotations[alias]
	if rotation == nil {
		rotation = &providerRotation{}
		r.rotations[alias] = rotation
	}
	rotation.order(normal, sticky, orders)
	if len(last) > 0 {
		var fallback providerRotation
		fallback.order(last, dispatchKey{}, orders)
	}
	r.pilotMatches = matches
	r.pilotAvailable = snapshot != nil
	baseline := append(normal, last...)
	if pool.Strategy != "quota-optimized" {
		return baseline
	}
	r.allocation.mode = "fallback"
	if snapshot == nil || snapshot.mode == "" {
		return baseline
	}
	recommendation := r.optimize(snapshot, baseline, sticky, reserve, alias)
	return r.allocation.selectPlan(snapshot.mode, baseline, recommendation)
}

func (r *poolRuntime) pilotStatus() map[string]any {
	if r == nil {
		return nil
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	status := map[string]any{"last_read_ok": r.pilotAvailable, "matched_accounts": r.pilotMatches}
	r.allocation.addStatus(status)
	return status
}
