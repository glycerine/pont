// Copyright 2026 The Pont Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build amd64 || arm64

// Package explore branches a seeded Ogilvie simulation at an explicit checkpoint.
// Experimental, Linux/amd64 and Linux/arm64 only. Use pure Go, simulated I/O, no signal
// handlers, profiling, shared mappings or other external side effects.
// The caller must join all branch work before returning from the callback.
package explore

import (
	"encoding/json"
	"errors"
	"fmt"
	"internal/coverage/cfile"
	"internal/runtime/branch"
	"os"
	"runtime"
	"slices"
	"syscall"
	"unsafe"
)

//go:linkname fork testing/explore.fork
func fork(worker bool) (int, uintptr)

//go:linkname schedule testing/explore.schedule
func schedule(log []uint64, used *int, plan [][2]int, position int, choices *branch.Buffer)

//go:linkname buggify testing/explore.buggify
func buggify(site uint64) bool

// Action delays the head of the local run queue for Duration contested
// decisions, starting at zero-based Start. The zero value observes FIFO.
type Action struct{ Start, Duration int }

// Result includes the exact ordered alternatives for each recorded
// local dequeue. Only decisions with two user goroutines at the front qualify.
// Trace consists of repeated [count, chosen, candidate IDs...].
// Status is the raw Linux wait status. A crash may leave a partial trace.
type Result struct {
	Quantum              uint32 // worker dispatch budget, in compiler polls
	ComputeYields        uint64 // completed compiler-triggered yields
	Choices              []Choice
	Overrides            []Override
	Action               Action   // first squeeze, or zero for FIFO
	Then                 []Action // remaining squeezes in absolute decision order
	Blocks               []uint64 // compiler coverage, set or atomic mode
	Boundaries           []int    // trace word offsets at Boundary calls
	Trace                []uint64
	Events               []Event
	Status               syscall.WaitStatus
	TimedOut             bool
	PanicSite            uint64
	MinorFaults, PeakKiB int64 `json:"-"`
}

type boundarySample struct {
	ns                      int64
	contests, events, words int
	yields                  uint64
}

// Shared only for transport. The socket transfers exclusive ownership.
// No Go pointers may be stored here.
type mailbox struct {
	poolIndex         int // one-based parked supervisor, zero for the initial process
	explicit          bool
	startNS, finishNS int64
	overheadNS        int64
	prefixNS          int64 // work already done before a cooperative resume
	boundaryCost      [256]boundarySample
	watch             checkpointWatch
	front             livePrefix

	limits                 Limits
	controllerPID, rootPID int
	concurrentKiB          int64
	server                 int
	timeout                bool
	faults, rss            int64
	choices                branch.Buffer
	plan                   [32][2]int
	n, position            int
	promote                int // one-based Boundary, -1 for an automatic site, zero for normal execution
	parked                 bool
	status                 int32
	errno                  uintptr
	used, size             int
	data                   [256 << 10]byte
}

// Each Linux mapping slot ends with a sparse trace reservation. Derive
// its address from the current mailbox so MAP_FIXED promotion, fork
// inheritance and unmapping always cover both regions together. Never
// store controller addresses in a shared slot.
func (b *mailbox) trace() []uint64 {
	return unsafe.Slice((*uint64)(unsafe.Add(unsafe.Pointer(b), unsafe.Sizeof(*b))), branch.TraceWords)
}

func slotStride() int {
	mask := os.Getpagesize() - 1
	return (int(unsafe.Sizeof(mailbox{})) + branch.TraceWords*8 + mask) &^ mask
}

// Checkpoint is a frozen process. Use serially and always call Close.
type Checkpoint struct {
	workers, stride int
	bank            int // private to the supervisors, -1 without cooperative promotion
	retain          bool
	automatic       bool
	leading         bool // last pooled slot belongs to an active baseline
	quantum         uint32
	pid, fd         int
	mem             []byte
	box             *mailbox
	cache           *prefix
	expected        *Result
}

