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

// Keep semantic order in round, even when only some reservations match
// the retained checkpoint. Contiguous slots let the two supervisors take
// turns without exceeding the worker limit or sharing writable reports.
func (g *stages) dispatchRound(c *Checkpoint, round []reservation) error {
	if p := g.candidate; p != nil {
		for _, item := range round {
			if p.matches(item.search, item.trial) {
				g.candidate = nil
				if err := g.admit(c, p); err != nil {
					return err
				}
				break
			}
		}
	}
	for {
		m := 0
		for _, item := range round {
			if g.active.matches(item.search, item.trial) {
				m++
			}
		}
		next, initial := 0, m
		for i := range round {
			item := &round[i]
			resume := g.active.matches(item.search, item.trial)
			if resume {
				item.slot = next
				next++
			} else {
				item.slot = initial
				initial++
			}
			b := c.slot(item.slot)
			c.quantum = item.search.stats.Quantum
			if err := c.prepareRun(b, item.trial.plan, item.trial.overrides, 0); err != nil {
				return err
			}
			if resume {
				g.active.restore(b)
			}
		}
		c.box.suffixCount = m
		err := c.runBatch(len(round))
		if err == errLost && m > 0 {
			// All suffix children have been reaped. Discard the entire round
			// and retry the same reservations without changing policy state.
			g.active = nil
			g.stats.LostPromotions++
			continue
		}
		if err != nil {
			return err
		}
		if m > 0 {
			g.stats.Resumes += m
			g.stats.ReusedPrefixNS += int64(m) * g.active.ns
		}
		g.stats.PeakInFlight = max(g.stats.PeakInFlight, min(c.workers, max(m, len(round)-m)))
		return nil
	}
}

// The whole round changes ownership at once. Leave each result in its
// own slot until the controller processes it in logical trial order.
func (c *Checkpoint) runBatch(n int) error {
	if c.box == nil || !c.pooled() || n < 1 || n > 2*c.workers {
		return errors.New("explore: invalid cooperative batch")
	}
	m := c.box.suffixCount
	if m < 0 || m > n {
		return errors.New("explore: invalid suffix count")
	}
	return c.poolCommand(byte(n), c.batchTimeout(m)+c.batchTimeout(n-m))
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
	var parked parkedPool
	var pool supervisor
	pool.poll[0] = pollFD{fd: int32(control), events: 1}
	for {
		count := receiveByte(control)
		switch count {
		case -1:
			parked.retire()
			syscall.Exit(0)
		case poolAdmit:
			fd, e := parked.admit(c, control)
			if fd >= 0 {
				return c.box, fd
			}
			c.box.errno = uintptr(e)
			if !sendByte(control, acknowledged) {
				parked.retire()
				syscall.Exit(0)
			}
			continue
		case poolAdvance:
			reply := byte(acknowledged)
			if parked.pid == 0 || !sendByte(parked.fd, poolAdvance) || !parked.ready(control, int64(c.box.limits.Timeout)) {
				if parked.retire() != 0 {
					syscall.Exit(1)
				}
				reply = poolMiss
			}
			if !sendByte(control, reply) {
				parked.retire()
				syscall.Exit(0)
			}
			continue
		case poolRelease:
			if parked.retire() != 0 {
				syscall.Exit(1)
			}
			c.box.errno = 0
			if !sendByte(control, acknowledged) {
				syscall.Exit(0)
			}
			continue
		}
		if count < 1 || count > 2*c.workers {
			syscall.Exit(1)
		}
		m := c.box.suffixCount
		if m < 0 || m > count {
			syscall.Exit(1)
		}
		if m != 0 && !parked.resume(c, control, m) {
			if parked.retire() != 0 {
				syscall.Exit(1)
			}
			if !sendByte(control, poolMiss) {
				syscall.Exit(0)
			}
			continue
		}
		b, e := pool.dispatch(c, m, count)
		if b != nil {
			if parked.pid != 0 {
				closeRaw(parked.fd)
			}
			return b, -1
		}
		if e != 0 {
			// Do not publish any partial result, even if earlier children
			// succeeded. The root exits after the error receipt.
			for _, s := range pool.slots[:pool.active] {
				syscall.RawSyscall(syscall.SYS_KILL, uintptr(s.pid), uintptr(syscall.SIGKILL), 0)
				reap(s.pid, nil, nil)
			}
			parked.retire()
			c.box.errno = uintptr(e)
			sendByte(control, acknowledged)
			syscall.Exit(0)
		}
		if !sendByte(control, acknowledged) {
			parked.retire()
			syscall.Exit(0)
		}
	}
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
