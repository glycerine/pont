// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"os"
	"strconv"
	"syscall"
	"unsafe"
)

// MaxWorkers bounds the concurrent trial children of a single frozen root.
// A round contains at most twice this many plans, encoded in one byte.
const MaxWorkers = 64

func campaignWorkers() (int, error) {
	value := os.Getenv("PONT_WORKERS")
	if value == "" || value == "1" || os.Getenv("PONT_CONTROL_DIR") == "" || os.Getenv("PONT_OPERATION") != "campaign" {
		return 1, nil
	}
	n, err := strconv.Atoi(value)
	if err != nil || n < 1 || n > MaxWorkers {
		return 0, errors.New("explore: invalid worker count")
	}
	return n, nil
}

func (c *Checkpoint) pooled() bool { return c.workers > 1 || c.retain }

func (c *Checkpoint) slot(i int) *mailbox {
	return (*mailbox)(unsafe.Pointer(&c.mem[i*c.stride]))
}

// Place each supervisor's plans in a contiguous range of mailbox slots.
// Results are still consumed in reservation order. Never credit a partial
// batch, even when some supervisors completed before another was lost.
func (g *stages) dispatchRound(c *Checkpoint, round []reservation) error {
	if err := g.admitPending(c, round); err != nil {
		return err
	}
	for {
		var counts, next [maxRetained + 1]int
		var resumed int
		var saved int64
		for i := range round {
			item := &round[i]
			item.slot = 0
			if p := g.best(item.search, item.trial); p != nil {
				item.slot = p.slot
				resumed++
				saved += p.ns
			}
			counts[item.slot]++
		}
		for i := 1; i < len(next); i++ {
			next[i] = next[i-1] + counts[i-1]
		}
		for i := range round {
			item := &round[i]
			slot := item.slot
			item.slot = next[slot]
			next[slot]++
			b := c.slot(item.slot)
			c.quantum = item.search.stats.Quantum
			if err := c.prepareRun(b, item.trial.plan, item.trial.overrides, 0); err != nil {
				return err
			}
			if slot != 0 {
				g.live[slot-1].restore(b)
			}
		}
		err := c.runBatch(len(round))
		if err == errLost && resumed > 0 {
			// The root has drained every supervisor and adopted child.
			g.stats.LostPromotions += g.count()
			g.live = [maxRetained]*stage{}
			continue
		}
		if err != nil {
			return err
		}
		sources := 0
		for i, n := range counts[1:] {
			if n > 0 {
				sources++
				g.live[i].lastUsed = g.stats.Trials + len(round)
			}
		}
		if sources > 1 {
			g.stats.MultiCheckpointRounds++
		}
		g.stats.Resumes += resumed
		g.stats.ReusedPrefixNS += saved
		g.stats.PeakInFlight = max(g.stats.PeakInFlight, min(c.workers, len(round)))
		return nil
	}
}

func (c *Checkpoint) runBatch(n int) error {
	if c.box == nil || !c.pooled() || n < 1 || n > 2*c.workers {
		return errors.New("explore: invalid cooperative batch")
	}
	return c.poolCommand(byte(n))
}

type childSlot struct {
	pid, index int
	deadline   int64
}

// Raw syscalls only in the parked root. In particular, neither dispatch
// nor completion may allocate a Go object or schedule a goroutine.
func inherit(b *mailbox, size, advice int) syscall.Errno {
	_, _, e := syscall.RawSyscall(syscall.SYS_MADVISE, uintptr(unsafe.Pointer(b)), uintptr(size), uintptr(advice))
	return e
}

func closeRaw(fd int) {
	syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(fd), 0, 0)
}