// Freeze snapshots the current heap and goroutines. Call runtime.ResetDsimSeed
// before setup or start with GO_DSIM_SEED. Each worker starts by calling fn.
func Freeze(fn func()) (*Checkpoint, error) { return FreezeWith(Limits{}, fn) }

// FreezeWith takes a snapshot under explicit controller limits.
func FreezeWith(l Limits, fn func()) (*Checkpoint, error) {
	return freeze(l, 1<<30, fn)
}

func freeze(l Limits, growth uint64, fn func()) (*Checkpoint, error) {
	// An explicit workload owns its checkpoint. Abort the automatic
	// probe before attempting a nested fork and return to the untouched
	// test process to run its own setup and Control protocol.
	if recording && probing {
		worker.box.explicit = true
		syscall.Exit(0)
	}
	if recording || fn == nil || !runtime.InSimulationMode() {
		return nil, errors.New("explore: need a simulation and callback")
	}
	workers, err := campaignWorkers()
	if err != nil {
		return nil, err
	}
	// Even one campaign worker can advance through successive automatic
	// checkpoints. Keep the legacy serial protocol for the direct Go API.
	retain := os.Getenv("PONT_OPERATION") == "campaign" && os.Getenv("PONT_CONTROL_DIR") != "" &&
		os.Getenv("PONT_CHECKPOINT_KIB") != "" && os.Getenv("PONT_CHECKPOINT_KIB") != "0"
	if retain && l.Processes == 0 {
		l.Processes = workers + 1 + maxRetained
	}
	if err := l.check(growth, workers); err != nil {
		return nil, err
	}
	if err := checkResources(); err != nil {
		return nil, err
	}
	stride := slotStride()
	size := stride
	if workers > 1 {
		size *= 2 * workers
	}
	retain = retain && l.Processes >= workers+2
	mem, bank, err := mapBank(size, retain)
	if err != nil {
		return nil, err
	}
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM|syscall.SOCK_CLOEXEC, 0)
	if err != nil {
		syscall.Munmap(mem)
		if bank >= 0 {
			syscall.Close(bank)
		}
		return nil, err
	}
	c := &Checkpoint{bank: bank, retain: retain, workers: workers, stride: stride, fd: fds[0], mem: mem}
	c.box = c.slot(0)
	for i := range size / stride {
		c.slot(i).limits = l
	}
	c.quantum = l.Quantum
	if c.quantum == 0 {
		c.quantum = branch.DefaultQuantum
	}
	runtime.GC()
	pid, errno := fork(false)
	if pid == 0 {
		syscall.Close(fds[0])
		c.box.errno = uintptr(limitChild(l.AddressSpace))
		if c.pooled() && c.box.errno == 0 {
			c.box.errno = uintptr(inherit(c.box, size, syscall.MADV_DONTFORK))
		}
		if !sendByte(fds[1], acknowledged) || c.box.errno != 0 {
			syscall.Exit(1)
		}
		if c.pooled() {
			b, fd := c.awaitBatch(fds[1])
			if fd >= 0 {
				worker.pool = c
			}
			execute(fd, b, fn)
		} else if awaitWorker(fds[1], c.box) {
			execute(fds[1], c.box, fn)
		}
		syscall.Exit(0)
	}
	syscall.Close(fds[1])
	if bank >= 0 {
		syscall.Close(bank)
		c.bank = -1
	}
	if pid < 0 {
		syscall.Close(c.fd)
		syscall.Munmap(mem)
		if errno != 0 {
			return nil, syscall.Errno(errno)
		}
		return nil, errors.New("explore: unsafe checkpoint (requires idle GC, pure Go, single thread, no tracing, watchdog or poll waiters)")
	}
	c.pid = pid
	if receiveByte(c.fd) != acknowledged || c.box.errno != 0 {
		err := c.box.errno
		return nil, errors.Join(fmt.Errorf("explore: checkpoint initialization failed (%d)", err), c.Close())
	}
	mailboxes[c.fd] = mapping{uintptr(unsafe.Pointer(c.box)), uintptr(size)}
	return c, nil
}

