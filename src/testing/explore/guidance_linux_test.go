// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"math"
	"runtime"
	"slices"
	"strconv"
	"testing"
)

type phase string

func (phase) String() string { panic("must not invoke user methods") }

func TestGuidanceReplay(t *testing.T) {
	State("outside", true)
	Maximize("outside", 99)
	if len(events) != 0 {
		t.Fatal(events)
	}
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		State("phase", phase("ready"))
		Maximize("balance", int64(math.MinInt64))
		Boundary()
		lost := Buggify("lost reply")
		State("lost", lost)
		State("phase", phase("committed"))
		Maximize("balance", -1)
		Maximize("gap", uint64(math.MaxUint64-1))
		if lost {
			State("phase", "retry")
			Maximize("gap", uint64(math.MaxUint64))
		}
		Always("once", !lost)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var failure Result
	stats, err := c.campaign(42, 8, func(_ string, r Result) error {
		failure = r
		return nil
	})
	if err != nil || stats.Trials != 2 || stats.States != 5 || stats.Transitions != 2 ||
		stats.Maxima["balance"] != "-1" || stats.Maxima["gap"] != "18446744073709551615" ||
		!failure.Failed() || stats.GuidanceSaturated {
		t.Fatal(stats, failure, err)
	}
	if failure.Events[0].Value != `"ready"` || failure.Events[1].Value != "-9223372036854775808" {
		t.Fatal(failure.Events)
	}
	data, err := (Archive{Seed: 42, Setup: "guidance", Result: failure}).MarshalBinary()
	if err != nil {
		t.Fatal(err)
	}
	var a Archive
	if err := a.UnmarshalBinary(data); err != nil || !slices.Equal(a.Result.Events, failure.Events) {
		t.Fatal(a, err)
	}
	if err := c.Replay(a.Result); err != nil {
		t.Fatal(err)
	}
	base, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.promote(base, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(a.Result); err != nil {
		t.Fatal(err)
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	for _, i := range []int{0, 1} {
		a.Result.Events[i].Value += "x"
		var div *Divergence
		if err := c.Replay(a.Result); !errors.As(err, &div) || div.Field != "event" || div.Index != i {
			t.Fatalf("changed event %d: %v", i, err)
		}
		a.Result.Events[i] = failure.Events[i]
	}
}

func TestGuidanceRewards(t *testing.T) {
	g := newGuidance()
	begin := Event{Kind: "state", Name: "term", Value: "1"}
	end := Event{Kind: "state", Name: "term", Value: "2"}
	goal := Event{Kind: "sometimes", Name: "active"}
	trace := []Event{begin, begin, end, goal, goal}
	for i := 1; i <= 10; i++ {
		if i == 2 {
			trace = append(trace, Event{Kind: "sometimes", Name: "other"})
		} else if i == 3 {
			trace = trace[:5]
		}
		v, _ := g.observe(trace, i)
		if i == 1 && (v.coverage != 0.5 || v.hints != 0.5) || i == 10 && (v.coverage != 0.05 || v.hints != 0.05) {
			t.Fatal(i, v)
		}
	}
	if len(g.edges) != 1 || g.goals["active"].hits != 10 {
		t.Fatal(g)
	}
	v, _ := g.observe([]Event{end, begin, goal, {Kind: "sometimes", Name: "election"}}, 11)
	if v.coverage != 0.5 || v.hints != 0.5 || len(g.edges) != 2 {
		t.Fatal(v, g)
	}
	for i, value := range []string{"-100", "-99", "-99", "-100", "-4", "0", "20", "9", "18446744073709551614", "18446744073709551615"} {
		v, improved := g.observe([]Event{{Kind: "maximize", Name: "distance", Value: value}}, i+12)
		want := i != 2 && i != 3 && i != 7
		if improved != want || v.hints != 0 {
			t.Fatal(i, value, v, g.maxima)
		}
	}
	for i := range guidanceLimit + 1 {
		g.observe([]Event{{Kind: "state", Name: "dynamic", Value: strconv.Itoa(i)}}, i+24)
	}
	if !g.saturated || len(g.states) != guidanceLimit {
		t.Fatal(len(g.states))
	}
}

func TestGuidanceLocalRecord(t *testing.T) {
	a, err := newAllocator("auto", 42)
	if err != nil {
		t.Fatal(err)
	}
	s := &quantumSearch{}
	a.observe(Result{}, campaignTrial{parent: -1}, s)
	a.observe(Result{}, campaignTrial{parent: 0}, s)
	record := Result{Events: []Event{{Kind: "maximize", Name: "lag", Value: "3"}}}
	a.observe(record, campaignTrial{parent: 1}, s)
	a.observe(record, campaignTrial{parent: 1}, s)
	if a.arms[1].best.combined != 0 || a.arms[2].best.combined != 0.5 ||
		a.arms[3].best.combined != 0 || s.stats.Reward != 0.5 {
		t.Fatal(a.arms, s.stats)
	}
}

func TestDelayedCredit(t *testing.T) {
	a, err := newAllocator("auto", 42)
	if err != nil {
		t.Fatal(err)
	}
	s := &quantumSearch{}
	a.observe(Result{}, campaignTrial{parent: -1}, s)
	for i := range 3 {
		a.selectStrategy(i)
		q := campaignTrial{parent: i, plan: make([]Action, i+1), width: 2}
		var r Result
		if i == 2 {
			r.Events = []Event{{Kind: "failure", Name: "late"}}
		}
		a.observe(r, q, s)
	}
	if math.Abs(a.arms[1].best.combined-0.64) > 1e-10 || a.arms[2].best.combined != 0.8 ||
		a.arms[0].visits != 2 || a.arms[1].visits != 2 || a.arms[2].visits != 2 ||
		s.stats.Reward != 1 || a.policies[0].Reward != 0 || a.policies[1].Reward != 0 || a.policies[2].Reward != 1 {
		t.Fatal(a.arms, s.stats, a.policies)
	}
	// A second copy of the same discovery cannot increase the target.
	a.propagate(2, rewards{1, 1, 1})
	// Correcting two earlier labels must match fitting them from scratch.
	want := newContextual()
	for i, target := range []float64{0.64, 0.8, 1} {
		want.models[0].update(a.arms[i+1].sample.x, target)
	}
	for i, w := range want.models[0].weights {
		if math.Abs(a.model.models[0].weights[i]-w) > 1e-10 {
			t.Fatal(a.model.models[0].weights, want.models[0].weights)
		}
	}
}
