// Copyright 2026 The Ogilvie Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"fmt"
	"internal/runtime/branch"
	"os"
	"slices"
	"strconv"
	"syscall"
	"unsafe"
)

// The last mailbox belongs to the baseline until poolJoin. The worker
// records a candidate site, then publishes the decisions *after* it so
// siblings can try different suffixes. It keeps running while the root
// serves those siblings. Only the immutable prefix crosses this handoff.
type livePrefix struct {
	notify                   int // private pipe descriptor plus one, zero outside the baseline
	marked, published        bool
	next                     branch.Target
	words, choiceWords, size int
	observations             [16 << 10]byte
}

func (f *livePrefix) reset() {
	f.notify, f.marked, f.published = 0, false, false
	f.next = branch.Target{}
	f.words, f.choiceWords, f.size = 0, 0, 0
}

// Called on the simulation's user stack. Preserve its poll budget while
// copying observations. No allocations or scheduler calls in this path.
func (b *mailbox) markPrefix() {
	f := &b.front
	f.marked = true
	if len(events) != 0 {
		schedule(nil, nil, nil, 0, nil)
		f.size = prefixObservations(f.observations[:], events)
		schedule(b.trace(), &b.used, nil, b.watch.site.Position, &b.choices)
	}
	f.next.Decisions = b.watch.site.Position + b.choices.Count + 256
	f.next.Yields = b.choices.ComputeYields + 128
	branch.Watch = &f.next
}

func (b *mailbox) publishPrefix() {
	branch.Watch = nil
	f := &b.front
	if b.used < 0 || b.choices.Used < 0 {
		return
	}
	f.words, f.choiceWords = b.used, b.choices.Used
	fd := f.notify - 1
	f.notify = 0
	sendByte(fd, acknowledged)
	closeRaw(fd)
}

// Only the root launches or joins this worker. The pipe closes without
// a message for short tests, explicit checkpoint handoff and crashes.
func (c *Checkpoint) launchLead(control int) (*mailbox, int, syscall.Errno) {
	b := c.slot(2*c.workers - 1)
	var pipe [2]int32
	_, _, e := syscall.RawSyscall(syscall.SYS_PIPE2, uintptr(unsafe.Pointer(&pipe)), syscall.O_CLOEXEC, 0)
	if e != 0 {
		return nil, 0, e
	}
	r, w := int(pipe[0]), int(pipe[1])
	if e = inherit(b, c.stride, syscall.MADV_DOFORK); e != 0 {
		closeRaw(r)
		closeRaw(w)
		return nil, 0, e
	}
	b.overheadNS = monotonic()
	pid, errno := fork(true)
	if pid == 0 {
		closeRaw(r)
		closeRaw(control)
		if c.bank >= 0 {
			closeRaw(c.bank)
		}
		b.front.notify = w + 1
		return b, 0, 0
	}
	closeRaw(w)
	if e = inherit(b, c.stride, syscall.MADV_DONTFORK); e != 0 {
		syscall.Exit(1)
	}
	if pid < 0 {
		closeRaw(r)
		if errno == 0 {
			return nil, 0, syscall.EBUSY
		}
		return nil, 0, syscall.Errno(errno)
	}
	b.front.published = receiveByte(r) == acknowledged
	closeRaw(r)
	return nil, pid, 0
}

func (c *Checkpoint) joinLead(pid int) syscall.Errno {
	b := c.slot(2*c.workers - 1)
	var usage syscall.Rusage
	if e := reap(pid, &b.status, &usage); e != 0 {
		return e
	}
	b.faults, b.rss = usage.Minflt, usage.Maxrss
	b.overheadNS = max(1, monotonic()-b.overheadNS-(b.finishNS-b.startNS))
	return 0
}

