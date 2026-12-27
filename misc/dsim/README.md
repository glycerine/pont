# Single-thread simulation replay

Start in the fork root. Build from `src` to use the standard library's
Go version and compatibility defaults.

```sh
tmp=$(mktemp -d)
(cd src && taskset -c 0-7 ../bin/go test -onethread -c -o "$tmp/runtime.test" runtime)
taskset -c 0-7 "$tmp/runtime.test" -test.run '^TestDsim(MutexClock|ResetScheduling|ResetMapIteration|ChoiceReplay|MathRand|QueueOverflow|MapGrowth|MapSeed|DefaultProcs|CancelOrder|ProcessReplay)$'
taskset -c 0-7 python3 misc/dsim/replay.py "$tmp/runtime.test"
taskset -c 0-7 lean misc/dsim/SimulationQueue.lean
```

The Python 3 sweep uses the same compiled binary for every process.
For each startup seed from 0 through 255 it compares the trace at
`GOGC=100` with runs at `10`, `off` and `100`. It checks exact equality
of all 1,500 event lines and reports the first difference. It also
checks that the 256 seeds explore distinct timer orders.

The workload starts 300 goroutines, yields, sleeps until one of three
simulated deadlines, selects between ready cases, traverses integer
map keys and cancels 300 callbacks. Events record a job number,
bubble-local goroutine ID, virtual elapsed time and a payload.
No network or storage is involved in the simulated node traffic.

## Proof scope

`SimulationQueue.lean` uses Lean 4.36.0 and the standard library.
The local ring and overflow list model the single-owner paths in
`src/runtime/proc.go`. The model assumes correct ring indexing, pointer
updates and atomic queue operations. It excludes stealing and runnext.

`put_spec` and `get_spec` prove FIFO behavior and preservation of the
invariant that pending overflow implies a full ring. `dynamic_replay`
proves that two finite runs with the same initial visible queue,
initial state and deterministic user transition function have identical
equal-length user dispatch prefixes. User transitions may enqueue more
jobs. Internal jobs may occur anywhere provided they do not alter the
user state or enqueue user work.

The proof covers the model. It assumes deterministic user transitions
and does not verify the Go implementation, GC, the global queue, timer
code, nondeterministic external inputs, or progress. The process sweep
checks the compiled runtime on a finite workload. Re-run it when making
scheduler or runtime changes.
