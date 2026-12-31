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
	Quantum                       uint32
	Trials, Failures, Unreachable int
	ComputeYields                 uint64
	Reward                        float64 // sum, including zero for unreachable trials
}

// Contest indices and the residual poll budget at a Boundary depend on
// the quantum. Never move a child or a priced prefix to another queue.
type quantumSearch struct {
	stats     quantumStats
	queue     []campaignTrial
	retention retention
}

// chooseQuantum allocates one trial before choose selects its intervention.
// Sample all roots first, then compete only among nonempty queues. The
// global trial number indexes the parent's feedback in allocator.arms.
func (a *allocator) chooseQuantum(searches []quantumSearch, step int) *quantumSearch {
	if step < len(searches) {
		return &searches[step]
	}
	var live [maxQuanta]*quantumSearch
	n := 0
	for i := range searches {
		if len(searches[i].queue) != 0 {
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
	if a.mode == "fifo" {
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
	if a.mode == "uniform" || step%4 == 0 {
		return live[start]
	}
	var best *quantumSearch
	high := -1.
	for k := range n {
		s := live[(start+k)%n]
		if score := a.score(s.stats.Reward, s.stats.Trials, step); score > high {
			best, high = s, score
		}
	}
	return best
}
