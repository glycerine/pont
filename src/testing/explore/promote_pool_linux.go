// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

// Counts 1..2*MaxWorkers are ordinary batch requests. These operations
// go only to the initial supervisor, which owns all parked processes.
const maxRetained = 8

const (
	poolAdmit = 2*MaxWorkers + 1 + iota
	poolRelease
	poolAdvance
	poolMiss
	poolLead
	poolJoin
	poolStream
)

// Use a RAM-backed file only for campaigns that can retain a checkpoint.
// A simulation inherits one slot, including during the admission run.
// A parked process can map a different slot at that same address without
// inheriting the entire bank or increasing its virtual address limit.
func mapBank(size int, retain bool) ([]byte, int, error) {
	fd, flags := -1, syscall.MAP_ANON|syscall.MAP_SHARED
	if retain {
		// memfd_create is missing from syscall on amd64.
		nr := uintptr(319)
		if runtime.GOARCH == "arm64" {
			nr = 279
		}
		name := [4]byte{'d', 's', 't', 0}
		r, _, e := syscall.RawSyscall(nr, uintptr(unsafe.Pointer(&name)), 1, 0) // MFD_CLOEXEC
		if e != 0 {
			return nil, -1, e
		}
		fd, flags = int(r), syscall.MAP_SHARED
		if err := syscall.Ftruncate(fd, int64(size)); err != nil {
			syscall.Close(fd)
			return nil, -1, err
		}
	}
	mem, err := syscall.Mmap(fd, 0, size, syscall.PROT_READ|syscall.PROT_WRITE, flags|syscall.MAP_NORESERVE)
	if err != nil && fd >= 0 {
		syscall.Close(fd)
		fd = -1
	}
	return mem, fd, err
}

// Only a parked promotion remaps a slot. MAP_FIXED replaces exactly the
// still-live, page-aligned mapping inherited from the initial supervisor.
// Already forked children keep their own mapping. Never cache the contents
// of b across a call to this function.
func (p *supervisor) mailbox(c *Checkpoint, index int) (*mailbox, syscall.Errno) {
	if !p.promoted {
		return c.slot(index), 0
	}
	_, _, e := syscall.RawSyscall6(syscall.SYS_MMAP, uintptr(unsafe.Pointer(c.box)), uintptr(c.stride),
		syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_FIXED|syscall.MAP_SHARED|syscall.MAP_NORESERVE, uintptr(c.bank), uintptr(index*c.stride))
	return c.box, e
}

// The root is the only owner of the controller ends of these sockets.
// Close every inherited sibling endpoint in each new child, including
// an admission child that will itself become a supervisor.
type parkedSet [maxRetained]parkedPool
type parkedPool struct{ pid, fd int }

func (set *parkedSet) closeInherited() {
	for i := range set {
		if set[i].pid != 0 {
			closeRaw(set[i].fd)
		}
	}
}

// Individual retirement is only allowed between batches. Other parked
// processes are live children, so wait for this PID alone.
func (a *parkedPool) retire() syscall.Errno {
	if a.pid == 0 {
		return 0
	}
	closeRaw(a.fd)
	e := reap(a.pid, nil, nil)
	*a = parkedPool{}
	return e
}

// If a supervisor disappears in flight, the root adopts its children.
// Quiesce the entire set before waiting for adopted workers. Until then
// they may still write into any slot of the uncommitted batch.
func (set *parkedSet) drain() {
	for i := range set {
		if set[i].retire() != 0 {
			syscall.Exit(1)
		}
	}
	for {
		e := reap(-1, nil, nil)
		if e == syscall.ECHILD {
			return
		}
		if e != 0 {
			syscall.Exit(1)
		}
	}
}

