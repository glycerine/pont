// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"runtime"
	"slices"
	"syscall"
	"testing"
	"time"
)

// Six independent interventions all report new coverage in one round.
// No Boundary call. Late probes must never enqueue completed siblings.
func TestAutomaticSiblingDiscoveries(t *testing.T) {
	var expected [][2]int
	for _, tc := range []struct {
		budget    string
		processes int
	}{
		{"65536", 0}, {"1", 0}, {"65536", 6},
	} {
		cooperative(t, 4)
		t.Setenv("PONT_POLICY", "coverage")
		t.Setenv("PONT_CHECKPOINT_KIB", tc.budget)
		c, err := FreezeWith(Limits{Processes: tc.processes}, func() {
			for _, name := range [...]string{"a", "b", "c", "d", "e", "f"} {
				if !Buggify(name) {
					continue
				}
				Cover(name)
				for range 3 {
					if Buggify("tail") {
						Always(name, false)
						return
					}
				}
				return
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		var found []Result
		stats, err := c.campaign(42, 48, func(_ string, r Result) error {
			found = append(found, r)
			return nil
		})
		if err != nil || stats.CheckpointProbes != 6 || stats.PeakBacklog != 6 || stats.DiscoveriesDeferred == 0 || stats.Trials != 25 || len(found) != 18 || stats.PeakRetainedKiB > stats.CheckpointBudgetKiB {
			t.Fatalf("stats=%+v findings=%d err=%v", stats, len(found), err)
		}
		t.Logf("budget=%s processes=%d peak=%d deferred=%d shared rounds=%d resumes=%d", tc.budget, tc.processes, stats.PeakRetained, stats.DiscoveriesDeferred, stats.MultiCheckpointRounds, stats.Resumes)
		switch {
		case tc.budget == "1":
			if stats.Resumes != 0 || stats.BudgetEvictions != 6 || stats.PeakRetained != 0 {
				t.Fatal(stats)
			}
		case tc.processes == 6:
			if stats.PeakRetained != 1 || stats.ProcessEvictions == 0 || stats.MultiCheckpointRounds != 0 {
				t.Fatal(stats)
			}
		default:
			if stats.PeakRetained != 6 || stats.MultiCheckpointRounds == 0 || stats.Resumes != 18 || stats.AutomaticPromotions != 6 {
				t.Fatal(stats)
			}
		}
		var order [][2]int
		for _, r := range found {
			if len(r.Overrides) != 2 || len(r.Boundaries) != 0 {
				t.Fatal(r)
			}
			key := [2]int{r.Overrides[0].Index, r.Overrides[1].Index}
			if slices.Contains(order, key) {
				t.Fatal("duplicate", key)
			}
			order = append(order, key)
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
		if expected == nil {
			expected = order
		} else if !slices.Equal(expected, order) {
			t.Fatal("retention changed plan selection", expected, order)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// The first suffix blocks until the second suffix starts. Both must be
// supervised simultaneously, even when a root trial shares their wave.
// A killed supervisor must leave no writer alive when retrying the round.
func TestCooperativeMixedSupervisors(t *testing.T) {
	cooperative(t, 3)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	var pipe [2]int
	if err := syscall.Pipe(pipe[:]); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	c, err := FreezeWith(Limits{Timeout: 2 * time.Second}, func() {
		first := Buggify("a")
		second := Buggify("b")
		Boundary()
		if worker.box.server != 0 {
			checkWorkerSlot()
			if syscall.Getppid() != worker.box.server {
				syscall.Exit(81)
			}
			var data [1]byte
			if first {
				if _, err := syscall.Read(pipe[0], data[:]); err != nil {
					syscall.Exit(82)
				}
			}
			if second {
				if _, err := syscall.Write(pipe[1], data[:]); err != nil {
					syscall.Exit(83)
				}
			}
		}
		if Buggify("kill") && first && worker.box.server != 0 {
			killWorkerSupervisor()
		}
		Cover("done")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	s := &quantumSearch{stats: quantumStats{Quantum: c.quantum}}
	g := stages{budgetKiB: 65536, stats: &costStats{}}
	defer g.release(c)
	var pair [2]campaignTrial
	for i := range pair {
		q := campaignTrial{overrides: []Override{{Index: i, Kind: Fault, Pick: 1}}}
		pair[i] = q
		r, err := c.RunChoices(nil, q.overrides)
		if err != nil {
			t.Fatal(err)
		}
		if err = g.admit(c, newStage(s, q, r, c.box, prices(r, c.box)[0], true, 0)); err != nil {
			t.Fatal(err)
		}
	}
	if g.count() != 2 {
		t.Fatal(g.stats)
	}
	pids := [2]int{g.live[0].pid, g.live[1].pid}
	for run := range 2 {
		q := pair[0]
		if run == 1 {
			q.overrides = append(slices.Clone(q.overrides), Override{Index: 2, Kind: Fault, Pick: 1})
		}
		round := []reservation{{search: s, trial: pair[1]}, {search: s}, {search: s, trial: q}}
		if err := g.dispatchRound(c, round); err != nil {
			t.Fatal(err)
		}
		var results []Result
		for _, item := range round {
			r, err := c.slot(item.slot).result(nil, item.trial.overrides, 0)
			if err != nil || r.Failed() {
				t.Fatal(err, r)
			}
			results = append(results, r)
		}
		// Replay reuses slot zero. Consume the entire batch first.
		for _, r := range results {
			if err := c.Replay(r); err != nil {
				t.Fatal(err)
			}
		}
	}
	if g.count() != 0 || g.stats.LostPromotions != 2 || g.stats.Resumes != 2 || g.stats.MultiCheckpointRounds != 1 {
		t.Fatal(g.stats)
	}
	for _, pid := range pids {
		if err := syscall.Kill(pid, 0); err != syscall.ESRCH {
			t.Fatalf("supervisor %d remains: %v", pid, err)
		}
	}
}

func TestCooperativeAggregateBudget(t *testing.T) {
	cooperative(t, 2)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	c, err := Freeze(func() {
		Buggify("a")
		Buggify("b")
		mem := make([]byte, 4<<20)
		for i := 0; i < len(mem); i += 4096 {
			mem[i] = 1
		}
		Boundary()
		runtime.KeepAlive(mem)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	g := stages{budgetKiB: 7 << 10, stats: &costStats{}}
	defer g.release(c)
	s := &quantumSearch{stats: quantumStats{Quantum: c.quantum}}
	for i := range 2 {
		q := campaignTrial{overrides: []Override{{Index: i, Kind: Fault, Pick: 1}}}
		r, err := c.RunChoices(nil, q.overrides)
		if err != nil {
			t.Fatal(err)
		}
		g.stats.Trials++
		if err = g.admit(c, newStage(s, q, r, c.box, prices(r, c.box)[0], true, 0)); err != nil {
			t.Fatal(err)
		}
		if g.count() != 1 || g.best(s, q) == nil || g.used() > g.budgetKiB || g.used() < 4<<10 {
			t.Fatal(i, g.used(), g.stats)
		}
	}
	if g.stats.BudgetEvictions != 1 || g.stats.PeakRetained != 1 || g.stats.Promotions != 2 {
		t.Fatal(g.stats)
	}
}

// Keeping a busy ancestor allows a sibling and a deeper branch to
// resume in the same batch. With a single spare process the identical
// logical advance must run in place.
func TestCooperativeBusyAncestor(t *testing.T) {
	for _, processes := range []int{4, 5} {
		cooperative(t, 2)
		t.Setenv("PONT_CHECKPOINT_KIB", "65536")
		c, err := FreezeWith(Limits{Processes: processes}, func() {
			Boundary()
			if Buggify("deeper") {
				Boundary()
				Buggify("last")
				return
			}
			Buggify("a")
			Buggify("b")
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		g, s := admitForTest(t, c)
		parent := g.live[0]
		override := func(i int) Override { return Override{Index: i, Kind: Fault, Pick: 1} }
		q := campaignTrial{overrides: []Override{override(0)}}
		r, err := c.RunChoices(nil, q.overrides)
		if err != nil {
			t.Fatal(err)
		}
		g.offer(newStage(s, q, r, c.box, prices(r, c.box)[1], true, 0), 0)
		s.queue = []campaignTrial{{overrides: []Override{override(2)}}}
		round := []reservation{
			{search: s, trial: campaignTrial{overrides: []Override{override(1)}}},
			{search: s, trial: campaignTrial{overrides: []Override{override(0), override(1)}}},
		}
		if err := g.dispatchRound(c, round); err != nil {
			t.Fatal(err)
		}
		if g.stats.CheckpointAdvances != 1 || g.stats.Resumes != processes-3 || g.stats.ParentsPreserved != processes-4 ||
			g.stats.MultiCheckpointRounds != processes-4 || g.count() != processes-3 {
			t.Fatal(g.stats)
		}
		for i, item := range round {
			b := c.slot(item.slot)
			if processes == 5 && (i == 0) != (b.server == parent.pid) || processes == 4 && i == 1 && b.server != parent.pid {
				t.Fatal(i, b.server, parent.pid)
			}
			r, err := b.result(nil, item.trial.overrides, 0)
			if err != nil || r.Failed() || len(r.Boundaries) != i+1 {
				t.Fatal(r, err)
			}
		}
		if err := g.release(c); err != nil {
			t.Fatal(err)
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

// Force more same-round discoveries than can wait for a probe. Each
// overflow child still runs once and every queued report is processed.
func TestAutomaticBacklogOverflow(t *testing.T) {
	cooperative(t, 20)
	t.Setenv("PONT_POLICY", "coverage")
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	const n = 40
	var names [n]string
	for i := range names {
		names[i] = string(rune('A' + i))
	}
	c, err := Freeze(func() {
		for _, name := range names {
			if Buggify(name) {
				Cover(name)
				Always(name, !Buggify("final"))
				return
			}
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	seen := map[int]bool{}
	stats, err := c.campaign(42, 180, func(_ string, r Result) error {
		if len(r.Overrides) != 2 || seen[r.Overrides[0].Index] {
			t.Fatal(r)
		}
		seen[r.Overrides[0].Index] = true
		return nil
	})
	if err != nil || len(seen) != n || stats.Trials != 2*n+1 || stats.PeakBacklog != discoveryLimit ||
		stats.CheckpointProbes != discoveryLimit || stats.DiscoveryFallbacks != n-discoveryLimit ||
		stats.PeakRetained != maxRetained || stats.ProcessEvictions == 0 {
		t.Fatal(stats, len(seen), err)
	}
}

// Even identical fault indices in different quanta belong to different
// prefixes. Check both replay and the allocator's provisional visits.
func TestCooperativeSeparateQuanta(t *testing.T) {
	cooperative(t, 4)
	t.Setenv("PONT_CHECKPOINT_KIB", "65536")
	t.Setenv("PONT_QUANTA", "65536,16384")
	t.Setenv("PONT_POLICY", "auto")
	c, err := Freeze(func() {
		if !Buggify("enter") {
			return
		}
		if worker.box.choices.Quantum == 65536 {
			Sometimes("long", true)
		} else {
			Sometimes("short", true)
		}
		Boundary()
		Always("bad", !Buggify("fail"))
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var found []Result
	stats, err := c.campaign(42, 24, func(_ string, r Result) error {
		found = append(found, r)
		return nil
	})
	if err != nil || len(found) != 2 || found[0].Quantum == found[1].Quantum || stats.MultiCheckpointRounds != 1 ||
		stats.PeakRetained != 2 || stats.Resumes != 2 || stats.Trials != 6 || len(stats.Quanta) != 2 {
		t.Fatal(stats, err)
	}
	for _, q := range stats.Quanta {
		if q.Trials != 3 || q.Failures != 1 {
			t.Fatal(q)
		}
	}
	for _, r := range found {
		if err := c.Replay(r); err != nil {
			t.Fatal(err)
		}
	}
}

func TestCooperativeRetentionPriority(t *testing.T) {
	a, err := newAllocator("coverage", 42)
	if err != nil {
		t.Fatal(err)
	}
	a.arms = []arm{
		{visits: 1, rewards: rewards{coverage: 0.5}},
		{visits: 4, rewards: rewards{coverage: 1}},
	}
	old := &stage{search: &quantumSearch{}, source: 0, lastUsed: 2}
	recent := &stage{search: &quantumSearch{}, source: 1, lastUsed: 3}
	g := stages{policy: a, live: [maxRetained]*stage{old, recent}}
	if g.leastUseful() != recent {
		t.Fatal("ignored mean coverage reward")
	}
	g.round = []reservation{{search: recent.search}}
	if g.leastUseful() != old {
		t.Fatal("ignored reserved work")
	}
	g.round = nil
	a.arms[1].coverage = 2
	if g.leastUseful() != old {
		t.Fatal("ignored recency tie break")
	}
}
