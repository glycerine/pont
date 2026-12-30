// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package explore

import (
	"fmt"
	"math"
	"slices"
)

// Event is an explicit observation in execution order.
type Event struct{ Kind, Name string }

// Keep instrumentation inert outside workers, including in the controller.
var recording bool
var events []Event

// Cover records an application-defined coverage point.
func Cover(name string) {
	if recording {
		events = append(events, Event{"cover", name})
	}
}

// Sometimes rewards reaching a goal. Missing a goal is not a failure.
func Sometimes(name string, ok bool) {
	if recording && ok {
		events = append(events, Event{"sometimes", name})
	}
}

// Always records a counterexample without interrupting the simulation.
func Always(name string, ok bool) {
	if recording && !ok {
		events = append(events, Event{"failure", name})
	}
}

// Failed reports a violated invariant or abnormal worker exit.
func (r Result) Failed() bool {
	return r.Status != 0 || slices.ContainsFunc(r.Events, func(e Event) bool { return e.Kind == "failure" })
}

// Replay reruns the intervention and checks every recorded alternative,
// choice, observation and exit status, including trace length.
func (c *Checkpoint) Replay(want Result) error {
	got, err := c.Run(want.Action)
	if err != nil {
		return err
	}
	if !slices.Equal(got.Trace, want.Trace) {
		i := 0
		for i < len(got.Trace) && i < len(want.Trace) && got.Trace[i] == want.Trace[i] {
			i++
		}
		return fmt.Errorf("explore: schedule diverged at word %d", i)
	}
	if !slices.Equal(got.Events, want.Events) || got.Status != want.Status {
		return fmt.Errorf("explore: observations or worker status diverged")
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
	seen := make(map[Event]bool)
	edges := make(map[[2]uint64]bool)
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
		reward := 0.0
		var prev, target uint64
		more := false
		index := 0
		for tr := r.Trace; len(tr) > 0; tr = tr[2+tr[0]:] {
			if step == 0 {
				arms = append(arms, arm{})
			}
			if index == action.Start {
				target = tr[2]
			}
			// Once the delayed goroutine has run, a longer squeeze
			// would produce exactly the same prefix and outcome.
			if index == action.Start+action.Duration {
				more = tr[2] == target
			}
			index++
			edge := [2]uint64{prev, tr[1]}
			if !edges[edge] {
				edges[edge] = true
				reward += 0.05
			}
			prev = tr[1]
		}
		goal := false
		for _, e := range r.Events {
			if !seen[e] {
				seen[e] = true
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
		if step > 0 {
			a := &arms[action.Start]
			a.pulls++
			a.total += min(1, reward)
			a.done = !more
		}
	}
	return results, nil
}
