// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"fmt"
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
	if v := os.Getenv("PONT_CHECKPOINT_KIB"); v != "" && v != "0" {
		return 0, errors.New("explore: cooperative campaigns require root-only checkpoints")
	}
	return n, nil
}

func (c *Checkpoint) slot(i int) *mailbox {
	return (*mailbox)(unsafe.Pointer(&c.mem[i*c.stride]))
}

func (c *Checkpoint) dispatchRound(round []reservation) error {
	for i, item := range round {
		c.quantum = item.search.stats.Quantum
		if err := c.prepareRun(c.slot(i), item.trial.plan, item.trial.overrides, 0); err != nil {
			return err
		}
	}
	return c.runBatch(len(round))
}

// The whole round changes ownership at once. Leave each result in its
// own slot until the controller processes it in logical trial order.
func (c *Checkpoint) runBatch(n int) error {
	if c.box == nil || c.workers < 2 || n < 1 || n > 2*c.workers {
		return errors.New("explore: invalid cooperative batch")
	}
	if !sendByte(c.fd, byte(n)) {
		c.Close()
		return errors.New("explore: lost cooperative checkpoint")
	}
	// Each vacant process slot gets the next plan immediately, so there
	// are at most two full worker timeouts on the critical path.
	deadline := monotonic() + int64(c.box.limits.Timeout)*int64((n+c.workers-1)/c.workers) + 1000000000
	ready, e := waitReady(c.fd, -1, deadline)
	if e != 0 || !ready || receiveByte(c.fd) != acknowledged {
		c.Close()
		return errors.New("explore: lost cooperative checkpoint during batch")
	}
	if errno := c.box.errno; errno != 0 {
		c.Close()
		return fmt.Errorf("explore: cooperative supervision: %w", syscall.Errno(errno))
	}
	return nil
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
func (c *Checkpoint) awaitBatch(control int) *mailbox {
	var pool supervisor
	pool.poll[0] = pollFD{fd: int32(control), events: 1}
	for {
		count := receiveByte(control)
		if count < 0 {
			syscall.Exit(0)
		}
		if count < 1 || count > 2*c.workers {
			syscall.Exit(1)
		}
		b, e := pool.dispatch(c, count)
		if b != nil {
			return b
		}
		if e != 0 {
			// Do not publish any partial result, even if earlier children
			// succeeded. The root exits after the error receipt.
			for _, s := range pool.slots[:pool.active] {
				syscall.RawSyscall(syscall.SYS_KILL, uintptr(s.pid), uintptr(syscall.SIGKILL), 0)
				reap(s.pid, nil, nil)
			}
			c.box.errno = uintptr(e)
			sendByte(control, acknowledged)
			syscall.Exit(0)
		}
		if !sendByte(control, acknowledged) {
			syscall.Exit(1)
		}
	}
}

type supervisor struct {
	slots  [MaxWorkers]childSlot
	poll   [MaxWorkers + 1]pollFD // controller followed by active pidfds
	active int
}

func (p *supervisor) dispatch(c *Checkpoint, count int) (*mailbox, syscall.Errno) {
	for next := 0; next < count || p.active > 0; {
		// Claim another plan whenever a child finishes. No worker owns a
		// private queue, and completion order cannot change the plan list.
		for next < count && p.active < c.workers {
			b := c.slot(next)
			if e := inherit(b, c.stride, syscall.MADV_DOFORK); e != 0 {
				return nil, e
			}
			pid, errno := fork(true)
			if pid == 0 {
				for _, f := range p.poll[:p.active+1] {
					closeRaw(int(f.fd))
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
			if e := inherit(b, c.stride, syscall.MADV_DONTFORK); e != 0 {
				return nil, e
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
		b := c.slot(s.index)
		if p.poll[i+1].revents == 0 {
			if now < s.deadline {
				continue
			}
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
	}
	return 0
}
