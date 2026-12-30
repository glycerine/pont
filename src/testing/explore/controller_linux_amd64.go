// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package explore

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
	"time"
)

// Control handles an external runner request after Freeze. The caller supplies
// the actual setup and seed and performs its usual parent cleanup on return.
func (c *Checkpoint) Control(seed uint64, setup string) (handled bool, err error) {
	dir := os.Getenv("PONT_CONTROL_DIR")
	if dir == "" {
		return false, nil
	}
	defer func() {
		if handled && err == nil {
			err = os.WriteFile(dir+"/done", nil, 0600)
		}
	}()
	budget, err := strconv.Atoi(os.Getenv("PONT_TRIALS"))
	if err != nil || budget < 1 || budget > 100000 {
		return true, errors.New("explore: invalid trial budget")
	}
	write := func(name string, r Result) error {
		b, err := (Archive{Seed: seed, Setup: setup, Result: r}).MarshalBinary()
		if err != nil {
			return err
		}
		path := dir + "/" + name
		if err = os.WriteFile(path+".tmp", b, 0600); err != nil {
			return err
		}
		return os.Rename(path+".tmp", path)
	}
	switch os.Getenv("PONT_OPERATION") {
	case "record":
		r, err := c.RunPlan(nil)
		if err == nil {
			err = write("record", r)
		}
		return true, err
	case "replay", "reduce":
		var a Archive
		b, err := os.ReadFile(dir + "/input")
		if err != nil {
			return true, err
		}
		if err = a.UnmarshalBinary(b); err != nil {
			return true, err
		}
		if err = a.Validate(seed, setup); err != nil {
			return true, err
		}
		if os.Getenv("PONT_OPERATION") == "replay" {
			return true, c.Replay(a.Result)
		}
		r, err := c.Minimize(a.Result, budget)
		if err == nil {
			err = write("bug-reduced", r)
		}
		return true, err
	case "campaign":
		stats, err := c.campaign(seed, budget, write)
		if err != nil {
			return true, err
		}
		data, err := json.Marshal(stats)
		if err != nil {
			return true, err
		}
		return true, os.WriteFile(dir+"/stats", data, 0600)
	}
	return true, errors.New("explore: unknown operation")
}

func (c *Checkpoint) campaign(seed uint64, budget int, write func(string, Result) error) (stats costStats, err error) {
	if c.box == nil || recording {
		return stats, errors.New("explore: campaign requires an open checkpoint")
	}
	p := retention{}
	p.stats.Seed = seed
	startNS := monotonic()
	failures := map[string]bool{}
	var wall time.Duration
	if value := os.Getenv("PONT_CAMPAIGN_WALL"); value != "" {
		wall, err = time.ParseDuration(value)
		if err != nil || wall <= 0 {
			return costStats{}, errors.New("explore: invalid campaign duration")
		}
	}
	if limit := os.Getenv("PONT_CHECKPOINT_KIB"); limit != "" {
		p.budgetKiB, err = strconv.ParseInt(limit, 10, 64)
		if err != nil || p.budgetKiB < 0 {
			return costStats{}, errors.New("explore: invalid checkpoint budget")
		}
	}
	defer func() { err = errors.Join(err, c.release()) }()
	policy, err := newAllocator(os.Getenv("PONT_POLICY"), seed)
	if err != nil {
		return costStats{}, err
	}
	p.stats.Policy = policy.mode
	queue := []campaignTrial{{parent: -1}}
	capacity := budget
	if policy.mode != "" && policy.mode != "fifo" {
		capacity = min(100000, 4*budget)
	}

	for i := 0; i < len(queue) && i < budget; i++ {
		if i > 0 && wall > 0 && monotonic()-startNS >= int64(wall) {
			p.stats.WallLimitReached = true
			break
		}
		j := i + policy.choose(queue[i:], i)
		queue[i], queue[j] = queue[j], queue[i]
		q := queue[i]
		if err := p.prepare(c, queue[i:min(budget, len(queue))]); err != nil {
			return costStats{}, err
		}
		resumed := c.cache != nil
		begin := monotonic()
		r, err := c.RunChoices(q.plan, q.overrides)
		elapsed := monotonic() - begin
		p.stats.Trials++
		if resumed && c.cache != nil {
			p.stats.Resumes++
		} else if resumed {
			p.stats.LostPromotions++
		}
		if i == 0 && err == nil && r.Status == 0 && p.budgetKiB > 0 {
			p.base = r
			p.candidates = prices(r, c.box)
			p.overhead = max(1, elapsed-(c.box.finishNS-c.box.startNS))
		}
		if err == errChoice {
			p.stats.Unreachable++
			policy.observe(Result{}, q.parent)
			continue
		}
		if err != nil {
			return costStats{}, err
		}
		policy.observe(r, q.parent)
		p.stats.MinorFaults += r.MinorFaults
		p.stats.PeakWorkerKiB = max(p.stats.PeakWorkerKiB, r.PeakKiB)
		if r.Failed() {
			if p.stats.FirstFailureTrial == 0 {
				p.stats.FirstFailureTrial = i + 1
				p.stats.FirstFailureNS = monotonic() - startNS
			}
			failures[r.Signature()] = true
			if err = write(fmt.Sprintf("bug-%06d", i), r); err != nil {
				return costStats{}, err
			}
		}
		queue = q.extend(queue, i, r, capacity)
	}
	if err := c.release(); err != nil {
		return costStats{}, err
	}
	p.stats.WallNS = monotonic() - startNS
	p.stats.DistinctFailures = len(failures)
	p.stats.CoverPoints = len(policy.blocks) + len(policy.events)
	return p.stats, nil
}

func (q campaignTrial) extend(queue []campaignTrial, i int, r Result, capacity int) []campaignTrial {
	// Generate squeezes before overrides to visit each combination once.
	// Interleave kinds so a long scheduler trace cannot consume every slot.
	start, index := 0, 0
	if n := len(q.plan); n > 0 {
		a := q.plan[n-1]
		start = a.Start + a.Duration
	}
	if n := len(q.overrides); n > 0 {
		index = q.overrides[n-1].Index + 1
	}
	limit := decisions(r.Trace)
	for len(queue) < capacity && (index < len(r.Choices) || start < limit) {
		if index < len(r.Choices) && len(q.overrides) < 32 {
			d := r.Choices[index]
			for pick := 1; pick < len(d.Candidates) && len(queue) < capacity; pick++ {
				queue = append(queue, campaignTrial{i, q.plan, append(slices.Clone(q.overrides), Override{Index: index, Kind: d.Kind, Pick: pick})})
			}
		}
		if start < limit && len(q.overrides) == 0 && len(q.plan) < 32 && len(queue) < capacity {
			queue = append(queue, campaignTrial{i, append(slices.Clone(q.plan), Action{start, 1}), nil})
		}
		index++
		start++
	}
	return queue
}
