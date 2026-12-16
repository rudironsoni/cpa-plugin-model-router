package main

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"
)

type credentialPool struct {
	Alias           string
	Strategy        string
	CooldownSeconds int
	AffinitySeconds int
	MaxAttempts     int
	Targets         []poolTarget
}

type credentialPoolYAML struct {
	Alias           string       `yaml:"alias"`
	Strategy        string       `yaml:"strategy,omitempty"`
	CooldownSeconds *int         `yaml:"cooldown_seconds,omitempty"`
	AffinitySeconds *int         `yaml:"affinity_seconds,omitempty"`
	MaxAttempts     *int         `yaml:"max_attempts,omitempty"`
	Targets         []poolTarget `yaml:"targets"`
}

type poolTarget struct {
	Provider      string   `yaml:"provider"`
	AuthIndex     string   `yaml:"auth_index,omitempty" json:"-"`
	RequiresModel string   `yaml:"requires_model,omitempty"`
	Models        []string `yaml:"models"`
	Priority      int      `yaml:"priority,omitempty"`
	Bucket        string   `yaml:"bucket,omitempty"`
	DedupKey      string   `yaml:"dedup_key,omitempty"`
	QualifiedOnly bool     `yaml:"qualified_only,omitempty"`
	Native        bool     `yaml:"native,omitempty"`
}

func (t poolTarget) requiresPin() bool {
	return t.AuthIndex != "" || t.RequiresModel != "" || t.QualifiedOnly || t.Bucket != ""
}

type poolApproval struct {
	Provider      string `yaml:"provider"`
	AuthIndex     string `yaml:"auth_index" json:"-"`
	Model         string `yaml:"model"`
	ContextTokens int    `yaml:"context_tokens"`
}

func normalizeApprovals(approvals []poolApproval) error {
	seen := make(map[[3]string]bool)
	for i := range approvals {
		a := &approvals[i]
		a.Provider = routeKey(a.Provider)
		a.AuthIndex = strings.TrimSpace(a.AuthIndex)
		a.Model = strings.TrimSpace(a.Model)
		if a.Provider == "" || a.Provider == pluginID || a.AuthIndex == "" || a.Model == "" || a.ContextTokens <= 0 {
			return fmt.Errorf("pool_approvals[%d]: expected upstream provider, auth_index, model and positive context_tokens", i)
		}
		key := [3]string{a.Provider, a.AuthIndex, a.Model}
		if seen[key] {
			return fmt.Errorf("pool_approvals[%d]: duplicate approval", i)
		}
		seen[key] = true
	}
	return nil
}

func decodePools(items []credentialPoolYAML) (map[string]credentialPool, error) {
	if len(items) == 0 {
		return nil, nil
	}
	pools := make(map[string]credentialPool, len(items))
	for i, item := range items {
		key := routeKey(item.Alias)
		if _, duplicate := pools[key]; duplicate {
			return nil, fmt.Errorf("credential_pools[%d]: duplicate alias %q", i, key)
		}
		p := credentialPool{Alias: strings.TrimSpace(item.Alias), Strategy: routeKey(item.Strategy), Targets: item.Targets,
			CooldownSeconds: defaultCooldownSeconds, AffinitySeconds: 3600, MaxAttempts: 8}
		if item.CooldownSeconds != nil {
			p.CooldownSeconds = *item.CooldownSeconds
		}
		if item.AffinitySeconds != nil {
			p.AffinitySeconds = *item.AffinitySeconds
		}
		if item.MaxAttempts != nil {
			p.MaxAttempts = *item.MaxAttempts
		}
		if p.Strategy == "" {
			p.Strategy = "quality-first"
		}
		if err := validatePool(p); err != nil {
			return nil, fmt.Errorf("credential_pools[%d] %q: %w", i, p.Alias, err)
		}
		pools[key] = p
	}
	return pools, nil
}

