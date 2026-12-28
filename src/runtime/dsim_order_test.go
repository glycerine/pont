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
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		if runtime.RandomizeHeapBase() {
			t.Fatal("heap base randomization is still enabled")
		}
		return
	}
	if !runtime.RandomizeHeapBase() {
		t.Skip("heap already fixed")
	}
	testenv.MustHaveExec(t)
	cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$"))
	cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD="+t.Name(), "GO_DSIM_FIXED_HEAP=1")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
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
		seeded := os.Getenv("GO_DSIM_MAP_ORDER") == "seeded"
		replay := func(seed uint64) (traces [][]int) {
			runtime.ResetDsimSeed(seed)
			synctest.Test(t, func(t *testing.T) {
				check := func(name string, got, expected []int) {
					traces = append(traces, got)
					if seeded {
						got = slices.Clone(got)
						slices.Sort(got)
						expected = slices.Clone(expected)
						slices.Sort(expected)
					}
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
		if seeded {
			second, third := replay(42), replay(43)
			for i := range first {
				if !slices.Equal(first[i], second[i]) || slices.Equal(first[i], third[i]) || slices.Equal(first[i], first[(i+4)%8]) {
					t.Fatalf("trace %d failed seeded replay or exploration", i)
				}
			}
		}
		for _, trace := range first {
			fmt.Println(trace)
		}
		return
	}
	testenv.MustHaveExec(t)
	for _, mode := range []string{"", "insertion", "seeded"} {
		t.Run("order="+mode, func(t *testing.T) {
			run := func() []byte {
				cmd := testenv.CleanCmdEnv(testenv.Command(t, os.Args[0], "-test.run=^TestDsimPointerOrder$"))
				cmd.Env = append(cmd.Env, "GO_DSIM_TEST_CHILD=TestDsimPointerOrder", "GO_DSIM_SEED=", "GO_DSIM_MAP_ORDER="+mode)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("%v: %s", err, out)
				}
				return out
			}
			if !bytes.Equal(run(), run()) {
				t.Fatal("fresh processes diverged")
			}
		})
	}
}

// Check fast scalar assignment paths, including promotion from a small
// map with a hole. The iteration policy is chosen before map creation.
func TestDsimInsertionOrder(t *testing.T) {
	if !dsimChild(t, "42", "GO_DSIM_MAP_ORDER=insertion") {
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
	pos := 0
	for _, v := range m {
		want := pos
		if pos < 5 {
			want = [5]int{0, 2, 3, 4, 1}[pos]
		}
		if v != want {
			t.Fatalf("%T entry %d: got %d, want %d", m, pos, v, want)
		}
		pos++
	}
	if pos != 128 {
		t.Fatalf("%T: saw %d entries", m, pos)
	}
}

func TestDsimPermutationIsolation(t *testing.T) {
	if !dsimChild(t, "42", "GO_DSIM_MAP_ORDER=seeded") {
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
// using the identical key bits. Keep its value when switching to stamps.
func TestDsimPointerNaN(t *testing.T) {
	if !dsimChild(t, "42", "GO_DSIM_MAP_ORDER=") {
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
	n := 0
	check := func(k key, v []int) {
		if k.P != &nodes[n] || len(v) != 1 || v[0] != n {
			t.Fatalf("entry %d: got %v", n, v)
		}
		n++
	}
	for k, v := range m {
		check(k, v)
	}
	if n != len(nodes) {
		t.Fatalf("map visited %d entries", n)
	}
	n = 0
	shared.Range(func(k, v any) bool { check(k.(key), v.([]int)); return true })
	if n != len(nodes) {
		t.Fatalf("sync.Map visited %d entries", n)
	}
}
