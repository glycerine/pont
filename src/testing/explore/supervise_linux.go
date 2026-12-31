// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"errors"
	"fmt"
	"os"
	"strconv"
	"strings"
	"syscall"
	"time"
	"unsafe"
)

// Limits apply to a checkpoint and its descendants. Processes includes
// the checkpoint but excludes the controller. A cooperative campaign
// needs one process per worker, the initial checkpoint and one process
// per retained checkpoint (up to eight). AddressSpace is an absolute
// Linux RLIMIT_AS in bytes, including inherited virtual mappings.
type Limits struct {
	Timeout      time.Duration
	Processes    int
	AddressSpace uint64
	// Quantum is the number of compiler polls per dispatch in a worker.
	// Zero selects the runtime default. Smaller values expose more contests.
	Quantum uint32
}

//go:linkname monotonic runtime.nanotime
func monotonic() int64

const sysPidfdOpen = 434

func pidfd(pid int) (int, syscall.Errno) {
	fd, _, e := syscall.RawSyscall(sysPidfdOpen, uintptr(pid), 0, 0)
	return int(fd), e
}

func (l *Limits) check(growth uint64, workers int) error {
	if l.Timeout == 0 {
		l.Timeout = 10 * time.Second
	}
	if l.Processes == 0 {
		l.Processes = max(3, workers+1)
	}
	if l.Timeout < time.Millisecond || l.Timeout > 24*time.Hour || l.Processes < 2 || l.Processes > MaxWorkers+1+maxRetained {
		return errors.New("explore: invalid checkpoint limits")
	}
	if l.Processes < workers+1 {
		return fmt.Errorf("explore: %d workers and their checkpoint exceed process limit %d", workers, l.Processes)
	}
	fd, e := pidfd(syscall.Getpid())
	if e != 0 {
		return fmt.Errorf("explore: pidfd_open: %w", e)
	}
	syscall.Close(fd)
	raw, err := os.ReadFile("/proc/self/statm")
	if err != nil {
		return err
	}
	pages, err := strconv.ParseUint(strings.Fields(string(raw))[0], 10, 64)
	if err != nil {
		return err
	}
	used := pages * uint64(os.Getpagesize())
	if l.AddressSpace == 0 {
		l.AddressSpace = used + growth
	}
	var old syscall.Rlimit
	if err := syscall.Getrlimit(syscall.RLIMIT_AS, &old); err != nil {
		return err
	}
	l.AddressSpace = min(l.AddressSpace, old.Cur)
	if l.AddressSpace < used+(8<<20) {
		return errors.New("explore: insufficient address space for snapshot")
	}
	return nil
}

type pollFD struct {
	fd              int32
	events, revents int16
}

// Do not call time.Now or schedule a goroutine here. The controller may
// itself be running inside a virtual clock. EINTR never resets a deadline.
func waitReady(fd, control int, deadline int64) (bool, syscall.Errno) {
	f := [2]pollFD{{int32(fd), 1, 0}, {int32(control), 0, 0}}
	for {
		// ppoll is available on both architectures. Its raw syscall
		// can overwrite the timeout, so rebuild it after each signal.
		var ts syscall.Timespec
		var timeout *syscall.Timespec
		if deadline != 0 {
			ts = syscall.NsecToTimespec(max(0, deadline-monotonic()))
			timeout = &ts
		}
		_, _, e := syscall.RawSyscall6(syscall.SYS_PPOLL, uintptr(unsafe.Pointer(&f)), 2, uintptr(unsafe.Pointer(timeout)), 0, 0, 0)
		if e == syscall.EINTR {
			continue
		}
		if e != 0 {
			return false, e
		}
		if f[1].revents != 0 {
			return false, syscall.EPIPE
		}
		return f[0].revents != 0, 0
	}
}

func reap(pid int, status *int32, usage *syscall.Rusage) syscall.Errno {
	for {
		_, _, e := syscall.RawSyscall6(syscall.SYS_WAIT4, uintptr(pid), uintptr(unsafe.Pointer(status)), 0, uintptr(unsafe.Pointer(usage)), 0, 0)
		if e != syscall.EINTR {
			return e
		}
	}
}