func (c *Checkpoint) beginLead() error {
	b := c.slot(2*c.workers - 1)
	if err := c.prepareRun(b, nil, nil, 0); err != nil {
		return err
	}
	b.watch.enabled = true
	b.watch.target = branch.Target{Decisions: 64, Yields: 128}
	if err := c.poolCommand(poolLead); err != nil {
		return err
	}
	c.leading = true
	return nil
}

func (c *Checkpoint) finishLead() error {
	if c.leading && c.box != nil {
		c.leading = false
		return c.poolCommand(poolJoin)
	}
	return nil
}

// Never read live counters, trailing data, or the final report here.
// The prefix includes complete records only and will never be overwritten.
func (b *mailbox) earlyPlans(g *stages, s *quantumSearch, capacity int, stream bool) []campaignTrial {
	f, w := &b.front, &b.watch
	r := Result{Trace: b.trace()[:f.words:f.words], Choices: unpackChoices(b.choices.Words[:f.choiceWords:f.choiceWords])}
	p := pricedBoundary{-1, w.site.Position, w.sample.contests, w.sample.ns}
	q := campaignTrial{parent: -1}
	plans := q.extendAfter(nil, 0, r, capacity, g.stats.Fanout, g.stats.MaxSqueeze, &p)
	if len(plans) != 0 && g.budgetKiB > 0 && f.size >= 0 {
		if w.target.External {
			g.stats.ExternalSkips++
		} else {
			snapshot := *w
			end := 0
			for _, d := range r.Choices[:p.contests] {
				end += branch.Header + len(d.Candidates)
			}
			st := &stage{pricedBoundary: p, search: s, trial: q, auto: &snapshot, guided: true,
				trace: slices.Clone(r.Trace[:w.sample.words]), choices: slices.Clone(b.choices.Words[:end]),
				costs:   slices.Clone(b.boundaryCost[:min(w.manual, len(b.boundaryCost))]),
				encoded: slices.Clone(f.observations[:f.size])}
			g.offer(st, 0)
		}
	}
	// A live stream uses one supervisor. Falling back to the root is
	// still useful when the computation has no decisions after the site.
	if (!stream || len(plans) == 0) && len(plans) < capacity && (g.stats.Fanout == 0 || len(plans) < g.stats.Fanout) {
		r.Trace = r.Trace[:w.sample.words]
		r.Choices = r.Choices[:p.contests]
		plans = q.extendAfter(plans, 0, r, capacity, max(0, g.stats.Fanout-len(plans)), g.stats.MaxSqueeze, &pricedBoundary{})
	}
	return plans
}

// Each direct child of the baseline has exactly one intervention.
// Keep only its identity, so a deferred coverage probe or the completed
// baseline cannot insert it a second time.
type firstMove struct {
	squeeze Action
	choice  Override
}

func (q campaignTrial) firstMove() firstMove {
	if len(q.plan) != 0 {
		return firstMove{squeeze: q.plan[0]}
	}
	return firstMove{choice: q.overrides[0]}
}

func (q campaignTrial) reserved(child campaignTrial) bool {
	return q.early != nil && q.early[child.firstMove()]
}

// The initial live window runs entirely from one checkpoint. The
// baseline is the last slot, slot zero is reserved for control, and
// slots 1..workers-1 are individually handed back after wait4.
func (p *supervisor) stream(c *Checkpoint, n int) (*mailbox, syscall.Errno) {
	p.streaming = true
	b, e := p.dispatch(c, 1, n+1)
	p.streaming = false
	return b, e
}

// A promoted supervisor has its own private socket. The initial root
// alone talks to the controller, forwarding only completed slot indices.
func (a *parkedPool) relay(control, n int) bool {
	if a.pid == 0 || !sendByte(a.fd, poolStream) || !sendByte(a.fd, byte(n)) {
		return false
	}
	for {
		reply := receiveByte(a.fd)
		if reply == acknowledged {
			return true
		}
		if reply <= MaxWorkers || reply > MaxWorkers+n || !sendByte(control, byte(reply)) {
			return false
		}
		answer := receiveByte(control)
		if answer != acknowledged && answer != retired || !sendByte(a.fd, byte(answer)) {
			return false
		}
	}
}

