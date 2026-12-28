// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"maps"
	"math"
	"os"
	"runtime"
	"slices"
	"sync"
	"testing"
	"testing/synctest"
)

func TestDsimFixedHeap(t *testing.T) {
	if runtime.RandomizeHeapBase {
		t.Fatal("heap base randomization is still enabled")
	}
}

// Populate maps before entering simulation. Order must survive slot reuse,
// splits, updates, explicit growth, clone, clear, and late seed resets.
func TestDsimPointerOrder(t *testing.T) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		const n = 3000
		type key struct{ Path [2]any }
		var nodes [n]int
		set := map[*int]struct{}{}
		mixed := map[key][]byte{}
		var shared sync.Map
		var want []int
		put := func(i int) {
			k := &nodes[i]
			set[k] = struct{}{}
			mixed[key{[2]any{k, 1}}] = nil
			shared.LoadOrStore(k, 0)
		}
		remove := func(i int) {
			k := &nodes[i]
			delete(set, k)
			delete(mixed, key{[2]any{k, 1}})
			shared.CompareAndDelete(k, 0)
		}
		for i := range nodes {
			nodes[i] = i
			put(i)
			want = append(want, i)
			if i == 4 {
				remove(1)
				put(1)
				want = []int{0, 2, 3, 4, 1}
			}
		}
		for i := 5; i < n; i += 3 {
			remove(i)
		}
		want = slices.DeleteFunc(want, func(i int) bool { return i >= 5 && (i-5)%3 == 0 })
		for i := 5; i < n; i += 3 {
			put(i)
			want = append(want, i)
		}
		for i := range nodes {
			put(i)
			shared.Store(&nodes[i], 1)
			shared.CompareAndSwap(&nodes[i], 1, 2)
		}
		maps.Grow(mixed, 8000)
		cloned := maps.Clone(set)
		clear(set)
		for i := n - 1; i >= 0; i-- {
			set[&nodes[i]] = struct{}{}
		}
		runtime.GC()

		replay := func(seed uint64) (traces [][]int) {
			// Replay the same stream on a dense reference map to verify
			// insertion history independently of slot layout and key type.
			ref := make(map[int]struct{}, n)
			for i := range n {
				ref[i] = struct{}{}
			}
			var orders [][]int
			runtime.ResetDsimSeed(seed)
			synctest.Test(t, func(t *testing.T) {
				for range 8 {
					orders = append(orders, slices.Collect(maps.Keys(ref)))
				}
			})
			runtime.ResetDsimSeed(seed)
			synctest.Test(t, func(t *testing.T) {
				check := func(name string, got, inserted []int) {
					expected := make([]int, n)
					for i, j := range orders[len(traces)] {
						expected[i] = inserted[j]
					}
					traces = append(traces, got)
					if !slices.Equal(got, expected) {
						t.Errorf("%s: got %d keys starting %v, want %v", name, len(got), got[:min(5, len(got))], expected[:5])
					}
				}
				for range 2 {
					var a, b, c, d []int
					for k := range cloned {
						a = append(a, *k)
					}
					for k := range mixed {
						b = append(b, *k.Path[0].(*int))
					}
					shared.Range(func(k, v any) bool { c = append(c, *k.(*int)); return true })
					for k := range set {
						d = append(d, *k)
					}
					check("clone", a, want)
					check("mixed", b, want)
					check("shared", c, want)
					rev := make([]int, n)
					for i := range rev {
						rev[i] = n - 1 - i
					}
					check("clear", d, rev)
				}
			})
			return
		}
		first := replay(42)
		second, third := replay(42), replay(43)
		for i := range first {
			if !slices.Equal(first[i], second[i]) || slices.Equal(first[i], third[i]) || slices.Equal(first[i], first[(i+4)%8]) {
				t.Fatalf("trace %d failed seeded replay or exploration", i)
			}
		}
		for _, trace := range first {
			fmt.Println(trace)
		}
		return
	}
	testenv.MustHaveExec(t)

	run := func() []byte {
		cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^TestDsimPointerOrder$"))
		cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD=TestDsimPointerOrder", "GO_DSIM_SEED=")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return out
	}
	if !bytes.Equal(run(), run()) {
		t.Fatal("fresh processes diverged")
	}
}

// Check fast scalar assignment paths, including promotion from a small
// map with a hole. Compare with a map built in the expected final order.
func TestDsimInsertionOrder(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	checkInsertionOrder(t, func(i int) uint32 { return uint32(i) })
	checkInsertionOrder(t, func(i int) uint64 { return uint64(i) })
	checkInsertionOrder(t, func(i int) string { return fmt.Sprint(i) })
	checkInsertionOrder(t, func(i int) [3]int { return [3]int{i, i, i} })
}

func checkInsertionOrder[K comparable](t *testing.T, key func(int) K) {
	t.Helper()
	m := make(map[K]int)
	for i := range 128 {
		m[key(i)] = i
		if i == 4 {
			delete(m, key(1))
			m[key(1)] = 1
		}
	}
	for i := range 128 {
		m[key(i)] = i
	}
	ref := make(map[int]int, 128)
	for i := range 128 {
		v := i
		if i < 5 {
			v = [5]int{0, 2, 3, 4, 1}[i]
		}
		ref[i] = v
	}
	runtime.ResetDsimSeed(42)
	want := slices.Collect(maps.Values(ref))
	runtime.ResetDsimSeed(42)
	got := slices.Collect(maps.Values(m))
	if len(got) != 128 || !slices.Equal(got, want) {
		t.Fatalf("%T: insertion history changed permutation", m)
	}
}

func TestDsimPermutationIsolation(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	m := make(map[int]int)
	var shared sync.Map
	for i := range 64 {
		m[i] = i
		shared.Store(i, i)
	}
	runtime.ResetDsimSeed(42)
	want := dsimBubble(func() {})
	runtime.ResetDsimSeed(42)
	got := dsimBubble(func() {
		for range m {
		}
		shared.Range(func(k, v any) bool { return true })
	})
	if got != want {
		t.Fatal("map permutations shifted select, timer, or random draws")
	}
}

// A non-reflexive key cannot be looked up after the snapshot, even
// using the identical key bits. Preserve its value across the shuffle.
func TestDsimPointerNaN(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	type key struct {
		P *int
		F float64
	}
	var shared sync.Map
	m := make(map[key][]int)
	var nodes [64]int
	for i := range nodes {
		k := key{&nodes[i], math.NaN()}
		m[k] = []int{i}
		shared.Store(k, []int{i})
	}
	var seen [64]bool
	check := func(k key, v []int) {
		if len(v) != 1 || v[0] < 0 || v[0] >= len(nodes) || k.P != &nodes[v[0]] || seen[v[0]] {
			t.Fatalf("wrong or duplicate entry %v", v)
		}
		seen[v[0]] = true
	}
	for k, v := range m {
		check(k, v)
	}
	if slices.Contains(seen[:], false) {
		t.Fatal("map lost entries")
	}
	clear(seen[:])
	shared.Range(func(k, v any) bool { check(k.(key), v.([]int)); return true })
	if slices.Contains(seen[:], false) {
		t.Fatal("sync.Map lost entries")
	}
}
