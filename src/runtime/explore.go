// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

import (
	"internal/runtime/atomic"
	"internal/runtime/branch"
	"unsafe"
)

// Only set in a single-threaded exploration worker. The scheduler runs on
// g0 and must never allocate, invoke user code or park for trace space.
var exploration struct {
	choices         *branch.Buffer
	bubble          *synctestBubble
	log             []uint64
	used            *int
	plan            [][2]int
	position, index int
	target          uint64
	remaining       uint32 // inherited by suffix workers across a parked boundary
	yields          uint64
	gc              exploreGCClock
	started         bool
}

// Workers inherit a zero clock from the root or the exact clock of a
// promoted prefix. Pausing a worker must preserve both counters.
type exploreGCClock struct {
	spare uintptr // unused part of this dispatch's last charge
	units uint64
	base  uint64 // interval in units at GOGC=100
	due   bool
}

// Charge allocation requests before consulting the allocator. Span
// refills, tiny-object packing and the amount of live data inherited
// from the harness can differ between recording and replay. Round each
// allocating dispatch up to 4 KiB units so small bookkeeping differences
// within a unit don't shift every subsequent collection. A computation
// without a handoff continues charging as it allocates.
//
// At GOGC=100 allow 32 MiB of charges, or eight times the largest
// individual request up to 256 MiB. This avoids rescanning a large
// simulation on nearly every buffer allocation. A request crossing
// several intervals needs just one collection. Keep the remainder.
// A GC deferred by a runtime lock stays due until gcStart commits to
// a cycle. The memory limit is checked independently.
func exploreAlloc(size uintptr) {
	if gcphase != _GCoff || getg() == getg().m.g0 || size == 0 {
		return
	}
	p := &exploration.gc
	if size <= p.spare {
		p.spare -= size
		if !p.due {
			return
		}
	} else {
		percent := gcController.gcPercent.Load()
		if percent < 0 {
			return
		}
		const unit = 4096
		n := size - p.spare
		p.spare = -n & (unit - 1)
		p.units += uint64((n-1)/unit + 1)
		const minUnits, maxUnits = (32 << 20) / unit, (256 << 20) / unit
		p.base = max(p.base, minUnits, min(maxUnits, uint64((size-1)/unit+1)*8))
		interval := max(uint64(1), p.base*uint64(percent)/100)
		if p.units >= interval {
			p.units %= interval
			p.due = true
		}
	}
	if p.due {
		gcStart(gcTrigger{kind: gcTriggerHeap})
	}
}

//go:linkname exploreSchedule testing/explore.schedule
func exploreSchedule(log []uint64, used *int, plan [][2]int, position int, choices *branch.Buffer) {
	if choices == nil {
		exploration.remaining = pontBudget
		if b := exploration.choices; b != nil {
			exploration.yields = b.ComputeYields
		}
		pontParked = true
	} else {
		pontParked = false
		pontQuantum = choices.Quantum
		if pontQuantum == 0 {
			pontQuantum = branch.DefaultQuantum
		}
		pontBudget = pontQuantum
		choices.ComputeYields = exploration.yields
		if exploration.remaining != 0 {
			pontBudget = exploration.remaining
		}
	}
	exploration.choices = choices
	// A checkpoint in a nested synctest bubble must not change which
	// actors use bubble-relative IDs on the other side of the fork.
	if choices != nil && !exploration.started {
		exploration.bubble = getg().bubble
		exploration.started = true
	}
	exploration.log = log
	exploration.used = used
	exploration.plan = plan
	exploration.position = position
	exploration.index = 0
	exploration.target = 0
}

// A live baseline, locating replay or admission run arms this hook. Call from
// the user's stack before taking locks, never from a scheduler decision,
// a timer callback or the interior of a channel operation.
func explorePoint(kind int) {
	gp := getg()
	e := &exploration
	w := branch.Watch
	if w == nil || e.choices == nil || e.position < w.Position || e.choices.Count < w.Choices ||
		(w.Decisions > 0 && e.position+e.choices.Count < w.Decisions &&
			(e.position+e.choices.Count == 0 || e.choices.ComputeYields < w.Yields)) ||
		gp != gp.m.curg || gp.m.p == 0 || !canPreemptM(gp.m) || gcphase != _GCoff ||
		gp.m.incgo || gp.asyncSafePoint || gp.parkingOnChan.Load() || netpollAnyWaiters() || isSystemGoroutine(gp, true) {
		return
	}
	var block uint64
	if w.Count > 0 {
		// Match the module-relative counter offsets in cfile.ExploreBlocks.
		// This loop runs in the runtime so it cannot charge compiler polls.
		var hit bool
		for _, id := range w.Blocks[:w.Count] {
			if exploreCovered(id) {
				block, hit = id, true
				break
			}
		}
		if !hit {
			return
		}
	}
	branch.Reached(branch.Site{Position: e.position, Actor: exploreActor(gp), Operation: kind, Block: block})
}

func exploreCovered(id uint64) bool {
	for m := &firstmoduledata; m != nil; m = m.next {
		n := uint64((m.ecovctrs - m.covctrs) / 4)
		if id < n {
			return atomic.Load((*uint32)(unsafe.Pointer(m.covctrs+4*uintptr(id)))) != 0
		}
		id -= n
	}
	return false
}

// Use local creation order inside the checkpoint bubble. The bubble
// root and first child can both have bgid zero. Keep the root distinct
// and leave unrelated host and runtime goroutine IDs unchanged.
func exploreActor(gp *g) uint64 {
	if b := exploration.bubble; b != nil && gp.bubble == b {
		if gp == b.root {
			return 1 << 62
		}
		return 1<<63 | gp.bgid
	}
	return gp.goid
}

