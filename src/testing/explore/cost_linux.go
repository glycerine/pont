// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"strings"
	"syscall"
)

type campaignTrial struct {
	live      bool
	early     map[firstMove]bool
	parent    int
	plan      []Action
	overrides []Override
	// Properties of the new intervention in the parent's trace.
	width     int
	position  float64
	faultSite uint64
}

type costStats struct {
	PeakTraceWords, PeakChoiceWords                                         int
	ParentsPreserved                                                        int
	CheckpointBudgetKiB, PeakRetainedKiB                                    int64
	PeakRetained, ProcessEvictions                                          int
	DiscoveriesQueued, DiscoveriesDeferred, DiscoveryFallbacks, PeakBacklog int
	MultiCheckpointRounds                                                   int

	CheckpointProbes, AutomaticPromotions, CoveragePromotions    int
	ExternalSkips                                                int
	Stopped                                                      bool `json:",omitempty"`
	CheckpointAdvances, GuidedPromotions, MaxPromotedBoundary    int
	Workers, PeakInFlight, Rounds                                int
	EarlyBranches                                                int `json:",omitempty"`
	SqueezedTrials, SchedulerSwaps, MaxSwaps, MaxSqueezeDuration int
	MaxSqueeze                                                   int
	Rotation                                                     string `json:",omitempty"`
	PeakControllerKiB, PeakConcurrentKiB                         int64
	TraceChunks                                                  int            `json:",omitempty"`
	ReusedChunks                                                 int            `json:",omitempty"`
	TrainingLoaded                                               int            `json:",omitempty"`
	TrainingSaved                                                int            `json:",omitempty"`
	Skipped                                                      int            `json:",omitempty"`
	Quanta                                                       []quantumStats `json:",omitempty"`
	Quantum                                                      uint32
	ComputeYields                                                uint64
	Fanout, CombinedTrials, MaxDepth                             int
	PromotionNS, ReusedPrefixNS, RootOverheadNS                  int64
	FailedPromotions, UnprofitableEvictions                      int
	Seed                                                         uint64
	Policy                                                       string
	BaselineTrials                                               int
	BuggifyCalls                                                 int               `json:",omitempty"`
	BuggifyTrials                                                int               `json:",omitempty"`
	BuggifyFires                                                 int               `json:",omitempty"`
	States                                                       int               `json:",omitempty"`
	Transitions                                                  int               `json:",omitempty"`
	Maxima                                                       map[string]string `json:",omitempty"`
	GuidanceSaturated                                            bool              `json:",omitempty"`
	Policies                                                     []policyStats     `json:",omitempty"`
	WallLimitReached                                             bool
	Unreachable, LostPromotions                                  int
	Trials, Promotions, Resumes, BudgetEvictions                 int
	PeakPrivateDirtyKiB                                          int64
	WallNS, FirstFailureNS, MinorFaults, PeakWorkerKiB           int64
	FirstFailureTrial, DistinctFailures, CoverPoints             int
}

// Sum resident pages, including shared pages once per mapping. This is
// an RSS sample, not a measure of the extra physical cost of a fork.
func concurrentRSS(pids ...int) int64 {
	var pages int64
	for _, pid := range pids {
		if pid == 0 {
			continue
		}
		b, err := os.ReadFile(fmt.Sprintf("/proc/%d/statm", pid))
		fields := strings.Fields(string(b))
		if err != nil || len(fields) < 2 {
			return 0
		}
		n, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		pages += n
	}
	return pages * int64(os.Getpagesize()/1024)
}

func (s *costStats) sampleController() {
	var usage syscall.Rusage
	if syscall.Getrusage(syscall.RUSAGE_SELF, &usage) == nil {
		s.PeakControllerKiB = usage.Maxrss
	}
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
	admissionNS         int64
	resumesAtAdmission  int
	stats               *costStats
}

// endGroup also runs on a quantum switch, even if the next plan's
// contest indices would appear compatible with the parked prefix.
func (p *retention) endGroup(c *Checkpoint) error {
	if c.cache == nil {
		return nil
	}
	// Stop buying this boundary if the last group ended before its
	// actual admission cost was recovered. Other boundaries still compete.
	saved := int64(p.stats.Resumes-p.resumesAtAdmission) * p.active.ns
	if saved < p.admissionNS {
		p.stats.UnprofitableEvictions++
		p.forget(p.active)
	}
	return c.release()
}

func (p *retention) prepare(c *Checkpoint, first campaignTrial, pending []campaignTrial) error {
	if c.cache != nil && p.active.matches(first) {
		return nil
	}
	if err := p.endGroup(c); err != nil {
		return err
	}
	if p.budgetKiB == 0 || c.box.limits.Processes < 3 {
		return nil
	}
	// A promotion executes the prefix once. Price the extra fork and
	// teardown using observed controller time outside the FIFO callback.
	var best pricedBoundary
	var gain int64
	for _, candidate := range p.candidates {
		if !candidate.matches(first) {
			continue
		}
		count := 1
		for _, q := range pending[:min(31, len(pending))] {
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
	start := monotonic()
	if err := c.promote(p.base, best.index); err != nil {
		p.stats.FailedPromotions++
		// The root remains usable after a resource-limited fork. Never
		// suppress a failed prefix comparison or a broken control channel.
		if errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.ENOMEM) {
			p.candidates = nil
			return nil
		}
		return err
	}
	p.active = best
	p.stats.Promotions++
	dirty, err := privateDirty(c.box.server)
	p.admissionNS = monotonic() - start
	p.resumesAtAdmission = p.stats.Resumes
	p.stats.PromotionNS += p.admissionNS
	if err != nil {
		// No accounting means no retention, including when the parked
		// process exited between the acknowledgment and smaps read.
		p.stats.FailedPromotions++
		p.candidates = nil
		return c.release()
	}
	p.stats.PeakPrivateDirtyKiB = max(p.stats.PeakPrivateDirtyKiB, dirty)
	if dirty > p.budgetKiB {
		p.stats.BudgetEvictions++
		p.forget(best)
		return c.release()
	}
	return nil
}

func (p *retention) forget(b pricedBoundary) {
	p.candidates = slices.DeleteFunc(p.candidates, func(other pricedBoundary) bool { return other.index == b.index })
}
