#!/usr/bin/env bash
# Soak a fixed build. Save logs and a completed-iteration ledger on failure.
set -euo pipefail
GOROOT="$(cd "$(dirname "$0")/../.." && pwd -P)"
export GOROOT CGO_ENABLED=0
export PATH="$GOROOT/bin:$PATH"
seconds=${1:-3600}
[[ $seconds =~ ^[1-9][0-9]*$ ]] || exit 2
out=$(mktemp -d "${TMPDIR:-/tmp}/pont-soak.XXXXXXXX")
echo "$out"
exec >"$out/log" 2>&1
cd "$GOROOT/src"
go test -count=1 -timeout=2m -run '^Test(Dsim|Onethread|SelectFairness|SelfSelect|ThreadExhaustion|SignalDuringExec|SignalM)' runtime
go test -count=1 -tags=synctest -timeout=2m -run '^TestDsim' runtime
go test -count=1 -run '^TestDependencies$' go/build
go test -count=1 -buildmode=pie -timeout=2m testing/explore
go test -count=1 -timeout=2m testing/synctest
go vet testing/explore
go test -c -o "$out/explore" testing/explore
go test -c -o "$out/rpc" ../misc/dsim/{rpc,explore}_test.go
cd "$GOROOT/misc/pontexplore"
go test -count=1 -timeout=2m ./...
go vet ./...
go build -o "$out/runner" .
go test -c -o "$out/demo" ./demo
if [[ -n ${RPC25519:-} ]]; then
 (cd "$RPC25519" && go test -c -tags=synctest -o "$out/tube" "$GOROOT/misc/dsim/tubeprobe/cluster_test.go")
fi
cd "$out"
PONT_HELD_OUT=1 ./explore -test.run='^TestHeldOutPolicies$' -test.v -test.timeout=10m
sha256sum explore runner rpc demo > builds.sha256
if [[ -f tube ]]; then sha256sum tube >> builds.sha256; fi
start=$SECONDS
iteration=0
while (( SECONDS-start < seconds )); do
 seed=$((1009 + iteration))
 policies=(uniform coverage hints ucb mixed)
 mode=${policies[iteration % 5]}
 ./explore -test.shuffle="$seed" -test.timeout=90s
 ./runner -db corpus -bin ./demo -test TestOrdering -seed 42 -trials 128 campaign > ids.json
 id=$(python3 -c 'import json; print(json.load(open("ids.json"))[0])')
 ./runner -db corpus -bin ./demo -test TestOrdering replay "$id"
 ./runner -db corpus export "$id" result.greenpack
 echo "$id  result.greenpack" | sha256sum --check
 ./runner -db corpus -bin ./rpc -test TestForkRPC -seed "$seed" -policy "$mode" -checkpoint-kib 65536 -trials 48 -report rpc-stats.json campaign > rpc-ids.json
 python3 - "$seed" "$mode" <<'PYTHON'
import json, sys
with open("rpc-stats.json") as report, open("rpc-ids.json") as ids:
    stats = json.load(report)
    if (stats["Trials"] != 48 or stats["DistinctFailures"] or json.load(ids)
            or stats["Seed"] != int(sys.argv[1]) or stats["Policy"] != sys.argv[2]):
        raise SystemExit(f"unexpected RPC campaign result {stats}")
with open("rpc.jsonl", "a") as ledger:
    print(json.dumps(stats), file=ledger)
PYTHON
 for op in record replay; do
 ./runner -db corpus -bin ./rpc -test TestForkRPC -seed "$seed" "$op" rpc.pont
 done
 if [[ -f tube ]]; then
 for name in TestCluster TestRecovery; do
 for op in record replay; do
 ./runner -db corpus -bin ./tube -test "$name" -seed "$seed" "$op" tube.pont
 done
 done
 fi
 iteration=$((iteration+1))
 echo "$iteration $seed $((SECONDS-start))" >> iterations
done
sha256sum --check builds.sha256
echo "PASS $iteration iterations in $((SECONDS-start)) seconds" > result
