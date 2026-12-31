// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime_test

import (
	"internal/testenv"
	"iter"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestOnethreadDefault(t *testing.T) {
	if runtime.GOMAXPROCS(8) != 1 || runtime.GOMAXPROCS(0) != 1 || runtime.NumCPU() != 1 {
		t.Fatal("expected exactly one processor")
	}
	if runtime.GOOS == "linux" {
		threads, err := os.ReadDir("/proc/self/task")
		if err != nil {
			t.Skip(err)
		}
		if len(threads) != 1 {
			t.Fatalf("got %d OS threads", len(threads))
		}
	}
}

func TestOnethreadLockIsolation(t *testing.T) {
	check := func(want uint32) {
		t.Helper()
		if ext, in := runtime.LockOSCounts(); ext != want || in != 0 {
			t.Errorf("got lock counts %d, %d, want %d, 0", ext, in, want)
		}
	}
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for range 10 {
		done := make(chan struct{})
		go func() {
			defer close(done)
			check(0)
			runtime.UnlockOSThread()
			runtime.LockOSThread()
			runtime.LockOSThread()
			runtime.Gosched()
			check(2)
			// Exit with both locks still held. The next goroutine may
			// reuse this g, but must start with zero nesting.
		}()
		runtime.Gosched()
		check(1)
		<-done
		check(1)
	}
}

// A direct coroutine switch transfers the caller's lock state. An
// ordinary scheduler yield inside the iterator must preserve that state.
func TestOnethreadLockTransfer(t *testing.T) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	next, stop := iter.Pull(func(yield func(uint32) bool) {
		runtime.Gosched()
		count, _ := runtime.LockOSCounts()
		yield(count)
	})
	defer stop()
	if count, ok := next(); !ok || count != 1 {
		t.Fatalf("iterator got count %d, ok %v", count, ok)
	}
	if _, ok := next(); ok {
		t.Fatal("unexpected second yield")
	}
	if count, _ := runtime.LockOSCounts(); count != 1 {
		t.Fatalf("caller got count %d after iterator exit", count)
	}
}

func TestOnethreadSmoke(t *testing.T) {
	mustSupportOnethread(t)
	out := runOnethreadProgram(t, `package main

import (
	"fmt"
	"runtime"
)

func main() {
	fmt.Println(runtime.NumCPU(), runtime.GOMAXPROCS(8), runtime.GOMAXPROCS(0))
}
`)
	if got, want := strings.TrimSpace(out), "1 1 1"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestOnethreadCgoMalloc(t *testing.T) {
	mustSupportOnethread(t)
	testenv.MustHaveCGO(t)
	out := runOnethreadProgram(t, `package main

/*
#include <stdlib.h>
*/
import "C"

import "fmt"

func main() {
	p := C.malloc(16)
	C.free(p)
	fmt.Println("cgo ok")
}
`, "CGO_ENABLED=1")
	if got, want := strings.TrimSpace(out), "cgo ok"; got != want {
		t.Fatalf("output = %q, want %q", got, want)
	}
}

func TestOnethreadCallbackPanic(t *testing.T) {
	mustSupportOnethread(t)
	testenv.MustHaveCGO(t)
	out := runOnethreadProgram(t, `package main

/*
extern void GoCallback(int);
static void call(int n) { GoCallback(n); }
*/
import "C"
import (
	"fmt"
	"runtime"
)

//export GoCallback
func GoCallback(n C.int) {
	if n != 0 {
		panic(int(n))
	}
}

func check(n int) {
	defer func() {
		if v := recover(); v != n {
			panic(fmt.Sprintf("got %v, want %d", v, n))
		}
	}()
	C.call(C.int(n))
}

func main() {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	for n := 1; n <= 10; n++ {
		check(n)
		// The stack and lock state must allow another callback.
		C.call(0)
		runtime.Gosched()
	}
	fmt.Println("callback ok")
}
`, "CGO_ENABLED=1")
	if got := strings.TrimSpace(out); got != "callback ok" {
		t.Fatalf("unexpected callback output %q", got)
	}
}

func mustSupportOnethread(t *testing.T) {
	t.Helper()
	testenv.MustHaveGoBuild(t)
	switch runtime.GOOS + "/" + runtime.GOARCH {
	case "linux/amd64", "linux/arm64", "linux/riscv64",
		"darwin/amd64", "darwin/arm64":
	default:
		t.Skipf("-onethread is not supported on %s/%s", runtime.GOOS, runtime.GOARCH)
	}
}

func runOnethreadProgram(t *testing.T, src string, env ...string) string {
	t.Helper()

	dir := t.TempDir()
	file := filepath.Join(dir, "main.go")
	if err := os.WriteFile(file, []byte(src), 0666); err != nil {
		t.Fatal(err)
	}

	cmd := testenv.CleanCmdEnv(testenv.Command(t, testenv.GoToolPath(t), "run", file))
	cmd.Env = append(cmd.Env,
		"GOROOT="+testenv.GOROOT(t),
	)
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%v failed: %v\n%s", cmd, err, out)
	}
	return string(out)
}
