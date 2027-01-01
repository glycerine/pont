#!/usr/bin/env bash
# Soak a fixed build. Save logs and a completed-iteration ledger on failure.
set -euo pipefail
# Parse the whole run before building. An edit to this file during a long
# test must not change which checks Bash reads after the loop.
{
GOROOT="$(cd "$(dirname "$0")/../.." && pwd -P)"
export GOROOT CGO_ENABLED=0
export PATH="$GOROOT/bin:$PATH"
# Only the dedicated invocations below should run the opt-in experiments.
unset PONT_CHECKPOINT_KIB PONT_THOUSAND_GATES
unset PONT_WORKERS PONT_ROTATION PONT_MAX_SQUEEZE PONT_QUANTUM PONT_QUANTA PONT_FANOUT PONT_CHECKPOINT_SOAK PONT_HELD_OUT PONT_CONTROL_DIR PONT_CAMPAIGN_WALL GO_DSIM_SEED PONT_LEARNING_BUILD PONT_TRACE_CHUNKS PONT_POLICY
seconds=${1:-3600}
[[ $seconds =~ ^[1-9][0-9]*$ ]] || exit 2
out=$(mktemp -d "${TMPDIR:-/tmp}/pont-soak.XXXXXXXX")
echo "$out"
exec >"$out/log" 2>&1
cd "$GOROOT/src"
go test -count=1 -timeout=2m -run '^Test(Dsim|Onethread|LockOSThreadNesting|CoroLockOSThread|Sizeof|SelectFairness|SelfSelect|ThreadExhaustion|SignalDuringExec|SignalM|ReadMetricsSched|SchedPauseMetrics|NewOSProc0|PanicNil|EntersyscallSTW|TimerFairness)' runtime
go test -count=1 -tags=synctest -timeout=2m -run '^TestDsim' runtime
go test -count=1 -run '^TestDependencies$' go/build
go test -count=1 -buildmode=pie -timeout=2m testing/explore
go test -count=1 -timeout=2m testing/synctest
go vet testing/explore
go test -c -o "$out/explore" testing/explore
go test -c -o "$out/rpc" ../misc/dsim/{rpc,explore}_test.go
cd "$GOROOT/misc/dst"
go test -count=1 -timeout=2m ./...
go vet ./...
python3 -B -m unittest -q test_experiments
go build -o "$out/runner" .
go test -c -tags=pontfixture -o "$out/batch.test" ./test_vectors/batch
go test -c -o "$out/demo" ./demo
if [[ -n ${RPC25519:-} ]]; then
 # Match evaluate.py's physical working directory even for a symlinked
 # checkout. The compiler embeds source paths in the replay identity.
 (cd -P "$RPC25519" && go test -c -tags=synctest -o "$out/tube" "$GOROOT/misc/dsim/tubeprobe/cluster_test.go")
fi
cd "$out"
record_replay_probe() {
 local binary=$1 test_name=$2 seed=$3 archive=$4
 local args=(-db corpus -bin "$binary" -run "^$test_name$" -seed "$seed" -timeout 90s)
 ./runner "${args[@]}" record "$archive"
 # Reproducing a crash or a truncated timeout is valid replay, but it
 # cannot qualify a probe that should run through its final assertions.
 python3 - "$archive" "$test_name" "$seed" <<'PYTHON'
import gzip, json, struct, sys
path, name, seed = sys.argv[1:]
with open(path, "rb") as f:
    header = f.readline()
    if header not in (b"PONT2\n", b"PONT3\n"):
        raise SystemExit(f"unexpected archive format in {path}")
    with gzip.GzipFile(fileobj=f) as data:
        if header == b"PONT3\n":
            words, choices = struct.unpack("<QQ", data.read(16))
            data.seek(words * 8, 1)
            for _ in range(choices):
                count = struct.unpack("<6Q", data.read(48))[-1]
                data.seek(count * 8, 1)
        archive = json.load(data)
        if header == b"PONT3\n":
            archive["Result"]["Trace"] = words
r = archive["Result"]
failures = [e["Name"] for e in r["Events"] or [] if e["Kind"] == "failure"]
if (archive["Test"] != name or archive["Seed"] != int(seed) or
        r["Status"] or r["TimedOut"] or failures or not r["Trace"] or not r["Events"]):
    raise SystemExit(f"{name} seed {seed}: status={r['Status']} timeout={r['TimedOut']} failures={failures}")
PYTHON
 ./runner "${args[@]}" replay "$archive"
}
# Check parallel execution and rebuilding a report from durable per-test results.
batch_args=(-db corpus -bin ./batch.test -max-squeeze 4 -quanta 65536,16384 -rotation short -trials 12 -resume batch -ids)
./runner "${batch_args[@]}" -jobs 2 -report batch-first.json campaign >batch-first.ids
./runner "${batch_args[@]}" -jobs 1 -report batch-again.json campaign >batch-again.ids
cmp batch-first.json batch-again.json
cmp batch-first.ids batch-again.ids
python3 - <<'PYTHON'
import json
rows = json.load(open("batch-first.json"))
if ([r["Test"] for r in rows] != ["TestA", "TestB"] or
        any(not r["IDs"] or not r["Stats"]["SchedulerSwaps"] or
            r["Stats"]["Rotation"] != "short" for r in rows)):
    raise SystemExit("incomplete parallel campaign")
PYTHON
# Exercise a forced GC across the automatic probe and explicit replay. A
# variable number of background scavenger yields used to change this queue.
record_replay_probe ./rpc TestForkRPC 1010 rpc.pont
# Check a full three-stage search and replay its result without a pool.
./runner -db corpus -bin ./demo -run '^TestThreeRareEvents$' -seed 42 -fresh \
 -workers 4 -checkpoint-kib 65536 -trials 3001 -timeout 90s -report stages.json campaign
stage_id=$(python3 - <<'PYTHON'
import json
s = json.load(open("stages.json"))
if (s["GuidedPromotions"] != 2 or s["CheckpointAdvances"] != 1 or
        s["PeakInFlight"] != 4 or not s["Resumes"] or len(s["IDs"]) != 1):
    raise SystemExit("incomplete staged search")
print(s["IDs"][0])
PYTHON
)
./runner -db corpus -bin ./demo replay "$stage_id"
PONT_HELD_OUT=1 ./explore -test.run='^TestHeldOut(Policies|Cooperative|Quanta|Guidance|Training|Rotation)$' -test.v -test.timeout=10m
sha256sum explore runner rpc demo batch.test > builds.sha256
if [[ -f tube ]]; then sha256sum tube >> builds.sha256; fi
# Long-lived serial and cooperative checkpoints reveal leaks that
# restarting the workload executable on each iteration would hide.
PONT_CHECKPOINT_SOAK="${seconds}s" ./explore -test.run='^TestCheckpointSoak$' -test.v \
 -test.timeout="$((seconds+120))s" > checkpoint.log 2>&1 &
checkpoint_pid=$!
PONT_CHECKPOINT_SOAK="${seconds}s" ./explore -test.run='^TestCooperativePromotionSoak$' -test.v \
 -test.timeout="$((seconds+120))s" > promotion.log 2>&1 &
promotion_pid=$!
stop_checkpoint_soak() {
 local pid
 for pid in "$checkpoint_pid" "$promotion_pid"; do
   if jobs -pr | grep -Fxq "$pid"; then
     kill "$pid" 2>/dev/null || true
     wait "$pid" || true
   fi
 done
}
trap stop_checkpoint_soak EXIT
start=$SECONDS
iteration=0
while (( SECONDS-start < seconds )); do
 if ! kill -0 "$checkpoint_pid" 2>/dev/null || ! kill -0 "$promotion_pid" 2>/dev/null; then
   break
 fi
 seed=$((1009 + iteration))
 policies=(auto linucb uniform coverage hints ucb mixed fifo)
 mode=${policies[iteration % ${#policies[@]}]}
 ./explore -test.shuffle="$seed" -test.timeout=90s
 ./runner -db corpus -bin ./demo -run TestOrdering -workers 4 -seed 42 -trials 128 -resume "journals/$iteration/ordering" -report ordering.json -ids campaign > ids.json
 python3 - "$iteration" <<'PYTHON'
import json, sys
with open("ordering.json") as stream:
    stats = json.load(stream)
    if (stats["Workers"] != 4 or stats["PeakInFlight"] < 2 or stats["Rounds"] < 2 or
            stats.get("TrainingSaved", 0) == 0 or
            bool(stats.get("TrainingLoaded")) != (int(sys.argv[1]) > 0) or
            min(stats["PeakConcurrentKiB"], stats["PeakControllerKiB"]) <= 0):
        raise SystemExit(f"missing history or memory sample: {stats}")
PYTHON
 id=$(python3 -c 'import json; print(json.load(open("ids.json"))[0])')
 ./runner -db corpus -bin ./demo -run TestOrdering replay "$id"
 ./runner -db corpus -bin ./demo -run TestBrokenBatch -workers 4 -seed 42 -quanta auto -policy "$mode" -trials 12 -resume "journals/$iteration/batch-ids" -ids campaign > batch-ids.json
 batch_id=$(python3 -c 'import json; print(json.load(open("batch-ids.json"))[0])')
 ./runner -db corpus -bin ./demo -run TestBrokenBatch replay "$batch_id"
 ./runner -db corpus -bin ./demo -run TestBatch -workers 4 -seed 42 -quanta auto -policy "$mode" -trials 12 -resume "journals/$iteration/fixed-batch-ids" -ids campaign > fixed-batch-ids.json
 python3 -c 'import json, sys; sys.exit(json.load(open("fixed-batch-ids.json")) != [])'
 ./runner -db corpus export "$id" result.greenpack
 echo "$id  result.greenpack" | sha256sum --check
 ./runner -db corpus -bin ./rpc -run TestForkRPC -seed "$seed" -policy "$mode" -checkpoint-kib 65536 -trials 48 -fanout 6 -resume "journals/$iteration/rpc-stats" -report rpc-stats.json -ids campaign > rpc-ids.json
 python3 - "$seed" "$mode" <<'PYTHON'
import json, sys
with open("rpc-stats.json") as report, open("rpc-ids.json") as ids:
    stats = json.load(report)
    if (stats["Trials"] != 48 or stats["Fanout"] != 6 or stats["CombinedTrials"] < 1
            or stats["DistinctFailures"] or json.load(ids) != [] or stats["WallLimitReached"]
            or stats["Seed"] != int(sys.argv[1]) or stats["Policy"] != sys.argv[2]):
        raise SystemExit(f"unexpected RPC campaign result {stats}")
with open("rpc.jsonl", "a") as ledger:
    print(json.dumps(stats), file=ledger)
PYTHON
 record_replay_probe ./rpc TestForkRPC "$seed" rpc.pont
 if [[ -f tube ]]; then
 if (( iteration % 8 == 0 )); then
 ./runner -db corpus -bin ./tube -run '^TestFailovers$' -seed "$seed" -timeout 90s -trials 2 -resume "journals/$iteration/failovers" -report failovers.json -ids campaign > failovers.ids
 python3 - <<'PYTHON'
import json
with open("failovers.json") as stream:
    stats = json.load(stream)
    if (stats["Trials"] != 2 or stats["Unreachable"] or stats["IDs"] or
            stats["Maxima"]["acknowledged writes"] != "3" or stats["Transitions"] < 2):
        raise SystemExit(f"failed repeated leader changes: {stats}")
PYTHON
 record_replay_probe ./tube TestFailovers "$seed" failovers.pont
 fi
 for name in TestCluster TestRecovery; do
 record_replay_probe ./tube "$name" "$seed" tube.pont
 done
 fi
 iteration=$((iteration+1))
 echo "$iteration $seed $((SECONDS-start))" >> iterations
done
wait "$checkpoint_pid"
wait "$promotion_pid"
trap - EXIT
(( iteration > 0 && SECONDS-start >= seconds ))
grep -q '^--- PASS: TestCheckpointSoak ' checkpoint.log
grep -q '^--- PASS: TestCooperativePromotionSoak ' promotion.log
sha256sum --check builds.sha256
echo "PASS $iteration iterations in $((SECONDS-start)) seconds" > result
exit 0
}
