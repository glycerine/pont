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
	return c.poolCommand(byte(n), c.batchTimeout(n)+1000000000)
}

func (c *Checkpoint) batchTimeout(n int) int64 {
	if n == 0 {
		return 0
	}
	return int64(c.box.limits.Timeout)*int64((n+c.workers-1)/c.workers) + 1000000000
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
	pool.poll[0] = pollFD{fd: int32(control), events: 1}
	for {
		count := receiveByte(control)
		if count == -1 {
			parked.drain()
			syscall.Exit(0)
		}
		reply := byte(acknowledged)
		if count >= poolAdmit {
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
				if a.pid == 0 || !sendByte(a.fd, poolAdvance) || !a.ready(control, int64(c.box.limits.Timeout)) {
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
			if count < 1 || count > 2*c.workers {
				syscall.Exit(1)
			}
			b, e := parked.batch(c, control, &pool, count)
			if b != nil {
				parked.closeInherited()
				return b, -1
			}
			if e != 0 {
				for _, s := range pool.slots[:pool.active] {
					syscall.RawSyscall(syscall.SYS_KILL, uintptr(s.pid), uintptr(syscall.SIGKILL), 0)
					reap(s.pid, nil, nil)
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
func (set *parkedSet) batch(c *Checkpoint, control int, pool *supervisor, count int) (*mailbox, syscall.Errno) {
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
			if active && !set[i].ready(control, c.batchTimeout(end-first)) {
				return nil, syscall.ESRCH
			}
		}
	}
	return nil, 0
}

type supervisor struct {
	promoted bool
	slots    [MaxWorkers]childSlot
	poll     [MaxWorkers + 1]pollFD // controller followed by active pidfds
	active   int
}

func (p *supervisor) dispatch(c *Checkpoint, next, count int) (*mailbox, syscall.Errno) {
	for next < count || p.active > 0 {
		// Claim another plan whenever a child finishes. No worker owns a
		// private queue, and completion order cannot change the plan list.
		for next < count && p.active < c.workers {
			b, e := p.mailbox(c, next)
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
			// error path also kills and reaps a child without a pidfd.
			p.slots[p.active] = childSlot{pid, next, monotonic() + int64(b.limits.Timeout)}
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
			next++
		}
		if e := p.wait(c); e != 0 {
			return nil, e
		}
	}
	return nil, 0
}

func (p *supervisor) wait(c *Checkpoint) syscall.Errno {
	deadline := p.slots[0].deadline
	for _, s := range p.slots[1:p.active] {
		deadline = min(deadline, s.deadline)
	}
	ts := syscall.NsecToTimespec(max(0, deadline-monotonic()))
	_, _, e := syscall.RawSyscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&p.poll[0])), uintptr(p.active+1), uintptr(unsafe.Pointer(&ts)), 0, 0, 0)
	if e == syscall.EINTR {
		return 0
	} // dispatch recomputes the timeout
	if e != 0 {
		return e
	}
	if p.poll[0].revents != 0 {
		return syscall.EPIPE
	}
	now := monotonic()
	// Compact from the end so each ready pidfd is consumed once.
	for i := p.active - 1; i >= 0; i-- {
		s := p.slots[i]
		if p.poll[i+1].revents == 0 && now < s.deadline {
			continue
		}
		b, e := p.mailbox(c, s.index)
		if e != 0 {
			return e
		}
		if p.poll[i+1].revents == 0 {
			b.timeout = true
			syscall.RawSyscall(syscall.SYS_KILL, uintptr(s.pid), uintptr(syscall.SIGKILL), 0)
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
	}
	return 0
}
