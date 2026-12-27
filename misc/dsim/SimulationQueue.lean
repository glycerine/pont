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

-- Dynamic dispatch. None is an internal job. A user job may update
-- arbitrary state (including virtual time and RNG state) and submit more
-- jobs. The transition function is a hypothesis about the workload.
variable {σ : Type}

def visible (q : Queue (Option α)) := (contents q).filterMap id

-- Reference scheduler with no housekeeping jobs or queue capacity bound.
def reference (step : σ → α → σ × List α) : Nat → σ → List α → List α
  | 0, _, _ => []
  | _+1, _, [] => []
  | n+1, s, x::xs =>
    x :: reference step n (step s x).1 (xs ++ (step s x).2)

-- A run may insert internal jobs at any point. The user batch may also
-- contain arbitrarily interspersed internal jobs. Prefixes can end anywhere.
inductive Run (step : σ → α → σ × List α) :
    Queue (Option α) → σ → List α → Prop where
  | stop (q s) : Run step q s []
  | insert {q s trace} : Run step (put q none) s trace → Run step q s trace
  | internal {q s trace} : (contents q).head? = some none →
      Run step (get q).2 s trace → Run step q s trace
  | user {q s trace x} (jobs : List (Option α)) :
      (contents q).head? = some (some x) →
      jobs.filterMap id = (step s x).2 →
      Run step (jobs.foldl put (get q).2) (step s x).1 trace →
      Run step q s (x :: trace)

theorem refine {step : σ → α → σ × List α} {q s trace}
    (r : Run step q s trace) (h : valid q) :
    trace = reference step trace.length s (visible q) := by
  induction r with
  | stop => rfl
  | insert _ ih =>
    obtain ⟨ok, eq⟩ := put_spec _ none h
    simpa [visible, eq] using ih ok
  | internal head _ ih =>
    obtain ⟨ok, _, tail⟩ := get_spec _ h
    obtain ⟨xs, eq⟩ := List.head?_eq_some_iff.mp head
    simpa [visible, tail, eq] using ih ok
  | user jobs head emitted _ ih =>
    obtain ⟨ok, _, tail⟩ := get_spec _ h
    obtain ⟨ok', batch⟩ := batch_spec _ jobs ok
    obtain ⟨xs, eq⟩ := List.head?_eq_some_iff.mp head
    simp [visible, eq, reference]
    simpa [visible, batch, tail, eq, emitted] using ih ok'

-- Equal-length observable prefixes agree regardless of the number and
-- scheduling of internal jobs. This is a safety result, not a liveness claim.
theorem dynamic_replay {step : σ → α → σ × List α} {a b s u v}
    (ha : valid a) (hb : valid b) (same : visible a = visible b)
    (ra : Run step a s u) (rb : Run step b s v) (len : u.length = v.length) :
    u = v := by
  exact (refine ra ha).trans (by rw [len, same]; exact (refine rb hb).symm)

end SimulationQueue