// Called only by the process owning the unreaped child. Its PID cannot
// be recycled until wait4. A parked worker supervises its own children.
func supervise(pid, control int, b *mailbox) syscall.Errno {
	fd, e := pidfd(pid)
	deadline := monotonic() + int64(b.limits.Timeout)
	if e == 0 {
		for {
			ready, err := waitReady(fd, control, deadline)
			e = err
			if ready || e != 0 {
				break
			}
			if b.server == pid {
				deadline = 0
				continue
			}
			b.timeout = true
			break
		}
		syscall.RawSyscall(syscall.SYS_CLOSE, uintptr(fd), 0, 0)
	}
	if e != 0 || b.timeout && b.server != pid {
		syscall.RawSyscall(syscall.SYS_KILL, uintptr(pid), uintptr(syscall.SIGKILL), 0)
	}
	var status int32
	var usage syscall.Rusage
	err := reap(pid, &status, &usage)
	if e == 0 {
		e = err
	}
	// A retiring checkpoint can have a completed worker response in
	// flight. Only the direct supervisor of a worker owns its report.
	if b.server != pid {
		b.status = status
		b.faults, b.rss = usage.Minflt, usage.Maxrss
	}
	return e
}

// Install the limit only in the forked process, without raising a limit
// imposed by the host. Descendants inherit it.
func limitChild(maxBytes uint64) syscall.Errno {
	// Only the dedicated root adopts descendants. If a promotion dies
	// during a trial its worker gets SIGKILL from PR_SET_PDEATHSIG, but
	// may still be running until the root waits for it.
	const prSetChildSubreaper = 36
	if _, _, e := syscall.RawSyscall6(syscall.SYS_PRCTL, prSetChildSubreaper, 1, 0, 0, 0, 0); e != 0 {
		return e
	}
	lim := syscall.Rlimit{Cur: maxBytes, Max: maxBytes}
	_, _, e := syscall.RawSyscall(syscall.SYS_SETRLIMIT, syscall.RLIMIT_AS, uintptr(unsafe.Pointer(&lim)), 0)
	return e
}

var errLost = errors.New("explore: promoted checkpoint lost")

// Linux exposes all existing writable shared maps, even those registered
// through a package other than syscall. Only our control mailboxes may
// be shared. The controller serializes Freeze and Close.
type mapping struct{ start, size uintptr }

var mailboxes = map[int]mapping{}

func checkResources() error {
	threads, err := os.ReadDir("/proc/self/task")
	if err != nil {
		return err
	}
	if len(threads) != 1 {
		return errors.New("explore: multiple OS threads")
	}
	data, err := os.ReadFile("/proc/self/maps")
	if err != nil {
		return err
	}
	for line := range strings.SplitSeq(string(data), "\n") {
		fields := strings.Fields(line)
		if len(fields) < 2 || !strings.HasSuffix(fields[1], "s") || !strings.Contains(fields[1], "w") {
			continue
		}
		lo, hi, _ := strings.Cut(fields[0], "-")
		addr, _ := strconv.ParseUint(lo, 16, 64)
		end, _ := strconv.ParseUint(hi, 16, 64)
		known := false
		for _, m := range mailboxes {
			if uint64(m.start) == addr && end-addr == uint64(m.size) {
				known = true
				break
			}
		}
		if !known {
			return errors.New("explore: writable shared mapping")
		}
	}
	files, err := os.ReadDir("/proc/self/fd")
	if err != nil {
		return err
	}
	for _, entry := range files {
		n, err := strconv.Atoi(entry.Name())
		if err != nil {
			return err
		}
		if n < 3 || mailboxes[n].start != 0 {
			continue
		}
		name, err := os.Readlink("/proc/self/fd/" + entry.Name())
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return err
		}
		if strings.HasPrefix(name, "socket:") {
			return fmt.Errorf("explore: socket fd %d is open", n)
		}
		if name == "anon_inode:[eventpoll]" {
			info, err := os.ReadFile("/proc/self/fdinfo/" + entry.Name())
			if err != nil {
				return err
			}
			for row := range strings.SplitSeq(string(info), "\n") {
				if !strings.HasPrefix(row, "tfd:") {
					continue
				}
				target := strings.Fields(row)[1]
				fd, _ := strconv.Atoi(target)
				kind, _ := os.Readlink("/proc/self/fd/" + target)
				if fd > 2 && kind != "anon_inode:[eventfd]" {
					return fmt.Errorf("explore: inherited poll registration %s", target)
				}
			}
		}
	}
	return nil
}
