// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

//go:build amd64 || arm64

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
	controllerDeath(t, false, false)
}
func TestCooperativeControllerDeath(t *testing.T) {
	controllerDeath(t, true, false)
}
func TestCooperativePromotedDeath(t *testing.T) { controllerDeath(t, true, true) }
func controllerDeath(t *testing.T, pool, promoted bool) {
	if os.Getenv("PONT_DEATH_HELPER") == "1" {
		runtime.ResetDsimSeed(42)
		announce := func(pid int) {
			var b [4]byte
			binary.LittleEndian.PutUint32(b[:], uint32(pid))
			if n, err := syscall.Write(3, b[:]); n != len(b) || err != nil {
				syscall.Exit(97)
			}
		}
		if pool {
			cooperative(t, 2)
			if promoted {
				t.Setenv("PONT_CHECKPOINT_KIB", "65536")
			}
		}
		c, err := FreezeWith(Limits{Timeout: 30 * time.Second}, func() {
			if pool {
				if promoted {
					Boundary()
					if worker.box.server == 0 {
						return
					}
				}
				announce(syscall.Getpid())
				for {
				}
			}
			reordered()
			Boundary()
			if worker.box.server != 0 {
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
		if pool {
			announce(c.pid)
			if promoted {
				g, s := admitForTest(t, c)
				announce(g.live[0].pid)
				t.Fatalf("suffixes returned before controller death: %v", g.dispatchRound(c, []reservation{{search: s}, {search: s}}))
			}
			prepareBatch(t, c, 65536, 65536)
			t.Fatalf("batch returned before controller death: %v", c.runBatch(2))
		}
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

	adoptOrphans(t)
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer read.Close()
	defer write.Close()
	cmd := testenv.Command(t, os.Args[0], "-test.run=^"+t.Name()+"$")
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
	n := 3
	if promoted {
		n++
	}
	pids := make([]int, n)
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
	// Pin identities while all processes are alive. A supervisor
	// may reap its worker on socket hangup before the kernel kills it.
	fds := make([]int, n)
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

func adoptOrphans(t *testing.T) {
	t.Helper()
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
	t.Cleanup(func() {
		syscall.RawSyscall6(syscall.SYS_PRCTL, setSubreaper, uintptr(previous), 0, 0, 0, 0)
	})
}

// Call only from the suffix worker. Check the parent against the mailbox
// before sending the signal, then let the kernel deliver the death signal.
func killWorkerSupervisor() {
	parent := syscall.Getppid()
	if parent <= 1 || parent != worker.box.server || syscall.Kill(parent, syscall.SIGKILL) != nil {
		syscall.Exit(98)
	}
	for {
	}
}

// A dying supervisor can leave a live suffix worker sharing the mailbox.
// The root must reap it before acknowledging retirement and retrying.
func TestLostPromotionDuringWorker(t *testing.T) {
	adoptOrphans(t)
	runtime.ResetDsimSeed(42)
	var pipe [2]int
	if err := syscall.Pipe2(pipe[:], syscall.O_CLOEXEC); err != nil {
		t.Fatal(err)
	}
	defer syscall.Close(pipe[0])
	defer syscall.Close(pipe[1])
	c, err := Freeze(func() {
		reordered()
		Boundary()
		if worker.box.server != 0 {
			var raw [4]byte
			binary.LittleEndian.PutUint32(raw[:], uint32(syscall.Getpid()))
			if _, err := syscall.Write(pipe[1], raw[:]); err != nil {
				syscall.Exit(97)
			}
			killWorkerSupervisor()
		}
		Cover("completed from root")
	})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	r, err := c.RunPlan(nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.promote(r, 0); err != nil {
		t.Fatal(err)
	}
	if err := c.Replay(r); err != nil {
		t.Fatal(err)
	}
	if c.cache != nil {
		t.Fatal("still serving a dead promotion")
	}
	if ok, e := waitReady(pipe[0], -1, monotonic()+int64(time.Second)); !ok || e != 0 {
		t.Fatalf("missing suffix pid: %v", e)
	}
	var raw [4]byte
	if n, err := syscall.Read(pipe[0], raw[:]); err != nil || n != len(raw) {
		t.Fatalf("reading suffix pid: %d bytes, %v", n, err)
	}
	pid := int(binary.LittleEndian.Uint32(raw[:]))
	if _, err := syscall.Wait4(pid, nil, 0, nil); err != syscall.ECHILD {
		t.Fatalf("root left suffix worker %d for the controller to reap: %v", pid, err)
	}
}
