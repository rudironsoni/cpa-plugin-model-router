package main

import (
	"cmp"
	"errors"
	"slices"
	"sync"
	"time"
)

// All state is per plugin instance. Never hold the lock over a host call.
type poolRuntime struct {
	pilot          pilotCache
	allocation     allocationStats
	waits          map[providerTurn]int
	rotations      map[string]*providerRotation
	pilotMatches   int
	pilotAvailable bool
	mu             sync.Mutex
	now            func() time.Time
	bindings       map[sessionKey]poolBinding
	until          map[cooldownScope]time.Time
	latency        map[dispatchKey]time.Duration
}
type poolBinding struct {
	key     dispatchKey
	expires time.Time
}
type cooldownScope struct {
	dispatchKey
	bucket string
}

func newPoolRuntime(now func() time.Time) *poolRuntime {
	return &poolRuntime{now: now, pilot: pilotCache{load: fetchPilot}, rotations: map[string]*providerRotation{}, bindings: make(map[sessionKey]poolBinding), until: make(map[cooldownScope]time.Time), latency: make(map[dispatchKey]time.Duration)}
}

func (r *poolRuntime) rank(plan []poolCandidate, id sessionKey, strategy string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	b := r.bindings[id]
	sticky := r.now().Before(b.expires)
	for i, c := range plan {
		plan[i].latency = r.latency[c.dispatchKey]
	}
	score := func(c poolCandidate) int {
		if sticky && b.key.provider == c.provider && b.key.authID == c.authID {
			if c.dispatchKey == b.key {
				return 2
			}
			return 1
		}
		return 0
	}
	slices.SortStableFunc(plan, func(a, b poolCandidate) int {
		if d := cmp.Compare(score(b), score(a)); d != 0 {
			return d
		}
		if d := cmp.Compare(b.priority, a.priority); d != 0 {
			return d
		}
		switch strategy {
		case "quota-aware":
			if d := cmp.Compare(a.recent, b.recent); d != 0 {
				return d
			}
		case "latency-first":
			// Unmeasured candidates receive an exploration attempt before EWMA ranking.
			if d := cmp.Compare(a.latency, b.latency); d != 0 {
				return d
			}
		}
		return cmp.Compare(a.order, b.order)
	})
}

func (c poolCandidate) account() dispatchKey {
	return dispatchKey{provider: c.provider, authID: c.authID}
}

func (r *poolRuntime) wait(c poolCandidate) time.Duration {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	var delay time.Duration
	for _, scope := range []cooldownScope{{dispatchKey: c.dispatchKey}, {dispatchKey: c.account(), bucket: c.bucket}, {dispatchKey: c.account()}, {dispatchKey: dispatchKey{provider: c.provider}}} {
		if end, ok := r.until[scope]; ok {
			if !end.After(now) {
				delete(r.until, scope)
			}
			delay = max(delay, end.Sub(now))
		}
	}
	return delay
}

const poolStateLimit = 16384

func trimPoolMap[K comparable, V any](m map[K]V) {
	if len(m) >= poolStateLimit {
		for k := range m {
			delete(m, k)
			break
		}
	}
}

func (r *poolRuntime) record(pool credentialPool, c poolCandidate, id sessionKey, elapsed time.Duration, err error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	now := r.now()
	if err == nil {
		if id != (sessionKey{}) {
			trimPoolMap(r.bindings)
			r.bindings[id] = poolBinding{c.dispatchKey, now.Add(time.Duration(pool.AffinitySeconds) * time.Second)}
		}
		if old := r.latency[c.dispatchKey]; old > 0 {
			elapsed = old + (elapsed-old)/4
		}
		trimPoolMap(r.latency)
		r.latency[c.dispatchKey] = elapsed
		return
	}
	var detail statusError
	errors.As(err, &detail)
	seconds := pool.CooldownSeconds
	if detail.retryAfter > 0 {
		seconds = min(detail.retryAfter, 86400*30)
	}
	scope := cooldownScope{dispatchKey: c.dispatchKey}
	status := statusFromError(err)
	switch {
	case detail.code == "provider_unavailable":
		scope.dispatchKey = dispatchKey{provider: c.provider}
	case c.authID != "" && (status == 401 || status == 402 || (status == 429 && (detail.credentialScoped || detail.code == "credential_quota"))):
		scope.dispatchKey = c.account()
	case status == 429 && c.bucket != "":
		scope = cooldownScope{dispatchKey: c.account(), bucket: c.bucket}
	}
	trimPoolMap(r.until)
	if end := now.Add(time.Duration(seconds) * time.Second); end.After(r.until[scope]) {
		r.until[scope] = end
	}
}

func (run *routeExecution) visitPool(pool credentialPool, stream bool) (bool, error) {
	accounts, err := run.plugin.inventory()
	if err != nil {
		return false, newRouteError(503, "pool_inventory_unavailable", pool.Alias, "credential inventory unavailable", "")
	}
	plan := run.planPool(pool, accounts)
	path := []string{pool.Alias}
	// The host owns account selection and retries for a plain alias.
	if len(plan) > 0 && pool.Strategy == "quality-first" && len(pool.Targets) == 1 && len(pool.Targets[0].Models) == 1 && !pool.Targets[0].requiresPin() {
		leaf := modelTarget{Provider: plan[0].provider, Model: plan[0].model}
		ok, err := run.dispatchLeaf(run.root, path, leaf, leaf, stream, &poolCandidate{})
		if !ok && err == nil {
			err = run.lastErr
		}
		return ok, err
	}
	runtime := run.plugin.pools
	id := poolSession(run.request, run.body.body, pool.Alias)
	if pool.Strategy == "quota-pilot" || pool.Strategy == "quota-optimized" {
		ready := plan[:0]
		for _, c := range plan {
			if delay := runtime.wait(c); delay > 0 {
				run.cooling(path, modelTarget{Provider: c.provider, Model: c.model}, delay)
				continue
			}
			ready = append(ready, c)
		}
		plan = runtime.pilotPlan(ready, accounts, id, pool)
	} else {
		runtime.rank(plan, id, pool.Strategy)
	}
	tried := map[string]bool{}
	for _, c := range plan {
		if run.attempt >= pool.MaxAttempts {
			break
		}
		if tried[c.dedupKey] {
			continue
		}
		leaf := modelTarget{Provider: c.provider, Model: c.model}
		if delay := runtime.wait(c); delay > 0 {
			run.cooling(path, leaf, delay)
			continue
		}
		// A different target may have spent seconds retrying since planning.
		if c.published != "" {
			current := run.plugin.aliases.resolver(c.published)
			i := slices.IndexFunc(accounts, func(a poolAccount) bool { return a.ID == c.authID && a.AuthIndex == c.authIndex })
			if i < 0 || current(accounts[i]) != c.model {
				continue
			}
		}
		started := time.Now()
		attempts := run.attempt
		ok, err := run.dispatchLeaf(run.root, path, leaf, leaf, stream, &c)
		if err != nil {
			return false, err
		}
		if attempts == run.attempt {
			continue
		}
		if ok {
			runtime.record(pool, c, id, time.Since(started), nil)
			return true, nil
		}
		if c.dedupKey != "" {
			tried[c.dedupKey] = true
		}
		runtime.record(pool, c, id, 0, run.lastErr)
	}
	return false, nil
}
