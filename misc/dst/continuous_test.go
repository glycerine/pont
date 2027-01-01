// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"
)

// Use the actual CLI. A process-group interrupt models terminal Ctrl-C,
// including collection of complete findings from an interrupted pass.
func TestContinuousCampaign(t *testing.T) {
	d := t.TempDir()
	dst := filepath.Join(d, "dst")
	bin := filepath.Join(d, "batch.test")
	for _, args := range [][]string{{"build", "-o", dst, "."}, {"test", "-c", "-tags=pontfixture", "-o", bin, "./test_vectors/batch"}} {
		if b, err := exec.Command("go", args...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
	}
	t.Setenv("TMPDIR", d)
	run := func(args ...string) *exec.Cmd {
		ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
		t.Cleanup(cancel)
		cmd := exec.CommandContext(ctx, dst, args...)
		cmd.Dir = d
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		return cmd
	}
	var id string
	for i, jobs := range []int{2, 1} {
		report := "pass" + strconv.Itoa(i)
		var log bytes.Buffer
		cmd := run("-bin", bin, "-jobs", strconv.Itoa(jobs), "-resume", "journal", "-report", report, "-ids", "campaign")
		cmd.Stderr = &log
		out, err := cmd.StdoutPipe()
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			if cmd.ProcessState == nil {
				cmd.Process.Kill()
				cmd.Wait()
			}
		})
		var ids []string
		stream := json.NewDecoder(out)
		for range 2 {
			if err := stream.Decode(&ids); err != nil || len(ids) == 0 {
				cmd.Process.Kill()
				cmd.Wait()
				t.Fatalf("%v: %s", err, log.String())
			}
		}
		id = ids[0]
		// Inspect a completed report before the last, possibly partial pass.
		b, err := os.ReadFile(filepath.Join(d, report))
		if err != nil {
			t.Fatal(err)
		}
		var rows []struct {
			Stats struct {
				Seed                    uint64
				Workers, TrainingLoaded int
			}
		}
		if err := json.Unmarshal(b, &rows); err != nil || len(rows) != 2 {
			t.Fatal(string(b), err)
		}
		for _, r := range rows {
			if r.Stats.Seed < 43+uint64(i) || r.Stats.Workers != availableWorkers(2) || r.Stats.TrainingLoaded == 0 {
				t.Fatal(string(b))
			}
		}
		if i == 0 {
			err = syscall.Kill(-cmd.Process.Pid, syscall.SIGINT)
		} else {
			err = cmd.Process.Signal(syscall.SIGTERM)
		}
		if err != nil {
			t.Fatal(err)
		}
		if err := cmd.Wait(); err != nil || !strings.Contains(log.String(), "Stopped after") {
			t.Fatalf("%v: %s", err, log.String())
		}
		if paths, _ := filepath.Glob(filepath.Join(d, "pont-campaign-*")); len(paths) > 0 {
			t.Fatal(paths)
		}
	}
	entries, err := os.ReadDir(filepath.Join(d, "journal"))
	if err != nil || len(entries) != 4 {
		t.Fatalf("expected manifest, pass and two results: %v %v", entries, err)
	}
	var spec batchSpec
	b, err := os.ReadFile(filepath.Join(d, "journal", "manifest.json"))
	if err != nil || json.Unmarshal(b, &spec) != nil || !spec.Continuous || spec.Timeout != 0 || spec.Wall != 30*time.Second {
		t.Fatalf("continuous visit limits: %v %s", err, b)
	}
	if b, err := run("-bin", bin, "replay", id).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, b)
	}
	for _, flags := range [][]string{{"-trials", "3"}, {"-wall", "1ns"}, {"-workers", "1", "-checkpoint-kib", "0", "-trials", "3"}} {
		args := append([]string{"-bin", bin, "-run", "^TestA$", "-ids", "-resume", "finite" + flags[0]}, flags...)
		if b, err := run(append(args, "campaign")...).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, b)
		}
		var spec batchSpec
		b, err := os.ReadFile(filepath.Join(d, "finite"+flags[0], "manifest.json"))
		if err != nil || json.Unmarshal(b, &spec) != nil || spec.Continuous || spec.Timeout != 0 {
			t.Fatalf("%v %s", err, b)
		}
		if flags[0] == "-workers" {
			if spec.Workers != 1 || spec.CheckpointKiB != 0 || spec.AutoCheckpoints {
				t.Fatal(spec)
			}
		} else if spec.Workers != availableWorkers(1) || !spec.AutoCheckpoints {
			t.Fatal(spec)
		}
	}
}

func TestInterruptStopsWholeVisit(t *testing.T) {
	dir := t.TempDir()
	parent, interrupt := context.WithCancel(t.Context())
	defer interrupt()
	o := campaignOptions{ctx: parent, continuous: true}
	// The shell and its child share a pipe to the runner. Killing just
	// the shell would leave Wait blocked on the descendant's copy.
	cmd, ctx, cancel := o.command(0, "/bin/sh", dir, "-c", `
sleep 60 &
echo ready
wait
`)
	defer cancel()
	if _, ok := ctx.Deadline(); ok || cmd.WaitDelay != 0 {
		t.Fatal("unexpected deadline or forced stop timer")
	}
	out, err := cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	cmd.Stderr = new(bytes.Buffer)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	var ready [6]byte
	if _, err := io.ReadFull(out, ready[:]); err != nil {
		interrupt()
		cmd.Wait()
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	interrupt()
	select {
	case err := <-done:
		if cmd.ProcessState == nil || cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() != syscall.SIGKILL {
			t.Fatalf("interrupted controller: %v", err)
		}
	case <-time.After(2 * time.Second):
		syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		<-done
		t.Fatal("interrupt left the visit running")
	}
}
