// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"encoding/binary"
	"errors"
	"fmt"
	"internal/runtime/branch"
	"slices"
	"syscall"
)

// The controller stores just enough of a successful prefix to validate
// its admission and seed independent result slots. No Go pointers cross
// the process boundary. Each later stage replaces the previous snapshot.
type stage struct {
	pricedBoundary
	auto           *checkpointWatch
	search         *quantumSearch
	trial          campaignTrial
	trace, choices []uint64
	costs          []boundarySample
	events         []Event
	pid            int
	guided         bool
	gain           int64
}

type stages struct {
	active, candidate *stage
	budgetKiB         int64
	stats             *costStats
	// A new goal gets first choice of its immediate continuations.
	// The frontier is independent of measured costs and snapshot loss.
	focus     *quantumSearch
	remaining int
}

// Reuse the report buffer for an exact admission check. Encoding with
// explicit field lengths requires no allocations in a parked process.
func prefixObservations(dst []byte, events []Event) int {
	n := 0
	for _, e := range events {
		for _, value := range [...]string{e.Kind, e.Name, e.Value} {
			if len(dst)-n < 4+len(value) {
				return -1
			}
			binary.LittleEndian.PutUint32(dst[n:], uint32(len(value)))
			n += 4
			n += copy(dst[n:], value)
		}
	}
	return n
}

func (p *stage) matches(s *quantumSearch, q campaignTrial) bool {
	if p == nil || p.search != s {
		return false
	}
	n, m := len(p.trial.plan), len(p.trial.overrides)
	return len(q.plan) >= n && slices.Equal(p.trial.plan, q.plan[:n]) &&
		(len(q.plan) == n || q.plan[n].Start >= p.position) &&
		len(q.overrides) >= m && slices.Equal(p.trial.overrides, q.overrides[:m]) &&
		(len(q.overrides) == m || q.overrides[m].Index >= p.contests)
}

// The prefix must include every intervention in the discovering plan.
// In particular, a squeeze crossing a boundary cannot be resumed there.
func (p pricedBoundary) after(q campaignTrial) bool {
	if n := len(q.plan); n > 0 {
		last := q.plan[n-1]
		if last.Start+last.Duration > p.position {
			return false
		}
	}
	return len(q.overrides) == 0 || q.overrides[len(q.overrides)-1].Index < p.contests
}

func newStage(s *quantumSearch, q campaignTrial, r Result, b *mailbox, p pricedBoundary, guided bool, gain int64) *stage {
	n := p.index + 1
	var sample boundarySample
	if p.index < 0 {
		n = min(b.watch.manual, len(b.boundaryCost))
		sample = b.watch.sample
	} else {
		sample = b.boundaryCost[p.index]
	}
	end := 0
	for _, d := range r.Choices[:p.contests] {
		end += branch.Header + len(d.Candidates)
	}
	st := &stage{
		pricedBoundary: p, search: s, trial: q, guided: guided, gain: gain,
		trace:   slices.Clone(r.Trace[:sample.words]),
		choices: slices.Clone(b.choices.Words[:end]),
		costs:   slices.Clone(b.boundaryCost[:n]),
		events:  slices.Clone(r.Events[:sample.events]),
	}
	if p.index < 0 {
		w := b.watch
		st.auto = &w
	}
	return st
}

// On a new milestone, reserve queue space for continuations after it.
// Otherwise leave the policy's original order intact and retain only a
// prefix whose projected reuses pay for a separate admission run.
func (g *stages) expand(s *quantumSearch, q campaignTrial, i int, r Result, b *mailbox, limit int, milestones []int, remaining int) {
	var candidates []pricedBoundary
	if !r.Failed() && remaining > 0 && limit > 0 {
		candidates = prices(r, b)
	}
	var origin *pricedBoundary
	// All discovery-guided policies must extend in execution order,
	// including coverage when it has no explicit hint milestones.
	if milestones != nil || g.stats.Policy == "coverage" {
		origin = &pricedBoundary{}
		// Try the first usable boundary after the latest new milestone.
		// If that has no continuations, consider earlier ones. A signal
		// observed after a boundary can never justify retaining it.
		for j := len(candidates) - 1; j >= 0; j-- {
			p := candidates[j]
			for len(milestones) > 0 && milestones[len(milestones)-1] >= b.boundaryCost[j].events {
				milestones = milestones[:len(milestones)-1]
			}
			if len(milestones) == 0 || !p.after(q) {
				break
			}
			if j > 0 && candidates[j-1].after(q) && b.boundaryCost[j-1].events > milestones[len(milestones)-1] {
				continue
			}
			if g.focusAfter(s, q, i, r, b, limit, p) {
				return
			}
		}
	}
	start := len(s.queue)
	s.queue = q.extendAfter(s.queue, i, r, limit, g.stats.Fanout, g.stats.MaxSqueeze, origin)
	if remaining < 2 || len(s.queue)-start < 2 || g.candidate != nil && g.candidate.guided || g.active != nil && g.active.guided {
		return
	}
	var best pricedBoundary
	var bestGain int64
	for _, p := range candidates {
		if !p.after(q) || g.active != nil && g.active.search == s && p.index <= g.active.index {
			continue
		}
		candidate := stage{pricedBoundary: p, search: s, trial: q}
		var count int
		for _, child := range s.queue[start:min(len(s.queue), start+min(32, remaining))] {
			if candidate.matches(s, child) {
				count++
			}
		}
		gain := int64(count-1)*p.ns - b.overheadNS
		if gain > bestGain {
			best, bestGain = p, gain
		}
	}
	if bestGain > 0 && (g.candidate == nil || bestGain > g.candidate.gain) {
		g.candidate = newStage(s, q, r, b, best, false, bestGain)
	}
}

