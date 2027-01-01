// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/glycerine/pont/dst/bugs"
)

func TestParallelResume(t *testing.T) {
	d := t.TempDir()
	binary := filepath.Join(d, "batch.test")
	if out, err := exec.Command("go", "test", "-c", "-tags=pontfixture", "-o", binary, "./test_vectors/batch").CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	t.Setenv("TMPDIR", d)
	o := campaignOptions{report: filepath.Join(d, "report.json"), dbPath: filepath.Join(d, "db"), maxSqueeze: 4, rotation: "short", quanta: "65536,16384"}
	run := func(o campaignOptions) error {
		db, err := bugs.Open(o.dbPath)
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		return o.runWorkload(db, "campaign", binary, "", "", 42, 12, 20*time.Second)
	}
	results := func() []testResult {
		var rows []testResult
		b, err := os.ReadFile(o.report)
		if err != nil || json.Unmarshal(b, &rows) != nil || len(rows) != 2 || rows[0].Test != "TestA" || rows[1].Test != "TestB" {
			t.Fatalf("%v %s", err, b)
		}
		return rows
	}
	o.fresh = true
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	serial := results()
	o.fresh = false
	o.jobs = 2
	o.resume = filepath.Join(d, "batch")
	t.Setenv("PONT_BATCH_BARRIER", t.TempDir())
	t.Setenv("PONT_BATCH_FAIL", "TestB")
	if err := run(o); err == nil {
		t.Fatal("missed batch interruption")
	}
	first := results()
	if first[0].Error != "" || !strings.Contains(first[1].Error, "42") || len(first[1].IDs) == 0 {
		t.Fatal(first)
	}
	t.Setenv("PONT_BATCH_BARRIER", "")
	t.Setenv("PONT_BATCH_FAIL", "TestA")
	o.jobs = 1
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	resumed := results()
	if !bytes.Equal(resumed[0].Stats, first[0].Stats) {
		t.Fatal("completed work rerun")
	}
	for i, r := range resumed {
		var stats struct {
			TrainingLoaded, TrainingSaved, SqueezedTrials, SchedulerSwaps int
			Rotation                                                      string
		}
		if err := json.Unmarshal(r.Stats, &stats); err != nil || stats.TrainingLoaded != 0 || stats.TrainingSaved == 0 || stats.SchedulerSwaps == 0 || stats.SqueezedTrials == 0 || stats.Rotation != "short" {
			t.Fatal(stats, err)
		}
		if len(r.IDs) == 0 || !slices.Equal(r.IDs, serial[i].IDs) {
			t.Fatal(r.Test, r.IDs, serial[i].IDs)
		}
	}
	if err := os.Remove(o.report); err != nil {
		t.Fatal(err)
	}
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	for i, r := range results() {
		if !bytes.Equal(resumed[i].Stats, r.Stats) {
			t.Fatal("report changed")
		}
	}
	for _, mutate := range []func(*campaignOptions){
		func(o *campaignOptions) { o.inputs = "other" }, func(o *campaignOptions) { o.fresh = true },
		func(o *campaignOptions) { o.workers = 2 }, func(o *campaignOptions) { o.fanout = 1 }, func(o *campaignOptions) { o.rotation = "full" },
	} {
		bad := o
		mutate(&bad)
		if err := run(bad); err == nil || !strings.Contains(err.Error(), "mismatch") {
			t.Fatal(err)
		}
	}
	t.Setenv("PONT_BATCH_FAIL", "")
	o.resume = ""
	if err := run(o); err != nil {
		t.Fatal(err)
	}
	for _, r := range results() {
		var stats struct{ TrainingLoaded, TrainingSaved int }
		if json.Unmarshal(r.Stats, &stats) != nil || stats.TrainingLoaded == 0 || stats.TrainingSaved != 2*stats.TrainingLoaded {
			t.Fatal(stats)
		}
	}
}

func TestPendingBatch(t *testing.T) {
	d := t.TempDir()
	o := campaignOptions{dbPath: filepath.Join(d, "db"), resume: filepath.Join(d, "batch")}
	s, err := bugs.Open(o.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	open := func() (*batchJournal, error) {
		return o.openBatch("/proc/self/exe", "", 42, 2, time.Minute, []string{"TestA"})
	}
	j, err := open()
	if err != nil {
		t.Fatal(err)
	}
	defer j.close()
	if second, err := open(); err == nil {
		second.close()
		t.Fatal("concurrent journal writer")
	}
	r := testResult{Test: "TestA", Stats: json.RawMessage("{}")}
	if err := j.commit(s, r, "scope", []byte("history")); err != nil {
		t.Fatal(err)
	}
	path := j.path(r.Test)
	if err := os.Rename(path+".done", path+".pending"); err != nil {
		t.Fatal(err)
	}
	if ok, err := j.restore(s, &r); err != nil || !ok {
		t.Fatal(err)
	}
	if err := os.Rename(path+".done", path+".pending"); err != nil {
		t.Fatal(err)
	}
	if err := s.SaveLearning("scope", []byte("other")); err != nil {
		t.Fatal(err)
	}
	if _, err := j.restore(s, &r); err == nil {
		t.Fatal("clobbered unrelated history")
	}
	if err := os.WriteFile(path+".pending", []byte("torn"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := j.restore(s, &r); err == nil {
		t.Fatal("accepted truncated batch")
	}
}

func TestContinuousJournalRecovery(t *testing.T) {
	d := t.TempDir()
	o := campaignOptions{continuous: true, ctx: t.Context(), workers: 2, dbPath: filepath.Join(d, "db"), resume: filepath.Join(d, "journal")}
	s, err := bugs.Open(o.dbPath)
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	open := func() *batchJournal {
		t.Helper()
		j, err := o.openBatch("/proc/self/exe", "", 42, 100, time.Minute, []string{"TestA"})
		if err != nil {
			t.Fatal(err)
		}
		return j
	}
	j := open()
	r := testResult{Test: "TestA", Stats: json.RawMessage(`{"Seed":42}`)}
	if err := j.commit(s, r, "scope", []byte("first")); err != nil {
		t.Fatal(err)
	}
	base := j.path(r.Test)
	first, err := os.ReadFile(base + ".done")
	if err != nil {
		t.Fatal(err)
	}
	if err := j.advance(); err != nil {
		t.Fatal(err)
	}
	j.close()

	j = open()
	if ok, err := j.restore(s, &r); err != nil || ok || j.pass != 1 {
		t.Fatal(ok, j.pass, err)
	}
	r.Stats = json.RawMessage(`{"Seed":43}`)
	if err := j.commit(s, r, "scope", []byte("second")); err != nil {
		t.Fatal(err)
	}
	j.close()
	// Simulate a crash after syncing pass two's learning and before
	// replacing pass one's completed record.
	if err := os.Rename(base+".done", base+".pending"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(base+".done", first, 0600); err != nil {
		t.Fatal(err)
	}
	j = open()
	defer j.close()
	got := testResult{Test: r.Test}
	if ok, err := j.restore(s, &got); err != nil || !ok || !bytes.Equal(got.Stats, r.Stats) {
		t.Fatal(ok, got, err)
	}
	if err := os.WriteFile(filepath.Join(o.resume, "pass"), []byte("torn"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := j.readPass(); err == nil {
		t.Fatal("accepted truncated campaign cursor")
	}
}
