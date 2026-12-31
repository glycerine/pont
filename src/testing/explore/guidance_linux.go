// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"reflect"
	"strconv"
)

type integer interface {
	~int | ~int8 | ~int16 | ~int32 | ~int64 |
		~uint | ~uint8 | ~uint16 | ~uint32 | ~uint64 | ~uintptr
}

// State records a stable, low-cardinality description of the simulation.
// Campaigns reward new values and rare changes of the same named property.
// Values are observations, never proof that two snapshots are equivalent.
func State[T interface{ integer | ~string | ~bool }](name string, value T) {
	if !recording {
		return
	}
	// Preserve the underlying value of named types without invoking
	// application String or MarshalJSON methods in the simulated process.
	v := reflect.ValueOf(value)
	var s string
	switch v.Kind() {
	case reflect.String:
		s = strconv.Quote(v.String())
	case reflect.Bool:
		s = strconv.FormatBool(v.Bool())
	case reflect.Int, reflect.Int8, reflect.Int16, reflect.Int32, reflect.Int64:
		s = strconv.FormatInt(v.Int(), 10)
	default:
		s = strconv.FormatUint(v.Uint(), 10)
	}
	events = append(events, Event{Kind: "state", Name: name, Value: s})
}

// Maximize rewards a new high for a named integer measurement. Higher
// values should mean closer to a condition worth investigating.
func Maximize[T integer](name string, value T) {
	if !recording {
		return
	}
	var s string
	if value < 0 {
		s = strconv.FormatInt(int64(value), 10)
	} else {
		s = strconv.FormatUint(uint64(value), 10)
	}
	events = append(events, Event{Kind: "maximize", Name: name, Value: s})
}

// Compare canonical decimal integers across the full int64 and uint64
// ranges, including adjacent values that would round to the same float64.
func higher(value, prior string) bool {
	if prior == "" {
		return true
	}
	neg := value[0] == '-'
	if neg != (prior[0] == '-') {
		return !neg
	}
	if len(value) != len(prior) {
		return (len(value) > len(prior)) != neg
	}
	if neg {
		return value < prior
	}
	return value > prior
}

const guidanceLimit = 4096

type transition struct{ name, from, to string }
type frequency struct{ last, hits int }

type guidance struct {
	states    map[Event]bool
	edges     map[transition]frequency
	goals     map[string]frequency
	maxima    map[string]string
	saturated bool
	// Event offsets of new goals and high-water marks in this trial.
	// Only cooperative searches that use hints request them.
	milestones []int
}

func newGuidance() guidance {
	return guidance{states: make(map[Event]bool), edges: make(map[transition]frequency),
		goals: make(map[string]frequency), maxima: make(map[string]string)}
}

// Count at most one hit per trial, regardless of loop iteration count.
// The first hit earns full credit. A ubiquitous signal decays as 1/trial.
func rarity[K comparable](counts map[K]frequency, key K, trial int, saturated *bool) float64 {
	f := counts[key]
	if f.last == trial {
		return 0
	}
	if f.hits == 0 && len(counts) >= guidanceLimit {
		*saturated = true
		return 0
	}
	counts[key] = frequency{trial, f.hits + 1}
	return 0.5 * float64(trial-f.hits) / float64(trial)
}

// Return high-water progress separately. It depends on the order in which
// the campaign discovered results and only earns immediate credit.
func (g *guidance) observe(events []Event, trial int) (v rewards, progress bool) {
	var last map[string]string
	g.milestones = g.milestones[:0]
	for i, e := range events {
		switch e.Kind {
		case "sometimes":
			score := rarity(g.goals, e.Name, trial, &g.saturated)
			if score == 0.5 && g.milestones != nil {
				g.milestones = append(g.milestones, i)
			}
			v.hints = max(v.hints, score)
		case "maximize":
			prior := g.maxima[e.Name]
			if prior == "" && len(g.maxima) >= guidanceLimit {
				g.saturated = true
				continue
			}
			if higher(e.Value, prior) {
				g.maxima[e.Name] = e.Value
				progress = true
				if g.milestones != nil {
					g.milestones = append(g.milestones, i)
				}
			}
		case "state":
			if !g.states[e] {
				if len(g.states) >= guidanceLimit {
					g.saturated = true
				} else {
					g.states[e] = true
					v.coverage = 0.5
				}
			}
			if last == nil {
				last = make(map[string]string)
			}
			if old, ok := last[e.Name]; ok && old != e.Value {
				edge := transition{e.Name, old, e.Value}
				v.coverage = max(v.coverage, rarity(g.edges, edge, trial, &g.saturated))
			}
			last[e.Name] = e.Value
		}
	}
	// A lone goal is the developer's only hint. Keep its full weight until
	// another goal or measurement competes for the same reward channel.
	// Decide after the loop so event order cannot give a common goal priority.
	if len(g.goals) == 1 && len(g.maxima) == 0 && v.hints > 0 {
		v.hints = 0.5
	}
	return v, progress
}
