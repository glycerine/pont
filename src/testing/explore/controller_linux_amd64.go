// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package explore

import (
	"errors"
	"fmt"
	"os"
	"slices"
	"strconv"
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
		type trial struct {
			plan      []Action
			overrides []Override
		}
		queue := []trial{{}}
		for i := 0; i < len(queue); i++ {
			q := queue[i]
			r, err := c.RunChoices(q.plan, q.overrides)
			if err == errChoice {
				continue
			}
			if err != nil {
				return true, err
			}
			if r.Failed() {
				if err = write(fmt.Sprintf("bug-%06d", i), r); err != nil {
					return true, err
				}
			}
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
			for len(queue) < budget && (index < len(r.Choices) || start < limit) {
				if index < len(r.Choices) && len(q.overrides) < 32 {
					d := r.Choices[index]
					for pick := 1; pick < len(d.Candidates) && len(queue) < budget; pick++ {
						queue = append(queue, trial{q.plan, append(slices.Clone(q.overrides), Override{Index: index, Kind: d.Kind, Pick: pick})})
					}
				}
				if start < limit && len(q.overrides) == 0 && len(q.plan) < 32 && len(queue) < budget {
					queue = append(queue, trial{append(slices.Clone(q.plan), Action{start, 1}), nil})
				}
				index++
				start++
			}
		}
		return true, nil
	}
	return true, errors.New("explore: unknown operation")
}
