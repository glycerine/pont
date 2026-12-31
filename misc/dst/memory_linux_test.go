// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"os"
	"testing"
)

func TestCheckpointBudget(t *testing.T) {
	files := map[string]string{}
	read := func(path string) ([]byte, error) {
		if s, ok := files[path]; ok {
			return []byte(s), nil
		}
		return nil, os.ErrNotExist
	}
	check := func(jobs int, want int64) {
		t.Helper()
		if got := checkpointBudget(jobs, read); got != want {
			t.Fatalf("jobs=%d got %d KiB, want %d KiB", jobs, got, want)
		}
	}
	check(2, 64<<10)
	files["/proc/meminfo"] = "MemFree: 1 kB\nMemAvailable: 8388608 kB\n"
	check(1, 1<<20)
	check(4, 256<<10)
	files["/proc/meminfo"] = "MemAvailable: 67108864 kB\n"
	check(1, 2<<20)
	files["/proc/self/cgroup"] = "0::/team/task\n"
	const parent = "/sys/fs/cgroup/team"
	files[parent+"/task/memory.max"] = "max"
	files[parent+"/task/memory.current"] = "1024"
	files[parent+"/memory.current"] = "1073741824"
	files[parent+"/memory.max"] = "5368709120"
	check(1, 512<<10)
	files[parent+"/memory.high"] = "3221225472"
	check(1, 256<<10)
	files[parent+"/task/memory.max"] = "1024"
	check(2, 1)
	files["/proc/self/cgroup"] = "0::/../../other\n"
	check(1, 2<<20)
	files["/proc/self/cgroup"] = "8:cpu:/test\n7:memory:/test\n"
	files["/sys/fs/cgroup/memory/test/memory.limit_in_bytes"] = "2147483648"
	files["/sys/fs/cgroup/memory/test/memory.usage_in_bytes"] = "1073741824"
	check(1, 128<<10)
}