// Keep the checkpoint out of the scheduler between forks. Even a scheduler
// yield here could consume runnable work belonging to the simulation.
const (
	runRoot = iota
	runSuffix
	releaseSuffix
	acknowledged
	retired
)

func sendByte(fd int, value byte) bool {
	return transferByte(fd, syscall.SYS_WRITE, &value)
}
func receiveByte(fd int) int {
	var value byte
	if !transferByte(fd, syscall.SYS_READ, &value) {
		return -1
	}
	return int(value)
}
func transferByte(fd int, op uintptr, value *byte) bool {
	for {
		n, _, e := syscall.RawSyscall(op, uintptr(fd), uintptr(unsafe.Pointer(value)), 1)
		if e != syscall.EINTR {
			return n == 1 && e == 0
		}
	}
}

// The root and the promoted process take turns reading the socket. While a
// promotion is alive, the root waits for it in supervise. A request carries
// its destination in the byte itself: the root may have to discard a queued
// suffix request after the controller has already reset the shared mailbox.
func awaitWorker(fd int, b *mailbox) bool {
	isSuffix := b.server != 0
	for {
		request := receiveByte(fd)
		if request < 0 {
			return false
		}
		if isSuffix {
			if request != runSuffix {
				return false
			}
		} else if request != runRoot {
			continue
		}
		pid, errno := fork(true)
		if pid == 0 {
			return true
		}
		if pid < 0 && errno == 0 {
			errno = uintptr(syscall.EBUSY)
		}
		if pid > 0 {
			errno = uintptr(supervise(pid, b))
			if b.server == pid {
				// The dedicated root has no other children. Wait for the
				// one possible orphan before handing the mailbox back.
				if e := reap(-1, nil, nil); e != 0 && e != syscall.ECHILD {
					return false
				}
				b.server = 0
				// Exactly one retirement notification, whether the promotion
				// died before reading a request, during execution, after posting
				// a response, or on release. Never overwrite an unread response.
				if !sendByte(fd, retired) {
					return false
				}
				continue
			}
		}
		b.errno = errno
		if !sendByte(fd, acknowledged) {
			break
		}
	}
	return false
}

var worker struct {
	pool       *Checkpoint
	fd         int
	box        *mailbox
	boundaries []int
}

func execute(fd int, b *mailbox, fn func()) {
	worker.fd, worker.box = fd, b
	b.startNS = monotonic()
	recording = true
	cfile.ExploreBlocks(true)
	// Register once outside park. A recursive reference there would add
	// a compiler poll to resumed executions and shift the worker quantum.
	branch.Reached = reached
	schedule(b.trace(), &b.used, b.plan[:b.n], 0, &b.choices)
	armWatch(b)
	fn()
	branch.Watch = nil
	b.finishNS = monotonic()
	schedule(nil, nil, nil, 0, nil)
	out := Result{Events: events, Boundaries: worker.boundaries}
	out.Blocks = cfile.ExploreBlocks(false)
	data, err := json.Marshal(out)
	if err != nil || len(data) > len(b.data) {
		b.size = -1
	} else {
		b.size = copy(b.data[:], data)
	}
	// Sample only after disabling the decision stream and freezing the
	// report. In a pool this samples only the reporting worker and its ancestors.
	if b.controllerPID != 0 {
		b.concurrentKiB = concurrentRSS(b.controllerPID, b.rootPID, b.server, syscall.Getpid())
	}
	syscall.Exit(0)
}

// Boundary marks a safe checkpoint site in the simulation. It does not
// yield. A promoted process waits here while its children explore.
// It may also advance to a deeper checkpoint. No squeeze may span the boundary.
func Boundary() {
	if !recording {
		return
	}
	b := worker.box
	if i := len(worker.boundaries); i < len(b.boundaryCost) {
		b.boundaryCost[i].ns = b.prefixNS + monotonic() - b.startNS
		b.boundaryCost[i].contests = b.choices.Count
		b.boundaryCost[i].events = len(events)
		b.boundaryCost[i].words = b.used
		b.boundaryCost[i].yields = b.choices.ComputeYields
	}
	worker.boundaries = append(worker.boundaries, b.used)
	if b.promote != len(worker.boundaries) || b.used < 0 {
		return
	}
	park(b)
}

