// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"math"
	"slices"
)

// Event is an explicit observation in execution order.
type Event struct {
	Kind, Name string
	Value      string `json:",omitempty"` // canonical scalar for State and Maximize
}

// Keep instrumentation inert outside workers, including in the controller.
var recording bool
var events []Event

// Cover records an application-defined coverage point.
func Cover(name string) {
	if recording {
		events = append(events, Event{Kind: "cover", Name: name})
	}
}

// Sometimes rewards reaching a goal. Missing a goal is not a failure.
func Sometimes(name string, ok bool) {
	if recording && ok {
		events = append(events, Event{Kind: "sometimes", Name: name})
	}
}

// Always records a counterexample without interrupting the simulation.
func Always(name string, ok bool) {
	if recording && !ok {
		events = append(events, Event{Kind: "failure", Name: name})
	}
}

// Failed reports a violated invariant or abnormal worker exit.
func (r Result) Failed() bool {
	return r.Status != 0 || slices.ContainsFunc(r.Events, func(e Event) bool { return e.Kind == "failure" })
}

// Replay reruns the intervention and checks every recorded alternative,
// choice, observation and exit status, including trace length.
func (c *Checkpoint) Replay(want Result) error {
	if want.Quantum != 0 && want.Quantum != c.quantum {
		if c.cache != nil {
			return fmt.Errorf("explore: promoted checkpoint has a different quantum")
		}
		defer func(old uint32) { c.quantum = old }(c.quantum)
		c.quantum = want.Quantum
	}
	c.expected = &want
	defer func() { c.expected = nil }()
	got, err := c.RunChoices(want.Plan(), want.Overrides)
	if err != nil {
		return err
	}
	if err := compareReport(want, got); err != nil {
		return err
	}
	return nil
}

// Search observes FIFO first, then uses a UCB1 bandit to choose which
// contested dequeue to squeeze for one decision longer. It returns up to
// budget distinct interventions in execution order, including FIFO.
// Save any Result as JSON to check with Replay at the same checkpoint.
func (c *Checkpoint) Search(budget int) ([]Result, error) {
	if budget < 1 {
		return nil, fmt.Errorf("explore: need a positive budget")
	}
	type arm struct {
		pulls int
		total float64
		done  bool
	}
	var arms []arm
	f := newFeedback()
	var results []Result
	for step := range budget {
		var action Action
		if step > 0 {
			best, score := -1, -1.0
			for i, a := range arms {
				if a.done {
					continue
				}
				if a.pulls == 0 {
					best = i
					break
				}
				n := float64(a.pulls)
				if s := a.total/n + math.Sqrt(2*math.Log(float64(step))/n); s > score {
					best, score = i, s
				}
			}
			if best < 0 {
				break
			}
			action = Action{Start: best, Duration: arms[best].pulls + 1}
		}
		r, err := c.Run(action)
		if err != nil {
			return results, err
		}
		results = append(results, r)
		if step == 0 {
			arms = make([]arm, decisions(r.Trace))
		}
		reward := f.score(r)
		if step > 0 {
			a := &arms[action.Start]
			a.pulls++
			a.total += reward
			a.done = !canExtend(r, action)
		}
	}
	return results, nil
}

type feedback struct {
	seen   map[Event]bool
	edges  map[[2]uint64]bool
	blocks map[uint64]bool
	maxima map[string]string
}

func newFeedback() feedback {
	return feedback{make(map[Event]bool), make(map[[2]uint64]bool), make(map[uint64]bool), make(map[string]string)}
}
func (f feedback) score(r Result) float64 {
	reward := 0.0
	var prev uint64
	for tr := r.Trace; len(tr) > 0; tr = tr[2+tr[0]:] {
		edge := [2]uint64{prev, tr[1]}
		if !f.edges[edge] {
			f.edges[edge] = true
			reward += 0.05
		}
		prev = tr[1]
	}
	goal := false
	for _, e := range r.Events {
		if e.Kind == "maximize" {
			if higher(e.Value, f.maxima[e.Name]) {
				f.maxima[e.Name] = e.Value
				goal = true
			}
			continue
		}
		if !f.seen[e] {
			f.seen[e] = true
			reward += 0.25
		}
		goal = goal || e.Kind == "sometimes"
	}
	if goal {
		reward += 0.5
	}
	if r.Failed() {
		reward = 1
	}

	for _, id := range r.Blocks {
		if !f.blocks[id] {
			reward += 0.1
			f.blocks[id] = true
		}
	}
	return min(1, reward)
}

// Signature identifies the ordered assertion failures or worker outcome.
func (r Result) Signature() string {
	if r.TimedOut {
		return "timeout"
	}
	if r.Status != 0 {
		return fmt.Sprintf("exit:%d@%x", r.Status, r.PanicSite)
	}
	var names string
	for _, ev := range r.Events {
		if ev.Kind == "failure" {
			names += fmt.Sprintf("%q", ev.Name)
		}
	}
	return names
}
