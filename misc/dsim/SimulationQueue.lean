-- Copyright 2026 The Pont Authors. All rights reserved.
-- Use of this source code is governed by a BSD-style license.
--
-- Model of the local run queue in runtime/proc.go for a single owner,
-- no stealing and no runnext. Lists represent the live ring slots in
-- head-to-tail order and the linked overflow queue. The model assumes
-- atomic queue operations and correct ring indexing and pointer updates.
import Std

namespace SimulationQueue

structure Queue (α : Type) where
  ring : List α
  extra : List α

variable {α : Type}

def valid (q : Queue α) : Prop :=
  q.ring.length ≤ 256 ∧ (q.extra ≠ [] → q.ring.length = 256)

def contents (q : Queue α) := q.ring ++ q.extra

def put (q : Queue α) (x : α) : Queue α :=
  if q.ring.length < 256 then ⟨q.ring ++ [x], q.extra⟩
  else ⟨q.ring, q.extra ++ [x]⟩

def get : Queue α → Option α × Queue α
  | ⟨[], e⟩ => (none, ⟨[], e⟩)
  | ⟨x :: xs, []⟩ => (some x, ⟨xs, []⟩)
  | ⟨x :: xs, y :: ys⟩ => (some x, ⟨xs ++ [y], ys⟩)

theorem put_spec (q : Queue α) (x : α) (h : valid q) :
    valid (put q x) ∧ contents (put q x) = contents q ++ [x] := by
  obtain ⟨bound, full⟩ := h
  unfold put
  split
  · have empty : q.extra = [] := by
      apply Classical.byContradiction
      intro hn
      have := full hn
      omega
    simp [valid, contents, empty]
    omega
  · have eq : q.ring.length = 256 := by omega
    simp [valid, contents, eq]

theorem get_spec (q : Queue α) (h : valid q) :
    valid (get q).2 ∧ (get q).1 = (contents q).head? ∧
    contents (get q).2 = (contents q).tail := by
  rcases q with ⟨_ | ⟨x,xs⟩, _ | ⟨y,ys⟩⟩ <;>
    simp [valid, contents, get] at h ⊢ <;> omega

-- A batch appends the same FIFO sequence as successive puts.
theorem batch_spec (q : Queue α) (xs : List α) (h : valid q) :
    valid (xs.foldl put q) ∧ contents (xs.foldl put q) = contents q ++ xs := by
  induction xs generalizing q with
  | nil => simp [h]
  | cons x xs ih =>
    obtain ⟨ok, eq⟩ := put_spec q x h
    obtain ⟨ok', eq'⟩ := ih (put q x) ok
    simp [ok', eq', eq]

-- Exhaustively dispatch a finite queue, including internal work.
def drain : Nat → Queue α → List α
  | 0, _ => []
  | n+1, q => (get q).1.toList ++ drain n (get q).2

theorem drain_spec (q : Queue α) (h : valid q) (n : Nat)
    (enough : (contents q).length ≤ n) : drain n q = contents q := by
  induction n generalizing q with
  | zero =>
    simp at enough
    simp [drain, enough]
  | succ n ih =>
    obtain ⟨ok, head, tail⟩ := get_spec q h
    have bound : (contents (get q).2).length ≤ n := by
      rw [tail, List.length_tail]
      omega
    rw [drain, ih _ ok bound, head, tail]
    cases contents q <;> rfl

-- For two arbitrary batches with identical user submissions, any number
-- and placement of internal jobs preserves the observable dispatch trace.
-- This assumes internal jobs have no other effects on user work.
theorem replay (user : α → Bool) (a b : List α)
    (same : a.filter user = b.filter user) :
    let run := fun xs : List α => (drain xs.length (xs.foldl put ⟨[], []⟩)).filter user
    run a = run b := by
  have spec (xs : List α) : drain xs.length (xs.foldl put ⟨[], []⟩) = xs := by
    obtain ⟨ok, eq⟩ := batch_spec (⟨[], []⟩ : Queue α) xs (by simp [valid])
    simp [contents] at eq
    rw [drain_spec _ ok]
    · exact eq
    · simp [contents, eq]
  simp [spec, same]

end SimulationQueue
