package main

import (
	"slices"
	"testing"
)

func rotationCandidate(p, auth, model string, priority int, recent int64) poolCandidate {
	return poolCandidate{dispatchKey: dispatchKey{provider: p, authID: auth, model: model}, priority: priority, recent: recent}
}

func TestProviderRotation(t *testing.T) {
	a := rotationCandidate("codex", "a", "A", 0, 10)
	b := rotationCandidate("codex", "b", "B", 0, 0)
	c := rotationCandidate("xai", "c", "C", 0, 5)
	d := rotationCandidate("antigravity", "d", "D", 0, 1)
	e := rotationCandidate("copilot", "e", "E", -5, 1)
	f := rotationCandidate("other", "f", "F", -5, 1)
	sibling := rotationCandidate("codex", "a", "S", 0, 10)
	sibling.order = 3
	candidates := []poolCandidate{e, a, b, c, d, sibling, f}
	var r providerRotation
	check := func(input []poolCandidate, sticky dispatchKey, ranks map[string]int, want string) {
		t.Helper()
		plan := slices.Clone(input)
		r.order(plan, sticky, ranks)
		got := ""
		for _, c := range plan {
			got += c.model
		}
		if got != want {
			t.Fatalf("got %q, want %q", got, want)
		}
	}
	ranks := map[string]int{"a": 1, "b": 2}
	check(candidates, dispatchKey{}, ranks, "ASBCDEF")
	check(candidates, sibling.dispatchKey, nil, "SACDBFE")
	check(candidates, e.dispatchKey, ranks, "ECDASBF")
	check(candidates, dispatchKey{}, nil, "CDBASFE")
	check(candidates, dispatchKey{}, map[string]int{"a": 2}, "DASBCEF")
	check(candidates, dispatchKey{}, map[string]int{"a": 2, "b": 1}, "BASCDFE")
	check([]poolCandidate{a, b, d}, dispatchKey{}, nil, "DBA")
	check(candidates, dispatchKey{}, nil, "CBASDEF")
}

func TestRotationUnavailableBinding(t *testing.T) {
	a := rotationCandidate("one", "a", "one", 0, 0)
	b := rotationCandidate("two", "b", "two", 0, 0)
	c := rotationCandidate("three", "c", "three", 0, 0)
	var r providerRotation
	r.order(nil, dispatchKey{}, nil)
	for i, sticky := range []dispatchKey{c.dispatchKey, c.dispatchKey, {}} {
		plan := []poolCandidate{a, b}
		r.order(plan, sticky, nil)
		if plan[0] != ([]poolCandidate{a, b, a})[i] {
			t.Fatal(plan)
		}
	}
}
