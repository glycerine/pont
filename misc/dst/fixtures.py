"""Build pinned in-memory historical controls without touching the developer's checkout."""

import os
from pathlib import Path
import subprocess
import tarfile
import tempfile

ROOT = Path(__file__).resolve().parents[2]
REVISIONS = {
    "tube": ("c8892f527a27e6e8daee625c0d5e4ceed683c872", "2f7a76b0faff8e293aa6952fc16a2c268d0e5f4a"),
    "brief": ("72da4659c6b05aa45a28b21702cd0d62b15bcfb6", "2f76eacdedaea13e49a3fdb9f121052e98b44349"),
}
TESTS = {
    "tube": "Test1007_reconfig_ack_waits_for_new_config_commit",
    "partition": "TestPartitionOrder",
    "brief": "TestDST_PerDocLinearizable",
}


def adapt_brief(src):
    # Only the real disk transport depends on cgo. The in-memory test must
    # never invoke it. Fail loudly if it does, even on the fixed build.
    transport = src / "tube/storesync"
    transport.rename(src / "storesync.original")
    transport.mkdir()
    (transport / "off.go").write_text("""package storesync
import "time"
const Timeout = 6*time.Hour
type Gate struct{}
func (*Gate) Expect(string){panic("unexpected disk transfer")}
func Listen(...any) error {panic("unexpected disk transfer")}
func Push(...any) (int64,error) {panic("unexpected disk transfer")}
func Discard(string){panic("unexpected disk transfer")}
""")
    # Both commits include three additional tests which refer to APIs
    # introduced by the fix. Build just the common simulation and helper.
    # Avoid writing the HTML failure visualization from forked workers.
    path = src / "tube/brief_full_text_search/dst_test.go"
    text = path.read_text()
    helper = text.split("// dstReadYourWrites writes")[1].split("// ---- regressions")[0]
    text = text.split("res, info := porc.CheckOperationsVerbose")[0]
    text = text.replace('"errors"', '"testing/explore"').replace('"strings"', '')
    path.write_text(text + """res, _ := porc.CheckOperationsVerbose(model, H.ops, time.Minute)
    explore.Always("checker completed", res != porc.Unknown)
    explore.Always("linearizable history", res != porc.Illegal)
}
// dstReadYourWrites writes""" + helper)


def adapt_tube(src, repo):
    # The regression was committed together with the fix. Keep the original
    # forced partition as a positive control. The second fixture lets a
    # contested dequeue choose whether the partition precedes removal.
    source = subprocess.check_output(["git", "show", REVISIONS["tube"][1] + ":tube/specular_test.go"],
                                     cwd=repo, text=True)
    source = source.replace('import (', 'import (\n "testing/explore"', 1)
    source = source.replace('t.Fatalf("Bug 7:', 'explore.Always("quorum before acknowledgement", false)\n t.Fatalf("Bug 7:')
    start = "func " + TESTS["tube"]
    body = source[source.index(start):].replace(start, "func " + TESTS["partition"])
    cut = "c.DeafDrop(map[int]float64{1: 1.0, 2: 1.0}, nil)"
    if body.count(cut) != 1 or body.count("if err == nil {") != 1:
        raise ValueError("unexpected reconfiguration fixture")
    body = body.replace("c, _, leadi, _ :=", """order := make(chan bool, 2)
        go func(){ order <- false }()
        go func(){ order <- true }()
        partitionFirst := <-order
        <-order
        c, _, leadi, _ :=""")
    body = body.replace(cut, "if partitionFirst { " + cut + " }")
    body = body.replace("if err == nil {", "if partitionFirst && err == nil {")
    (src / "tube/specular_test.go").write_text(source + "\n" + body)


def build(repo, output, cases):
    env = dict(os.environ, GOROOT=str(ROOT), CGO_ENABLED="0", GOENV="off",
               GOFLAGS="", GOWORK="off", GO111MODULE="on")
    go = ROOT / "bin/go"
    subprocess.run([go, "build", "-buildvcs=false", "-o", output / "runner", "."],
                   cwd=ROOT / "misc/dst", env=env, check=True)
    for kind in sorted({target(case) for case in cases}):
        for stage, rev in zip(("before", "after"), REVISIONS[kind]):
            with tempfile.TemporaryDirectory() as tmp:
                src = Path(tmp)
                with subprocess.Popen(["git", "archive", rev], cwd=repo, stdout=subprocess.PIPE) as proc:
                    with tarfile.open(fileobj=proc.stdout, mode="r|") as archive:
                        archive.extractall(src, filter="data")
                    if proc.wait():
                        raise RuntimeError("could not extract " + rev)
                if kind == "brief":
                    adapt_brief(src)
                    package = "./tube/brief_full_text_search"
                else:
                    adapt_tube(src, repo)
                    package = "./tube"
                subprocess.run([go, "test", "-c", "-mod=readonly", "-buildvcs=false",
                                "-tags=synctest", "-covermode=atomic", "-coverpkg=" + package,
                                "-o", output / f"{kind}-{stage}", package],
                               cwd=src, env=env, check=True)


def target(case):
    return "tube" if case == "partition" else case