func (a *parkedPool) ready(deadline int64) bool {
	// Only admission and advancement execute user code here. A parked
	// supervisor enforces its own worker limits while serving a batch.
	if deadline != 0 {
		ok, e := waitReady(a.fd, deadline)
		if e != 0 {
			return false
		}
		if !ok {
			syscall.RawSyscall(syscall.SYS_KILL, uintptr(a.pid), uintptr(syscall.SIGKILL), 0)
			return false
		}
	}
	return receiveByte(a.fd) == acknowledged
}

// On success only the admission child returns a descriptor. The initial
// supervisor waits for the requested Boundary, never running user code.
func (a *parkedPool) admit(c *Checkpoint, control int) (int, syscall.Errno) {
	if a.pid != 0 || c.bank < 0 {
		return -1, syscall.EINVAL
	}
	var pair [2]int32
	_, _, e := syscall.RawSyscall6(syscall.SYS_SOCKETPAIR, syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0, uintptr(unsafe.Pointer(&pair[0])), 0, 0)
	if e != 0 {
		return -1, e
	}
	if e = inherit(c.box, c.stride, syscall.MADV_DOFORK); e != 0 {
		closeRaw(int(pair[0]))
		closeRaw(int(pair[1]))
		return -1, e
	}
	pid, errno := fork(true)
	if pid == 0 {
		closeRaw(int(pair[0]))
		closeRaw(control)
		return int(pair[1]), 0
	}
	closeRaw(int(pair[1]))
	if e = inherit(c.box, c.stride, syscall.MADV_DONTFORK); e != 0 {
		syscall.Exit(1)
	}
	if pid < 0 {
		closeRaw(int(pair[0]))
		if errno == 0 {
			return -1, syscall.EBUSY
		}
		return -1, syscall.Errno(errno)
	}
	a.pid, a.fd = pid, int(pair[0])
	if !a.ready(c.box.limits.deadline()) {
		if a.retire() != 0 {
			syscall.Exit(1)
		}
		return -1, syscall.EIO
	}
	return -1, 0
}

// Called after schedule has paused the simulation. A disposable child returns
// false with its own slot. To advance to another boundary the parked
// process itself resumes from slot zero, keeping its private socket.
func (c *Checkpoint) serveSuffix(fd int) bool {
	var p supervisor
	p.promoted = true
	p.poll[0] = pollFD{fd: int32(fd), events: 1}
	for {
		if !sendByte(fd, acknowledged) {
			syscall.Exit(0)
		}
		count := receiveByte(fd)
		if count == poolStream {
			n := receiveByte(fd)
			if n < 1 || n >= c.workers {
				syscall.Exit(1)
			}
			b, e := p.stream(c, n)
			if b != nil {
				return false
			}
			if e != 0 {
				syscall.Exit(1)
			}
			continue
		}
		if count == poolAdvance {
			if _, e := p.mailbox(c, 0); e != 0 {
				syscall.Exit(1)
			}
			return true
		}
		if count < 1 || count > 2*c.workers {
			syscall.Exit(0)
		}
		first := receiveByte(fd)
		if first < 0 || first+count > 2*c.workers {
			syscall.Exit(1)
		}
		b, e := p.dispatch(c, first, first+count)
		if b != nil {
			return false
		}
		if e == syscall.EPIPE {
			// The initial supervisor closed the control socket. It
			// adopts our children and waits for them to finish.
			syscall.Exit(0)
		}
		if e != 0 {
			syscall.Exit(1)
		}
	}
}

func (c *Checkpoint) poolCommand(request byte) error {
	// The request completes on a reply or socket closure. Worker limits
	// cannot predict the cost of starting and reaping a batch.
	phase := "sending request"
	if sendByte(c.fd, request) {
		phase = "waiting for reply"
		switch receiveByte(c.fd) {
		case poolMiss:
			return errLost
		case acknowledged:
			if c.box.errno != 0 {
				return syscall.Errno(c.box.errno)
			}
			return nil
		}
	}
	return errors.Join(fmt.Errorf("explore: lost cooperative checkpoint pid %d %s (request %d, workers %d)", c.pid, phase, request, c.workers), c.Close())
}
