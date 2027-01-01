; Copyright 2026 The Ogilvie Authors. All rights reserved.
; Use of this source code is governed by a BSD-style
; license that can be found in the LICENSE file.

; Offline design experiment for DST.md. Run with g3 -smt2 SessionRenewal.smt2.
; A and B first apply the same logged read stamped r. Only A could have
; retained an earlier lease-read reply. An unrelated entry advances both
; GC clocks to p. Expiry includes equality. Creation is at 0, duration 8.
(set-logic QF_LIA)
(declare-const retained Bool)
(declare-const sameSerial Bool)
(declare-const retry Int)
(declare-const pulse Int)
(define-fun legal () Bool (and (<= 4 retry) (< retry 8) (< retry pulse)))

; The old rule skips renewal on a cache hit. The corrected rule knows
; that a local reply cannot stand in for the first application of a read.
(define-fun separates ((legacy Bool) (r Int) (p Int)) Bool
  (let ((endA (ite (and legacy retained sameSerial) 8 (+ r 8)))
        (endB (+ r 8)))
    (xor (< p endA) (< p endB))))

; Find adjacent alternative pulses that expose the onset of disagreement.
(push 1)
(assert legal)
(assert (< retry (- pulse 1)))
(assert (not (separates true retry (- pulse 1))))
(assert (separates true retry pulse))
(check-sat)
(get-value (retained sameSerial pulse))
(pop 1)

; Can any allowed pulse distinguish the replicas under the corrected rule?
(push 1)
(assert legal)
(assert (separates false retry pulse))
(check-sat)
(pop 1)

; Choose one stimulus before learning when the retry will be logged.
; Check both endpoints of the jitter interval at the earliest retry.
; SessionRenewal.lean proves why this covers all intervening pulses
; and later retries in the window. The pulse must follow every retry.
(define-fun robust ((j Int)) Bool
  (and (> (- pulse j) 7)
       (separates true 4 (- pulse j))
       (separates true 4 (+ pulse j))))
(push 1)
(assert (robust 1))
(check-sat)
(get-value (pulse))
(pop 1)
(push 1)
(assert (robust 2))
(check-sat)
(pop 1)

; G3 extension. A different history waits at least three ticks from
; tick 1 before attempting its only local read. Can a later retry
; expose the bug? Summarize why this fails at each component boundary.
(declare-const now Int)
(declare-const pause Int)
(declare-const readAt Int)
(compute-interpolant
  (interp (and (interp (and (= now (+ 1 pause)) (>= pause 3)))
               (>= readAt now) (=> retained (< readAt 4))))
  (and legal (separates true retry pulse)))
