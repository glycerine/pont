// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"runtime"
	"slices"
	"sync/atomic"
	"testing"
)

func TestParseQuanta(t *testing.T) {
	for _, spec := range []string{"1", "2,0", "-1,4", "1,4294967296", "auto,1", "1,,2", "1,01", "1,2,3,4,5,6,7,8,9,10,11,12,13,14,15,16,17"} {
		if _, err := ParseQuanta(spec); err == nil {
			t.Errorf("accepted %q", spec)
		}
	}
	got, err := ParseQuanta("4294967295,1,1024")
	if err != nil || !slices.Equal(got, []uint32{4294967295, 1, 1024}) {
		t.Fatal(got, err)
	}
}

// Keep both queues busy. Reversing the hint without changing the seed or
// candidate order should reverse the preferred quantum. A sweep or a
// hard-coded preference for short slices would fail this test.
func TestQuantumLearning(t *testing.T) {
	t.Setenv("PONT_QUANTA", "65536,1024")
	t.Setenv("PONT_FANOUT", "6")
	t.Setenv("PONT_CAMPAIGN_WALL", "")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	for _, early := range []bool{false, true} {
		runtime.ResetDsimSeed(42)
		c, err := FreezeWith(Limits{Quantum: 777}, func() {
			var progress uint32
			ch := make(chan uint32, 1)
			go func() { ch <- atomic.LoadUint32(&progress) }()
			const size = 20000
			for range size {
				atomic.AddUint32(&progress, 1)
			}
			Sometimes("preferred snapshot", (<-ch < size) == early)
			for range 12 {
				reordered()
			}
		})
		if err != nil {
			t.Fatal(err)
		}
		for _, mode := range []string{"fifo", "hints", "ucb", "mixed", "linucb", "auto"} {
			t.Setenv("PONT_POLICY", mode)
			stats, err := c.campaign(42, 32, func(string, Result) error {
				return errors.New("unexpected failure")
			})
			if err != nil || stats.Trials != 32 || len(stats.Quanta) != 2 || stats.Quantum != 0 || stats.Unreachable != 0 || c.quantum != 777 {
				t.Fatal(stats, err, c.quantum)
			}
			a, b := stats.Quanta[0], stats.Quanta[1]
			t.Logf("early=%v policy=%s trials=%d/%d reward=%g/%g", early, mode, a.Trials, b.Trials, a.Reward, b.Reward)
			if a.Trials+b.Trials != 32 || a.ComputeYields != 0 || b.ComputeYields != stats.ComputeYields || b.ComputeYields == 0 {
				t.Fatal(stats)
			}
			if early {
				a, b = b, a
			}
			if mode == "fifo" && a.Trials != b.Trials || mode != "fifo" && a.Trials <= b.Trials {
				t.Fatalf("early=%v: %+v", early, stats)
			}
		}
		if err := c.Close(); err != nil {
			t.Fatal(err)
		}
	}
}

func TestQuantumLimits(t *testing.T) {
	t.Setenv("PONT_QUANTA", "256,1024")
	t.Setenv("PONT_POLICY", "mixed")
	t.Setenv("PONT_FANOUT", "0")
	t.Setenv("PONT_CHECKPOINT_KIB", "0")
	t.Setenv("PONT_CAMPAIGN_WALL", "1ns")
	runtime.ResetDsimSeed(42)
	c, err := FreezeWith(Limits{Quantum: 777}, func() {
		Always("capture", false)
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	var recorded []uint32
	write := func(_ string, r Result) error {
		recorded = append(recorded, r.Quantum)
		return nil
	}
	if _, err := c.campaign(42, 1, write); err == nil || len(recorded) != 0 {
		t.Fatal("accepted insufficient trial budget", recorded, err)
	}
	stats, err := c.campaign(42, 8, write)
	if err != nil || !stats.WallLimitReached || stats.Trials != 1 || len(stats.Quanta) != 2 || stats.Quanta[1].Trials != 0 || !slices.Equal(recorded, []uint32{256}) {
		t.Fatal(stats, recorded, err)
	}
	t.Setenv("PONT_CAMPAIGN_WALL", "")
	stop := errors.New("archive write failed")
	_, err = c.campaign(42, 8, func(_ string, r Result) error {
		if r.Quantum == 1024 {
			return stop
		}
		return nil
	})
	if !errors.Is(err, stop) {
		t.Fatal(err)
	}
	if r, err := c.RunPlan(nil); err != nil || r.Quantum != 777 {
		t.Fatal("campaign leaked quantum", r, err)
	}
}
