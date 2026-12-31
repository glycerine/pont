// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"internal/runtime/branch"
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
	}
}

// Keep at most one locating replay per round, independent of worker
// completion order. A goal takes precedence over new blocks, then a
// previously unreachable depth of the decision stream.
type discovery struct {
	search                 *quantumSearch
	trial                  campaignTrial
	index, limit, priority int
	result                 Result
	target                 branch.Target
}

func (d *discovery) consider(a *allocator, s *quantumSearch, q campaignTrial, i int, r Result, limit int) {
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
	if priority > d.priority {
		*d = discovery{search: s, trial: q, index: i, limit: limit, priority: priority, result: r, target: target}
	}
}

// The original worker has already exited when the learner knows what's
// new. Locate the first safe point after that observation in a checked
// replay. Do not train on this replay or spend another search trial.
// Slot zero is free only after all of the round's results were consumed.
func (d *discovery) locate(c *Checkpoint, g *stages) error {
	if d.search == nil || g.candidate != nil && g.candidate.guided {
		return nil
	}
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
	if w.site.Operation == 0 {
		return nil
	}
	p := pricedBoundary{-1, w.site.Position, w.sample.contests, w.sample.ns}
	if !p.after(d.trial) || !g.focusAfter(d.search, d.trial, d.index, d.result, b, d.limit, p) {
		return nil
	}
	if w.target.External {
		// Keep the priority of the new continuations, but run them from
		// the initial checkpoint. Files created in the prefix would be
		// shared by all of the children of a retained process.
		g.stats.ExternalSkips++
		g.candidate = nil
	}
	return nil
}
