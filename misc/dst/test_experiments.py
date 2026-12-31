# Copyright 2026 The Pont Authors. All rights reserved.
# Use of this source code is governed by a BSD-style license.

import json
from pathlib import Path
import tempfile
import unittest
from unittest.mock import patch

from experiments import batch
import historical


class TestExperiments(unittest.TestCase):
    def setUp(self):
        tmp = tempfile.TemporaryDirectory()
        self.addCleanup(tmp.cleanup)
        self.out = Path(tmp.name) / "experiment"

    def open(self, resume=True, seed=1):
        def build():
            self.assertFalse(resume)
            (self.out / "binary").write_bytes(b"build")

        return batch(self.out, resume, {"seed": seed}, ["binary"], build)

    def test_resume(self):
        with self.assertRaises(InterruptedError):
            with self.open(False) as ledger:
                ledger.row("first", lambda: dict(n=1))
                with self.assertRaises(BlockingIOError):
                    with self.open():
                        self.fail("duplicate writer")
                ledger.row("second", lambda: (_ for _ in ()).throw(InterruptedError()))
        with self.open() as ledger:
            ledger.row("first", lambda: self.fail("work repeated"))
            ledger.row("second", lambda: dict(n=2))
            ledger.finish()
        rows = [json.loads(s) for s in (self.out / "trials.jsonl").read_text().splitlines()]
        self.assertEqual(rows, [{"n": 1}, {"n": 2}])
        with self.assertRaises(ValueError), self.open(seed=2):
            pass
        p = self.out / "completed" / "first.json"
        p.write_bytes(p.read_bytes()[:-1])
        with self.assertRaises(ValueError), self.open() as ledger:
            ledger.row("first", lambda: self.fail("corruption ignored"))
        (self.out / "binary").write_bytes(b"changed")
        with self.assertRaises(ValueError), self.open():
            pass

    def test_publication(self):
        with self.open(False) as ledger, patch("experiments.os.replace", side_effect=OSError):
            with self.assertRaises(OSError):
                ledger.row("first", lambda: 1)
            self.assertEqual(ledger.rows, [])
            self.assertFalse(list((self.out / "completed").iterdir()))
        with self.open() as ledger:
            self.assertEqual(ledger.row("first", lambda: 2), 2)

    def test_baseline(self):
        rows = []
        for seed in range(4):
            for mode in ("baseline", "auto"):
                rows.append(dict(case="tube", stage="before", budget="trials", mode=mode,
                                 seed=seed, findings={"x": True} if mode == "auto" or seed == 1 else {},
                                 inconclusive=["timeout"] if (mode, seed) in (("baseline", 2), ("auto", 3)) else [],
                                 stats=dict(FirstFailureTrial=2, FirstFailureNS=3)))
        auto = next(r for r in historical.summarize(rows) if r["mode"] == "auto")
        self.assertEqual(auto["baselineMissed"], [0])
        self.assertEqual(auto["inconclusive"], [3])
        self.assertEqual(len(auto["solved"]), 3)


if __name__ == "__main__":
    unittest.main()
