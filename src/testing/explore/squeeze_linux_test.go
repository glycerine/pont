// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"runtime"
	"slices"
	"testing"
)

func TestSqueezeExtension(t *testing.T) {
	// First A yields to B. Only extend the same squeeze if A still
	// leads the second contest. Never mutate the parent or a sibling.
	q := campaignTrial{plan: []Action{{0, 1}}}
	for _, tc := range []struct {
		head  uint64
		limit int
		want  []Action
	}{
		{1, 1, []Action{{0, 1}, {1, 1}}},
		{1, 2, []Action{{0, 2}}},
		{3, 2, []Action{{0, 1}, {1, 1}}},
	} {
		r := Result{Trace: []uint64{3, 2, 1, 2, 3, 2, tc.head, tc.head, 4}}
		children := q.extend(nil, 1, r, 8, 0, tc.limit)
		if len(children) != 1 || !slices.Equal(children[0].plan, tc.want) || q.plan[0].Duration != 1 {
			t.Fatalf("head=%d limit=%d children=%v", tc.head, tc.limit, children)
		}
	}
	// At the plan limit only an extension can fit.
	var r Result
	q.plan = nil
	for i := range 33 {
		r.Trace = append(r.Trace, 2, 2, 1, 2)
		if i < 32 {
			q.plan = append(q.plan, Action{i, 1})
		}
	}
	children := q.extend(nil, 32, r, 8, 0, 2)
	if len(children) != 1 || len(children[0].plan) != 32 || children[0].plan[31].Duration != 2 {
		t.Fatal(children)
	}
	if len(q.extend(nil, 32, r, 8, 0, 1)) != 0 {
		t.Fatal("exceeded plan limit")
	}
	s := costStats{}
	var qs quantumStats
	s.recordSqueezes(q.plan, nil, &qs)
	if qs.SchedulerSwaps != 0 || s.SqueezedTrials != 0 {
		t.Fatal(s)
	}
}

func TestCampaignSwaps(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {
		Boundary()
		ch := make(chan int, 3)
		for i := range 3 {
			go func() { ch <- i }()
		}
		a, b := <-ch, <-ch
		<-ch
		Always("delayed twice", a != 1 || b != 2)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	t.Setenv("PONT_POLICY", "fifo")
	t.Setenv("PONT_QUANTA", "65536,16384")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	t.Setenv("PONT_CAMPAIGN_WALL", "")
	t.Setenv("PONT_FANOUT", "0")
	for _, limit := range []string{"1", "2", "32"} {
		t.Setenv("PONT_MAX_SQUEEZE", limit)
		var failures []Result
		s, err := c.campaign(42, 16, func(_ string, r Result) error {
			failures = append(failures, r)
			return nil
		})
		if err != nil || s.SchedulerSwaps == 0 || s.SqueezedTrials == 0 || s.MaxSwaps < 2 || len(failures) == 0 {
			t.Fatal(s, err)
		}
		if s.MaxSqueezeDuration > s.MaxSqueeze || s.MaxSqueezeDuration < 2 && limit != "1" {
			t.Fatal(s)
		}
		var swaps, trials int
		for _, q := range s.Quanta {
			swaps += q.SchedulerSwaps
			trials += q.SqueezedTrials
		}
		if swaps != s.SchedulerSwaps || trials != s.SqueezedTrials || trials != s.Trials-s.BaselineTrials {
			t.Fatal(s)
		}
		for _, failure := range failures {
			small, err := c.Minimize(failure, 12)
			if err != nil || small.Signature() != failure.Signature() {
				t.Fatal(failure, err)
			}
			if limit != "1" && !slices.Equal(small.Plan(), []Action{{0, 2}}) {
				t.Fatal(small.Plan())
			}
		}
	}
	for _, limit := range []string{"-1", "0", "33", "bad"} {
		t.Setenv("PONT_MAX_SQUEEZE", limit)
		if _, err := c.campaign(42, 8, nil); err == nil {
			t.Fatal(limit)
		}
	}
}

func TestRotation(t *testing.T) {
	for _, tc := range []struct {
		mode, rotation string
		roots, want    int
	}{
		{"auto", "", 4, 7}, {"auto", "full", 4, 7}, {"auto", "short", 4, 3},
		{"auto", "bad", 2, 0}, {"auto", "short", 1, 0}, {"fifo", "short", 3, 0},
	} {
		a, err := newAllocator(tc.mode, 42)
		if err != nil {
			t.Fatal(err)
		}
		err = a.configureRotation(tc.rotation, tc.roots)
		if (err == nil) != (tc.want > 0) || err == nil && len(a.policies) != tc.want {
			t.Fatal(tc, err)
		}
	}
}

func TestShortRotationQueue(t *testing.T) {
	// Random picks must neither drop descendants nor contaminate the
	// prefix of untried baseline children used on breadth-first selections.
	for seed := range uint64(20) {
		a, _ := newAllocator("uniform", seed)
		s := quantumSearch{initial: 12}
		for i := range 36 {
			s.queue = append(s.queue, campaignTrial{parent: i / 12, width: i})
		}
		var seen [36]bool
		for len(s.queue) > 0 {
			s.stats.Trials++
			restricted := s.stats.Trials%3 != 0 && s.initial > 0
			s.selectTrial(a, s.stats.Trials)
			q := s.queue[0]
			s.queue = s.queue[1:]
			if seen[q.width] || restricted && q.parent != 0 {
				t.Fatal(seed, q)
			}
			seen[q.width] = true
			for i, other := range s.queue {
				if (i < s.initial) != (other.parent == 0) {
					t.Fatal(seed, s.initial, i, other)
				}
			}
		}
	}
}
