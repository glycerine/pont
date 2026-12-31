// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"os"
	"runtime"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"
)

// Exactly one of n injectable sites opens each gate. The first
// injection ends the search within a gate, whether it wins or loses.
func gates(n int) {
	for j, name := range []string{"first", "second", "third"} {
		winner := []int{n - 2, n / 2, n - 1}[j]
		hit := false
		for i := range n {
			if !Buggify(name) {
				continue
			}
			if i != winner {
				return
			}
			hit = true
			Sometimes(name, true)
			if j == 2 {
				Always("three gates", false)
				return
			}
			Boundary()
			break
		}
		if !hit {
			return
		}
	}
}

func TestCooperativeStages(t *testing.T) {
	n := 24
	if os.Getenv("PONT_THOUSAND_GATES") == "1" {
		n = 1000
	}
	cooperative(t, 4)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	t.Setenv("PONT_POLICY", "auto")
	c, err := Freeze(func() { gates(n) })
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var found []Result
	s, err := c.campaign(42, 3*n+1, func(_ string, r Result) error { found = append(found, r); return nil })
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("sites=%d trials=%d first=%d promotions=%d resumes=%d", n, s.Trials, s.FirstFailureTrial, s.Promotions, s.Resumes)
	if len(found) != 1 || len(found[0].Overrides) != 3 || s.CheckpointAdvances != 1 || s.GuidedPromotions != 2 || s.MaxPromotedBoundary != 2 || s.Resumes < 2 || s.PeakInFlight != 4 {
		t.Fatalf("findings=%d %+v", len(found), s)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PONT_WORKERS", "1")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	runtime.ResetDsimSeed(42)
	replay, err := Freeze(func() { gates(n) })
	if err != nil {
		t.Fatal(err)
	}
	defer replay.Close()
	if err = replay.Replay(found[0]); err != nil {
		t.Fatal(err)
	}
}

// The fault unlocks a scheduling decision absent from the baseline.
// Squeezing it then exposes a second fault. Each successful prefix must
// survive a collection and a partly consumed compiler poll budget.
func TestCooperativeMilestoneSqueeze(t *testing.T) {
	cooperative(t, 3)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	t.Setenv("PONT_POLICY", "hints")
	work := func() {
		if !Buggify("unlock") {
			return
		}
		runtime.GC()
		var polls uint32
		for range 1500 {
			atomic.AddUint32(&polls, 1)
		}
		Maximize("stage", 1)
		Boundary()
		if !reordered() {
			return
		}
		Maximize("stage", 2)
		Boundary()
		for range 2000 {
			atomic.AddUint32(&polls, 1)
		}
		Always("last gate", !Buggify("final"))
	}
	c, err := FreezeWith(Limits{Quantum: 1024}, work)
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var found []Result
	stats, err := c.campaign(42, 24, func(_ string, r Result) error { found = append(found, r); return nil })
	if err != nil || len(found) == 0 || stats.GuidedPromotions != 2 || stats.CheckpointAdvances != 1 || stats.Resumes < 2 {
		t.Fatalf("findings=%d stats=%+v err=%v", len(found), stats, err)
	}
	for _, r := range found {
		if len(r.Plan()) == 0 || len(r.Overrides) != 2 || r.ComputeYields == 0 || r.Status != 0 {
			t.Fatal(r)
		}
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCooperativeLatestMilestone(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	t.Setenv("PONT_QUANTA", "65536,16384")
	t.Setenv("PONT_ROTATION", "short")
	c, err := Freeze(func() {
		Sometimes("first", true)
		Boundary()
		Buggify("earlier")
		Sometimes("second", true)
		Boundary()
		Always("last gate", !Buggify("final"))
		Sometimes("too late", true)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var found []Result
	stats, err := c.campaign(42, 16, func(_ string, r Result) error { found = append(found, r); return nil })
	if err != nil || stats.BaselineTrials != 2 || stats.Trials != 8 || len(found) != 4 ||
		stats.MaxPromotedBoundary != 2 || stats.Resumes != 1 || stats.GuidedPromotions != 1 {
		t.Fatalf("findings=%d stats=%+v err=%v", len(found), stats, err)
	}
	for _, r := range found {
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCooperativeRetainedPool(t *testing.T) {
	cooperative(t, 3)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		reordered()
		Buggify("first")
		Boundary()
		if worker.box.server != 0 && syscall.Getppid() != worker.box.server {
			syscall.Exit(19)
		}
		checkWorkerSlot()
		Buggify("second")
		reordered()
		Boundary()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	q := campaignTrial{plan: []Action{{0, 1}}, overrides: []Override{{Index: 0, Kind: Fault, Pick: 1}}}
	base, err := c.RunChoices(q.plan, q.overrides)
	if err != nil {
		t.Fatal(err)
	}
	s := &quantumSearch{stats: quantumStats{Quantum: c.quantum}}
	p := newStage(s, q, base, c.box, prices(base, c.box)[0], true, 0)
	st := costStats{}
	g := stages{budgetKiB: 65536, stats: &st}
	if err = g.admit(c, p); err != nil {
		t.Fatal(err)
	}
	if g.live[0] == nil {
		t.Fatal(st)
	}
	defer g.release(c)
	var items []reservation
	for i := range 6 {
		v := q
		if i%2 == 0 {
			v.overrides = []Override{{Index: 0, Kind: Fault, Pick: 1}, {Index: 1, Kind: Fault, Pick: 1}}
		}
		if i == 1 {
			v.overrides = nil
		}
		items = append(items, reservation{search: s, trial: v})
	}
	for j := range 3 {
		if j == 2 {
			if err := syscall.Kill(p.pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
			time.Sleep(time.Millisecond)
		}
		if err = g.dispatchRound(c, items); err != nil {
			t.Fatal(err)
		}
		var replies []Result
		for _, item := range items {
			q := item.trial
			r, err := c.slot(item.slot).result(q.plan, q.overrides, 0)
			if err != nil || r.Failed() {
				t.Fatal(err, r)
			}
			replies = append(replies, r)
		}
		for _, r := range replies {
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if st.LostPromotions != 1 || st.Resumes != 10 || st.PeakInFlight != 3 {
		t.Fatal(st)
	}
}

func admitForTest(t *testing.T, c *Checkpoint) (*stages, *quantumSearch) {
	t.Helper()
	r, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &quantumSearch{stats: quantumStats{Quantum: c.quantum}}
	g := &stages{budgetKiB: 65536, stats: &costStats{}}
	p := newStage(s, campaignTrial{}, r, c.box, prices(r, c.box)[0], true, 0)
	if err := g.admit(c, p); err != nil || g.live[0] == nil {
		t.Fatal(err, g.stats)
	}
	return g, s
}

func TestCooperativeLossInFlight(t *testing.T) {
	cooperative(t, 4)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		Boundary()
		if worker.box.server != 0 {
			killWorkerSupervisor()
		}
		Cover("finished")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	g, s := admitForTest(t, c)
	round := make([]reservation, 8)
	for i := range round {
		round[i].search = s
	}
	if err := g.dispatchRound(c, round); err != nil {
		t.Fatal(err)
	}
	if g.stats.LostPromotions != 1 || g.stats.Resumes != 0 || g.live[0] != nil {
		t.Fatal(g.stats)
	}
	for _, v := range round {
		r, err := c.slot(v.slot).result(nil, nil, 0)
		if err != nil || r.Failed() || len(r.Events) != 1 || r.Events[0].Name != "finished" {
			t.Fatal(r, err)
		}
	}
}

// Loss after planning an advance must fall back to a full admission,
// even though the advance had prepared only the tail of the plan.
func TestCooperativeLostAdvance(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		if !Buggify("first") {
			return
		}
		Boundary()
		if !Buggify("second") {
			return
		}
		Boundary()
		Cover("complete")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := &quantumSearch{stats: quantumStats{Quantum: c.quantum}}
	g := stages{budgetKiB: 65536, stats: &costStats{}}
	defer g.release(c)
	var q campaignTrial
	for i := range 2 {
		q.overrides = append(q.overrides, Override{Index: i, Kind: Fault, Pick: 1})
		r, err := c.RunChoices(nil, q.overrides)
		if err != nil {
			t.Fatal(err)
		}
		p := newStage(s, q, r, c.box, prices(r, c.box)[i], true, 0)
		if i == 1 {
			if err := syscall.Kill(g.live[0].pid, syscall.SIGKILL); err != nil {
				t.Fatal(err)
			}
		}
		if err := g.admit(c, p); err != nil || g.live[0] == nil {
			t.Fatal(err, g.stats)
		}
	}
	if g.stats.LostPromotions != 1 || g.stats.CheckpointAdvances != 0 || g.stats.Promotions != 2 {
		t.Fatal(g.stats)
	}
	if err := g.dispatchRound(c, []reservation{{search: s, trial: q}}); err != nil {
		t.Fatal(err)
	}
	r, err := c.box.result(nil, q.overrides, 0)
	if err != nil || r.Failed() || len(r.Boundaries) != 2 || len(r.Events) != 3 || r.Events[2].Name != "complete" {
		t.Fatal(r, err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
}

func TestCooperativeSuffixTimeout(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := FreezeWith(Limits{Timeout: 100 * time.Millisecond}, func() {
		Boundary()
		if Buggify("stall") {
			for {
			}
		}
		Cover("completed")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	g, s := admitForTest(t, c)
	defer g.release(c)
	round := make([]reservation, 4)
	for i := range round {
		round[i].search = s
	}
	round[0].trial.overrides = []Override{{Index: 0, Kind: Fault, Pick: 1}}
	if err := g.dispatchRound(c, round); err != nil {
		t.Fatal(err)
	}
	for i, item := range round {
		r, err := c.slot(item.slot).result(nil, item.trial.overrides, 0)
		if err != nil || r.TimedOut != (i == 0) || i == 0 && r.Status.Signal() != syscall.SIGKILL || i > 0 && (r.Failed() || len(r.Events) != 1) {
			t.Fatal(i, r, err)
		}
	}
	if err := g.dispatchRound(c, round[1:]); err != nil || g.stats.LostPromotions != 0 || g.stats.Resumes != 7 {
		t.Fatal(g.stats, err)
	}
}

func TestCooperativeDivergence(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		if worker.pool == nil {
			Cover("before")
		} else {
			Cover("changed")
		}
		Boundary()
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	s := &quantumSearch{stats: quantumStats{Quantum: c.quantum}}
	g := &stages{budgetKiB: 65536, stats: &costStats{}}
	defer g.release(c)
	p := newStage(s, campaignTrial{}, r, c.box, prices(r, c.box)[0], true, 0)
	if err := g.admit(c, p); err == nil || !strings.Contains(err.Error(), "diverged") {
		t.Fatal(err)
	}
}

func TestCooperativeCostAdmission(t *testing.T) {
	cooperative(t, 3)
	t.Setenv("PONT_POLICY", "fifo")
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	for _, processes := range []int{4, 5} {
		c, err := FreezeWith(Limits{Processes: processes}, func() {
			ts := syscall.NsecToTimespec(int64(15 * time.Millisecond))
			syscall.Nanosleep(&ts, nil)
			Boundary()
			for range 8 {
				Buggify("after")
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		s, err := c.campaign(42, 9, nil)
		if err != nil || s.Trials != 9 || s.GuidedPromotions != 0 || processes == 4 && (s.Promotions != 0 || s.Resumes != 0) || processes == 5 && (s.Promotions != 1 || s.Resumes != 8) {
			t.Fatal(s, err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}
