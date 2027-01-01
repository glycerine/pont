// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/dst/bugs"
)

type campaignOptions struct {
	ctx             context.Context
	continuous      bool
	autoWorkers     bool
	jobs, workers   int
	resume, inputs  string
	dbPath          string
	journal         *batchJournal
	quantum         int
	quanta          string
	fanout          int
	maxSqueeze      int
	rotation        string
	policy, report  string
	ids             bool
	fresh           bool
	build           string
	checkpointKiB   int64
	autoCheckpoints bool
	wall            time.Duration
}

func (options campaignOptions) runWorkload(s *bugs.Store, op, binary, pattern, input string, seed uint64, budget int, timeout time.Duration) error {
	if options.inputs != "" && options.resume == "" {
		return errors.New("-resume-key requires -resume")
	}
	if options.jobs == 0 {
		options.jobs = 1
	}
	if options.jobs < 1 || options.jobs > 256 {
		return errors.New("-jobs must be between 1 and 256")
	}
	if options.workers == 0 {
		options.workers = 1
	}
	if options.workers < 1 || options.workers > explore.MaxWorkers {
		return fmt.Errorf("-workers must be between 1 and %d", explore.MaxWorkers)
	}
	if options.jobs*options.workers > 256 {
		return errors.New("-jobs times -workers must not exceed 256")
	}
	if op != "campaign" && (options.jobs > 1 || options.workers > 1 || options.resume != "") {
		return errors.New("-jobs, -workers and -resume apply to campaigns only")
	}
	if binary == "" {
		return errors.New("supply -bin with a test executable built with Ogilvie")
	}
	if budget < 1 || budget > 100000 {
		return errors.New("-trials must be between 1 and 100000")
	}
	if timeout < 0 {
		return errors.New("-timeout must be nonnegative")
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
	if options.maxSqueeze == 0 {
		options.maxSqueeze = 1
	}
	if options.maxSqueeze < 1 || options.maxSqueeze > 32 {
		return errors.New("-max-squeeze must be between 1 and 32")
	}
	if op != "campaign" && options.maxSqueeze != 1 {
		return errors.New("-max-squeeze applies to campaigns only")
	}
	if options.rotation != "" && (len(quanta) < 2 || options.policy != "" && options.policy != "auto" || options.rotation != "full" && options.rotation != "short") {
		return errors.New("-rotation must be full or short with -policy auto and -quanta")
	}
	if options.fanout < 0 || options.fanout > 100000 {
		return errors.New("-fanout must be between 0 and 100000")
	}
	if options.checkpointKiB < 0 || options.wall < 0 || timeout > 0 && options.wall >= timeout {
		return errors.New("checkpoint budget and wall duration must be nonnegative, with -wall below any positive -timeout")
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
		sum, err := fileDigest(binary)
		if err != nil {
			return err
		}
		options.build = fmt.Sprintf("%x", sum)
	}
	if op == "campaign" || op == "record" {
		names, err := options.listTests(binary, pattern, seed, timeout)
		if err != nil {
			if options.stopping() && errors.Is(err, context.Canceled) {
				return nil
			}
			return err
		}
		if op == "campaign" || len(names) != 1 {
			return options.runSuite(s, op, binary, input, seed, budget, timeout, names, pattern)
		}
		result.Test = names[0]
	}
	done := make(chan completion, 1)
	options.startTest(s, op, binary, input, seed, budget, timeout, &result, done)
	if err := (<-done).finish(); err != nil {
		return err
	}
	return json.NewEncoder(os.Stdout).Encode(result.IDs)
}

type testResult struct {
	trials   int
	pattern  string
	Test     string
	IDs      []string
	Stats    json.RawMessage `json:",omitempty"`
	Error    string          `json:",omitempty"`
	TimedOut bool            `json:",omitempty"`
	Stopped  bool            `json:",omitempty"`
}

// Only the coordinator touches YogaDB, the journal or test results.
// A waiter owns each running command until it hands back its completion.
type completion struct {
	result *testResult
	finish func() error
}

func (options campaignOptions) startTest(s *bugs.Store, op, binary, input string, seed uint64, budget int, timeout time.Duration, result *testResult, done chan<- completion) {
	if err := options.launch(s, op, binary, input, seed, budget, timeout, result, done); err != nil {
		done <- completion{result, func() error { return err }}
	}
}

// Isolate a continuous visit from terminal Ctrl-C, and a timed visit
// from other tests so an explicit deadline can stop just that group.
// Without either option finite commands inherit normal shell job control.
func (o campaignOptions) command(timeout time.Duration, binary, dir string, args ...string) (*exec.Cmd, context.Context, context.CancelFunc) {
	parent := o.ctx
	if parent == nil {
		parent = context.Background()
	}
	var ctx context.Context
	var cancel context.CancelFunc
	if timeout > 0 {
		ctx, cancel = context.WithTimeout(parent, timeout)
	} else {
		ctx, cancel = context.WithCancel(parent)
	}
	cmd := exec.CommandContext(ctx, binary, args...)
	cmd.Dir = dir
	if o.continuous || timeout > 0 {
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			if err := cmd.Process.Signal(syscall.Signal(0)); err != nil {
				return err
			}
			// A terminal interrupt is an explicit request to abandon the
			// visit, even if a worker is blocked or stopped. Signal the
			// entire private group so descendants cannot keep pipes open.
			return syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
		}
	}
	return cmd, ctx, cancel
}

