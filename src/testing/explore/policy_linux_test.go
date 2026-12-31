// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"math"
	"testing"
)

func TestAutoAllocation(t *testing.T) {
	// Change which selector earns the reward. A fixed rotation cannot
	// pass both cases. Even a consistently poor selector gets sampled.
	for _, target := range []string{"uniform", "linucb"} {
		a, err := newAllocator("", 41)
		if err != nil || a.mode != "auto" {
			t.Fatal(a, err)
		}
		s := &quantumSearch{stats: quantumStats{Quantum: 4096}}
		a.selectStrategy(-1)
		a.observe(Result{Blocks: []uint64{1}}, campaignTrial{parent: -1}, s)
		q := campaignTrial{parent: 0, plan: []Action{{0, 1}}, width: 2, position: 0.5}
		for step := range 100 {
			a.selectStrategy(step)
			if step < len(a.policies) && a.selected.Trials != 0 {
				t.Fatalf("repeated %q before all strategies ran", a.strategy)
			}
			var r Result
			if a.strategy == target {
				r.Events = []Event{{Kind: "sometimes", Name: "goal"}}
			}
			a.observe(r, q, s)
		}
		total, preferred := 0, 0
		for _, p := range a.policies {
			total += p.Trials
			if p.Name == target {
				preferred = p.Trials
				if p.Reward != float64(p.Trials)/2 {
					t.Fatal(p)
				}
			} else if p.Trials == 0 || p.Reward != 0 {
				t.Fatal(p)
			}
		}
		if total != 100 || preferred <= total/len(a.policies) {
			t.Fatal(a.policies)
		}
	}
}

func TestLinUCBContextTransfer(t *testing.T) {
	a, err := newAllocator("linucb", 42)
	if err != nil {
		t.Fatal(err)
	}
	s := &quantumSearch{stats: quantumStats{Quantum: 1024}}
	// All parents have the same scalar reward. The identity of the goal
	// is the only way to tell which intervention will work.
	parent := func(goal string) int {
		a.observe(Result{Events: []Event{{"sometimes", goal}}}, campaignTrial{parent: -1}, s)
		return len(a.arms) - 1
	}
	actions := func(p int) []campaignTrial {
		return []campaignTrial{
			{parent: p, plan: []Action{{0, 1}}, width: 2, position: 1},
			{parent: p, overrides: []Override{{Kind: Select, Pick: 1}}, width: 2, position: 1},
			{parent: p, overrides: []Override{{Kind: Timer, Pick: 1}}, width: 2, position: 1},
		}
	}
	goals := []string{"pending write", "both ready", "expiring lease"}
	for range 16 {
		for want, goal := range goals {
			for i, q := range actions(parent(goal)) {
				var r Result
				if i == want {
					r.Events = []Event{{"failure", "found"}}
				}
				a.observe(r, q, s)
			}
		}
	}
	for want, goal := range goals {
		queue := actions(parent(goal))
		for i := 1; i <= 12; i++ {
			if i%4 != 0 && a.choose(queue, i, s.stats.Quantum) != want {
				t.Fatalf("failed to generalize %q to a fresh parent", goal)
			}
		}
	}
}

func TestLinUCBUpdate(t *testing.T) {
	// For n copies of x with reward 1 the ridge prediction at x is
	// n*|x|²/(1+n*|x|²) and the variance is |x|²/(1+n*|x|²).
	m := &newContextual().models[0]
	x := vector{1, 0.5, 0.25}
	for n := 0; n <= 1000; n++ {
		v := dot(x, x) / (1 + float64(n)*dot(x, x))
		want := float64(n)*v + math.Sqrt(v)
		if got := m.score(x); math.IsNaN(got) || math.Abs(got-want) > 1e-10 {
			t.Fatalf("n=%d score %g, want %g", n, got, want)
		}
		m.update(x, 1)
	}
}
