// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"encoding/json"
	"runtime"
	"slices"
	"syscall"
	"testing"
)

func reordered() bool {
	ch := make(chan int, 2)
	go func() { ch <- 1 }()
	go func() { ch <- 2 }()
	first := <-ch
	<-ch
	return first == 2
}

func TestTree(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		a := reordered()
		Sometimes("first reordering", a)
		Boundary()
		reordered()
		Boundary()
		b := reordered()
		Always("both reordered", !a || !b)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	single, err := c.Search(20)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range single {
		if r.Failed() {
			t.Fatalf("unexpected single failure %+v", r)
		}
	}
	campaign, err := c.SearchTree(20, 2)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("single=%d tree=%d promotions=%d resumed=%d", len(single), len(campaign.Trials), campaign.Promotions, campaign.Resumes)
	if campaign.Promotions == 0 || campaign.Resumes < 2 {
		t.Fatal("missing promotion or reuse")
	}
	last := decisions(single[0].Trace[:single[0].Boundaries[1]])
	want := []Action{{0, 1}, {last, 1}}
	found := false
	for i, r := range campaign.Trials {
		if err := c.Replay(r); err != nil {
			t.Fatalf("root replay %d %+v: %v", i, r, err)
		}
		if i > 0 && !slices.Equal(campaign.Trials[campaign.Parent[i]].Plan(), r.Plan()[:len(r.Plan())-1]) {
			t.Fatal("lost ancestry")
		}
		if r.Failed() {
			t.Logf("failure at trial %d: %+v", i+1, r.Plan())
			if len(r.Plan()) != 2 || r.Status != 0 {
				t.Fatal(r)
			}
			found = true
		}
	}
	if !found {
		t.Fatal("no two-squeeze failure")
	}
	noisy, err := c.RunPlan([]Action{{0, 1}, {1, 1}, {last, 6}})
	if err != nil {
		t.Fatal(err)
	}
	reduced, err := c.Minimize(noisy, 20)
	if err != nil || !slices.Equal(reduced.Plan(), want) {
		t.Fatalf("reduce %+v: %v", reduced, err)
	}
	data, err := json.Marshal(reduced)
	if err != nil {
		t.Fatal(err)
	}
	var saved Result
	if err = json.Unmarshal(data, &saved); err != nil {
		t.Fatal(err)
	}
	for range 100 {
		if err := c.Replay(saved); err != nil {
			t.Fatal(err)
		}
	}
}

func TestPlanValidation(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() { reordered() })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	for _, bad := range [][]Action{{{-1, 1}}, {{1, 0}}, {{0, 2}, {1, 1}}, {{2, 1}, {1, 1}}, {{1, int(^uint(0) >> 1)}}, make([]Action, 33)} {
		if _, err := c.RunPlan(bad); err == nil {
			t.Fatalf("accepted %v", bad)
		}
	}
	if _, err := c.RunPlan(nil); err != nil {
		t.Fatal(err)
	}
}

func TestPromotedWorkerExit(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		reordered()
		Boundary()
		if reordered() {
			syscall.Exit(9)
		}
		Cover("returned")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.Run(Action{0, 1})
	if err != nil || r.Failed() {
		t.Fatalf("base %+v %v", r, err)
	}
	if err := c.promote(r, 0); err != nil {
		t.Fatal(err)
	}
	crash, err := c.RunPlan([]Action{{0, 1}, {decisions(r.Trace[:r.Boundaries[0]]), 1}})
	if err != nil || crash.Status.ExitStatus() != 9 {
		t.Fatalf("worker %+v %v", crash, err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(crash); err != nil {
		t.Fatal(err)
	}
}

// Isolate the steady-state cost of replaying a deterministic CPU prefix
// from the cost of forking and running the same suffix.
func BenchmarkPromotion(b *testing.B) {
	for _, name := range []string{"root", "promoted"} {
		b.Run(name, func(b *testing.B) {
			runtime.ResetDsimSeed(42)
			c, err := Freeze(func() {
				first := reordered()
				x := uint64(1)
				for range 4000000 {
					x = x*17 + 11
				}
				Always("prefix", first && x != 0)
				Boundary()
				Always("suffix", reordered())
			})
			if err != nil {
				b.Fatal(err)
			}
			defer c.Close()
			r, err := c.Run(Action{0, 1})
			if err != nil {
				b.Fatal(err)
			}
			plan := []Action{{0, 1}, {decisions(r.Trace[:r.Boundaries[0]]), 1}}
			want, err := c.RunPlan(plan)
			if err != nil || want.Failed() {
				b.Fatalf("%+v %v", want, err)
			}
			if name == "promoted" {
				if err := c.promote(r, 0); err != nil {
					b.Fatal(err)
				}
				defer c.release()
			}
			for b.Loop() {
				if err := c.Replay(want); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
