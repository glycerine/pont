// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
	"hash/maphash"
	"internal/testenv"
	"math"
	"os"
	"reflect"
	"runtime"
	"strconv"
	"sync"
	"testing"
)

func TestDsimLateMapReplay(t *testing.T) {
	if os.Getenv("GO_DSIM_TEST_CHILD") == t.Name() {
		type route struct {
			shard uint8
			path  [2]string
			_     uint16
			id    uint64
		}
		type node int
		type peer int
		mixed := make(map[any]int)
		var sharedMixed sync.Map
		m := make(map[node]int)
		boxed := make(map[any]node)
		var shared sync.Map
		for i := range 256 {
			m[node(i)] = i
			shared.Store(i, i)
			boxed[node(i)] = node(i)
		}
		keys := []any{nil, false, true}
		for i := range 23 {
			keys = append(keys, i, uint8(i), int8(-i), node(i), peer(i), strconv.Itoa(i),
				float32(i), float64(i), complex(float32(i), 1), complex(0, float64(i)), uintptr(i))
		}
		for i, k := range keys {
			mixed[k] = i
			sharedMixed.Store(k, i)
		}
		runtime.ResetDsimSeed(42)
		ptrs := make(map[*node]int)
		dynamic := make(map[any]int)
		var ptrShared sync.Map
		channels := make(map[chan int]int)
		routes := make(map[route]int)
		var sharedRoutes sync.Map
		scores := make(map[float64]int)
		var sharedScores sync.Map
		boxedScores := make(map[any]int)
		for i := range 256 {
			r := route{shard: uint8(i % 4), path: [2]string{"node", strconv.Itoa(i % 7)}, id: uint64(i)}
			ptr := new(node)
			*ptr = node(i % 3)
			ptrs[ptr] = i
			dynamic[ptr] = i
			ptrShared.Store(ptr, i)
			channels[make(chan int)] = i
			routes[r] = i
			sharedRoutes.Store(r, i)
			score := float64(i)
			if i%2 == 0 {
				score = math.Float64frombits(0x7ff8000000000000 + uint64(i%8))
			}
			scores[score] = i
			sharedScores.Store(score, i)
			boxedScores[score] = i
		}
		runtime.GC()
		names := make(map[string]int)
		for i := range 256 {
			names[strconv.Itoa(i)] = i
		}
		for k, v := range m {
			if int(k) != v || m[k] != v {
				t.Fatal("lost pre-reset entry")
			}
			fmt.Print(k, " ")
		}
		fmt.Println()
		for _, k := range reflect.ValueOf(names).MapKeys() {
			fmt.Print(k.String(), " ")
		}
		fmt.Println()
		shared.Range(func(k, v any) bool {
			if k != v {
				t.Fatal("wrong shared value")
			}
			fmt.Print(k, " ")
			return true
		})
		fmt.Println()
		for k, v := range boxed {
			if k != v {
				t.Fatal("wrong boxed value")
			}
			fmt.Print(k, " ")
		}
		fmt.Println()
		for k, v := range mixed {
			if mixed[k] != v {
				t.Fatal("lost key")
			}
			fmt.Print(v, " ")
		}
		fmt.Println()
		sharedMixed.Range(func(k, v any) bool { fmt.Print(v, " "); return true })
		fmt.Println()
		for _, v := range routes {
			fmt.Print(v, " ")
		}
		fmt.Println()
		sharedRoutes.Range(func(k, v any) bool { fmt.Print(v, " "); return true })
		fmt.Println()
		for _, v := range scores {
			fmt.Print(v, " ")
		}
		fmt.Println()
		for _, v := range boxedScores {
			fmt.Print(v, " ")
		}
		fmt.Println()
		sharedScores.Range(func(k, v any) bool { fmt.Print(v, " "); return true })
		fmt.Println()
		for _, v := range ptrs {
			fmt.Print(v, " ")
		}
		fmt.Println()
		for _, v := range dynamic {
			fmt.Print(v, " ")
		}
		fmt.Println()
		ptrShared.Range(func(k, v any) bool { fmt.Print(v, " "); return true })
		fmt.Println()
		for _, v := range channels {
			fmt.Print(v, " ")
		}
		fmt.Println()
		return
	}
	testenv.MustHaveExec(t)
	run := func() [][]byte {
		cmd := testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$", "-test.timeout=5s")
		cmd.Env = append(os.Environ(), "GO_DSIM_SEED=", "GO_DSIM_TEST_CHILD="+t.Name())
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return bytes.Split(out, []byte("\n"))
	}
	a, b := run(), run()
	for i, what := range []string{"existing integer map", "new reflected string map", "sync.Map", "interface map", "mixed map", "mixed sync.Map", "routes", "shared routes", "NaN keys", "boxed NaN keys", "shared NaN keys", "pointer keys", "boxed pointers", "shared pointers", "channel keys"} {
		if len(a) <= i || len(b) <= i || len(bytes.Fields(a[i])) != 256 || !bytes.Equal(a[i], b[i]) {
			t.Errorf("%s order did not replay", what)
		}
	}
}

