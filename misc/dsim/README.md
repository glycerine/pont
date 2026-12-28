# Single-thread simulation replay

Start in the fork root. Build from `src` to use the standard library's
Go version and compatibility defaults.

```sh
tmp=$(mktemp -d)
(cd src && taskset -c 0-7 ../bin/go test -onethread -c -o "$tmp/runtime.test" runtime)
taskset -c 0-7 "$tmp/runtime.test" -test.run '^TestDsim(Bubble.*|LateMap.*|FixedHeap|PointerOrder|PointerNaN|InsertionOrder|PermutationIsolation|RouteReplay|SubscriberReplay|MapLayout|IdentityMutation|MutexClock|ResetScheduling|ResetMapIteration|ChoiceReplay|MathRand|QueueOverflow|MapGrowth|MapSeed|DefaultProcs|CancelOrder|ProcessReplay|GCPacing|GCCallback.*|GCResume|GCResumeAfterReset|Scavenger)$'
taskset -c 0-7 python3 misc/dsim/replay.py "$tmp/runtime.test"
(cd src && taskset -c 0-7 ../bin/go test -onethread -count=1 -timeout=7s ../misc/dsim/rpc_test.go)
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

Build with both `-onethread` and `-tags synctest` for automatic bubble
replay. For example, run this check from the fork root.

```sh
(cd src && GO_DSIM_SEED= taskset -c 0-7 ../bin/go test -onethread -tags synctest -count=1 -timeout=7s -run '^TestDsimTaggedBubbleReplay$' runtime)
```

With both flags and no startup seed, bubble streams default to seed zero.
`runtime.InSimulationMode()` is true inside the bubble. Outside the
bubble it stays false. Scheduling and synchronous GC apply to the entire
binary because the run queues and collector are shared. Unseeded bubbles
use the late-entry map ordering described below. This costs extra space
and CPU for iteration. Host randomness, process hash keys and
`crypto/rand` retain their normal initialization.

For workloads that make decisions from `hash/maphash` output, set
`GO_DSIM_SEED` before starting the test process. Even a reproducible
`maphash.MakeSeed()` cannot fix the process-specific hash function.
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
about 1 KiB of random state, including before a late reset.

Keep bubble creation order reproducible. Shared mutable state, external
events that change control flow and explicitly shared user generators can
still affect execution. `TestDsimBubble` tests cover host timers, sibling
activity, reset, callback-created bubbles and out-of-order completion.

## Map replay

Set these options before launching an `-onethread` binary. Use `-count=1`
with `go test` so a cached result cannot hide changes between runs.

```sh
GO_DSIM_SEED=42 GO_DSIM_MAP_ORDER=seeded go test -onethread -tags synctest -count=1 ./...
GO_DSIM_MAP_ORDER=insertion go test -onethread -tags synctest -count=1 ./...
GO_DSIM_FIXED_HEAP=1 GO_DSIM_SEED=42 go test -onethread -tags synctest -count=1 ./...
```

| `GO_DSIM_MAP_ORDER` | Built-in maps and `sync.Map.Range` during simulation |
| --- | --- |
| unset | Preserve the existing key and value ordering rules. Resolve ambiguous traversals by insertion order. |
| `insertion` | Visit live entries in insertion order, including scalar keys. |
| `seeded` | Shuffle insertion order on each traversal using a dedicated simulation random stream. |

The seeded policy uses a Fisher–Yates shuffle. Replaying the same seed and
sequence of traversals reproduces the permutations. Successive traversals
may differ. Each bubble has a separate stream, so host and sibling ranges
do not advance it. Extra traversals inside the same bubble can change
later permutations. Resetting the seed restarts the stream. Shuffling
does not consume timer, select or application random draws.

`GO_DSIM_FIXED_HEAP=1` disables Go's heap base randomization before arena
reservation for this process. Linux ASLR stays enabled. Address hints can
fail, and allocation history can still shift addresses. The ordering
policies work with heap randomization enabled. Use the fixed heap only
for simulation diagnostics.

### Default ordering

Prefer setting `GO_DSIM_SEED` before launch. If a process instead enters
simulation through `runtime.ResetDsimSeed`, its original map hash state
varies between processes. Replacing that state would break existing maps.

In late-entry mode with `-onethread`, range snapshots and sorts scalar
keys, arrays and structs composed of supported fields, including named
types. Interface keys with or without methods can mix concrete types
and nil. This also works for interfaces inside structs and arrays, and for
`sync.Map.Range`. Comparisons ignore padding and blank fields. Signed integers and
floating-point components use unsigned bit order.

Three cases need special handling even with a startup seed.

* Channel keys use the same creation order as `select` uses for locking.
  A nil channel sorts first among channels of the same type. Replaying
  a subscriber set requires reproducible relative channel creation order.
* For keys containing pointers, the runtime ignores addresses and compares
  the remaining fields. For example, distinct simulated deadlines in a
  `map[time.Time]struct{}` can be ordered by their timestamps. When keys
  still tie, the runtime compares their values when possible. Stable
  integer IDs work well for `map[*Node]int`. The runtime never follows
  a user pointer to inspect its target.
* A NaN key never compares equal to itself. Entries with such keys retain
  their observed values to distinguish repeated bit patterns. Built-in map
  iteration stops when the map is cleared. For keys that compare equal
  to themselves, the iterator looks up each value again to see updates
  and deletions.

Unresolved pointer ties, keys combining a NaN with a pointer or channel,
and unsupported values needed for tie breaking switch the entire traversal
to insertion order. Numeric keys derived from process addresses can still
vary between runs. Replaying insertion order requires reproducible writes.

### Insertion tracking and cost

Tracking starts before any late reset. Replacing a value keeps its position.
Deleting and reinserting a key places it last. Clear starts a new sequence
of live entries. Growth and clone preserve relative order. A process-wide
counter supplies stamps, but only relative order within each map matters.
The runtime tracks slots without keeping deleted keys or their targets alive.

Small maps use slot order and promote to a table before reusing a hole.
Tracked tables use eight extra bytes per capacity slot plus a slice header.
By default the runtime tracks tables whose key type can contain identities,
interfaces or NaNs. Explicit policies track all tables. Hash-trie entries
carry one additional 64-bit stamp under `-onethread`.

Snapshots cost O(n) extra space and O(n log n) time, even with an early
exit. In the default mode, startup-seeded integer and string maps keep native traversal.
`sync.Map` and maps that can hold NaNs or boxed keys may do an extra scan
to decide whether a snapshot is needed. Startup and late-entry modes
can produce different orders for the same seed.

`TestDsimLateMapReplay` and `TestDsimRouteReplay` compare independent processes.
`TestDsimPointerOrder` checks all three policies with late seeding and GC.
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
and direct runtime random draws such as `sync.Map` and `maphash` seeds.
The default `math/rand.Read` buffer also keeps separate leftover bytes.
Shared state, work passed to an existing goroutine and explicit deadlines
outside a bubble remain observable.

`TestDsimGCCallbackReplay` checks draws through three generations.
`TestDsimGCCallbackOrder` reverses object layout and crosses queue block
boundaries. `TestDsimGCCallbackTiming` checks dispatch around a forced GC.
The standalone probe also exercises the first registration without the
test harness. Run it from the fork root after creating `tmp` as above.

```sh
(cd src && taskset -c 0-7 ../bin/go build -onethread -o "$tmp/callbackprobe" ../misc/dsim/callbackprobe/main.go)
GO_DSIM_SEED=42 taskset -c 0-7 "$tmp/callbackprobe"
GO_DSIM_SEED= taskset -c 0-7 "$tmp/callbackprobe"
```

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