func validatePool(p credentialPool) error {
	if _, _, suffix := splitThinkingSuffix(p.Alias); p.Alias == "" || suffix || routeKey(p.Alias) == "claude-sonnet-5" {
		return fmt.Errorf("alias must be nonempty, without a thinking suffix, and distinct from the claude-sonnet-5 classifier")
	}
	switch p.Strategy {
	case "quota-optimized", "quota-pilot", "quality-first", "quota-aware", "latency-first":
	default:
		return fmt.Errorf("unsupported strategy %q", p.Strategy)
	}
	const maxSeconds = math.MaxInt64 / int64(time.Second)
	if p.CooldownSeconds <= 0 || p.AffinitySeconds <= 0 || int64(p.CooldownSeconds) > maxSeconds || int64(p.AffinitySeconds) > maxSeconds || p.MaxAttempts <= 0 {
		return fmt.Errorf("expected positive, representable cooldown_seconds, affinity_seconds and max_attempts")
	}
	if len(p.Targets) == 0 {
		return fmt.Errorf("at least one target is required")
	}
	mode := map[[2]string]bool{}
	for i := range p.Targets {
		t := &p.Targets[i]
		t.Provider = routeKey(t.Provider)
		t.AuthIndex = strings.TrimSpace(t.AuthIndex)
		t.RequiresModel = strings.TrimSpace(t.RequiresModel)
		t.Bucket = strings.TrimSpace(t.Bucket)
		t.DedupKey = strings.TrimSpace(t.DedupKey)
		if t.DedupKey != "" && len(t.Models) != 1 {
			return fmt.Errorf("targets[%d]: dedup_key requires exactly one model", i)
		}
		if t.Provider == "" || t.Provider == pluginID || len(t.Models) == 0 {
			return fmt.Errorf("targets[%d]: expected an upstream provider and nonempty models", i)
		}
		if t.Native && t.requiresPin() {
			return fmt.Errorf("targets[%d]: native cannot enforce auth_index, requires_model, qualified_only or bucket", i)
		}
		seen := make(map[string]bool, len(t.Models))
		for j, model := range t.Models {
			model = strings.TrimSpace(model)
			if model == "" || seen[model] {
				return fmt.Errorf("targets[%d].models[%d]: blank or duplicate model", i, j)
			}
			key := [2]string{t.Provider, model}
			if native, ok := mode[key]; ok && native != t.Native {
				return fmt.Errorf("targets[%d]: cannot mix native and pinned selection for the same provider and model", i)
			}
			mode[key] = t.Native
			seen[model] = true
			t.Models[j] = model
		}
	}
	return nil
}

// Pool models must be terminal. Checking both directions also prevents a
// route-only dashboard edit from introducing a cycle via an existing pool.
func validatePoolRoutes(pools map[string]credentialPool, routes []modelRoute) error {
	if len(pools) == 0 {
		return nil
	}
	aliases := make(map[string]bool, len(routes))
	for i, route := range routes {
		key := routeKey(route.Alias)
		if _, exists := pools[key]; exists {
			return fmt.Errorf("routes[%d]: duplicate credential pool alias %q", i, key)
		}
		aliases[key] = true
		for _, t := range route.Targets {
			base, _, _ := splitThinkingSuffix(t.Model)
			if _, exists := pools[routeKey(base)]; exists {
				return fmt.Errorf("routes[%d]: target references credential pool %q", i, base)
			}
		}
	}
	for _, p := range pools {
		for _, t := range p.Targets {
			for index, m := range t.Models {
				// The host skips this router on a nested dispatch. The exact
				// primary must also exist in the selected provider's catalog.
				if index == 0 && m == p.Alias {
					if t.Native && p.Strategy == "quota-optimized" {
						return fmt.Errorf("credential pool %q: quota-optimized OAuth primary requires pinned credential selection", p.Alias)
					}
					continue
				}
				base, _, _ := splitThinkingSuffix(m)
				key := routeKey(base)
				if _, exists := pools[key]; exists || aliases[key] {
					return fmt.Errorf("credential pool %q: model %q references a router alias", p.Alias, m)
				}
			}
		}
	}
	return nil
}

func (c routerConfig) configuredPools() map[string]credentialPool {
	if c.disabledPools != nil {
		return c.disabledPools
	}
	return c.Pools
}

type poolSummary struct {
	Alias           string `json:"alias"`
	Strategy        string `json:"strategy"`
	CooldownSeconds int    `json:"cooldown_seconds"`
	AffinitySeconds int    `json:"affinity_seconds"`
	MaxAttempts     int    `json:"max_attempts"`
	TargetCount     int    `json:"target_count"`
	ModelCount      int    `json:"model_count"`
}

func (c routerConfig) poolSummaries() []poolSummary {
	pools := c.configuredPools()
	out := make([]poolSummary, 0, len(pools))
	for _, p := range pools {
		s := poolSummary{Alias: p.Alias, Strategy: p.Strategy, MaxAttempts: p.MaxAttempts, CooldownSeconds: p.CooldownSeconds, AffinitySeconds: p.AffinitySeconds, TargetCount: len(p.Targets)}
		for _, t := range p.Targets {
			s.ModelCount += len(t.Models)
		}
		out = append(out, s)
	}
	slices.SortFunc(out, func(a, b poolSummary) int { return strings.Compare(a.Alias, b.Alias) })
	return out
}