func TestDsimLateMapMutation(t *testing.T) {
	if !dsimChild(t, "") {
		return
	}
	runtime.ResetDsimSeed(42)
	m := make(map[string]int)
	for i := range 512 {
		m[strconv.Itoa(i)] = i
	}
	seen := make(map[string]bool)
	first := ""
	for k, v := range m {
		if seen[k] {
			t.Fatalf("duplicate %q", k)
		}
		seen[k] = true
		if first == "" {
			first = k
			for i := range 512 {
				s := strconv.Itoa(i)
				if i%2 == 0 {
					delete(m, s)
				} else {
					m[s] = -1
				}
			}
			for i := 512; i < 4096; i++ {
				m[strconv.Itoa(i)] = i
			}
			runtime.GC()
		} else if n, _ := strconv.Atoi(k); n < 512 && (n%2 == 0 || v != -1) {
			t.Fatalf("stale %q = %d", k, v)
		}
	}
	for i := 1; i < 512; i += 2 {
		if !seen[strconv.Itoa(i)] {
			t.Fatalf("lost %d", i)
		}
	}
	var shared sync.Map
	shared.Store(math.NaN(), 1)
	shared.Store(math.NaN(), 2)
	count := 0
	shared.Range(func(k, v any) bool { count++; return true })
	if count != 2 {
		t.Fatalf("visited %d NaNs, want 2", count)
	}
	shared.Clear()
	for i := range 256 {
		shared.Store(i, i)
	}
	count = 0
	shared.Range(func(k, v any) bool { count++; shared.Clear(); return true })
	if count != 1 {
		t.Fatalf("visited %d after clear", count)
	}
}

func TestDsimLateMapSnapshotGC(t *testing.T) {
	if !dsimChild(t, "") {
		return
	}
	runtime.ResetDsimSeed(42)
	type route struct {
		path   [10]string
		weight float64
	}
	m := make(map[route]string)
	for i := range 128 {
		m[route{weight: math.NaN()}] = strconv.Itoa(i)
		m[route{weight: float64(i)}] = "initial"
	}
	seen := [128]bool{}
	visits := 0
	for k, v := range m {
		visits++
		if visits == 1 {
			for i := range 128 {
				m[route{weight: float64(i)}] = "updated"
			}
			for i := 128; i < 4096; i++ {
				m[route{weight: float64(i)}] = "new"
			}
			runtime.GC()
		}
		if math.IsNaN(k.weight) {
			id, err := strconv.Atoi(v)
			if err != nil || seen[id] {
				t.Fatalf("invalid NaN entry %q", v)
			}
			seen[id] = true
		} else if visits > 1 && k.weight < 128 && v != "updated" {
			t.Fatalf("stale value %q", v)
		}
	}
	for i, ok := range seen {
		if !ok {
			t.Fatalf("missing NaN entry %d", i)
		}
	}
	it := reflect.ValueOf(m).MapRange()
	if !it.Next() {
		t.Fatal("empty map")
	}
	clear(m)
	runtime.GC()
	if it.Next() {
		t.Fatal("iteration returned a key after clear")
	}
}

