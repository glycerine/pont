# Copyright 2026 The Pont Authors. All rights reserved.
# Use of this source code is governed by a BSD-style license.

"""Run the compiled -onethread runtime test binary across 256 startup seeds."""

import os
import subprocess
import sys

TEST = "TestDsimProcessReplay"


def trace(binary, seed, gc, host=False):
    env = os.environ.copy()
    env.pop("GODEBUG", None)
    env.update(GO_DSIM_TEST_CHILD=TEST, GO_DSIM_SEED=str(seed), GOGC=gc,
               GO_DSIM_HOST_DRAWS="1" if host else "0")
    data = subprocess.check_output(
        [binary, "-test.run=^" + TEST + "$", "-test.timeout=5s"],
        env=env, timeout=7,
    )
    lines = data.splitlines()
    if len(lines) != 1501 or lines[-1] != b"PASS":
        raise ValueError(f"seed {seed}, GOGC={gc}: incomplete trace")
    return lines[:-1]


def main(binary):
    orders = set()
    for seed in range(256):
        baseline = trace(binary, seed, "100")
        for gc, host in (("10", False), ("off", False), ("100", True)):
            other = trace(binary, seed, gc, host)
            for i, (a, b) in enumerate(zip(baseline, other)):
                if a != b:
                    raise ValueError(
                        f"seed {seed}, GOGC={gc}, host={host}, event {i}: {a!r} vs {b!r}"
                    )
        orders.add(tuple(line.split()[1] for line in baseline
                         if line.startswith(b"timer ")))
    if len(orders) != 256:
        raise ValueError(f"only {len(orders)} distinct timer orders")
    print("256 seeds, 1024 processes, 1500 events per process, 256 timer orders")


if __name__ == "__main__":
    main(sys.argv[1])
