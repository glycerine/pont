// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

func TestBuggify(t *testing.T) {
	if Buggify("lost reply") {
		t.Fatal("injected outside a worker")
	}
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		Buggify("lost reply")
		Boundary()
		readyPair()
		Always("applied once", !Buggify("lost reply"))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	rs, err := c.SearchChoices(nil, 8)
	if err != nil || len(rs) != 4 {
		t.Fatal(rs, err)
	}
	base := rs[0]
	if len(base.Choices) != 3 || base.Choices[0].Kind != Fault || base.Choices[1].Kind != Select ||
		base.Choices[2].Kind != Fault || base.Choices[0].Site != base.Choices[2].Site {
		t.Fatal(base.Choices)
	}
	for i, r := range rs {
		if r.Failed() != (i == 3) || slices.Contains(r.Events, Event{Kind: "buggify", Name: "lost reply"}) != (i == 1 || i == 3) {
			t.Fatalf("trial %d: %+v", i, r)
		}
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
	if err := c.promote(base, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(rs[3]); err != nil {
		t.Fatal(err)
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	both, err := c.RunChoices(nil, []Override{rs[1].Overrides[0], rs[3].Overrides[0]})
	if err != nil || !both.Failed() {
		t.Fatal(both, err)
	}
	reduced, err := c.Minimize(both, 8)
	if err != nil || !slices.Equal(reduced.Overrides, rs[3].Overrides) {
		t.Fatal(reduced, err)
	}
	base.Choices[0].Site++
	var div *Divergence
	if err := c.Replay(base); !errors.As(err, &div) || div.Index != 0 {
		t.Fatalf("changed fault site: %v", err)
	}
}

func TestBuggifyCampaign(t *testing.T) {
	t.Setenv("PONT_POLICY", "auto")
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		lost := Buggify("lost reply")
		reversed := reordered()
		Always("at most once", !(lost && reversed))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var failure Result
	stats, err := c.campaign(42, 32, func(_ string, r Result) error {
		if r.Failed() {
			failure = r
		}
		return nil
	})
	if err != nil || stats.DistinctFailures != 1 || stats.BuggifyCalls != stats.Trials ||
		stats.BuggifyFires < 2 || stats.BuggifyTrials != stats.BuggifyFires || len(failure.Plan()) == 0 ||
		len(failure.Overrides) != 1 || failure.Overrides[0].Kind != Fault {
		t.Fatal(stats, failure, err)
	}
	if err := c.Replay(failure); err != nil {
		t.Fatal(err)
	}
}

func TestBuggifyFanout(t *testing.T) {
	r := Result{Choices: []Choice{
		{Kind: Select, Candidates: []uint64{1, 2, 0}},
		{Kind: Timer, Candidates: []uint64{1, 2}},
		{Kind: Fault, Site: 11, Candidates: []uint64{0, 1}},
		{Kind: Fault, Site: 22, Candidates: []uint64{0, 1}},
	}}
	for _, fanout := range []int{0, 1, 2, 4, 5} {
		for capacity := 1; capacity <= 6; capacity++ {
			queue := (campaignTrial{}).extend(nil, 0, r, capacity, fanout, 1)
			want := min(capacity, 5)
			if fanout > 0 {
				want = min(want, fanout)
			}
			if len(queue) != want || queue[0].faultSite != 11 {
				t.Fatalf("capacity %d, fanout %d: %+v", capacity, fanout, queue)
			}
			seen := map[Override]bool{}
			for _, child := range queue {
				o := child.overrides[0]
				if seen[o] || o.Pick < 1 || o.Pick >= len(r.Choices[o.Index].Candidates) {
					t.Fatal(queue)
				}
				seen[o] = true
			}
		}
	}
}

func readyPair() {
	a, b := make(chan bool, 1), make(chan bool, 1)
	a <- true
	var disabled chan bool
	select {
	case <-a:
		Cover("received")
	case b <- true:
		Cover("sent")
	case <-b:
		Always("empty", false)
	case <-disabled:
		Always("nil", false)
	}
}

func TestChoices(t *testing.T) {
	runtime.ResetDsimSeed(42)
	synctest.Test(t, func(t *testing.T) {
		c, err := Freeze(func() {
			readyPair()
			now := time.Now()
			done := make(chan string, 3)
			for _, name := range []string{"a", "b"} {
				time.AfterFunc(time.Second, func() { done <- name })
			}
			stopped := time.AfterFunc(time.Second, func() { done <- "stopped" })
			stopped.Stop()
			time.AfterFunc(2*time.Second, func() { done <- "last" })
			Cover(<-done)
			Cover(<-done)
			Always("time preserved", time.Since(now) == time.Second)
			Always("later deadline", <-done == "last" && time.Since(now) == 2*time.Second)
			readyPair()
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		rs, err := c.SearchChoices(nil, 10)
		if err != nil || len(rs) != 4 {
			t.Fatalf("variants=%d %v", len(rs), err)
		}
		base := rs[0]
		t.Logf("choices %+v events %v", base.Choices, base.Events)
		if len(base.Choices) != 3 || base.Choices[1].Kind != Timer {
			t.Fatal(base)
		}
		for i, r := range rs {
			if r.Failed() || len(r.Events) != 4 {
				t.Fatal(r)
			}
			if i > 0 && slices.Equal(base.Events, r.Events) {
				t.Fatal("override did not change outcome")
			}
			if i == 2 && (r.Events[1] != base.Events[2] || r.Events[2] != base.Events[1]) {
				t.Fatal("timer tie unchanged")
			}
			for range 25 {
				if err := c.Replay(r); err != nil {
					t.Fatal(err)
				}
			}
		}
		both, err := c.RunChoices(nil, []Override{{Index: 0, Kind: Select, Pick: 1}, {Index: 1, Kind: Timer, Pick: 1}})
		if err != nil || both.Events[0] == base.Events[0] || both.Events[1] == base.Events[1] || both.Events[3] != base.Events[3] {
			t.Fatalf("combined %+v %v", both, err)
		}
		for _, o := range []Override{{Kind: Timer, Pick: 1}, {Kind: Select, Pick: 2}, {Index: 3, Kind: Select}} {
			if _, err := c.RunChoices(nil, []Override{o}); err == nil {
				t.Fatal("accepted", o)
			}
		}
		base.Choices[0].Candidates[0]++
		if c.Replay(base) == nil {
			t.Fatal("ignored altered alternatives")
		}
	})
}

func TestChoicePrefix(t *testing.T) {
	runtime.ResetDsimSeed(17)
	c, err := Freeze(func() {
		readyPair()
		reordered()
		Boundary()
		readyPair()
		reordered()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.Run(Action{0, 1})
	if err != nil {
		t.Fatal(err)
	}
	if err := c.promote(r, 0); err != nil {
		t.Fatal(err)
	}
	got, err := c.RunPlan([]Action{{0, 1}, {decisions(r.Trace[:r.Boundaries[0]]), 1}})
	if err != nil || len(got.Choices) != 2 {
		t.Fatalf("%v %+v", err, got)
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(got); err != nil {
		t.Fatal(err)
	}
}
