// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"encoding/json"
	"errors"
	"fmt"
	"internal/runtime/branch"
	"os"
	"slices"
	"strconv"
	"time"
)

// Control handles an external runner request after Freeze. The caller supplies
// the actual setup and seed and performs its usual parent cleanup on return.
func (c *Checkpoint) Control(seed uint64, setup string) (handled bool, err error) {
	dir := os.Getenv("PONT_CONTROL_DIR")
	if dir == "" {
		return false, nil
	}
	defer func() {
		if handled && err == nil {
			err = os.WriteFile(dir+"/done", nil, 0600)
		}
	}()
	budget, err := strconv.Atoi(os.Getenv("PONT_TRIALS"))
	if err != nil || budget < 1 || budget > 100000 {
		return true, errors.New("explore: invalid trial budget")
	}
	op := os.Getenv("PONT_OPERATION")
	spool := traceSpool{dir: dir}
	write := func(name string, r Result) error {
		a := Archive{Seed: seed, Setup: setup, Test: os.Getenv("PONT_TEST"), Run: os.Getenv("PONT_RUN"), Result: r}
		var b []byte
		var err error
		if op == "campaign" && os.Getenv("PONT_TRACE_CHUNKS") == "1" {
			b, err = spool.append(a)
		} else {
			b, err = a.MarshalBinary()
		}
		if err != nil {
			return err
		}
		path := dir + "/" + name
		if err = os.WriteFile(path+".tmp", b, 0600); err != nil {
			return err
		}
		return os.Rename(path+".tmp", path)
	}
	if op != "campaign" && os.Getenv("PONT_QUANTA") != "" {
		return true, errors.New("explore: -quanta applies to campaigns only")
	}
	if value := os.Getenv("PONT_QUANTUM"); value != "" && (op == "campaign" || op == "record") {
		q, err := strconv.ParseUint(value, 10, 32)
		if err != nil {
			return true, errors.New("explore: invalid quantum")
		}
		if q != 0 && os.Getenv("PONT_QUANTA") != "" {
			return true, errors.New("explore: choose either -quantum or -quanta")
		}
		if q != 0 {
			defer func(old uint32) { c.quantum = old }(c.quantum)
			c.quantum = uint32(q)
		}
	}
	switch op {
	case "record":
		r, err := c.RunPlan(nil)
		if err == nil {
			err = write("record", r)
		}
		return true, err
	case "replay", "reduce":
		var a Archive
		b, err := os.ReadFile(dir + "/input")
		if err != nil {
			return true, err
		}
		if err = a.UnmarshalBinary(b); err != nil {
			return true, err
		}
		if a.Test != "" && (a.Test != os.Getenv("PONT_TEST") || a.Run != os.Getenv("PONT_RUN")) {
			return true, errors.New("explore: archive belongs to another test")
		}
		if err = a.Validate(seed, setup); err != nil {
			return true, err
		}
		if op == "replay" {
			return true, c.Replay(a.Result)
		}
		r, err := c.Minimize(a.Result, budget)
		if err == nil {
			err = write("bug-reduced", r)
		}
		return true, err
	case "campaign":
		stats, err := c.runCampaign(seed, budget, write, setup)
		if err != nil {
			return true, err
		}
		stats.TraceChunks, stats.ReusedChunks = spool.written, spool.reused
		data, err := json.Marshal(stats)
		if err != nil {
			return true, err
		}
		return true, os.WriteFile(dir+"/stats", data, 0600)
	}
	return true, errors.New("explore: unknown operation")
}

func (c *Checkpoint) campaign(seed uint64, budget int, write func(string, Result) error) (stats costStats, err error) {
	return c.runCampaign(seed, budget, write, "")
}

// A round separates selection from feedback. Preserve the selecting
// strategy and parent even when subsequent reservations choose other arms.
type reservation struct {
	search   *quantumSearch
	trial    campaignTrial
	selected *policyStats
	slot     int
}

