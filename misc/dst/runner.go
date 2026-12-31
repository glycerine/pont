// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/dst/bugs"
)

type campaignOptions struct {
	quantum        int
	quanta         string
	fanout         int
	policy, report string
	ids            bool
	fresh          bool
	build          string
	checkpointKiB  int64
	wall           time.Duration
}

func (options campaignOptions) runWorkload(s *bugs.Store, op, binary, pattern, input string, seed uint64, budget int, timeout time.Duration) error {
	if binary == "" {
		return errors.New("supply -bin with a Pont test executable")
	}
	if budget < 1 || budget > 100000 {
		return errors.New("-trials must be between 1 and 100000")
	}
	if timeout <= 0 {
		return errors.New("-timeout must be positive")
	}
	if options.quantum < 0 || uint64(options.quantum) > 1<<32-1 {
		return errors.New("-quantum must be between 0 and 4294967295")
	}
	if options.quantum != 0 && op != "record" && op != "campaign" {
		return errors.New("-quantum applies to record and campaign only, replay and reduce use the archived value")
	}
	quanta, err := explore.ParseQuanta(options.quanta)
	if err != nil {
		return err
	}
	if len(quanta) > 0 {
		if op != "campaign" || options.quantum != 0 {
			return errors.New("-quanta requires a campaign without a fixed -quantum")
		}
		if budget < len(quanta) {
			return errors.New("need at least one trial per quantum")
		}
	}
	if options.fanout < 0 || options.fanout > 100000 {
		return errors.New("-fanout must be between 0 and 100000")
	}
	if options.checkpointKiB < 0 || options.wall < 0 || options.wall >= timeout {
		return errors.New("checkpoint budget and wall duration must be nonnegative, with -wall below -timeout")
	}
	if op != "campaign" && (options.fresh || options.fanout != 0 || options.report != "" || options.ids || options.wall != 0 || options.checkpointKiB != 0 || options.policy != "" && options.policy != "fifo") {
		return errors.New("-fresh, -fanout, -policy, -checkpoint-kib, -wall, -report and -ids apply to campaigns only")
	}
	// Send an explicit default. Older test executables would otherwise
	// silently select FIFO or mixed when given an empty policy.
	if op == "campaign" && options.policy == "" {
		options.policy = "auto"
	}
	switch options.policy {
	case "", "auto", "fifo", "uniform", "coverage", "hints", "ucb", "mixed", "linucb":
	default:
		return fmt.Errorf("unknown policy %q", options.policy)
	}
	binary, err = filepath.Abs(binary)
	if err != nil {
		return err
	}
	result := testResult{IDs: []string{}, pattern: pattern}
	if op == "campaign" && !options.fresh && (options.policy == "auto" || options.policy == "linucb") {
		// Hash once per suite. The controller checks its own mapped binary
		// again before using or returning any training data.
		f, err := os.Open(binary)
		if err != nil {
			return err
		}
		h := sha256.New()
		_, err = io.Copy(h, f)
		if err = errors.Join(err, f.Close()); err != nil {
			return err
		}
		options.build = fmt.Sprintf("%x", h.Sum(nil))
	}
	if op == "campaign" || op == "record" {
		names, err := listTests(binary, pattern, seed, timeout, options.policy)
		if err != nil {
			return err
		}
		if op == "campaign" || len(names) != 1 {
			return options.runSuite(s, op, binary, input, seed, budget, timeout, names, pattern)
		}
		result.Test = names[0]
	}
	if err := options.runTest(s, op, binary, input, seed, budget, timeout, &result); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result.IDs)
}

type testResult struct {
	pattern  string
	Test     string
	IDs      []string
	Stats    json.RawMessage `json:",omitempty"`
	Error    string          `json:",omitempty"`
	TimedOut bool            `json:",omitempty"`
}

