// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"math"
	"math/bits"
	"slices"
)

// Plan returns an independent copy of the interventions from the root.
func (r Result) Plan() []Action {
	if r.Action == (Action{}) && len(r.Then) == 0 {
		return nil
	}
	return append([]Action{r.Action}, r.Then...)
}

type prefix struct {
	quantum               uint32
	plan                  []Action
	words, position       int
	choiceWords, contests int
}

func (p *prefix) matches(plan []Action) bool {
	n := len(p.plan)
	return len(plan) >= n && slices.Equal(plan[:n], p.plan) && (len(plan) == n || plan[n].Start >= p.position)
}

func decisions(trace []uint64) int {
	n := 0
	for len(trace) > 0 {
		n++
		trace = trace[2+trace[0]:]
	}
	return n
}

// A single extra live checkpoint bounds both memory and process count.
// Its trace prefix stays in the mailbox. Suffix workers inherit events
// and compiler counters through copy-on-write.
func (c *Checkpoint) promote(r Result, boundary int) error {
	if c.workers > 1 {
		return errors.New("explore: use campaign promotion for a cooperative checkpoint")
	}
	if c.box.limits.Processes < 3 {
		return errors.New("explore: promotion exceeds process budget")
	}
	plan := r.Plan()
	words := r.Boundaries[boundary]
	if r.Quantum != c.quantum {
		return errors.New("explore: promotion requires the original quantum")
	}
	p := &prefix{quantum: c.quantum, plan: plan, words: words, position: decisions(r.Trace[:words])}
	got, err := c.run(plan, nil, boundary+1)
	if err != nil {
		return err
	}
	c.cache = p
	p.choiceWords, p.contests = c.box.choices.Used, len(got.Choices)
	if p.contests > len(r.Choices) || !sameChoices(got.Choices, r.Choices[:p.contests]) || !slices.Equal(got.Trace, r.Trace[:words]) {
		return errors.New("explore: promotion prefix diverged")
	}
	return nil
}

func (c *Checkpoint) release() error {
	if c.cache == nil {
		return nil
	}
	return c.exchange(releaseSuffix)
}

// Campaign contains complete root-relative replay records. Parent[i] is
// the earlier trial extended by trial i. The FIFO root has parent -1.
type Campaign struct {
	Trials              []Result
	Parent              []int
	Promotions, Resumes int
}

type node struct {
	plan        []Action
	next, limit int
	cursor      uint
	longer      []Action
	visits      int
	total       float64
	goal        bool
}

func (n *node) available() bool { return n.next < n.limit || len(n.longer) > 0 }
func (n *node) take() []Action {
	var a Action
	if n.next < n.limit {
		start := n.next
		origin := 0
		if len(n.plan) > 0 {
			last := n.plan[len(n.plan)-1]
			origin = last.Start + last.Duration
		}
		// On long traces, sample the start, midpoint, quarters, etc.
		// Skip holes above the actual length in the next power of two.
		if span := n.limit - origin; span >= 64 {
			shift := bits.UintSize - bits.Len(uint(span-1))
			for {
				offset := int(bits.Reverse(n.cursor) >> shift)
				n.cursor++
				if offset < span {
					start = origin + offset
					break
				}
			}
		}
		a = Action{start, 1}
		n.next++
	} else {
		a = n.longer[0]
		n.longer = n.longer[1:]
	}
	return append(slices.Clone(n.plan), a)
}

// SearchTree explores plans of up to depth squeezes. Each prefix is a
// bandit arm. Novel outcomes reward its ancestors at half credit per hop.
// A marked prefix may be promoted for a burst of suffix trials. Replay
// always starts at the original checkpoint, even after a cache hit.
func (c *Checkpoint) SearchTree(budget, depth int) (Campaign, error) {
	return c.searchTree(budget, depth, true)
}

