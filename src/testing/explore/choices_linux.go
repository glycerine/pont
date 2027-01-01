// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"internal/runtime/branch"
	"slices"
)

const (
	Select = branch.Select
	Timer  = branch.Timer
	Fault  = branch.Fault
)

func validChoiceKind(kind int) bool {
	return kind == Select || kind == Timer || kind == Fault
}

// Buggify offers the explorer a chance to inject a simulated fault on this
// call. Use a stable name for the fault and implement it in the true branch.
// Each occurrence is a separate decision. Outside exploration workers and
// on the baseline it always returns false.
func Buggify(name string) bool {
	if !recording {
		return false
	}
	// FNV-1a gives a stable site ID across processes and PIE load addresses.
	site := uint64(14695981039346656037)
	for i := 0; i < len(name); i++ {
		site = (site ^ uint64(name[i])) * 1099511628211
	}
	if !buggify(site) {
		return false
	}
	events = append(events, Event{Kind: "buggify", Name: name})
	return true
}

// Choice records an immediate select contest, fake timer tie or Buggify call.
// Site is the select caller text offset, virtual deadline or fault name hash.
// Candidates are compiler case indices, per-heap registration IDs (seeded
// winner first) or [0, 1] for a fault (normal, injected).
// Position is the number of contested local dequeues so far.
type Choice struct {
	Kind, Position int
	Site, Actor    uint64
	Pick           int
	Candidates     []uint64
}

// Override selects candidate Pick at chronological contest Index of
// the expected Kind. Both indices start at zero.
type Override = branch.Override

var errChoice = errors.New("explore: missing contest, wrong kind or invalid candidate")

func decodeChoices(b *branch.Buffer) []Choice {
	return unpackChoices(b.Words[:b.Used])
}

func unpackChoices(words []uint64) []Choice {
	var out []Choice
	for w := words; len(w) > 0; {
		end := branch.Header + int(w[5])
		out = append(out, Choice{int(w[0]), int(w[1]), w[2], w[3], int(w[4]), slices.Clone(w[branch.Header:end])})
		w = w[end:]
	}
	return out
}

func sameChoices(a, b []Choice) bool {
	return slices.EqualFunc(a, b, func(x, y Choice) bool {
		return x.Kind == y.Kind && x.Position == y.Position && x.Site == y.Site && x.Actor == y.Actor && x.Pick == y.Pick && slices.Equal(x.Candidates, y.Candidates)
	})
}

// RunChoices combines a schedule with up to 32 strictly ordered overrides.
// An unreachable or invalid override returns an error.
func (c *Checkpoint) RunChoices(plan []Action, overrides []Override) (Result, error) {
	return c.run(plan, overrides, 0)
}

// SearchChoices runs the seeded schedule and then each single alternative
// in trace order, stopping at budget. Replay checks the resulting contests.
func (c *Checkpoint) SearchChoices(plan []Action, budget int) ([]Result, error) {
	if budget < 1 {
		return nil, errors.New("explore: need a positive budget")
	}
	base, err := c.RunPlan(plan)
	if err != nil {
		return nil, err
	}
	out := []Result{base}
	for i, d := range base.Choices {
		for pick := 1; pick < len(d.Candidates) && len(out) < budget; pick++ {
			r, err := c.RunChoices(plan, []Override{{Index: i, Kind: d.Kind, Pick: pick}})
			if err != nil {
				return out, err
			}
			out = append(out, r)
		}
	}
	return out, nil
}