// Only a disposable child returns a mailbox. The frozen process keeps
// the entire supervisor on its stack and never touches the allocator.
func (c *Checkpoint) awaitBatch(control int) (*mailbox, int) {
	var parked parkedSet
	var pool supervisor
	var lead int
	pool.poll[0] = pollFD{fd: int32(control), events: 1}
	for {
		count := receiveByte(control)
		if count == -1 {
			parked.drain()
			syscall.Exit(0)
		}
		reply := byte(acknowledged)
		if count == poolLead {
			if lead != 0 || c.workers < 2 {
				syscall.Exit(1)
			}
			b, pid, e := c.launchLead(control)
			if b != nil {
				return b, -1
			}
			lead = pid
			c.box.errno = uintptr(e)
		} else if count == poolJoin {
			if lead == 0 {
				syscall.Exit(1)
			}
			c.box.errno = 0
			if lead > 0 {
				c.box.errno = uintptr(c.joinLead(lead))
			}
			lead = 0
		} else if count == poolStream {
			n, slot := c.box.position, c.box.poolIndex
			if lead <= 0 || n < 1 || n >= c.workers || slot < 0 || slot > len(parked) {
				syscall.Exit(1)
			}
			if slot == 0 {
				b, e := pool.stream(c, n)
				if b != nil {
					parked.closeInherited()
					return b, -1
				}
				if e != 0 {
					syscall.Exit(1)
				}
			} else if !parked[slot-1].relay(control, n) {
				syscall.Exit(1)
			}
		} else if count >= poolAdmit {
			index := c.box.poolIndex - 1
			if index < 0 || index >= len(parked) || index >= c.box.limits.Processes-c.workers-1 {
				syscall.Exit(1)
			}
			a := &parked[index]
			c.box.errno = 0
			switch count {
			case poolAdmit:
				fd, e := a.admit(c, control)
				if fd >= 0 {
					parked.closeInherited()
					return c.box, fd
				}
				c.box.errno = uintptr(e)
			case poolAdvance:
				if a.pid == 0 || !sendByte(a.fd, poolAdvance) || !a.ready(c.box.limits.deadline()) {
					if a.retire() != 0 {
						syscall.Exit(1)
					}
					reply = poolMiss
				}
			case poolRelease:
				if a.retire() != 0 {
					syscall.Exit(1)
				}
			default:
				syscall.Exit(1)
			}
		} else {
			if count < 1 || count > 2*c.workers || lead != 0 && count >= c.workers {
				syscall.Exit(1)
			}
			b, e := parked.batch(c, &pool, count)
			if b != nil {
				parked.closeInherited()
				return b, -1
			}
			if e != 0 {
				for _, s := range pool.slots[:pool.active] {
					reap(s.pid, nil, nil)
				}
				// drain uses wait4(-1) to recover adopted children. Save
				// the baseline's real status before it can be consumed.
				if lead > 0 {
					if c.joinLead(lead) != 0 {
						syscall.Exit(1)
					}
					lead = -1
				}
				parked.drain()
				if e != syscall.ESRCH {
					c.box.errno = uintptr(e)
					sendByte(control, acknowledged)
					syscall.Exit(0)
				}
				reply = poolMiss
			}
		}
		if !sendByte(control, reply) {
			parked.drain()
			syscall.Exit(0)
		}
	}
}

// Homogeneous batches keep the sliding worker window. A mixed batch runs
// in at most two waves. Each supervisor launches only its portion of the
// wave, so all prefixes can run concurrently under one worker limit.
// Root slots precede the increasing, contiguous parked ranges.
func (set *parkedSet) batch(c *Checkpoint, pool *supervisor, count int) (*mailbox, syscall.Errno) {
	width := c.workers
	if c.box.poolIndex == c.slot(count-1).poolIndex {
		width = count
	}
	for first := 0; first < count; first += width {
		end := min(first+width, count)
		rootEnd := first
		for rootEnd < end && c.slot(rootEnd).poolIndex == 0 {
			rootEnd++
		}
		var sent [maxRetained]bool
		for i := rootEnd; i < end; {
			slot := c.slot(i).poolIndex
			if slot < 1 || slot > len(set) || sent[slot-1] {
				return nil, syscall.EINVAL
			}
			j := i + 1
			for j < end && c.slot(j).poolIndex == slot {
				j++
			}
			a := &set[slot-1]
			if a.pid == 0 || !sendByte(a.fd, byte(j-i)) || !sendByte(a.fd, byte(i)) {
				return nil, syscall.ESRCH
			}
			sent[slot-1] = true
			i = j
		}
		if b, e := pool.dispatch(c, first, rootEnd); b != nil || e != 0 {
			return b, e
		}
		for i, active := range sent {
			if active && !set[i].ready(0) {
				return nil, syscall.ESRCH
			}
		}
	}
	return nil, 0
}