func (a *allocator) reserve(searches []quantumSearch, first int, pending []reservation) []reservation {
	if first < len(searches) {
		// No descendant can compete against an unobserved quantum.
		pending = pending[:min(len(pending), len(searches)-first)]
	}
	for j := range pending {
		i := first + j
		a.selectStrategy(i - len(searches))
		s := a.chooseQuantum(searches, i)
		if s == nil {
			return pending[:j]
		}
		if s.focused > 0 && i >= len(searches) {
			k := a.choose(s.queue[:s.focused], i, s.stats.Quantum)
			s.queue[0], s.queue[k] = s.queue[k], s.queue[0]
			s.focused--
		} else {
			s.selectTrial(a, i)
		}
		q := s.queue[0]
		s.queue[0] = campaignTrial{}
		s.queue = s.queue[1:]
		pending[j] = reservation{search: s, trial: q, selected: a.selected}
		// Include outstanding visits in UCB and round-robin decisions.
		// Replace these provisional visits when the real reward arrives.
		s.stats.Trials++
		s.feedback.visits++
		if a.selected != nil {
			a.selected.Trials++
		}
		if q.parent >= 0 {
			a.arms[q.parent].visits++
		}
	}
	return pending
}

func (a *allocator) attribute(p reservation) {
	a.selected = p.selected
	if p.selected != nil {
		a.strategy = p.selected.Name
		p.selected.Trials--
	}
	p.search.feedback.visits--
	if p.trial.parent >= 0 {
		a.arms[p.trial.parent].visits--
	}
}

