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
)

// Choice records an immediate select contest or a fake timer tie.
// Site is the select caller text offset or virtual deadline. Candidates are
// compiler case indices or per-heap registration IDs, seeded winner first.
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
	var out []Choice
	for w := b.Words[:b.Used]; len(w) > 0; {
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
