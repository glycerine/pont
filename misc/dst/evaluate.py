#!/usr/bin/env python3
"""Run the held-out workload matrix with a local Pont build and Tube checkout."""
import argparse
import hashlib
import json
import os
import platform
from collections import defaultdict
from pathlib import Path
import subprocess
import time


def summarize(output):
    groups = defaultdict(list)
    with (output / "trials.jsonl").open() as ledger:
        for line in ledger:
            row = json.loads(line)
            groups[row["test"], row["policy"]].append(row)
    summary = []
    for (test, policy), rows in sorted(groups.items()):
        solved = [r for r in rows if r["findings"]]
        signatures = {sig for row in rows for sig, v in row["findings"].items() if v["replayed"]}
        states = sum(r["CoverPoints"] for r in rows)
        elapsed = sum(r["elapsedNS"] for r in rows)
        summary.append(dict(test=test, policy=policy, campaigns=len(rows),
                            trials=sum(r["Trials"] for r in rows),
                            solvedSeeds=len(solved), reproducedSignatures=sorted(signatures),
                            firstTrialMean=(sum(r["FirstFailureTrial"] for r in solved) / len(solved)
                                            if solved else None),
                            firstFailureNSMean=(sum(r["FirstFailureNS"] for r in solved) / len(solved)
                                                if solved else None),
                            combinedTrials=sum(r["CombinedTrials"] for r in rows),
                            maxDepth=max(r["MaxDepth"] for r in rows),
                            wallNS=elapsed, coverPoints=states,
                            nsPerCoveragePoint=elapsed / states if states else None))
    (output / "summary.json").write_text(json.dumps(summary, indent=2) + "\n")


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--tube", type=Path, required=True, help="rpc25519 checkout")
    parser.add_argument("--output", type=Path, required=True, help="new report directory")
    variant = parser.add_mutually_exclusive_group()
    variant.add_argument("--paired-baseline", action="store_true",
                         help="run the default queue on the same seeds as --bounded")
    variant.add_argument("--bounded", action="store_true",
                        help="run the six-child comparison on fresh seeds 3001 to 3004")
    args = parser.parse_args()
    seeds = range(3001, 3005) if args.bounded or args.paired_baseline else range(2003, 2019)
    fanout = 6 if args.bounded else 0
    output = args.output.resolve()
    output.mkdir(parents=True, exist_ok=False)
    root = Path(__file__).resolve().parents[2]
    module = root / "misc/dst"
    env = dict(os.environ, GOROOT=str(root), CGO_ENABLED="0")
    go = root / "bin/go"

    def build(cwd, *arguments):
        subprocess.run([go, *arguments], cwd=cwd, env=env, check=True)

    build(module, "build", "-o", output / "runner", ".")
    build(root / "src", "test", "-c", "-o", output / "rpc", "../misc/dsim/rpc_test.go",
          "../misc/dsim/explore_test.go")
    build(args.tube, "test", "-tags=synctest", "-c", "-o", output / "tube",
          root / "misc/dsim/tubeprobe/cluster_test.go")

    manifest = {"platform": platform.platform(),
                "pontVersion": subprocess.check_output([go, "version"], env=env, text=True).strip(),
                "executables": {name: hashlib.sha256((output / name).read_bytes()).hexdigest()
                                for name in ("rpc", "tube", "runner")}}
    (output / "manifest.json").write_text(json.dumps(manifest, indent=2) + "\n")

    runner = [output / "runner", "-db", output / "corpus"]
    policies = ["uniform", "coverage", "hints", "ucb", "mixed", "fifo", "linucb", "auto"]
    targets = [("rpc", "TestForkRPC"), ("tube", "TestCluster"), ("tube", "TestRecovery")]
    with (output / "trials.jsonl").open("x", buffering=1) as ledger:
        for seed in seeds:
            for binary, test in targets:
                # Rotate execution order to distribute host load across policies.
                shift = seed % len(policies)
                for mode in policies[shift:] + policies[:shift]:
                    command = runner + ["-bin", output / binary, "-run", test,
                                        "-timeout", "60s", "-seed", str(seed)]
                    log = output / f"{test}-{seed}-{mode}.log"
                    report = log.with_suffix(".json")
                    start = time.monotonic_ns()
                    with log.open("w") as stream:
                        run = subprocess.run(command + ["-fresh", "-policy", mode, "-trials", "24",
                                                        "-fanout", str(fanout), "-report", report, "-ids", "campaign"],
                                             cwd=output, env=env, stderr=stream,
                                             stdout=subprocess.PIPE, check=True)
                    elapsed = time.monotonic_ns() - start
                    stats = json.loads(report.read_text())
                    if (stats["Seed"] != seed or stats["Policy"] != mode
                            or stats["Trials"] != 24 or stats["Fanout"] != fanout):
                        raise RuntimeError(f"unexpected campaign budget or identity in {report}")
                    findings = {}
                    for bug in json.loads(run.stdout):
                        meta = json.loads(subprocess.check_output(runner + ["inspect", bug], env=env))
                        signature = meta["Signature"]
                        if signature not in findings:
                            with log.open("a") as stream:
                                replay = subprocess.run(command + ["replay", bug], env=env,
                                                        stdout=stream, stderr=stream)
                            findings[signature] = {"id": bug, "replayed": replay.returncode == 0}
                    if len(findings) != stats["DistinctFailures"]:
                        raise RuntimeError(f"missing archived signature in {report}")
                    row = dict(test=test, seed=seed, policy=mode, elapsedNS=elapsed,
                               findings=findings, **stats)
                    print(json.dumps(row), file=ledger)
                    if any(not record["replayed"] for record in findings.values()):
                        raise RuntimeError(f"replay diverged; see {log}")

    summarize(output)


if __name__ == "__main__":
    main()
