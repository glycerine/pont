# Finding concurrency bugs with Ogilvie and `dst`

Ogilvie’s `dst` command uses an Antithesis-style testing loop with schedule exploration,
property checks and reinforcement learning. It can run the same
simulation thousands of times from a live checkpoint.
It changes the order of runnable goroutines, ready select cases and tied
virtual timers. It can also inject simulated faults at `Buggify` calls.
You tell it which states are interesting and which outcomes
are wrong. It saves failing executions so you can reproduce them in a new
process.

This guide starts with a cache bug. You will find a stale value, replay the
failure, remove unnecessary scheduling changes, and then put the same
instrumentation in your own test. The final sections cover automatic policy selection,
resource limits and CI.

**Supported environment.** Use a built checkout of the `pont_only1thread`
branch on Linux/amd64 or Linux/arm64, with pure Go code, Linux pidfds
and readable procfs. Build the runner and workload for the target machine.
Keep the original workload binary for replay. An amd64 recording cannot be
replayed against a fresh arm64 build of the same source.
The runtime uses one OS thread automatically. A campaign uses several
processes. The explorer is experimental and intended for trusted simulations.
For a fresh checkout, set `GOROOT_BOOTSTRAP` to a Go 1.26 or newer
installation and run `(cd src && ./make.bash)` from the repository root.

