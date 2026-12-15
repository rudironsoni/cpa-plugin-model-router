package main

import (
	"cmp"
	"slices"
)

// Each pool owns one queue per configured priority. The caller holds the pool
// lock and supplies eligible candidates in configuration order.
type providerRotation struct {
	queues map[int][]string
}

func (r *providerRotation) order(plan []poolCandidate, sticky dispatchKey, ranks map[string]int) {
	if r.queues == nil {
		r.queues = make(map[int][]string)
	}
	type group struct {
		priority int
		provider string
	}
	type account struct {
		group
		authID string
	}
	positions := make(map[group]int)
	type accountOrder struct {
		first  int
		recent int64
		rank   int
	}
	accounts := make(map[account]accountOrder)
	bound := false
	for i, c := range plan {
		g := group{c.priority, c.provider}
		if _, ok := positions[g]; !ok {
			queue := r.queues[c.priority]
			pos := slices.Index(queue, c.provider)
			if pos < 0 {
				pos = len(queue)
				r.queues[c.priority] = append(queue, c.provider)
			}
			positions[g] = pos
		}
		a := account{g, c.authID}
		if _, ok := accounts[a]; !ok {
			accounts[a] = accountOrder{i, c.recent, max(0, ranks[c.authID])}
		}
		if sticky.provider != "" && c.provider == sticky.provider && c.authID == sticky.authID {
			bound = true
		}
	}

	// A provider gets one turn regardless of its number of models or accounts.
	// Temporarily unavailable providers keep their place until eligible again.
	if !bound {
		for priority, queue := range r.queues {
			for i, provider := range queue {
				if _, ok := positions[group{priority, provider}]; ok {
					copy(queue[i:], queue[i+1:])
					queue[len(queue)-1] = provider
					break
				}
			}
		}
	}

	affinity := func(c poolCandidate) int {
		if !bound || c.provider != sticky.provider || c.authID != sticky.authID {
			return 0
		}
		if c.dispatchKey == sticky {
			return 2
		}
		return 1
	}
	slices.SortStableFunc(plan, func(a, b poolCandidate) int {
		if d := cmp.Compare(affinity(b), affinity(a)); d != 0 {
			return d
		}
		if d := cmp.Compare(b.priority, a.priority); d != 0 {
			return d
		}
		ga, gb := group{a.priority, a.provider}, group{b.priority, b.provider}
		if d := cmp.Compare(positions[ga], positions[gb]); d != 0 {
			return d
		}
		if a.authID == b.authID {
			return cmp.Compare(a.order, b.order)
		}
		ia, ib := accounts[account{ga, a.authID}], accounts[account{gb, b.authID}]
		ra, rb := ia.rank, ib.rank
		if ra != rb {
			if ra == 0 {
				return 1
			}
			if rb == 0 {
				return -1
			}
			return cmp.Compare(ra, rb)
		}
		if d := cmp.Compare(ia.recent, ib.recent); d != 0 {
			return d
		}
		return cmp.Compare(ia.first, ib.first)
	})
}
