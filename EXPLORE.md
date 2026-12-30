# Fork exploration on pont_only1thread

## Second iteration results

`SearchTree` found a two-squeeze invariant violation on trial 5. The
original single-squeeze search exhausted its eight trials without reaching
it. The three-stage test requires a reversed arrival order in the first
and last stages. Reversing the middle stage is irrelevant. The reducer
removed that extra squeeze and shortened the final delay from six
decisions to one. The resulting plan, serialized through JSON, reproduced
the failure on 100 consecutive root replays.

The 20-trial campaign promoted three checkpoints and resumed 12 trials
from them. Every trial replayed from the original snapshot. A separate
test exited a suffix worker with status 9, reused its promoted parent, then
released the parent and reproduced the exit from the root.

## Running the prototype

Rebuild the complete toolchain together. An older compiler and a new
driver can disagree about the experiment string embedded in the version.
The driver accepts the historical flag, including `-onethread=false`,
but neither it nor `GOEXPERIMENT=none` or `noonethread` can turn off
single-thread execution. Seeding simulation remains a separate choice.

From the repository root on Linux/amd64, run

```sh
cd src
GOROOT_BOOTSTRAP=/usr/local/go ./make.bash
export CGO_ENABLED=0
../bin/go test -v -count=1 testing/explore
../bin/go test -v -count=1 ../misc/dsim/rpc_test.go ../misc/dsim/explore_test.go
../bin/go test -run '^$' -bench Branch -benchtime=20x testing/explore
../bin/go test -run '^$' -bench Promotion -benchtime=50x testing/explore
```

[The SDK](src/testing/explore) works inside a seeded simulation. For
example, inside a test importing runtime and testing/explore, try

```go
runtime.ResetDsimSeed(42)
c, err := explore.Freeze(func() {
    arrivals := make(chan string, 2)
    go func() { arrivals <- "publish" }()
    go func() { arrivals <- "read" }()
    first := <-arrivals
    <-arrivals
    explore.Cover(first)
    explore.Sometimes("early reader", first == "read")
    explore.Always("published before read", first == "publish")
})
if err != nil { t.Fatal(err) }
defer c.Close()
results, err := c.Search(16)
if err != nil { t.Fatal(err) }
for _, r := range results {
    if r.Failed() {
        if err := c.Replay(r); err != nil { t.Fatal(err) }
        t.Fatalf("reproduced %+v", r)
    }
}
```

This example intentionally finds a violation. Hints only record in workers.
Always collects false observations and lets the branch continue. Sometimes
records true observations. Cover records each visit. Use bounded names.
A Result can be encoded with encoding/json. Keep the seed, binary and
setup inputs too. A saved result alone cannot recreate the live checkpoint.

## Multi-squeeze search

Use `c.RunPlan([]explore.Action{{Start: 0, Duration: 1}, {Start: 3, Duration: 1}})`
to replay specific interventions. Starts are absolute, zero-based indices
in the resulting execution. Plans must be ordered, positive in duration,
nonoverlapping and no longer than 32 actions. A plan may run past the
end of a trace. Use `r.Plan()` to reconstruct it from a result.

For automatic exploration, place `explore.Boundary()` at safe protocol
boundaries in the callback. A boundary is optional. The search also
works without a physical snapshot of the prefix.

```go
campaign, err := c.SearchTree(64, 3) // up to 64 trials, up to 3 squeezes
if err != nil { t.Fatal(err) }
for i, r := range campaign.Trials {
    if r.Failed() {
        small, err := c.Minimize(r, 32)
        if err != nil { t.Fatal(err) }
        t.Fatalf("trial %d parent %d reduced to %v, events %v, status %v",
            i, campaign.Parent[i], small.Plan(), small.Events, small.Status)
    }
}
```

Each result retains the whole plan and trace. The campaign stores parent
indices, with -1 for FIFO. A UCB score selects a prefix to extend. Each
prefix tries single-decision delays at later sites before longer delays.
The immediate parent receives the full branch reward, then each earlier
ancestor gets half as much as its child. Statistics and novelty sets
span all prefixes of this search and reset on a new campaign. This is
a heuristic with changing rewards and a growing set of arms.