func park(b *mailbox) {
	branch.Watch = nil
	schedule(nil, nil, nil, 0, nil)
	b.server = syscall.Getpid()
	b.parked = true
	if worker.pool != nil {
		b.size = prefixObservations(b.data[:], events)
		if !worker.pool.serveSuffix(worker.fd) {
			worker.pool, worker.fd = nil, -1
		}
		// The bank slot now belongs to the suffix. Preserve cumulative
		// boundary costs without charging time spent waiting for requests.
		b.startNS = monotonic()
	} else if !sendByte(worker.fd, acknowledged) || !awaitWorker(worker.fd, b) {
		syscall.Exit(0)
	}
	schedule(b.trace(), &b.used, b.plan[:b.n], b.position, &b.choices)
	armWatch(b)
}

func (c *Checkpoint) exchange(request byte) error {
	if !sendByte(c.fd, request) {
		return errors.Join(errors.New("explore: lost checkpoint sending request"), c.Close())
	}
	reply := receiveByte(c.fd)
	if reply == retired {
		c.cache = nil
		if request == releaseSuffix {
			return nil
		}
		return errLost
	}
	if reply != acknowledged || request == releaseSuffix {
		return errors.Join(errors.New("explore: lost checkpoint waiting for reply"), c.Close())
	}
	if c.box.errno != 0 {
		return syscall.Errno(c.box.errno)
	}
	return nil
}

// Run executes one independent branch. A nonzero Status is a finding.
func (c *Checkpoint) Run(a Action) (Result, error) {
	if a == (Action{}) {
		return c.RunPlan(nil)
	}
	return c.RunPlan([]Action{a})
}

// RunPlan runs up to 32 nonoverlapping squeezes. Start always counts from
// the root. The empty plan observes FIFO.
func (c *Checkpoint) RunPlan(plan []Action) (Result, error) {
	return c.run(plan, nil, 0)
}

func (c *Checkpoint) run(plan []Action, overrides []Override, promote int) (Result, error) {
	if err := c.prepareRun(c.box, plan, overrides, promote); err != nil {
		return Result{}, err
	}
	if c.pooled() {
		if err := c.runBatch(1); err != nil {
			return Result{}, err
		}
	} else {
		request := byte(runRoot)
		if c.cache != nil {
			request = runSuffix
		}
		if err := c.exchange(request); err != nil {
			if err == errLost && promote == 0 {
				return c.run(plan, overrides, 0)
			}
			return Result{}, err
		}
	}
	return c.box.result(plan, overrides, promote)
}

func (c *Checkpoint) prepareRun(b *mailbox, plan []Action, overrides []Override, promote int) error {
	if recording || c.box == nil || len(plan) > len(b.plan) {
		return errors.New("explore: closed checkpoint or invalid plan")
	}
	end := 0
	for _, a := range plan {
		if a.Start < end || a.Duration <= 0 || a.Start+a.Duration < a.Start {
			return errors.New("explore: invalid or overlapping squeeze")
		}
		end = a.Start + a.Duration
	}

	if len(overrides) > len(b.choices.Overrides) {
		return errors.New("explore: too many overrides")
	}
	for i, o := range overrides {
		if o.Index < 0 || o.Pick < 0 || !validChoiceKind(o.Kind) || i > 0 && overrides[i-1].Index >= o.Index {
			return errors.New("explore: invalid choice override")
		}
	}
	x := &b.choices
	x.Quantum, x.ComputeYields = c.quantum, 0
	x.PanicSite = 0
	rp := &x.Replay
	rp.Enabled = c.expected != nil
	rp.Offset, rp.Index, rp.Size, rp.Diverged = 0, 0, 0, false
	if rp.Enabled {
		if err := prepareReplay(rp, *c.expected); err != nil {
			return err
		}
	}
	x.N = copy(x.Overrides[:], overrides)
	x.Used, x.Count, x.Applied, x.Invalid = 0, 0, 0, false
	b.used, b.position, b.size, b.status, b.errno = 0, 0, 0, 0, 0
	b.explicit, b.parked, b.promote = false, false, promote
	if c.pooled() {
		b.server = 0
	}
	b.poolIndex = 0
	b.prefixNS = 0
	b.watch = checkpointWatch{}
	b.front.reset()
	b.timeout = false
	b.concurrentKiB = 0
	suffix := plan
	if p := c.cache; p != nil {
		if p.quantum != c.quantum {
			return errors.New("explore: promoted checkpoint has a different quantum")
		}
		if !p.matches(plan) {
			return errors.New("explore: plan outside promoted prefix")
		}
		b.used, b.position = p.words, p.position
		x.Used, x.Count = p.choiceWords, p.contests
		if rp.Enabled && b.checkRecorded() != nil {
			return errors.New("explore: replay differs before promoted boundary")
		}
		suffix = plan[len(p.plan):]
	}
	b.n = len(suffix)
	for i, a := range suffix {
		b.plan[i] = [2]int{a.Start, a.Duration}
	}
	return nil
}

