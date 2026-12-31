// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

import (
	"internal/goexperiment"
	"internal/runtime/syscall/linux"
	_ "unsafe"
)

// Unlike exec, both sides resume the same Go stack and signal handlers.
// This is only for closed simulations. A worker gets a private, empty
// poller. Existing file registrations cannot be part of the simulation.
//
//go:linkname exploreFork testing/explore.fork
func exploreFork(worker bool) (int, uintptr) {
	mp := getg().m
	if !goexperiment.Onethread || !InSimulationMode() || iscgo || mp != &m0 ||
		prof.hz.Load() != 0 || mp.locks != 0 || mp.incgo || gcphase != _GCoff || traceEnabled() ||
		onethreadWatchdogOn || netpollAnyWaiters() || exploration.log != nil {
		return -1, 0
	}
	for _, mask := range sig.wanted {
		if mask != 0 {
			return -1, 0
		}
	}
	const sysFork = 57 // linux/amd64
	parent := getpid()
	syscall_runtime_BeforeFork()
	pid, _, errno := linux.Syscall6(sysFork, 0, 0, 0, 0, 0, 0)
	if pid == 0 {
		mp.procid = uint64(gettid())
	}
	syscall_runtime_AfterFork()
	if pid == 0 {
		pontParked = true
		// A worker must not continue if its checkpoint supervisor
		// disappears. Check the race between fork and prctl.
		const sysPrctl, prSetPdeathsig = 157, 1
		if _, _, e := linux.Syscall6(sysPrctl, prSetPdeathsig, _SIGKILL, 0, 0, 0, 0); e != 0 {
			exit(125)
		}
		if p, _, _ := linux.Syscall6(110, 0, 0, 0, 0, 0, 0); int(p) != parent {
			exit(125)
		}
		if worker && netpollinited() {
			linux.Close(int(epfd))
			linux.Close(int(netpollEventFd))
			netpollWakeSig.Store(0)
			netpollinit()
		}
	}
	return int(pid), errno
}
