// Copyright 2026 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"syscall"
	"testing"
	"unsafe"
)

// Keep the run queue wide to cross both former limits quickly. Replaying
// after promotion must compare the full prefix as well as the final contest.
func TestLongTrace(t *testing.T) {
	runtime.ResetDsimSeed(85)
	c, err := Freeze(func() {
		done := make(chan bool, 64)
		for range cap(done) {
			go func() {
				for range 600 {
					runtime.Gosched()
				}
				done <- true
			}()
		}
		for range cap(done) {
			<-done
		}
		for range 132000 {
			Buggify("long")
		}
		Boundary()
		Always("late squeeze", !reordered())
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	base, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(base.Boundaries) != 1 || base.Boundaries[0] <= 1<<20 || c.box.choices.Used <= 1<<20 {
		t.Fatalf("short trace: %d words, %d choices, boundaries %v", len(base.Trace), len(base.Choices), base.Boundaries)
	}
	if err := c.promote(base, 0); err != nil {
		t.Fatal(err)
	}
	r, err := c.Run(Action{decisions(base.Trace[:base.Boundaries[0]]), 1})
	if err != nil || !r.Failed() {
		t.Fatal("late intervention", err, r.Events)
	}
	a := Archive{Seed: 85, Setup: "long", Result: r}
	s := traceSpool{dir: t.TempDir()}
	b, err := s.append(a)
	if err != nil || !bytes.HasPrefix(b, []byte(longHeader)) {
		t.Fatal("long archive", err)
	}
	path := filepath.Join(s.dir, "long")
	if err := os.WriteFile(path, b, 0600); err != nil {
		t.Fatal(err)
	}
	data, err := ReadFinding(path)
	if err != nil {
		t.Fatal(err)
	}
	var got Archive
	if got.Inspect(data[:len(data)-1]) == nil {
		t.Fatal("accepted truncated archive")
	}
	if err := got.UnmarshalBinary(data); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(r.Trace, got.Result.Trace) || !sameChoices(r.Choices, got.Result.Choices) {
		t.Fatal("changed decisions")
	}
	if err := c.Replay(got.Result); err != nil {
		t.Fatal(err)
	}
	if err := c.release(); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(got.Result); err != nil {
		t.Fatal(err)
	}
	t.Logf("%d schedule words, %d choices, %d compressed bytes", len(r.Trace), len(r.Choices), len(data))
}

func TestLongArchiveBounds(t *testing.T) {
	for _, words := range [][]uint64{{1 << 40, 0}, {0, 1 << 40}, {0, 1, 1, 0, 0, 0, 0, ^uint64(0)}, {0, 1, 1, 0, 0, 0, 0, 2, 1}} {
		var b bytes.Buffer
		if err := binary.Write(&b, binary.LittleEndian, words); err != nil {
			t.Fatal(err)
		}
		if _, _, err := readDecisions(&b); err == nil {
			t.Fatalf("accepted %v", words)
		}
	}
}

// Linux mincore reports residency without faulting the pages in.
func TestTraceReservation(t *testing.T) {
	runtime.ResetDsimSeed(42)
	c, err := Freeze(func() {})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	trace := c.box.trace()
	page := uintptr(os.Getpagesize())
	start := uintptr(unsafe.Pointer(&trace[0]))
	aligned := (start + page - 1) &^ (page - 1)
	size := (start + uintptr(len(trace)*8) - aligned) &^ (page - 1)
	pages := make([]byte, size/page)
	resident := func() int {
		t.Helper()
		_, _, errno := syscall.Syscall(syscall.SYS_MINCORE, aligned, size, uintptr(unsafe.Pointer(&pages[0])))
		if errno != 0 {
			t.Fatal(errno)
		}
		n := 0
		for _, b := range pages {
			n += int(b & 1)
		}
		return n
	}
	initial := resident()
	trace[len(trace)/2] = 42
	after := resident()
	// The first page can share the mailbox tail. Allow huge pages, too.
	if initial > len(pages)/8 || after <= initial || after > len(pages)/8 {
		t.Fatalf("resident pages %d -> %d of %d", initial, after, len(pages))
	}
}
