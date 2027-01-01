-- Copyright 2026 The Ogilvie Authors. All rights reserved.
-- Use of this source code is governed by a BSD-style
-- license that can be found in the LICENSE file.

-- The arithmetic projection in SessionRenewal.smt2, with arbitrary
-- duration and retry window. Assumes the same logged read at both
-- replicas, no intervening renewal and a common replicated GC clock.
import Std

namespace SessionRenewal

def separates (legacy retained sameSerial : Bool) (d retry pulse : Int) : Prop :=
  let endA := if legacy && retained && sameSerial then d else retry + d
  let endB := retry + d
  ¬ (pulse < endA ↔ pulse < endB)

theorem separates_iff (legacy retained sameSerial : Bool) (d retry pulse : Int)
    (hr : 0 < retry) :
    separates legacy retained sameSerial d retry pulse ↔
      legacy ∧ retained ∧ sameSerial ∧ d ≤ pulse ∧ pulse < retry + d := by
  cases legacy <;> cases retained <;> cases sameSerial <;>
    simp [separates] <;> omega

-- A whole interval of pulses must work for every retry in [first, d).
theorem robust_iff (legacy retained sameSerial : Bool) (d first lo hi : Int)
    (hf : 0 < first) (hd : first < d) (hp : lo ≤ hi) :
    (∀ r p : Int, first ≤ r → r < d → lo ≤ p → p ≤ hi →
      separates legacy retained sameSerial d r p) ↔
      legacy ∧ retained ∧ sameSerial ∧ d ≤ lo ∧ hi < first + d := by
  constructor
  · intro h
    have sep := (separates_iff legacy retained sameSerial d first · hf)
    obtain ⟨a, b, c, l, _⟩ := (sep lo).mp (h first lo (by omega) hd (by omega) hp)
    obtain ⟨_, _, _, _, u⟩ := (sep hi).mp (h first hi (by omega) hd hp (by omega))
    exact ⟨a, b, c, l, u⟩
  · rintro ⟨a, b, c, l, u⟩ r p hr _ hl hu
    apply (separates_iff legacy retained sameSerial d r p (by omega)).mpr
    exact ⟨a, b, c, by omega, by omega⟩

end SessionRenewal