func (c *Checkpoint) searchTree(budget, depth int, promote bool) (out Campaign, err error) {
	if budget < 1 || depth < 1 || depth > 32 {
		return out, errors.New("explore: invalid budget or depth")
	}
	defer func() {
		if e := c.release(); err == nil {
			err = e
		}
	}()
	var nodes []node
	f := newFeedback()
	for step := range budget {
		parent := -1
		var plan []Action
		if step > 0 {
			best := -1.0
			for i, n := range nodes {
				if !n.available() {
					continue
				}
				v := float64(n.visits)
				score := n.total/v + math.Sqrt(2*math.Log(float64(step+1))/v)
				// Give a newly reached goal a short burst, then
				// return to confidence-based allocation.
				if n.goal && n.visits <= 3 {
					score += 1
				}
				if score > best {
					best, parent = score, i
				}
			}
			// Backpropagation counts every trial as a root visit, even
			// when no new starting site was sampled. Reserve a quarter of
			// early trials for first squeezes unless the preferred
			// prefix reached a new Sometimes goal.
			if nodes[0].next < nodes[0].limit && nodes[0].next*4 < step && parent >= 0 && !nodes[parent].goal {
				parent = 0
			}
			if parent < 0 {
				break
			}
			n := &nodes[parent]
			plan = n.take()
			if c.cache != nil && !c.cache.matches(plan) {
				if err = c.release(); err != nil {
					return
				}
			}
			// Reuse the latest boundary between the last squeeze and
			// the next one. A squeeze in progress has a live target
			// and cannot be restarted from its middle.
			if promote && c.workers == 1 && c.box.limits.Processes >= 3 && c.cache == nil && parent > 0 && n.available() && budget-step >= 2 {
				r := out.Trials[parent]
				last := n.plan[len(n.plan)-1]
				next := plan[len(plan)-1]
				if i := r.promotable(last.Start+last.Duration, next.Start); i >= 0 {
					if err = c.promote(r, i); err != nil {
						return
					}
					out.Promotions++
				}
			}
		}
		r, e := c.RunPlan(plan)
		if e != nil {
			return out, e
		}
		if c.cache != nil {
			out.Resumes++
		}
		out.Trials = append(out.Trials, r)
		out.Parent = append(out.Parent, parent)
		reward := f.score(r)
		n := node{plan: plan, visits: 1, total: reward}
		if parent >= 0 {
			for _, ev := range r.Events {
				if ev.Kind == "sometimes" && !slices.Contains(out.Trials[parent].Events, ev) {
					n.goal = true
					break
				}
			}
		}
		if len(plan) < depth && !r.Failed() {
			n.limit = decisions(r.Trace)
		}
		if parent >= 0 {
			a := plan[len(plan)-1]
			n.next = a.Start + a.Duration
			if canExtend(r, a) {
				a.Duration++
				nodes[parent].longer = append(nodes[parent].longer, a)
			}
		}
		nodes = append(nodes, n)
		for i := parent; i >= 0; i = out.Parent[i] {
			nodes[i].visits++
			nodes[i].total += reward
			reward *= 0.5
		}
	}
	return out, nil
}

// Trace offsets and boundary offsets are both monotone.
func (r Result) promotable(start, end int) int {
	best, pos, prev := -1, 0, 0
	for i, words := range r.Boundaries {
		pos += decisions(r.Trace[prev:words])
		if pos > end {
			break
		}
		if pos >= start {
			best = i
		}
		prev = words
	}
	return best
}

func canExtend(r Result, a Action) bool {
	var target uint64
	i := 0
	for tr := r.Trace; len(tr) > 0; tr = tr[2+tr[0]:] {
		if i == a.Start {
			target = tr[2]
		}
		if i == a.Start+a.Duration {
			return tr[2] == target
		}
		i++
	}
	return false
}

// Minimize greedily deletes squeezes and shortens durations within a
// trial budget. Require the same ordered invariant failures and exit
// status. Verify the input and output separately by full root replay.
func (c *Checkpoint) Minimize(r Result, budget int) (Result, error) {
	if !r.Failed() || budget < 0 {
		return r, errors.New("explore: need a failure and nonnegative budget")
	}
	if err := c.Replay(r); err != nil {
		return r, err
	}
	if r.Quantum != 0 {
		defer func(old uint32) { c.quantum = old }(c.quantum)
		c.quantum = r.Quantum
	}
	want := r.Signature()
	for budget > 0 {
		plan := r.Plan()
		changed := false
		for i := range r.Overrides {
			candidate := slices.Delete(slices.Clone(r.Overrides), i, i+1)
			budget--
			got, err := c.RunChoices(plan, candidate)
			if err != nil && err != errChoice {
				return r, err
			}
			if err == nil && got.Signature() == want {
				r, changed = got, true
				break
			}
			if budget == 0 {
				break
			}
		}
		if changed {
			continue
		}
		for i, a := range plan {
			for d := 0; d < a.Duration && budget > 0; d++ {
				candidate := slices.Clone(plan)
				if d == 0 {
					candidate = slices.Delete(candidate, i, i+1)
				} else {
					candidate[i].Duration = d
				}
				budget--
				got, err := c.RunChoices(candidate, r.Overrides)
				if err == errChoice {
					continue
				}
				if err != nil {
					return r, err
				}
				if got.Signature() == want {
					r, changed = got, true
					break
				}
			}
			if changed || budget == 0 {
				break
			}
		}
		if !changed {
			break
		}
	}
	return r, c.Replay(r)
}