The controller holds at most one extra live snapshot. When a prefix
has more suffixes to try, the controller can rerun it to the latest
marked boundary between squeezes. It verifies the recorded schedule
prefix. The worker cancels its alarm, waits on the control socket and
forks suffix workers. The root waits for that worker to exit. Each
suffix inherits the heap, events and compiler counters. Its trace
appends to the saved prefix. Switching to an incompatible plan releases
the promoted process. SearchTree releases it before returning. A trial
budget excludes promotion runs. Replay after search checks the whole
execution from the root, including boundary offsets and coverage IDs.

Minimize tries deleting each squeeze and shortening its duration. It
preserves the ordered names of failed invariants and the raw exit status.
The budget counts candidate runs. Two additional replays check the input
and output. Reduction is greedy and cannot distinguish two unrelated
crashes with the same wait status.

## Compiler coverage and Tube

Build with `-covermode=atomic -coverpkg=<application package>` to reward
new compiler blocks. The worker clears application counters in its own
copy of memory before the callback. It reports executed counter offsets
in `Result.Blocks`. IDs are local to the binary. Each new ID earns 0.1
within the same reward cap. The SDK, hard-coded runtime dependency IDs
and non-atomic counters are excluded. The regular Go test coverage report
only sees the controller. The probe checks worker coverage separately.

Run the optional [Tube probe](misc/dsim/tubeprobe/tube_test.go) from the
Pont root with a local rpc25519 checkout. Set RPC25519 to its directory.

```sh
export GOROOT="$PWD" CGO_ENABLED=0
cd "$RPC25519"
"$GOROOT/bin/go" test -count=1 -v -covermode=atomic \
    -coverpkg=github.com/glycerine/rpc25519/tube \
    "$GOROOT/misc/dsim/tubeprobe/tube_test.go"
```

With local rpc25519 revision 934beefd the probe passed 32 trials and
32 root replays. It recorded 63 to 88 Tube counters per trial and 88
distinct counters overall. Three promotions served 27 trials. Restricting
promotion to the exact end of a squeeze served only 11. Allowing safe
boundaries later in the gap improved reuse. The probe delivers competing
appends to a single receiver, exercises Tube's TermsRLE append, truncate,
comparison and compaction methods and checks against a plain term slice.
The delivery and repair policy belongs to the harness. This exercises
a real component, with no full cluster, network or persistent storage.

## What runs where

* Freeze forces a GC before the snapshot, which can run other goroutines.
  Take it at an explicit protocol boundary. The original process controls
  the search. Its own simulation can continue independently.
* A checkpoint child waits on a socket and forks one worker per request.
  It uses raw blocking syscalls to avoid scheduling the saved goroutines.
  The runtime masks signals around fork, restores the stack guard and mask
  on both sides, updates the child thread ID and rebuilds the worker poller.
  The worker executes the callback and exits. The checkpoint reaps it
  before returning the shared memory mailbox to the controller.
* Run(Action{}) observes FIFO. Start counts eligible local dequeues from
  zero. Both leading goroutines must be user work. Duration counts eligible
  decisions during which the second goroutine passes the selected head.
  The target stays runnable. No virtual clock changes or PRNG reseeding
  are needed. Replay repeats the action and compares ordered queue IDs,
  winners, events and exit status after execution. Global queues, overflow
  beyond the local ring, individual select, allocation, GC and timer
  decisions are outside this trace. Process-wide goroutine IDs may differ
  across independently constructed snapshots.
* Search uses one UCB1 arm per FIFO decision. Repeating an identical
  intervention wasted the original budget, so each pull now extends the
  squeeze by one. An arm retires when a longer delay cannot change the
  next recorded choice. New adjacent winners earn 0.05, new events 0.25,
  any reached Sometimes goal 0.5 and failure 1, capped at 1 per branch.
  Compiler coverage adds reward when enabled.
  All arms get one trial before the policy revisits any, so long traces
  can exhaust a small budget before hints matter.

## Evaluation and limits

On a Linux/amd64 Threadripper 3960X, the seeded RPC test froze 12 live
net.Pipe pairs after 48 of 192 replies. The remaining 144 replies include
virtual times and bubble goroutine IDs. A three-decision squeeze starting
at zero changed the reply sequence. A second squeeze at decision 340
after a forced collection changed later replies and preserved the first
72. FIFO, one squeeze and two squeezes each matched 100 replays.
The separate pending-timer test checked parent clock and channel isolation.

The nine-actor publisher test explored 37 branches. A Sometimes hint
moved the first three-early-reader failure from trial 19 to 17. This is
a small controlled example. It gives no general estimate of search speedup.
A 20-iteration benchmark over a resident 16 MiB byte slice took about
2.3 ms per read-only branch, 3.2 ms with forced GC and 13.1 ms when
writing one byte per 4 KiB page. These timings include fork, execution,
reporting and reap. They suggest measuring dirty pages on the target
workload before keeping many live checkpoints.