[Quick start](#1-find-your-first-bug) · [Multiple cores](#use-several-cores-for-one-test) · [Rare events](#keep-progress-across-rare-events) · [Replay](#2-replay-reduce-and-retrieve-the-evidence) · [Add a workload](#3-add-a-workload) · [Assertions](#4-place-assertions-that-guide-learning) · [Scheduling](#5-control-scheduling-compression) · [Policies](#6-choose-and-evaluate-a-learning-policy) · [Budgets](#7-set-the-time-memory-and-process-budgets) · [CI](#8-put-the-search-in-ci)

## Explore an existing test suite

If you already have a current Ogilvie test executable, start with

```bash
dst -bin tube.test campaign
```

This searches all tests until you press **Ctrl-C**. The runner uses
available CPUs, tries alternative schedules, learns from completed
searches and saves failures in `og-bugs`. It records progress in
`og-journal` in the current directory. Repeat the same command there after
Ctrl-C to resume. For a different campaign in the same directory, pass
`-resume DIR` with a new journal path. Use `dst list` in another terminal to
[see the most frequent failures first](#2-replay-reduce-and-retrieve-the-evidence).
To open an existing corpus, pass its path, for example `dst -db pont-bugs list`.
Run `dst -h` for the short version or `dst help` for every option.

**You can start with an ordinary Go test.** Ogilvie's `go test -c` adds
block coverage to the application package by default. This lets
`dst` checkpoint a rare branch even when it makes exactly the same
number of scheduling decisions as the common path. You don't need
coverage flags, an SDK import or calls to `explore.Boundary()`.

Build the runner and the test executable with the same current Ogilvie
checkout. Rebuild both when upgrading. The test executable contains the
learning and checkpoint code. Rebuild an older test executable to
enable automatic parallelism and promotion. Keep the old executable if
you still need it for replay.
For example, from the Ogilvie repository root, using the Tube package's
`synctest` build tag for its simulated environment, run

```bash
export GOROOT="$(pwd -P)" CGO_ENABLED=0 GO111MODULE=on
export PATH="$GOROOT/bin:$PATH"
(cd "$GOROOT/misc/dst" && go install .)
cd ~/rpc_hybrid/tube
go test -c -tags=synctest -o tube.test .
dst -bin tube.test -db bugs campaign
```

### Run continuously or set a stopping point

A **trial** is one attempt to run one test with a particular schedule
and choices. A **pass** visits every selected test with the same seed.
By default the first pass uses seed 42, the next uses 43, and so on.
A test with no more branches gives way to the next test. After the last
test, the runner starts a new pass. The default policy carries learning
between passes through YogaDB. Finding a failure does not end the search.

Each visit gets up to 4,096 trials. After 30 seconds the controller
stops assigning new work and waits for active trials. It checks this
soft limit before refilling a live worker slot, before starting a round
and before checkpoint probes. A slow trial can keep the visit running
for longer. **There is no automatic kill timer.**

If you set a positive `-timeout`, the runner stops the test process
group when that deadline expires, including time spent in setup and
cleanup. Continuous search then uses half that duration as the soft
limit and can revisit the timed-out test on the next pass. A harness
error such as divergent checkpoint replay still fails the run.

For a finite run, give the command a trial count or a time budget.

```bash
dst -bin tube.test -db bugs -trials 10 campaign
dst -bin tube.test -db bugs -run '^TestElection$' -wall 20s campaign
```

The first command tries up to ten schedules **per test** in one pass.
The second does one search with a soft 20-second limit and the maximum
100,000 trials. Either can finish sooner when the queue empties.
An explicit `-trials` replaces the automatic limits. Use both flags to
bound the same pass by trials and time. Scripts and CI jobs should give
a stopping point.

The default search processes one test at a time using the logical CPUs
Linux makes available to `dst`, up to 64. Each worker is a separate
single-threaded process. The runner automatically sizes a memory budget
for up to eight reusable checkpoints per test. Active workers also need
memory. No tuning is required to [reuse rare events](#keep-progress-across-rare-events).

**Ctrl-C stops active work immediately.** Sending `SIGTERM` to `dst`
has the same effect during continuous search. The runner signals every
active test process group, imports findings already published by the
controllers and closes YogaDB. It does not wait for trials to finish.
An interrupted visit loses unfinished work and uncommitted training.
Final collection and cleanup can take a little time.

Killing `dst` itself with `SIGKILL` skips final collection and can leave
children running. Use `ps -eo pid,ppid,pgid,stat,etime,args` to identify
the test group before signaling it. A forced stop can lose unfinished
work. For multi-day runs, allow disk space for findings from different
seeds. The [campaign journal](#run-a-large-suite-and-resume-it) tracks the
current pass.

Omit `-policy` to let `dst` try several search strategies. Use [the policy guide](#6-choose-and-evaluate-a-learning-policy)
to see which ones ran or force one. For CPU-bound code, add
`-quanta auto` and allow enough trials to explore the six baselines.

Omit `-run` to explore every top-level test compiled into the binary.
Each test gets its own process, checkpoint, learning history
and trial budget. The unmodified run counts as a trial. A test with no
alternative decisions can finish in one trial. Benchmarks, examples and fuzz targets are excluded.

Use the same regular expressions as `go test -run`. Matching is unanchored
unless you add anchors. Quote the expression to protect it from the shell.

```bash
dst -bin tube.test -db bugs -run '^TestExpBackoff$' campaign
dst -bin tube.test -db bugs -run 'Election|[Pp]artition' campaign
```

For subtests, `-run '^TestParent$/^case_A$'` runs the parent to discover
the selected case. All selected cases of that parent share its checkpoint.
The old `-test` flag has been removed.

Ordinary tests need no explorer imports. The harness takes a snapshot
before the test body and runs the normal Go test lifecycle in each
worker, including parallel barriers and cleanup. Failures reported with
`t.Error` or `t.Fatal` and panics can generate findings.
Top-level skips count in `Skipped`. You can add `Sometimes`, `Cover` or
`Always` to guide the search. The [explicit checkpoint API](#3-add-a-workload)
lets you move the snapshot past expensive setup.

**Use trusted simulations.** Tests run in temporary directories. Forking
isolates memory, but file writes, network traffic and other external
effects can persist and repeat. Keep setup repeatable, including package
initialization and `TestMain`, which also run during discovery. Use
simulated services and storage. Check tests that expect relative fixtures
or state left by a previous test before exploring the entire suite.

**Check which clock the test reads.** The `synctest` build tag selects
source files. A call to `synctest.Test` creates the bubble that gives
`time.Now` and timers a virtual clock. Outside a bubble, two calls can
straddle a real clock tick in just one of the runs. That can change a
branch and cause a coverage mismatch on replay, even for a test with
no scheduling choices. For a time-sensitive test, put its setup and
operations in the same bubble as in the [workload example](#3-add-a-workload).
Check the clocks used by dependencies too. A library that reads
`runtime.nanotime` directly still sees host time. Use a simulated clock
for that library during a test. See the
[Tube results](DST.md#parallel-test-campaigns) for an example.

A finite campaign prints a [summary table](#9-read-a-campaign-report) and lists each incomplete test with
its error. Completed tests include skips. Trial, yield and distinct failure
totals come from completed tests. Findings saved also include any records
recovered before a timeout. A runner timeout leaves a test incomplete
and does not establish that the workload has a bug. The runner continues
with the remaining tests and exits nonzero if any were incomplete.

A continuous campaign prints periodic counts and the first saved ID for
each test. `dst.out.json` in the current directory holds the latest pass.
A graceful stop can leave a partial pass with `Stopped` entries. Each
new report replaces the preceding one. Earlier findings remain in YogaDB. Use `-report FILE` to keep separate reports. For multiple
tests the report is an array of entries with `Test`, `IDs`, `Stats` and any
runner `Error`. A single test has `Test`, `IDs` and statistics at the top
level. An incomplete test has an `Error` and may lack statistics.

Keep the exact binary. New archives remember the test and subtest filter.

```bash
dst -bin tube.test -db bugs replay "$id"
dst -bin tube.test -db bugs -trials 20 reduce "$id"
```

For one selected test, `record FILE` writes one baseline. For multiple
tests, `record DIRECTORY` creates a new directory with a `TestName.pont`
file for each successful recording.

### Use several cores for one test

This happens automatically. Use `-workers` only to pin the width for
a comparison or limit memory and CPU use. With `-jobs`, the runner
divides available CPUs across simultaneous tests, giving each at least
one worker. Supplying both flags fixes each limit explicitly. The
following example pins a repeatable experiment.

```bash
dst -bin tube.test -db bugs \
  -run '^TestElectionAfterHigherTermPreVoteDenial$' \
  -workers 24 -trials 100 -max-squeeze 4 -fanout 12 \
  -quanta 65536,16384 -rotation short -timeout 6m \
  -report election.json campaign
```

Here the entire test gets **100 trials total**. The coordinator reserves
different plans from one queue per quantum. A frozen child launches up to
24 single-threaded trial processes at a time. When a process finishes,
the next waiting plan can run immediately. Every trial descends from
the same initial snapshot. Learning happens in a separate process whose
heap never becomes the starting state of a trial.
Only the outer `dst` process writes findings and training to YogaDB.

For a long ordinary test with one scheduling quantum, the baseline
can share its first scheduling decisions while it is still running.
The other workers try alternatives from that prefix. In a continuous
campaign the controller uses completed branches to choose replacements
as slots open. A slow baseline can therefore run alongside many
generations of siblings. The order in which workers finish can affect
the next plan selected. A saved finding still replays independently.

Finite runs use a fixed first set of branches and commit results in plan
order. Later rounds hold up to twice the worker count. After the
baselines, all policies except FIFO also cap a round at one quarter of
the non-baseline trial budget, rounded down with a minimum of two slots.
Increase `-trials` or reduce `-workers` for more feedback rounds. A low
`-fanout` or a test with few eligible choices can leave cores idle.

`Workers` is the configured limit. `PeakInFlight` is the widest dispatch
during the visit. Neither measures CPU utilization. Use `top` or `htop`
to check the individual test processes. `EarlyBranches` counts branches
assigned from a live baseline and its descendants. `Rounds` is the number
of feedback rounds, including baselines. A test with no alternatives
can stop after a single baseline. Check `SchedulerSwaps` to see how much
squeezing actually happened. For performance comparisons use `-fresh`
and the same seed, binary and trial budget. Changing width can change
the adaptive search. In a [controlled experiment](DST.md#why-feedback-rounds-are-bounded),
increasing the budget from 24 to 48 at a 24-worker limit raised the
number of campaigns that found the three-stage bug from 85 to 250
out of 384.
Keep the width and budget fixed with `-resume`. Replay and reduction
use one worker and the saved plan, independently of the original width.

Each simultaneous trial can dirty its own copy of the fixture. Trials
share a working directory and inherited file descriptions. Use simulated
I/O and enough memory for all active workers. The product of `-jobs`
and `-workers` must be at most 256.

For Tube, choose tests that use `cfg.NoDisk = true`, as the election
test above does. This keeps the Raft log and each node's YogaDB store
in memory. The `synctest` build tag alone does not ensure this. Some
recovery tests deliberately turn off `NoDisk` to damage and reopen
real files. Use `-run` to select the memory-only tests. The runner's
`-db` directory is separate and persists findings across runs.

### Keep progress across rare events

Suppose a bug needs three independent events in order, each with a
one-in-a-thousand chance. A blind run has a one-in-a-billion chance of
reaching the bug. If each success can be saved, independent retries
average 1,000 attempts per stage, or 3,000 **stage attempts** in total.
This is an expectation. Ogilvie can also enumerate alternatives without
replacement, so the exact counts depend on the search.

Start with the [ordinary three-gate test](misc/dst/test_vectors/unmarked/gates_test.go).
Each stage uses a select with 1,000 ready cases. Only one case opens
the next gate. The test has no SDK calls. It fails with `t.Error` after
all three gates open. From the Ogilvie checkout, run

```bash
export GOROOT="$(pwd -P)" CGO_ENABLED=0 GO111MODULE=on
export PATH="$GOROOT/bin:$PATH"
cd "$GOROOT/misc/dst"
work=$(mktemp -d)
go build -o "$work/dst" .
go test -c -tags=pontfixture -o "$work/gates.test" ./test_vectors/unmarked
"$work/dst" -bin "$work/gates.test" -db "$work/bugs" \
  -run '^TestRareChoices$' -trials 3001 -resume "$work/journals/stages" -report "$work/stages.json" campaign
id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))["IDs"][0])' "$work/stages.json")
"$work/dst" -bin "$work/gates.test" -db "$work/bugs" replay "$id"
```

Keep `-fanout` at zero here so the queue can hold all 999 alternatives
per gate. With seed 42 the baseline and three groups of alternatives
take 2,998 trials. Opening a gate exposes one more choice than any
previous trial of the same quantum. The explorer replays that path,
saves a checkpoint before the next select, and tries its alternatives
first. A single worker can do this too. This example puts the gates
entirely in a `_test.go` file, so it relies on decision depth. In the
same binary, `TestGates` calls application code that always makes three
choices. There, compiler coverage reveals the first two successes.

### How automatic checkpoints work

With several workers and the default single quantum, a long baseline
marks a safe point, then publishes a snapshot of the decisions seen
through a later safe point. Computation can trigger publication even
when few new scheduling decisions occur. The controller can replay just
the prefix to the first point, verify it and keep that process as a
checkpoint. It can then explore different suffixes before the original
trial ends. If the checkpoint cannot be retained, the initial snapshot
can still run the alternative plans. Short tests can finish before this
mechanism is needed.

Compiler coverage and assertion guidance use complete trial reports.
The default policy looks for newly executed compiler blocks, new named
coverage and paths that expose more decisions. It can also use a newly
reached `Sometimes` goal or a new high from `Maximize`. It compares
observations within this test visit. Learning can persist across visits.

For a discovery in a completed report, the controller
replays a promising path from the frozen test and checks the decision
stream and result. For compiler coverage, it watches the counters for
the newly reached blocks during that replay. It looks for the first
safe operation after a hit and after all planned schedule changes.
Examples include entering a select, sending on a channel and yielding
at a compiler poll. This preserves the work that led to the discovery.

Several workers can discover useful branches in the same round. The
controller queues those discoveries and normally checks one to four
per round. Goals come first, followed by coverage and deeper schedules.
Older discoveries move up in priority. If the queue fills, the explorer
can still try the ordinary follow-up plans without a locating replay.
It saves a failure directly. A block reached after the last choice has
no alternatives left to explore.

A fork preserves process memory. Children would share any files the
test created before the fork. If the replay detects operations such as
creating a directory or opening a file for writing before an automatic
checkpoint, it keeps the new plans at the front of the queue and skips
that snapshot. This check covers common Linux file operations. It cannot
isolate other external effects or protect an explicit `Boundary()`.

| Report field | What it tells you |
|---|---|
| `CheckpointProbes` | Checked replays to locate an automatic checkpoint |
| `DiscoveriesQueued`, `PeakBacklog` | Discoveries queued for replay and the largest number waiting at once |
| `EarlyBranches` | Branches assigned during live baseline exploration |
| `DiscoveriesDeferred`, `DiscoveryFallbacks` | Discoveries checked in a later round and those expanded normally because the queue was full |
| `AutomaticPromotions` | Snapshots retained at automatically selected locations |
| `CoveragePromotions` | Automatic promotions triggered by compiler blocks |
| `ExternalSkips` | Automatic snapshots skipped after detecting host I/O |
| `CheckpointAdvances`, `ParentsPreserved` | Deeper checkpoints reached and how often the earlier one stayed available |
| `PeakRetained`, `MultiCheckpointRounds` | Most snapshots retained together and rounds that resumed from more than one |
| `CheckpointBudgetKiB`, `PeakRetainedKiB` | Resolved budget and largest total admitted private dirty memory |
| `Resumes` | Trials that actually skipped a saved prefix |
| `BudgetEvictions` | Snapshots dropped because of their memory cost |
| `ProcessEvictions` | Snapshots replaced or declined because all checkpoint slots were occupied |

In the three-gate example, look for two automatic promotions and one
advance. For comparison, the [annotated version](misc/dst/demo/rare_test.go)
uses explicit markers. `MaxPromotedBoundary` numbers those markers from one.

### When hints help

If an important change in state follows the same code and the same
choices, tell the explorer about that state. For example, in a
simulation that can delay a write acknowledgment and elect a new leader,
use a pattern like this.

```go
if !ackDelayed {
    return
}
explore.Sometimes("write acknowledgment delayed", true)

runElection()
if !newLeader {
    return
}
explore.Sometimes("new leader while write pending", true)

retryWrite()
explore.Always("write applied at most once", applied <= 1)
```

Use distinct, stable names or call `explore.Maximize("stage", n)` with
increasing values at each stage. Keep the real invariant in
`Always`. A new goal or high-water mark gives the next choices priority
under `auto`, `hints`, `mixed`, `ucb` and `linucb`. Forced `coverage`
uses coverage and decision depth. Forced `hints` uses goals and maxima.
Forced `fifo` and `uniform` retain only profitable explicit markers.

Each test can keep up to eight checkpoints alongside its initial
checkpoint. For example, after an election the explorer can keep both
the state just after the vote and a later state where replication stalled.
Workers can explore both in the same round. The policy selects plans
across branches. Each plan resumes from its deepest compatible checkpoint
or runs from the initial one. The coordinator never forks its learned
state into a worker. No Linux administrator privileges are needed.

At each test launch, the runner takes one eighth of available memory,
accounting for Linux cgroup limits, divides it among simultaneous test
jobs and caps each test's share at 2 GiB. If it cannot read memory
availability, it divides 128 MiB among the jobs. Set `-checkpoint-kib N`
only if you want a fixed total per test. This allowance covers the
retained processes' private dirty pages measured at admission. The
initial checkpoint, controller, trial workers and database use additional
memory.

A zero budget disables promotion and automatic checkpoint guidance.
Use `-checkpoint-kib 1` to keep guidance while forcing ordinary
snapshots over budget. This lets you compare the same guided plans
with and without reuse. Check `PeakPrivateDirtyKiB` in
the JSON report before raising the budget. For example, the
[Tube failover probe](DST.md#reusing-a-tube-failover) needed about
122 MiB with `rpc_hybrid` and about 452 MiB with `rpc25519`. On the
`rpc_hybrid` build, `-checkpoint-kib 131072` let all 23 remaining
trials reuse the first failover. Allow extra memory for each active worker.

The saved finding includes the whole decision sequence and replays after
the live processes are gone.
Use only simulated state and [safe boundaries](#when-to-mark-a-boundary).
A process snapshot cannot undo a write to a real file or network peer.

### Run a large suite and resume it

From the directory containing `tube.test`, try

```bash
dst -bin tube.test -db bugs -trials 10 -jobs 4 -timeout 3m \
  -resume tube-run-42 -resume-key fixture-v1 -report tube-42.json campaign
```

This finite batch uses a custom journal directory. A continuous search
with the default `og-journal` directory needs only

```bash
dst -bin tube.test -db bugs campaign
```

If interrupted, repeat the same command. A continuous journal records
the pass number and reuses one result file per test. It restarts any
unfinished test at the same seed without applying partial learning
twice. After that pass, the next seed runs automatically. A journal
also pins the original worker count when it was chosen automatically.

You can change `-jobs`, `-report` and `-ids`. Discovery runs again. Completed tests, including skips and
tests with findings, come from the journal. Unfinished tests start at
their baseline. Repeating a completed finite batch rebuilds the report. Use a
new journal directory for a new search, even if you want to reuse the
same database and training history.

Keep the journal, database and both executables together. The journal
checks the executable hashes, database path, discovered tests, filter,
search settings and Go runtime settings. Use `-resume-key` to identify
other inputs such as fixture contents and application environment
variables. Pick a new key and directory when those change. The key
doesn't partition learning history. Use `-fresh` or a separate database
if changing the fixture invalidates what the policy learned. Keep the
database dedicated to the batch until it finishes.

`-jobs 4` allows four independent test processes to run at once. Each
still has one OS thread and its own working directory, checkpoint and
per-test limits. The coordinator writes the database. Terminal messages
can interleave. The report and ID list follow test discovery order.
Start small and watch memory. Running more jobs can also change how many
trials fit within a wall-clock budget. Leave `-jobs` at one for tests
that share external resources or for timing comparisons.

Allow time for the slowest test to run its entire trial budget. For
example, at 24 trials the Tube partition and rejoin test exceeded three
minutes on a shared machine. Both [suite comparisons](DST.md#measuring-squeezes)
completed with `-timeout 6m`. A different timeout changes the batch
settings, so use a new journal when increasing it.

## 1. Find your first bug

Start in the Ogilvie repository root. Use Bash and Python 3. The runner is a
separate module with vendored Greenpack and YogaDB dependencies, so this
example builds offline. Keep the working directory and executable until
you have finished replaying your findings.

```bash
export GOROOT="$(pwd -P)"
export PATH="$GOROOT/bin:$PATH" CGO_ENABLED=0
go version
work=$(mktemp -d)
echo "Run directory $work"
cd "$GOROOT/misc/dst"
go build -o "$work/dst" .
go test -c -o "$work/cache.test" ./demo

p="$work/dst"
db="$work/bugs"
cache=(-db "$db" -bin "$work/cache.test" -run TestCacheRefresh)

"$p" "${cache[@]}" -seed 42 -trials 64 \
  -resume "$work/journals/stats" -report "$work/stats.json" -ids campaign > "$work/ids.json"
cat "$work/ids.json"
python3 -m json.tool "$work/stats.json"
```

Put flags **before** the command name. With `-ids`, standard output contains
only a JSON array of finding IDs. The summary goes to standard error with
the workload logs. A successful campaign can find bugs and exit with
status zero. Check the array in CI.

On the tested Linux/amd64 build the seed-42 search exhausted the queue
after 16 trials. Four executions failed the same invariant. Look for `DistinctFailures: 1`
and `MaxDepth` of at least two. The test binary may print 0% coverage
because only its forked workers ran the cache code. Their coverage feeds
`CoverPoints` in the campaign report.

### What failed?

A refresh reads a version while a writer advances the backing store.
Then two operations compete to publish the refresh or invalidate the
cache. Each operation runs on a single consumer, avoiding data races.
The defect is a missing version check before publishing.

| Step | Ordinary run | Failing run |
|---|---|---|
| Start | Store has version 1 | Store has version 1 |
| First pair | Store advances to 2, refresh reads 2 | Refresh reads 1, store advances to 2 |
| Second pair | Publish 2, invalidate | Invalidate, publish 1 |
| Final state | Empty cache, allowed | Cache exposes 1 while store holds 2 |

Reversing either pair in isolation leaves the cache empty or up to date.
The search must combine both reversals. The first reversal is a useful
hint because it creates a stale refresh that could still be discarded.
[Read the cache implementation](misc/dst/demo/cache.go) and
[its test harness](misc/dst/demo/workload_test.go).

## 2. Replay, reduce and retrieve the evidence

Run `dst list` in the campaign directory, or pass the same `-db` path in
another terminal. While the campaign owns the YogaDB lock, `list`,
`list ID`, `-ids list` and `inspect ID` query the outer `dst` process
over local rpc_hybrid RPC. You can see findings as soon as the runner
imports them at the end of a test visit. The search continues.

The listener prefers `127.0.0.1:5252`. If that port is in use, Linux
chooses a free loopback port. The runner publishes the address and a
per-campaign credential in the private `.dst-query.json` file inside
the database directory. Each command discovers the endpoint automatically.
An older running campaign needs to be restarted with the new runner
to serve live queries.

The listing groups
saved findings by failure signature, test or explicit setup identifier,
and exact executable. The largest group comes first. Each group shows
its count and one example ID from the lowest seed in the group.
You can inspect the example without the test executable.

**A group is a starting point for diagnosis.** For an assertion failure,
the signature lists the failed names in order, including repetitions.
For a crash such as `exit:512@50b97`, `512` is the raw Linux wait status
(exit code 2) and `50b97` is the hexadecimal panic site offset in that
build. A shared panic helper can hide several causes under one signature.
One bug can also fail at several sites. Replay an example to see the
failure and stack trace.

Use the same shell as above. This example picks an ID from the campaign,
lists all IDs in its group, then inspects and replays that finding.

```bash
"$p" -db "$db" list
id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[-1])' "$work/ids.json")
"$p" -db "$db" list "$id" > "$work/group.json"
"$p" -db "$db" inspect "$id"
"$p" "${cache[@]}" replay "$id"
"$p" "${cache[@]}" -trials 64 reduce "$id" > "$work/reduced.json"
small=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[0])' "$work/reduced.json")
"$p" -db "$db" inspect "$small"
"$p" "${cache[@]}" replay "$small"
```

`dst list ID` accepts any member of a group and returns a JSON array
including that ID. For scripts that need every ID in the database,
use `dst -ids list` to get the original flat JSON array. Grouping only
changes the display. Each stored record remains available for export.

A successful replay of a bug means the failure **recurred as recorded**.
The runner can print `PASS` and `[]` because replay verified the finding
and added no new records. Reduction checks the input, tries removing
overrides and squeezes and shortening durations, and checks the result.
It preserves the failure signature. This is a greedy search within the
trial budget. The reduced record's `Parent` points to the original.

### Export the exact Greenpack record or extract the replay archive

```bash
"$p" -db "$db" export "$small" "$work/bug.greenpack"
echo "$small  $work/bug.greenpack" | sha256sum --check
"$p" -db "$db" archive "$small" "$work/bug.pont"
"$p" "${cache[@]}" replay "$work/bug.pont"
```

The ID is the SHA-256 of the complete Greenpack value in YogaDB.
`export` copies those bytes directly. The record includes the original
compressed archive. The `archive` command extracts those embedded bytes for
file-based replay. `inspect` omits that large payload. To index a failing
archive in a separate corpus, run `"$p" -db "$work/second-db" save "$work/bug.pont"`.
Use the original Greenpack file to retain all metadata including parentage.
[Greenpack schema](misc/dst/bugs/record.go)

Long recordings use PONT3. Use the current `dst` for both formats and rebuild
your test executable with Ogilvie to capture longer traces. Each worker can
record 512 MiB of scheduler decisions and 64 MiB of choices. Linux backs
these reservations as pages are touched. The campaign JSON reports the
largest completed trace and choice buffers in `PeakTraceWords` and
`PeakChoiceWords`. Multiply by eight for bytes. Long recordings are saved
as standalone compressed archives. Keep the matching executable for replay.

For a quick look inside a trusted PONT2 archive, print just the scheduling
changes, choice overrides and events.

```bash
python3 - "$work/bug.pont" <<'PY'
import gzip, json, sys
with open(sys.argv[1], "rb") as stream:
    assert stream.readline() == b"PONT2\n"
    result = json.loads(gzip.decompress(stream.read()))["Result"]
for field in ("Action", "Then", "Overrides", "Events"):
    print(field, result[field])
PY
```

On this build the reduced cache example used one-decision squeezes at
starts 0 and 2. A contest with the awakened consumer falls between the
two producer pairs. Check your own archive for the exact indices.
The event sequence includes the older-version hint, invalidation,
publication, visibility and the failed invariant.

For a regression test after fixing the bug, run the reduced interventions
on a fresh snapshot of the fixed program, check the actual state and
rerun the campaign. Exact replay intentionally binds to the old executable
and its observations. Keep that binary for diagnosis. [Section 8](#8-put-the-search-in-ci)
builds a corrected copy and checks it with the same search.

## 3. Add a workload

For ordinary tests the harness calls the explorer automatically.
For a custom snapshot, `c.Control(seed, setup)` connects your checkpoint
to the runner. It reads the requested operation, executes it, and writes
reports and archives. When it returns `handled=true`, finish parent
cleanup and return. In a normal `go test` run it returns `false, nil`,
leaving you free to run your ordinary checks.

Put the test in a package you can build with Ogilvie. The runner starts the
compiled test in a new temporary directory with `GO_DSIM_SEED` set.
Read that seed and initialize the simulation before constructing state.
Use one `synctest` bubble and a stable setup identifier. The following
test fits beside `CacheRefresh` in the demo package.

```go
package demo

import (
    "os"
    "runtime"
    "strconv"
    "testing"
    "testing/explore"
    "testing/synctest"
)

func TestMyCache(t *testing.T) {
    seed := uint64(42)
    if value := os.Getenv("GO_DSIM_SEED"); value != "" {
        n, err := strconv.ParseUint(value, 10, 64)
        if err != nil { t.Fatal(err) }
        seed = n
    }
    runtime.ResetDsimSeed(seed)
    synctest.Test(t, func(t *testing.T) {
        // Initialize the simulated store and clients here.
        c, err := explore.Freeze(CacheRefresh)
        if err != nil { t.Fatal(err) }
        defer func() {
            if err := c.Close(); err != nil { t.Error(err) }
        }()

        handled, err := c.Control(seed, "cache-refresh-v1")
        if err != nil { t.Fatal(err) }
        if handled { return }

        // Ordinary go test exercises the unmodified schedule.
        r, err := c.RunPlan(nil)
        if err != nil { t.Fatal(err) }
        if r.Failed() { t.Fatal(r.Signature()) }
    })
}
```

Replace `CacheRefresh` with a closure over your initialized model. Freeze
after the expensive deterministic setup and before the first decision
you want the search to change. A decision taken before the snapshot is
fixed for every branch in that campaign.

- Include configuration, fixture version, fault schedule and model inputs
  in the setup identifier, or use a canonical digest. Pass the same actual
  inputs on replay. The runner stores the identifier and seed.
- Keep I/O simulated. Use channels, virtual timers, in-memory transports
  and a deterministic model of storage and faults. Fork copies memory.
  File offsets, pipes, sockets and external services can still share state.
- Finish the work you want to check before the callback returns. Drain
  outstanding operations and close resources in the parent independently.
  A worker's channel receives and cleanup occur in its private copy.
- Use `explore.Always` inside an explicit `Freeze` callback. Keep
  `t.Fatal`, `t.Error` and controller operations in its parent. Use the
  checkpoint serially and always close it.
- Bound each scenario. Model timeouts using the bubble clock. Reserve host
  timeouts for hung workers and campaign teardown.
- Use channels and timers for synchronization. CPU loops can now share
  the thread with other runnable goroutines. A spinning goroutine still
  keeps virtual time from advancing. A blocking syscall can stall the
  entire worker. Avoid thread-local state and code that relies on
  `LockOSThread` isolating an OS thread.

The [RPC example](misc/dsim/explore_test.go) freezes live connections and
drains replies in the parent. The [Tube examples](misc/dsim/tubeprobe/cluster_test.go)
show leader isolation and recovery with a simulated network and storage.

## 4. Place assertions that guide learning

The SDK records events only inside a branch. Every argument is
evaluated normally, so keep predicates free of side effects. Use stable
names that identify the property or state across seeds.

| Call | What the worker records | Good placement |
|---|---|---|
| `Always(name, ok)` | A failure each time `ok` is false | After the operation that establishes the property, or at a defined observation point |
| `Sometimes(name, ok)` | A goal each time `ok` is true | Immediately after a rare precursor becomes observable |
| `Cover(name)` | A named observation every time | At transitions whose first occurrence deserves exploration |
| `State(name, value)` | A named state and changes in its value | When a replica changes role or enters another recovery phase |
| `Maximize(name, value)` | An integer measurement to push higher | When replication lag or the number of pending requests changes |
| `Buggify(name)` | A choice to return true and inject a fault | Where a realistic failure can occur, such as after commit and before sending a reply |
| `Boundary()` | A possible reusable snapshot | After a costly common prefix and before several alternative continuations |

### Start with the property

Write down what would justify filing a bug. For the cache, an empty
cache is legal. A visible entry must agree with the current version.

```go
explore.Always("visible version is current", cached == 0 || cached == version)
```

Check invariants at every point where the system promises them. For a log
that promises monotonic commits, compare adjacent observations and update
the remembered value in worker-local state. For eventual convergence,
first model a recovery period, then make the check at the agreed deadline.
A check after healing only covers that observation. Add checks at each
commit if your claim covers intermediate states.

An `Always` call that never executes records nothing. If a branch must
reach a step, assert a completion flag at the end too. A false assertion
records an event and execution continues. Guard unsafe follow-up accesses
so a secondary panic cannot obscure the first failure. The signature of a
normal exit uses the ordered list of failed names, including repetitions.

### Reward the condition that makes a bug possible

```go
explore.Sometimes("refresh read an older version", snapshot < version)
```

Place this after the read and version advance, while publication and
invalidation can still go either way. A branch with the stale snapshot can
earn credit even when invalidation saves it. The controller can then try
more interventions descended from that branch.

Pick a condition that varies across runs. A goal that is always true gives
every branch the same bonus. One that requires the bug itself offers no
early signal. If hints pull the search toward harmless branches, compare
with `uniform` and `coverage` using the same seeds and limits.

The command scores a whole completed trial. One true goal and ten true
goals earn the same hint bonus. Names also help the contextual policy distinguish program states.
To prioritize a deeper milestone, narrow the predicate, for example
`oldSnapshot && invalidationQueued`. For graded progress, use a few
distinct coverage points for the stages and a single goal at the stage
you most want to revisit.

### Make coverage meaningful

```go
if cached != 0 {
    explore.Cover("entry visible")
}
```

Prefer bounded categories such as "retry after leader change" or "queue
full". A unique request ID or timestamp makes nearly every run look new,
consumes the event buffer and weakens the signal. Repeated calls also
occupy trace space. Only the first occurrence of a coverage name or
compiler block in a test visit contributes novelty.

For compiler coverage, build with Ogilvie from the package directory.

```bash
go test -c -o package.test .
dst -bin package.test campaign
```

By default, each test binary uses `-covermode=set` to track blocks in its
own package, excluding `_test.go` files. A block can span several lines.
Each worker runs on one thread with private counters. It only needs to
know whether it reached a block.

If the interesting code lives in a dependency, include it explicitly with
`go test -c -coverpkg=.,example.com/project/store`. Keep the list narrow
to limit the size of worker reports.

Use `go test -c -cover=false` to turn off compiler counters. Named
coverage and decision depth still work. Explicit `-covermode=atomic`
also works. The explorer ignores `-covermode=count` counters. Ordinary
`go test`, `go build`, and builds of Ogilvie's standard library and
tools keep their usual defaults.

The default instrumentation is silent. Check `CoverPoints` and
`CoveragePromotions` in the campaign report. Add `-cover` to `go test -c`
if you also want the Go coverage percentage. During exploration that
percentage measures the controller and can stay near zero while workers
explore new code.

### Guide the search through protocol states

Call `State` at the initial observation and again when the property
changes. For example, a simulated replica can report its role even when
each change executes exactly the same code.

```go
explore.State("replica 2 role", role)
explore.State("partitioned", isolated)
explore.Maximize("pending requests", len(pending))
explore.Sometimes("election during recovery", electing && recovering)
explore.Always("committed entries agree", commitsAgree)
```

The first two calls describe the state. Within a trial, a change from
follower to candidate and a change from candidate to follower are distinct
transitions. The explorer compares consecutive values of the **same name**.
Use separate names for different replicas. A transition never spans two
trials. Matching observations never cause a snapshot to be discarded.

Use strings, booleans or integers for `State`. Choose a small vocabulary.
For example, bucket lag into "caught up", "behind" and "needs snapshot".
Use `Maximize` for the exact lag if a larger gap is more interesting.
It accepts signed and unsigned integers, including named integer types.
The first measurement establishes the record. Only a strictly larger
value earns another progress reward. If a smaller value is interesting,
use a signed quantity such as the negative of the distance to a target.

In the JSON report, `States` counts distinct name and value pairs,
`Transitions` counts directed changes and `Maxima` holds the highest
values as decimal strings so large integers survive JSON processing.
Empty fields are omitted. These counts are separate from `CoverPoints`.
The controller tracks up to 4,096 entries each for states, transitions,
goal names and measurement names per test. If `GuidanceSaturated` appears,
reduce the number of distinct names or values. Each call still occupies
space in the worker report, so avoid recording unchanged values in hot loops.

### Inject a simulated fault with Buggify

Suppose a server increments a counter and the client loses the reply.
The client retries. Can the server apply the same request twice?
The [lost-reply demo](misc/dst/demo/workload_test.go) deliberately omits
deduplication.

```go
count := 0
increment := func() { count++ }
increment()
explore.State("phase", "committed")
if explore.Buggify("drop reply after commit") {
    explore.State("phase", "retry")
    increment() // client retries the same request
}
explore.Maximize("applications", count)
explore.Always("increment applied once", count == 1)
```

`Buggify` returns false in ordinary Go tests, outside workers and on the
baseline. In a campaign, `dst` can make it return true for one particular
call. Your code supplies the fault. Place the call where the simulated
environment can lose a message, delay a response or return a transient
error. Keep the invariant unconditional so it still checks the fault path.
Use simulated I/O throughout.

With the binary built in section 1, run

```bash
"$p" -db "$db" -bin "$work/cache.test" -run '^TestLostReply$' \
  -trials 8 -resume "$work/journals/retry" -report "$work/retry.json" campaign
```

Expect two trials. The baseline passes. The second trial loses the reply
and violates the invariant. The JSON report shows `BuggifyCalls` of 2,
`BuggifyTrials` of 1 and `BuggifyFires` of 1. These count calls reached,
trials with an injection and total injections, respectively. A single
trial can inject several faults. Look for two states, one transition
and `"applications": "2"` in `Maxima`. Replay restores the exact decisions.
Reduction tries removing each injection while preserving the failure.

Use one stable name per fault. Each invocation is a separate decision,
even in a retry loop. Gate the call on meaningful conditions to avoid
filling the choice buffer in a hot loop. Firing alone earns no reward.
Use `Sometimes` to reward a consequence such as a retry overlapping a
leader change. Use `Always` to check the property that must still hold.

## 5. Control scheduling compression

Imagine runnable goroutines A, B and C in that order. At an eligible
dequeue, a **squeeze** delays A by letting B go first. A longer squeeze
can let C pass too, if A is still at the head. This can bring two
operations closer together or expose an intervening operation. The
scheduler keeps goroutines runnable and preserves virtual deadlines.

The search counts eligible scheduling decisions from zero, starting at
the root snapshot. A local queue with two application goroutines at
the front qualifies. A squeeze duration counts contested decisions.
Elapsed time, source lines and goroutine creation counts use different
units. The exact set of later decisions depends on earlier choices.

The engine also explores these choices.

- A **select override** chooses another immediately ready case.
- A **timer override** changes the winner among timers with the same
  virtual deadline.
- A **fault override** makes a particular `Buggify` call return true.

To combine scheduling, select and timer changes, use the ordering example in the same
binary. It needs a particular goroutine order, a select outcome and a
timer outcome.

```bash
"$p" -db "$db" -bin "$work/cache.test" -run TestOrdering \
  -seed 42 -policy fifo -trials 128 -resume "$work/journals/ordering" -report "$work/ordering.json" campaign
cat "$work/ordering.json"
```

Squeezes are enabled by default. The search starts with one contested
decision per squeeze and can combine several squeezes with overrides.
To let the search extend a delay, try

```bash
"$p" -db "$db" -bin "$work/cache.test" -run TestOrdering \
  -seed 42 -fresh -max-squeeze 4 -fanout 6 -trials 128 \
  -resume "$work/journals/longer" -report "$work/longer.json" campaign
```

If the same goroutine still leads the next contest, the search can
extend the last squeeze by one decision, up to the limit. This uses
one of the 32 schedule slots for the whole delay. It replaces an
equivalent pair of adjacent actions. The limit applies to each action,
so a trial can have more than four swaps. Normally the search adds
schedule changes before choice overrides. A guided parallel search with
promotion adds interventions in execution order, so a fault can open a
new scheduling contest for a squeeze. The runtime applies both in the
order the contests occur. Reduction can remove either kind and shorten a delay.

Check `SqueezedTrials` and `SchedulerSwaps` to see how often the runtime
actually selected a different goroutine. They count trials with a swap
and total swaps, including the prefix of each resumed trial. Unreachable
plans are excluded. `MaxSwaps` is the most swaps in one trial.
`MaxSqueeze` is your configured limit and `MaxSqueezeDuration` is the
longest action requested in a completed plan. An early failure can cut a
delay short. A value of one is common when the original goroutine rarely
stays at the front. Compare equal budgets and seeds before raising the
limit routinely.

### Explore a CPU-bound operation

A compiler poll charges one unit when control flows back around a loop,
including loops written with `goto`. Recursive functions and functions
with indirect calls also poll on entry. The compiler can optimize away a
loop, so count polls on the compiled program. The **quantum** is the
budget between scheduler dispatches. When the budget runs out at a safe
point, the running goroutine yields. If two application goroutines can
run, the usual squeeze can change which goes next. Every policy, including
`mixed` and `ucb`, can explore those contests. Use `-quantum` to fix the
budget or [let the policy learn which budgets to revisit](#learn-the-quantum-and-the-schedule).

Try the deliberately faulty `TestBrokenBatch` from the quick-start binary.
A producer spends 1,300 iterations preparing a batch, then publishes
the items one by one. A reader samples the published count. Each access
is atomic, yet a reader can still observe a partial batch. The invariant allows only zero or
1,300. Neither loop calls the scheduler explicitly.

```bash
batch=(-db "$db" -bin "$work/cache.test" -run TestBrokenBatch -seed 42)
for q in 0 1024 512 1; do
  "$p" "${batch[@]}" -fresh -quantum "$q" -trials 12 \
    -resume "$work/journals/batch-$q" -report "$work/batch-$q.json" -ids campaign > "$work/batch-$q.ids"
  cat "$work/batch-$q.json" "$work/batch-$q.ids"
done
batch_id=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[0])' "$work/batch-1024.ids")
"$p" "${batch[@]}" replay "$batch_id"
"$p" "${batch[@]}" -trials 12 reduce "$batch_id"
```

On the tested Linux/amd64 build, the default 65,536 polls let the producer
finish before the reader ran. At 1,024, FIFO let the reader run during
preparation. Delaying it for one contest moved the read into publication
and exposed the bug on trial two. At 512, the search needed two delays
and first found the bug on trial three. At one poll, 12 trials were
insufficient to get past preparation. Try several sizes with the same
seed and compare the reports.

The corrected `TestBatch` builds a private count, then publishes the whole
batch with one atomic store. A second assertion checks that the final
count really reaches 1,300. Run a fresh campaign with the same settings
to check the fix. Replay belongs to the original workload and binary.

```bash
"$p" -db "$db" -bin "$work/cache.test" -run TestBatch -seed 42 \
  -quantum 1024 -trials 12 -resume "$work/journals/fixed" -report "$work/fixed.json" campaign
cat "$work/fixed.json"
```

On the same build both versions ran three trials with six compute yields.
The corrected version returned an empty list of bug IDs and reported
`DistinctFailures` of zero.

For fixed runs, `Quantum` gives the effective budget. `ComputeYields` sums compiler-triggered
yields across successful worker exits, including inherited prefix work.
A yield can immediately resume the same goroutine. Only contested choices
consume squeeze duration. Counts depend on compiler optimizations and
instrumentation. Keep the exact binary. Replay and reduction restore the
archived quantum automatically and reject a nonzero override.

For direct SDK use, set `explore.Limits{Quantum: 1024}` in `FreezeWith`.
To delay the first eligible queue head for one contest, call
`c.Run(explore.Action{Start: 0, Duration: 1})`. Compare with
`c.RunPlan(nil)` before using `SearchTree` or the campaign runner.
Long assembly routines, runtime internals and functions that cannot
safely yield can run past a budget. The quantum controls scheduling
opportunities and imposes no wall-clock limit.

### Learn the quantum and the schedule

Use `-quanta auto` when you do not know how long the interesting computation
takes. Rebuild both the runner and the workload using the quick-start
commands. Try the same partial-publication bug without specifying 1,024.

```bash
"$p" -db "$db" -bin "$work/cache.test" -run TestBrokenBatch -seed 42 \
  -fresh -quanta auto -trials 12 -resume "$work/journals/learn" -report "$work/learn.json" -ids campaign > "$work/learn.ids"
python3 - "$work/learn.json" <<'PY'
import json, sys
for q in json.load(open(sys.argv[1]))["Quanta"]:
    n = q["Trials"]
    mean = q["Reward"] / n if n else None
    print(q["Quantum"], "polls,", n, "trials,", q["Failures"], "failures, mean reward", mean)
PY
```

The first six trials run a baseline at 65,536, 16,384, 4,096, 1,024, 256
and 64 polls, in order. Each baseline has its own queue of possible
squeezes, select choices and timer choices. On the tested build, the
first three queues immediately ran out of work. The search used all
12 trials and found the bug with a squeeze at 1,024 on trial seven.

For a longer search try `-quanta 4096,2048,1024,768,512 -policy ucb -trials 64`.
Specify 2–16 distinct positive 32-bit poll counts and allow at least
one trial per count. Leave room for follow-up trials. A short `-wall`
can stop even the baseline pass. The trial, time and process budgets
cover the whole search. A quantum stays fixed throughout one worker's run.

After the baselines, the policy first picks a quantum with work left,
then picks a candidate from its queue. Both decisions use the
[same reward rules](#6-choose-and-evaluate-a-learning-policy). Coverage
novelty is shared across all quanta. A `Sometimes` goal such as
“reader ran while the update was in progress” can steer trials toward
productive budgets. A high yield count alone earns no credit. Compare
with `-policy uniform` to see whether guidance helps. `fifo` cycles
through active queues. The default policy is `auto` with or without `-quanta`.

In the report, top-level `Quantum` is zero for a search across budgets.
Each entry in `Quanta` gives the poll count, attempts, total reward,
compute yields, swaps, trials with swaps, unreachable attempts and failing trials. Several failures
may share one signature. Check `DistinctFailures` across the campaign.
Replay and reduce the returned IDs as usual, omitting both quantum flags.
Each saved trial contains the exact quantum and plan it used.

### Choose breadth and depth

The unmodified schedule is trial one. Each trial proposes children
that extend its interventions. On long traces the first trial may
generate enough alternatives to fill the entire queue. Check
`CombinedTrials` and `MaxDepth`. If the maximum depth is one and the combined count is zero, try
`-fanout 6` to reserve room for deeper combinations.

A positive fanout caps children per trial. Slots are split between
scheduler and choice alternatives, with unused slots available to the
other group. When a fault is available, the first choice slot goes to
the first eligible `Buggify` call. Remaining slots sample across the range. Low values
can miss a specific site. A fanout of one follows a single path and gives
the policy very little to choose among. Zero uses the full remaining
queue capacity. With either setting, generation alternates one choice
alternative and one squeeze while both are available. In a paired RPC
experiment, six children per trial reached depth 11 but covered fewer
distinct reply observations. Try both settings if you need breadth as
well as depth. The FIFO queue can hold the trial budget. Other policies
can queue up to four times that budget, capped at 100,000 entries.
Multi-quantum campaigns split the available queue slots evenly and
reuse slots as trials run.

### Set a precise schedule from Go

Use the SDK directly when you already know which transition matters.
Inside the parent test, after `Freeze`, the cache example can be reproduced
with two one-decision squeezes.

```go
r, err := c.RunPlan([]explore.Action{
    {Start: 0, Duration: 1},
    {Start: 2, Duration: 1},
})
if err != nil { t.Fatal(err) }
t.Log(r.Signature(), r.Events)
if err := c.Replay(r); err != nil { t.Fatal(err) }
```

| Method | When to use it |
|---|---|
| `c.Run(explore.Action{Start: 2, Duration: 3})` | Delay the head starting at the third eligible decision for three contests |
| `c.RunPlan(plan)` | Combine up to 32 ordered, nonoverlapping squeezes. Use `nil` for the baseline |
| `c.RunChoices(plan, overrides)` | Combine a plan with up to 32 ordered select, timer or fault overrides |
| `c.SearchChoices(plan, budget)` | Observe the plan and try individual select, timer and fault alternatives |
| `c.Search(budget)` | Use UCB to allocate progressively longer single squeezes |
| `c.SearchTree(budget, depth)` | Explore schedule prefixes up to a specified number of squeezes, from 1 to 32 |
| `c.Minimize(r, budget)` | Greedily reduce a failing result and check root replay |
| `c.Control(seed, setup)` | Use the command's combined search, replay and reduction protocol |

For a choice override, first inspect `r.Choices` for the **same plan**.
`Index` counts contested selects, timer ties and `Buggify` calls together,
starting at zero. For `explore.Fault`, pick 0 skips the fault and pick 1 injects it.
`Pick` indexes that contest's ordered `Candidates`. Zero keeps the
seeded winner. For the first alternate at contest `i`, use
`explore.Override{Index: i, Kind: r.Choices[i].Kind, Pick: 1}`.
A candidate index can differ from the case number in the source.
An earlier change can remove a later contest. The SDK returns an error
for an invalid override. Campaigns count those attempts as `Unreachable`.

## 6. Choose and evaluate a learning policy

**Start without a policy flag.** The default `-policy auto` tries different
ways to choose the next schedule. It spends a single trial budget per
top-level test. All strategies draw from the same pending work at each
quantum. Once a trial runs, the other strategies can learn from its result
and cannot select it again.

By default, after one baseline per quantum, the next seven attempts go to FIFO,
LinUCB, uniform, UCB, coverage, hints and mixed, in that order. If there
is less work, the search finishes early. For example, `-trials 10` with
one quantum allows one baseline, seven initial choices and two additional
choices. With `-quanta auto`, six baselines leave only four choices.
Try `-trials 64` for more room to learn.

Once each strategy has had a turn, the controller uses UCB1 to give
productive strategies more trials while continuing to sample less tried
ones. Each strategy receives credit for the trials it selected. The
controller uses a seeded random stream separate from the simulation.

### Compare short searches across quanta

With `-policy auto` and multiple quanta, `-rotation short` limits the
strategies to mixed, uniform and LinUCB. It favors promising quanta
that have had few trials. At each quantum, two of every three follow-up
selections favor untried alternatives from the baseline while those
last. The third can explore deeper combinations. Use the same seed
and a fresh history for each arm.

```bash
for rotation in full short; do
  "$p" -db "$db" -bin "$work/cache.test" -run TestBrokenBatch \
    -quanta auto -rotation "$rotation" -trials 16 -seed 42 -fresh \
    -resume "$work/journals/$rotation" -report "$work/$rotation.json" campaign
done
```

Compare `FirstFailureTrial`, `DistinctFailures`, `Policies` and `Quanta`
over several seeds. Keep the default full rotation unless the shorter
one helps your workload. In the [held-out comparison](DST.md#short-searches-across-quanta)
the full rotation solved more cases at all three budgets. Omit
`-rotation` for a fixed quantum or a forced policy.

### Reuse or bypass learning between runs

Run another campaign with the same `-db` and executable to reuse what
`auto` learned. Try another seed to change the simulation. Each top-level
test still gets a new checkpoint, baseline, queues and trial budget.
The controller can draw on up to 64 previous intervention results to
rank candidates. The initial strategy rotation still runs. Forced
`-policy linucb` keeps its own history. The other forced policies start
cold and leave the saved history alone.

```bash
# Continue the quick start with a different seed.
"$p" "${cache[@]}" -seed 43 -trials 64 -resume "$work/journals/warm" -report "$work/warm.json" campaign
python3 - "$work/warm.json" <<'PYTHON'
import json, sys
with open(sys.argv[1]) as f:
    r = json.load(f)
print("prior rows", r.get("TrainingLoaded", 0), "saved rows", r.get("TrainingSaved", 0))
PYTHON

# Repeat a search from scratch without replacing the learned history.
"$p" "${cache[@]}" -fresh -seed 42 -trials 64 -resume "$work/journals/cold" -report "$work/cold.json" campaign
```

These counts describe observations, including any older rows retained
in the saved window. Zero counts are omitted. A baseline alone teaches
the controller nothing about interventions. History belongs to the test,
binary, subtest filter and policy. A change to the checkpoint setup
identifier or runtime settings starts a new history in that slot.
Use a separate database to keep both histories. If external inputs
change the meaning of a test, update its setup identifier or use
`-fresh`. Old observations can hurt when useful fault sites change.

Use `-fresh` for reproducible comparisons. It bypasses both reading and
writing history while still recording bugs. You can always replay a
finding without the history that led to it. Replay uses the exact
recorded choices, seed and original executable.

### See which strategies ran

The terminal summary lists the strategies that ran and their trial
counts across completed tests, excluding baselines. The JSON report
records `Policy` and `BaselineTrials` for each test. In automatic mode, add
the `Trials` values in `Policies` to `BaselineTrials` to reconcile the
total. Each entry gives the strategy name, attempts, cumulative reward
and failing trials. The counts describe one shared search. For a fair
comparison, force each policy in a separate campaign.

```bash
# Read the single-test report from the quick start.
python3 - "$work/stats.json" <<'PYTHON'
import json, sys
with open(sys.argv[1]) as f:
    stats = json.load(f)
print(stats["Policy"], "baselines", stats["BaselineTrials"])
for p in stats.get("Policies", []):
    n = p["Trials"]
    mean = p["Reward"] / n if n else None
    print(p["Name"], n, "trials,", p["Failures"], "failures, mean reward", mean)
PYTHON
```

For a suite, each completed test has its own `Stats` object. For example,
`jq '.[] | select(.Stats) | {Test, policies: .Stats.Policies}' dst.out.json`
shows the allocation test by test.

### Force a single policy

| `-policy` | How it chooses work |
|---|---|
| `auto` | Default. Try the seven strategies below and allocate further trials from their results |
| `fifo` | Use generation order and rotate among active quantum queues |
| `uniform` | Choose a live queue and a candidate with seeded random sampling |
| `coverage` | Favor new coverage, new states, rare transitions and failures |
| `hints` | Favor reached `Sometimes` goals, `Maximize` records and failures |
| `ucb` | Combine average reward with a bonus for less sampled parents |
| `mixed` | Alternate greedy and UCB choices using both coverage and hints |
| `linucb` | Use UCB to choose a quantum and a contextual model to choose an intervention |

**How a trial earns credit.** Each trial takes the strongest signal in
each of two groups and adds them together.

- Coverage earns up to 0.5 for a new compiler block, `Cover` name,
  `State` value or a rare state transition.
- Hints earn up to 0.5 for reaching a `Sometimes` goal or setting a new
  `Maximize` record.

A failure earns 1 in total. Unreachable attempts earn zero. A lone
`Sometimes` goal retains full weight. Once another goal or measurement
has been observed, frequent goals earn less. State transitions always use
rarity weighting. A signal reached in 6 earlier trials earns
`0.5 × (1 − 6/10) = 0.2` on trial 10. Repeated hits in one trial count once.

**How earlier decisions learn.** If three interventions lead to a failure,
the last earns 1. The second can receive 0.8 and the first 0.64. The
controller looks back up to eight actions and keeps the best discounted
result for each. A new numerical record earns immediate credit only.
The policy and quantum totals in the report count direct rewards once.
FIFO and uniform ignore rewards when choosing work.

**How context helps.** Suppose one test reaches `Sometimes("election", true)`
and later trials observe `Cover("replica catching up")`. If squeezing a
goroutine after an election often earns credit, LinUCB can favor a squeeze
at another parent with that signal. It learns separate predictions for
squeezes, select overrides, timer overrides and the first 16 distinct
fault names. Additional fault names share one model. It uses the parent's
observations and compute yields, the quantum, plan depth, contest position
and number of candidates. The first four distinct reached `Sometimes`
names, first four `Cover` names and first four `State` pairs get individual
features in observation order. Another feature marks a new `Maximize`
record. Additional names still contribute to the ordinary reward rules.
Choose stable names that describe program states. The model learns from
all attempted interventions, including ones chosen by other strategies.

The controller compares at most 32 consecutive candidates starting at a
seeded random position, wrapping around. UCB adds
`sqrt(2 * ln(step + 1) / visits)` to mean reward. When forced, each
adaptive policy samples uniformly every fourth step after the baselines.
Automatic selection has a separate uniform strategy. No assertion forces
a particular next schedule.

### Using the schedule-only SDK searches

`Search` and `SearchTree` have their own scoring rules. Each new pair
of consecutive scheduled actors earns 0.05, each new event earns 0.25,
and each new compiler block earns 0.1. Reaching a goal or improving a
`Maximize` record adds 0.5 once per trial. A
failure earns 1, the cap for each trial.

`Search` allocates work to the starting positions of individual squeezes.
`SearchTree` gives the immediate parent full credit, the grandparent half
and earlier ancestors half again at each step. A goal absent from the
parent gives the new prefix a selection bonus of 1 while it has at most
three visits. This makes a goal at an intermediate stage useful when
several changes are needed to cause a failure.

The tree can reuse a marked boundary after a squeeze if three descendant
processes are allowed. Set `Limits.Processes` to 2 to use only the
initial checkpoint. The command's cost model, policies and fanout apply through
`Control`. Use that method to reproduce command-line comparisons.
[Campaign scoring](src/testing/explore/policy_linux.go),
[contextual model](src/testing/explore/linucb_linux.go) and
[SDK scoring](src/testing/explore/search_linux.go)

### Run a fair comparison

```bash
for policy in auto fifo uniform coverage hints ucb mixed linucb; do
  for seed in 42 43 44; do
    name="$work/$policy-$seed"
    "$p" "${cache[@]}" -fresh -seed "$seed" -policy "$policy" -fanout 6 \
      -trials 64 -wall 10s -timeout 30s -resume "$name.journal" -report "$name.json" \
      -ids campaign > "$name.ids"
  done
done
```

Start with the same binary, seeds, fanout and budgets. Count seeds with
a replayable failure and distinct failure signatures. Compare
`FirstFailureTrial` and `FirstFailureNS` on successful searches, and also
report how many searches missed. A zero first-failure value means no
failure was found. Check coverage on unhinted workloads. Hold back fresh
seeds and a different workload before tuning goals. The cache scenario is
small enough for all policies to exhaust the queue.

If every policy looks identical, first check whether there were enough
distinct parents to choose among. Reduce fanout, increase trials, or move
the snapshot closer to the interesting contest. If hints win only when
the answer is nearly encoded in the goal, try a weaker precursor and
deliberately misleading hints. The [release experiments](DST.md)
include examples where good hints helped and misleading hints hurt.

## 7. Set the time, memory and process budgets

| Control | Default | Effect |
|---|---|---|
| `-seed` | 42 | Simulation seed and input to the controller's separate PRNG. Replay reads the archive seed |
| `-run` | All tests | Go test regular expression. Replay and reduction default to the archived test |
| `-policy` | `auto` | Share the trial budget across strategies or force one [policy](#force-a-single-policy) |
| `-trials` | Continuous | Set 1–100,000 attempts per test including baselines for one pass. Reduction defaults to 64 attempts |
| `-quantum` | 0 | Polls per worker dispatch for record and campaign, 1–4,294,967,295. Zero uses the workload setting, normally 65,536 |
| `-quanta` | Off | Campaign only. Use `auto` or 2–16 comma-separated poll counts. Mutually exclusive with a fixed nonzero `-quantum` |
| `-rotation` | `full` | Choose `full` or `short` with automatic policy selection and multiple quanta |
| `-max-squeeze` | 1 | Maximum contested decisions per squeeze, 1–32 |
| `-fanout` | 0 | Children per parent, 0–100,000. Zero uses remaining queue space |
| `-fresh` | Off | Ignore saved training and leave it unchanged |
| `-jobs` | 1 | Concurrent top-level test campaigns, 1–256 |
| `-workers` | Available CPUs shared across jobs | Concurrent trials per test, 1–64 |
| `-resume` | `og-journal` | Campaign journal directory, relative to the working directory unless absolute |
| `-resume-key` | Empty | External input identity to check with `-resume` |
| `-wall` | 30s in continuous mode, or half a positive `-timeout` | Positive values select one pass with a soft time limit per test. Must be below any positive `-timeout` |
| `-timeout` | Off | Optional hard deadline per test in each pass, including setup and cleanup. Zero disables it |
| `-checkpoint-kib` | automatic | Total private dirty KiB for retained checkpoints per test. Zero disables promotion |
| `-report` | `dst.out.json` | Latest pass report, including its finding IDs |
| `-ids` | Off | With `campaign`, print one JSON array of finding IDs per pass on stdout and status on stderr. With `list`, print all saved IDs as a JSON array. |
| `-db` | `og-bugs` | Local YogaDB corpus directory |

Inside the test, use `FreezeWith` to set worker limits.

```go
c, err := explore.FreezeWith(explore.Limits{
    Timeout: 5 * time.Second,
    Processes: 3,
}, CacheRefresh)
```

Import `time` for this example. By default a worker can run indefinitely.
A positive `Timeout` from 1 ms to 24 hours lets the supervisor kill a
worker and record a timeout finding. This also bounds a run to a new
checkpoint. The controller waits for the supervisor to finish reaping
the workers regardless of how long cleanup takes. The process count covers
checkpoint descendants of the controller. Two allows an initial checkpoint
and one worker. The serial default of three also permits one promotion.
For a cooperative search, leave `Processes` at zero to size it automatically.
For an explicit cap with N workers, N+1 allows the initial checkpoint
and N+2 also allows one promoted checkpoint. N+9 permits all eight.
`AddressSpace`
is the absolute Linux virtual address limit in bytes for a child. The
explicit checkpoint default allows the inherited address space plus
1 GiB. Automatic whole-test workers allow 16 GiB of growth for setup,
including large read-only mappings. Both respect the host limit. This
caps virtual address space without reserving that much physical memory.
Include existing mappings when setting a limit yourself.

### Garbage collection during exploration

`Freeze` forces garbage collection before the checkpoint fork, including
when replaying. Two fresh processes can still have different live objects
in the test harness. Inside a forked worker, Ogilvie therefore schedules
automatic collections by the amount of allocation work since the
checkpoint. The normal Go heap growth percentage continues to apply
outside exploration.

Within each dispatch of an application goroutine, Ogilvie rounds the sum
of requested bytes up to 4 KiB units. With `GOGC=100` the interval starts
at 32 MiB of charges. For large buffers it grows to eight times the
largest individual request, rounded in those units, up to 256 MiB.
For example, one 8 MiB request raises the interval to 64 MiB. This
avoids repeatedly scanning a large simulation during setup. The worker
counts allocations even in a loop with no handoffs. A promoted checkpoint
preserves the partially used interval. Changing the schedule can change
which goroutines allocate and when a collection is due.

Workers also stop adding random entries to Go's interface caches.
This keeps heap profiler sampling from changing the allocation budget.
Existing entries still work and misses use the normal lookup. Leave
memory profiling at its usual setting.

Use `GOGC=50` for half the interval or `GOGC=200` for twice the interval.
The minimum is one unit. Changing the percentage with
`debug.SetGCPercent` starts a new budget. `GOGC=off` disables periodic collection.
Explicit `runtime.GC()` calls and a configured `GOMEMLIMIT` can still
cause collections. Leave headroom under the memory limit for repeatable
comparisons. A collection forced by memory pressure still depends on
actual memory use. Keep these settings unchanged for replay.
The worker still reports the Go heap goal in `runtime.MemStats.NextGC`.
Use `NumGC` to check when a collection actually happened.

### When to mark a boundary

Place `Boundary()` after substantial repeated work, such as restoring a
snapshot or processing a log, before a group of alternative continuations.
The marker does not yield. A squeeze spanning the boundary cannot resume
partway through. The runner considers the first 256 markers. For
cost-based promotion it measures prefix time, estimates repeated work
saved over up to 32 candidates and accounts for promotion overhead.
Each quantum has its own plans. A trial can resume only if its quantum,
squeezes and choices up to the marker match the checkpoint.

With one or more workers, the runner can promote a path discovered by
changing a schedule or overriding a choice. [Automatic checkpoints](#how-automatic-checkpoints-work)
can retain rare paths even when the prefix itself is cheap. Use an
explicit marker when you know an expensive common prefix ends at a
particular point or want to specify a safe spot after a goal.

To measure the benefit of reuse, compare the default with
`-checkpoint-kib 1` using the same binary, seed, worker count, trial count
and policy. Use `-fresh` for both runs. Check `Promotions`, `Resumes`,
`PromotionNS`, estimated `ReusedPrefixNS`, `BudgetEvictions` and
`UnprofitableEvictions`. `PeakPrivateDirtyKiB` includes rejected candidates.
`PeakWorkerKiB` reports the largest individual worker's RSS.
`PeakControllerKiB` is the controller's lifetime high-water mark.
`PeakConcurrentKiB` is the largest sample of the summed RSS of the
controller, live checkpoints and worker at a completed worker report.
For cooperative campaigns this includes the reporting worker and its
ancestors only. Monitor the whole process group for total memory use.
It counts shared pages once per process and can miss brief spikes. Use
it to compare process footprints. Use `WallNS` for search time and a
host timer around the command for cold start and storage costs.

In the [release measurements](DST.md#whole-campaign-measurements),
reusing a prefix that wrote 32 MiB and forced a GC cut median campaign
time from 738 ms to 226 ms. Across 111 paired RPC campaigns, retention
saved some page faults but left total search time roughly unchanged.
Set the budget to zero if the extra process costs too much memory.

## 8. Put the search in CI

This small example runs the intentionally broken demo and verifies that
the first recorded failure reproduces. For real code, make the job fail
on a nonempty finding list after preserving the evidence.

```bash
set -euo pipefail
"$p" "${cache[@]}" -seed 42 -policy mixed -fanout 6 -trials 64 \
  -wall 15s -timeout 30s -resume "$work/journals/ci" -report "$work/ci.json" -ids campaign > "$work/ci.ids"
first=$(python3 -c 'import json,sys; print(json.load(open(sys.argv[1]))[0])' "$work/ci.ids")
"$p" "${cache[@]}" replay "$first"
"$p" -db "$db" export "$first" "$work/$first.greenpack"
"$p" -db "$db" archive "$first" "$work/$first.pont"
```

Now fix the bug in a temporary copy. Reject a refresh if the store has
advanced since the read. The example uses the same harness through
`Control`. Its ordinary `go test` path expects the planted defect, so a
permanent fix also needs a regression test that expects the invariant
to hold.

```bash
mkdir -p "$work/fixed"
cp ./demo/workload_test.go "$work/fixed/"
sed '/cached = snapshot/i\        if snapshot != version { return }' \
  ./demo/cache.go > "$work/fixed/cache.go"
go test -c -o "$work/fixed.test" \
  "$work/fixed/cache.go" "$work/fixed/workload_test.go"
"$p" -db "$db" -bin "$work/fixed.test" -run TestCacheRefresh \
  -seed 42 -policy mixed -fanout 6 -trials 64 -wall 15s -timeout 30s \
  -resume "$work/journals/fixed-cache" -report "$work/fixed.json" -ids campaign > "$work/fixed.ids"
python3 - "$work/fixed.ids" "$work/fixed.json" <<'PY'
import json, sys
with open(sys.argv[1]) as ids, open(sys.argv[2]) as report:
    findings, stats = json.load(ids), json.load(report)
if findings != [] or stats["DistinctFailures"]:
    raise SystemExit(f"Replay the saved findings {findings}")
if stats["CombinedTrials"] == 0:
    raise SystemExit("The search never combined decisions")
print("No failures in", stats["Trials"], "trials")
PY
```

The last check guards against a vacuous pass on this particular workload.
Set a progress check suited to your own simulation. Passing a bounded
search leaves open the possibility of a bug on another schedule.

Retain the executable, setup inputs, source revision, environment,
report and artifacts together. A plain schedule can also be recorded with
`"$p" "${cache[@]}" record "$work/baseline.pont"`. Replay that file
after restarting the process to check determinism before increasing the
budget.

### Reproduce the workload comparisons

The optional experiments use Python 3.12 or newer, a built Ogilvie checkout,
the external repositories and their Go dependencies. Run from Ogilvie's
root. Set the repository paths to your local checkouts.

```bash
export GOROOT="$(pwd -P)" CGO_ENABLED=0
export PATH="$GOROOT/bin:$PATH"
rpc="$HOME/go/src/github.com/glycerine/rpc25519"
hybrid="$HOME/rpc_hybrid"
out=$(mktemp -d)
python3 -B misc/dst/evaluate.py --tube "$rpc" --output "$out/default" --paired-baseline
python3 -B misc/dst/evaluate.py --tube "$rpc" --output "$out/bounded" --bounded
python3 -B misc/dst/historical.py --rpc-hybrid "$hybrid" --output "$out/history" \
  --seeds 1101 1102 --trials 8 --wall-ms 2000 --max-squeeze 4
```

Add `--resume` to the same Python command after an interruption. Preserve
the printed or chosen output path between shells. Once the build manifest
exists, the script checks settings and saved executables and skips completed
rows. Read `summary.json` for comparisons and `trials.jsonl` for the underlying
campaigns. An interrupted build without a manifest needs a new output path.

The paired commands use the same seeds and eight policies on RPC and two
Tube probes. Omit the variant flag for the longer 16-seed evaluation.
The historical script extracts pinned revisions into temporary trees.
It runs an existing regression, a version with a controlled partition
choice, and Brief's in-memory linearizability checker. See the
[fixture changes and results](DST.md#historical-failures) before interpreting
the findings. A positive control that already fails at baseline verifies
the checker. Look at `baselineMissed` for additional discoveries.

For the longer Brief comparison, keep the same shell and run

```bash
python3 -B misc/dst/historical.py --rpc-hybrid "$hybrid" --output "$out/brief" \
  --cases brief --seconds 10 --seeds 1103 1104 1105 1106 \
  --trials 8 --wall-ms 0 --max-squeeze 4
```

Here `--seconds 10` sets simulated time. `--wall-ms 0` leaves only the
trial budget comparison. At seed 1103 the original schedule passed and
FIFO found an illegal history on the old Brief revision. To replay that
reduced example from your own run, read its ID from the ledger and use
the exact saved executable, seed and simulated duration.

```bash
(
  cd "$out/brief" || exit 1
  id=$(python3 - <<'PY'
import json
for row in map(json.loads, open("trials.jsonl")):
    if (row["stage"], row["seed"], row["mode"]) == ("before", 1103, "fifo"):
        for finding in row["findings"].values():
            if finding["replayed"]:
                print(finding["reduced"])
                raise SystemExit
raise SystemExit("No verified FIFO finding for seed 1103 in this run")
PY
  ) || exit 1
  BRIEF_DST_SEED=1103 BRIEF_DST_SECS=10 \
    ./runner -db corpus -bin ./brief-before -timeout 3m replay "$id"
)
```

### Diagnose a surprising run

| Symptom | Check |
|---|---|
| No findings | Confirm the assertion executed. Check progress with a bounded `Cover` point. Try another seed, smaller fanout or an earlier snapshot |
| No scheduler swaps | Check that multiple application goroutines are runnable at a contest. For tight loops try smaller quanta. A select, timer or fault can change independently |
| Batch manifest mismatch | Restore the exact inputs and options, or choose a new `-resume` directory. Keep the original journal intact |
| Only one trial | Check for an eligible runnable pair, an immediately contested select, a tied virtual deadline or a `Buggify` call after `Freeze` |
| Few reuses | Check the memory and process budgets, prefix cost and whether the candidate changes anything before the boundary |
| More IDs than signatures | Different paths can violate the same property. Reduce and compare signatures and events |
| Replay rejected before execution | Restore the exact test executable, seed, setup, Ogilvie version, `GODEBUG`, `GOGC`, `GOMEMLIMIT`, `GOMAXPROCS` and other deterministic inputs |
| Replay divergence | Inspect the first differing decision or report element. Check map inputs, external I/O, changing configuration and uncontrolled randomness |
| Buffer exhausted | Shorten the branch, narrow compiler coverage or reduce repeated events. The mailbox permits 67,108,864 scheduler words, 8,388,608 choice words and a 256 KiB worker report |
| Worker timeout or crash | Check the raw status, timeout marker and panic location. A crash can lose buffered events. Replay before classifying the finding |
| Runner exits with an error | Read stderr and preserve the entire retained spool directory, including `trace.chunks` if present. Ignore incomplete `.tmp` files |

To recover a completed finding, run `dst -db bugs save /path/to/bug-000001`
with the actual file name. Findings that use a manifest refer to chunks next to the
file. Keep those files together until you have verified the imported ID
with `dst -db bugs inspect ID`. Each saved Greenpack record is self-contained.
`TraceChunks` and `ReusedChunks` count newly written and reused chunks in
the temporary spool. They are omitted when zero.

Only open trusted local artifacts. Some Linux configurations restrict
pidfds or procfs. The runtime rejects unsupported state such as active
profiling, signal subscriptions, writable shared mappings, sockets and
poll waiters. Keep the simulation isolated from real services.

## 9. Read a campaign report

**This Tube campaign saved no findings, but six tests ran out of time.**
Here is the terminal summary for a FIFO run with seed 0 and a budget of
64 trials per test. The table uses the saved Tube statistics, with the
six runner timeouts reproduced to show the current output format.

```bash
cd ~/rpc_hybrid/tube
dst -bin tube.test -db og-bugs -seed 0 -policy fifo -trials 64 -workers 1 -checkpoint-kib 0 campaign
```

```text
Metric                                      Result
--------------------------------------------------
Tests selected                                 379
Tests completed                                373
Tests skipped                                   25
Completed trials                             4,232
Compute yields                           1,184,369
Trials with combined interventions             247
Distinct failures                                0
Findings saved                                   0
Runner timeouts                                  6

Incomplete tests (6)
  - TestLocalReadRetryRenewsSessionOnEveryReplica: context deadline exceeded signal: killed
  - TestPar_live_recovering_leader_crosses_partition_and_reconfiguration: context deadline exceeded signal: killed
  - TestPar_live_removed_replica_snapshot_after_reconfiguration: context deadline exceeded signal: killed
  - TestPar_live_shadow_is_the_only_intact_donor: context deadline exceeded signal: killed
  - Test051_partition_and_rejoin: context deadline exceeded signal: killed
  - Test052_partition_leader_away_and_rejoin: context deadline exceeded signal: killed

JSON report: dst.out.json
```

### Did the search find a bug?

Read **Findings saved** and **Distinct failures** together. The first
counts finding IDs saved to YogaDB during this run. The second counts
unique failure signatures within each completed test, then adds those
counts across tests. Three schedules that violate the same assertion in
one test can produce three findings and one distinct failure. A test that
times out can still leave saved findings even if it never published its
statistics. Use `dst list` to group findings across the entire database,
then [replay a finding](#2-replay-reduce-and-retrieve-the-evidence)
with the original test executable to verify it.

### How much did the search cover?

| Metric | How to read this run |
|---|---|
| Tests selected, completed and skipped | Of 379 top-level tests, 373 returned statistics. Those 373 include the 25 tests that reported a skip in at least one trial. The remaining six were incomplete. |
| Completed trials | The 373 completed tests reported 4,232 attempts, including baselines. The budget of 64 was a ceiling per test. In this run 308 tests stopped after one trial. A baseline with no eligible alternatives gives the search nothing to branch on. |
| Compute yields | Workers yielded at compiler-inserted scheduling checks 1,184,369 times. A yield can resume the same goroutine. It counts as a squeeze opportunity only when eligible goroutines compete to run. |
| Trials with combined interventions | In 247 trials the search combined at least two changes. These can be goroutine squeezes, select overrides, timer overrides or injected faults. This row counts trials, so it cannot tell you how many scheduler swaps occurred. |

### What should I retry?

**Runner timeouts** count tests whose whole process exceeded `-timeout`.
Here the runner killed six processes and exited nonzero. This alone
doesn't tell you whether a test hung or simply needed longer to explore
64 trials. A worker timeout inside a trial can separately produce a
replayable finding. Other runner errors, when present, have their own row.

For this multi-test report, use `jq` to select the timed-out tests by
name. Keep the original seed and budget, allow ten minutes per test, and
write a separate report so you can compare the two runs.

```bash
names=$(jq -r '[.[] | select(.TimedOut) | .Test] | join("|")' dst.out.json)
if [[ -n "$names" ]]; then
  dst -bin tube.test -db og-bugs -run "^($names)$" \
    -seed 0 -policy fifo -trials 64 -timeout 10m -resume timeout-retry -report retry.json campaign
fi
```

If a test still times out, run it alone with `-trials 1` to see whether
its baseline completes. If it does, increase the budget gradually.
Even a completed campaign with zero findings covers only the schedules
it explored.
