// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package branch defines the pointer-free choice buffer shared by the
// single-thread scheduler and testing/explore. No allocation while recording.
package branch

const (
	// Linux reserves these ranges outside the Go heap. Pages become
	// resident on access. Each scheduler record needs at least four
	// words and one additional tag during replay.
	TraceWords  = 1 << 26 // 512 MiB
	ChoiceWords = 1 << 23 // 64 MiB
	ReplayWords = TraceWords + TraceWords/4 + ChoiceWords

	DefaultQuantum = 65536 // compiler polls per scheduler dispatch
	Select         = 1
	Timer          = 2
	Fault          = 4 // 3 is reserved for Schedule in the replay stream
	Header         = 6 // kind, schedule position, site or deadline, actor, winner index, count
)

type Override struct {
	Index int // chronological contest, counting selects, timers and faults
	Kind  int
	Pick  int // index into candidates, zero preserves the seeded choice
}

type Buffer struct {
	Quantum              uint32
	ComputeYields        uint64
	PanicSite            uint64
	Replay               Replay
	Words                [ChoiceWords]uint64
	Used, Count, Applied int
	Overrides            [32]Override
	N                    int
	Invalid              bool
}

// Reserve scratch space without publishing an incomplete record on exit.
func (b *Buffer) Reserve(n int) []uint64 {
	if b.Used < 0 {
		return nil
	}
	if len(b.Words)-b.Used < Header+n {
		b.Used = ^b.Used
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
	b.Replay.Check(kind, w[:Header+n])
	b.Count++
	b.Used += Header + n
	return pick
}

// Schedule is followed by the candidate count, winner and ordered actors.
// Select, Timer and Fault use the six-word choice header (including the tag).
const Schedule = 3

// Replay is prepared by the controller. The hooks check the same stream
// in chronological order, including the ordering of unlike decision kinds.
type Replay struct {
	Words               [ReplayWords]uint64
	Size, Offset, Index int
	Enabled, Diverged   bool
}

// Check runs under scheduler or channel locks. Never allocate or print.
func (r *Replay) Check(kind int, record []uint64) bool {
	if !r.Enabled {
		return true
	}
	i := r.Offset
	if kind == Schedule {
		if i >= r.Size || r.Words[i] != Schedule {
			r.Diverged = true
			return false
		}
		i++
	}
	if len(record) > r.Size-i {
		r.Diverged = true
		return false
	}
	for j, v := range record {
		if r.Words[i+j] != v {
			r.Diverged = true
			return false
		}
	}
	r.Offset = i + len(record)
	r.Index++
	return true
}

// A Target is installed for live prefix publication, an automatic
// checkpoint probe or admission. Blocks are binary-local
// counter offsets from a completed trial, any one of which must be hit
// when Count is positive.
type Target struct {
	Position, Choices int
	// A live baseline can publish an immutable prefix after enough
	// contests, or earlier if it has entered a long computation.
	Decisions int
	Yields    uint64
	Events    int
	External  bool // observed host I/O before this checkpoint
	Blocks    [64]uint64
	Count     int
}

// Site identifies a safe point within a deterministic decision prefix.
type Site struct {
	Position  int
	Actor     uint64
	Operation int
	Block     uint64
}

const (
	BeforeSelect = iota + 1
	BeforeSend
	BeforeReceive
	BeforeYield
	BeforePollYield
	BeforeSleep
	BeforeWait
	BeforeFault
)

// Private to one single-threaded simulation process. Keep the function
// pointer out of the shared buffer. Only test workers arm this callback.
var Watch *Target
var Reached func(Site)