func (options campaignOptions) launch(s *bugs.Store, op, binary, input string, seed uint64, budget int, timeout time.Duration, result *testResult, done chan<- completion) error {
	test := result.Test
	pattern := result.pattern
	dir, err := os.MkdirTemp("", "pont-campaign-*")
	if err != nil {
		return err
	}
	// Retain the spool on error so completed findings can be recovered.
	started := false
	defer func() {
		if !started {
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
			names, err := options.listTests(binary, pattern, a.Seed, timeout)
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
	// The runner owns any requested deadline. Disable the test harness
	// alarm so it cannot race the runner or turn a timeout into a panic.
	cmd, ctx, cancel := options.command(timeout, binary, dir, "-test.run="+filter, "-test.timeout=0")
	wall := ""
	if options.wall > 0 {
		wall = options.wall.String()
	}
	if options.autoCheckpoints {
		options.checkpointKiB = checkpointBudget(options.jobs, os.ReadFile)
	}
	cmd.Env = append(os.Environ(),
		"PONT_CONTINUOUS="+strconv.FormatBool(options.continuous),
		"PONT_TRACE_CHUNKS=1", "PONT_WORKERS="+strconv.Itoa(options.workers),
		"PONT_MAX_SQUEEZE="+strconv.Itoa(options.maxSqueeze), "PONT_ROTATION="+options.rotation,
		"PONT_LEARNING_BUILD="+options.build,
		"PONT_TEST="+test, "PONT_RUN="+pattern, "PONT_EXPLICIT="+explicit, "PONT_LIST_TESTS=0",
		"PONT_CONTROL_DIR="+dir, "PONT_TRIALS="+strconv.Itoa(budget),
		"PONT_OPERATION="+op, "GO_DSIM_SEED="+strconv.FormatUint(seed, 10),
		"PONT_FANOUT="+strconv.Itoa(options.fanout), "PONT_POLICY="+options.policy, "PONT_CHECKPOINT_KIB="+strconv.FormatInt(options.checkpointKiB, 10),
		"PONT_QUANTUM="+strconv.Itoa(options.quantum), "PONT_QUANTA="+options.quanta, "PONT_CAMPAIGN_WALL="+wall)
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stderr
	var diagnostic diagnosticTail
	if options.continuous {
		cmd.Stderr, cmd.Stdout = &diagnostic, &diagnostic
	}
	if err := cmd.Start(); err != nil {
		cancel()
		if options.stopping() && errors.Is(err, context.Canceled) {
			started = true
			os.RemoveAll(dir)
		}
		return err
	}
	started = true
	go func() {
		runErr := cmd.Wait()
		if options.continuous && ctx.Err() == context.Canceled {
			// CommandContext reports cancellation even for a clean stop.
			// A forced stop can still leave published findings to import.
			if cmd.ProcessState != nil && cmd.ProcessState.Success() {
				runErr = nil
			} else if cmd.ProcessState != nil && cmd.ProcessState.Sys().(syscall.WaitStatus).Signal() == syscall.SIGKILL {
				runErr = context.Canceled
			}
		} else if runErr != nil {
			runErr = errors.Join(ctx.Err(), runErr)
		}
		cancel()
		done <- completion{result, func() error {
			err := options.collect(s, op, dir, input, parent, scope, seed, result, runErr)
			if err == nil || options.continuous && (errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded)) {
				os.RemoveAll(dir)
			} else {
				if len(diagnostic) > 0 {
					fmt.Fprintln(os.Stderr, string(diagnostic))
				}
				fmt.Fprintln(os.Stderr, "retained campaign files in", dir)
			}
			return err
		}}
	}()
	return nil
}

func (options campaignOptions) collect(s *bugs.Store, op, dir, input, parent, scope string, seedForReport uint64, result *testResult, runErr error) error {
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
		// A long-running baseline may still have completed siblings.
		// Their count is for progress only, never a successful visit.
		if options.continuous && errors.Is(runErr, context.Canceled) {
			if raw, err := os.ReadFile(dir + "/completed"); err == nil {
				if n, err := strconv.Atoi(string(raw)); err == nil && n > 0 && n <= 100000 {
					result.trials = n
				}
			}
		}
		return runErr
	}
	if _, err = os.Stat(dir + "/done"); err != nil {
		return errors.New("test did not complete exploration: rebuild the test binary with Ogilvie's go test -c")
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
		var identity struct {
			Trials, Workers, PeakInFlight, Rounds int
			Stopped                               bool
			Seed                                  uint64
			Policy                                string
		}
		if json.Unmarshal(stats, &identity) != nil || identity.Trials < 1 {
			return errors.New("invalid campaign report")
		}
		if options.workers > 1 && (identity.Workers != options.workers || identity.PeakInFlight < 1 || identity.PeakInFlight > options.workers || identity.Rounds < 1 || identity.Rounds > identity.Trials) {
			return errors.New("workload did not confirm cooperative exploration")
		}
		// Legacy reports omit the policy and can use a workload-specific
		// seed. Only journal results that match the batch identity.
		if options.journal != nil && (identity.Seed != seedForReport || identity.Policy != options.policy) {
			return errors.New("batch requires matching workload seed and policy in campaign report")
		}
		// An older workload would silently ignore PONT_QUANTA.
		if quanta, _ := explore.ParseQuanta(options.quanta); len(quanta) > 0 {
			var report struct{ Quanta []struct{ Quantum uint32 } }
			if json.Unmarshal(stats, &report) != nil || len(report.Quanta) != len(quanta) {
				return errors.New("missing quantum statistics: rebuild the workload with this version of Ogilvie")
			}
			for i, q := range quanta {
				if report.Quanta[i].Quantum != q {
					return errors.New("workload used different quanta than requested")
				}
			}
		}
		if options.maxSqueeze > 1 || options.rotation != "" {
			var applied struct {
				MaxSqueeze int
				Rotation   string
			}
			if json.Unmarshal(stats, &applied) != nil || applied.MaxSqueeze != options.maxSqueeze || options.rotation != "" && applied.Rotation != options.rotation {
				return errors.New("workload did not apply scheduling options: rebuild the test executable with Ogilvie")
			}
		}
		result.Stats = stats
		result.trials = identity.Trials
		if identity.Stopped && options.journal != nil {
			// A resumable test must rerun this seed. Do not mark it done
			// or credit its partial training a second time on restart.
			return nil
		}
		// The done marker and successful process exit must both precede
		// publication. Failed tests may still have yielded valid bug files.
		var update []byte
		if scope != "" {
			update, err = os.ReadFile(dir + "/training.out")
			if err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		return options.journal.commit(s, *result, scope, update)
	}
	return nil
}

var validTest = regexp.MustCompile(`^Test[\p{L}\p{Nd}_]*$`)

func (options *campaignOptions) listTests(binary, pattern string, seed uint64, timeout time.Duration) ([]string, error) {
	cmd, ctx, cancel := options.command(timeout, binary, "", "-test.list=^Test", "-test.run="+pattern, "-test.timeout=0")
	defer cancel()
	cmd.Env = append(os.Environ(), "PONT_LIST_TESTS=1", "PONT_CONTROL_DIR=", "GO_DSIM_SEED="+strconv.FormatUint(seed, 10))
	cmd.Stderr = os.Stderr
	out, err := cmd.Output()
	if err != nil {
		return nil, errors.Join(ctx.Err(), err)
	}
	_, body, found := strings.Cut(string(out), "PONT_TESTS_V1\n")
	body, trailer, done := strings.Cut(body, "PONT_TESTS_END\n")
	if !found || !done {
		return nil, errors.New("test binary lacks automatic exploration: rebuild it with Ogilvie's go test -c")
	}
	if body == "" {
		return nil, fmt.Errorf("no top-level tests match -run %q", pattern)
	}
	if (options.policy == "auto" || options.policy == "linucb") && !strings.HasPrefix(trailer, "PONT_AUTO_POLICY_V1\n") {
		return nil, fmt.Errorf("test binary lacks -policy %s: rebuild it with Ogilvie's go test -c", options.policy)
	}
	names := strings.Split(strings.TrimSuffix(body, "\n"), "\n")
	options.jobs = min(options.jobs, len(names))
	if options.autoWorkers {
		options.workers = availableWorkers(options.jobs)
		if options.resume != "" {
			if err := options.resumeWidth(); err != nil {
				return nil, err
			}
		}
	}
	if options.workers > 1 && !strings.Contains(trailer, "\nPONT_WORKERS_V1\n") {
		return nil, errors.New("test binary lacks -workers: rebuild it with Ogilvie's go test -c")
	}
	if options.workers > 1 && (options.autoCheckpoints || options.checkpointKiB > 0) && !strings.Contains(trailer, "\nPONT_POOL_PROMOTION_V1\n") {
		return nil, errors.New("test binary lacks parallel promotion: rebuild it with Ogilvie's go test -c")
	}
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
	if options.resume != "" {
		j, err := options.openBatch(binary, pattern, seed, budget, timeout, names)
		if err != nil {
			return err
		}
		defer j.close()
		options.journal = j
	}
	if options.continuous {
		return options.runContinuously(s, binary, seed, budget, timeout, names, pattern)
	}
	return options.runPass(s, op, binary, input, seed, budget, timeout, names, pattern, nil)
}

func (options campaignOptions) runPass(s *bugs.Store, op, binary, input string, seed uint64, budget int, timeout time.Duration, names []string, pattern string, progress *campaignProgress) error {
	results := make([]testResult, len(names))
	seen := map[string]bool{}
	var pending []int
	for i, name := range names {
		if seen[name] {
			return fmt.Errorf("duplicate test %q", name)
		}
		seen[name] = true
		results[i] = testResult{Test: name, IDs: []string{}, pattern: pattern}
		ok, err := options.journal.restore(s, &results[i])
		if err != nil {
			return err
		}
		if !ok {
			pending = append(pending, i)
		}
	}
	done := make(chan completion, options.jobs)
	active := 0
	var failures []error
	for active != 0 || len(pending) > 0 {
		for active < options.jobs && len(pending) > 0 && !options.stopping() {
			i := pending[0]
			pending = pending[1:]
			name := names[i]
			if len(names) > 1 && progress == nil {
				fmt.Fprintf(os.Stderr, "[%d/%d] %s\n", i+1, len(names), name)
			}
			path := input
			if op == "record" {
				path = filepath.Join(input, name+".pont")
			}
			options.startTest(s, op, binary, path, seed, budget, timeout, &results[i], done)
			active++
		}
		if active == 0 {
			break
		}
		job := <-done
		active--
		err := job.finish()
		job.result.TimedOut = errors.Is(err, context.DeadlineExceeded)
		if progress != nil {
			progress.completed(job.result, seed)
		}
		if err != nil {
			if options.stopping() && errors.Is(err, context.Canceled) {
				job.result.Stopped = true
				continue
			}
			job.result.Error = err.Error()
			if progress != nil && job.result.TimedOut {
				fmt.Fprintf(os.Stderr, "%s timed out at seed %d, moving on\n", job.result.Test, seed)
				continue
			}
			failures = append(failures, err)
		}
	}
	if progress == nil && options.stopping() {
		return errors.Join(options.ctx.Err(), errors.Join(failures...))
	}
	ids := []string{}
	for _, r := range results {
		ids = append(ids, r.IDs...)
	}
	if op == "campaign" {
		if progress != nil {
			for _, i := range pending {
				results[i].Stopped = true
			}
			return errors.Join(options.publishPass(results, ids), errors.Join(failures...))
		}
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
	return atomicOutput(path, data, false)
}

func atomicOutput(path string, data []byte, durable bool) error {
	f, err := os.CreateTemp(filepath.Dir(path), ".dst-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, err = f.Write(data)
	if err == nil && durable {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
