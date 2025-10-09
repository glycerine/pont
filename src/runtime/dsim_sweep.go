// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package runtime

import "unsafe"

// Only -onethread uses the extended allocator slot. The ordinary finalizer
// record stays at offset zero for the span list and GC scanner.
type simulationFinalizer struct {
	specialfinalizer
	id     uint64
	object unsafe.Pointer
}

// Sweep discovers callbacks in span and slot order, which depends on heap
// history. During a synchronous simulation sweep, keep the detached records
// until discovery ends. The world must stay stopped until all their heap
// references have been transferred to the usual GC-scanned queues.
var simulationSweep struct {
	active               bool
	finalizers, cleanups *special
}

func simulationCallbackID(s *special) uint64 {
	if s.kind == _KindSpecialCleanup {
		return (*specialCleanup)(unsafe.Pointer(s)).id
	}
	return (*simulationFinalizer)(unsafe.Pointer(s)).id
}

// Both worker queues pop blocks newest first. Merge in descending order.
func mergeCallbacks(a, b *special) *special {
	var result *special
	tail := &result
	for a != nil && b != nil {
		if simulationCallbackID(a) < simulationCallbackID(b) {
			a, b = b, a
		}
		*tail = a
		tail = &a.next
		a = a.next
	}
	if a == nil {
		a = b
	}
	*tail = a
	return result
}

// Iterative merge sort uses the existing non-heap links, no allocations
// and bounded stack space even when the entire heap becomes unreachable.
func sortCallbacks(head *special) *special {
	if head == nil || head.next == nil {
		return head
	}
	var runs [64]*special
	for head != nil {
		run := head
		head = head.next
		run.next = nil
		i := 0
		for runs[i] != nil {
			run = mergeCallbacks(run, runs[i])
			runs[i] = nil
			i++
		}
		runs[i] = run
	}
	var out *special
	for _, run := range runs {
		if run != nil {
			out = mergeCallbacks(out, run)
		}
	}
	return out
}

func flushSimulationCallbacks() {
	assertWorldStopped()
	simulationSweep.active = false
	finals, cleanups := simulationSweep.finalizers, simulationSweep.cleanups
	simulationSweep.finalizers, simulationSweep.cleanups = nil, nil
	// Finalizers pop the last entry of each block first.
	for s := sortCallbacks(finals); s != nil; {
		next := s.next
		sf := (*simulationFinalizer)(unsafe.Pointer(s))
		freeSpecial(s, sf.object, 0)
		s = next
	}
	// Cleanups consume each block front to back. Reverse each block before
	// enqueueing it, including the final partial block.
	for s := sortCallbacks(cleanups); s != nil; {
		var block *special
		for i := 0; i < len(cleanupBlock{}.cleanups) && s != nil; i++ {
			next := s.next
			s.next = block
			block = s
			s = next
		}
		for block != nil {
			next := block.next
			freeSpecial(block, nil, 0)
			block = next
		}
	}
}
