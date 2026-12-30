// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package explore

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
)

type campaignTrial struct {
	parent    int
	plan      []Action
	overrides []Override
}

type costStats struct {
	Seed                                               uint64
	Policy                                             string
	WallLimitReached                                   bool
	Unreachable, LostPromotions                        int
	Trials, Promotions, Resumes, BudgetEvictions       int
	PeakPrivateDirtyKiB                                int64
	WallNS, FirstFailureNS, MinorFaults, PeakWorkerKiB int64
	FirstFailureTrial, DistinctFailures, CoverPoints   int
}

// Use the observed FIFO prefix as a candidate. Each alternative is still
// expressed relative to the root, including the first overridden contest.
type pricedBoundary struct {
	index, position, contests int
	ns                        int64
}

func (p pricedBoundary) matches(q campaignTrial) bool {
	return (len(q.plan) == 0 || q.plan[0].Start >= p.position) && (len(q.overrides) == 0 || q.overrides[0].Index >= p.contests)
}

func prices(r Result, b *mailbox) []pricedBoundary {
	var out []pricedBoundary
	pos, prev := 0, 0
	for i, words := range r.Boundaries {
		if i >= len(b.boundaryCost) {
			break
		}
		pos += decisions(r.Trace[prev:words])
		prev = words
		v := b.boundaryCost[i]
		out = append(out, pricedBoundary{i, pos, v.contests, v.ns})
	}
	return out
}

func privateDirty(pid int) (int64, error) {
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/smaps_rollup", pid))
	if err != nil {
		return 0, err
	}
	for line := range strings.SplitSeq(string(raw), "\n") {
		if value, ok := strings.CutPrefix(line, "Private_Dirty:"); ok {
			f := strings.Fields(value)
			if len(f) == 2 && f[1] == "kB" {
				return strconv.ParseInt(f[0], 10, 64)
			}
		}
	}
	return 0, errors.New("explore: missing Private_Dirty in smaps_rollup")
}

type retention struct {
	base                Result
	candidates          []pricedBoundary
	active              pricedBoundary
	overhead, budgetKiB int64
	stats               costStats
}

func (p *retention) prepare(c *Checkpoint, pending []campaignTrial) error {
	if c.cache != nil {
		if p.active.matches(pending[0]) {
			return nil
		}
		if err := c.release(); err != nil {
			return err
		}
	}
	if p.budgetKiB == 0 || c.box.limits.Processes < 3 {
		return nil
	}
	// A promotion executes the prefix once. Price the extra fork and
	// teardown using observed controller time outside the FIFO callback.
	var best pricedBoundary
	var gain int64
	for _, candidate := range p.candidates {
		count := 0
		for _, q := range pending[:min(32, len(pending))] {
			if !candidate.matches(q) {
				break
			}
			count++
		}
		saving := int64(count-1)*candidate.ns - p.overhead
		if saving > gain {
			gain = saving
			best = candidate
		}
	}
	if gain <= 0 {
		return nil
	}
	if err := c.promote(p.base, best.index); err != nil {
		return err
	}
	p.active = best
	p.stats.Promotions++
	dirty, err := privateDirty(c.box.server)
	if err != nil {
		return err
	}
	p.stats.PeakPrivateDirtyKiB = max(p.stats.PeakPrivateDirtyKiB, dirty)
	if dirty > p.budgetKiB {
		p.stats.BudgetEvictions++
		p.candidates = nil
		return c.release()
	}
	return nil
}