func (b *mailbox) result(plan []Action, overrides []Override, promote int) (Result, error) {
	var r Result
	x := &b.choices
	rp := &x.Replay
	if b.explicit {
		return r, errExplicit
	}
	switch {
	case b.used < 0:
		return r, fmt.Errorf("explore: scheduler trace buffer exhausted at word %d of %d", ^b.used, branch.TraceWords)
	case x.Used < 0:
		return r, fmt.Errorf("explore: choice buffer exhausted after %d choices at word %d of %d", x.Count, ^x.Used, branch.ChoiceWords)
	case b.size < 0:
		return r, errors.New("explore: worker report buffer exhausted")
	}
	if promote > 0 && !b.parked {
		return r, errors.New("explore: promotion boundary not reached")
	}
	if rp.Enabled && (rp.Diverged || rp.Offset != rp.Size) {
		return r, decisionMismatch(rp, b)
	}
	r.PanicSite = x.PanicSite
	if b.status == 0 && !b.parked {
		if err := json.Unmarshal(b.data[:b.size], &r); err != nil {
			return r, fmt.Errorf("explore: missing worker report: %w", err)
		}
	}
	if len(plan) > 0 {
		r.Action, r.Then = plan[0], slices.Clone(plan[1:])
	}
	if x.Invalid || x.Applied != x.N {
		return r, errChoice
	}
	r.Overrides = slices.Clone(overrides)
	r.Quantum = x.Quantum
	if b.status == 0 {
		r.ComputeYields = x.ComputeYields
	}
	r.Choices = decodeChoices(x)
	r.Status = syscall.WaitStatus(b.status)
	r.TimedOut = b.timeout
	r.MinorFaults, r.PeakKiB = b.faults, b.rss
	r.Trace = slices.Clone(b.trace()[:b.used])
	return r, nil
}

// Close releases the snapshot and reaps the checkpoint process.
func (c *Checkpoint) Close() error {
	if recording {
		return errors.New("explore: cannot close a checkpoint in a worker")
	}
	if c.box == nil {
		return nil
	}
	c.cache = nil
	delete(mailboxes, c.fd)
	c.box = nil
	// Later checkpoints may still hold a duplicate of this descriptor.
	syscall.Shutdown(c.fd, syscall.SHUT_WR)
	syscall.Close(c.fd)
	defer syscall.Munmap(c.mem)
	var status syscall.WaitStatus
	for {
		_, err := syscall.Wait4(c.pid, &status, 0, nil)
		if err == syscall.EINTR {
			continue
		}
		if err != nil {
			return err
		}
		if status.Signaled() {
			return fmt.Errorf("explore: supervisor pid %d terminated by signal %d (%s)", c.pid, status.Signal(), status.Signal())
		}
		if status != 0 {
			return fmt.Errorf("explore: supervisor pid %d exited with status %d", c.pid, status.ExitStatus())
		}
		return nil
	}
}