// In continuous search a slow sibling must not prevent the other slots
// from doing useful work. Accept complete responses in arrival order and
// choose a replacement using the updated learner. Finite runs keep their
// reservation order. Neither mode applies feedback to an unfinished trial.
func (g *stages) streamLead(c *Checkpoint, searches []quantumSearch, baseline *campaignTrial, queue []campaignTrial,
	budget int, consume func(reservation, int) error, stopping func() (bool, error)) error {
	s := &searches[0]
	s.queue = queue
	baseline.live = true
	baseline.early = make(map[firstMove]bool, len(queue))
	g.policy.arms = append(g.policy.arms, arm{parent: -1, visits: 1})
	width := min(c.workers-1, len(queue))
	active := make([]reservation, width)
	g.policy.reserve(searches, 1, active)
	if err := g.admitPending(c, active); err != nil {
		return err
	}
	p := g.best(s, active[0].trial)
	for _, item := range active {
		if !p.matches(s, item.trial) {
			p = nil
			break
		}
	}
	prepare := func(item *reservation, index int) error {
		item.slot = index
		q := item.trial
		b := c.slot(index)
		if err := c.prepareRun(b, q.plan, q.overrides, 0); err != nil {
			return err
		}
		if p != nil {
			p.restore(b)
			g.stats.Resumes++
			g.stats.ReusedPrefixNS += p.ns
		}
		if q.parent == 0 {
			baseline.early[q.firstMove()] = true
		}
		g.stats.EarlyBranches++
		return nil
	}
	for i := range active {
		if err := prepare(&active[i], i+1); err != nil {
			return err
		}
	}
	g.stats.PeakInFlight = width + 1
	c.box.position = width
	c.box.poolIndex = 0
	if p != nil {
		c.box.poolIndex = p.slot
	}
	lost := func() error {
		return errors.Join(fmt.Errorf("explore: lost live checkpoint pid %d after %d completed branches", c.pid, g.stats.Trials), c.Close())
	}
	if !sendByte(c.fd, poolStream) {
		return lost()
	}
	var resultErr error
	for {
		reply := receiveByte(c.fd)
		if reply == acknowledged {
			break
		}
		index := reply - MaxWorkers
		if index < 1 || index > width {
			return lost()
		}
		item := &active[index-1]
		remaining := budget - g.stats.EarlyBranches - 1
		if resultErr == nil {
			resultErr = consume(*item, remaining)
		}
		answer := byte(retired)
		if resultErr == nil && remaining > 0 && len(s.queue) > 0 {
			stop, err := stopping()
			resultErr = err
			if !stop && err == nil {
				next := g.policy.reserve(searches, g.stats.EarlyBranches+1, active[index-1:index])
				if len(next) != 0 {
					if p != nil && !p.matches(s, item.trial) {
						// Keep another supervisor's work for the next round.
						g.policy.attribute(*item)
						s.stats.Trials--
						s.queue = append(s.queue, item.trial)
					} else if resultErr = prepare(item, index); resultErr == nil {
						answer = acknowledged
					}
				}
			}
		}
		if !sendByte(c.fd, answer) {
			return lost()
		}
	}
	// The complete baseline will expand every unreserved alternative.
	s.queue = slices.DeleteFunc(s.queue, func(q campaignTrial) bool { return q.parent == 0 })
	return resultErr
}

// This counter is only for reporting interrupted visits. Findings have
// their own atomic publication and incomplete training is never imported.
func publishProgress(trials int) error {
	path := os.Getenv("PONT_CONTROL_DIR") + "/completed"
	if err := os.WriteFile(path+".tmp", []byte(strconv.Itoa(trials)), 0600); err != nil {
		return err
	}
	return os.Rename(path+".tmp", path)
}