In a 50-iteration CPU benchmark, a branch with a four-million-step
arithmetic prefix took 3.54 ms from the root and 0.63 ms from a promoted
boundary. This measures steady-state suffix reuse. It excludes building
the promoted checkpoint. Short prefixes may cost more to promote than
to recompute.

Use trusted, pure Go, in-memory workloads only. No real I/O, shared
mappings, signal handling, profiling, tracing, watchdogs or foreign
threads. Guards reject several unsafe states but cannot check all these
conditions. Inherited descriptors share kernel state. The worker reserves
SIGALRM for a ten-second emergency exit. Abnormal exits retain wait status
and completed trace records, but may lose events. The mailbox holds
65,536 trace words and 64 KiB of JSON. Overflow returns an error.
Use checkpoints serially, join worker work and close each snapshot.
Do not call testing.T methods in workers to report findings to the parent.

## Next experiments

Measure end-to-end campaigns with and without promotion, including setup,
page faults and memory pressure. Compare the learned policy with a fixed
budget of uniformly sampled plans across seeds. Long traces still need
better site selection and compact storage. Extend recording to select and
timer choices, then try a fully in-memory Tube cluster with controlled
faults. Separate replay across independently constructed roots will need
stable actor identities.

---

# Original design discussion

Prompt:

before we do any big changes, my real goal is more ambitious: I want
Antithesis like coverage-guided and sometimes-hint-guided
Reinforcement Learning exploration of the programs. 

I want to be able to scheduling squeezes like the RR debugger did to
flush out unusually work schedules that can induce hard to reproduce
bugs.