// Reserve the next decisions after the discovery. Keep the earlier
// alternatives behind them within the same queue and fanout limits.
func (g *stages) focusAfter(s *quantumSearch, q campaignTrial, i int, r Result, b *mailbox, limit int, p pricedBoundary) bool {
	children := q.extendAfter(nil, i, r, limit, g.stats.Fanout, g.stats.MaxSqueeze, &p)
	if len(children) == 0 {
		return false
	}
	g.candidate = newStage(s, q, r, b, p, true, 0)
	if p.index < 0 {
		// The automatic probe ran after the round had queued ordinary
		// descendants of this trial. Replace them, never enqueue twice.
		s.queue = slices.DeleteFunc(s.queue, func(t campaignTrial) bool { return t.parent == i })
	}
	g.focus, g.remaining = s, len(children)
	s.initial = 0
	s.queue = append(children, s.queue[:min(len(s.queue), limit-len(children))]...)
	fanout := g.stats.Fanout
	if fanout == 0 || len(children) < fanout {
		before := r
		before.Trace = before.Trace[:len(g.candidate.trace)]
		before.Choices = before.Choices[:p.contests]
		s.queue = q.extendAfter(s.queue, i, before, limit, max(0, fanout-len(children)), g.stats.MaxSqueeze, &pricedBoundary{})
	}
	return true
}

func (g *stages) release(c *Checkpoint) error {
	if g.active == nil || c.box == nil {
		return nil
	}
	g.active = nil
	return c.poolCommand(poolRelease, 1000000000)
}

func (g *stages) admit(c *Checkpoint, p *stage) error {
	advance := g.active.matches(p.search, p.trial) &&
		(p.position > g.active.position || p.contests > g.active.contests ||
			p.auto == nil && g.active.auto == nil && p.index > g.active.index)
	if !advance {
		if err := g.release(c); err != nil {
			return err
		}
	}
	start := monotonic()
	b := c.box
	c.quantum = p.search.stats.Quantum
	if err := c.prepareRun(b, p.trial.plan, p.trial.overrides, p.index+1); err != nil {
		return err
	}
	if p.auto != nil {
		b.promote = -1
		b.watch.target = p.auto.target
		b.watch.enabled = true
	}
	request := byte(poolAdmit)
	if advance {
		// Consume the parked process only after its previous children
		// have been reaped. It need execute only the newly discovered leg.
		g.active.restore(b)
		request = poolAdvance
	}
	if err := c.poolCommand(request, int64(b.limits.Timeout)); err != nil {
		if advance && err == errLost {
			// The initial supervisor has reaped the entire lost subtree.
			g.active = nil
			g.stats.LostPromotions++
			return g.admit(c, p)
		}
		g.stats.FailedPromotions++
		if c.box != nil && (errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM) || errors.Is(err, syscall.EBUSY) || errors.Is(err, syscall.EMFILE)) {
			return nil
		}
		if p.auto != nil {
			return fmt.Errorf("explore: could not reproduce automatic checkpoint: %w", err)
		}
		return fmt.Errorf("explore: could not promote boundary %d: %w", p.index+1, err)
	}
	if advance && b.server != g.active.pid {
		return errors.New("explore: promoted process changed during advance")
	}
	p.pid = b.server
	g.active = p
	x := &b.choices
	if b.size < 0 || b.size > len(b.data) {
		return errors.New("explore: promotion observation buffer exhausted")
	}
	expected := make([]byte, b.size)
	if !b.parked || p.auto != nil && !p.auto.matches(b.watch) || b.used != len(p.trace) || x.Used != len(p.choices) || x.Invalid || x.Applied != x.N ||
		x.Count != p.contests || prefixObservations(expected, p.events) != b.size || !slices.Equal(expected, b.data[:b.size]) ||
		!slices.Equal(p.trace, b.trace[:b.used]) || !slices.Equal(p.choices, x.Words[:x.Used]) {
		return errors.New("explore: cooperative promotion prefix diverged")
	}
	for i, want := range p.costs {
		got := b.boundaryCost[i]
		if got.words != want.words || got.contests != want.contests || got.events != want.events || got.yields != want.yields {
			return errors.New("explore: cooperative promotion boundary diverged")
		}
	}
	dirty, err := privateDirty(p.pid)
	g.stats.PromotionNS += monotonic() - start
	if err != nil {
		g.stats.FailedPromotions++
		return g.release(c)
	}
	g.stats.PeakPrivateDirtyKiB = max(g.stats.PeakPrivateDirtyKiB, dirty)
	if dirty > g.budgetKiB {
		g.stats.BudgetEvictions++
		return g.release(c)
	}
	g.stats.Promotions++
	if p.auto != nil {
		g.stats.AutomaticPromotions++
		if p.auto.target.Count > 0 {
			g.stats.CoveragePromotions++
		}
	}
	if advance {
		g.stats.CheckpointAdvances++
	}
	if p.guided {
		g.stats.GuidedPromotions++
	}
	g.stats.MaxPromotedBoundary = max(g.stats.MaxPromotedBoundary, p.index+1)
	return nil
}

func (p *stage) restore(b *mailbox) {
	b.server = p.pid
	b.prefixNS = p.ns
	b.position = p.position
	b.used = copy(b.trace[:], p.trace)
	b.choices.Used = copy(b.choices.Words[:], p.choices)
	b.choices.Count, b.choices.Applied = p.contests, len(p.trial.overrides)
	b.n = copy(b.plan[:], b.plan[len(p.trial.plan):b.n])
	copy(b.boundaryCost[:], p.costs)
}
