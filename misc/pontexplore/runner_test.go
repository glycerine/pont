// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/glycerine/pont/pontexplore/bugs"
	"testing/explore"
)

func TestCampaignCorpus(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "ordering.test")
	if out, err := exec.Command("go", "test", "-c", "-o", binary, "./demo").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	s, err := bugs.Open(filepath.Join(d, "bugs"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	run := func(op, input string) {
		t.Helper()
		if err := (campaignOptions{}).runWorkload(s, op, binary, "TestOrdering", input, 42, 128, 30000000000); err != nil {
			t.Fatal(err)
		}
	}
	run("campaign", "")
	ids, err := s.IDs()
	if err != nil || len(ids) == 0 {
		t.Fatalf("ids %v %v", ids, err)
	}
	var original string
	for _, id := range ids {
		r, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		var a explore.Archive
		if err = a.Inspect(r.Archive); err != nil {
			t.Fatal(err)
		}
		if len(a.Result.Plan()) > 1 && len(a.Result.Overrides) == 2 {
			original = id
			break
		}
	}
	if original == "" {
		t.Fatal("missing combined intervention")
	}
	before, err := s.Binary(original)
	if err != nil {
		t.Fatal(err)
	}
	run("reduce", original)
	ids, err = s.IDs()
	if err != nil {
		t.Fatal(err)
	}
	for _, id := range ids {
		r, err := s.Get(id)
		if err != nil {
			t.Fatal(err)
		}
		if r.Parent != original {
			continue
		}
		var a explore.Archive
		if err = a.Inspect(r.Archive); err != nil {
			t.Fatal(err)
		}
		if len(a.Result.Plan()) != 1 || len(a.Result.Overrides) != 2 {
			t.Fatalf("unexpected reduction %+v", a.Result)
		}
		run("replay", id)
		after, err := s.Binary(original)
		if err != nil || !bytes.Equal(before, after) {
			t.Fatal("original changed", err)
		}
		return
	}
	t.Fatal("missing reduced record")
}
