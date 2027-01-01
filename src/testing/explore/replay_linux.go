// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

package explore

import (
	"fmt"
	"internal/runtime/branch"
	"slices"
)

// Divergence identifies the first mismatching decision or report element.
// Schedule records start with 3, selects with 1, timers with 2 and faults with 4.
type Divergence struct {
	Field            string
	Index            int
	Expected, Actual any
}

func (d *Divergence) Error() string {
	return fmt.Sprintf("explore: %s diverged at %d, expected %v, got %v", d.Field, d.Index, d.Expected, d.Actual)
}

// encodeStream merges the two bounded capture buffers without trusting
// lengths, indices or order in an archive. Each step contributes one tag.
// A nil destination validates without materializing a second full trace.
func encodeStream(r Result, dst []uint64) ([]uint64, error) {
	words := 0
	bad := func() ([]uint64, error) {
		return nil, fmt.Errorf("explore: malformed decision at stream word %d", words)
	}
	t, q := r.Trace, r.Choices
	if len(t) > branch.TraceWords || len(q) > branch.ChoiceWords/(branch.Header+2) {
		return bad()
	}
	cw := 0
	for pos := 0; ; pos++ {
		for len(q) > 0 && q[0].Position == pos {
			d := q[0]
			n := len(d.Candidates)
			cw += branch.Header + n
			if cw > branch.ChoiceWords || n < 2 || d.Pick < 0 || d.Pick >= n || !validChoiceKind(d.Kind) {
				return bad()
			}
			if d.Kind == Fault && (n != 2 || d.Candidates[0] != 0 || d.Candidates[1] != 1) {
				return bad()
			}
			words += branch.Header + n
			if dst != nil {
				dst = append(dst, uint64(d.Kind), uint64(pos), d.Site, d.Actor, uint64(d.Pick), uint64(n))
				dst = append(dst, d.Candidates...)
			}
			q = q[1:]
		}
		if len(t) == 0 {
			break
		}
		if len(t) < 4 || t[0] < 2 || t[0] > uint64(len(t)-2) {
			return bad()
		}
		end := 2 + int(t[0])
		words += 1 + end
		if dst != nil {
			dst = append(dst, branch.Schedule)
			dst = append(dst, t[:end]...)
		}
		t = t[end:]
	}
	if len(q) != 0 {
		return bad()
	}
	return dst, nil
}

func prepareReplay(rp *branch.Replay, want Result) error {
	words, err := encodeStream(want, rp.Words[:0])
	rp.Size = len(words)
	return err
}

func recordAt(words []uint64, i int) []uint64 {
	if i >= len(words) {
		return nil
	}
	n := 0
	if words[i] == branch.Schedule {
		n = 3 + int(words[i+1])
	} else {
		n = branch.Header + int(words[i+5])
	}
	return slices.Clone(words[i : i+n])
}

// Compare the raw mailbox prefix in place. Both promotion and divergence
// reporting can encounter hundreds of MiB of decisions. Only copy the
// first differing record, which must survive reuse of the mailbox.
func (b *mailbox) checkRecorded() []uint64 {
	rp := &b.choices.Replay
	rp.Offset, rp.Index, rp.Diverged = 0, 0, false
	t, q := b.trace()[:b.used], b.choices.Words[:b.choices.Used]
	for pos := 0; ; pos++ {
		for len(q) != 0 && q[1] == uint64(pos) {
			end := branch.Header + int(q[5])
			if !rp.Check(int(q[0]), q[:end]) {
				return slices.Clone(q[:end])
			}
			q = q[end:]
		}
		if len(t) == 0 {
			return nil
		}
		end := 2 + int(t[0])
		if !rp.Check(branch.Schedule, t[:end]) {
			return append([]uint64{branch.Schedule}, t[:end]...)
		}
		t = t[end:]
	}
}

func decisionMismatch(rp *branch.Replay, b *mailbox) error {
	actual := b.checkRecorded()
	return &Divergence{"decision", rp.Index, recordAt(rp.Words[:rp.Size], rp.Offset), actual}
}

func mismatch[T comparable](name string, want, got []T) error {
	for i := 0; i < max(len(want), len(got)); i++ {
		var x, y any
		if i < len(want) {
			x = want[i]
		}
		if i < len(got) {
			y = got[i]
		}
		if x != y {
			return &Divergence{name, i, x, y}
		}
	}
	return nil
}

func compareReport(want, got Result) error {
	if want.ComputeYields != got.ComputeYields {
		return &Divergence{"compute yields", 0, want.ComputeYields, got.ComputeYields}
	}
	if want.TimedOut != got.TimedOut {
		return &Divergence{"timeout", 0, want.TimedOut, got.TimedOut}
	}
	if want.PanicSite != got.PanicSite {
		return &Divergence{"panic site", 0, want.PanicSite, got.PanicSite}
	}
	if want.Status != got.Status {
		return &Divergence{"exit status", 0, want.Status, got.Status}
	}
	if err := mismatch("event", want.Events, got.Events); err != nil {
		return err
	}
	if err := mismatch("boundary", want.Boundaries, got.Boundaries); err != nil {
		return err
	}
	return mismatch("block", want.Blocks, got.Blocks)
}
