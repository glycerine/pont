// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
)

const maxQuanta = 16

// ParseQuanta returns the dispatch budgets for a multi-quantum campaign.
// "auto" spans six powers of four. An explicit list gives the baseline
// order. An empty spec leaves the checkpoint's fixed quantum in effect.
func ParseQuanta(spec string) ([]uint32, error) {
	switch spec {
	case "":
		return nil, nil
	case "auto":
		return []uint32{65536, 16384, 4096, 1024, 256, 64}, nil
	}
	if n := strings.Count(spec, ",") + 1; n < 2 || n > maxQuanta {
		return nil, errors.New("explore: -quanta requires auto or 2 to 16 comma-separated poll counts")
	}
	var values []uint32
	for s := range strings.SplitSeq(spec, ",") {
		q, err := strconv.ParseUint(s, 10, 32)
		if err != nil || q == 0 || slices.Contains(values, uint32(q)) {
			return nil, fmt.Errorf("explore: invalid or duplicate quantum %q", s)
		}
		values = append(values, uint32(q))
	}
	return values, nil
}

type quantumStats struct {
	SqueezedTrials, SchedulerSwaps int
	Quantum                        uint32
	Trials, Failures, Unreachable  int
	ComputeYields                  uint64
	Reward                         float64 // sum, including zero for unreachable trials
}

// Contest indices and the residual poll budget at a Boundary depend on
// the quantum. Never move a child or a priced prefix to another queue.
type quantumSearch struct {
	focused      int // prioritized children shared across discoveries on this quantum
	maxDecisions int // longest nonfailing path seen for this quantum
	initial      int // untried baseline children at the front during a short rotation
	stats        quantumStats
	feedback     arm
	queue        []campaignTrial
	retention    retention
}

// chooseQuantum allocates one trial before choose selects its intervention.
// Sample all roots first, then compete only among nonempty queues. The
// global trial number indexes the parent's feedback in allocator.arms.
func (a *allocator) chooseQuantum(searches []quantumSearch, step int) *quantumSearch {
	if step < len(searches) {
		return &searches[step]
	}
	// Compete among all quanta with new continuations before returning
	// to ordinary work. Policy feedback still determines the allocation.
	focused := false
	for i := range searches {
		focused = focused || searches[i].focused > 0
	}
	var live [maxQuanta]*quantumSearch
	n := 0
	for i := range searches {
		if len(searches[i].queue) != 0 && (!focused || searches[i].focused > 0) {
			live[n] = &searches[i]
			n++
		}
	}
	if n == 0 {
		return nil
	}
	if n == 1 {
		return live[0]
	}
	if a.strategy == "fifo" {
		// Round-robin, skipping exhausted searches.
		best := live[0]
		for _, s := range live[1:n] {
			if s.stats.Trials < best.stats.Trials {
				best = s
			}
		}
		return best
	}
	start := a.rng.IntN(n)
	if a.random(step) {
		return live[start]
	}
	var best *quantumSearch
	high := -1.
	for k := range n {
		s := live[(start+k)%n]
		score := a.score(s.feedback, step)
		// Short runs have only a handful of revisits. Prioritize early
		// reward with a bounded bonus so a misleading hint cannot starve other roots.
		if a.rotation == "short" {
			visits := float64(s.feedback.visits)
			score = (1 + 2*s.feedback.combined/visits) / visits
		}
		if score > high {
			best, high = s, score
		}
	}
	return best
}

// With little time per quantum, cover distinct starting decisions before
// spending the budget on nearby descendants. Every third selection can
// still descend, and an exhausted prefix never restricts the selector.
// Move the selected item to the front for the retention cost model.
func (s *quantumSearch) selectTrial(a *allocator, step int) {
	q := s.queue
	eligible := q
	if s.initial > 0 && s.stats.Trials%3 != 0 {
		eligible = q[:s.initial]
	}
	j := a.choose(eligible, step, s.stats.Quantum)
	q[0], q[j] = q[j], q[0]
	if s.initial > 0 {
		if j < s.initial {
			s.initial--
		} else {
			// Keep the displaced child within the prefix after queue[0] is removed.
			q[j], q[s.initial] = q[s.initial], q[j]
		}
	}
}
