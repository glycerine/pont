// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"math"
	"os"
	"runtime"
	"sync"
	"testing"
	"testing/synctest"
	"unique"
)

// A different number of table splits or trie branches changes the allocation
// at which the next GC starts, even when Range returns identical results.
func TestDsimMapAllocationReplay(t *testing.T) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		runtime.ResetDsimSeed(42)
		synctest.Test(t, func(t *testing.T) {
			const n = 16384
			type key struct {
				Zone string
				ID   int
			}
			shared := new(sync.Map)
			ints := make(map[int]int)
			names := make(map[string]int)
			routes := make(map[key]int)
			labels := make([]string, n)
			for i := range labels {
				labels[i] = fmt.Sprintf("node-%d", i)
			}
			type address string
			handles := make([]unique.Handle[address], n)
			// Initialize the global per-type index before measuring this trie.
			_ = unique.Make(address("warmup"))
			var stats runtime.MemStats
			for _, put := range []func(int){
				func(i int) { shared.Store(labels[i], i) },
				func(i int) { ints[i] = i },
				func(i int) { names[labels[i]] = i },
				func(i int) { routes[key{labels[i], i}] = i },
				func(i int) { handles[i] = unique.Make(address(labels[i])) },
			} {
				var trace [16]uint64
				runtime.ReadMemStats(&stats)
				start := stats.TotalAlloc
				for i := range n {
					put(i)
					if (i+1)%1024 == 0 {
						runtime.ReadMemStats(&stats)
						trace[i/1024] = stats.TotalAlloc - start
					}
				}
				fmt.Println(trace)
			}
			runtime.KeepAlive(shared)
			runtime.KeepAlive(ints)
			runtime.KeepAlive(names)
			runtime.KeepAlive(routes)
			runtime.KeepAlive(handles)
		})
		return
	}
	testenv.MustHaveExec(t)
	run := func() [][]byte {
		cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$"))
		cmd.Env = append(cmd.Env, "GO_DSIM_SEED=", "GO_DSIM_TEST_CHILD="+t.Name(), "GOGC=off", "GOMEMLIMIT=off")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return bytes.Split(out, []byte("\n"))
	}
	a, b := run(), run()
	for i, name := range []string{"sync.Map", "int", "string", "struct", "unique.Handle"} {
		if len(a) <= i || len(b) <= i {
			t.Fatal("incomplete allocation trace")
		}
		if !bytes.Equal(a[i], b[i]) {
			t.Errorf("%s allocations diverged: %s vs %s", name, a[i], b[i])
		}
	}
}

// Negative lookups allocate nothing. Their internal random draws should
// not change the shape or allocation cost of an unrelated simulated trie.
func TestDsimTrieAllocationNoise(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	replay := func(misses int) (trace [8]uint64) {
		runtime.ResetDsimSeed(42)
		synctest.Test(t, func(t *testing.T) {
			cache := map[float64]bool{0: true}
			for range misses {
				if cache[math.NaN()] {
					t.Fatal("NaN cache hit")
				}
			}
			shared := new(sync.Map)
			var stats runtime.MemStats
			runtime.ReadMemStats(&stats)
			start := stats.TotalAlloc
			for i := range 8192 {
				shared.Store(i, i)
				if (i+1)%1024 == 0 {
					runtime.ReadMemStats(&stats)
					trace[i/1024] = stats.TotalAlloc - start
				}
			}
			runtime.KeepAlive(shared)
		})
		return
	}
	if a, b := replay(0), replay(333); a != b {
		t.Errorf("trie allocations after misses: %v vs %v", a, b)
	}
}
