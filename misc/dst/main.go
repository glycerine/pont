// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

// Command dst explores Ogilvie test schedules and manages the local bug corpus.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"os/signal"
	"syscall"
	"testing/explore"
	"time"

	"github.com/glycerine/pont/dst/bugs"
)

func main() {
	if err := run(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
}

const defaultDB = "og-bugs"
const defaultJournal = "og-journal"

const usage = `Explore all tests until Ctrl-C, then repeat the command to resume from ` + defaultJournal + `
  dst -bin package.test campaign

Select tests or run a finite search
  dst -bin package.test -run 'TestElection' campaign
  dst -bin package.test -trials 100 campaign

Findings are saved in ` + defaultDB + `
  dst list          Group by failure signature, setup and executable
  dst list ID       Print the IDs in one group as JSON
  dst -ids list     Print all IDs as JSON
  dst inspect ID
  dst -bin package.test replay ID`

func run() (err error) {
	flag.Usage = func() {
		fmt.Fprintln(flag.CommandLine.Output(), usage+"\n\nRun dst help for all commands and optional settings.")
	}
	db := flag.String("db", defaultDB, "YogaDB corpus directory")
	binary := flag.String("bin", "", "workload test executable")
	runPattern := flag.String("run", "", "go test -run regexp (default all for campaign and record, archived test for replay and reduce)")
	seed := flag.Uint64("seed", 42, "workload seed")
	budget := flag.Int("trials", 0, "stop after one pass with up to N attempts per test (default continuous, 64 for reduce)")
	timeout := flag.Duration("timeout", 0, "hard deadline per test per pass (zero disables it)")
	var options campaignOptions
	flag.StringVar(&options.inputs, "resume-key", "", "identity of external workload inputs for -resume")
	flag.IntVar(&options.workers, "workers", 0, "concurrent trials per test (default available CPUs shared across jobs, up to 64)")
	flag.IntVar(&options.jobs, "jobs", 1, "concurrent test processes for campaign (1 to 256)")
	flag.StringVar(&options.resume, "resume", defaultJournal, "campaign journal directory to create or resume")
	flag.BoolVar(&options.fresh, "fresh", false, "run a campaign without reading or updating saved learning")
	flag.IntVar(&options.quantum, "quantum", 0, "compiler polls per worker dispatch for record or campaign (zero uses workload default)")
	flag.StringVar(&options.quanta, "quanta", "", "campaign dispatch budgets: auto or 2 to 16 comma-separated poll counts")
	flag.IntVar(&options.maxSqueeze, "max-squeeze", 1, "maximum duration of one squeeze in contested decisions (1 to 32)")
	flag.StringVar(&options.rotation, "rotation", "", "automatic strategy rotation with -quanta: full or short")
	flag.IntVar(&options.fanout, "fanout", 0, "maximum candidates per trial, sampled across the trace (zero uses queue capacity)")
	flag.StringVar(&options.policy, "policy", "", "campaign allocation: auto (default), fifo, uniform, coverage, hints, ucb, mixed or linucb")
	flag.Int64Var(&options.checkpointKiB, "checkpoint-kib", 0, "total retained checkpoint budget per test in KiB (default automatic, zero disables retention)")
	flag.DurationVar(&options.wall, "wall", 0, "run one pass with a soft time limit per test, checked between rounds")
	flag.StringVar(&options.report, "report", "", "campaign JSON report path (default "+defaultReport+")")
	flag.BoolVar(&options.ids, "ids", false, "print finding IDs as JSON (list or each campaign pass), status on stderr")
	flag.Parse()
	set := make(map[string]bool)
	flag.Visit(func(f *flag.Flag) { set[f.Name] = true })
	options.dbPath = *db
	if set["workers"] && (options.workers < 1 || options.workers > explore.MaxWorkers) {
		return fmt.Errorf("-workers must be between 1 and %d", explore.MaxWorkers)
	}
	if options.jobs < 1 || options.jobs > 256 {
		return errors.New("-jobs must be between 1 and 256")
	}
	if options.maxSqueeze < 1 {
		return errors.New("-max-squeeze must be between 1 and 32")
	}
	args := flag.Args()
	if len(args) == 1 && args[0] == "help" {
		flag.CommandLine.SetOutput(os.Stdout)
		fmt.Println(usage)
		fmt.Println("\nCommands\n  campaign | record FILE | replay ID_OR_FILE | reduce ID_OR_FILE\n  list [ID] | save FILE | inspect ID | export ID FILE | archive ID FILE\n\nOptional settings")
		flag.PrintDefaults()
		return nil
	}
	if len(args) == 0 {
		return errors.New("usage: dst -bin package.test campaign (use dst help for all commands)")
	}
	if options.ids && args[0] != "campaign" && args[0] != "list" {
		return errors.New("-ids requires campaign or list")
	}
	if !set["trials"] {
		*budget = 64 // reduction budget, also required by the control protocol
	}
	if args[0] != "campaign" && !set["resume"] {
		options.resume = ""
	}
	if args[0] == "campaign" {
		if options.resume == "" {
			return errors.New("-resume requires a journal directory")
		}
		options.autoWorkers = !set["workers"]
		options.autoCheckpoints = !set["checkpoint-kib"]
		if !set["trials"] && options.wall > 0 {
			*budget = 100000
		} else if !set["trials"] && options.wall == 0 {
			*budget = 4096
			options.wall = 30 * time.Second
			if *timeout > 0 {
				options.wall = *timeout / 2
			}
			options.continuous = true
		}
	}
	if options.continuous || *timeout > 0 {
		ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
		defer stop()
		options.ctx = ctx
	}
	s, err := bugs.Open(*db)
	if err != nil {
		if errors.Is(err, syscall.EAGAIN) {
			if args[0] == "list" || args[0] == "inspect" {
				if e := remoteQuery(os.Stdout, *db, args, options.ids); e == nil {
					return nil
				} else {
					return fmt.Errorf("YogaDB lock on %q; live query: %w", *db, e)
				}
			}
			return fmt.Errorf("cannot open %q (another process may hold the YogaDB lock): %w", *db, err)
		}
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	switch {
	case args[0] == "campaign" && len(args) == 1:
		stop, e := serveQueries(*db, s)
		if e != nil {
			fmt.Fprintf(os.Stderr, "live finding queries unavailable: %v\n", e)
		} else {
			defer stop()
		}
		return options.runWorkload(s, args[0], *binary, *runPattern, "", *seed, *budget, *timeout)
	case args[0] == "list" || args[0] == "inspect":
		return findingQuery(os.Stdout, s, args, options.ids)
	case (args[0] == "record" || args[0] == "replay" || args[0] == "reduce") && len(args) == 2:
		return options.runWorkload(s, args[0], *binary, *runPattern, args[1], *seed, *budget, *timeout)
	case args[0] == "save" && len(args) == 2:
		b, err := explore.ReadFinding(args[1])
		if err != nil {
			return err
		}
		id, err := s.Save(b, "")
		if err == nil {
			fmt.Println(id)
		}
		return err
	case (args[0] == "archive" || args[0] == "export") && len(args) == 3:
		var b []byte
		if args[0] == "export" {
			b, err = s.Binary(args[1])
		} else {
			var r bugs.Record
			r, err = s.Get(args[1])
			b = r.Archive
		}
		if err != nil {
			return err
		}
		return writeOutput(args[2], b)
	}
	return errors.New("unknown command or wrong argument count")
}

// Both local reads and the live RPC use the same read-only command set.
func findingQuery(w io.Writer, s *bugs.Store, args []string, ids bool) error {
	switch {
	case len(args) == 1 && args[0] == "list":
		if ids {
			return listIDs(w, s, "")
		}
		return listFindings(w, s)
	case len(args) == 2 && args[0] == "list":
		if args[1] == "" {
			return errors.New("supply a finding ID to list its group")
		}
		return listIDs(w, s, args[1])
	case len(args) == 2 && args[0] == "inspect":
		r, err := s.Get(args[1])
		if err != nil {
			return err
		}
		r.Archive = nil
		return json.NewEncoder(w).Encode(r)
	}
	return errors.New("expected list [ID] or inspect ID")
}