func (c *Checkpoint) runCampaign(seed uint64, budget int, write func(string, Result) error, setup string) (stats costStats, err error) {
	if c.box == nil || recording {
		return stats, errors.New("explore: campaign requires an open checkpoint")
	}
	quanta, err := ParseQuanta(os.Getenv("PONT_QUANTA"))
	if err != nil {
		return stats, err
	}
	if len(quanta) > budget {
		return stats, errors.New("explore: need at least one trial per quantum")
	}
	mode := os.Getenv("PONT_POLICY")
	if len(quanta) == 0 {
		quanta = []uint32{c.quantum}
		stats.Quantum = c.quantum
	}
	stats.Seed = seed
	startNS := monotonic()
	failures := map[string]bool{}
	if value := os.Getenv("PONT_FANOUT"); value != "" {
		stats.Fanout, err = strconv.Atoi(value)
		if err != nil || stats.Fanout < 0 || stats.Fanout > 100000 {
			return stats, errors.New("explore: invalid fanout")
		}
	}
	var wall time.Duration
	if value := os.Getenv("PONT_CAMPAIGN_WALL"); value != "" {
		wall, err = time.ParseDuration(value)
		if err != nil || wall <= 0 {
			return costStats{}, errors.New("explore: invalid campaign duration")
		}
	}
	var budgetKiB int64
	if limit := os.Getenv("PONT_CHECKPOINT_KIB"); limit != "" {
		budgetKiB, err = strconv.ParseInt(limit, 10, 64)
		if err != nil || budgetKiB < 0 {
			return costStats{}, errors.New("explore: invalid checkpoint budget")
		}
	}
	oldQuantum := c.quantum
	stats.Workers = c.workers
	group := stages{budgetKiB: budgetKiB, stats: &stats}
	slots := len(c.mem) / c.stride
	for i := range slots {
		box := c.slot(i)
		box.controllerPID, box.rootPID = os.Getpid(), c.pid
	}
	defer func() {
		if c.box != nil {
			for i := range slots {
				box := c.slot(i)
				box.controllerPID, box.rootPID = 0, 0
			}
		}
		err = errors.Join(err, group.release(c), c.release())
		c.quantum = oldQuantum
		stats.sampleController()
		stats.WallNS = monotonic() - startNS
	}()
	stats.MaxSqueeze = 1
	if value := os.Getenv("PONT_MAX_SQUEEZE"); value != "" {
		stats.MaxSqueeze, err = strconv.Atoi(value)
		if err != nil || stats.MaxSqueeze < 1 || stats.MaxSqueeze > 32 {
			return stats, errors.New("explore: max squeeze must be between 1 and 32")
		}
	}
	// Resolve the automatic/explicit handoff before constructing a
	// learner. On an ordinary test the probe is the first real baseline.
	var probe Result
	var probeNS int64
	probeSlot := 0
	continuous := os.Getenv("PONT_CONTINUOUS") == "true" && os.Getenv("PONT_CONTROL_DIR") != ""
	allowLead := c.workers > 1 && budget > 1 && len(quanta) == 1 && c.box.limits.Timeout == 0
	// Explicit workloads have already passed the automatic handoff. They
	// can also branch early during a continuous single-quantum visit.
	probeFirst := c.automatic || continuous && allowLead
	if probeFirst {
		c.quantum = quanta[0]
		begin := monotonic()
		if allowLead {
			probeSlot = slots - 1
			if err := c.beginLead(); err != nil {
				return stats, err
			}
			defer func() { err = errors.Join(err, c.finishLead()) }()
			if !c.slot(probeSlot).front.published {
				if err := c.finishLead(); err != nil {
					return stats, err
				}
				probe, err = c.slot(probeSlot).result(nil, nil, 0)
			}
		} else {
			probe, err = c.RunPlan(nil)
		}
		if err != nil {
			return stats, err
		}
		probeNS = monotonic() - begin
	}
	policy, err := newAllocator(mode, seed)
	if err != nil {
		return costStats{}, err
	}
	if err := policy.configureRotation(os.Getenv("PONT_ROTATION"), len(quanta)); err != nil {
		return stats, err
	}
	stats.Rotation = policy.rotation
	stats.Policy = policy.mode
	stats.CheckpointBudgetKiB = budgetKiB
	group.policy = policy
	if c.retain && budgetKiB > 0 && policy.mode != "fifo" && policy.mode != "uniform" {
		if policy.mode != "coverage" {
			policy.guide.milestones = make([]int, 0)
		}
		if policy.mode != "hints" {
			policy.newBlocks = make([]uint64, 0, len(branch.Target{}.Blocks))
		}
	}
	stats.Policies = policy.policies
	history, err := policy.loadTraining(setup, &stats)
	if err != nil {
		return costStats{}, err
	}
	searches := make([]quantumSearch, len(quanta))
	for i, quantum := range quanta {
		searches[i] = quantumSearch{
			stats:     quantumStats{Quantum: quantum},
			queue:     []campaignTrial{{parent: -1}},
			retention: retention{budgetKiB: budgetKiB, stats: &stats},
		}
	}
	capacity := budget
	if policy.mode != "fifo" {
		capacity = min(100000, 4*budget)
	}

	var previous *quantumSearch
	pending := make([]reservation, slots)
	var stopPath string
	if continuous {
		stopPath = os.Getenv("PONT_CONTROL_DIR") + "/stop"
	}
	// A soft limit only stops new work. Check it before starting a
	// discovery replay as well as before reserving the next round.
	stopping := func() (bool, error) {
		if stopPath != "" {
			if _, err := os.Stat(stopPath); err == nil {
				stats.Stopped = true
				return true, nil
			} else if !errors.Is(err, os.ErrNotExist) {
				return false, err
			}
		}
		if wall > 0 && monotonic()-startNS >= int64(wall) {
			stats.WallLimitReached = true
			return true, nil
		}
		return false, nil
	}
	// Only a reaped worker can supply a result. A prefix can start new
	// trials, but never contributes a success, failure or training sample.
	consume := func(i int, item reservation, r Result, elapsed int64, resumed bool, err error, limit, remaining int) error {
		current, q := item.search, item.trial
		p := &current.retention
		policy.attribute(item)
		stats.Trials++
		if q.parent < 0 {
			stats.BaselineTrials++
		}
		if resumed && c.cache != nil {
			stats.Resumes++
			stats.ReusedPrefixNS += p.active.ns
		} else if resumed {
			stats.LostPromotions++
		}
		if !c.pooled() && q.parent == -1 && err == nil && r.Status == 0 && budgetKiB > 0 {
			p.base = r
			p.candidates = prices(r, c.box)
			p.overhead = max(1, elapsed-(c.box.finishNS-c.box.startNS))
			stats.RootOverheadNS += p.overhead
		}
		if i != 0 && err == errExplicit {
			return errors.New("explore: test switched to an explicit checkpoint after the baseline")
		}
		if err == errChoice {
			stats.Unreachable++
			current.stats.Unreachable++
			policy.observe(Result{}, q, current)
			return nil
		}
		if err != nil {
			return err
		}
		stats.PeakTraceWords = max(stats.PeakTraceWords, len(r.Trace))
		stats.PeakChoiceWords = max(stats.PeakChoiceWords, c.slot(item.slot).choices.Used)
		stats.recordSqueezes(q.plan, r.Trace, &current.stats)
		depth := len(q.plan) + len(q.overrides)
		if depth > 1 {
			stats.CombinedTrials++
		}
		stats.MaxDepth = max(depth, stats.MaxDepth)
		policy.observe(r, q, current)
		if len(q.early) > 0 && !q.live {
			policy.arms[i].visits += len(q.early)
		}
		fires := 0
		for _, d := range r.Choices {
			if d.Kind == Fault {
				stats.BuggifyCalls++
				fires += d.Pick
			}
		}
		if fires > 0 {
			stats.BuggifyTrials++
			stats.BuggifyFires += fires
		}
		current.stats.ComputeYields += r.ComputeYields
		stats.ComputeYields += r.ComputeYields
		stats.MinorFaults += r.MinorFaults
		stats.PeakWorkerKiB = max(stats.PeakWorkerKiB, r.PeakKiB)
		stats.PeakConcurrentKiB = max(stats.PeakConcurrentKiB, c.slot(item.slot).concurrentKiB)
		if slices.ContainsFunc(r.Events, func(e Event) bool { return e.Kind == "skip" }) {
			stats.Skipped++
		}
		if r.Failed() {
			current.stats.Failures++
			if stats.FirstFailureTrial == 0 {
				stats.FirstFailureTrial = i + 1
				stats.FirstFailureNS = monotonic() - startNS
			}
			failures[r.Signature()] = true
			if err = write(fmt.Sprintf("bug-%06d", i), r); err != nil {
				return err
			}
		}
		if c.retain && budgetKiB > 0 {
			group.expand(current, q, i, r, c.slot(item.slot), limit, remaining)
		} else {
			current.queue = q.extend(current.queue, i, r, limit, stats.Fanout, stats.MaxSqueeze)
		}
		if q.parent < 0 && policy.rotation == "short" && current.focused == 0 {
			current.initial = len(current.queue)
		}
		return nil
	}
	for stats.Trials < budget {
		first := stats.Trials
		if first > 0 {
			if stop, err := stopping(); err != nil {
				return stats, err
			} else if stop {
				break
			}
		}
		usingProbe := first == 0 && probeFirst
		width := min(slots, budget-first)
		if first >= len(searches) && policy.mode != "fifo" {
			// Give adaptive searches at least four chances to use feedback
			// when the budget permits. Otherwise a wide first round can
			// consume every trial before any deeper plans become selectable.
			// Keep a pair runnable even on very small budgets.
			width = min(width, max(2, (budget-len(searches))/4))
		}
		if usingProbe {
			width = 1
		}
		round := policy.reserve(searches, first, pending[:width])
		if len(round) == 0 {
			break
		}
		switch {
		case usingProbe:
			round[0].slot = probeSlot
			if c.leading {
				b := c.slot(probeSlot)
				s := round[0].search
				if continuous {
					queue := b.earlyPlans(&group, s, budget-1, true)
					if len(queue) != 0 {
						onResult := func(item reservation, remaining int) error {
							q := item.trial
							r, e := c.slot(item.slot).result(q.plan, q.overrides, 0)
							if err := consume(stats.Trials+1, item, r, 0, false, e, capacity-budget+remaining, remaining); err != nil {
								return err
							}
							return publishProgress(stats.Trials)
						}
						if err := group.streamLead(c, searches, &round[0].trial, queue, budget, onResult, stopping); err != nil {
							return stats, err
						}
					}
				} else {
					s.queue = b.earlyPlans(&group, s, min(c.workers-1, budget-1), false)
				}
				if n := len(s.queue); n > 0 && !round[0].trial.live {
					// Reserve against a provisional arm. Only complete
					// reports earn credit, in reservation order below.
					policy.arms = append(policy.arms, arm{visits: 1})
					extra := policy.reserve(searches, 1, pending[1:n+1])
					policy.arms = policy.arms[:0]
					round = pending[:1+len(extra)]
					stats.EarlyBranches = len(extra)
					round[0].trial.early = make(map[firstMove]bool, len(extra))
					for _, item := range extra {
						round[0].trial.early[item.trial.firstMove()] = true
					}
					if err := group.dispatchRound(c, extra); err != nil {
						return stats, fmt.Errorf("explore: dispatching early branches: %w", err)
					}
					stats.PeakInFlight = max(stats.PeakInFlight, len(round))
				}
				if err := c.finishLead(); err != nil {
					return stats, err
				}
				probe, err = b.result(nil, nil, 0)
				if err != nil {
					return stats, err
				}
			}
		case c.pooled():
			if err := group.dispatchRound(c, round); err != nil {
				return costStats{}, fmt.Errorf("explore: dispatching %d plans after %d completed trials: %w", len(round), first, err)
			}
		default:
			s := round[0].search
			if previous != nil && s != previous {
				if err := previous.retention.endGroup(c); err != nil {
					return costStats{}, err
				}
			}
			previous = s
			c.quantum = s.stats.Quantum
			remaining := s.queue[:min(len(s.queue), budget-first-1)]
			if err := s.retention.prepare(c, round[0].trial, remaining); err != nil {
				return costStats{}, err
			}
		}
		stats.Rounds++
		stats.PeakInFlight = max(stats.PeakInFlight, 1)
		// Keep the cumulative capacity fixed, including deferred expansions.
		remaining := budget - stats.Trials - len(round)
		limit := capacity - stats.Trials - len(round)
		if len(searches) > 1 {
			limit = capacity / len(searches)
		}
		for j, item := range round {
			i := first + j
			q := item.trial
			resumed := c.cache != nil
			var r Result
			var elapsed int64
			var err error
			switch {
			case usingProbe && j == 0:
				r, elapsed = probe, probeNS
				probe = Result{}
			case c.pooled():
				r, err = c.slot(item.slot).result(q.plan, q.overrides, 0)
			default:
				begin := monotonic()
				r, err = c.RunChoices(q.plan, q.overrides)
				elapsed = monotonic() - begin
			}
			if err := consume(i, item, r, elapsed, resumed, err, limit, remaining); err != nil {
				return costStats{}, err
			}
		}
		if stats.Trials < budget {
			if err := group.locate(c, searches, limit, len(round), stopping); err != nil {
				return stats, err
			}
		}
	}
	if len(searches) > 1 {
		for _, search := range searches {
			stats.Quanta = append(stats.Quanta, search.stats)
		}
	}
	stats.DistinctFailures = len(failures)
	stats.CoverPoints = len(policy.blocks) + len(policy.events)
	stats.States = len(policy.guide.states)
	stats.Transitions = len(policy.guide.edges)
	stats.Maxima = policy.guide.maxima
	stats.GuidanceSaturated = policy.guide.saturated
	if history != nil {
		if err := history.save(policy, &stats); err != nil {
			return stats, err
		}
	}
	return stats, nil
}