type supervisor struct {
	promoted  bool
	streaming bool
	refill    int // one-based mailbox that has just been returned to us
	slots     [MaxWorkers]childSlot
	poll      [MaxWorkers + 1]pollFD // controller followed by active pidfds
	active    int
}

func (p *supervisor) dispatch(c *Checkpoint, next, count int) (*mailbox, syscall.Errno) {
	for next < count || p.active > 0 || p.refill != 0 {
		// A batch has a fixed plan list. A continuous stream can also
		// return a new plan in the slot of a worker we just reaped.
		for (next < count || p.refill != 0) && p.active < c.workers {
			index := next
			if p.refill != 0 {
				index, p.refill = p.refill, 0
			} else {
				next++
			}
			b, e := p.mailbox(c, index)
			if e != 0 {
				return nil, e
			}
			if !p.promoted {
				if e := inherit(b, c.stride, syscall.MADV_DOFORK); e != 0 {
					return nil, e
				}
			}
			b.overheadNS = monotonic()
			pid, errno := fork(true)
			if pid == 0 {
				for _, f := range p.poll[:p.active+1] {
					closeRaw(int(f.fd))
				}
				if c.bank >= 0 {
					closeRaw(c.bank)
				}
				return b, 0
			}
			if pid < 0 {
				if errno == 0 {
					return nil, syscall.EBUSY
				}
				return nil, syscall.Errno(errno)
			}
			// Register the child before any operation that can fail so the
			// error path also reaps a child without a pidfd.
			p.slots[p.active] = childSlot{pid, index, b.limits.deadline()}
			p.active++
			if !p.promoted {
				if e := inherit(b, c.stride, syscall.MADV_DONTFORK); e != 0 {
					return nil, e
				}
			}
			fd, e := pidfd(pid)
			if e != 0 {
				return nil, e
			}
			p.poll[p.active] = pollFD{fd: int32(fd), events: 1}
		}
		if e := p.wait(c); e != 0 {
			return nil, e
		}
	}
	return nil, 0
}

func (p *supervisor) wait(c *Checkpoint) syscall.Errno {
	var deadline int64
	for _, s := range p.slots[:p.active] {
		if s.deadline != 0 && (deadline == 0 || s.deadline < deadline) {
			deadline = s.deadline
		}
	}
	if e := poll(p.poll[:p.active+1], deadline); e != 0 {
		return e
	}
	if p.poll[0].revents != 0 {
		return syscall.EPIPE
	}
	now := monotonic()
	// Compact from the end so each ready pidfd is consumed once.
	for i := p.active - 1; i >= 0; i-- {
		s := p.slots[i]
		if p.poll[i+1].revents == 0 && (s.deadline == 0 || now < s.deadline) {
			continue
		}
		b, e := p.mailbox(c, s.index)
		if e != 0 {
			return e
		}
		if p.poll[i+1].revents == 0 {
			// Only an explicit worker limit can expire. Keep polling
			// until exit so cleanup never blocks the other workers.
			b.timeout = true
			syscall.RawSyscall(syscall.SYS_KILL, uintptr(s.pid), uintptr(syscall.SIGKILL), 0)
			p.slots[i].deadline = 0
			continue
		}
		closeRaw(int(p.poll[i+1].fd))
		p.active--
		p.slots[i], p.poll[i+1] = p.slots[p.active], p.poll[p.active+1]
		var usage syscall.Rusage
		if e := reap(s.pid, &b.status, &usage); e != 0 {
			return e
		}
		b.faults, b.rss = usage.Minflt, usage.Maxrss
		b.overheadNS = max(1, monotonic()-b.overheadNS-(b.finishNS-b.startNS))
		if p.streaming {
			// wait4 transferred exclusive ownership to the controller.
			// It either returns a new plan in this slot or retires it.
			fd := int(p.poll[0].fd)
			if !sendByte(fd, byte(MaxWorkers+s.index)) {
				return syscall.EPIPE
			}
			switch receiveByte(fd) {
			case acknowledged:
				p.refill = s.index
			case retired:
			default:
				return syscall.EPIPE
			}
			return 0
		}
	}
	return 0
}
