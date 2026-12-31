// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package main

import (
	"path/filepath"
	"strconv"
	"strings"
)

// Sample when launching each test, including on subsequent continuous
// passes. Only the runner reads host pressure. The resume manifest records
// the sizing policy so the next visit can adapt to current demand.
func checkpointBudget(jobs int, read func(string) ([]byte, error)) int64 {
	available := int64(-1)
	mem, _ := read("/proc/meminfo")
	for line := range strings.SplitSeq(string(mem), "\n") {
		if rest, ok := strings.CutPrefix(line, "MemAvailable:"); ok {
			fields := strings.Fields(rest)
			if len(fields) == 2 && fields[1] == "kB" {
				if n, err := strconv.ParseInt(fields[0], 10, 64); err == nil && n >= 0 {
					available = n
				}
			}
			break
		}
	}
	number := func(dir, file string) (int64, bool) {
		raw, err := read(filepath.Join(dir, file))
		if err != nil {
			return 0, false
		}
		v, err := strconv.ParseInt(strings.TrimSpace(string(raw)), 10, 64)
		return v, err == nil && v >= 0 // "max" is unbounded
	}
	// A job may be nested below a constrained ancestor with no limit
	// of its own. Include sibling usage at each ancestor. Treat the
	// cgroup v2 high watermark as a limit to avoid reclaim pressure.
	groups, _ := read("/proc/self/cgroup")
	for line := range strings.SplitSeq(string(groups), "\n") {
		fields := strings.SplitN(line, ":", 3)
		if len(fields) != 3 || !filepath.IsAbs(fields[2]) {
			continue
		}
		base, usage := "/sys/fs/cgroup", "memory.current"
		limits := []string{"memory.max", "memory.high"}
		if fields[1] != "" {
			if !strings.Contains(","+fields[1]+",", ",memory,") {
				continue
			}
			base += "/memory"
			usage, limits = "memory.usage_in_bytes", []string{"memory.limit_in_bytes"}
		}
		for dir := filepath.Join(base, filepath.Clean(fields[2])); ; dir = filepath.Dir(dir) {
			if used, ok := number(dir, usage); ok {
				for _, file := range limits {
					if limit, ok := number(dir, file); ok {
						free := max(0, limit-used) / 1024
						if available < 0 || free < available {
							available = free
						}
					}
				}
			}
			if dir == base {
				break
			}
		}
	}
	// Leave most headroom for active workers, the runner and the host.
	// A tiny positive allowance preserves guided plan selection under
	// pressure. Explicit zero selects the no-retention search instead.
	pool := int64(128 << 10)
	if available >= 0 {
		pool = available / 8
	}
	return max(1, min(2<<20, pool/int64(max(1, jobs))))
}
