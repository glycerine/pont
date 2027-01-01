// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
)

const defaultReport = "dst.out.json"

// Keep single-test statistics at the top level for existing consumers.
// UseNumber preserves large seeds and counters when adding the finding IDs.
func campaignJSON(results []testResult) ([]byte, error) {
	if len(results) != 1 {
		return json.Marshal(results)
	}
	r := results[0]
	if r.Error != "" || r.Stopped {
		return json.Marshal(r)
	}
	var stats map[string]any
	dec := json.NewDecoder(bytes.NewReader(r.Stats))
	dec.UseNumber()
	if err := dec.Decode(&stats); err != nil {
		return nil, err
	}
	if stats == nil {
		return nil, errors.New("missing campaign statistics")
	}
	stats["Test"], stats["IDs"] = r.Test, r.IDs
	return json.Marshal(stats)
}

func (options campaignOptions) reportCampaign(results []testResult, ids []string) error {
	path := options.report
	if path == "" {
		path = defaultReport
	}
	summary, err := campaignSummary(results)
	if err != nil {
		return err
	}
	out := os.Stdout
	if options.ids {
		out = os.Stderr
	}
	data, err := campaignJSON(results)
	if err == nil {
		err = writeOutput(path, append(data, '\n'))
	}
	if err != nil {
		err = fmt.Errorf("write campaign report %q: %w", path, err)
	} else {
		summary += "\nJSON report: " + path + "\n"
	}
	_, printErr := fmt.Fprint(out, summary)
	if options.ids {
		printErr = errors.Join(printErr, json.NewEncoder(os.Stdout).Encode(ids))
	}
	return errors.Join(err, printErr)
}

func formatCount(value uint64) string {
	n := strconv.FormatUint(value, 10)
	for i := len(n) - 3; i > 0; i -= 3 {
		n = n[:i] + "," + n[i:]
	}
	return n
}

