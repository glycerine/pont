// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goexperiment.onethread

package runtime_test

import (
	"bytes"
	"fmt"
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
		type node int
		m := make(map[node]int)
		boxed := make(map[any]node)
		var shared sync.Map
		for i := range 256 {
			m[node(i)] = i
			shared.Store(i, i)
			boxed[node(i)] = node(i)
		}
		runtime.ResetDsimSeed(42)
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
	for i, what := range []string{"existing integer map", "new reflected string map", "sync.Map", "interface map"} {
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