Part of antithesises exploration approach involves locating points
where an interesting state (possible new state) has been reached,
and then freezing that state so that restarting from it is easy (in
a memory snapshot--perhaps we could use the OS ability to fork a
process's page tables?). 

Antithesis then repeatedly randomizes the subsequent execution paths
in an attempt to find even more interesting states (and bugs).

A:

This changes how I would think about Pont's architecture quite substantially. **The ultimate goal is a programmable, deterministic execution engine for state-space exploration.** Reproducibility is the foundation that makes the exploration possible.

I would design Pont around that objective before making any major PRNG changes.

## 1. Execution should form a tree

Imagine testing Tube's distributed consensus protocol.

```text
                     Initial state
                           │
                    Execute normally
                           │
                    ● Checkpoint A
                   /       │       \
                  /        │        \
           Partition    Delay G17   Crash leader
               │           │            │
               │      Checkpoint B      │
               │       /    │    \      │
               │      /     │     \     │
              ...  Timeout  Heal  Delay G23
                              │       │
                             ...     BUG!
```

Every interesting execution state becomes a potential starting point for further exploration.

The explorer can repeatedly return to an earlier checkpoint and ask different questions about its future, without paying the cost of reconstructing its entire history.

A discovered bug comes with its complete ancestry and the decisions necessary to reproduce it.

## 2. Linux fork is particularly promising for Pont

Your idea of using the operating system's page tables is excellent here. Linux implements `fork()` using copy-on-write memory. The initial cost is largely duplicating page tables and creating the child process. Physical memory pages are subsequently copied as they are modified. [Linux fork documentation](https://man7.org/linux/man-pages/man2/fork.2.html)

Ordinarily, this would be especially difficult in Go because a forked child inherits only the calling OS thread.

**Pont's `-onethread` architecture gives us an unusual advantage.**

I checked the current runtime. It already suppresses sysmon creation and rejects additional OS threads through `newosproc` under `-onethread`.

A fork could potentially capture:

- All goroutine stacks and execution positions.
- The entire Go heap.
- Channel buffers and waiting goroutines.
- Scheduler queues.
- Simulated clocks and pending timers.
- PRNG states.
- GC and allocator state.
- The entire simulated distributed system, including its in-memory disks and networks.

The architecture could look like this:

```text
                Exploration controller
                         │
                Checkpoint process
                (paused, immutable)
                  /      │      \
               fork    fork     fork
                /        │        \
             Worker    Worker    Worker
                │        │        │
             report   report   report
                │        │        │
               exit     exit     exit
```

A worker discovering another interesting state can itself become a checkpoint process.

### What we would need to solve

Go's existing fork machinery assumes the child is heading toward `exec`. We would need a Pont-specific runtime facility for continuing Go execution after fork.

That requires auditing:

- Cached process and thread IDs.
- Signal handling and pending signals.
- Runtime locks and GC phases.
- Kernel file descriptors and poller state.
- Shared memory mappings.
- Runtime entropy sources.
- Profiling and tracing infrastructure.
- Communication with the external exploration controller.

I would initially restrict this facility to Linux, pure Go, `-onethread`, simulated I/O and explicitly designated safe checkpoint locations.

We should also measure copy-on-write amplification. A GC cycle touching a substantial fraction of the heap could make snapshots considerably more expensive than expected.

## 3. Reconsidering the PRNG architecture

With this larger objective, I would introduce something more powerful than either a single PRNG or multiple PRNGs.

**Make nondeterministic decisions first-class runtime events.**

Conceptually:

```go
type Decision struct {
    Sequence uint64
    Kind     DecisionKind
    Site     uint64
    Actor    uint64
    Options  uint64
    Chosen   uint64
}
```

Some possible decision kinds:

| Decision | Alternatives |
|---|---|
| Schedule | Which runnable goroutine runs next |
| Select | Which ready case wins |
| Timer | Which simultaneous timer fires first |
| Network | Deliver, delay, reorder, drop |
| Storage | Complete, delay, fail |
| Fault | Crash, restart, partition |
| Random | Application-generated random value |
| GC | Eligible collection or callback decisions |
| Preemption | Continue or yield at an eligible point |

The runtime could obtain decisions from several policies:

```text
                   Decision engine
                          │
       ┌──────────┬───────┴────────┬───────────┐
       │          │                │           │
     Seeded     Replay         Coverage      Learned
     random     trace           guided        policy
```

This provides much finer control than reseeding.

For example, the explorer could restore a checkpoint and request:

> Preserve the original execution until goroutine 37 becomes runnable. Delay it for the next 100 scheduling decisions, then resume ordinary execution.

Or:

> Replay the original execution, except choose the second ready select case at decision 18472.

The decision stream also gives us a natural mechanism for detecting accidental nondeterminism. During replay, an unexpected decision site, actor, or set of alternatives constitutes a divergence.

We should record the identities of the alternatives, not merely their count.

## 4. Scheduling squeezes, inspired by rr

The rr debugger's [Chaos Mode](https://robert.ocallahan.org/2016/02/introducing-rr-chaos-mode.html) uses randomized priorities and temporary starvation intervals to expose concurrency bugs.

Pont could implement a deterministic version with considerably more information about the program.

| Strategy | Behavior |
|---|---|
| Starvation | Suppress a selected runnable goroutine for N decisions |
| Burst | Favor one goroutine repeatedly |
| Priority inversion | Delay a goroutine holding a contended resource |
| Preemption | Yield immediately before or after an operation |
| Convoy | Accumulate waiters before releasing a resource |
| Timer collision | Arrange for several eligible timers to compete |
| Message squeeze | Delay a particular simulated node's messages |
| GC squeeze | Exercise eligible GC activity around selected operations |

One particularly important detail is that Pont should measure squeeze intervals in **deterministic execution units**, such as scheduling decisions or instrumented basic blocks, rather than wall-clock time.

There is also a limitation in the current architecture. Disabling asynchronous preemption makes execution more reproducible, but reduces the opportunities for exploring unusual schedules.

I would eventually add deterministic compiler-inserted scheduling points at locations such as:

- Loop backedges.
- Selected function entries.
- Atomic operations.
- Channel operations.
- Mutex acquisition and release.
- Selected shared-memory accesses.

The explorer would control which eligible points actually cause preemption.

We must preserve synctest's virtual-time semantics. Temporarily suppressing a runnable goroutine must not accidentally convince the bubble that every goroutine is durably blocked and advance its clock.

## 5. How to recognize interesting states

Code coverage is a good starting point, but distributed systems frequently revisit exactly the same code in dramatically different states.

I would collect several independent forms of novelty.

| Signal | Example |
|---|---|
| Basic-block coverage | Previously unexecuted error handler |
| Edge coverage | Previously unseen branch transition |
| Scheduling coverage | Previously unseen ordering of two actors |
| Protocol coverage | Leader election during snapshot installation |
| Resource coverage | Record number of pending requests |
| State coverage | Previously unseen combination of node roles |
| Temporal coverage | Timeout during a particular recovery phase |
| Assertion proximity | Two nodes approaching conflicting commitments |

This is where developer-provided hints become enormously valuable.

For example, a prospective Pont exploration API might allow Tube to express:

```go
explore.State("leader", leaderID)
explore.State("term", currentTerm)
explore.State("partition", partitionMask)

explore.Maximize("commit-gap", maxCommit-minCommit)
explore.Maximize("pending-rpcs", len(pending))

explore.Sometimes("two leaders observed", leaders > 1)

explore.Always("committed entries agree", commitsAgree())
```

The explorer can direct substantial effort toward states approaching an interesting boundary, even when they provide no new code coverage.

We should distinguish state fingerprints from complete snapshots. Two states with the same abstract fingerprint might have very different futures. Fingerprints should initially guide exploration and prioritization without being treated as proof of state equivalence.

## 6. Reinforcement learning

I would start with a relatively simple learning algorithm before introducing neural networks.

The explorer has two related decisions to make:

1. Which checkpoint deserves additional exploration?
2. Which intervention is most promising from that checkpoint?

These are good candidates for a contextual multi-armed bandit.

A simplified exploration loop:

```go
for budget.Remaining() {
    checkpoint := policy.ChooseCheckpoint(corpus)
    action := policy.ChooseAction(checkpoint)

    worker := checkpoint.Fork()
    result := worker.Explore(action, executionBudget)

    reward := novelty.Score(result)

    policy.Update(checkpoint, action, reward)

    if result.Interesting {
        corpus.Add(result.Checkpoint)
    }

    if result.Failed {
        failures.Save(result.Replay)
    }
}
```

Rewards could favor:

- New coverage.
- Rare transitions.
- New abstract protocol states.
- Progress toward developer hints.
- Invariant violations.
- Interesting discoveries per unit of execution cost.

Later, we could add longer-term credit assignment so that checkpoints leading indirectly to valuable discoveries receive credit too.

The learning algorithm should live **outside the simulated process**. It can be complex, parallel and adaptive without contaminating the deterministic execution of an individual simulation.

Antithesis describes this general separation between deterministic execution and intelligent exploration in its [deterministic simulation testing documentation](https://antithesis.com/docs/resources/deterministic_simulation_testing/). We can develop our own exploration algorithms without assuming knowledge of their proprietary implementation.

## 7. Pont, Ivy, Veil and Specular fit together

This is particularly interesting given your other projects.

Specular-generated formal specifications could supply much of the semantic information that an ordinary coverage-guided fuzzer lacks.

```text
                 Specular
                    │
            Ivy / Veil models
                    │
          Invariants and state predicates
                    │
                    ▼
            Exploration controller
             /        │         \
        Coverage    Hints     Learning
                      │
                      ▼
                     Pont
                      │
             Actual implementation
```

A formal model might identify a reachable, unusual state involving particular combinations of protocol variables. The explorer could use those predicates as intermediate objectives when searching the actual implementation.

Conversely, an unexpected state discovered during execution could expose an incomplete specification.

That connection could become one of the most powerful features of the entire system.

## 8. What I would implement first

I would proceed in this order.

| Phase | Deliverable |
|---|---|
| 1 | Deterministic decision recording and strict replay |
| 2 | Experimental Linux copy-on-write checkpoint and resume |
| 3 | Branching from checkpoints with controlled decision overrides |
| 4 | Deterministic scheduling squeezes |
| 5 | Coverage feedback and checkpoint corpus |
| 6 | Semantic hints, assertions and state fingerprints |
| 7 | Adaptive exploration and reinforcement learning |
| 8 | Failure minimization and Specular integration |

The first major experimental milestone would be a **fork-and-replay determinism test**:

1. Run a nontrivial Tube simulation to an interesting state.
2. Freeze it.
3. Fork 100 children from that identical state.
4. Supply identical subsequent decisions to every child.
5. Compare every scheduling decision, timer, allocation, GC event and observable application transition.
6. Require exact agreement.
7. Repeat with deliberately different scheduling interventions and verify that each resulting branch is independently reproducible.

This would also be an exceptionally powerful way to investigate our remaining runtime nondeterminism. All children would begin with identical heap addresses, goroutine stacks, allocator history and PRNG state.

**My recommendation is to leave the existing PRNG streams intact for now.** Develop the decision-recording infrastructure and investigate whether resumable copy-on-write checkpoints are feasible in Pont. Those two capabilities will tell us much more about the architecture we ultimately need than another round of PRNG restructuring.
