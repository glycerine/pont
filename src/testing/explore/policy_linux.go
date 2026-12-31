// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"math"
	"math/rand/v2"
)

type arm struct {
	visits int
	reward float64
}

type allocator struct {
	mode   string
	rng    *rand.Rand
	arms   []arm
	blocks map[uint64]bool
	events map[string]bool
}

func newAllocator(mode string, seed uint64) (*allocator, error) {
	switch mode {
	case "":
		mode = "fifo"
	case "fifo", "uniform", "coverage", "hints", "ucb", "mixed":
	default:
		return nil, fmt.Errorf("explore: unknown policy %q", mode)
	}
	return &allocator{mode: mode, rng: rand.New(rand.NewPCG(seed, 0x506f6e74)), blocks: make(map[uint64]bool), events: make(map[string]bool)}, nil
}

// An arm owns the interventions generated from one trial. Give the parent
// credit for its child's observations. Each new arm starts with one sample.
func (a *allocator) observe(r Result, parent int) float64 {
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
	reward := 0.
	if novel && a.mode != "hints" {
		reward += 0.5
	}
	if hint && a.mode != "coverage" {
		reward += 0.5
	}
	if r.Failed() {
		reward = 1
	}
	if parent >= 0 {
		a.arms[parent].visits++
		a.arms[parent].reward += reward
	}
	a.arms = append(a.arms, arm{1, reward})
	return reward
}

func (a *allocator) score(reward float64, visits, step int) float64 {
	score := reward / float64(visits)
	if a.mode == "ucb" || a.mode == "mixed" && step%2 == 0 {
		score += math.Sqrt(2 * math.Log(float64(step+1)) / float64(visits))
	}
	return score
}

func (a *allocator) choose(queue []campaignTrial, step int) int {
	if len(queue) < 2 || a.mode == "fifo" {
		return 0
	}
	start := a.rng.IntN(len(queue))
	if a.mode == "uniform" || step%4 == 0 {
		return start
	}
	// Bound controller work even when a trace generates thousands of siblings.
	best, high := start, -1.
	for k := 0; k < min(len(queue), 32); k++ {
		i := (start + k) % len(queue)
		n := a.arms[queue[i].parent]
		score := a.score(n.reward, n.visits, step)
		if score > high {
			best, high = i, score
		}
	}
	return best
}
