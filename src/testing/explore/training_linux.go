// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"math/bits"
	"os"
	"slices"
)

// Store bounded observations instead of trusting a serialized covariance.
// Refit under the current ridge prior, discounting each old row to 1/4.
// No baseline, scheduling plan, counter, novelty set or RNG state is reused.
const trainingWindow = 64

type training struct {
	Identity string
	Names    [12]Event
	Rows     []trainingRow
}

type trainingRow struct {
	Kind           int
	Site           uint64
	Strategy       string
	X              vector
	Reward, Target float64 // observed strategy reward and corrected action target
}

func (a *allocator) loadTraining(setup string, stats *costStats) (*training, error) {
	build := os.Getenv("PONT_LEARNING_BUILD")
	if setup == "" || build == "" || a.model == nil {
		return nil, nil
	}
	exe, err := executable()
	if err != nil {
		return nil, err
	}
	if exe != build {
		return nil, errors.New("explore: workload changed during discovery")
	}
	scope := fmt.Sprintf("v1:%s:%q:%q:%q:%q:%q", exe, os.Getenv("PONT_TEST"), os.Getenv("PONT_RUN"), setup, runtimeSettings(false), a.mode)
	id := fmt.Sprintf("%x", sha256.Sum256([]byte(scope)))
	cold := &training{Identity: id}
	data, err := os.ReadFile(os.Getenv("PONT_CONTROL_DIR") + "/training.in")
	if errors.Is(err, os.ErrNotExist) {
		return cold, nil
	}
	if err != nil {
		return nil, err
	}
	var h training
	if len(data) > 64<<10 || json.Unmarshal(data, &h) != nil || len(h.Rows) > trainingWindow {
		return nil, errors.New("explore: malformed learning history")
	}
	if h.Identity != id {
		return cold, nil
	}
	if err := h.restore(a); err != nil {
		return nil, err
	}
	stats.TrainingLoaded = len(h.Rows)
	return &h, nil
}

func (h *training) restore(a *allocator) error {
	c := a.model
	bad := errors.New("explore: invalid training row")
	for i, e := range h.Names {
		if e == (Event{}) {
			continue
		}
		if e.Kind != [3]string{"cover", "sometimes", "state"}[i/4] || c.names[i/4][e] != 0 {
			return bad
		}
		c.names[i/4][e] = 1 << i
	}
	totals := make(map[string]float64)
	counts := make(map[string]int)
	for _, r := range h.Rows {
		if r.Reward < 0 || r.Target < r.Reward || r.Target > 1 || r.X[0] != 1 {
			return bad
		}
		var m *linearModel
		switch r.Kind {
		case 0, Select, Timer:
			m = &c.models[r.Kind]
		case Fault:
			m = c.faults[r.Site]
			if m == nil {
				if len(c.faults) >= 16 {
					return bad
				}
				m = new(linearModel)
				m.init()
				c.faults[r.Site] = m
			}
		default:
			return bad
		}
		x := r.X
		for i, v := range x {
			if v < 0 || v > 2 {
				return bad
			}
			x[i] *= 0.5
		}
		m.update(x, 0.5*r.Target)
		totals[r.Strategy] += r.Reward
		counts[r.Strategy]++
	}
	// One virtual observation after the mandatory sweep. Keep it out of
	// all published counts and direct rewards.
	for name, sum := range totals {
		totals[name] = sum / float64(counts[name])
	}
	a.prior = totals
	return nil
}

func (h *training) save(a *allocator, stats *costStats) error {
	c := a.model
	// Include only decisions made by this controller. Some campaigns
	// produce only baselines, which must not replace a useful history.
	var added []trainingRow
	for i := len(a.arms) - 1; i >= 0 && len(added) < trainingWindow; i-- {
		n := &a.arms[i]
		o := n.sample
		if o == nil || o.model == &c.otherFaults {
			continue
		}
		row := trainingRow{Strategy: o.strategy, X: o.x, Reward: o.reward, Target: n.best.combined}
		switch o.model {
		case &c.models[0]:
		case &c.models[Select]:
			row.Kind = Select
		case &c.models[Timer]:
			row.Kind = Timer
		default:
			row.Kind = Fault
			for site, m := range c.faults {
				if m == o.model {
					row.Site = site
					break
				}
			}
		}
		added = append(added, row)
	}
	if len(added) == 0 {
		return nil
	}
	slices.Reverse(added)
	h.Rows = append(h.Rows, added...)
	h.Rows = h.Rows[max(0, len(h.Rows)-trainingWindow):]
	// Expire feature names when their last supporting row ages out.
	h.Names = [12]Event{}
	for _, group := range c.names {
		for e, mask := range group {
			index := bits.TrailingZeros16(mask)
			for j := range h.Rows {
				x := &h.Rows[j].X[8+index]
				if len(e.Name)+len(e.Value) > 256 {
					*x = 0
				}
				if *x != 0 {
					h.Names[index] = e
					break
				}
			}
		}
	}
	data, err := json.Marshal(h)
	if err != nil {
		return err
	}
	stats.TrainingSaved = len(h.Rows)
	return os.WriteFile(os.Getenv("PONT_CONTROL_DIR")+"/training.out", data, 0600)
}
