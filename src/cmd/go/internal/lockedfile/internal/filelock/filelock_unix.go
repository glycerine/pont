// Copyright 2018 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build darwin || dragonfly || freebsd || illumos || linux || netbsd || openbsd

package filelock

import (
	"internal/goexperiment"
	"io/fs"
	"syscall"
	"time"
)

type lockType int16

const (
	readLock  lockType = syscall.LOCK_SH
	writeLock lockType = syscall.LOCK_EX
)

func lock(f File, lt lockType) (err error) {
	op := int(lt)
	if goexperiment.Onethread && lt != syscall.LOCK_UN {
		// Another goroutine in this process may hold the lock. A
		// blocking flock would prevent that goroutine from releasing it.
		op |= syscall.LOCK_NB
	}
	delay := time.Millisecond
	for {
		err = syscall.Flock(int(f.Fd()), op)
		if op&syscall.LOCK_NB != 0 && err == syscall.EWOULDBLOCK {
			time.Sleep(delay)
			delay = min(delay*2, 16*time.Millisecond)
			continue
		}
		if err != syscall.EINTR {
			break
		}
	}
	if err != nil {
		return &fs.PathError{
			Op:   lt.String(),
			Path: f.Name(),
			Err:  err,
		}
	}
	return nil
}

func unlock(f File) error {
	return lock(f, syscall.LOCK_UN)
}