// extend interleaves select, timer and fault alternatives with scheduler squeezes.
// Once an override has been made only later overrides are added, so each
// combination has a unique path. When fanout is set, divide the available
// slots between kinds and sample across each remaining range.
func (q campaignTrial) extend(queue []campaignTrial, parent int, r Result, capacity, fanout, maxSqueeze int) []campaignTrial {
	return q.extendAfter(queue, parent, r, capacity, fanout, maxSqueeze, nil)
}

// Guided parallel exploration grows plans in execution order. This lets
// an injected fault expose a new scheduling contest, while preventing the
// same pair from also being generated by adding the squeeze first. A
// choice at position k precedes scheduler decision k. A nil boundary
// retains the original schedule-first order for ordinary campaigns.
func (q campaignTrial) extendAfter(queue []campaignTrial, parent int, r Result, capacity, fanout, maxSqueeze int, after *pricedBoundary) []campaignTrial {
	if len(queue) >= capacity {
		return queue
	}
	start, index := 0, 0
	if after != nil {
		start, index = after.position, after.contests
	}
	if n := len(q.plan); n > 0 {
		a := q.plan[n-1]
		start = max(start, a.Start+a.Duration)
		if after != nil {
			for index < len(r.Choices) && r.Choices[index].Position < a.Start+a.Duration {
				index++
			}
		}
	}
	if n := len(q.overrides); n > 0 {
		last := q.overrides[n-1].Index
		if last >= len(r.Choices) {
			return queue // partial report from an interrupted choice
		}
		index = max(index, last+1)
		if after != nil {
			start = max(start, r.Choices[last].Position)
		}
	}
	schedules, alternatives := 0, 0
	firstFault, faultOrdinal := -1, -1
	// If the same actor still leads the next contest, extending its
	// delay by one produces exactly the same schedule as an adjacent
	// one-step action. Generate only one of the two, saving a plan slot.
	extendLast := false
	if after != nil || len(q.overrides) == 0 {
		if n := len(q.plan); n > 0 {
			a := q.plan[n-1]
			extendLast = a.Start+a.Duration == start && a.Duration < maxSqueeze &&
				(after == nil || a.Start >= after.position) && canExtend(r, a)
		}
		if len(q.plan) < 32 {
			schedules = max(0, decisions(r.Trace)-start)
		} else if extendLast {
			schedules = 1
		}
	}
	if len(q.overrides) < 32 {
		for i, d := range r.Choices[index:] {
			if d.Kind == Fault && firstFault < 0 {
				firstFault, faultOrdinal = index+i, alternatives
			}
			alternatives += len(d.Candidates) - 1
		}
	}
	ns, na := schedules, alternatives
	if fanout > 0 {
		fanout = min(fanout, capacity-len(queue))
		na = min(alternatives, max((fanout+1)/2, fanout-schedules))
		ns = min(schedules, fanout-na)
	}
	// Reserve the first alternative for an explicit fault, even if a long
	// prefix of selects would otherwise fill the queue. Sample the rest
	// by flat ordinal, skipping the reserved candidate exactly once.
	addChoice := func(i, pick int) {
		d := r.Choices[i]
		o := Override{Index: i, Kind: d.Kind, Pick: pick}
		child := campaignTrial{parent: parent, plan: q.plan, overrides: append(slices.Clone(q.overrides), o),
			width: len(d.Candidates), position: float64(i+1) / float64(len(r.Choices))}
		if d.Kind == Fault {
			child.faultSite = d.Site
		}
		if !q.reserved(child) {
			queue = append(queue, child)
		}
	}
	offset := 0
	// Squeeze starts increase monotonically. Read each contest at most
	// once, without retaining the parent trace in the search queue.
	trace, pos := r.Trace, 0
	for k := 0; k < max(ns, na) && len(queue) < capacity; k++ {
		if k == 0 && firstFault >= 0 && na > 0 {
			addChoice(firstFault, 1)
		} else if k < na {
			ordinal := k * alternatives / na
			if firstFault >= 0 {
				ordinal = (k - 1) * (alternatives - 1) / (na - 1)
				if ordinal >= faultOrdinal {
					ordinal++
				}
			}
			for offset+len(r.Choices[index].Candidates)-1 <= ordinal {
				offset += len(r.Choices[index].Candidates) - 1
				index++
			}
			addChoice(index, 1+ordinal-offset)
		}
		if k < ns && len(queue) < capacity {
			a := Action{Start: start + k*schedules/ns, Duration: 1}
			for pos < a.Start {
				trace = trace[2+trace[0]:]
				pos++
			}
			plan := slices.Clone(q.plan)
			if k == 0 && extendLast {
				plan[len(plan)-1].Duration++
			} else {
				plan = append(plan, a)
			}
			child := campaignTrial{parent: parent, plan: plan, overrides: q.overrides,
				width: int(trace[0]), position: float64(a.Start+1) / float64(start+schedules)}
			if !q.reserved(child) {
				queue = append(queue, child)
			}
		}
	}
	return queue
}

// Count committed scheduler records, not requested actions. An early
// exit may leave a plan incomplete. Resumed traces include their prefix.
func (s *costStats) recordSqueezes(plan []Action, trace []uint64, q *quantumStats) {
	if len(plan) == 0 {
		return
	}
	swaps := 0
	for len(trace) != 0 {
		if trace[1] != trace[2] {
			swaps++
		}
		trace = trace[2+trace[0]:]
	}
	if swaps > 0 {
		s.SqueezedTrials++
		q.SqueezedTrials++
		s.SchedulerSwaps += swaps
		q.SchedulerSwaps += swaps
		s.MaxSwaps = max(s.MaxSwaps, swaps)
	}
	for _, a := range plan {
		s.MaxSqueezeDuration = max(s.MaxSqueezeDuration, a.Duration)
	}
}
