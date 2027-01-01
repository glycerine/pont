# Deterministic simulation testing with `dst`

Start with the [user guide](DST_USER_GUIDE.md) to run the cache
example, instrument a simulation, inspect policy selection and reproduce a
finding. The [implementation plan](#implementation-plan) tracks the
six original milestones and [follow-up experiments](#follow-up-experiments).
See [cooperative exploration](#cooperative-exploration-of-one-test) for
the process design and single-test scaling measurements.
The [solver-guided exploration proposal](#solver-guided-exploration)
includes a runnable G3 experiment and a Lean proof about a past Tube bug.
The experiment results and original design discussion provide background.

## Continuous exploration

Run `dst -bin package.test campaign` to explore all the tests until
Ctrl-C or SIGTERM. [The user guide](DST_USER_GUIDE.md#run-continuously-or-set-a-stopping-point)
explains finite runs and replay. The [runner](misc/dst/continuous.go)
uses Linux CPU affinity because the Ogilvie runtime reports one CPU.
Automatic width divides available CPUs among simultaneous test jobs,
subject to 64 workers per test and 256 overall. The default is one job.

Each pass gives every selected test a fresh checkpoint and a shared
seed. The seed starts at 42 and advances after each pass. A visit ends
when the queue empties, it reaches 4,096 trials, or it reaches the soft
time limit between rounds. The soft limit is 30 seconds by default,
or half of an explicitly requested test timeout. The controller checks
it before refilling a live slot and before discovery probes too. This
limit lets active work finish. An explicit interrupt ends it immediately.
The 4,096-trial limit accommodates the three-gate example in one visit.
The next pass reuses saved policy learning. Live checkpoints and queues
expire at the end of a visit.

An explicit `-trials N` selects one pass with at most N attempts per
test. An explicit positive `-wall` also selects one pass and uses
100,000 attempts unless `-trials` sets a smaller limit. The existing
record, replay and reduction commands stay finite and serial.

During continuous search the runner places each visit in its own
Linux process group. Ctrl-C or SIGTERM asks `dst` to stop scheduling
and immediately send SIGKILL to the active test groups. Only an explicit
interrupt or a requested deadline stops a visit this way. The runner imports fully published
findings before closing YogaDB. Only successfully published training
is eligible for reuse. The latest pass replaces `dst.out.json` atomically.
The corpus retains findings across passes.

## Branching while the first trial runs

The [live baseline protocol](src/testing/explore/live_linux.go) uses
the last mailbox for the original worker. With several workers, a
single quantum and no per-worker deadline, an ordinary test can publish
a prefix before it completes. Explicit checkpoints can use the same
protocol during continuous search. Direct record, replay and reduction
keep their single complete execution. Multi-quantum search retains its
separate baseline for each quantum.

The worker marks an unlocked runtime site after 64 decisions and sends
a single pipe notification after 256 additional decisions. Each step
can also trigger after 128 compiler yields if there is a decision to
branch on. The controller reads only the immutable, fully committed
records through the published offsets. It never reads live trace
counters. It can replay up to the mark in a different child of the
original frozen process. Admission checks the site, actor, trace,
choices, observations and yield count before forking suffixes. External
effects and memory limits can prevent retention without discarding
the alternatives. The controller heap never becomes a simulation.

A finite campaign reserves one early group and processes the completed
reports in order. A continuous visit refills slots as workers finish.
The supervisor reaps each worker before returning its slot. The
controller publishes any finding, updates the learner, then returns a
replacement or retires that slot. Arrival order can affect continuous
search. No partial trace earns a reward or counts as a finished trial.
The original baseline keeps its own slot until join. The controller
excludes previously reserved first moves when expanding the complete
baseline. `EarlyBranches` counts dispatches during this phase.

The [regression tests](src/testing/explore/live_linux_test.go) make a
baseline wait for siblings, require more completions than available
slots, replay their findings and check each alternative runs once.
They also cover a compute loop, a short test and external effects.

On Linux/amd64, Tube's `Test102_longer_userFuzz` at seed 45 previously
spent over 11 minutes in the first trial with one worker. In a 21-second
sample of the updated continuous search, all 48 workers accumulated CPU
time concurrently by the two-second mark. No trial finished in that
sample. In a separate seed 42 run, 47 sibling trials completed and their
slots refilled before interruption. The runner exited in under a second
after SIGINT in both tests. These are measurements on one host.

## Automatic checkpoint placement

An ordinary test can now retain a rare path without importing
`testing/explore`. With the default policy a successful intervention
that exposes a longer sequence of contested scheduling decisions and
choices can trigger a checkpoint. Ogilvie's `go test -c` enables
`-covermode=set` for application packages by default, so a new application
block can trigger a checkpoint even at constant decision depth.
See [the user guide](DST_USER_GUIDE.md#how-automatic-checkpoints-work).

Outside the live window the [controller](src/testing/explore/sites_linux.go)
compares results in reservation order. Each visit starts with fresh coverage sets. Baselines
establish coverage and the longest decision stream for each quantum.
An explicit goal marker can establish the site directly. Other
discoveries enter a queue with their checked replay inputs. New goals
or measurement highs precede compiler or named coverage, followed by
decision depth. Each round of waiting adds one priority level. Ties
keep the earliest reservation. The normal probe allowance per round is
one plus one per four trials, capped at four. If no runnable plan remains,
the controller can keep probing until it has work or the queue empties.

The queue holds up to 32 reports with an estimated total size of 32 MiB.
Excess discoveries expand normally. While a report waits, the controller
defers expanding that trial. This avoids reinserting plans that ran in
the meantime. If the probe finds no usable site, the controller expands
the original result once. Learning sees every trial immediately. A visit
can end with reports still waiting for probes.

The controller replays the complete discovering plan from the frozen
test, with the normal online decision checks and final report comparison.
Only this replay and admission arm the [runtime hook](src/runtime/explore.go)
through [internal/runtime/branch](src/internal/runtime/branch/branch.go).
The watch can check up to 64 newly seen binary-local counter offsets from
that trial. It requires a hit before the candidate site. Event targets
use the number of observations already recorded. A depth discovery
targets the first eligible operation after the discovering interventions.

The hook runs on a user goroutine before channel and select operations,
semaphore waits, sleeps, yields and simulated fault choices. It never
forks while making a scheduler decision. The first eligible point records
the actor, operation, counter, trace and choice offsets, explicit marker
count, observations and compiler yield count. The controller requires
later choices to explore. A second run parks at that same site and checks
the prefix before serving any children. A mismatch fails the campaign.
Neither probe nor admission earns policy credit. Automatic sites stay
out of the archived manual boundary list. Replay starts from the original
test, including when a checkpoint was advanced inside a synctest bubble.

While the watch is armed, [Linux syscall wrappers](src/syscall/syscall_linux.go)
flag common operations that could leave state outside the process, including
directory creation, writable opens, writes to nonstandard descriptors and
writable shared mappings. Closing a file cannot clear this flag. Read-only
opens for data such as time zones are allowed. If a probe flags a prefix,
the controller still prioritizes its continuations and counts an
`ExternalSkips` event without retaining the snapshot. Admission also
checks the flag. This is a partial check for automatic sites. Tests remain
responsible for isolating external state, including at explicit boundaries.

[End-to-end tests](misc/dst/runner_test.go) build the
[ordinary workloads](misc/dst/test_vectors/unmarked). At seed 42 the
uncovered three-gate test explored 2,998 plans with 1, 4 and 48 workers.
All three runs promoted twice, advanced once, and saved the same
replayable failure. The four-worker run resumed 1,407 trials. The second
test always makes three 32-way choices. Compiler coverage alone located
both successful intermediate branches. With automatic policy and four
workers it found the failure on trial 68 of 512. The same test with
coverage disabled supplied no automatic checkpoint signal.

The independent-paths test makes a seven-way choice followed by a
four-way choice. Only the compiler blocks distinguish the seven paths.
At seed 42 with 1, 4, 48 and 64 workers each search explored all 28
plans, retained six checkpoints and resumed 18 trials. With four workers
three discoveries waited for a later round and three rounds used
multiple checkpoints. A 1 KiB allowance forced all six evictions while
preserving all 28 plans.

## Cost-based promotion and policy qualification

Campaigns use [automatic policy selection](#automatic-policy-selection)
unless the caller forces a strategy with `-policy`. At each launch the
[runner](misc/dst/memory_linux.go) reads Linux `MemAvailable` and
checks cgroup headroom up to the root of the hierarchy. It uses the
smallest available value, including `memory.high` and `memory.max`
less `memory.current` on cgroup v2. It divides one eighth of available
memory by the number of concurrent test jobs, with a ceiling of 2 GiB
per test and a floor of 1 KiB. If no measurement is available the jobs
share 128 MiB. The resume manifest records automatic sizing so a later
visit can adapt to a different load.

An explicit `-checkpoint-kib N` sets a fixed total per test. Zero
disables promotion and probing. A positive budget applies to the sum
of admitted private dirty KiB across up to eight parked processes.
This excludes the initial checkpoint, trial workers, controller and
runner. Admission itself can temporarily exceed the allowance.
[Parallel checkpoint promotion](#parallel-checkpoint-promotion) works
as an ordinary Linux user.

The serial cost model below describes the direct Go checkpoint API and
the original measurements. Current `dst` campaigns with retention use the
[staged controller](#parallel-checkpoint-promotion) even at width one.

The serial controller measures wall time to each of the first 256 FIFO boundaries and the time
spent outside the FIFO callback. It considers up to 32 queued trials.
A boundary is eligible when every intervening squeeze and override in the
projected reuse group starts at or after that boundary. The estimated
benefit is the prefix time times the expected number of reuses, less the
cost of executing the prefix once and the measured fork/report overhead.
A changed queue can shorten the actual reuse group. The controller
measures the parked process's Linux `smaps_rollup` private dirty KiB,
evicts it when it exceeds the retention budget, and releases it when
the next trial requires a different prefix. The budget applies at
admission. The existing address-space and process limits apply throughout.
When a group ends early, the controller compares the observed number of
reuses times the baseline prefix cost against measured admission time. It
retires an unprofitable boundary for the rest of that campaign. A rejected
large boundary leaves smaller candidates eligible. A failed memory reading
or resource-limited fork disables further promotion. Prefix divergence
is an error.

For a finite campaign the command prints a summary and lists incomplete tests. It saves
the full report with finding IDs in `dst.out.json` in the current directory.
Use `-report FILE` to change the path. Scripts that read finding IDs from
stdout should pass `-ids`, which sends the summary to stderr. The `-wall` flag
limits elapsed search time between trials or cooperative rounds. A positive
`-timeout` sets a hard deadline for the whole workload process group.
The default is zero, with no deadline. Metrics include trials, promotions, actual reuses, evictions,
peak retained private dirty KiB, worker minor faults, peak worker RSS,
distinct failure signatures, first-failure trial and elapsed time, and
distinct observed compiler blocks plus named coverage points.

### Whole-campaign measurements

Each sample freezes the heap, runs 24 trials and closes the checkpoint.
These are median milliseconds from three samples of five campaigns each,
on the same Linux/amd64 host during release testing. The dirty prefix
writes to every resident heap page and forces a GC before its boundary.

| Resident heap | Prefix | Initial checkpoint only | 64 MiB retention budget | Reuses per campaign |
|---|---|---:|---:|---:|
| 1 MiB | Clean | 23.0 | 24.6 | 0 |
| 1 MiB | Write and GC | 62.6 | 31.5 | 23 |
| 32 MiB | Clean | 160.9 | 159.2 | 0 |
| 32 MiB | Write and GC | 737.9 | 225.5 | 23 |

The 32 MiB dirty case used at most 33,872 KiB of retained private dirty
pages. Median worker minor faults fell from 205,123 to 11,765 per
campaign. Earlier builds measured 691.3 and 709.0 ms without retention and
246.4 and 209.1 ms with retention for that case. Clean runs never
promoted a checkpoint, so differences in their timings reflect host
variability and measurement overhead. The parity test compares every
serialized trial in 32-trial FIFO, mixed, LinUCB and automatic campaigns under
zero budget, retention and immediate eviction. It includes
selects before and after a boundary.

One additional 24-trial run measured the simultaneous footprint of the
32 MiB dirty workload. Retention changed elapsed time from 645 ms to
155 ms and sampled aggregate RSS from 114,584 to 152,200 KiB (about 112
to 149 MiB). The controller's lifetime peak was 39,284 KiB in both runs.
The retained checkpoint used 33,820 KiB of private dirty pages and
served 23 suffixes. The controller samples Linux `statm` at worker
reports and sums the controller, root, retained process and worker RSS.
Shared pages count once per mapping and short peaks can fall between
samples. These numbers describe process footprints. The admission
decision uses private dirty pages.

After the scavenger change, the same three-sample, five-campaign
benchmark measured 731.4 ms without retention and 224.2 ms retained for the
32 MiB dirty case. Median worker minor faults fell from 205,402 to
12,005. With the controller reaching 69,904 KiB over repeated campaigns,
the median sampled aggregate peak rose from 181,296 to 251,308 KiB.
The clean 32 MiB case again made no promotions. Repeated measurements
include heap space still resident from earlier campaigns.

### Automatic policy selection

The default is `-policy auto` for both fixed and variable quanta. Each
top-level test gets a fresh controller. It samples the baseline once per
quantum, then tries FIFO, LinUCB, uniform, UCB, coverage, hints and mixed
once each while work and budget remain. A UCB1 bandit allocates further
trials using each strategy's mean reward and selection count. The
[controller](src/testing/explore/controller_linux.go) removes each
chosen candidate from the shared queue for that quantum. Switching
strategies costs no extra baseline, checkpoint or trial budget.
With multiple quanta, [the optional short rotation](#short-searches-across-quanta)
trades some strategy diversity for earlier revisits.

The [allocator](src/testing/explore/policy_linux.go) credits only the
strategy that selected a trial. All strategies learn from its observations.
Parents and quantum queues retain separate totals for coverage, hints and
combined feedback. Each new arm starts with its own result. The controller
updates the immediate parent and can revise earlier actions using
[discounted credit](#6-reinforcement-learning). The JSON report records
the requested policy, baseline count and automatic allocation by strategy.

The [contextual bandit](src/testing/explore/linucb_linux.go) uses disjoint
LinUCB models for squeezes, select overrides, timer overrides and named
faults. The first 16 distinct fault names receive individual models in
trace order. Further names share a model to bound memory. The controller
chooses a live quantum with UCB, then scores up to 32 candidates with
the predicted reward plus one standard uncertainty bonus. Each model
starts with identity covariance and zero weights. A rank-one update
learns from each attempted intervention. The 21 coordinates encode a
constant, depth, quantum, contest position, candidate count, parent
compute yields, novelty, goal attainment, four named observations each
for `Cover`, `Sometimes` and `State`, and a new `Maximize` record.
Names are assigned in trace order. Only the parent trace and proposed
action supply features. Wall time and checkpoint reuse never enter the
model. Physical checkpoint admission stays with the cost model.

### Learning across campaigns

The runner keeps [bounded training history](src/testing/explore/training_linux.go)
for `auto` and forced `linucb` in separate [YogaDB records](misc/dst/bugs/learning.go).
Keys under `pont/learning/1/` hash the binary digest, mode, top-level test
and subtest filter. The workload checks its mapped executable, setup
identifier, platform, runtime version and settings before accepting the
rows. A different seed is allowed. A changed setup or runtime starts
cold and replaces that slot on the next successful update. Use `-fresh`
to bypass reads and writes. Other policies, record, replay and reduction
never use this cache. The Greenpack finding namespace stays independent.

On successful completion the runner saves up to 64 recent interventions
with their features, strategy, direct reward and corrected target. The
64 KiB record has a SHA-256 checksum. Feature names expire with their last
supporting row. Names and values over 256 bytes combined and the overflow
fault model stay local to the campaign. Each saved row has one quarter
the weight of a new observation when fitting LinUCB. After the initial
strategy rotation, UCB1 can use one virtual observation per strategy
at its historical mean. Neither contributes to reported trials or
rewards. The controller rebuilds the queues, novelty sets, random
stream, quantum statistics and checkpoints for every campaign.
`TrainingLoaded` and `TrainingSaved` count rows when nonzero.

`TestHeldOutTraining` runs 24 trials per seed from 8101 through 8132.
The encounter order of eight named links changes each time. A failure
requires dropping three specific links. In one experiment their
identities stay fixed. In the other they change with the seed. Each
warm sequence begins cold and transfers history 31 times. The test
replays the first failure on every solved seed.

| Relevant links | Uniform / 32 | Auto cold | Auto with history | LinUCB cold | LinUCB with history |
|---|---:|---:|---:|---:|---:|
| Fixed | 7 | 18 | 25 | 31 | 32 |
| Changing | 3 | 18 | 18 | 32 | 27 |

Transfer helped automatic discovery on the stable task. Forced LinUCB
lost five solves when the relevant sites changed. Keep an independent
cold control when evaluating history on another workload.

### Held-out policy evaluation

On Linux/amd64 the expanded seven-stage comparison ran each policy on
96 cases with 24 trials per case. Each solved case required replay.
Coverage sums the distinct points in each search. The first-failure
column averages only solved cases. The quantum comparison used 16 trials
per case and a separate set of 48 cases.

| Policy | Schedule cases solved / 96 | Mean trial of first failure | Coverage points | Quantum cases solved / 48 |
|---|---:|---:|---:|---:|
| Auto | 83 | 12.5 | 664 | 5 |
| FIFO | 33 | 13.9 | 672 | — |
| Uniform | 42 | 13.3 | 654 | 6 |
| Coverage | 45 | 11.4 | 669 | — |
| Hints | 55 | 13.3 | 657 | — |
| UCB | 56 | 11.5 | 596 | 12 |
| Mixed | 49 | 11.2 | 631 | 14 |
| LinUCB | 56 | 14.4 | 656 | 13 |

In the release run, auto solved 28 of the 32 unhinted schedule cases
and reached 224 coverage points. Uniform solved 14 and reached 218.
The table below uses elapsed search time, including unsuccessful cases
in the cost per point. The first failure mean includes solved cases
only. These timings include concurrent host activity.

| Schedule policy | Mean ms to first failure | ms per distinct coverage point |
|---|---:|---:|
| Auto | 15.0 | 4.64 |
| FIFO | 16.4 | 3.61 |
| Uniform | 15.3 | 4.06 |
| Coverage | 12.9 | 3.93 |
| Hints | 15.4 | 4.18 |
| UCB | 12.5 | 4.55 |
| Mixed | 12.9 | 4.42 |
| LinUCB | 17.8 | 4.58 |

Auto solved the most schedule cases. An earlier comparison before
discounted credit on seeds 6001 through 6032 gave auto 152 solves out of 192, LinUCB 134
and uniform 63. On the unhinted cases, the summed coverage counts were
446, 444 and 440 respectively. FIFO reached 448. The automatic policy
does not guarantee the highest coverage on every workload.

Mixed solved the most quantum cases. An earlier quantum comparison
on seeds 5001 through 5064 across absent, informative and misleading
hints gave mixed 54 solves
out of 192, UCB 47, auto 39, LinUCB 33 and uniform 24. These are small
synthetic workloads. Trying seven strategies leaves little budget to
exploit a productive one when four baselines consume four of 16 trials.
Keep the override for workloads where a controlled comparison favors
a single strategy.

The bounded RPC, Tube isolation and Tube recovery probes ran all eight
modes on seeds 3001 through 3004. All 96 campaigns finished their 24
trials, with no failures observed in 2,304 trials. Each of the 12 auto
campaigns sampled all seven strategies. Across those campaigns, 12
baselines and 276 selected interventions accounted for the full budget.
These probes verify allocation on larger workloads. With no failures,
they cannot rank the strategies by bug detection.

### Developer guidance experiments

`TestHeldOutGuidance` selects three out of eight named drop sites per
seed. A failure requires all three injections. Each automatic campaign
starts cold and gets 24 trials. A solve requires a successful replay.
The release test uses seeds 7001 through 7032. A separate comparison
used seeds 7201 through 7264, varying rarity and delayed credit independently
with Go test overlays. For flat rewards, each transition or reached
goal was worth 0.5. For direct credit, the discount was zero.

| Developer signals | Flat, direct / 64 | Flat, delayed / 64 | Rarity, direct / 64 | Rarity, delayed / 64 |
|---|---:|---:|---:|---:|
| None | 15 | 15 | 15 | 15 |
| Common and useful `Sometimes` goals | 18 | 18 | 25 | 25 |
| `State` | 55 | 55 | 61 | 61 |
| `Maximize` | 42 | 42 | 42 | 42 |
| All three | 54 | 54 | 62 | 62 |

Rarity helped on this synthetic workload. Delayed credit produced no
additional solves here. In an earlier experiment on seeds 7101 through
7164, propagating numerical records reduced `Maximize` solves from 46
to 43. The controller now rewards numerical records immediately only.
Reducing the weight of a lone `Sometimes` goal also decreased automatic
schedule solves from 83 to 79 on the seven-stage comparison. Keeping
full weight until a competing goal or measurement appears restored 83.
These comparisons do not establish a benefit on real protocol bugs.

### Earlier five-policy comparison

The controller owns a seeded PRNG. Each trial's mutation candidates
share one bandit arm. A child's new coverage or reached goal rewards
its parent. UCB adds an exploration bonus based on visits. Mixed alternates
greedy and UCB selection. Each individually selected adaptive policy
reserves every fourth step for uniform sampling from the pending queue.
Automatic selection instead includes a dedicated uniform strategy.

With the selector weights fixed, seeds 1009 through 1024 chose target
sites in a seven-stage fixture. Two or three specific reversals were
required. Each policy received 24 trials and a two-second wall cap on
each seed. All 480 campaigns completed their trial budgets. Each solved
seed required successful replay of the archived signature. Cells count
solved seeds out of 16.

| Required reversals | Hint | Uniform | Coverage | Hints | UCB | Mixed |
|---:|---|---:|---:|---:|---:|---:|
| 2 | Absent | 11 | 11 | 11 | 10 | 10 |
| 2 | Informative | 11 | 11 | 14 | 11 | 12 |
| 2 | Misleading | 11 | 11 | 12 | 9 | 10 |
| 3 | Absent | 3 | 4 | 3 | 8 | 6 |
| 3 | Informative | 3 | 4 | 12 | 9 | 7 |
| 3 | Misleading | 3 | 4 | 2 | 9 | 5 |

Across the 480 campaigns, 247 found and reproduced the planted failure.
After the supervision changes, all 30 rows matched the earlier results
for solved seeds, trial counts, first-failure trial sums and coverage.
For three reversals with informative hints, the following means describe
the release run. First-failure measurements use only solved seeds. The
last column includes all 16 searches and divides total search time by
the sum of per-campaign coverage counts.

| Policy | Solved | Trial of first failure | First failure (ms) | Coverage points | ms per point |
|---|---:|---:|---:|---:|---:|
| Uniform | 3 | 18.7 | 14.5 | 109 | 2.80 |
| Coverage | 4 | 11.5 | 8.8 | 111 | 2.78 |
| Hints | 12 | 15.6 | 12.7 | 110 | 3.15 |
| UCB | 9 | 13.3 | 10.6 | 97 | 3.36 |
| Mixed | 7 | 12.6 | 9.4 | 107 | 3.02 |

The coverage selector found a failure quickly on the four seeds it
solved and missed twelve. Changing the hint to a misleading one dropped
the hints policy from twelve solves to two. These related synthetic
workloads give limited evidence for selecting a general default.

For external validation, seeds 2003 through 2018 were reserved for RPC,
Tube isolation and Tube recovery.
The protocol assigns each selector 24 trials and a 60-second process
deadline. For a separate bounded-fanout experiment, reserve seeds 3001
through 3004 on the same three workloads with six children per trial,
the same trial and time budgets and unchanged selector weights. Its JSON
Lines ledger records observed states and fresh-process
replays of each distinct failure per campaign.

```sh
export GOROOT="$(pwd -P)" CGO_ENABLED=0
export PATH="$GOROOT/bin:$PATH"
PONT_HELD_OUT=1 go test -count=1 -v -run '^TestHeldOut(Policies|Cooperative|Quanta|Guidance|Training|Rotation)$' testing/explore
go test -run '^$' -bench '^BenchmarkCostCampaign$' -benchtime=5x -count=3 testing/explore
PONT_CHECKPOINT_SOAK=30m go test -count=1 -v -timeout=32m -run '^TestCheckpointSoak$' testing/explore
PONT_CHECKPOINT_SOAK=30m go test -count=1 -v -timeout=32m -run '^TestCooperativePromotionSoak$' testing/explore
python3 misc/dst/evaluate.py --tube "$RPC25519" --output /tmp/pont-evaluation
python3 misc/dst/evaluate.py --bounded --tube "$RPC25519" --output /tmp/pont-bounded
python3 misc/dst/evaluate.py --paired-baseline --tube "$RPC25519" --output /tmp/pont-paired
RPC25519="$RPC25519" misc/dst/release-soak.sh 3600
```

The soak runs the Linux matrix and builds its workloads once. It tests
concurrent execution and serial recovery of the same batch, runs the
held-out comparisons and starts two long-lived controllers alongside the
repeated integration tests. The serial controller forces a promoted
checkpoint loss every thirteenth cycle, alternating between idle and
in-flight losses. The cooperative controller repeatedly discovers the
three-gate failure, advances a checkpoint and checks replay. Both check
heap growth, private dirty pages and descriptor counts. The cooperative
test also checks for descriptor leaks in the initial supervisor.
The integration loop rotates
the RPC campaign policy, changes workload seeds and shuffles test order.
It checks timeouts and process loss, replays RPC, Tube isolation and
Tube recovery in fresh processes, checks learning across YogaDB reopens
and verifies exact Greenpack export. Every eighth iteration also runs
two trials of the repeated leader failure probe and independently
records and replays its baseline when Tube is available. A probe
recording must have the requested seed and test, a nonempty trace,
observations, a clean exit and no timeout or failed assertion. Even a
perfect replay of a truncated recording fails this gate.
The output directory contains the logs, per-iteration RPC metrics,
binary hashes, completed iterations and final result. Omitting `RPC25519`
skips the Tube probes. Set it to the absolute path of a local rpc25519
checkout to run all probes. The three Python evaluations require it.

### External workload results

All 240 campaigns on seeds 2003 through 2018 finished the assigned
24 trials. Each of the five policies reached the same summed count of
distinct per-campaign named coverage points. RPC reached 7,087, Tube
isolation 96 and Tube recovery 48. The 5,760 trials yielded no failures.
A previous implementation queued all alternatives at a choice site
before inserting one scheduler mutation. It reached 7,489 RPC points.
The current queue alternates individual alternatives with squeezes, even
with zero fanout, to keep a many-way choice from filling a small budget.
This cost some RPC coverage. For seed 2003, all three builds produced
identical baseline decisions and observations before any mutation.

A controller with only one parent to choose from cannot usefully allocate
work among prefixes. This led to the optional `-fanout` control and a
paired test on fresh seeds.

For each workload below the paired comparison used all five policies,
four fresh seeds and 24 trials, for 480 trials per row per configuration.
The default queue spent all 480 trials on the baseline or a single change.
A cap of six children per parent distributed candidates across the trace.
No campaign exhausted its budget early or recorded an unreachable override.

| Workload | Combined trials with cap | Deepest plan | Coverage points, default | Coverage points, cap 6 |
|---|---:|---:|---:|---:|
| RPC | 395 | 11 | 8,900 | 6,036 |
| Tube isolation | 362 | 7 | 120 | 120 |
| Tube recovery | 380 | 10 | 60 | 60 |

The capped campaigns explored 1,137 combinations. On RPC, the cap yielded
1,125 points each for uniform and hints, 1,316 for coverage, 1,185 for
UCB and 1,285 for mixed. Each selector reached 1,780 without the cap.
Coverage points count distinct logged names within each campaign and
are summed across campaigns. Keep the fanout limit opt-in and compare
both settings for a new workload.

All three evaluation manifests matched the runner, RPC and Tube binaries
from the final release soak. Across 360 external campaigns and 8,640
trials, there were no failures or unreachable overrides. The external
runs therefore measure exploration behavior and provide no evidence
that any policy discovers more real bugs.

### Runtime compatibility

Run standard-library tests from the physical `$GOROOT/src` directory so
that their module defaults match this toolchain. The release script
checks the single-thread and simulation runtime tests, signals, processor
and scheduler metrics, subprocess behavior, dependency boundaries, PIE
builds, synctest, explorer tests and the external runner module. Ogilvie's
test environment reports that multiple OS threads are unavailable.
The thread exhaustion helper checks completion on one thread. The direct
thread creation test requires the single-thread runtime to reject the
request. The signal helpers use pollable pipes. Debugger tests that
need a second running thread and periodic GC that requires sysmon are
outside this configuration.

The broader test run exposed a lock count left on the single shared M
after a goroutine yielded or exited. Ogilvie now saves both logical nesting
counts with each suspended goroutine and clears them on recycling.
Direct coroutine transfers keep the donated counts. Isolation, nesting
and iterator tests passed 1,000 repetitions each. This adds eight bytes
to the goroutine descriptor on amd64. The OS thread remains shared,
including any per-thread state set by application code.

A long-lived controller stress run exposed a lost acknowledgment when
a promoted checkpoint was killed as it accepted a request. The new
socket protocol tags each request with its destination. The root sends
one retirement notification when it reaps the promotion and discards
stale suffix commands. A completed worker reply remains readable even
when the promotion exits before the controller reads it. The controller
retries lost work from the root. A further test killed the promotion
while its worker was running. The orphaned worker initially fell to the
controller to reap. The dedicated root now acts as a Linux child
subreaper and waits for the worker before returning the shared mailbox.
Five regression cases passed 1,000 repetitions each, including controller
death, interrupted release, idle and in-flight losses and retirement with
an unread reply. Separate tests overflow all three capture buffers and
then reuse the same root.

RPC seed 1010 exposed a replay mismatch at decision 425. The automatic
test probe and explicit replay inherited different amounts of
reclaimable memory. The background scavenger yielded once per batch,
putting an extra system goroutine in the recorded queue. In exploration
workers it now finishes one wake before parking. Ordinary simulations
retain their fairness yield. The decision checks are unchanged.
Independent record and replay processes passed 202 pairs including
seed 42, seed 1010 and the range 1009 through 1208.

### Long-duration release results

The first failure occurred 86 seconds into a checkpoint soak. Several
early integration runs also read an edited shell script at teardown and
failed their final checks. The script now parses the entire run before
building, checks for early controller exit and verifies executable hashes.
The table counts only completed runs with those checks and with
alternating idle and in-flight checkpoint losses. Both included Tube.

| Runtime | Duration | Integration cycles | RPC trials | Stress promotions | Forced losses | Peak live heap (bytes) | Peak root private dirty (KiB) |
|---|---:|---:|---:|---:|---:|---:|---:|
| Before lock accounting change | 22 min | 162 | 7,776 | 549,488 | 42,269 | 126,680 | 920 |
| With per-goroutine lock counts | 15 min | 111 | 5,328 | 381,543 | 29,350 | 126,520 | 920 |

Heap and private dirty figures are samples from the long-lived controller
and its root. Descriptor checks passed throughout and after close. Every
cycle verified the planted bug in a fresh process, checked its exported
Greenpack digest, then recorded and replayed RPC, Tube isolation and Tube
recovery. On the final build, the rotating RPC search executed 4,812
combined trials with a maximum depth of 17. It recorded no failures or
unreachable overrides. Its 101 cost-based promotions yielded 293 reuses.
Fifty promotions were retired as unprofitable when the next selected
trial needed a different prefix.

For a paired comparison, repeat seeds 1009 through 1119 in the same
five-policy rotation, with 48 trials and six children per parent.
Alternate which budget runs first on each seed. The two sets of 5,328
trials matched the original run on coverage, depth, combined trial count,
failures and unreachable overrides. Summed campaign wall time was 13.51 s
without retention and 13.57 s with a 64 MiB budget. Retention was faster in 45
of 111 pairs. Worker minor faults fell from 2,419,385 to 2,351,186.
The paired run promoted 124 checkpoints, illustrating the sensitivity
of admission to timing. This comparison used the earlier zero-budget default.

### Compiler-assisted scheduling

After optimization and before lowering to machine instructions, the
compiler charges a countdown on taken loop backedges, including loops
formed with `goto`. The slow path calls `runtime.goschedguarded`. When
a receive is the last effect on an unconditional backedge the compiler
can fold the poll into the receive. Recursive call groups and functions
making indirect calls after inlining also poll on entry. Unoptimized
builds keep the checks. Slice range loops retain a typed base across
the backedge so the collector can relocate a suspended goroutine's stack.

Runtime-critical packages, nosplit functions, system-stack code, ABI
wrappers, shared type equality and hash helpers, and special uintptr
argument paths are exempt. The runtime checks the current goroutine,
processor and preemption state before switching. No timer signal or
extra thread drives these decisions.

Ordinary code starts a slice with 65,536 polls. A direct handoff shares
the remainder. Limiting consecutive priority handoffs to eight also covers
chains of tiny goroutines. Removing priority entirely broke the upstream
`Timeout` and `Cockroach7504` leak scenarios. Outside simulation, return
from a syscall caps the remaining budget at 64 and the scheduler checks
ready descriptors every 61 ticks even with runnable work. Linux CPU
profiling works outside simulation. Fork still rejects an active profiler.

Simulation resets the budget with the seed. Workers take their own
`Limits.Quantum` or the runner's `-quantum` override. Expiration requeues
the current goroutine behind runnable work. The existing squeeze, policy
allocator and replay stream handle any resulting contest. Supervisors
suppress compiler yields while parked. A promoted prefix preserves both
the partial budget and the count of yields. Replay and reduction restore
the archived quantum, and replay checks the completed worker's yield
count in addition to choices and observations.

The [CPU-bound example](DST_USER_GUIDE.md#explore-a-cpu-bound-operation)
pairs the deliberately faulty `TestBrokenBatch` with `TestBatch`, which
stages the count privately and publishes it in one atomic store. With
seed 42, mixed policy and 12 trials available, the coverage build produced
the same trial and yield counts for both. Only the faulty control failed.

| Quantum | Trials run | Compute yields | First failure in control |
|---:|---:|---:|---|
| 65,536 | 1 | 0 | None |
| 1,024 | 3 | 6 | Trial 2 |
| 512 | 6 | 30 | Trial 3 |
| 1 | 12 | 31,212 | None |

The counts are build-specific. This example tests control and replay.
It cannot establish a preferred policy or universal quantum.

### Learning the quantum

The [adaptive campaign](DST_USER_GUIDE.md#learn-the-quantum-and-the-schedule)
selects a dispatch budget for each trial. Use `-quanta auto` for
65,536, 16,384, 4,096, 1,024, 256 and 64 polls, or give an ordered
list of 2–16 distinct positive uint32 values. A fixed `-quantum`
uses one queue. Use `-policy fifo` for the original generation order.

Each quantum gets one root and a separate queue. After sampling the
roots, the controller chooses a nonempty queue and then a child in it.
The same trial reward updates the quantum average and the parent arm.
The novelty sets and trial counter are global. UCB uses visits to the
quantum at the first level and visits to the parent at the second.
Uniform samples queues and then children. FIFO rotates between queues.
Quantum visits start over for each campaign. A quantum cannot change mid-trial.
No new runtime instrumentation or archive fields are needed.

An ordinal in one trace can name a different contest at another quantum.
Only children of the same quantum inherit that trace's interventions.
Each quantum has its own prefix prices. A switch ends the current reuse
group, accounts for its admission cost and releases the parked process.
Promotion and suffix execution also check the original quantum. The
controller restores the checkpoint's configured budget on return.

With seed 42 and 12 trials available, `-quanta auto` and mixed used all
12 trials on the coverage build of `TestBrokenBatch`.
The first failure came on trial eight with a squeeze at 1,024. The
corrected batch passed. This demonstrates discovery across budgets.
The following experiments check whether feedback changes allocation.

* In `TestQuantumLearning`, the same two queues remained live for 32 trials.
  Rewarding a late snapshot sent 25 mixed trials to 65,536 and seven to
  1,024. Rewarding an early snapshot sent eight to 65,536 and 24 to 1,024.
  FIFO split both runs 16/16.
* In `TestHeldOutQuanta`, seeds 2001–2016 selected a hidden read window
  and one of six later pairs that had to run in reverse. Each policy got
  16 trials per seed, including four roots at 512, 768, 1,024 and 1,280.
  The informative hint identified the read window. The misleading hint
  identified another window. Neither named the required pair. Each
  solved seed required a successful replay of the first failing trial.

| Hint | Uniform solved | UCB solved | Mixed solved | Mixed trials at the target quantum |
|---|---:|---:|---:|---:|
| Absent | 2/16 | 3/16 | 2/16 | 73/256 |
| Informative | 2/16 | 5/16 | 9/16 | 128/256 |
| Misleading | 2/16 | 4/16 | 3/16 | 43/256 |

The target quantum centers the first read in the selected window.
Squeezes can also shift a later read into that window. The last column
measures how often the policy selected that quantum. The comparison covers 144
small synthetic campaigns. A useful hint improved mixed here, while
absent hints yielded the same solve count as uniform. It does not
establish a general speedup over a well-chosen fixed budget.

The release script runs all four held-out suites and exercises automatic
quantum selection on the broken and corrected batch each iteration.
A 40-second smoke run without Tube completed seven iterations in 44
seconds across all five rotating policies. Each iteration replayed the
broken batch and checked that the corrected one produced no bug IDs.
The concurrent checkpoint stress test completed 17,034 promotions and
1,311 forced checkpoint losses.

### Broader runtime qualification

Run `(cd src && ./all.bash)` on Linux with `CGO_ENABLED` unset to test
the default pure Go toolchain. When a host C compiler is available, dist
also runs `runtime:onethread_cgo` for native allocation, same-thread panic
recovery and thread-lock isolation. Setting `CGO_ENABLED=0` explicitly
omits this additional check.

The full upstream `CGO_ENABLED=1` suite is incompatible with this runtime.
For example, `TestTraceCgoCallback` calls Go from a newly created pthread
and the cgo test package starts a foreign callback during initialization.
The terminal reads in `TestCopyFromTTY` and `TestSpliceFile` can also block
the only thread while a writer is waiting to run.

The unchanged cancellation race in `context` and the upstream preemption,
GC fairness, post-syscall and stop-the-world tests now pass. The compute
squeeze and buffered receive tests each passed 100 repetitions and 10
more with optimizations and inlining disabled and SSA checks enabled.

`cmd/dist` prints package-specific exclusions for the single-thread
configuration. It leaves upstream tests intact. Direct `go test` still
runs the requested tests and can hang in deliberately blocking cases.
Use `(cd src && ../bin/go tool dist test --no-rebuild -run '^(context|internal/trace|os|runtime|sync|syscall)$')`
after rebuilding. These exceptions are listed in `pontTestExclusions`.

| Package | Incompatible assumption |
|---|---|
| runtime | Several simultaneous threads, thread replacement, parallel pinned readers, or a profiler reader blocked in a syscall instead of parked |
| os | A second thread opens a FIFO or unblocks a blocking pipe read |
| syscall | A second thread closes a pipe during a raw read |
| internal/trace | A trace records a processor count change or runs during a raw blocking read |
| sync | A stripe grows when GOMAXPROCS doubles |
| cmd/api | The API comparison typechecks unsupported targets including linux/386 |
| cmd/go | A nested test waits for parallel subtests while holding the only test slot. Three scripts link 32-bit executables and another requires a C archive |

The driver checks target and runtime compatibility when planning a link.
This lets metadata queries, dry runs and standalone package compilation
work for other targets. The WebAssembly control flow and race-detector
assembly tests run unchanged. Dist passes the actual builder target to
`cmd/internal/testwasm` so the upstream tests skip linking WASI binaries
on Linux. Explicit `GOMAXPROCS` values can request
up to 32 compiler workers, all goroutines sharing the same thread.
Dist uses up to eight package jobs, eight test slots in the Go command
and compiler test harnesses, and four concurrent build variants.

The Go command uses nonblocking file lock attempts with a capped delay
so a local lock holder can run. In particular, concurrent module fetches
for the same VCS directory can otherwise deadlock the command in `flock`.
The raw syscall still blocks the thread.

These limits also apply to user code. Blocking foreign calls, assembly
loops and permanently pinned critical sections can stall the process.
A runnable loop prevents synctest virtual time from advancing.

## Linux runner and bug corpus

The runner vendors its dependencies for offline builds. When updating
them, keep `golang.org/x/sys` aligned with `src/go.mod`, then run
`go mod tidy` and `go mod vendor` in `misc/dst`. Run
`go test -short cmd/internal/moddeps` from `src` to check the tree.

Build the runner and test executable with Ogilvie on Linux/amd64
or Linux/arm64.
The runner uses the test binary's Go matcher for `-run`, including
slash-separated subtest filters. Omit the flag to select every compiled
top-level test. Each gets an isolated process, a fresh checkpoint and a
separate trial budget. The automatic worker runs Go's test lifecycle
through cleanup, records top-level skips and converts test failure into
an invariant violation. The archive binds the selected test and any
subtest filter to its setup. Replay restores both. See the
[ordinary test guide](DST_USER_GUIDE.md#explore-an-existing-test-suite).

An explicit `Freeze` encountered in the automatic baseline hands control
back to the original process, which runs the test's own checkpoint
protocol. The probe exits before any nested fork. Keep setup repeatable
because the code leading to an explicit checkpoint can execute twice.
Replay of an explicit workload goes straight to its protocol.

The runner launches a fresh workload executable for each replay or reduction.
Its YogaDB directory survives process exit. Each immutable value is a
versioned Greenpack record keyed by the SHA-256 of its exact bytes. It
contains the original compressed decision archive, seed, setup identifier,
executable digest, failure signature and optional original finding ID.
Export returns the bytes stored in YogaDB. Archive extraction preserves
the original compressed bytes too. Keep the workload executable for replay.

`dst list` groups findings by signature, setup and executable digest,
largest group first. Each group shows one example ID. The scan checks
the Greenpack records without decompressing the replay archives.
`dst list ID` returns every ID in that group as JSON. Scripts can use
`dst -ids list` for the full JSON array across all groups.

From the Ogilvie root, the following runs the planted three-decision failure.

```sh
export GOROOT="$(pwd -P)" CGO_ENABLED=0
export PATH="$GOROOT/bin:$PATH"
cd misc/dst
go build -o /tmp/dst .
go test -c -o /tmp/ordering.test ./demo
p=/tmp/dst
"$p" -db ./bugs.db -bin /tmp/ordering.test -run TestOrdering -trials 128 campaign
"$p" -db ./bugs.db list
# Set id to the example ID printed for the group of interest.
"$p" -db ./bugs.db list "$id"
"$p" -db ./bugs.db -bin /tmp/ordering.test -run TestOrdering replay "$id"
"$p" -db ./bugs.db -bin /tmp/ordering.test -run TestOrdering reduce "$id"
"$p" -db ./bugs.db inspect "$id"
"$p" -db ./bugs.db export "$id" finding.greenpack
sha256sum finding.greenpack
"$p" -db ./bugs.db archive "$id" finding.pont
```

To choose a custom checkpoint, call `c.Control(seed, setup)` immediately after
`Freeze` and perform normal parent cleanup when it reports handled.
The campaign combines squeezes, immediate select alternatives, timer
ties and simulated faults. Squeezes default to one contested decision.
Use [`-max-squeeze`](#measuring-squeezes) for longer delays. Completed findings go into
individual spool files as they occur. Small findings are complete
archives. Medium-size findings can share 32 KiB chunks of a common prefix
in the append-only `trace.chunks` file. Each chunk is compressed
independently. Coverage uses differences between sparse block IDs.
The writer indexes up to 65,536 chunks and publishes a manifest by
rename after closing the chunks. The reader verifies the reassembled
digest and restores the standalone PONT2 archive before Greenpack
encoding. Above 524,288 total trace and choice words the writer emits a
standalone PONT3 recording. The runner imports completed files when the workload exits,
including on failure, and retains the spool on error. Preserve the
directory together for `dst save FILE` recovery.
Use `record FILE` and `replay FILE` for successful branches as well.
The separate Go module keeps YogaDB and generated Greenpack code outside
the runtime. Its store also provides Capture, Verify and Reduce for custom
controllers that need synchronous persistence after each failing branch.

At seed 42, the demo produced four failing records. Reduction of a
two-squeeze finding retained one squeeze, one select override and one timer
override. Separate workload processes reproduced the saved failure. Exported
Greenpack bytes hashed to their original key. A reopen test also retrieved a
132,915-byte record intact. Fresh processes replayed the FIFO RPC and
three-node Tube isolation archives. A second Tube probe wrote through a
live client session before freezing, crashed the leader, booted it again,
checked convergence and read the acknowledged value. Its seed-42 FIFO
archive also replayed in a fresh process. `TestFailovers` keeps one live
client through two successive leader crashes, elections and restarts.
It checks the commit index, convergence and every acknowledged key
after each of three writes, and reports the leader transitions.
The two-failover worker has a 30-second deadline to allow for ARM64
system emulation. Other workers have no deadline unless their workload sets one.

PONT2 archives bind the executable SHA-256, Ogilvie version, runtime settings,
seed and setup digest. Replay checks the interleaved decisions while the
worker runs and reports the first mismatch. Linux pidfd supervision enforces
an optional wall-clock deadline and records timeouts, wait status, panic location,
minor faults and peak worker RSS. Limits cover descendant count and virtual
address space. Tests kill a promoted checkpoint, time out noncooperative
workers, reuse the root, count descriptors and check reaping. The runtime
and controller reject unsupported thread, profiling, signal, mapping and
poller state. Workloads still need simulated I/O and deterministic inputs.
A worker crash can lose buffered observations.

### Linux on ARM64

Both targets use [the same checkpoint code](src/runtime/explore_linux.go).
Linux arm64 has no dedicated `fork` syscall. Passing only `SIGCHLD` and
a null child stack to `clone` gives the worker a private copy of the
calling stack and address space. Supervision uses `ppoll` on the pidfd
and control socket. The shared mailbox check rounds to the kernel page size.

To test an arm64 build from an amd64 checkout, run these commands from
the repository root after building Ogilvie.

```sh
out=$(mktemp -d)
echo "$out"
(
  set -e
  export GOROOT="$(pwd -P)" GOOS=linux GOARCH=arm64 CGO_ENABLED=0
  cd "$GOROOT/src"
  "$GOROOT/bin/go" test -c -o "$out/explore.test" testing/explore
  cd "$GOROOT/misc/dst"
  "$GOROOT/bin/go" build -o "$out/dst" .
  "$GOROOT/bin/go" test -c -o "$out/demo.test" ./demo
)
```

Copy those three files to an arm64 Linux machine or a full-system
`qemu-system-aarch64` guest with procfs mounted. Inside the guest run

```sh
./explore.test -test.v -test.timeout=10m
./dst -db bugs -bin ./demo.test -run '^TestBrokenBatch$' \
  -quanta auto -policy mixed -trials 12 campaign
```

In a full-system QEMU guest with 4 KiB pages, the seed-42 campaign found
the batch bug at 1,024 polls and replayed it. The corrected workload
produced no findings. The guest ran the explorer and YogaDB tests and
two successive `TestLostReply` campaigns. The second campaign loaded
the first intervention and saved two. Both reproduced and reduced
the same finding. RPC, Tube isolation, client recovery and two leader
failovers recorded 5,387, 534, 2,711 and 6,470 scheduler words respectively.
All four workers finished without a timeout or failed assertion and
replayed in fresh processes. Replay requires the exact saved binary.

See [runtime compatibility](#runtime-compatibility) for the fork and
cleanup tests and [broader runtime qualification](#broader-runtime-qualification)
for the supported toolchain configuration and exclusions.

## Third iteration results

The explorer now controls immediately ready select cases and equal-deadline
virtual timers as well as runnable goroutines. A three-node Tube cluster
survived 30 branches and 30 replays from live snapshots. A separate test
replayed a combined failure-search schedule and choice overrides in a
new process. The [implementation plan](#implementation-plan) also covers
the later client recovery and repeated failover probes.

### Tube leader isolation

[The cluster probe](misc/dsim/tubeprobe/cluster_test.go) uses the real
Tube test cluster, SimNet, NoDisk and a synctest bubble. It creates the
snapshot after the initial leader commits its no-op. Each worker isolates
that leader for three virtual seconds, heals the network, waits three
more and samples the nodes. At each observation it checks for duplicate
leaders in a term and a commit index below the checkpoint. After healing
it also requires one leader and agreement on term, leader name and commit
index. These are sampled checks. The deadline is an experimental bound.

On rpc25519 revision 934beefd each of three startup seeds (42, 43, 44)
ran FIFO and a two-decision squeeze at position zero. Each schedule
offered two contested selects and two timer ties. We ran the seeded path
and four single overrides per schedule and checked every result by root
replay. All passed. The seeded paths observed node 0 leading in term 3
at index 2 during isolation, followed by node 2 in term 4 at index 3
after healing. This tests election and replication progress. It does
not establish safety between observations or cover client writes,
crashes, durable recovery or arbitrary partitions.

From the Ogilvie root, set RPC25519 to a local checkout and run

```sh
export GOROOT="$PWD" CGO_ENABLED=0
work=$(mktemp -d)
(cd "$RPC25519" && "$GOROOT/bin/go" test -tags=synctest -c \
  -o "$work/cluster" "$GOROOT/misc/dsim/tubeprobe/cluster_test.go")
for seed in 42 43 44; do
  (cd "$work" && GO_DSIM_SEED=$seed ./cluster -test.v -test.timeout=45s)
done
```

### Decision controls and replay

`c.SearchChoices(plan, budget)` executes the seeded schedule and tries
one alternative at a time in trace order. `c.RunChoices` combines up to
32 ordered overrides with a squeeze plan. For example, after inspecting
the base result, change the second contest if it is a timer tie.

```go
if len(base.Choices) > 1 && base.Choices[1].Kind == explore.Timer {
    r, err := c.RunChoices(base.Plan(), []explore.Override{
        {Index: 1, Kind: explore.Timer, Pick: 1},
    })
    if err != nil { t.Fatal(err) }
    if err := c.Replay(r); err != nil { t.Fatal(err) }
}
```

Index counts selects, timer ties and fault gates together from zero.
Pick indexes the alternatives
with the seeded winner first. Missing indices, kind mismatches or invalid
picks return errors. Select recording visits ready cases in seeded poll
order under the channel locks, skipping nil channels and stale waiters.
It preserves normal channel operations and random draws. Blocking selects
without an immediate contest still resolve through the wait queues.
Virtual timers use per-heap registration numbers. Swapping tied entries
and their tie-break keys leaves deadlines and heap priorities unchanged.
Stopped and pending-modification entries are excluded.

Replay compares contest kind, site, actor, schedule position, ordered
candidates and pick as well as the existing trace and observations.
Each worker has a demand-paged Linux mapping with 512 MiB for scheduling decisions,
64 MiB for choices and 704 MiB for replay. The controller reserves one or two slots
per worker depending on the batch protocol. A simulation inherits one slot.
A promoted prefix keeps its choice records. SearchTree currently mutates squeezes only.
Minimize tries removing overrides and reducing squeezes while preserving
the failure signature.

`explore.Archive{Seed: seed, Setup: fixtureID, Result: r}.MarshalBinary()`
writes a versioned archive. Load it with `UnmarshalBinary`,
check the setup ID, seed the same executable and reconstruct the root
before calling Replay. Small recordings use gzip-compressed JSON (PONT2).
Long recordings use PONT3, with binary scheduling decisions and choices followed
by JSON metadata inside gzip. The decoder bounds the binary sections by worker
capacity and the JSON payload by 16 MiB.
Save only trusted local artifacts. The archive records the executable digest. For the 64-round fixture, 8,450 bytes of JSON
compressed to about 920 bytes. The live campaign still holds full traces.

Inside the checkpoint bubble, actors use bubble creation order with a
separate tag for the root. Select sites use text-relative addresses.
The independent-root test inserted 37 extra host goroutines in the replay
process. Both regular and PIE executables passed when replaying artifacts
from the same build. Host goroutine numbers, other bubbles, reflection
and changed binaries can still invalidate identities.

### How much did learning help?

[TestPolicyComparison](src/testing/explore/experiment_linux_test.go)
tries all 28 hidden pairs among eight independent arrival contests.
Exactly those two reversals trigger a failure. The first reversal is a
useful Sometimes hint. The misleading hint points to the next site instead.
Each placement uses a different simulation seed. Every policy gets FIFO
plus 12 trials. Uniform samples without replacement from eight singles
and 28 pairs using a seeded PCG. The search space is small enough to
audit the comparison.

| Policy | Targets found out of 28 |
| --- | ---: |
| Previous tree with useful hint | 10 |
| Uniform sample | 12 |
| Revised tree with useful hint | 16 |
| Revised tree without hints | 9 |
| Revised tree with misleading hint | 9 |

Backpropagation counted every result as a root visit, suppressing new
starting sites. The revision reserves roughly a quarter of early trials
for new starts unless the selected prefix gained a goal. A newly reached
goal gets a bonus for up to three visits. Reserving half reached 20 with
good hints but only 6 without them. The quarter setting trades some of
that upside for less dependence on hints. These values were tuned on
the fixture. They need independent validation. Uniform sampling remains
a necessary baseline. For spans of at least 64 contests, bit-reversed
order spreads probes through the suffix. The 128-site test reached site
64 on trial three including FIFO.

### Promotion economics

BenchmarkCampaign includes Freeze, 16 trials, promotion work, release
and Close. Ten campaigns per configuration on the same Linux/amd64 host
produced the following per-campaign measurements.

| Prefix | Promotion | Time | Minor faults | Resumes |
| --- | --- | ---: | ---: | ---: |
| Minimal | Off | 11.70 ms | 1,659 | 0 |
| Minimal | On | 12.70 ms | 1,644 | 6 |
| Four million arithmetic steps | Off | 64.55 ms | 1,731 | 0 |
| Four million arithmetic steps | On | 48.67 ms | 1,646 | 6 |

Promotion saved about 25% on the expensive prefix and cost about 9% on
the short one. RUSAGE_CHILDREN reported a 5,060 KiB peak in this run.
This cumulative high-water mark cannot distinguish simultaneous memory
use or private dirty pages. Minor faults include causes other than COW.
These results motivate measuring costs before promoting a prefix.

## Second iteration results

`SearchTree` found a two-squeeze invariant violation on trial 5. The
original single-squeeze search exhausted its eight trials without reaching
it. The three-stage test requires a reversed arrival order in the first
and last stages. Reversing the middle stage is irrelevant. The reducer
removed that extra squeeze and shortened the final delay from six
decisions to one. The resulting plan, serialized through JSON, reproduced
the failure on 100 consecutive root replays.

The original 20-trial campaign promoted three checkpoints and resumed 12 trials
from them. Every trial replayed from the original snapshot. A separate
test exited a suffix worker with status 9, reused its promoted parent, then
released the parent and reproduced the exit from the root.

## Running the prototype

Rebuild the complete toolchain together. An older compiler and a new
driver can disagree about the experiment string embedded in the version.
Remove `-onethread` from commands and `GOFLAGS`. The driver rejects it.
Single-thread execution remains mandatory even with `GOEXPERIMENT=none`
or `GOEXPERIMENT=noonethread`. Seeding simulation remains a separate choice.

From the repository root on Linux/amd64 or Linux/arm64, run

```sh
cd src
GOROOT_BOOTSTRAP=/usr/local/go ./make.bash
export CGO_ENABLED=0
../bin/go test -v -count=1 testing/explore
../bin/go test -v -count=1 ../misc/dsim/rpc_test.go ../misc/dsim/explore_test.go
../bin/go test -run '^$' -bench Branch -benchtime=20x testing/explore
../bin/go test -run '^$' -bench Promotion -benchtime=50x testing/explore
../bin/go test -run '^$' -bench Campaign -benchtime=10x testing/explore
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

The direct `SearchTree` API can reuse explicit `explore.Boundary()`
markers in the callback. For [automatic checkpoint placement](#automatic-checkpoint-placement),
run a `dst` campaign.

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
prefix tries single-decision delays at later sites before longer delays. The third iteration spreads these
probes across long traces.
The immediate parent receives the full branch reward, then each earlier
ancestor gets half as much as its child. Statistics and novelty sets
span all prefixes of this search and reset on a new campaign. This is
a heuristic with changing rewards and a growing set of arms.

The direct `SearchTree` API holds at most one extra live snapshot. When a prefix
has more suffixes to try, the controller can rerun it to the latest
marked boundary between squeezes. It verifies the recorded schedule
prefix. The worker waits on the control socket and
forks suffix workers. The root waits for that worker to exit. Each
suffix inherits the heap, events and compiler counters. Its trace
appends to the saved prefix. Switching to an incompatible plan releases
the promoted process. SearchTree releases it before returning. A trial
budget excludes promotion runs. Replay after search checks the whole
execution from the root, including boundary offsets and coverage IDs.

[`Minimize`](src/testing/explore/tree_linux.go) tries deleting overrides
and squeezes and shortening squeeze durations. It preserves the
[failure signature](src/testing/explore/search_linux.go), which records
ordered assertion names, a timeout, or exit status and panic site.
The budget counts candidate runs. Two additional replays check the input
and output. Unrelated failures can still have the same signature.

## Compiler coverage and Tube

For each application test binary, `go test -c` instruments the package
under test, excluding `_test.go` files. Use `-coverpkg` to select other
packages or `-cover=false` to opt out. This default leaves ordinary
`go test`, toolchain builds and standard library tests unchanged.
Ogilvie's own test binaries mark their subprocesses so that `go test -c`
also leaves temporary modules built by compiler tests alone. Those tests
inspect the original source names and inlining decisions. Explicit
coverage flags still work in these subprocesses.

Each forked worker has a private copy of the counters and a single
execution thread. A store of 1 records everything the explorer needs
about a block. The worker clears the counter values before the callback,
preserving the function headers. It reports executed counter offsets
in `Result.Blocks`. IDs are local to the binary. Each new ID earns 0.1
within the same reward cap. The reader accepts `set` and `atomic` modes
and excludes the SDK and hard-coded runtime dependency IDs. This change
is local to the fork worker. The public `runtime/coverage` APIs retain
their usual requirements. Implicit coverage runs silently.
An explicitly requested Go test coverage report only sees the controller.
The probe below uses ordinary `go test` and exercises a dependency, so
it requests the Tube package explicitly.

Run the optional [Tube probe](misc/dsim/tubeprobe/tube_test.go) from the
Ogilvie root with a local rpc25519 checkout. Set RPC25519 to its directory.
The `synctest` tag excludes Tube's diagnostic signal handlers, which
would otherwise prevent a safe fork.

```sh
export GOROOT="$(pwd -P)" CGO_ENABLED=0
cd -P "$RPC25519"
"$GOROOT/bin/go" test -tags=synctest -count=1 -v \
    -coverpkg=github.com/glycerine/rpc25519/tube \
    "$GOROOT/misc/dsim/tubeprobe/tube_test.go"
```

With local rpc25519 revision 934beefd, both the default `set` mode and
explicit `-covermode=atomic` passed 32 trials and 32 root replays.
Each recorded 61 to 86 Tube blocks per trial, 86 distinct blocks,
12 promotions and 18 resumes.

In an earlier iteration, three promotions served 27 trials. Restricting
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
* A checkpoint child waits on a socket and forks a worker for each plan.
  A cooperative request carries a whole round of plans.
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
  beyond the local ring, allocation and individual GC decisions remain
  outside this trace. Select and timer contests use the separate choice
  buffer described above.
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
conditions. Inherited descriptors share kernel state. The supervisor enforces
worker deadlines only when `FreezeWith` sets a positive `Limits.Timeout`.
Abnormal exits retain wait status
and completed trace records, but may lose events. The mailbox holds
67,108,864 scheduler words, 8,388,608 choice words and 256 KiB of JSON.
A four-worker run of Tube Test102 at seed 85 reached 2,018,583 scheduler
words and resumed three trials from one promoted checkpoint. Two Tube partition baselines used 184,521 and 126,858 scheduler
words and both replayed. Overflow identifies the exhausted buffer.
Automatic workers get up to 16 GiB of virtual address growth because
setup may open several 1 GiB read-only file mappings. Explicit checkpoints
retain the 1 GiB growth default. Host limits apply to both.
Use checkpoints serially, join worker work and close each snapshot.
In an explicit checkpoint callback use `Always` to report findings to the
parent. Ordinary tests can continue using `testing.T`.

## Implementation plan

Updated 2026-12-31. All six original milestones and the five follow-up
experiments have implementations. Qualification covers trusted pure Go
simulations on Linux/amd64 and Linux/arm64, with simulated resources
and a single controller. See [limits](#evaluation-and-limits) for what
the runtime can check. The [user guide](DST_USER_GUIDE.md) still labels
the explorer experimental.

The proposed next experiment is to [derive search goals from component
contracts](#solver-guided-exploration) and measure how often Ogilvie
can realize them in a running cluster.

| Original milestone | What is in the tree | Evidence |
| --- | --- | --- |
| 1. Replay | Versioned archives bind the workload, setup and seed. Replay checks each decision and reports divergence. | [Archive](src/testing/explore/archive_linux.go), [divergence and identity tests](src/testing/explore/supervise_linux_test.go), [independent RPC replays](#runtime-compatibility) |
| 2. Fork and cleanup | The runtime checks fork state and restores the worker poller. The supervisor limits workers, reaps them and recovers from lost promotions. | [Runtime](src/runtime/explore_linux.go), [resource checks](src/testing/explore/supervise_linux.go), [controller death](src/testing/explore/orphan_linux_test.go), [stress test](src/testing/explore/soak_linux_test.go) |
| 3. Interventions and reduction | Campaigns combine squeezes, selects, timers and named faults. Large findings share trace chunks. Reduction verifies the failure by replay. | [Candidate generation](src/testing/explore/controller_linux.go), [trace storage](src/testing/explore/spool_linux.go), [corpus round trip](misc/dst/runner_test.go) |
| 4. Checkpoint budget | The runner sizes a shared allowance for up to eight retained prefixes per test. [Parallel workers](#parallel-checkpoint-promotion) can resume several branches in a round. | [Retention tests](src/testing/explore/retained_linux_test.go), [budget tests](misc/dst/memory_linux_test.go), [time and memory measurements](#whole-campaign-measurements) |
| 5. Policy evaluation | Automatic selection, LinUCB, discounted credit, adaptive quantum allocation, developer guidance and bounded training history are implemented. | [Held-out comparisons](#held-out-policy-evaluation), [guidance](#developer-guidance-experiments), [training transfer](#learning-across-campaigns) |
| 6. Runner and integration | `dst` discovers ordinary tests, runs continuous or finite campaigns, saves Greenpack findings in YogaDB and supports replay and reduction. The Tube probe checks client writes through two leader crashes. | [Runner](misc/dst/runner.go), [store](misc/dst/bugs/store.go), [failover probe](misc/dsim/tubeprobe/cluster_test.go), [release script](misc/dst/release-soak.sh) |

### Scope of the evidence

The supported amd64 `all.bash` run passed with the documented
[single-thread exclusions](#broader-runtime-qualification). The new
batch, replay and reduction checks also passed in a [full-system ARM64
guest](#linux-on-arm64) with 4 KiB pages. The build containing the five
follow-ups completed 205 integration cycles in 3,615 seconds, including
9,840 RPC trials across all eight policies, 205 verified Greenpack
exports and 26 repeated-failover probes. The concurrent one-hour
controller run made 1,423,153 promotions and deliberately killed 109,474
checkpoints. The executable hashes checked out. This run preceded
the additional scavenger change described below.

After the GC pacing and interface cache fixes, the one-hour run passed
173 cycles in 3,603 seconds, including 8,304 RPC trials, 173 verified
Greenpack exports and 22 failover probes. The checkpoint soak made
1,494,833 promotions and deliberately killed 114,988 checkpoints.
All five held-out suites and all six executable hashes passed. This
run preceded the YogaDB v0.27.5 update and cooperative exploration.

The eight-policy [external evaluation](misc/dst/evaluate.py) completed
both paired runs on seeds 3001–3004 with the revised GC and matching
executable manifests.
Each ran 96 campaigns of 24 trials on RPC, Tube isolation and Tube
recovery. Fanout six produced 1,746 combined trials and 1,965 scheduler
swaps. The default queue produced zero combined trials and 1,431 swaps.
Neither run found a failure or an unreachable choice. After the scavenger
fix and before the change to GC pacing, a complete replacement for the
interrupted 16-seed run on seeds 2003–2018 finished all 384
campaigns and 9,216 trials, with 6,200 scheduler swaps, no failures
and no unreachable choices. The two paired searches and the longer
run regenerated identical ledgers and summaries with `--resume`.
Keep these results separate from the [earlier five-policy results](#external-workload-results).

### Follow-up experiments

The [user guide](DST_USER_GUIDE.md#run-a-large-suite-and-resume-it)
covers running a suite, interpreting scheduler swaps and resuming work.
The experiments below test where those controls help. The historical
and held-out comparisons pin one worker and zero retention so the
automatic width and checkpoint defaults do not change their baselines.

### Historical failures

[historical.py](misc/dst/historical.py) compares pinned revisions from
`rpc_hybrid` using [temporary fixtures](misc/dst/fixtures.py). It
runs one unmodified schedule per test, build and seed. Each comparison
then starts at its own baseline. The five arms are FIFO, uniform, mixed,
cold auto and history-enabled auto. Only the last arm reads and updates
training, in a separate database per budget. It starts cold on the first
seed. Under the eight-trial budget it loaded seven observations on the
second seed. Each test and build has a separate history.

Run the [comparison commands](DST_USER_GUIDE.md#reproduce-the-workload-comparisons)
with seeds 1101 and 1102. The initial comparison used atomic coverage,
fanout six, a squeeze limit of four and two simulated seconds for Brief.
One comparison allowed eight trials per campaign. The other gave two
seconds of search time, checked between trials. The runner deadline
was three minutes. This produced 132 campaigns, including 12 standalone
baselines. The wall-clock comparisons can finish a trial past the limit.

| Workload | Before the fix | After the fix |
|---|---|---|
| Tube forced partition | Both baselines and all 20 search campaigns detected premature acknowledgement on the first trial | No failures |
| Tube partition choice | Both baselines passed. FIFO found the failure on trial three for both seeds under both budgets. Mixed found it on trial eight for seed 1101 under the trial budget. The other 15 searches missed it | No failures |
| Brief per-document linearizability | Both baselines and all 20 searches passed within these bounds | No failures |

For Tube, the same regression from `2f7a76b0` runs on that fix and its
parent `c8892f52`. The original test cuts communication with both
followers before requesting removal of a peer. The adapter names the
failed invariant before the existing diagnostic. In the second test,
two concurrent sends determine whether to impose the partition before
the request or leave communication intact. This deliberately adds a
schedule-sensitive choice to a historical regression. It measures
control over that choice. It cannot establish how frequently a live
cluster would encounter the problem.

The five discoveries after a clean baseline all reduced to a single
squeeze at decision zero with duration one and no overrides. FIFO took
1.69–1.78 seconds to reach the failure and mixed took 4.57 seconds.
Each of the 27 positive campaigns reproduced its first example per
signature, reduced it and replayed the reduced archive against the
original executable. The two tests expose the same underlying defect.
No campaign was inconclusive. The results give no evidence of an
advantage for learned selection on this example.

Brief uses `72da4659` and `2f76eacd`. Both run the common in-memory
simulation. The adapter omits three unrelated regression tests, replaces
the unused cgo disk transport with a stub that panics if called and
replaces shared HTML and text diagnostics with named checks on the
original checker's result. A checker timeout, unrelated failure, skip,
runner timeout or unsuccessful replay is inconclusive. A bounded search
can miss a known defect. Preserve the executable, `BRIEF_DST_SEED` and
`BRIEF_DST_SECS` for replay.

Extending Brief to its usual **ten simulated seconds** changed the result.
On the first Pont build, seed 1103 passed its baseline on the pre-fix
Brief revision. All five search arms
found an illegal history within four trials. The auto finding reduced to
one squeeze at decision 44,077. The FIFO and uniform findings reduced to
individual timer overrides. At seeds 1104–1106 even the original schedule
failed. All 24 fixed-build campaigns passed. The checker establishes a
linearizability violation without attributing it to one of the three
defects fixed together in `2f76eacd`.

Two old-build campaigns on seed 1106 were inconclusive in the first
comparison. Their baselines failed, but replay saw a different runnable
queue. The [regression](src/testing/explore/fork_linux_test.go) isolates
the extra scavenger wake by forcing a GC between the second and third
of four senders. The [sweep path](src/runtime/mgcsweep.go) now performs
the scavenger work on the stopped worker's sole P. Scheduling and replay
still check the complete ordered candidate list. This change keeps the
scavenger out of a contest even when a collection moves. Ordinary
processes keep the background wake.

### Reproducing GC schedules

Both recording and replay call `runtime.GC()` immediately before the
[checkpoint fork](src/testing/explore/fork_linux.go). That removes
unreachable objects. It leaves live harness data and allocator state
in the snapshot. For example, changing the policy name can move a
retained environment string to another allocation size class.

In an instrumented ten-second Brief run at seed 1106, uniform and mixed
started with 1,131,360 marked bytes, while auto and replay started with
1,131,352. Both groups had the same initial 4 MiB goal. The eighth
automatic collection ran at scheduler position 88,772 in one group and
88,775 in the other. Padding the replay environment by 16 KiB moved it
to 88,781. The scavenger fix alone restored replay on all 48 Brief
campaigns but left these collection points different.

Forked workers now use an [allocation clock](src/runtime/explore.go).
Both generic and [compiler-specialized allocations](src/runtime/malloc_stubs.go)
charge request sizes. Each dispatch rounds its total up to 4 KiB units.
The [GC trigger](src/runtime/mgc.go) uses that budget independently of
the live heap and its percentage goal. The interval starts at 32 MiB,
scales with large requests up to 256 MiB, then scales by `GOGC`.
A prefix carries the clock into suffix workers. Explicit collections
remain possible and a configured memory limit can still force a collection.
The [worker tests](src/testing/explore/gc_linux_test.go) cover different
live heaps, promoted prefixes, allocation paths, GC controls and memory
pressure. Outside exploration, Go retains its regular heap-based goal.

Heap sampling also affected allocations indirectly. In a Tube symlink
test, the first differing request was a 56-byte interface switch cache
allocated by `fmt.Sprint` before the first worker collection. The
runtime used the same `cheaprand` stream to sample heap profiles and
decide when to grow interface caches. Disabling automatic GC left the
divergence in place. Disabling memory profiling made seven traces match.
[Forked workers](src/runtime/iface.go) now use inherited cache hits and
resolve misses without sampling new cache entries. This keeps profiling
enabled. Ordinary processes still update their caches. The new
`TestWorkerInterfaceCaches` failed on the old runtime and passed on
the revised runtime.

With a simulated clock throughout the test and its dependencies, the
revised worker matched all 8,000 samples in seven runs with different
environment sizes. Each sample checked compute yields, remaining
quantum, GC charges, unused charge and collection count immediately
before or after one of 4,000 checks against the symlink oracle.

Checking a heap threshold less often still depended on that threshold.
Counting unrounded allocation bytes moved three collection sites between
repeat runs. A fixed 32 MiB interval also caused 17 collections per
worker on the Tube isolation probe. The large-request adjustment reduced
the cost of rescanning those buffers. See the
[user guide](DST_USER_GUIDE.md#garbage-collection-during-exploration)
for the interval rules.

On the revised instrumented build, uniform, mixed, auto, replay and
replay with 16 KiB of extra environment data agreed on all ten collections.
The recorded scheduler positions were 62, 1,533, 15,902, 22,915, 50,499,
59,129, 66,248, 82,170, 92,460 and 100,028. The allocating goroutine,
choice count and compute yield count also matched at every collection.
The three searches produced the same baseline finding ID. These are
measurements for one executable and input. GC positions are diagnostic
measurements outside the PONT2 stream. Different application allocations,
dispatches or actual memory pressure can change the collection sequence.

On the uninstrumented runtime, two fresh runs per policy at seed 1106
used different temporary directories and environment sizes. Each pair
returned the same eight finding IDs in order for uniform, mixed, auto
and FIFO. All 64 fresh-process replays passed. The [ten-second Brief
comparison](DST_USER_GUIDE.md#reproduce-the-workload-comparisons)
completed 48 campaigns and 328 trials with no inconclusive results.
All 23 positive campaigns were on the old Brief build. All 24 campaigns
on the fixed revision passed. At seed 1103 the original schedule again
passed. Uniform and mixed first failed on trial three, FIFO on trial
four and both auto arms on trial eight. Reduction left one timer choice
for uniform, mixed and FIFO, and two for auto. Every reduced example
reproduced. Decision indices and successful interventions can change
when rebuilding the runtime.

### Measuring squeezes

The [campaign generator](src/testing/explore/controller_linux.go) counts
a swap when the recorded winner differs from the head of its runnable
queue. A completed trial contributes at most one to `SqueezedTrials`
and all its swaps to `SchedulerSwaps`. This includes any reused prefix.
The report gives totals per quantum as well. `MaxSwaps` counts actual
swaps in the busiest trial. `MaxSqueezeDuration` measures the longest
requested action in a completed plan. An unreachable override contributes
to neither swap counter.

With `-max-squeeze N` (1–32), a child can extend the last action by
one decision if the same actor still leads the next contest. The
generator omits the equivalent adjacent one-step action. This leaves
space in the 32-action plan and can change the depth seen by a policy.
[Tests](src/testing/explore/squeeze_linux_test.go) check the condition,
plan limit, replay and reduction. A three-sender example needs two swaps.
The reduced plan represents them as one action at a limit of two or
higher. [Retention tests](src/testing/explore/cost_linux_test.go) compare
root runs and reused prefixes.

A paired run of all 379 `rpc_hybrid/tube` tests used the same covered
binary, FIFO, four jobs, `-fresh -fanout 4 -trials 24 -timeout 3m` and
squeeze limits of one and four. Both ran 1,936 trials, including 745
with swaps, and made 1,113 swaps. Both had 25 skips, no runner errors
and no findings. At the higher limit, 68 tests used a longer action
and the longest spanned three decisions. Combining adjacent actions
reduced the count of trials with multiple interventions from 1,280 to
1,159. The two-second historical comparison also produced the same 27
positive campaigns with each limit. There is no demonstrated reason
to increase the default.

The repeat with the revised GC hit the three-minute runner deadline
on `Test051_partition_and_rejoin`. With `-timeout 6m`, both 379-test
sweeps reproduced the counts above, including the 68 tests with longer
actions. On the build with interface cache isolation that test took
185.62 and 179.80 seconds. The separate two-second historical comparison
completed all 132 campaigns (664 trials)
and reproduced and reduced all 27 positives. Its five discoveries after
clean baselines took 2.60–2.73 seconds with FIFO and 7.36 seconds with
mixed. The time limit applies between trials.

### Short searches across quanta

[TestHeldOutRotation](src/testing/explore/heldout_linux_test.go) uses
64 seeds (13101–13164), each with absent, informative and misleading
hints. Each trial budget includes four baselines at 512, 768, 1,024 and
1,280 polls. The table counts solved cases out of 192 per column.
Every solution required replay.

| Trials | Full auto | Short auto | Mixed | Uniform |
|---:|---:|---:|---:|---:|
| 12 | 45 | 40 | 29 | 36 |
| 16 | 47 | 46 | 61 | 42 |
| 32 | 95 | 93 | 99 | 72 |

The short rotation uses mixed, uniform and LinUCB. On scored selections
it ranks live quanta by `(1 + 2 × mean reward) / visits`. Within a
quantum, two of every three follow-ups prioritize untried children of
the baseline while any remain. The third can descend. Consequently this
experiment compares complete search strategies. It cannot isolate the
effect of changing just the initial order.

The short rotation solved 15, 14 and 28 unhinted cases, compared with
15, 14 and 30 for full auto. At 32 trials it improved the misleading-hint
result from 21 to 28 but lost seven informative cases. The differences
are small and depend on the workload. Keep full auto as the default.
The short variant requires `-policy auto` and multiple quanta. Fixed
quantum searches retain their original selection rules.

### Restartable batches

Every campaign uses [a journal](misc/dst/batch.go) in `./og-journal` by
default. `-resume DIR` selects another directory. The runner locks the
journal and checks executable
digests, database path, test discovery, runtime settings and campaign
inputs. Use `-resume-key` to bind application-specific inputs. After
syncing findings the coordinator writes a checksummed pending result,
applies any training update and renames the result to its completed
name. File and directory syncs establish the publication order. Recovery
verifies finding IDs and finishes a pending update only if the old or
new history matches. It refuses a conflicting replacement. Interrupted
tests without a published record restart at their baseline.

A continuous journal pins the initially resolved worker width and stores
a checksummed pass counter. Completed records include the pass number.
Recovery checks pending updates before older completed records and skips
only tests already committed for the current pass. A partial stop still
saves findings, while its uncommitted learning is discarded so restarting
the test cannot credit the same observations twice. Journal storage stays
proportional to the number of tests. [CLI tests](misc/dst/continuous_test.go)
exercise both signals, changing job counts, training transfer and replay.

[Runner tests](misc/dst/batch_test.go) cover publication, a workload
exiting after writing findings, changed inputs, truncated records,
exclusive ownership and history reuse. In five additional process
tests the coordinator was killed after the first of two tests committed.
Resuming with two jobs preserved that first record byte for byte, returned
the same eight IDs as the serial control and replayed all eight each time.

The [Python journal](misc/dst/experiments.py) stores a manifest and a
checksummed record per completed experiment. Both comparison scripts
accept `--resume`, use the saved binaries and regenerate their JSONL and
summary files from the records. The [journal tests](misc/dst/test_experiments.py)
exercise interruption, failed publication, corruption and mismatched
settings. There is no live checkpoint or random stream to restore after
a process exits.

### Parallel test campaigns

[`-jobs N`](misc/dst/runner.go) starts up to N independent top-level
tests. Each process has its own working directory and one OS thread.
The coordinator alone owns YogaDB. It allows each discovered test name
once, so simultaneous jobs have distinct training scopes. Reports and
IDs follow discovery order even when processes finish out of order.

A Linux/amd64 run of the `rpc_hybrid/tube` binary at `6ce748c4` used
`-tags=synctest -covermode=atomic -coverpkg=.` and
`-fresh -trials 4 -timeout 3m -max-squeeze 4` with separate journals.
These are single measurements on a shared host. RSS was sampled every
50 ms by summing resident pages across the runner and descendants.
Shared memory can count more than once.

| Jobs | Elapsed seconds | Trials/hour at that rate | Peak sampled RSS, KiB |
|---:|---:|---:|---:|
| 1 | 202.03 | 10,478 | 687,828 |
| 4 | 53.21 | 39,779 | 1,690,124 |

Both completed 379 tests, including 25 skips, and ran 588 trials.
There were 77 swaps in 75 trials, no findings and no unreachable
overrides. Trial counts, swaps and IDs matched per test. Seven tests
differed in coverage counts and one in compute yields. Treat the
throughput results as a resource tradeoff. Repeating each command
against its journal reproduced its own entire report. The two-test
fixture separately checks serial and parallel finding IDs on a failing
workload.

With the revised GC and interface cache isolation, the same serial and
four-job comparison took 281.41 and 74.89 seconds and peaked at 623,224
and 1,588,240 KiB.
The two runs agreed on trial counts, swaps and IDs for every test.
Each journal rebuilt its report exactly. Across jobs, six tests had
different coverage counts and one had a different compute yield count.
Matching IDs alone says little about replay on a suite with no findings.

Two kinds of real time also affected these tests. We mapped the differing
coverage counters in two tests to comparisons with the host clock in
Tube's `HLC.CreateAndNow` and `HLC.ReceiveMessageWithHLC`. A
`synctest.Test` bubble stabilized both tests. YogaDB v0.27.2 also uses
`runtime.nanotime` directly in `physNow`, bypassing the bubble clock.
With the updated runtime and a bubble alone, 19 of 30 replays of the
three key-value tests diverged, 14 on scheduling and five on yield counts.
In a private copy we used `time.Now().UnixNano()` there and kept the
tests in bubbles. Across the two clock tests and three key-value
tests, 86 fresh recordings produced one byte-identical archive per
test. All 86 replays passed with different temporary paths and up to
16 KiB of environment padding. We repeated the 86 recordings and
86 replays with the published YogaDB v0.27.5 linked into both Tube
and the runner. Each test again produced one unique archive and all
replays passed. These are controlled experiments.
The 379-test runs used Tube `6ce748c4` and its original YogaDB v0.27.2
dependency. Upgrading a checkout alone will not change a test executable
that still links the old module.

### Cooperative exploration of one test

The runner shares a campaign across cores automatically. Use
[`-workers N`](DST_USER_GUIDE.md#use-several-cores-for-one-test)
to fix the width. The [runner](misc/dst/runner.go)
checks the workload protocol before starting. The
[allocator](src/testing/explore/controller_linux.go) owns all decisions.
Only [frozen supervisors](src/testing/explore/pool_linux.go) fork trials.

The coordinator never supplies a trial heap after it starts learning.
Only process supervision runs in the parked root.

```text
dst                             owns YogaDB and the batch journal
  └─ test process               setup, then campaign coordinator
       └─ initial checkpoint    raw Linux supervision
            ├─ trial            private copy, one writable report slot
            ├─ promoted prefix  automatic site or explicit boundary
            │    └─ trial       resumes this prefix
            └─ promoted prefix  another branch, up to eight per test
                 ├─ trial
                 └─ trial
```

Freeze prepares transport, collects garbage and forks the root **once**.
The automatic harness resolves whether the test supplies its own
checkpoint before loading training or allocating a policy. An explicit
test discards the probe and freezes after its own setup. All cores
share that setup. For ordinary tests the initial snapshot precedes the
test body. The coordinator is the grandparent of direct trials and has
one more generation between it and resumed trials. The root never runs a
trial callback, enters the scheduler, scores a plan, reads
training, decodes reports or opens the database. A pool of independently
initialized test executables would repeat setup and could freeze different
heaps. Forking again from a busy coordinator would also copy the history
of earlier trials into later ones.

One socket transfers ownership of a demand-paged array of page-aligned
pointer-free mailboxes. The coordinator sends the number of plans and
waits for one acknowledgment. The root uses Linux `MADV_DONTFORK`
to exclude the array from inheritance,
temporarily enabling only the assigned slot for each fork. A child closes
supervision descriptors before entering the simulation. The root uses
pidfds and `wait4`, refilling each vacancy from the common
batch. There are no private backlogs to steal from. Failure of supervision
invalidates the batch. A worker crash or deadline is a trial result.
The controller waits for a reply or socket closure. Estimating a batch
deadline from the worker count and per-trial limit used to misclassify
slow cleanup as a lost checkpoint. Supervisors now exit on socket closure
and wait for active children. A surviving root adopts and reaps workers
of a lost promotion before retrying the batch. Parent exit sends no
automatic kill signal. A user can stop an entire visit by signaling
its process group.

A single seeded allocator uses the existing canonical expansion per
quantum. It reserves each branch by removing it from the queue exactly
once. Outside live exploration, baselines precede descendants. A round can reserve up to
twice the worker count so fast cores can take more work. Pending
selections count as visits and earn no speculative rewards.
The controller commits in reservation order, including unreachable
alternatives. It updates coverage, guidance, the selecting strategy,
parent credit and the shared model before selecting the next round.
In these fixed rounds, completion order cannot choose a plan or assign
novelty. Width can
change the search and belongs in the resume identity. Each finding still
contains a complete root-relative plan and replays with a single worker.

Wall time is checked between rounds. The optional outer deadline and trial budget
cover all workers in one test visit.

#### Parallel checkpoint promotion

Use [the staged search example](DST_USER_GUIDE.md#keep-progress-across-rare-events)
with any worker count and the default checkpoint budget. The
[controller](src/testing/explore/stages_linux.go) separates the decision
to explore a promising path from the decision to keep a process alive.

* [Automatic checkpoint placement](#automatic-checkpoint-placement)
  works without explicit markers. When markers are present, a previously
  unseen `Sometimes` goal or a new `Maximize` high earns priority for
  continuations after the next usable `Boundary`. If one
  trial crosses several new milestones, prefer the latest one with
  alternatives. Explicit promotion considers the first 256 markers of
  successful trials. The discovering plan must have finished all interventions by
  the marker. A squeeze cannot straddle it.
* The guided search tries those continuations first, after mandatory
  quantum baselines, keeping earlier alternatives behind them within the
  queue and fanout limits. It builds plans in execution order so a choice
  can expose a new squeeze and that squeeze can expose a further choice.
  Each choice reports how many scheduling decisions preceded it, giving
  mixed plans a unique extension order. A new milestone can redirect the
  next round. Measured costs never decide the order.
* Unhinted candidates compete on prefix time multiplied by projected
  reuses less one admission run and measured fork/report overhead. The
  estimate looks at up to 32 new children. A guided checkpoint takes
  priority over these candidates. Forced FIFO and uniform use only
  cost-based promotion at explicit markers. The coverage policy uses
  automatic discovery from coverage and decision depth, independent of
  the goals and high-water marks used by the hints policy.
* The [retention controller](src/testing/explore/retained_linux.go)
  keeps up to 16 proposed prefixes until compatible plans are reserved.
  It prefers guided proposals and ranks cost-based proposals by expected
  savings. For live checkpoints it favors demand in the current round,
  then guidance and the learning arm's mean reward. Recency breaks ties.
  Each plan uses its deepest compatible prefix within the same quantum.
* An admission runs the discovered path once in a clean child of the
  initial supervisor. For a compatible later milestone the parked process
  normally advances in place after the previous children exit. If at least
  two sibling plans still need the parent and resources permit, the root
  builds the deeper checkpoint separately. `ParentsPreserved` counts
  these advances. The controller compares the entire
  scheduler trace, choice records, applied overrides, observations,
  boundary offsets and compute yield counts. A mismatch stops the campaign.
  It checks private dirty KiB at each admission, including an advance.
  A rejected process leaves the same scheduled plans available.
* Each parked process has a private socket. The initial supervisor
  assigns contiguous ranges of slots to the selected prefixes.
  The [promotion supervisor](src/testing/explore/promote_pool_linux.go)
  maps each assigned memfd slot at its single inherited transport address
  before forking. Disposable trials close the backing descriptor. Each
  sees one slot with its own complete prefix and remaining interventions.
  Mixed rounds run in up to two waves. The root and several parked
  supervisors may run their assigned plans concurrently within the
  shared worker limit. A single-source round refills each worker slot
  as it becomes free. The learner consumes results in reservation order.
* Normal eviction reaps just the selected PID. If a supervisor dies
  while serving a batch, the root retires the whole set and waits for
  all adopted children before reusing slots. The controller retries the same
  reservations from the initial checkpoint and credits each result once.
  Learning history and complete findings persist in YogaDB. Live processes
  last only for the current campaign.

[Stage tests](src/testing/explore/stages_linux_test.go) cover mixed
squeezes and faults, a partially consumed quantum, explicit GC, multiple
quanta, lost checkpoints and divergent observations. The
[runner test](misc/dst/runner_test.go) compares admission and eviction,
loads the full saved plan, replays it and invokes reduction.

##### Three successive one-in-a-thousand choices

In [the ordinary test](misc/dst/demo/rare_test.go), a single ready case
out of 1,000 opens each gate. All 1,000 are eligible. With seed 42,
`-fresh -trials 3001` and no fanout cap, the queue exhausted after
one baseline and three sets of 999 alternatives. These Linux/amd64
campaigns found the same three-override counterexample.

| Workers | Budget KiB | First failure trial | Guided promotions | Advances | Resumed trials | Budget evictions |
|---:|---:|---:|---:|---:|---:|---:|
| 24 | 0 | 1,406 | 0 | 0 | 0 | 0 |
| 24 | 1 | 1,142 | 0 | 0 | 0 | 2 |
| 24 | 65,536 | 1,142 | 2 | 1 | 1,095 | 0 |
| 4 | 65,536 | 1,669 | 2 | 1 | 1,775 | 0 |

The two 24-worker runs at 65,536 KiB reproduced the same counts. Serial
replay and reduction preserved all three overrides and both boundaries.
The four-worker run under full-system Linux/arm64 emulation also resumed
1,775 trials and replayed successfully.

Blind independent sampling would average one billion complete runs.
Saving each success would average 3,000 individual stage attempts with
replacement. Ogilvie can already repeat a known plan and enumerate siblings.
The change in first failure trial here came from prioritizing continuations.
The live snapshot saves repeated execution. With cheap gates, the 24-worker
search took about 0.74 s with retention and 0.72 s with immediate eviction.

To measure repeated work, a local variant allocated and kept a fresh
4 MiB slice on each of the first two successes, writing one byte every
4,096 bytes before the marker. At four workers, three paired runs with
1 KiB and 65,536 KiB budgets reached the same finding on trial 1,669.
Median campaign time fell from 3.19 s to 1.97 s and median worker minor
faults fell from 4,219,301 to 1,205,094. These measurements describe this
fixture and host. Check a workload's own costs before choosing a budget.

##### Reusing a Tube failover

The [Tube probe](misc/dsim/tubeprobe/cluster_test.go) marks a boundary
after a successful election, restart, write and readback. Reusing that
state lets workers vary the second failover. On Linux/amd64 with
`rpc25519` at `934beefd`, the first checkpoint needed 462,552 KiB of
private dirty memory. A 64 MiB budget evicted it. A 512 MiB budget kept
it for all 23 continuations. The commands below use the probe executable
from the release script.

```sh
for kib in 65536 524288; do
  ./runner -bin ./tube -db probes -run '^TestFailovers$' -seed 1009 -fresh \
    -workers 4 -trials 24 -fanout 16 -max-squeeze 4 -timeout 210s \
    -checkpoint-kib "$kib" -report "failovers-$kib.json" campaign
done
```

Both runs recorded 13 scheduler swaps, 6,912 compute yields, three
acknowledged writes and zero failures. Policy rewards matched. Search
time fell from 32.69 s to 20.39 s and worker minor faults fell from
5,142,999 to 2,945,991. These are single measurements on a shared host.
The probe linked YogaDB v0.21.1. The runner used v0.27.5 for the corpus.

For `rpc_hybrid` at `f338d717`, a temporary copy of the same probe
imported `github.com/glycerine/rpc_hybrid/tube` and linked YogaDB
v0.27.5. The settings above produced the following results.

| Budget | Private dirty KiB at admission | Trials resumed | Worker minor faults | Search seconds |
|---:|---:|---:|---:|---:|
| 64 MiB | 125,392 | 0 | 1,662,849 | 13.79 |
| 128 MiB | 125,008 | 23 | 1,224,785 | 8.25 |
| 512 MiB | 125,392 | 23 | 1,224,850 | 8.32 |

All three reached four workers in flight, 13 swaps, 2,520 compute
yields, three acknowledged writes and zero failures. The 128 MiB
budget already held the whole prefix. Increasing it further left the
same amount of work for the workers.

The 60-second release smoke test on this change completed 4,814
cooperative campaigns on one initial checkpoint, with 4,814 advances
and 77,024 resumptions. Both controller and supervisor descriptor counts
stayed stable at the sampling points. The concurrent serial soak made
23,599 promotions and injected 1,816 checkpoint losses. The integration
loop completed three iterations in 75 seconds.

#### What the worker limit changes

The [isolation tests](src/testing/explore/pool_linux_test.go) change the
controller heap between rounds, verify the parent PID and the one
inherited slot in `/proc/self/maps`, and block the first of two workers
until the third plan runs. They also check timeout, crash, reuse,
duplicate plans, process caps, loss of the supervisor and reversed
completion order. The [death test](src/testing/explore/orphan_linux_test.go)
kills a controller, checks that its workers survive and explicitly stops
the remaining process group. The [runner
test](misc/dst/learning_test.go) combines ordinary and explicit tests,
warm learning, `-jobs`, `-workers`, YogaDB and serial replay. The
cooperative tests, a two-job, two-worker batch, resume and serial
replay also passed in a full-system Linux/arm64 guest with 4 KiB pages.

On Linux/amd64, Tube at `f338d717` with YogaDB v0.27.5 ran
`TestPar_live_recovering_leader_crosses_partition_and_reconfiguration`
with `-tags=synctest -covermode=atomic -coverpkg=.`, seed 42,
`-policy fifo -fresh -trials 48 -max-squeeze 4 -timeout 6m`.
These single measurements on a shared host use the controller's
`WallNS`. All three runs had 23 swaps, 38,950 compute yields, 5,656
coverage points, zero unreachable alternatives and zero findings.

| Worker limit | Peak in flight | Rounds | Search seconds | Speedup |
|---:|---:|---:|---:|---:|
| 1 | 1 | 48 | 126.55 | 1.00× |
| 4 | 4 | 7 | 34.72 | 3.64× |
| 24 | 24 | 2 | 8.85 | 14.31× |

The same recovery test with [adaptive scheduling](DST_USER_GUIDE.md#use-several-cores-for-one-test)
and `-fresh` ran twice in 20.57 and 20.75 seconds. Both reached 24 in
flight and matched on every non-cost field, including 100 trials, seven
rounds, 84 swaps, 70 combined trials, 205,050 compute yields and zero
findings. One worker alone peaked near 572 MiB. These measurements
establish throughput and repeatability on this fixture.

This PAR fixture explicitly sets `cfg.NoDisk = false` to exercise WAL
damage and recovery. With automatic promotion enabled, reusing its
temporary directory across children produced failures that did not
replay. A four-worker check at seed 42 with 32 trials and a 300 MiB
checkpoint budget skipped both proposed snapshots after detecting
host I/O. The memory-only Tube tests `TestCASKeyMustNotExistCreatesOnlyIfAbsent`
and `TestElectionAfterHigherTermPreVoteDenial` retained three and one
snapshots respectively and resumed 17 and 10 trials. All three campaigns
completed without findings.

After adding the checkpoint set, a paired run on Tube `6b26c81a`
used an atomic coverage build, `-fresh -seed 42 -jobs 2 -workers 4
-trials 64` and the two memory-only tests above. Automatic sizing gave
each test a 2 GiB ceiling. With `-checkpoint-kib 1`, all seven admission
attempts were evicted. The two runs matched on policy allocations and
rewards, coverage counts, scheduler swaps, compute yields, decision
depth, combined trials and findings. No failures were reported.

| Test | Peak retained | Rounds using several checkpoints | Resumed trials | Automatic seconds | 1 KiB seconds |
|---|---:|---:|---:|---:|---:|
| CAS | 4 | 6 | 55 of 64 | 4.91 | 8.21 |
| Election | 1 | 0 | 47 of 64 | 12.90 | 22.91 |

These are single `WallNS` samples on a shared host. The CAS campaign
preserved the parent on all three advances. The election campaign
advanced twice in place. The [isolation tests](src/testing/explore/retained_linux_test.go)
also cover concurrent suffixes, aggregate memory pressure, explicit
process caps, lost supervisors, backlog overflow and replay.

#### Why feedback rounds are bounded

The first implementation could spend all remaining trials on siblings.
With a 24-trial budget and a 24-worker limit it missed every planted
three-stage failure in the [policy experiment](src/testing/explore/heldout_linux_test.go).
All the plans had been selected before a two-stage plan could produce
a three-stage child. Now, after the baselines, policies other than FIFO
limit a round to a quarter of the original non-baseline budget, rounded
down with a minimum of two slots. The remaining trial budget, available
plans and twice the worker count still bound every round. This leaves
room for several updates even on a wide machine. FIFO keeps its full
width because reward does not affect its order.

To check this change on different inputs, we used seeds 5201–5216,
three hint conditions and eight policies. Each cell below counts solved
campaigns out of 384. The original round sizing was measured separately.
The [release experiment](src/testing/explore/heldout_linux_test.go)
repeats the other three configurations and replays a finding for every
successful campaign.

| Worker limit | Trial budget | Round sizing | Two stages | Three stages |
|---:|---:|---|---:|---:|
| 1 | 24 | Serial | 272 | 153 |
| 24 | 24 | Original | 312 | 0 |
| 24 | 24 | Bounded | 295 | 85 |
| 24 | 48 | Bounded | 377 | 250 |

At the same 24-trial budget the bounded search still missed deeper
bugs that serial execution found. Across all 768 campaigns, the serial
run took 24.61 seconds and the bounded run took 12.17 seconds. Doubling
the budget to 48 trials took 22.25 seconds and found more bugs of both
depths than the serial run. These are single timings for the synthetic
fixture. To reproduce the current comparison, run from the Ogilvie checkout
with the built toolchain.

```bash
PONT_HELD_OUT=1 CGO_ENABLED=0 ./bin/go test -count=1 -v \
  -run '^TestHeldOutCooperative$' -timeout 10m testing/explore
```

<details>
<summary>Original acceptance criteria for the six milestones</summary>

1. **Make a replay failure actionable.** Define a versioned decision
   stream shared by schedule, select and timer hooks. Add executable
   build identity, setup digest, seed and runtime settings to the archive.
   Check alternatives as execution proceeds and stop at the first
   divergence with expected and actual records. Use stable call-site and
   actor identities. Gate on independent-process replay of the RPC and
   Tube workloads across host noise, deliberate per-field corruption and
   fail-fast rejection of incompatible builds.
2. **Harden fork and cleanup.** Audit the full runtime state inherited
   by workers, including signals, poller registrations, entropy, profiling,
   GC and descriptors. Reject unsupported configurations before the first
   fork. Add controller-owned deadlines and child supervision, process and
   memory caps, structured reporting of hangs and worker crashes, and
   recovery when a promoted process dies. Exercise interrupted forks,
   controller death, exhausted buffers and repeated promotion under load.
   Gate on bounded teardown, no zombies or leaked descriptors, and no
   changes to the parent simulation. Keep this work separate from policy.
3. **Unify interventions and reduction.** Turn a trace into a queue of
   candidate mutations across all three kinds, with bounded combinations
   and prefix reuse. Keep the controller's randomness independent of the
   simulation. Add compact append-only trace chunks shared by prefix,
   sparse coverage deltas and streaming failure capture. Reduce both
   overrides and squeezes while preserving an assertion ID or crash
   signature. Gate on a planted bug requiring all three kinds, successful
   reduction and replay from disk with the original controller gone.
4. **Budget the corpus.** Measure fork cost, prefix time, suffix reuse,
   peak concurrent RSS and private dirty pages on representative heaps.
   Promote when expected saved work exceeds setup and retention cost.
   Evict by measured reuse under a byte and process budget. Keep a
   zero-budget mode. Compare identical plan sequences in both modes and
   require equal decisions and outcomes. Measure whole campaigns including
   cold setup, failed promotions, GC-heavy workers and controller memory.
5. **Evaluate policies independently.** Keep a seeded uniform allocation
   in every evaluation. Compare coverage-only, hints, UCB and a mixed
   strategy under equal branch and wall-time budgets. Hold out workloads
   and seeds before tuning. Report unique reproducible failures, trials
   and time to first failure, replay divergence and cost per new state.
   Include absent and misleading hints. Enable adaptive selection by
   default only if it improves held-out discovery without sacrificing
   baseline coverage on unhinted workloads.
6. **Ship a bounded runner.** Add a command for campaign, replay,
   reduction and corpus inspection, with machine-readable reports and
   reproducible CI presets. Extend the three-node probe with client writes,
   per-commit checks, repeated leader changes, simulated crashes and
   recovery. Include the RPC and Tube probes as integration gates, with
   Tube supplied as an optional local dependency. Run a long soak and
   the supported toolchain test matrix before removing the experimental
   label. Consider parallel Linux controllers afterwards.

</details>

## Solver-guided exploration

**Research plan, 2026-12-31.** The G3 and Lean examples below run
offline. The bridge to `dst` is proposed. Campaigns still have no solver
dependency.

Ask **what small difference in history could change a result that must
agree?** A useful test has three parts. Reach a real prefix, introduce
the difference, then give both histories the same follow-up operation
that makes the difference observable. Coverage may be identical on both
sides. A good solver result tells us where to fork, what to vary and
what to check afterwards.

### A worked example from Tube

Consider the fixed session renewal bug in `rpc_hybrid/tube`. The relevant
references at revision `4e49c322` are `TestLocalReadRetryRenewsSessionOnEveryReplica`
in `client_test.go`, `appliedSessionDuplicate` in `tube.go` and the legacy
control in `modelcheck/tube/checks/SessionProjection.tla`.

1. A leader serves a read under its lease. Only that leader caches the
   reply. Isolate it long enough to elect a successor, keeping it alive.
2. Retry the **same session and serial** through the new leader in the
   second half of the session. The read goes through the log. Compare
   replicas after connectivity returns and they apply the same entry.
3. The old rule could mistake the local reply for an applied duplicate
   and skip renewal on one replica. The read can still return the right
   value. An unrelated write advances the replicated expiry clock and
   can make the session disappear on just that replica.

The interesting composition is **local cache × replicated apply ×
expiry**. The cache may differ. The replicated deadline must agree at
the same applied prefix. In this example the two replicas supply the
pair inside one execution. We can also fork the simulation before the
unrelated write and try different times for that write.

Run these from the Ogilvie tree with G3 and Lean 4.36.0 installed.

```sh
g3 -smt2 misc/dsim/SessionRenewal.smt2
lean +leanprover/lean4:v4.36.0 misc/dsim/SessionRenewal.lean
```

The [G3 query](misc/dsim/SessionRenewal.smt2) starts the session at
tick 0 with duration 8. Both replicas apply the first logged read with
log timestamp `r` between 4 and 7 inclusive. A later entry advances both replicated
clocks to `p`. We assume no intervening renewal or expiry.

| Question | Result from G3 |
|---|---|
| When can two adjacent choices of `p` first change agreement to disagreement under the old rule? | The local reply survived, the serial matched and `p = 8`. |
| Can the corrected rule separate these replicas? | Unsatisfiable in this model. |
| Can one planned write work for **every** allowed retry time, even if it lands one tick early or late? | Yes. G3 chose tick 10. Tick 9 also works. |
| Can it tolerate two ticks in either direction? | No. The common interval is only four ticks wide. |

The [Lean proof](misc/dsim/SessionRenewal.lean) characterizes the whole
interval. With duration `d`, a retained matching local reply and the old
rule, disagreement occurs exactly when `d ≤ p < r + d`. With the retry
time unknown, the earliest possible retry gives the tightest upper
bound. Here the common interval is `[8, 12)`. Aim inside it first,
then fork around the endpoints to test equality. **A range
that survives many schedules can be more useful than a shortest trace.**
The proof covers the arithmetic. It assumes a successful handoff, a
logged retry and aligned clocks. It establishes neither reachability
in Tube nor a new defect.

Generalize this to other components by separating **what the test can
choose** from **what the scheduler might do**. Have G3 propose a stimulus.
Then ask G3 to find a legal delay or reordering that defeats it. Include
each such counterexample in the next query until a stimulus works across
the modeled range or we run out of budget. Require a feasible execution
and count a blocked attempt as a miss. When no single stimulus works,
look for an observation that lets the next decision depend on the prefix.

### Learn where to branch from a failed plan

The final G3 query tries a history in which the first read cannot start
until tick 4. We split the constraints at the handoff from the client to
the read path and again at the cache. G3's Craig interpolants give two
facts using just the variables shared at those boundaries.

* `now >= 4` means the client has already missed the local-read window.
* `!retained` means there is no local reply for this retry to encounter.

Each fact follows from the preceding constraints and rules out the
desired suffix. Changing the final write time cannot rescue this attempt.
Try a sibling **before the client waited**, then reward observing the
local reply survive handoff. Record which constraint came from which
observed event so the planner can find that earlier checkpoint. An
interpolant may have several explanations. Test changing one premise
at a time and check whether it actually helps.

### Derive targets from existing specifications

* **Test the premises of a proof.** In GoIvy, choose an action and a
  guard supporting an invariant. Compare the specified update with a
  hypothetical update that drops one guard. Ask for a legal history
  where their observable effects differ. Keep the real implementation
  unchanged. Use GoIvy's bounded checker (`BMCCheckIsolate`) on a small
  isolate to seek a trace from initialization. A failing induction step
  alone may start in an unreachable state.
* **Test the composition.** Summarize a producer by the histories it
  can emit and a consumer by the histories it assumes. Ask whether the
  producer can violate an assumption. For an allowed but unusual history,
  run the consumer cheaply against a scripted peer, then ask the full
  cluster to reproduce it. Preserve message identity, term, incarnation,
  serial, causal order and clock bounds as relevant. Combining individually
  plausible events can produce an impossible conversation.
* **Find missing observations.** Ask G3 for two legal histories with
  equal recorded state and a common continuation that requires different
  behavior. For instance, a cached reply marked committed can still be a
  lease read. Its origin matters at apply. Try adding that one observation
  and rerun the query. This helps choose what to expose to the learner.
  Keep the concrete checkpoints distinct even when observations match.
* **Prove reusable rules.** Use Lean and Veil for transition invariants,
  trace examples and explicit assumptions about progress. Prove when a
  compact target or a pair of endpoint checks suffices, as above. For
  liveness, search for a repeated state with outstanding work and check
  the model's fairness assumptions. A slow trial alone says nothing
  about liveness.

Start with one small interface per experiment. Reuse existing Ivy actions,
Veil traces or Specular scenarios as sources of predicates. No general
translation between formalisms is required.

For **ordinary tests without a model**, try extracting a single pure
branch condition from Go SSA. Record which comparisons were evaluated
and the operands at a near miss. Ask G3 for the smallest change to an
exposed test input that flips the guard while preserving the preceding
conditions. Respect Go integer widths, overflow and short-circuiting.
Skip unknown effects. If only scheduling is controllable, use the missing
comparison as a goal for siblings and measure which schedules change it.
Current block coverage alone cannot recover these values.

### A second target from recorded executions

Across the twelve Tube trace fixtures in
`modelcheck/tube/trace/fixtures/44d0b71d`, only **one of 1,592**
`HandleAppendEntriesAck` events had `msg.rejected` set. In
`compaction_snapshot.ndjson.gz` line 197 the common index was 1, the
leader's compacted index was 8 and it sent a snapshot. This count
describes a hand-selected suite. Production frequency is unknown.

Tube's `modelcheck/tube.ivy` models the verified common prefix in
`receive_append_entries` and `receive_ack`. The Go handler also checks
`NeedSnapshotGap` and `SuppliedLeaderLastTerm`. Neither field appears in
that archived ACK. Add them to a fresh observation and look for a
rejection where the follower can catch up by appending, then vary the
ordering of compaction, disconnection and reconnection to cross the
snapshot boundary. Check the evidence used to advance `MatchIndex`
and the resulting committed prefix. Never infer those missing fields
from a rejection bit. Recreate the scenario in a fresh in-memory
simulation. The fixture contains observations only.

### Connect formal targets to Ogilvie

1. **Generate a small set of goals offline first.** Work backwards
   from an observable difference to intermediate predicates. For the
   session example, track the local reply, its survival across the
   election, the matching logged retry and the clock interval. Compile
   these into `State` for reply origin, `Sometimes` for the matching
   retry and `Maximize` for the number of consecutive stages achieved
   for one session and serial. Reserve `Always` for actual obligations at a
   consistent applied prefix. Existing [automatic promotion](#automatic-checkpoint-placement)
   can act on milestones without hand-placed `Boundary` calls.
2. **Plan short continuations only where needed.** An optional G3 process
   outside the fork tree gets immutable observations and available
   choices. Solve from a concrete prefix with incremental constraints,
   preferring few interventions and wide timing margins. Cache suggestions
   by model version, observed state and available controls. Keep workers
   exploring while a query runs. The [live prefix](src/testing/explore/live_linux.go)
   currently publishes a bounded early window. Acting on later semantic
   milestones during a long trial would need additional publication points.
3. **Try the next action and observe it.** Squeeze a runnable goroutine,
   change a ready select or tied timer, or use an existing
   [fault choice](src/testing/explore/choices_linux.go). Scheduling cannot
   invent a retry, partition or arbitrary clock advance. Expose those
   operations in the workload when needed. Fork only from a real,
   replay-checked ancestor. If the requested event fails to occur, try
   another implementation of the action or revise the model.
4. **Learn from executions.** Rank checkpoint and action pairs by
   observed progress per CPU-second including solver and replay costs.
   Preserve capacity for unguided exploration. A satisfiable formula is
   a proposal. An unsatisfiable bounded query rules out only that model
   and bound. Unknown results or missing controls fall back to ordinary
   search. Confirm failures by concrete replay without needing the solver.

### Decide whether this pays for itself

Start with Tube's old and fixed session rules as positive and negative
controls. Use the existing regression to check the oracle, then vary
handoff, retry and write timing in a workload that does not prescribe
the solution. Compare ordinary `auto`, generated predicates alone,
predicates plus solver plans, and plans with interpolation on failed
attempts. Give each the same controls, held-out seeds, cores and total
CPU budget. Count solver work, including offline generation, separately
so its amortization is visible.

Measure how often a proposed next event actually occurs, time to each
milestone, unique replayable failures, time to first failure including
runs that exhaust the budget, and replay divergence. Hold the ACK case
out of tuning. If predicates alone do as well, ship those first. If the
main loss is unrealizable actions, improve the adapter before expanding
the model. Keep ordinary tests usable with no model, flags or solver.

---

# Original design discussion

The proposals below record the initial design and subsequent experiments.
Use the [implementation plan](#implementation-plan) for current status.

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

For example, a Tube simulation can use the [guidance API](DST_USER_GUIDE.md#guide-the-search-through-protocol-states).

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

**Implementation update.** The [automatic policy](#automatic-policy-selection)
now includes a contextual bandit for choosing interventions. Logical
parents compete for trials. Physical checkpoint retention uses measured
cost. Each test has its own [saved learning history](#learning-across-campaigns).
Checkpoints remain local to one campaign.

The [controller](src/testing/explore/policy_linux.go) gives a failure,
new coverage, interesting state transition or reached goal discounted
credit along its own path, up to eight earlier interventions. Each
earlier action keeps the best of its own result and the discounted
outcomes below it, with a factor of 0.8 per step. A corrected LinUCB
target changes the weights by the current inverse covariance times
the original feature vector times the change in reward. The observation
count and covariance stay fixed. Repeated discoveries cannot create
additional visits. Policy and quantum totals include direct rewards only.

[Guidance](src/testing/explore/guidance_linux.go) tracks distinct named
states and per-name transitions within each trace. For transition and
competing goal rewards on trial t, a signal hit in h previous trials
earns `0.5 × (t − h) / t`. Each trial counts at most once per signal.
The [comparison](#developer-guidance-experiments) explains the exceptions
for numerical progress and lone goals.

The [Buggify example](DST_USER_GUIDE.md#inject-a-simulated-fault-with-buggify)
adds a developer-specified action to the search. FoundationDB's
[BUGGIFY](https://github.com/apple/foundationdb/blob/main/flow/include/flow/Buggify.h)
uses probabilities for site activation and firing. Pont records each
`explore.Buggify(name)` invocation as a binary choice. The default is
false and consumes no simulation random draws. Campaigns reserve the
first available choice slot for the first eligible fault, so a long
prefix of unrelated selects cannot crowd it out. Faults compete for the
same trial budget as other interventions.

The runtime records a stable name hash, actor, schedule position and
pick in the existing replay stream under tag 4. A worker that completes
normally reports the names of injected faults as `buggify` events.
LinUCB learns which faults lead to new coverage, reached goals or
failures. Firing the gate itself earns no credit.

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
