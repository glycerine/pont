// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style license.

package demo

import "testing/explore"

// CacheRefresh models a stale fill arriving after a cache invalidation.
// A single consumer applies operations in arrival order, so the bug is
// logical and needs no unsynchronized memory access.
func CacheRefresh() {
	version := 1
	var snapshot, cached int
	applyPair(func() { version++ }, func() { snapshot = version })
	explore.Sometimes("refresh read an older version", snapshot < version)
	explore.Boundary()

	applyPair(func() {
		// Deliberate bug. A stale refresh should be discarded.
		cached = snapshot
		explore.Cover("published")
	}, func() {
		cached = 0
		explore.Cover("invalidated")
	})
	if cached != 0 {
		explore.Cover("entry visible")
	}
	explore.Always("visible version is current", cached == 0 || cached == version)
}

func applyPair(a, b func()) {
	work := make(chan func(), 2)
	go func() { work <- a }()
	go func() { work <- b }()
	for range 2 {
		(<-work)()
	}
}
