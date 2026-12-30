// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package explore

import (
	"encoding/binary"
	"internal/testenv"
	"io"
	"os"
	"runtime"
	"syscall"
	"testing"
	"time"
	"unsafe"
)

// A Linux subreaper adopts this test's descendants when their parents die.
// This lets the test check the exit status of every generation directly.
func TestControllerDeath(t *testing.T) {
	if os.Getenv("PONT_DEATH_HELPER") == "1" {
		runtime.ResetDsimSeed(42)
		announce := func(pid int) {
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], uint32(pid))
			if n, err := syscall.Write(3, b[:]); n != len(b) || err != nil {
				syscall.Exit(97)
			}
		}
		c, err := FreezeWith(Limits{Timeout: 30 * time.Second}, func() {
			reordered()
			Boundary()
			if worker.box.suffix {
				announce(syscall.Getpid())
				for {
				}
			}
			reordered()
		})
		if err != nil {
			t.Fatal(err)
		}
		defer c.Close()
		r, err := c.RunPlan(nil)
		if err != nil {
			t.Fatal(err)
		}
		if err = c.promote(r, 0); err != nil {
			t.Fatal(err)
		}
		announce(c.pid)
		announce(c.box.server)
		_, err = c.RunPlan(nil)
		t.Fatalf("worker returned before controller death: %v", err)
	}

	const setSubreaper, getSubreaper = 36, 37
	var previous int32
	_, _, errno := syscall.RawSyscall6(syscall.SYS_PRCTL, getSubreaper, uintptr(unsafe.Pointer(&previous)), 0, 0, 0, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	_, _, errno = syscall.RawSyscall6(syscall.SYS_PRCTL, setSubreaper, 1, 0, 0, 0, 0)
	if errno != 0 {
		t.Fatal(errno)
	}
	defer syscall.RawSyscall6(syscall.SYS_PRCTL, setSubreaper, uintptr(previous), 0, 0, 0, 0)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	cmd := testenv.Command(t, os.Args[0], "-test.run=^TestControllerDeath$")
	cmd.Env = append(os.Environ(), "PONT_DEATH_HELPER=1", "GO_DSIM_SEED=42")
	cmd.ExtraFiles = []*os.File{write}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	write.Close()
	var pids [3]int
	for i := range pids {
		if ok, e := waitReady(int(read.Fd()), -1, monotonic()+int64(5*time.Second)); e != 0 || !ok {
			t.Fatalf("waiting for child %d: %v", i, e)
		}
		var raw [4]byte
		if _, err = io.ReadFull(read, raw[:]); err != nil {
			t.Fatal(err)
		}
		pids[i] = int(binary.LittleEndian.Uint32(raw[:]))
	}
	// Pin identities while all three processes are alive. A supervisor
	// may reap its worker on socket hangup before the kernel kills it.
	var fds [3]int
	for i, pid := range pids {
		fd, e := pidfd(pid)
		if e != 0 {
			t.Fatal(e)
		}
		fds[i] = fd
		defer syscall.Close(fd)
	}
	if err = cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); err == nil {
		t.Fatal("controller survived SIGKILL")
	}
	for i, pid := range pids {
		ok, e := waitReady(fds[i], -1, monotonic()+int64(3*time.Second))
		if !ok || e != 0 {
			t.Fatalf("descendant %d survived controller death: %v", pid, e)
		}
		var status syscall.WaitStatus
		if _, err = syscall.Wait4(pid, &status, 0, nil); err == syscall.ECHILD {
			continue
		} else if err != nil {
			t.Fatal(err)
		}
		// The idle checkpoint can also exit after it observes the closed socket.
		if status != 0 && status.Signal() != syscall.SIGKILL {
			t.Fatalf("descendant %d: %v", pid, status)
		}
	}
}