// Startup seeding alone cannot stabilize keys whose addresses depend on
// earlier allocations or the random draws used to place NaNs.
func TestDsimMapLayout(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	const n = 128
	type trace struct{ pointers, boxed, shared, nans [n]int }
	replay := func(reverse bool) (tr trace) {
		runtime.ResetDsimSeed(42)
		var pool [n]int
		pointers := make(map[*int]int)
		boxed := make(map[any]int)
		var shared sync.Map
		nans := make(map[float64]int)
		if reverse {
			runtime.GC()
			_ = maphash.MakeSeed()
		}
		for i := range n {
			j := i
			if reverse {
				j = n - 1 - i
			}
			pointers[&pool[j]] = i
			boxed[&pool[j]] = i
			shared.Store(&pool[j], i)
			nans[math.NaN()] = i
		}
		idx := 0
		for _, v := range pointers {
			tr.pointers[idx] = v
			idx++
		}
		idx = 0
		for _, v := range boxed {
			tr.boxed[idx] = v
			idx++
		}
		idx = 0
		shared.Range(func(k, v any) bool { tr.shared[idx] = v.(int); idx++; return true })
		idx = 0
		for _, v := range nans {
			tr.nans[idx] = v
			idx++
		}
		return
	}
	a, b := replay(false), replay(true)
	if a.pointers != b.pointers {
		t.Error("pointer map follows heap layout")
	}
	if a.boxed != b.boxed {
		t.Error("interface map follows heap layout")
	}
	if a.shared != b.shared {
		t.Error("sync.Map follows heap layout")
	}
	if a.nans != b.nans {
		t.Error("NaN map follows unrelated random draws")
	}
}

func TestDsimIdentityMutation(t *testing.T) {
	if !dsimChild(t, "42") {
		return
	}
	var nodes [32]int
	m := make(map[*int]int)
	var shared sync.Map
	for i := range nodes {
		m[&nodes[i]] = i
		shared.Store(&nodes[i], i)
	}
	// The first callback mutates all remaining entries. Check against
	// the permutation from the same seed, including after GC.
	runtime.ResetDsimSeed(42)
	var order []*int
	for k := range m {
		order = append(order, k)
	}
	for pass := range 2 {
		runtime.ResetDsimSeed(42)
		seen := 0
		visit := func(k *int, v int) {
			if seen == 0 {
				if k != order[0] || v < 0 || v >= len(nodes) || k != &nodes[v] {
					t.Fatalf("pass %d: bad first entry %d", pass, v)
				}
				for i := 1; i < len(order); i++ {
					key := order[i]
					if i%2 == 0 {
						delete(m, key)
						shared.Delete(key)
					} else {
						m[key] = -i
						shared.Store(key, -i)
					}
				}
				runtime.GC()
			} else if i := 2*seen - 1; i >= len(order) || k != order[i] || v != -i {
				t.Fatalf("pass %d: stale entry at %d: %d", pass, seen, v)
			}
			seen++
		}
		if pass == 0 {
			for k, v := range m {
				visit(k, v)
			}
			shared.Clear()
			for i := range nodes {
				shared.Store(&nodes[i], i)
			}
		} else {
			shared.Range(func(k, v any) bool { visit(k.(*int), v.(int)); return true })
		}
		if seen != 17 {
			t.Fatalf("pass %d: saw %d entries", pass, seen)
		}
	}
	// Ties require insertion stamps. The snapshot must
	// still visit each live key exactly once.
	for i := range nodes {
		m[&nodes[i]] = 0
	}
	for k := range m {
		delete(m, k)
	}
	if len(m) != 0 {
		t.Fatal("lost tied keys")
	}
}
