# Single-thread simulation replay

Start in the fork root. Build from `src` to use the standard library's
Go version and compatibility defaults.

```sh
tmp=$(mktemp -d)
(cd src && taskset -c 0-7 ../bin/go test -onethread -c -o "$tmp/runtime.test" runtime)
taskset -c 0-7 "$tmp/runtime.test" -test.run '^TestDsim(LateMap.*|MutexClock|ResetScheduling|ResetMapIteration|ChoiceReplay|MathRand|QueueOverflow|MapGrowth|MapSeed|DefaultProcs|CancelOrder|ProcessReplay|GCPacing|GCCallbackReplay|GCResume|GCResumeAfterReset|Scavenger)$'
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

## Entering simulation after startup

Prefer setting `GO_DSIM_SEED` before launch. If a process instead enters
simulation through `runtime.ResetDsimSeed`, its original map hash state
varies between processes. Replacing that state would break existing maps.

In this late-entry mode with `-onethread`, range snapshots and sorts integer
and string keys, including named types. It reads values from the live map
so updates and deletions still take effect. Reflection uses the same path.
Empty-interface maps and `sync.Map.Range` support a single dynamic integer
or string type per traversal. Other key sets retain native traversal order
and can still vary across processes. Signed integers use unsigned bit order.

The snapshot costs O(n) extra space and O(n log n) time even when the
loop exits early. Startup-seeded simulation keeps native traversal.
These two modes can produce different orders for the same seed.
`TestDsimLateMapReplay` compares independent processes and
`TestDsimLateMapMutation` exercises growth, deletion, GC and callbacks.

## GC replay

For `-onethread` simulation, the runtime uses the existing stop-the-world
mark and sweep paths. The mark worker starts before user code. When GC
temporarily disables user scheduling, the initiating goroutine uses the
reserved next slot so the collector can return to it before queued users.
Concurrent marking normally starts early using an estimate of allocation
and mark rates. With synchronous collection the runtime can instead wait
until the heap goal, which still accounts for GOGC and GOMEMLIMIT.
The background scavenger checks the normal memory targets and yields
after about 1 MiB of releases. Large pages can exceed that budget.

`TestDsimGCPacing` compares automatic completion points and heap goals
in two fresh processes with different host delays. `TestDsimGCResume`
and `TestDsimGCResumeAfterReset` check scheduling across explicit and
allocation-triggered GC. `TestDsimScavenger` varies the reported cost
of releasing identical pages.

Direct cleanup and finalizer calls use separate simulation streams for
select permutations, fake timer ties and the default generators in both
`math/rand` packages. The default `math/rand.Read` buffer also keeps separate
leftover bytes. `TestDsimGCCallbackReplay` checks that callback draws reset
and leave application draws unchanged. Callback timing, shared state
mutations and work delegated to new goroutines remain observable.

For a separate throughput comparison, use the same probe source with
each toolchain. Run from the fork root after creating `tmp` as above.

```sh
(cd src && taskset -c 0-7 ../bin/go build -onethread -o "$tmp/gcprobe" ../misc/dsim/gcprobe/main.go)
GO_DSIM_SEED=42 taskset -c 0-7 "$tmp/gcprobe"
```

The probe replaces 65,536 blocks in an 8,192-block live set with
`GOGC` set to 25. Compare cycle counts, next heap goals and allocated
bytes across runs of the same binary and environment. Elapsed time
measures host cost and will vary. The runtime still reports real pause
durations and CPU usage. Finalizer and cleanup callbacks remain
asynchronous. Memory pressure, address-dependent input and external
events can still affect results.

## Proof scope

`SimulationQueue.lean` uses Lean 4.36.0 and the standard library.
The local ring and overflow list model the single-owner paths in
`src/runtime/proc.go`. The model assumes correct ring indexing, pointer
updates and atomic queue operations. It excludes stealing and runnext, including the GC return path.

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
