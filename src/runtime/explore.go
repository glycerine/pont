// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

import _ "unsafe" // for go:linkname

// Only set in a single-threaded exploration worker. The scheduler runs on
// g0 and must never allocate, invoke user code or park for trace space.
var exploration struct {
	log             []uint64
	used            *int
	plan            [][2]int
	position, index int
	target          uint64
}

//go:linkname exploreSchedule testing/explore.schedule
func exploreSchedule(log []uint64, used *int, plan [][2]int, position int) {
	exploration.log = log
	exploration.used = used
	exploration.plan = plan
	exploration.position = position
	exploration.index = 0
	exploration.target = 0
}

// Record [count, chosen goid, ordered candidate goids...] before dequeue.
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
		*e.used = -1
		return
	}
	record := e.log[*e.used : *e.used+n+2]
	record[0] = uint64(n)
	for i := range n {
		record[2+i] = q[(h+uint32(i))%uint32(len(q))].ptr().goid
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
	record[1] = q[head].ptr().goid
	*e.used += len(record)
}
