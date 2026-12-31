// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"math"
	"math/rand/v2"
)

// All strategies see the same observations. Preserve separate totals so
// switching to coverage or hints does not mix in the other reward signal.
type rewards struct{ combined, coverage, hints float64 }

type arm struct {
	visits int
	rewards
	context trialContext
}

func (n *arm) add(r rewards) {
	n.visits++
	n.combined += r.combined
	n.coverage += r.coverage
	n.hints += r.hints
}

type policyStats struct {
	Name     string
	Trials   int
	Reward   float64
	Failures int
}

type allocator struct {
	mode, strategy string
	policies       []policyStats
	selected       *policyStats
	model          *contextual
	rng            *rand.Rand
	arms           []arm
	blocks         map[uint64]bool
	events         map[string]bool
}

func newAllocator(mode string, seed uint64) (*allocator, error) {
	if mode == "" {
		mode = "auto"
	}
	a := &allocator{mode: mode, strategy: mode, rng: rand.New(rand.NewPCG(seed, 0x506f6e74)), blocks: make(map[uint64]bool), events: make(map[string]bool)}
	switch mode {
	case "auto":
		// Share roots, pending trials and feedback. Only the strategy
		// that actually chose a trial gets credit for selecting it.
		for _, name := range []string{"fifo", "linucb", "uniform", "ucb", "coverage", "hints", "mixed"} {
			a.policies = append(a.policies, policyStats{Name: name})
		}
		fallthrough
	case "linucb":
		a.model = newContextual()
	case "fifo", "uniform", "coverage", "hints", "ucb", "mixed":
	default:
		return nil, fmt.Errorf("explore: unknown policy %q", mode)
	}
	return a, nil
}

func ucb(reward float64, visits, step int) float64 {
	n := float64(visits)
	return reward/n + math.Sqrt(2*math.Log(float64(step+1))/n)
}

// Baselines are mandatory and belong to no strategy. After one trial per
// strategy, UCB1 spends more of the remaining budget on productive ones.
func (a *allocator) selectStrategy(step int) {
	if a.mode != "auto" || step < 0 {
		return
	}
	best, high := 0, -1.0
	for i, p := range a.policies {
		if p.Trials == 0 {
			best = i
			break
		}
		if score := ucb(p.Reward, p.Trials, step); score > high {
			best, high = i, score
		}
	}
	a.selected = &a.policies[best]
	a.strategy = a.selected.Name
}

func (a *allocator) observe(r Result, q campaignTrial, search *quantumSearch) {
	novel, hint := false, false
	for _, b := range r.Blocks {
		if !a.blocks[b] {
			a.blocks[b] = true
			novel = true
		}
	}
	for _, e := range r.Events {
		if e.Kind == "cover" && !a.events[e.Name] {
			a.events[e.Name] = true
			novel = true
		}
		if e.Kind == "sometimes" {
			hint = true
		}
	}
	var v rewards
	if novel {
		v.coverage = 0.5
	}
	if hint {
		v.hints = 0.5
	}
	v.combined = v.coverage + v.hints
	failed := r.Failed()
	if failed {
		v = rewards{1, 1, 1}
	}
	search.feedback.add(v)
	search.stats.Reward += v.forMode(a.mode)
	if p := a.selected; p != nil {
		p.Trials++
		p.Reward += v.combined
		if failed {
			p.Failures++
		}
	}
	var child arm
	child.add(v)
	if a.model != nil {
		child.context = a.model.context(r, novel, hint)
	}
	if q.parent >= 0 {
		parent := &a.arms[q.parent]
		parent.add(v)
		if a.model != nil {
			m, x := a.model.features(parent.context, q, search.stats.Quantum)
			m.update(x, v.combined)
		}
	}
	a.arms = append(a.arms, child)
}

func (v rewards) forMode(mode string) float64 {
	switch mode {
	case "coverage":
		return v.coverage
	case "hints":
		return v.hints
	}
	return v.combined
}

func (a *allocator) score(n arm, step int) float64 {
	v := n.forMode(a.strategy)
	if a.strategy == "ucb" || a.strategy == "linucb" || a.strategy == "mixed" && step%2 == 0 {
		return ucb(v, n.visits, step)
	}
	return v / float64(n.visits)
}

func (a *allocator) random(step int) bool {
	// Auto already has a uniform strategy. Preserve the periodic uniform
	// sample in standalone adaptive policies.
	return a.strategy == "uniform" || a.mode != "auto" && step%4 == 0
}

func (a *allocator) choose(queue []campaignTrial, step int, quantum uint32) int {
	if len(queue) < 2 || a.strategy == "fifo" {
		return 0
	}
	start := a.rng.IntN(len(queue))
	if a.random(step) {
		return start
	}
	// Bound controller work even when a trace generates thousands of siblings.
	best, high := start, math.Inf(-1)
	for k := 0; k < min(len(queue), 32); k++ {
		i := (start + k) % len(queue)
		q := queue[i]
		parent := a.arms[q.parent]
		var score float64
		if a.strategy == "linucb" {
			m, x := a.model.features(parent.context, q, quantum)
			score = m.score(x)
		} else {
			score = a.score(parent, step)
		}
		if score > high {
			best, high = i, score
		}
	}
	return best
}
