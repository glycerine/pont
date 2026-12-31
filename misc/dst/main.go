// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

// Command dst explores Pont test schedules and manages the local bug corpus.
package main

import (
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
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

func run() (err error) {
	db := flag.String("db", "pont-bugs", "YogaDB corpus directory")
	binary := flag.String("bin", "", "workload test executable")
	runPattern := flag.String("run", "", "go test -run regexp (default all for campaign and record, archived test for replay and reduce)")
	seed := flag.Uint64("seed", 42, "workload seed")
	budget := flag.Int("trials", 64, "trial budget per test")
	timeout := flag.Duration("timeout", time.Minute, "deadline per test")
	var options campaignOptions
	flag.StringVar(&options.inputs, "resume-key", "", "identity of external workload inputs for -resume")
	flag.IntVar(&options.workers, "workers", 1, "concurrent trial processes per campaign test (1 to 64)")
	flag.IntVar(&options.jobs, "jobs", 1, "concurrent test processes for campaign (1 to 256)")
	flag.StringVar(&options.resume, "resume", "", "campaign journal directory to create or resume")
	flag.BoolVar(&options.fresh, "fresh", false, "run a campaign without reading or updating saved learning")
	flag.IntVar(&options.quantum, "quantum", 0, "compiler polls per worker dispatch for record or campaign (zero uses workload default)")
	flag.StringVar(&options.quanta, "quanta", "", "campaign dispatch budgets: auto or 2 to 16 comma-separated poll counts")
	flag.IntVar(&options.maxSqueeze, "max-squeeze", 1, "maximum duration of one squeeze in contested decisions (1 to 32)")
	flag.StringVar(&options.rotation, "rotation", "", "automatic strategy rotation with -quanta: full or short")
	flag.IntVar(&options.fanout, "fanout", 0, "maximum candidates per trial, sampled across the trace (zero uses queue capacity)")
	flag.StringVar(&options.policy, "policy", "", "campaign allocation: auto (default), fifo, uniform, coverage, hints, ucb, mixed or linucb")
	flag.Int64Var(&options.checkpointKiB, "checkpoint-kib", 0, "maximum retained checkpoint private dirty KiB (zero uses the initial checkpoint only)")
	flag.DurationVar(&options.wall, "wall", 0, "campaign duration checked between trials or cooperative rounds (zero uses the whole workload timeout)")
	flag.StringVar(&options.report, "report", "", "campaign JSON report path (default "+defaultReport+")")
	flag.BoolVar(&options.ids, "ids", false, "print campaign finding IDs as JSON on stdout and the summary on stderr")
	flag.Parse()
	options.dbPath = *db
	if options.workers < 1 || options.workers > explore.MaxWorkers {
		return fmt.Errorf("-workers must be between 1 and %d", explore.MaxWorkers)
	}
	if options.jobs < 1 || options.jobs > 256 {
		return errors.New("-jobs must be between 1 and 256")
	}
	if options.maxSqueeze < 1 {
		return errors.New("-max-squeeze must be between 1 and 32")
	}
	args := flag.Args()
	if len(args) == 0 {
		return errors.New("usage: dst [flags] campaign | record FILE | replay ID_OR_FILE | reduce ID_OR_FILE | list | save FILE | inspect ID | export ID FILE | archive ID FILE")
	}
	s, err := bugs.Open(*db)
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, s.Close()) }()
	switch {
	case args[0] == "campaign" && len(args) == 1:
		return options.runWorkload(s, args[0], *binary, *runPattern, "", *seed, *budget, *timeout)
	case (args[0] == "record" || args[0] == "replay" || args[0] == "reduce") && len(args) == 2:
		return options.runWorkload(s, args[0], *binary, *runPattern, args[1], *seed, *budget, *timeout)
	case args[0] == "list" && len(args) == 1:
		ids, err := s.IDs()
		if err != nil {
			return err
		}
		return json.NewEncoder(os.Stdout).Encode(ids)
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
	case args[0] == "inspect" && len(args) == 2:
		r, err := s.Get(args[1])
		if err != nil {
			return err
		}
		r.Archive = nil
		return json.NewEncoder(os.Stdout).Encode(r)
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
