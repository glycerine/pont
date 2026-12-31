// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"runtime"
	"slices"
	"testing"
	"testing/synctest"
	"time"
)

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
