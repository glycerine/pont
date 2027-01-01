// Copyright 2026 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"encoding/json"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"testing/explore"

	"github.com/glycerine/pont/dst/bugs"
)

func TestListFindings(t *testing.T) {
	dir := t.TempDir()
	db := filepath.Join(dir, "db")
	dst := filepath.Join(dir, "dst")
	if out, err := exec.Command("go", "build", "-o", dst, ".").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	command := func(args ...string) *exec.Cmd {
		return exec.Command(dst, append([]string{"-db", db}, args...)...)
	}
	run := func(args ...string) string {
		t.Helper()
		out, err := command(args...).CombinedOutput()
		if err != nil {
			t.Fatalf("%v: %v %s", args, err, out)
		}
		return string(out)
	}
	if run("list") != "No saved findings.\n" || run("-ids", "list") != "[]\n" {
		t.Fatal("unexpected empty corpus output")
	}
	s, err := bugs.Open(db)
	if err != nil {
		t.Fatal(err)
	}
	if out, err := command("list").CombinedOutput(); err == nil || !strings.Contains(string(out), "YogaDB lock") {
		t.Fatalf("concurrent open: %q, %v", out, err)
	}
	save := func(seed uint64, setup string, r explore.Result, parent string) string {
		t.Helper()
		a := explore.Archive{Seed: seed, Setup: setup, Result: r}
		b, err := a.MarshalBinary()
		if err != nil {
			t.Fatal(err)
		}
		id, err := s.Save(b, parent)
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	const test = "go-test-v1/TestGrid"
	crash := explore.Result{Status: 512, PanicSite: 0x50b97}
	later := save(47, test, crash, "")
	first := save(43, test, crash, "")
	reduced := save(43, test, crash, first)
	other := save(43, "setup\nB", crash, "")
	assertion := save(43, test, explore.Result{Events: []explore.Event{{Kind: "failure", Name: "lost update"}}}, "")
	record, err := s.Get(first)
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Close(); err != nil {
		t.Fatal(err)
	}
	out := run("list")
	binary := record.Executable[:12]
	want := []string{
		"Findings 5 Failure groups 3",
		"Count 3 Signature exit:512@50b97 Test TestGrid Binary " + binary + " Example seed 43 ID " + min(first, reduced),
		"Count 1 Signature \"lost update\" Test TestGrid Binary " + binary + " Example seed 43 ID " + assertion,
		"Count 1 Signature exit:512@50b97 Setup \"setup\\nB\" Binary " + binary + " Example seed 43 ID " + other,
	}
	blocks := strings.Split(out, "\n\n")
	if len(blocks) != len(want)+1 || out != run("list") {
		t.Fatalf("unexpected or unstable grouping:\n%s", out)
	}
	for i, line := range want {
		if got := strings.Join(strings.Fields(blocks[i]), " "); got != line {
			t.Errorf("grouped output %q, want %q", got, line)
		}
	}
	checkIDs := func(out string, want ...string) {
		t.Helper()
		slices.Sort(want)
		var got []string
		if err := json.Unmarshal([]byte(out), &got); err != nil || !slices.Equal(got, want) {
			t.Fatalf("got %s, want %v, error %v", out, want, err)
		}
	}
	checkIDs(run("list", later), later, first, reduced)
	checkIDs(run("-ids", "list"), later, first, reduced, other, assertion)
	if out, err := command("list", strings.Repeat("0", 64)).Output(); err == nil || len(out) != 0 {
		t.Fatalf("unknown ID returned %q, %v", out, err)
	}
}

func TestFailureKeyIncludesBuild(t *testing.T) {
	a := bugs.Record{Setup: "grid", Signature: "exit:512@1234", Executable: strings.Repeat("a", 64)}
	b := a
	b.Executable = strings.Repeat("a", 63) + "b"
	if keyOf(a) == keyOf(b) {
		t.Fatal("merged panic sites from different builds with the same digest prefix")
	}
}
