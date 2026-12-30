// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package branch defines the pointer-free choice buffer shared by the
// single-thread scheduler and testing/explore. No allocation while recording.
package branch

const (
	Select = 1
	Timer  = 2
	Header = 6 // kind, schedule position, site or deadline, actor, winner index, count
)

type Override struct {
	Index int // chronological contest, counting both kinds
	Kind  int
	Pick  int // index into candidates, zero preserves the seeded choice
}

type Buffer struct {
	Words                [65536]uint64
	Used, Count, Applied int
	Overrides            [32]Override
	N                    int
	Invalid              bool
}

// Reserve scratch space without publishing an incomplete record on exit.
func (b *Buffer) Reserve(n int) []uint64 {
	if b.Used < 0 || len(b.Words)-b.Used < Header+n {
		b.Used = -1
		return nil
	}
	return b.Words[b.Used+Header : b.Used+Header+n]
}

func (b *Buffer) Commit(kind, pos int, site, actor uint64, n int) int {
	pick := 0
	if b.Applied < b.N {
		o := b.Overrides[b.Applied]
		if o.Index == b.Count {
			if o.Kind != kind || o.Pick < 0 || o.Pick >= n {
				b.Invalid = true
			} else {
				pick = o.Pick
			}
			b.Applied++
		}
	}
	w := b.Words[b.Used:]
	w[0], w[1], w[2], w[3], w[4], w[5] = uint64(kind), uint64(pos), site, actor, uint64(pick), uint64(n)
	b.Count++
	b.Used += Header + n
	return pick
}
