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
		c, err := Freeze(func() {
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
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	cmd.Env = append(os.Environ(), "PONT_DEATH_HELPER=1", "GO_DSIM_SEED=42")
	cmd.ExtraFiles = []*os.File{write}
	cmd.Stderr = os.Stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	group := cmd.Process.Pid
	defer func() {
		if group != 0 {
			syscall.Kill(-group, syscall.SIGKILL)
		}
		if cmd.ProcessState == nil {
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
		if ok, e := waitReady(int(read.Fd()), monotonic()+int64(5*time.Second)); e != 0 || !ok {
			t.Fatalf("waiting for child %d: %v", i, e)
		}
		var raw [4]byte
		if _, err = io.ReadFull(read, raw[:]); err != nil {
			t.Fatal(err)
		}
		pids[i] = int(binary.LittleEndian.Uint32(raw[:]))
	}
	// Pin identities and check that a single explicit group signal
	// can reach all generations even if the controller exits first.
	fds := make([]int, n)
	for i, pid := range pids {
		if pgid, err := syscall.Getpgid(pid); err != nil || pgid != group {
			t.Fatalf("pid %d group %d, want %d: %v", pid, pgid, group, err)
		}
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
	// These workers loop until explicitly stopped. Losing the controller
	// must not send a death signal or start a cleanup timer.
	end := monotonic() + int64(100*time.Millisecond)
	for i := 2; i < n; i++ {
		if ok, e := waitReady(fds[i], end); e != 0 || ok {
			t.Fatalf("pid %d exited before manual stop: %v", pids[i], e)
		}
	}
	if err := syscall.Kill(-group, syscall.SIGKILL); err != nil {
		t.Fatal(err)
	}
	group = 0
	for i, pid := range pids {
		ok, e := waitReady(fds[i], monotonic()+int64(3*time.Second))
		if !ok || e != 0 {
			t.Fatalf("descendant %d survived manual group stop: %v", pid, e)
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
// before sending the signal. Finish only after the root adopts this worker.
func killWorkerSupervisor() {
	parent := syscall.Getppid()
	if parent <= 1 || parent != worker.box.server || syscall.Kill(parent, syscall.SIGKILL) != nil {
		syscall.Exit(98)
	}
	for syscall.Getppid() == parent {
	}
	syscall.Exit(0)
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
	if ok, e := waitReady(pipe[0], monotonic()+int64(time.Second)); !ok || e != 0 {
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
