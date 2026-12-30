// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package explore branches a seeded Pont simulation at an explicit checkpoint.
// Experimental, Linux/amd64 only. Use pure Go, simulated I/O, no signal
// handlers, profiling, shared mappings or other external side effects.
// The caller must join all branch work before returning from the callback.
package explore

import (
	"encoding/json"
	"errors"
	"fmt"
	"runtime"
	"syscall"
	"unsafe"
)

//go:linkname fork testing/explore.fork
func fork(worker bool) (int, uintptr)

//go:linkname schedule testing/explore.schedule
func schedule(log []uint64, used *int, start, duration int)

// Action delays the head of the local run queue for Duration contested
// decisions, starting at zero-based Start. The zero value observes FIFO.
type Action struct{ Start, Duration int }

// Result includes the exact ordered alternatives for each recorded
// local dequeue. Only decisions with two user goroutines at the front qualify.
// Trace consists of repeated [count, chosen, candidate IDs...].
// Status is the raw Linux wait status. A crash may leave a partial trace.
type Result struct {
	Action Action
	Trace  []uint64
	Events []Event
	Status syscall.WaitStatus
}

// Shared only for transport. The socket transfers exclusive ownership.
// No Go pointers may be stored here.
type mailbox struct {
	action     Action
	status     int32
	errno      uintptr
	used, size int
	trace      [65536]uint64
	data       [65536]byte
}

// Checkpoint is a frozen process. Use serially and always call Close.
type Checkpoint struct {
	pid, fd int
	mem     []byte
	box     *mailbox
}

// Freeze snapshots the current heap and goroutines. Call runtime.ResetDsimSeed
// before setup or start with GO_DSIM_SEED. Each worker starts by calling fn.
func Freeze(fn func()) (*Checkpoint, error) {
	if recording || fn == nil || !runtime.InSimulationMode() {
		return nil, errors.New("explore: need a simulation and callback")
	}
	mem, err := syscall.Mmap(-1, 0, int(unsafe.Sizeof(mailbox{})), syscall.PROT_READ|syscall.PROT_WRITE, syscall.MAP_SHARED|syscall.MAP_ANON)
	if err != nil {
		return nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		syscall.Munmap(mem)
		return nil, err
	}
	c := &Checkpoint{fd: fds[0], mem: mem, box: (*mailbox)(unsafe.Pointer(&mem[0]))}
	runtime.GC()
	pid, errno := fork(false)
	if pid == 0 {
		syscall.Close(fds[0])
		serve(fds[1], c.box, fn)
		syscall.Exit(0)
	}
	syscall.Close(fds[1])
	if pid < 0 {
		syscall.Close(c.fd)
		syscall.Munmap(mem)
		if errno != 0 {
			return nil, syscall.Errno(errno)
		}
		return nil, errors.New("explore: unsafe checkpoint (requires idle GC, pure Go, single thread, no tracing, watchdog or poll waiters)")
	}
	c.pid = pid
	return c, nil
}

// Keep the checkpoint out of the scheduler between forks. Even a scheduler
// yield here could consume runnable work belonging to the simulation.
func signalByte(fd int, op uintptr) bool {
	var b byte
	for {
		n, _, e := syscall.RawSyscall(op, uintptr(fd), uintptr(unsafe.Pointer(&b)), 1)
		if e != syscall.EINTR {
			return n == 1 && e == 0
		}
	}
}

func serve(fd int, b *mailbox, fn func()) {
	for signalByte(fd, syscall.SYS_READ) {
		pid, errno := fork(true)
		if pid == 0 {
			syscall.Close(fd)
			recording = true
			schedule(b.trace[:], &b.used, b.action.Start, b.action.Duration)
			fn()
			schedule(nil, nil, 0, 0)
			data, err := json.Marshal(events)
			if err != nil || len(data) > len(b.data) {
				b.size = -1
			} else {
				b.size = copy(b.data[:], data)
			}
			syscall.Exit(0)
		}
		if pid < 0 && errno == 0 {
			errno = uintptr(syscall.EBUSY)
		}
		if pid > 0 {
			for {
				_, _, e := syscall.RawSyscall6(syscall.SYS_WAIT4, uintptr(pid), uintptr(unsafe.Pointer(&b.status)), 0, 0, 0, 0)
				if e != syscall.EINTR {
					errno = uintptr(e)
					break
				}
			}
		}
		b.errno = errno
		if !signalByte(fd, syscall.SYS_WRITE) {
			return
		}
	}
}

// Run executes one independent branch. A nonzero Status is a finding.
func (c *Checkpoint) Run(a Action) (Result, error) {
	var r Result
	if recording || c.box == nil || a.Start < 0 || a.Duration < 0 {
		return r, errors.New("explore: closed checkpoint or invalid action")
	}
	b := c.box
	b.action, b.used, b.size = a, 0, 0
	if !signalByte(c.fd, syscall.SYS_WRITE) || !signalByte(c.fd, syscall.SYS_READ) {
		return r, errors.New("explore: lost checkpoint")
	}
	if b.errno != 0 {
		return r, syscall.Errno(b.errno)
	}
	r.Action, r.Status = a, syscall.WaitStatus(b.status)
	if b.used < 0 || b.size < 0 {
		return r, errors.New("explore: trace or event buffer exhausted")
	}
	r.Trace = append([]uint64(nil), b.trace[:b.used]...)
	if r.Status == 0 {
		if err := json.Unmarshal(b.data[:b.size], &r.Events); err != nil {
			return r, fmt.Errorf("explore: missing worker report: %w", err)
		}
	}
	return r, nil
}

// Close releases the snapshot and reaps the checkpoint process.
func (c *Checkpoint) Close() error {
	if recording {
		return errors.New("explore: cannot close a checkpoint in a worker")
	}
	if c.box == nil {
		return nil
	}
	c.box = nil
	// Later checkpoints may still hold a duplicate of this descriptor.
	syscall.Shutdown(c.fd, syscall.SHUT_WR)
	syscall.Close(c.fd)
	defer syscall.Munmap(c.mem)
	var status syscall.WaitStatus
	for {
		_, err := syscall.Wait4(c.pid, &status, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if status != 0 {
			return fmt.Errorf("explore: checkpoint status %d", status)
		}
		return nil
	}
}