func campaignSummary(results []testResult) (string, error) {
	var completed, skipped, timeouts, findings int
	var trials, yields, combined, failures uint64
	var calls, injected, fires uint64
	var squeezed, swaps, workers, peak, early uint64
	var promotions, resumes, guided, advances, preserved, evicted uint64
	var probes, automatic, coverage, external uint64
	var maxBudget, maxUsed, retained, shared, delayed, fallback, replaced uint64
	haveSwaps := true
	allocations := make(map[string]uint64)
	var incomplete strings.Builder
	for _, r := range results {
		// A timed-out test may already have saved findings, even though
		// it could not publish its final statistics.
		findings += len(r.IDs)
		if r.Error != "" {
			if r.TimedOut {
				timeouts++
			}
			fmt.Fprintf(&incomplete, "  - %s: %s\n", r.Test, strings.Join(strings.Fields(r.Error), " "))
			continue
		}
		var s struct {
			Promotions, Resumes, GuidedPromotions, CheckpointAdvances, BudgetEvictions  uint64
			CheckpointProbes, AutomaticPromotions, CoveragePromotions, ExternalSkips    uint64
			CheckpointBudgetKiB, PeakRetainedKiB, PeakRetained, MultiCheckpointRounds   uint64
			ParentsPreserved, DiscoveriesDeferred, DiscoveryFallbacks, ProcessEvictions uint64
			Workers, PeakInFlight, EarlyBranches                                        uint64
			Trials, Skipped, ComputeYields, CombinedTrials, DistinctFailures            uint64
			SqueezedTrials                                                              uint64
			SchedulerSwaps                                                              *uint64
			BuggifyCalls, BuggifyTrials, BuggifyFires                                   uint64
			Policies                                                                    []struct {
				Name   string
				Trials uint64
			}
		}
		if err := json.Unmarshal(r.Stats, &s); err != nil {
			return "", fmt.Errorf("%s: invalid campaign statistics: %w", r.Test, err)
		}
		completed++
		if s.Skipped > 0 {
			skipped++
		}
		promotions += s.Promotions
		probes += s.CheckpointProbes
		automatic += s.AutomaticPromotions
		coverage += s.CoveragePromotions
		external += s.ExternalSkips
		maxBudget = max(maxBudget, s.CheckpointBudgetKiB)
		maxUsed = max(maxUsed, s.PeakRetainedKiB)
		retained = max(retained, s.PeakRetained)
		shared += s.MultiCheckpointRounds
		delayed += s.DiscoveriesDeferred
		fallback += s.DiscoveryFallbacks
		replaced += s.ProcessEvictions
		resumes += s.Resumes
		guided += s.GuidedPromotions
		advances += s.CheckpointAdvances
		preserved += s.ParentsPreserved
		evicted += s.BudgetEvictions
		workers = max(workers, s.Workers)
		peak = max(peak, s.PeakInFlight)
		early += s.EarlyBranches
		trials += s.Trials
		yields += s.ComputeYields
		combined += s.CombinedTrials
		if s.SchedulerSwaps != nil {
			swaps += *s.SchedulerSwaps
			squeezed += s.SqueezedTrials
		} else {
			haveSwaps = false
		}
		calls += s.BuggifyCalls
		injected += s.BuggifyTrials
		fires += s.BuggifyFires
		failures += s.DistinctFailures
		for _, p := range s.Policies {
			if p.Trials > 0 {
				allocations[p.Name] += p.Trials
			}
		}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "\n%-34s %15s\n", "Metric", "Result")
	fmt.Fprintln(&b, strings.Repeat("-", 50))
	row := func(name string, value uint64) {
		fmt.Fprintf(&b, "%-34s %15s\n", name, formatCount(value))
	}
	row("Tests selected", uint64(len(results)))
	row("Tests completed", uint64(completed))
	row("Tests skipped", uint64(skipped))
	row("Completed trials", trials)
	if workers > 1 {
		row("Worker limit per test", workers)
		row("Largest dispatch width per test", peak)
		if early > 0 {
			row("Branches from live baselines", early)
		}
	}
	if maxBudget > 0 {
		row("Peak checkpoint budget (KiB)", maxBudget)
		row("Peak retained per test (KiB)", maxUsed)
		row("Peak checkpoints per test", retained)
		row("Rounds using multiple checkpoints", shared)
		row("Discoveries checked later", delayed)
		if fallback > 0 {
			row("Unprobed discoveries expanded", fallback)
		}
		if replaced > 0 {
			row("Checkpoint process limit evictions", replaced)
		}
	}
	if probes > 0 {
		row("Checkpoint probes", probes)
		row("Automatic promotions", automatic)
		row("Compiler coverage promotions", coverage)
		if external != 0 {
			row("Checkpoints skipped for host I/O", external)
		}
	}
	if promotions+evicted > 0 {
		row("Checkpoints promoted", promotions)
		row("Guided promotions", guided)
		row("Checkpoint advances", advances)
		if preserved > 0 {
			row("Advances keeping the parent", preserved)
		}
		row("Trials resumed", resumes)
		row("Checkpoint budget evictions", evicted)
	}
	row("Compute yields", yields)
	if haveSwaps && completed > 0 {
		row("Trials with scheduler swaps", squeezed)
		row("Scheduler swaps", swaps)
	}
	row("Trials with combined interventions", combined)
	if calls > 0 {
		row("Buggify calls", calls)
		row("Trials with injected faults", injected)
		row("Faults injected", fires)
	}
	row("Distinct failures", failures)
	row("Findings saved", uint64(findings))
	row("Runner timeouts", uint64(timeouts))
	if other := len(results) - completed - timeouts; other > 0 {
		row("Other runner errors", uint64(other))
	}
	if len(allocations) > 0 {
		var counts []string
		for _, name := range slices.Sorted(maps.Keys(allocations)) {
			counts = append(counts, fmt.Sprintf("%s %d", name, allocations[name]))
		}
		fmt.Fprintf(&b, "\nAutomatic policy trials (excluding baselines)\n%s\n", strings.Join(counts, ", "))
	}
	if incomplete.Len() > 0 {
		fmt.Fprintf(&b, "\nIncomplete tests (%d)\n%s", len(results)-completed, incomplete.String())
	}
	return b.String(), nil
}
