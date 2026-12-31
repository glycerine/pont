// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package demo

import (
	"os"
	"runtime"
	"strconv"
	"sync/atomic"
	"testing"
	"testing/explore"
	"testing/synctest"
	"time"
)

// TestLostReply models an increment whose reply can be lost after commit.
// The retry should be idempotent, but the server forgot to deduplicate it.
func TestLostReply(t *testing.T) {
	count := 0
	increment := func() { count++ }
	increment()
	explore.State("phase", "committed")
	if explore.Buggify("drop reply after commit") {
		explore.State("phase", "retry")
		increment()
	}
	explore.Maximize("applications", count)
	explore.Always("increment applied once", count == 1)
}

// TestOrdering plants a failure behind a runnable pair, an immediate
// select and a pair of equal-deadline timer callbacks.
func TestOrdering(t *testing.T) {
	seed := resetSeed(t)
	synctest.Test(t, func(t *testing.T) {
		c, err := explore.Freeze(func() {
			ch := make(chan int, 2)
			go func() { ch <- 1 }()
			go func() { ch <- 2 }()
			reordered := <-ch == 2
			<-ch
			a, b := make(chan int, 1), make(chan int, 1)
			var second bool
			select {
			case a <- 1:
			case b <- 1:
				second = true
			}
			time.AfterFunc(time.Second, func() { ch <- 1 })
			time.AfterFunc(time.Second, func() { ch <- 2 })
			late := <-ch == 2
			<-ch
			explore.Sometimes("second actor first", reordered)
			explore.Always("three decisions", !(reordered && second && late))
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if handled, err := c.Control(seed, "ordering-v1"); handled {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		r, err := c.RunPlan(nil)
		if err != nil || r.Failed() {
			t.Fatal(r, err)
		}
	})
}

func resetSeed(t *testing.T) uint64 {
	t.Helper()
	seed := uint64(42)
	if value := os.Getenv("GO_DSIM_SEED"); value != "" {
		var err error
		seed, err = strconv.ParseUint(value, 10, 64)
		if err != nil {
			t.Fatal(err)
		}
	}
	runtime.ResetDsimSeed(seed)
	return seed
}

// TestCacheRefresh checks the normal ordering and proves that exploration
// exposes the bug. The runner can request an independent campaign or replay.
func TestCacheRefresh(t *testing.T) {
	seed := resetSeed(t)
	synctest.Test(t, func(t *testing.T) {
		c, err := explore.Freeze(CacheRefresh)
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if handled, err := c.Control(seed, "cache-refresh-v1"); handled {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		base, err := c.RunPlan(nil)
		if err != nil || base.Failed() {
			t.Fatal(base, err)
		}
		campaign, err := c.SearchTree(32, 2)
		if err != nil {
			t.Fatal(err)
		}
		for _, r := range campaign.Trials {
			if r.Signature() == `"visible version is current"` {
				if err := c.Replay(r); err != nil {
					t.Fatal(err)
				}
				return
			}
		}
		t.Fatal("missed stale cache fill")
	})
}

// TestBatch builds the entire batch privately. The reader can only
// observe the initial count or the complete batch after the single store.
func TestBatch(t *testing.T) {
	runBatch(t, "batch-v2", func(published *uint32, prepared uint32) {
		var staged uint32
		for range prepared {
			staged++
		}
		atomic.StoreUint32(published, staged)
	})
}

// TestBrokenBatch is the deliberately faulty control for the explorer.
// Each increment is atomic, but a reader can see a partial batch.
func TestBrokenBatch(t *testing.T) {
	runBatch(t, "broken-batch-v1", func(published *uint32, prepared uint32) {
		for range prepared {
			atomic.AddUint32(published, 1)
		}
	})
}

func runBatch(t *testing.T, setup string, publish func(*uint32, uint32)) {
	seed := resetSeed(t)
	synctest.Test(t, func(t *testing.T) {
		c, err := explore.Freeze(func() {
			var prepared, published uint32
			observed := make(chan uint32, 1)
			go func() { observed <- atomic.LoadUint32(&published) }()
			const size = 1300
			for range size {
				atomic.AddUint32(&prepared, 1)
			}
			publish(&published, atomic.LoadUint32(&prepared))
			n := <-observed
			explore.Sometimes("reader saw publication", n > 0)
			explore.Always("batch visible atomically", n == 0 || n == size)
			explore.Always("batch fully published", atomic.LoadUint32(&published) == size)
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		if handled, err := c.Control(seed, setup); handled {
			if err != nil {
				t.Fatal(err)
			}
			return
		}
		if r, err := c.RunPlan(nil); err != nil || r.Failed() {
			t.Fatal(r, err)
		}
	})
}
