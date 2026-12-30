# Single-thread simulation replay

Pont always enables `-onethread` on this branch. See [fork exploration](../../EXPLORE.md) for checkpoint tests.

Start in the fork root. Build from `src` to use the standard library's
Go version and compatibility defaults.

```sh
tmp=$(mktemp -d)
(cd src && taskset -c 0-7 ../bin/go test -c -o "$tmp/runtime.test" runtime)
taskset -c 0-7 "$tmp/runtime.test" -test.run '^TestDsim(Bubble.*|.*Routing.*|MapAllocationReplay|TrieAllocationNoise|LateMap.*|FixedHeap|PointerOrder|PointerNaN|InsertionOrder|PermutationIsolation|RouteReplay|SubscriberReplay|MapLayout|IdentityMutation|MutexClock|ResetScheduling|ResetMapIteration|ChoiceReplay|MathRand|QueueOverflow|MapGrowth|MapSeed|DefaultProcs|CancelOrder|ProcessReplay|GCPacing|GCCallback.*|GCResume|GCResumeAfterReset|Scavenger)$'
taskset -c 0-7 python3 misc/dsim/replay.py "$tmp/runtime.test"
(cd src && taskset -c 0-7 ../bin/go test -count=1 -timeout=7s ../misc/dsim/rpc_test.go)
taskset -c 0-7 lean misc/dsim/SimulationQueue.lean
```

The Python 3 sweep uses the same compiled binary for every process.
For each startup seed from 0 through 255 it compares the trace at
`GOGC=100` with runs at `10`, `off` and `100`. In the final run a real
timer callback also makes random choices outside the bubble before the
first simulated job. The sweep checks exact equality
of all 1,500 event lines and reports the first difference. It also
checks that the 256 seeds explore distinct timer orders.

The workload starts 300 goroutines, yields, sleeps until one of three
simulated deadlines, selects between ready cases, traverses integer
map keys and cancels 300 callbacks. Events record a job number,
bubble-local goroutine ID, virtual elapsed time and a payload.
No network or storage is involved in the simulated node traffic.

The separate RPC test uses 12 in-memory `net.Pipe` pairs with read and
write deadlines. Each client makes 16 requests. A real timer callback
runs after the observer receives 48 replies. The test compares all 192
reply events across 64 seeds, with and without extra random draws and a
forced collection in that callback. It checks reply order, virtual
completion time and bubble-local goroutine IDs.

## Bubble replay

Build with `-tags synctest` for automatic bubble
replay. For example, run this check from the fork root.

```sh
(cd src && GO_DSIM_SEED= taskset -c 0-7 ../bin/go test -tags synctest -count=1 -timeout=7s -run '^TestDsimTaggedBubbleReplay$' runtime)
```

With both flags and no startup seed, bubble streams default to seed zero.
`runtime.InSimulationMode()` is true inside the bubble. Outside the
bubble it stays false. Scheduling and synchronous GC apply to the entire
binary because the run queues and collector are shared. Unseeded bubbles
use the seeded map ordering described below. This costs extra space
and CPU for iteration. Host randomness, process hash keys and
`crypto/rand` retain their normal initialization.

Seeds created by `hash/maphash.MakeSeed` during simulation use a
dedicated stream and a portable hash. A seed keeps its hash function
across bubble boundaries and resets. Host seeds created before simulation
still use the original process hash. For routing decisions, create the
seed in the simulation or set `GO_DSIM_SEED` before launch.
An explicit startup seed also enables the fork's simulated random bytes
for the whole process. Use this only for simulation. An explicit zero
and an absent seed can therefore produce different histories.

With automatic replay or seeded `-onethread`, each bubble has its own streams for
select and fake timer decisions, default math/rand draws (including bytes
left over from short reads), and runtime draws such as map seeds. A host
timer or sibling bubble consuming more random numbers leaves these streams
unchanged. This changes the exact sequences relative to older binaries.

Stream identity depends on the seed and bubble creation order. Bubbles
started by GC callbacks or their descendants have a separate counter.
`ResetDsimSeed` restarts the counters and reseeds live bubbles in creation
order, independent of which goroutine resumes first. The reset takes time
proportional to the number of live bubbles. Each `-onethread` bubble keeps
about 1.5 KiB of random state, including before a late reset.

Keep bubble creation order reproducible. Shared mutable state, external
events that change control flow and explicitly shared user generators can
still affect execution. `TestDsimBubble` tests cover host timers, sibling
activity, reset, callback-created bubbles and out-of-order completion.

## Map replay

With `-onethread`, simulated built-in maps and `sync.Map.Range` use a
seeded shuffle. Use `-count=1` to avoid cached test results.

```sh
GO_DSIM_SEED=42 go test -tags synctest -count=1 ./...
```

