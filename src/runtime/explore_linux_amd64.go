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
		mp.locks != 0 || mp.incgo || gcphase != _GCoff || traceEnabled() ||
		onethreadWatchdogOn || netpollAnyWaiters() || exploration.log != nil {
		return -1, 0
	}
	const sysFork = 57 // linux/amd64
	syscall_runtime_BeforeFork()
	pid, _, errno := linux.Syscall6(sysFork, 0, 0, 0, 0, 0, 0)
	if pid == 0 {
		mp.procid = uint64(gettid())
	}
	syscall_runtime_AfterFork()
	if pid == 0 && worker {
		if netpollinited() {
			linux.Close(int(epfd))
			linux.Close(int(netpollEventFd))
			netpollWakeSig.Store(0)
			netpollinit()
		}
		// Last resort for non-yielding or deadlocked branches.
		const sysAlarm = 37
		setsig(_SIGALRM, _SIG_DFL)
		unblocksig(_SIGALRM)
		linux.Syscall6(sysAlarm, 10, 0, 0, 0, 0, 0)
	}
	return int(pid), errno
}
