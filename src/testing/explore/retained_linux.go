// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import "slices"

// Retention only affects the cost of already selected plans. Selection
// uses the learning policy even when a prefix cannot be retained.
func (g *stages) best(s *quantumSearch, q campaignTrial) *stage {
	var best *stage
	for _, p := range g.live {
		if p.matches(s, q) && (best == nil || p.position+p.contests > best.position+best.contests) {
			best = p
		}
	}
	return best
}

func (g *stages) count() int {
	n := 0
	for _, p := range g.live {
		if p != nil {
			n++
		}
	}
	return n
}

func (g *stages) used() int64 {
	var total int64
	for _, p := range g.live {
		if p != nil {
			total += p.dirtyKiB
		}
	}
	return total
}

// Keep proposed snapshots separate from their queued plans. A path
// may wait several rounds before a matching plan gets a reservation.
// Limit the number of cloned prefixes and prioritize guided work.
func (g *stages) offer(p *stage, source int) {
	p.source = source
	if len(g.pending) == 2*maxRetained {
		worst := 0
		for i, v := range g.pending {
			if lessPromising(v, g.pending[worst]) {
				worst = i
			}
		}
		if lessPromising(p, g.pending[worst]) {
			return
		}
		g.pending = slices.Delete(g.pending, worst, worst+1)
	}
	g.pending = append(g.pending, p)
}

func lessPromising(p, q *stage) bool {
	if p.guided != q.guided {
		return !p.guided
	}
	return p.gain < q.gain
}

func (g *stages) demand(p *stage) int {
	n := 0
	for _, item := range g.round {
		if p.matches(item.search, item.trial) {
			n++
		}
	}
	return n
}

// An extra admission must pay for replaying the prefix. Look for two
// sibling plans that can still use the parent, counting reservations
// first and sampling at most 32 more plans across the waiting queue.
func (g *stages) keepParent(c *Checkpoint, parent, child *stage) bool {
	if g.count() >= min(maxRetained, c.box.limits.Processes-c.workers-1) ||
		g.budgetKiB-g.used() < parent.dirtyKiB {
		return false
	}
	n := 0
	check := func(s *quantumSearch, q campaignTrial) bool {
		if !child.matches(s, q) && g.best(s, q) == parent {
			n++
		}
		return n >= 2
	}
	for _, item := range g.round {
		if check(item.search, item.trial) {
			return true
		}
	}
	queue := parent.search.queue
	samples := min(len(queue), 32)
	for i := range samples {
		if check(parent.search, queue[i*len(queue)/samples]) {
			return true
		}
	}
	return false
}

func (g *stages) admitPending(c *Checkpoint, round []reservation) error {
	g.round = round
	defer func() { g.round = nil }()
	for i := 0; i < len(g.pending); {
		p := g.pending[i]
		if g.demand(p) == 0 {
			i++
			continue
		}
		g.pending = slices.Delete(g.pending, i, i+1)
		if err := g.admit(c, p); err != nil {
			return err
		}
	}
	return nil
}

// Prefer work already reserved, then branches whose policy arm has
// yielded rewards. Recency breaks ties. No costs, PIDs or measured
// memory enter the learner or change the logical order of trials.
func (g *stages) value(p *stage) float64 {
	var score float64
	for _, item := range g.round {
		if !p.matches(item.search, item.trial) {
			continue
		}
		// A parent earns no demand for work served by its descendant.
		best := g.best(item.search, item.trial)
		if best == nil || best.position+best.contests <= p.position+p.contests {
			score += 4
		}
	}
	if p.guided {
		score++
	}
	if g.policy != nil && p.source < len(g.policy.arms) {
		a := g.policy.arms[p.source]
		score += a.forMode(g.policy.mode) / float64(max(1, a.visits))
	}
	return score
}

func (g *stages) leastUseful() *stage {
	var victim *stage
	var low float64
	for _, p := range g.live {
		if p == nil {
			continue
		}
		value := g.value(p)
		if victim == nil || value < low || value == low && p.lastUsed < victim.lastUsed {
			victim, low = p, value
		}
	}
	return victim
}

func (g *stages) makeRoom(c *Checkpoint, p *stage) (int, error) {
	n := min(maxRetained, c.box.limits.Processes-c.workers-1)
	for i := 0; i < n; i++ {
		if g.live[i] == nil {
			return i + 1, nil
		}
	}
	g.stats.ProcessEvictions++
	victim := g.leastUseful()
	if victim == nil || g.value(p) < g.value(victim) {
		return 0, nil
	}
	return victim.slot, g.evict(c, victim)
}

func (g *stages) evict(c *Checkpoint, p *stage) error {
	c.box.poolIndex = p.slot
	if err := c.poolCommand(poolRelease, 1000000000); err != nil {
		return err
	}
	g.live[p.slot-1] = nil
	return nil
}

func (g *stages) release(c *Checkpoint) error {
	if c.box != nil {
		for _, p := range g.live {
			if p != nil {
				if err := g.evict(c, p); err != nil {
					return err
				}
			}
		}
	}
	return nil
}
