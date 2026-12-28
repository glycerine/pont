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
