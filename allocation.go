package main

import (
	"cmp"
	"slices"
)

type allocationRow struct {
	Provider string   `json:"provider"`
	Index    string   `json:"auth_index"`
	Models   []string `json:"models"`
	State    string   `json:"state"`
	Score    *float64 `json:"score"`
}

type providerTurn struct {
	alias, provider string
	priority        int
}

type scoredCandidate struct {
	candidate poolCandidate
	score     float64
	affinity  int
	reserve   bool
}

// Multiple windows can constrain the same physical model. Only reported
// scores constrain it, while any explicit block prevents dispatch.
func assess(c poolCandidate, rows []allocationRow, sticky dispatchKey, reserve bool) (scoredCandidate, bool) {
	s := scoredCandidate{candidate: c, score: 50, reserve: reserve}
	if sticky.provider == c.provider && sticky.authID == c.authID {
		s.affinity = 1
		if sticky == c.dispatchKey {
			s.affinity = 2
		}
	}
	known := false
	for _, row := range rows {
		if len(row.Models) > 0 && !slices.Contains(row.Models, c.model) {
			continue
		}
		switch row.State {
		case "blocked":
			return s, false
		case "reserve":
			s.reserve = true
		case "ready":
		default:
			continue
		}
		if row.Score != nil && *row.Score >= 0 && *row.Score <= 100 {
			if !known || *row.Score < s.score {
				s.score = *row.Score
			}
			known = true
		}
	}
	return s, true
}

// The pilot plan supplies tie breaks, native pins, and account order. Each
// provider earns credit once per missed eligible turn, regardless of how
// many credentials or models it advertises.
func (r *poolRuntime) optimize(snapshot *pilotSnapshot, baseline []poolCandidate, sticky dispatchKey, reserve map[string]bool, alias string) []poolCandidate {
	if r.waits == nil {
		r.waits = make(map[providerTurn]int)
	}
	scored := make([]scoredCandidate, 0, len(baseline))
	turn := func(c poolCandidate) providerTurn { return providerTurn{alias, c.provider, c.priority} }
	for _, c := range baseline {
		s, ok := assess(c, snapshot.rows[pilotKey{c.provider, c.authIndex}], sticky, reserve[c.authID])
		if !ok {
			continue
		}
		s.score += float64(r.waits[turn(c)]) * 10
		scored = append(scored, s)
	}
	slices.SortStableFunc(scored, func(a, b scoredCandidate) int {
		if d := cmp.Compare(b.affinity, a.affinity); d != 0 {
			return d
		}
		if d := cmp.Compare(b.candidate.priority, a.candidate.priority); d != 0 {
			return d
		}
		if a.reserve != b.reserve {
			if a.reserve {
				return 1
			}
			return -1
		}
		return cmp.Compare(b.score, a.score)
	})
	if len(scored) > 0 && scored[0].affinity == 0 {
		first := scored[0]
		seen := make(map[providerTurn]bool)
		for _, s := range scored {
			k := turn(s.candidate)
			if s.candidate.priority != first.candidate.priority || s.reserve != first.reserve || seen[k] {
				continue
			}
			seen[k] = true
			r.waits[k]++
		}
		r.waits[turn(first.candidate)] = 0
	}
	out := make([]poolCandidate, len(scored))
	for i, s := range scored {
		out[i] = s.candidate
	}
	return out
}

type allocationStats struct {
	mode                     string
	comparisons, differences uint64
	recommended, actual      allocationChoice
}
type allocationChoice struct {
	Provider string `json:"provider"`
	Model    string `json:"model"`
}

func firstChoice(plan []poolCandidate) allocationChoice {
	if len(plan) == 0 {
		return allocationChoice{}
	}
	return allocationChoice{plan[0].provider, plan[0].model}
}

func (s *allocationStats) selectPlan(mode string, baseline, optimized []poolCandidate) []poolCandidate {
	s.mode = mode
	s.recommended = firstChoice(optimized)
	selected := baseline
	if mode == "active" {
		selected = optimized
	} else if len(baseline) > 0 {
		s.comparisons++
		if len(optimized) == 0 || baseline[0].dispatchKey != optimized[0].dispatchKey {
			s.differences++
		}
	}
	s.actual = firstChoice(selected)
	return selected
}
func (s allocationStats) addStatus(status map[string]any) {
	if s.mode == "" {
		status["mode"] = "quota-pilot"
		return
	}
	status["mode"] = s.mode
	status["comparisons"] = s.comparisons
	status["differences"] = s.differences
	if s.mode != "fallback" {
		status["recommended"] = s.recommended
		status["actual"] = s.actual
	}
}
