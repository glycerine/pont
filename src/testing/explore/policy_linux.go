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
	parent  int
	best    rewards // best discounted return for the action that reached this arm
	sample  *observation
}

func (n *arm) add(r rewards) {
	n.visits++
	n.adjust(r)
}

func (n *arm) adjust(r rewards) {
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
	mode, strategy, rotation string
	policies                 []policyStats
	selected                 *policyStats
	model                    *contextual
	rng                      *rand.Rand
	arms                     []arm
	blocks                   map[uint64]bool
	newBlocks                []uint64
	newCover                 int // one-based event offset of a new named coverage point
	events                   map[string]bool
	guide                    guidance
	prior                    map[string]float64
}

func newAllocator(mode string, seed uint64) (*allocator, error) {
	if mode == "" {
		mode = "auto"
	}
	a := &allocator{mode: mode, strategy: mode, rng: rand.New(rand.NewPCG(seed, 0x506f6e74)), blocks: make(map[uint64]bool), events: make(map[string]bool)}
	a.guide = newGuidance()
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

// configureRotation leaves single-quantum searches alone. A short
// rotation spends fewer trials on cold starts across multiple grids.
func (a *allocator) configureRotation(rotation string, roots int) error {
	if a.mode != "auto" || roots < 2 {
		if rotation != "" {
			return fmt.Errorf("explore: -rotation requires -policy auto and -quanta")
		}
		return nil
	}
	if rotation == "" {
		rotation = "full"
	}
	switch rotation {
	case "short":
		a.policies = []policyStats{{Name: "mixed"}, {Name: "uniform"}, {Name: "linucb"}}
	case "full":
	default:
		return fmt.Errorf("explore: invalid rotation %q", rotation)
	}
	a.rotation = rotation
	return nil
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
		sum, visits := p.Reward, p.Trials
		if mean, ok := a.prior[p.Name]; ok {
			sum += mean
			visits++
		}
		if score := ucb(sum, visits, step); score > high {
			best, high = i, score
		}
	}
	a.selected = &a.policies[best]
	a.strategy = a.selected.Name
}

func (a *allocator) observe(r Result, q campaignTrial, search *quantumSearch) {
	trial := len(a.arms) + 1
	if q.live {
		trial = 1
	}
	v, progress := a.guide.observe(r.Events, trial)
	goal := v.hints
	if progress {
		v.hints = 0.5
	}
	a.newBlocks = a.newBlocks[:0]
	a.newCover = 0
	for _, b := range r.Blocks {
		if !a.blocks[b] {
			a.blocks[b] = true
			if q.parent >= 0 && len(a.newBlocks) < cap(a.newBlocks) {
				a.newBlocks = append(a.newBlocks, b)
			}
			v.coverage = 0.5
		}
	}
	for i, e := range r.Events {
		if e.Kind == "cover" && !a.events[e.Name] {
			a.events[e.Name] = true
			a.newCover = i + 1
			v.coverage = 0.5
		}
	}
	novel, hint := v.coverage == 0.5, v.hints > 0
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
	child := arm{parent: q.parent, best: v}
	child.add(v)
	if a.model != nil {
		child.context = a.model.context(r, novel, hint)
		child.context.progress = progress
	}
	if q.parent >= 0 {
		parent := &a.arms[q.parent]
		parent.add(v)
		if a.model != nil {
			m, x := a.model.features(parent.context, q, search.stats.Quantum)
			m.update(x, v.combined)
			child.sample = &observation{m, x, a.strategy, v.combined}
		}
		// A high-water mark becomes stale as soon as a better value is
		// seen. Only carry the other signals back through earlier actions.
		if progress && !failed {
			v.hints = goal
			v.combined = v.coverage + goal
		}
		if v.combined > 0 {
			a.propagate(q.parent, v)
		}
	}
	if q.live {
		// The baseline returned after its children. Replace its placeholder
		// without losing observations already credited to the same arm.
		child.visits += a.arms[0].visits - 1
		child.adjust(a.arms[0].rewards)
		a.arms[0] = child
	} else {
		a.arms = append(a.arms, child)
	}
}

// Improve the existing estimate for each earlier action on this path.
// Each action has one target, the best discounted outcome seen below it.
// Repeated discoveries never create extra visits or extra policy rewards.
const creditDiscount = 0.8

func (a *allocator) propagate(index int, v rewards) {
	discount := creditDiscount
	for range 8 {
		n := &a.arms[index]
		if n.parent < 0 {
			return // each quantum has its own root
		}
		delta := rewards{
			combined: max(0, v.combined*discount-n.best.combined),
			coverage: max(0, v.coverage*discount-n.best.coverage),
			hints:    max(0, v.hints*discount-n.best.hints),
		}
		if delta != (rewards{}) {
			n.best.combined += delta.combined
			n.best.coverage += delta.coverage
			n.best.hints += delta.hints
			n.adjust(delta)
			a.arms[n.parent].adjust(delta)
			if n.sample != nil && delta.combined > 0 {
				n.sample.revise(delta.combined)
			}
		}
		index = n.parent
		discount *= creditDiscount
	}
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