Each traversal restores insertion order and then applies a Fisher–Yates
shuffle. Successive ranges may differ. Replaying the same seed, writes
and traversal sequence reproduces the permutations. Each bubble has its
own traversal stream, so host and sibling ranges do not advance it.
Extra ranges inside the same bubble can change later permutations.
Resetting the seed restarts the stream. Shuffling leaves timer, select
and application random draws unchanged.

Single-thread builds disable Go's heap base randomization at startup,
including before a late seed reset. Linux ASLR stays enabled. Address
hints can fail and allocation history can shift addresses. Map traversal
uses relative insertion order independently of key addresses and hash
layout. Numeric keys derived from process addresses can still vary.

Iteration reloads ordinary values to observe updates and deletions.
Keys containing NaN cannot be retrieved by lookup, so the snapshot
retains their values. Clearing a built-in map ends its current traversal.

### Table growth and routing

Where hashes place entries affects table splits and GC pacing. Built-in
maps first populated during simulation, hash tries initialized by
`sync.Map` during simulation, and newly created per-type `unique` tables
use a reproducible layout. Existing live maps and initialized tries keep
their original hash function. Their iteration can replay even when their
allocation histories differ.

The simulation hash uses offsets for pointers into the main executable
and creation order for channels inside each bubble. These choices let
`time.Time` values referencing `time.Local` replay under PIE, and avoid
using channel heap addresses for subscriber routing. Ordinary heap
pointers, numeric addresses and externally allocated pointers can still
vary. Use explicit node IDs when allocation history can change.

`TestDsimMapAllocationReplay` compares allocation checkpoints in fresh
processes. `TestDsimTrieAllocationNoise` varies cache misses. To exercise
relocation of static data on Linux, run the following from the fork root.

```sh
(cd src && taskset -c 0-7 ../bin/go test -tags synctest -buildmode=pie -count=1 -run '^TestDsim.*Routing' runtime)
```

### Insertion tracking and cost

Tracking starts before any late reset. Replacing a value keeps its position.
Deleting and reinserting a key places it last. Clear starts a new sequence
of live entries. Growth and clone preserve relative order. A process-wide
counter supplies stamps, but only relative order within each map matters.
The runtime tracks slots without keeping deleted keys or their targets alive.

Small maps use slot order and promote to a table before reusing a hole.
Each table and its stamps share one allocation. The stamps cost eight
bytes per capacity slot plus a slice header per table. Hash-trie entries
carry one extra 64-bit stamp under `-onethread`. Snapshots cost O(n)
extra space and O(n log n) time, even with an early exit.

`TestDsimLateMapReplay` and `TestDsimRouteReplay` compare independent processes.
`TestDsimPointerOrder` checks seeded permutations with late seeding and GC.
`TestDsimInsertionOrder` exercises scalar assignments and
`TestDsimPermutationIsolation` checks stream isolation.
`TestDsimSubscriberReplay` checks broadcast order through both map types.
`TestDsimMapLayout` varies allocation layout and unrelated random draws.
`TestDsimIdentityMutation`, `TestDsimLateMapSnapshotGC` and
`TestDsimLateMapMutation` exercise updates, growth, clear and GC.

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

Under `-onethread`, cleanup and finalizer workers park before user code
starts. During simulation, a synchronous sweep orders eligible callbacks
by registration within each kind. The collector uses existing non-heap
links and O(n log n) sorting time while the world is stopped. The workers
execute callbacks asynchronously. The runtime does not promise an order
between kinds or across cycles. Object reachability still determines
which callbacks become eligible.

Cleanup and finalizer workers and their goroutine descendants use
separate simulation streams from application code for select permutations,
fake timer ties, the default generators in both `math/rand` packages,
map traversals, `maphash` seeds and internal random draws.
The default `math/rand.Read` buffer also keeps separate leftover bytes.
Shared state, work passed to an existing goroutine and explicit deadlines
outside a bubble remain observable.

`TestDsimGCCallbackReplay` checks draws through three generations.
`TestDsimGCCallbackOrder` reverses object layout and crosses queue block
boundaries. `TestDsimGCCallbackTiming` checks dispatch around a forced GC.
The standalone probe also exercises the first registration without the
test harness. Run it from the fork root after creating `tmp` as above.

```sh
(cd src && taskset -c 0-7 ../bin/go build -o "$tmp/callbackprobe" ../misc/dsim/callbackprobe/main.go)
GO_DSIM_SEED=42 taskset -c 0-7 "$tmp/callbackprobe"
GO_DSIM_SEED= taskset -c 0-7 "$tmp/callbackprobe"
```

For a separate throughput comparison, use the same probe source with
each toolchain. Run from the fork root after creating `tmp` as above.

```sh
(cd src && taskset -c 0-7 ../bin/go build -o "$tmp/gcprobe" ../misc/dsim/gcprobe/main.go)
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
