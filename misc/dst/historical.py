#!/usr/bin/env python3
"""Compare historical protocol failures with their adjacent fixes on Ogilvie on Linux."""

import argparse
import json
import os
from pathlib import Path
import subprocess
import time
from collections import defaultdict

from experiments import batch, digest, publish
import fixtures


def campaign(out, key, case, stage, seed, mode, limit, args):
    test = fixtures.TESTS[case]
    binary = out / f"{fixtures.target(case)}-{stage}"
    env = dict(os.environ, BRIEF_DST_SEED=str(seed), BRIEF_DST_SECS=str(args.seconds))
    # A time-limited campaign must not start with history from the
    # equal-trial comparison on that same seed.
    corpus = out / ("corpus-" + limit if mode == "warm" else "corpus")
    workload = [out / "runner", "-db", corpus, "-bin", binary,
                "-run", "^" + test + "$", "-seed", str(seed), "-timeout", "3m"]
    policy = {"baseline": "fifo", "warm": "auto"}.get(mode, mode)
    trials = 1 if mode == "baseline" else args.trials if limit == "trials" else 100000
    report = out / (key + ".json")
    flags = ["-ids", "-report", report, "-policy", policy, "-trials", str(trials),
             "-workers", "1", "-checkpoint-kib", "0",
             "-max-squeeze", str(args.max_squeeze), "-fanout", "6",
             "-resume", out / (key + ".batch"), "-resume-key", key]
    if mode != "warm":
        flags.append("-fresh")
    if limit == "wall":
        flags += ["-wall", f"{args.wall_ms}ms"]

    with (out / (key + ".log")).open("a") as log:
        def call(*cmd):
            return subprocess.run([*workload, *cmd], cwd=out, env=env, stderr=log,
                                  stdout=subprocess.PIPE, text=True, check=True, timeout=210).stdout

        begin = time.monotonic_ns()
        outcome = dict(case=case, stage=stage, seed=seed, mode=mode, budget=limit,
                       report=report.name, findings={}, inconclusive=[])
        try:
            ids = json.loads(call(*flags, "campaign"))
        except (subprocess.TimeoutExpired, subprocess.CalledProcessError):
            if report.exists() and json.loads(report.read_text()).get("TimedOut"):
                outcome["inconclusive"].append("runner timeout")
                return outcome
            raise
        stats = json.loads(report.read_text())
        if (stats["Test"] != test or stats["Seed"] != seed or ids != stats["IDs"]
                or stats["Policy"] != policy or not 1 <= stats["Trials"] <= trials):
            raise ValueError("campaign identity mismatch")
        outcome.update(elapsedNS=time.monotonic_ns()-begin, stats=stats)
        if stats.get("Skipped"):
            outcome["inconclusive"].append("skipped")
        for bug in ids:
            signature = json.loads(call("inspect", bug))["Signature"]
            if signature in outcome["findings"]:
                continue
            expected = '"linearizable history"' if case == "brief" else '"quorum before acknowledgement"'
            if not signature.startswith(expected):
                outcome["inconclusive"].append(signature)
                continue
            evidence = {"id": bug, "replayed": False}
            outcome["findings"][signature] = evidence
            try:
                call("replay", bug)
                reduced = json.loads(call("-trials", "12", "reduce", bug))[0]
                if json.loads(call("inspect", reduced))["Signature"] != signature:
                    raise ValueError("reduction changed failure")
                call("replay", reduced)
                evidence.update(replayed=True, reduced=reduced)
            except (subprocess.CalledProcessError, subprocess.TimeoutExpired):
                outcome["inconclusive"].append("replay or reduction failed")
        return outcome


def summarize(rows):
    baseline = {(r["case"], r["stage"], r["seed"]): r for r in rows if r["mode"] == "baseline"}
    groups = defaultdict(list)
    for r in rows:
        groups[r["case"], r["stage"], r["budget"], r["mode"]].append(r)
    result = []
    for (case, stage, budget, mode), group in sorted(groups.items()):
        summary = dict(case=case, stage=stage, budget=budget, mode=mode, solved=[], missed=[],
                       inconclusive=[], baselineMissed=[], trials=0, wallNS=0, swaps=0)
        for r in group:
            s = r.get("stats", {})
            summary["trials"] += s.get("Trials", 0)
            summary["wallNS"] += s.get("WallNS", 0)
            summary["swaps"] += s.get("SchedulerSwaps", 0)
            seed = r["seed"]
            if r["inconclusive"]:
                summary["inconclusive"].append(seed)
            elif r["findings"]:
                summary["solved"].append(dict(seed=seed, trial=s["FirstFailureTrial"], ns=s["FirstFailureNS"]))
                control = baseline[case, stage, seed]
                if not control["findings"] and not control["inconclusive"]:
                    summary["baselineMissed"].append(seed)
            else:
                summary["missed"].append(seed)
        result.append(summary)
    return result


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument("--rpc-hybrid", type=Path, required=True)
    p.add_argument("--output", type=Path, required=True)
    p.add_argument("--resume", action="store_true")
    p.add_argument("--cases", nargs="+", choices=fixtures.TESTS, default=list(fixtures.TESTS))
    p.add_argument("--seeds", type=int, nargs="+", default=[1101, 1102])
    p.add_argument("--seconds", type=int, default=2, help="simulated seconds per Brief run")
    p.add_argument("--trials", type=int, default=8)
    p.add_argument("--wall-ms", type=int, default=3000, help="also compare equal time, zero disables")
    p.add_argument("--max-squeeze", type=int, default=1)
    args = p.parse_args()
    if (len(set(args.seeds)) != len(args.seeds) or len(set(args.cases)) != len(args.cases)
            or not all(0 < v < 2**63 for v in args.seeds) or not 0 < args.trials <= 100000
            or not 0 <= args.wall_ms < 180000 or args.seconds < 1 or not 1 <= args.max_squeeze <= 32):
        p.error("invalid budget or duplicate case/seed")
    out = args.output.resolve()
    spec = dict(version=1, seeds=args.seeds, cases=args.cases, trials=args.trials,
                seconds=args.seconds, wallMS=args.wall_ms, maxSqueeze=args.max_squeeze,
                revisions=fixtures.REVISIONS, script=digest(Path(__file__)), adapter=digest(Path(fixtures.__file__)))
    executables = ["runner"] + [f"{fixtures.target(case)}-{stage}" for case in args.cases
                                for stage in ("before", "after")]
    with batch(out, args.resume, spec, executables,
               lambda: fixtures.build(args.rpc_hybrid, out, args.cases)) as ledger:
        for seed in args.seeds:
            for case in args.cases:
                for stage in ("before", "after"):
                    for limit in ["trials"] + (["wall"] if args.wall_ms else []):
                        modes = ["fifo", "uniform", "mixed", "auto", "warm"]
                        if limit == "trials":
                            modes.insert(0, "baseline")
                        for mode in modes:
                            key = f"{case}-{stage}-{seed}-{limit}-{mode}"
                            ledger.row(key, lambda: campaign(out, key, case, stage, seed, mode, limit, args))
        ledger.finish()
        summary = summarize(ledger.rows)
        publish(out / "summary.json", json.dumps(summary, indent=2) + "\n")
        if any(row["inconclusive"] or (row["stage"] == "after" and row["findings"]) or
               (row["case"] == "tube" and row["stage"] == "before" and
                row["mode"] == "baseline" and not row["findings"]) for row in ledger.rows):
            raise SystemExit("unexpected or inconclusive results, inspect trials.jsonl")


if __name__ == "__main__":
    main()
