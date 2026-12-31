// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"testing"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/pontexplore/bugs"
)

func TestAutomaticSuite(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "ordinary.test")
	if out, err := exec.Command("go", "test", "-c", "-tags=pontfixture", "-o", binary, "./test_vectors/ordinary").CombinedOutput(); err != nil {
		t.Fatalf("%v %s", err, out)
	}
	s, err := bugs.Open(filepath.Join(d, "db"))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	report := filepath.Join(d, "report.json")
	run := func(op, pattern, input string) error {
		opts := campaignOptions{}
		if op == "campaign" {
			opts.report = report
		}
		return opts.runWorkload(s, op, binary, pattern, input, 42, 8, 20*time.Second)
	}
	load := func(out any) {
		t.Helper()
		data, err := os.ReadFile(report)
		if err != nil || json.Unmarshal(data, out) != nil {
			t.Fatal(string(data), err)
		}
	}
	if err := run("campaign", "", ""); err != nil {
		t.Fatal(err)
	}
	var all []testResult
	load(&all)
	var names []string
	for _, r := range all {
		names = append(names, r.Test)
		var stats struct{ Trials, Skipped int }
		if err := json.Unmarshal(r.Stats, &stats); err != nil || stats.Trials < 1 || stats.Trials > 8 || r.Error != "" {
			t.Fatal(r, err)
		}
		if (stats.Skipped > 0) != (r.Test == "TestSkipped") {
			t.Fatal(r.Test, stats)
		}
		switch r.Test {
		case "TestFirst", "TestSecond":
			if len(r.IDs) == 0 {
				t.Fatalf("missed %s", r.Test)
			}
			rec, err := s.Get(r.IDs[0])
			if err != nil {
				t.Fatal(err)
			}
			var a explore.Archive
			if err := a.Inspect(rec.Archive); err != nil || a.Test != r.Test || a.Result.Status != 0 || !a.Result.Failed() {
				t.Fatal(a, err)
			}
			if r.Test == "TestFirst" && len(a.Result.Plan()) == 0 {
				t.Fatal("expected squeeze")
			}
			for _, op := range []string{"replay", "reduce"} {
				if err := run(op, "", r.IDs[0]); err != nil {
					t.Fatal(err)
				}
			}
			if err := run("replay", "^TestLast$", r.IDs[0]); err == nil {
				t.Fatal("accepted wrong test")
			}
		default:
			if len(r.IDs) != 0 {
				t.Fatal(r)
			}
		}
	}
	if !slices.Equal(names, []string{"TestFirst", "TestSecond", "TestSkipped", "TestLast"}) {
		t.Fatal(names)
	}
	if err := run("campaign", "^TestSecond$/^passing_case$|^TestLast$", ""); err != nil {
		t.Fatal(err)
	}
	load(&all)
	if len(all) != 2 || all[0].Test != "TestSecond" || all[1].Test != "TestLast" || len(all[0].IDs)+len(all[1].IDs) != 0 {
		t.Fatal(all)
	}
	if err := run("campaign", "econd/broken", ""); err != nil {
		t.Fatal(err)
	}
	var one struct{ DistinctFailures int }
	load(&one)
	if one.DistinctFailures != 1 {
		t.Fatal(one)
	}
	for _, bad := range []string{"[", "^Missing$"} {
		if err := run("campaign", bad, ""); err == nil {
			t.Fatal("accepted", bad)
		}
	}
	record := filepath.Join(d, "all")
	if err := run("record", "", record); err != nil {
		t.Fatal(err)
	}
	for _, name := range names {
		if err := run("replay", "", filepath.Join(record, name+".pont")); err != nil {
			t.Fatal(name, err)
		}
	}
	path := filepath.Join(d, "passing.pont")
	if err := run("record", "^TestSecond$/passing", path); err != nil {
		t.Fatal(err)
	}
	if err := run("replay", "", path); err != nil {
		t.Fatal(err)
	}
	if err := run("replay", "Second/broken", path); err == nil {
		t.Fatal("accepted changed subtest")
	}
}
