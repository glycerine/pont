// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"internal/runtime/branch"
	"slices"
)

// Automatic sites are controller metadata. Do not add them to the
// user's Boundary stream, the corpus or the data compared on replay.
type checkpointWatch struct {
	enabled bool
	target  branch.Target
	site    branch.Site
	sample  boundarySample
	manual  int
}

func (w *checkpointWatch) matches(v checkpointWatch) bool {
	a, b := w.sample, v.sample
	return !v.target.External && w.site == v.site && w.manual == v.manual && a.words == b.words &&
		a.contests == b.contests && a.events == b.events && a.yields == b.yields
}

func armWatch(b *mailbox) {
	if b.watch.enabled {
		branch.Watch = &b.watch.target
	}
}

// Called only at an unlocked point on a user stack. Disarm before
// entering the supervisor. Its children inherit no live probe.
func reached(site branch.Site) {
	b := worker.box
	if b.front.notify != 0 && b.front.marked {
		b.publishPrefix()
		return
	}
	w := &b.watch
	if len(events) < w.target.Events || b.used < 0 || b.choices.Used < 0 {
		return
	}
	branch.Watch = nil
	w.site = site
	w.manual = len(worker.boundaries)
	w.sample = boundarySample{ns: b.prefixNS + monotonic() - b.startNS, contests: b.choices.Count,
		events: len(events), words: b.used, yields: b.choices.ComputeYields}
	if b.promote == -1 {
		park(b)
	} else if b.front.notify != 0 {
		b.markPrefix()
	}
}

// Discoveries own their reports until the probe has compared both the
// decision stream and observations. No pointers refer into a mailbox.
type discovery struct {
	search                        *quantumSearch
	trial                         campaignTrial
	index, priority, round, bytes int
	result                        Result
	target                        branch.Target
}

func (d *discovery) consider(a *allocator, s *quantumSearch, q campaignTrial, i int, r Result) {
	if r.Failed() || a.mode == "fifo" || a.mode == "uniform" {
		return
	}
	n := decisions(r.Trace) + len(r.Choices)
	deeper := n > s.maxDecisions
	s.maxDecisions = max(n, s.maxDecisions)
	var target branch.Target
	if m := len(q.plan); m != 0 {
		last := q.plan[m-1]
		target.Position = last.Start + last.Duration
	}
	if m := len(q.overrides); m != 0 {
		target.Choices = q.overrides[m-1].Index + 1
	}
	if n <= target.Position+target.Choices {
		return
	}
	priority := 0
	if q.parent >= 0 && a.mode != "hints" {
		if deeper {
			priority = 1
		}
		target.Count = copy(target.Blocks[:], a.newBlocks)
		if target.Count > 0 {
			priority = 2
		} else if a.newCover > 0 {
			target.Events = a.newCover
			priority = 2
		}
	}
	if m := a.guide.milestones; len(m) > 0 {
		target.Events = m[len(m)-1] + 1
		target.Count = 0
		priority = 3
	}
	if priority > 0 {
		*d = discovery{search: s, trial: q, index: i, priority: priority, result: r, target: target}
	}
}

// Bound saved reports independently of the trial budget. Large traces
// can contain both packed scheduler words and decoded choice arrays.
// Overflow takes the normal expansion path without another execution.
const (
	discoveryLimit = 32
	discoveryBytes = 32 << 20
)

func (g *stages) enqueue(d discovery) bool {
	r := &d.result
	size := 4096 + 8*(cap(r.Trace)+cap(r.Blocks)+cap(r.Boundaries)) + 64*cap(r.Choices) + 48*cap(r.Events)
	for _, ch := range r.Choices {
		size += 8 * cap(ch.Candidates)
	}
	for _, e := range r.Events {
		size += len(e.Kind) + len(e.Name) + len(e.Value)
	}
	available := discoveryBytes
	for i := range g.backlog {
		available -= g.backlog[i].bytes
	}
	if len(g.backlog) >= discoveryLimit || size > available {
		g.stats.DiscoveryFallbacks++
		return false
	}
	d.round, d.bytes = g.stats.Rounds, size
	g.backlog = append(g.backlog, d)
	g.stats.DiscoveriesQueued++
	g.stats.PeakBacklog = max(g.stats.PeakBacklog, len(g.backlog))
	return true
}

// Goals outrank coverage, then depth. Age a waiting discovery by one
// priority level per round. Ties keep the earlier reservation. Keep
// probing if there is no other runnable work, including at width one.
func (g *stages) locate(c *Checkpoint, searches []quantumSearch, limit, width int, stopping func() (bool, error)) error {
	allowance := min(4, 1+width/4)
	for len(g.backlog) != 0 && limit > 0 {
		if allowance <= 0 && slices.ContainsFunc(searches, func(s quantumSearch) bool { return len(s.queue) != 0 }) {
			break
		}
		if stop, err := stopping(); stop || err != nil {
			return err
		}
		allowance--
		best := 0
		for i := 1; i < len(g.backlog); i++ {
			d, prev := &g.backlog[i], &g.backlog[best]
			if d.priority-d.round > prev.priority-prev.round {
				best = i
			}
		}
		d := g.backlog[best]
		g.backlog = slices.Delete(g.backlog, best, best+1)
		if d.round < g.stats.Rounds {
			g.stats.DiscoveriesDeferred++
		}
		if err := d.locate(c, g, limit); err != nil {
			return err
		}
	}
	return nil
}

// The original worker has already exited when the learner knows what's
// new. Locate the first safe point after that observation in a checked
// replay. Do not train on this replay or spend another search trial.
// Slot zero is free only after all of the round's results were consumed.
func (d *discovery) locate(c *Checkpoint, g *stages, limit int) error {
	g.stats.CheckpointProbes++
	c.quantum = d.search.stats.Quantum
	b := c.box
	c.expected = &d.result
	err := c.prepareRun(b, d.trial.plan, d.trial.overrides, 0)
	c.expected = nil
	if err != nil {
		return err
	}
	b.watch.enabled = true
	b.watch.target = d.target
	if err = c.runBatch(1); err != nil {
		return err
	}
	got, err := b.result(d.trial.plan, d.trial.overrides, 0)
	if err == nil {
		err = compareReport(d.result, got)
	}
	if err != nil {
		return fmt.Errorf("explore: checkpoint probe of trial %d: %w", d.index+1, err)
	}
	w := &b.watch
	p := pricedBoundary{-1, w.site.Position, w.sample.contests, w.sample.ns}
	if w.site.Operation == 0 || !p.after(d.trial) || !g.focusAfter(d.search, d.trial, d.index, d.result, b, limit, p) {
		// No safe site or no later choices. Explore the ordinary children
		// exactly once, using the current remaining queue capacity.
		s := d.search
		s.queue = d.trial.extendAfter(s.queue, d.index, d.result, limit, g.stats.Fanout, g.stats.MaxSqueeze, &pricedBoundary{})
	}
	return nil
}