// A named fault is a binary choice at this exact point in the decision
// stream. Keep the default path free of simulation PRNG draws.
//
//go:linkname exploreBuggify testing/explore.buggify
func exploreBuggify(site uint64) bool {
	if branch.Watch != nil {
		explorePoint(branch.BeforeFault)
	}
	b := exploration.choices
	if b == nil {
		return false
	}
	ids := b.Reserve(2)
	if ids == nil {
		return false
	}
	ids[0], ids[1] = 0, 1
	pick := b.Commit(branch.Fault, exploration.position, site, exploreActor(getg()), 2)
	if b.Replay.Diverged {
		exit(124)
	}
	return pick == 1
}

// Record [count, chosen actor, ordered candidates...] before dequeue.
// A squeeze delays the head of the selected contest, preserving FIFO order
// among everyone else. Never hide a runnable G or advance virtual time.
func exploreRunq(pp *p, h, t uint32) {
	e := &exploration
	n := int(t - h)
	if n < 2 || sched.disable.user || *e.used < 0 {
		return
	}
	q := pp.runq[:]
	head := h % uint32(len(q))
	second := (h + 1) % uint32(len(q))
	// System work (in particular the sweeper woken by GC) must
	// neither consume a squeeze nor be delayed by one.
	if isSystemGoroutine(q[head].ptr(), false) || isSystemGoroutine(q[second].ptr(), false) {
		return
	}
	if len(e.log)-*e.used < n+2 {
		*e.used = ^*e.used // preserve the offset of the first record that did not fit
		return
	}
	record := e.log[*e.used : *e.used+n+2]
	record[0] = uint64(n)
	for i := range n {
		record[2+i] = exploreActor(q[(h+uint32(i))%uint32(len(q))].ptr())
	}
	if e.index < len(e.plan) && e.position >= e.plan[e.index][0] {
		if e.target == 0 {
			e.target = record[2]
		}
		if record[2] == e.target {
			q[head], q[second] = q[second], q[head]
		}
		if e.position+1 == e.plan[e.index][0]+e.plan[e.index][1] {
			e.index++
			e.target = 0
		}
	}
	e.position++
	record[1] = exploreActor(q[head].ptr())
	*e.used += len(record)
	if !e.choices.Replay.Check(branch.Schedule, record) {
		exit(124)
	}
}

// Mirror waitq.dequeue without claiming a waiter or unlinking a losing
// select. The channels are locked and Pont has exactly one execution thread.
func exploreWaiting(q *waitq) bool {
	for w := q.first; w != nil; w = w.next {
		if !w.isSelect || w.g.selectDone.Load() == 0 {
			return true
		}
	}
	return false
}

func exploreReady(c *hchan, send bool) bool {
	if c.closed != 0 {
		return true
	}
	if send {
		return c.qcount < c.dataqsiz || exploreWaiting(&c.recvq)
	}
	return c.qcount > 0 || exploreWaiting(&c.sendq)
}

// Leave the seeded permutation and all random draws intact except for
// moving the chosen ready case first. Normal select code performs the op.
func exploreSelect(cases []scase, order []uint16, sends int, pc uintptr) {
	b := exploration.choices
	count := 0
	for _, i := range order {
		if exploreReady(cases[i].c, int(i) < sends) {
			count++
		}
	}
	if count < 2 {
		return
	}
	ids := b.Reserve(count)
	if ids == nil {
		return
	}
	j := 0
	for _, i := range order {
		if exploreReady(cases[i].c, int(i) < sends) {
			ids[j] = uint64(i)
			j++
		}
	}
	pick := b.Commit(branch.Select, exploration.position, uint64(pc-firstmoduledata.text), exploreActor(getg()), count)
	if b.Replay.Diverged {
		exit(124)
	}
	if pick != 0 {
		for i, v := range order {
			if uint64(v) == ids[pick] {
				order[0], order[i] = order[i], order[0]
				break
			}
		}
	}
}

// The timers lock is held. Swap the entries AND their tie-break keys,
// preserving the heap's exact ordering keys and every deadline. Exclude
// pending modifications and stopped timers even if their old deadline ties.
func (ts *timers) exploreTimer(root timerWhen) {
	if len(ts.heap) < 2 {
		return
	}
	// No descendant can tie for the minimum unless a child ties.
	tied := false
	for i := 1; i < len(ts.heap) && i <= timerHeapN; i++ {
		if ts.heap[i].when == root.when {
			tied = true
			break
		}
	}
	if !tied {
		return
	}
	b := exploration.choices
	count := 0
	for _, tw := range ts.heap {
		if tw.when == root.when && tw.timer.astate.Load()&(timerModified|timerZombie) == 0 {
			count++
		}
	}
	if count < 2 {
		return
	}
	ids := b.Reserve(count)
	if ids == nil {
		return
	}
	j := 0
	for _, tw := range ts.heap {
		if tw.when == root.when && tw.timer.astate.Load()&(timerModified|timerZombie) == 0 {
			ids[j] = tw.timer.exploreID
			j++
		}
	}
	pick := b.Commit(branch.Timer, exploration.position, uint64(root.when), 0, count)
	if b.Replay.Diverged {
		exit(124)
	}
	if pick != 0 {
		for i, tw := range ts.heap {
			if tw.timer.exploreID == ids[pick] {
				root.timer.rand, tw.timer.rand = tw.timer.rand, root.timer.rand
				ts.heap[0], ts.heap[i] = tw, root
				break
			}
		}
	}
}