func (options campaignOptions) runTest(s *bugs.Store, op, binary, input string, seed uint64, budget int, timeout time.Duration, result *testResult) error {
	test := result.Test
	pattern := result.pattern
	dir, err := os.MkdirTemp("", "pont-campaign-*")
	if err != nil {
		return err
	}
	// Retain the spool on error so completed findings can be recovered.
	success := false
	defer func() {
		if success {
			os.RemoveAll(dir)
		} else {
			fmt.Fprintln(os.Stderr, "retained campaign files in", dir)
		}
	}()
	parent := ""
	explicit := ""
	if op == "replay" || op == "reduce" {
		var b []byte
		if len(input) == 64 {
			r, e := s.Get(input)
			if e != nil && !errors.Is(e, os.ErrNotExist) {
				return e
			}
			if e == nil {
				parent = input
				b = r.Archive
				seed = r.Seed
			}
		}
		if b == nil {
			b, err = explore.ReadFinding(input)
			if err != nil {
				return err
			}
		}
		var a explore.Archive
		if err = a.Inspect(b); err != nil {
			return err
		}
		test = a.Test
		if test == "" {
			// Legacy archives were written by explicit workloads and do
			// not identify their parent. Require one literal test name.
			test = strings.TrimSuffix(strings.TrimPrefix(pattern, "^"), "$")
			if !validTest.MatchString(test) {
				return errors.New("archive predates test discovery, supply -run with its test name")
			}
		} else if pattern != "" {
			names, err := listTests(binary, pattern, a.Seed, timeout, "")
			if err != nil {
				return err
			}
			if !slices.Contains(names, test) || strings.Contains(pattern, "/") && pattern != a.Run {
				return fmt.Errorf("-run %q conflicts with archive for %s", pattern, test)
			}
		}
		pattern = a.Run
		if a.Setup != "go-test-v1/"+test {
			explicit = "1"
		}
		seed = a.Seed
		if err = os.WriteFile(dir+"/input", b, 0600); err != nil {
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	// Top-level selection is already resolved. Keep a slash-separated
	// pattern intact for testing's own subtest matcher and for replay.
	if !strings.Contains(pattern, "/") {
		pattern = ""
	}
	scope := ""
	if options.build != "" {
		scope = fmt.Sprintf("%s:%s:%q:%q", options.build, options.policy, test, pattern)
		data, err := s.Learning(scope)
		if err != nil {
			return fmt.Errorf("load learning history (use -fresh to bypass): %w", err)
		}
		if data != nil {
			if err := os.WriteFile(dir+"/training.in", data, 0600); err != nil {
				return err
			}
		}
	}
	filter := pattern
	if filter == "" {
		filter = "^" + regexp.QuoteMeta(test) + "$"
	}
	cmd := exec.CommandContext(ctx, binary, "-test.run="+filter, "-test.timeout="+timeout.String())
	cmd.Dir = dir
	wall := ""
	if options.wall > 0 {
		wall = options.wall.String()
	}
	cmd.Env = append(os.Environ(),
		"PONT_TRACE_CHUNKS=1",
		"PONT_LEARNING_BUILD="+options.build,
		"PONT_TEST="+test, "PONT_RUN="+pattern, "PONT_EXPLICIT="+explicit, "PONT_LIST_TESTS=0",
		"PONT_CONTROL_DIR="+dir, "PONT_TRIALS="+strconv.Itoa(budget),
		"PONT_OPERATION="+op, "GO_DSIM_SEED="+strconv.FormatUint(seed, 10),
		"PONT_FANOUT="+strconv.Itoa(options.fanout), "PONT_POLICY="+options.policy, "PONT_CHECKPOINT_KIB="+strconv.FormatInt(options.checkpointKiB, 10),
		"PONT_QUANTUM="+strconv.Itoa(options.quantum), "PONT_QUANTA="+options.quanta, "PONT_CAMPAIGN_WALL="+wall)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stderr
	runErr := cmd.Run()
	files, err := filepath.Glob(dir + "/bug-*")
	if err != nil {
		return err
	}
	for _, path := range files {
		if filepath.Ext(path) == ".tmp" {
			continue
		}
		b, err := explore.ReadFinding(path)
		if err != nil {
			return err
		}
		id, err := s.Save(b, parent)
		if err != nil {
			return err
		}
		result.IDs = append(result.IDs, id)
	}
	if runErr != nil {
		return errors.Join(ctx.Err(), runErr)
	}
	if _, err = os.Stat(dir + "/done"); err != nil {
		return errors.New("test did not complete exploration: rebuild the test binary with the current Pont go test -c")
	}
	if op == "record" {
		b, err := os.ReadFile(dir + "/record")
		if err != nil {
			return err
		}
		if err = writeOutput(input, b); err != nil {
			return err
		}
	}
	if op == "campaign" {
		stats, err := os.ReadFile(dir + "/stats")
		if err != nil {
			return err
		}
		if !json.Valid(stats) {
			return errors.New("invalid campaign report")
		}
		// An older workload would silently ignore PONT_QUANTA.
		if quanta, _ := explore.ParseQuanta(options.quanta); len(quanta) > 0 {
			var report struct{ Quanta []struct{ Quantum uint32 } }
			if json.Unmarshal(stats, &report) != nil || len(report.Quanta) != len(quanta) {
				return errors.New("missing quantum statistics: rebuild the workload with this version of Pont")
			}
			for i, q := range quanta {
				if report.Quanta[i].Quantum != q {
					return errors.New("workload used different quanta than requested")
				}
			}
		}
		result.Stats = stats
		// The done marker and successful process exit must both precede
		// publication. Failed tests may still have yielded valid bug files.
		if scope != "" {
			data, err := os.ReadFile(dir + "/training.out")
			if err == nil {
				if err := s.SaveLearning(scope, data); err != nil {
					return err
				}
			} else if !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
	}
	success = true
	return nil
}

var validTest = regexp.MustCompile(`^Test[\p{L}\p{Nd}_]*$`)

func listTests(binary, pattern string, seed uint64, timeout time.Duration, policy string) ([]string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, binary, "-test.list=^Test", "-test.run="+pattern)
	cmd.Env = append(os.Environ(), "PONT_LIST_TESTS=1", "PONT_CONTROL_DIR=", "GO_DSIM_SEED="+strconv.FormatUint(seed, 10))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	_, body, found := strings.Cut(string(out), "PONT_TESTS_V1\n")
	body, trailer, done := strings.Cut(body, "PONT_TESTS_END\n")
	if !found || !done {
		return nil, errors.New("test binary lacks automatic exploration: rebuild it with the current Pont go test -c")
	}
	if body == "" {
		return nil, fmt.Errorf("no top-level tests match -run %q", pattern)
	}
	if (policy == "auto" || policy == "linucb") && !strings.HasPrefix(trailer, "PONT_AUTO_POLICY_V1\n") {
		return nil, fmt.Errorf("test binary lacks -policy %s: rebuild it with the current Pont go test -c or use -policy mixed", policy)
	}
	names := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	for _, name := range names {
		if !validTest.MatchString(name) {
			return nil, fmt.Errorf("unexpected test name %q", name)
		}
	}
	return names, nil
}

// Each test has a fresh process, checkpoint, spool and independent budget.
// Keep going after a harness error and return a nonzero status at the end.
func (options campaignOptions) runSuite(s *bugs.Store, op, binary, input string, seed uint64, budget int, timeout time.Duration, names []string, pattern string) error {
	if op == "record" {
		if err := os.Mkdir(input, 0700); err != nil {
			return fmt.Errorf("recording all tests requires a new directory: %w", err)
		}
	}
	var results []testResult
	ids := []string{}
	var failures []error
	for i, name := range names {
		if len(names) > 1 {
			fmt.Fprintf(os.Stderr, "[%d/%d] %s\n", i+1, len(names), name)
		}
		path := input
		if op == "record" {
			path = filepath.Join(input, name+".pont")
		}
		r := testResult{Test: name, IDs: []string{}, pattern: pattern}
		if err := options.runTest(s, op, binary, path, seed, budget, timeout, &r); err != nil {
			r.Error = err.Error()
			r.TimedOut = errors.Is(err, context.DeadlineExceeded)
			failures = append(failures, fmt.Errorf("%s: %w", name, err))
		}
		ids = append(ids, r.IDs...)
		results = append(results, r)
	}
	if op == "campaign" {
		err := options.reportCampaign(results, ids)
		if len(failures) != 0 {
			// The summary already lists each incomplete test and its error.
			return errors.Join(err, errors.New("campaign incomplete"))
		}
		return err
	}
	fmt.Fprintf(os.Stderr, "%d tests, %d findings, %d runner errors\n", len(names), len(ids), len(failures))
	return errors.Join(json.NewEncoder(os.Stdout).Encode(ids), errors.Join(failures...))
}

// Publish the complete artifact atomically. A failed write must leave the
// previous report or archive intact.
func writeOutput(path string, data []byte) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dst-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
