// Copyright 2023 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Random number generation

package runtime

import (
	"internal/byteorder"
	"internal/chacha8rand"
	"internal/goarch"
	"internal/goexperiment"
	"internal/runtime/maps"
	"math/bits"
	"unsafe"
	_ "unsafe" // for go:linkname
)

// OS-specific startup can set startupRand if the OS passes
// random data to the process at startup time.
// For example Linux passes 16 bytes in the auxv vector.
var startupRand []byte

// globalRand holds the global random state.
// It is only used at startup and for creating new m's.
// Otherwise the per-m random state should be used
// by calling goodrand.
var globalRand struct {
	lock  mutex
	seed  [32]byte
	state chacha8rand.State
	init  bool
}

var readRandomFailed bool

// Under -onethread the sole M serializes access to these streams.
// Keep the unused bytes from math/rand.Read with the stream that supplied
// the word, even when an unrelated goroutine runs between two short reads.
type simulationStreams struct {
	choices, math, other, traversal, routing chacha8rand.State
	readVal                                  int64
	readPos                                  int8
}

var applicationStreams, callbackStreams simulationStreams
var firstBubbleRandom, lastBubbleRandom *bubbleRandom
var bubbleCounts [2]uint64 // application and callback bubbles

func seedSimulationChoices(n uint64) {
	if goexperiment.Onethread {
		applicationStreams.choices.Init64([4]uint64{n, 1})
		applicationStreams.math.Init64([4]uint64{n, 2})
		callbackStreams.choices.Init64([4]uint64{n, 3})
		callbackStreams.math.Init64([4]uint64{n, 4})
		callbackStreams.other.Init64([4]uint64{n, 5})
		applicationStreams.traversal.Init64([4]uint64{n, 9})
		callbackStreams.traversal.Init64([4]uint64{n, 10})
		applicationStreams.routing.Init64([4]uint64{n, 12})
		callbackStreams.routing.Init64([4]uint64{n, 13})
		applicationStreams.readPos, callbackStreams.readPos = 0, 0
		bubbleCounts = [2]uint64{}
		// During startup the list is empty. ResetDsimSeed stops the
		// world, so no bubble can enter or leave while we reseed it.
		for r := firstBubbleRandom; r != nil; r = r.next {
			r.seed(n)
		}
	}
}

// Track active streams in creation order, including bubbles started
// before a late ResetDsimSeed. Assigning ordinals on the first draw after
// reset would let the order of host wakeups swap two bubbles' streams.
// The list is only accessed on the sole M under -onethread and holds no
// references back to the bubbles or their goroutines.
type bubbleRandom struct {
	simulationStreams
	prev, next *bubbleRandom
	family     uint64
	channelSeq uint32
}

func (r *bubbleRandom) seed(n uint64) {
	bubbleCounts[r.family]++
	ordinal := bubbleCounts[r.family]
	r.choices.Init64([4]uint64{n, 6, r.family, ordinal})
	r.math.Init64([4]uint64{n, 7, r.family, ordinal})
	r.other.Init64([4]uint64{n, 8, r.family, ordinal})
	r.traversal.Init64([4]uint64{n, 11, r.family, ordinal})
	r.routing.Init64([4]uint64{n, 14, r.family, ordinal})
	r.readPos = 0
}

func (r *bubbleRandom) register(callback bool) {
	if callback {
		r.family = 1
	}
	r.prev = lastBubbleRandom
	if r.prev != nil {
		r.prev.next = r
	} else {
		firstBubbleRandom = r
	}
	lastBubbleRandom = r
	if simulationMode || goexperiment.BubbleReplay {
		r.seed(simulationModeSeed)
		// Separate the starting points of sibling bubbles. Only hashes use
		// this counter. Resetting live streams cannot renumber old channels.
		r.channelSeq = uint32(bubbleCounts[r.family]*2+r.family) * 0x9e3779b9
	}
}

func (r *bubbleRandom) unregister() {
	if r.prev != nil {
		r.prev.next = r.next
	} else {
		firstBubbleRandom = r.next
	}
	if r.next != nil {
		r.next.prev = r.prev
	} else {
		lastBubbleRandom = r.prev
	}
	r.prev, r.next = nil, nil
}

func (gp *g) simulationStreams() *simulationStreams {
	if b := gp.bubble; b != nil {
		return &b.random.simulationStreams
	}
	if gp.inSimulationCallback() {
		return &callbackStreams
	}
	return &applicationStreams
}

// Only called under -onethread, where the finalizer goroutine
// cannot be installed concurrently with this read.
func (gp *g) inSimulationCallback() bool {
	return gp.callbackChild || gp == fing || gp.runningCleanups.Load()
}

func choiceRand() uint32 {
	if !goexperiment.Onethread || !InSimulationMode() {
		return cheaprand()
	}
	return uint32(simulationNext(&getg().simulationStreams().choices))
}

// mathrand isolates both math/rand packages from maps, profiling and GC.
//
//go:linkname mathrand
func mathrand() uint64 {
	if !goexperiment.Onethread || !InSimulationMode() {
		return rand()
	}
	return simulationNext(&getg().simulationStreams().math)
}

//go:linkname mathrandReadState math/rand.runtime_randReadState
func mathrandReadState() (*int64, *int8) {
	if !goexperiment.Onethread || !InSimulationMode() {
		return nil, nil
	}
	r := getg().simulationStreams()
	return &r.readVal, &r.readPos
}

func simulationNext(state *chacha8rand.State) uint64 {
	for {
		if x, ok := state.Next(); ok {
			return x
		}
		mp := acquirem()
		state.Refill()
		releasem(mp)
	}
}

var jeaRandCallGlobalCounter struct {
	lock mutex
	n    int
}

// randinit initializes the global random state.
// It must be called before any use of grand.
func randinit() {
	lock(&globalRand.lock)
	if globalRand.init {
		fatal("randinit twice")
	}

	seed := &globalRand.seed

	// GO_DSIM_SEED is a decimal seed stored
	// into the globalRand.seed in little endian order.
	// Non decimal-digit ASCII bytes are ignored.
	// Any seed larger than the max uint64 (1<<64 - 1)
	// will have digits discarded to avoid overflow
	// and wrap around.
	simseed := getEnvEarly("GO_DSIM_SEED=")
	if simseed != "" {
		simulationMode = true
		maps.SetSimulationMode()
		var n uint64
	parseSeed:
		for i := 0; i < len(simseed); i++ {
			ch := simseed[i]
			switch {
			case ch == '#' || ch == '/':
				break parseSeed // comments terminate
			case ch < '0' || ch > '9':
				continue
			}
			ch -= '0'
			// Check before multiplying. Leading zeros are valid and
			// a wrapped result can still be greater than n.
			if n > (^uint64(0)-uint64(ch))/10 {
				break parseSeed
			}
			n = n*10 + uint64(ch)
		}
		simulationModeSeed = n
		seedSimulationChoices(n)
		for i := range 8 {
			// little endian fill
			seed[i] = byte(n >> (i * 8))
		}
		//println("#goj simulationModeSeed from GO_DSIM_SEED=", simulationModeSeed)
		globalRand.state.Init(*seed)
		globalRand.init = true
		unlock(&globalRand.lock)
		return
	}

	if len(startupRand) >= 16 &&
		// Check that at least the first two words of startupRand weren't
		// cleared by any libc initialization.
		!allZero(startupRand[:8]) && !allZero(startupRand[8:16]) {
		for i, c := range startupRand {
			seed[i%len(seed)] ^= c
		}
	} else {
		if readRandom(seed[:]) != len(seed) || allZero(seed[:]) {
			// readRandom should never fail, but if it does we'd rather
			// not make Go binaries completely unusable, so make up
			// some random data based on the current time.
			readRandomFailed = true
			readTimeRandom(seed[:])
		}
	}
	globalRand.state.Init(*seed)
	clear(seed[:])

	if startupRand != nil {
		// Overwrite startupRand instead of clearing it, in case cgo programs
		// access it after we used it.
		for len(startupRand) > 0 {
			buf := make([]byte, 8)
			for {
				if x, ok := globalRand.state.Next(); ok {
					byteorder.BEPutUint64(buf, x)
					break
				}
				globalRand.state.Refill()
			}
			n := copy(startupRand, buf)
			startupRand = startupRand[n:]
		}
		startupRand = nil
	}

	globalRand.init = true
	unlock(&globalRand.lock)
}

// readTimeRandom stretches any entropy in the current time
// into entropy the length of r and XORs it into r.
// This is a fallback for when readRandom does not read
// the full requested amount.
// Whatever entropy r already contained is preserved.
func readTimeRandom(r []byte) {
	// Inspired by wyrand.
	// An earlier version of this code used getg().m.procid as well,
	// but note that this is called so early in startup that procid
	// is not initialized yet.
	v := uint64(nanotime())
	for len(r) > 0 {
		v ^= 0xa0761d6478bd642f
		v *= 0xe7037ed1a0b428db
		size := 8
		if len(r) < 8 {
			size = len(r)
		}
		for i := 0; i < size; i++ {
			r[i] ^= byte(v >> (8 * i))
		}
		r = r[size:]
		v = v>>32 | v<<32
	}
}

func allZero(b []byte) bool {
	var acc byte
	for _, x := range b {
		acc |= x
	}
	return acc == 0
}

// Used in internal/runtime/maps
// bootstrapRand returns a random uint64 from the global random generator.
//
//go:linknamestd bootstrapRand
func bootstrapRand() uint64 {
	lock(&globalRand.lock)
	if !globalRand.init {
		fatal("randinit missed")
	}
	for {
		if x, ok := globalRand.state.Next(); ok {
			unlock(&globalRand.lock)
			return x
		}
		globalRand.state.Refill()
	}
}

// cryptoRandRead supplies deterministic bytes from the shared simulation state.
// Holding the lock for the whole read also makes this safe for concurrent callers.
//
//go:linkname cryptoRandRead crypto/internal/rand.ReadSimulation
func cryptoRandRead(b []byte) bool {
	if !simulationMode {
		return false
	}
	lock(&globalRand.lock)
	for len(b) > 0 {
		x, ok := globalRand.state.Next()
		if !ok {
			globalRand.state.Refill()
			continue
		}
		n := min(len(b), 8)
		for i := 0; i < n; i++ {
			b[i] = byte(x >> (8 * i))
		}
		b = b[n:]
	}
	unlock(&globalRand.lock)
	return true
}

// bootstrapRandReseed reseeds the bootstrap random number generator,
// clearing from memory any trace of previously returned random numbers.
func bootstrapRandReseed() {
	lock(&globalRand.lock)
	if !globalRand.init {
		fatal("randinit missed")
	}
	globalRand.state.Reseed()
	unlock(&globalRand.lock)
}

// rand32 is uint32(rand()), called from compiler-generated code.
func rand32() uint32 {
	return uint32(rand())
}

func JeaRandCallCounter() (m int) {
	lock(&jeaRandCallGlobalCounter.lock)
	m = jeaRandCallGlobalCounter.n
	unlock(&jeaRandCallGlobalCounter.lock)
	return
}

// rand returns a random uint64 from the per-m chacha8 state.
// This is called from compiler-generated code.
//
// Do not change signature: used via linkname from other packages.
//
//go:linkname rand
func rand() uint64 {
	// Note: We avoid acquirem here so that in the fast path
	// there is just a getg, an inlined c.Next, and a return.
	// The performance difference on a 16-core AMD is
	// 3.7ns/call this way versus 4.3ns/call with acquirem (+16%).
	mp := getg().m

	//lock(&jeaRandCallGlobalCounter.lock)
	//m := jeaRandCallGlobalCounter.n + 1
	//jeaRandCallGlobalCounter.n = m
	//unlock(&jeaRandCallGlobalCounter.lock)
	// if m > 2000 {
	// 	println("at m == ", m)
	// 	m = 0
	// 	println("at m == ", 0/m) // panic and view stack
	// }

	c := &mp.chacha8
	// Keep the original per-M stream for unbubbled application code.
	if goexperiment.Onethread && InSimulationMode() {
		if r := getg().simulationStreams(); r != &applicationStreams {
			c = &r.other
		}
	}
	for {
		// Note: c.Next is marked nosplit,
		// so we don't need to use mp.locks
		// on the fast path, which is that the
		// first attempt succeeds.
		x, ok := c.Next()
		if ok {
			return x
		}
		mp.locks++ // hold m even though c.Refill may do stack split checks
		c.Refill()
		mp.locks--
	}
}

// Keep user-visible maphash seeds independent of lazy hash-trie
// initialization, NaN hashes, and rehashing during map growth.
//
//go:linkname maphashRand hash/maphash.runtime_rand
func maphashRand() uint64 {
	if !goexperiment.Onethread || !InSimulationMode() {
		return rand()
	}
	return simulationNext(&getg().simulationStreams().routing)
}

//go:linkname maps_traversalRand internal/runtime/maps.traversalRand
func maps_traversalRand() uint64 {
	return simulationNext(&getg().simulationStreams().traversal)
}

//go:linkname maps_inBubble internal/runtime/maps.inBubble
func maps_inBubble() bool { return getg().bubble != nil }

//go:linkname maps_rand internal/runtime/maps.rand
func maps_rand() uint64 {
	return rand()
}

// mrandinit initializes the random state of an m.
func mrandinit(mp *m) {
	var seed [4]uint64
	if simulationMode {
		seed[0] = simulationModeSeed
	} else {
		// Normal random initialization
		for i := range seed {
			seed[i] = bootstrapRand()
		}
	}
	bootstrapRandReseed() // erase key we just extracted
	mp.chacha8.Init64(seed)
	mp.cheaprand = uint32(rand())
	mp.cheaprand64 = rand()
}

// randn is like rand() % n but faster.
// Do not change signature: used via linkname from other packages.
//
//go:linkname randn
func randn(n uint32) uint32 {
	// See https://lemire.me/blog/2016/06/27/a-fast-alternative-to-the-modulo-reduction/
	return uint32((uint64(uint32(rand())) * uint64(n)) >> 32)
}

// cheaprand is a non-cryptographic-quality 32-bit random generator
// suitable for calling at very high frequency (such as during scheduling decisions)
// and at sensitive moments in the runtime (such as during stack unwinding).
// it is "cheap" in the sense of both expense and quality.
//
// cheaprand must not be exported to other packages:
// the rule is that other packages using runtime-provided
// randomness must always use rand.
//
// cheaprand should be an internal detail,
// but widely used packages access it using linkname.
// Notable members of the hall of shame include:
//   - github.com/bytedance/gopkg
//
// Do not remove or change the type signature.
// See go.dev/issue/67401.
//
//go:linkname cheaprand
func cheaprand() uint32 {
	// On one thread the per-M sampling state is already seeded. GC and
	// profiler draws must not advance rand(), used by compiler map seeds.
	if simulationMode && !goexperiment.Onethread {
		return uint32(rand())
	}
	mp := getg().m
	// Implement wyrand: https://github.com/wangyi-fudan/wyhash
	// Only the platform that supports 64-bit multiplication
	// natively should be allowed.
	if bits.UintSize == 64 {
		mp.cheaprand += 0x53c5ca59
		hi, lo := bits.Mul32(mp.cheaprand, mp.cheaprand^0x74743c1b)
		return hi ^ lo
	}

	// Implement xorshift64+: 2 32-bit xorshift sequences added together.
	// Shift triplet [17,7,16] was calculated as indicated in Marsaglia's
	// Xorshift paper: https://www.jstatsoft.org/article/view/v008i14/xorshift.pdf
	// This generator passes the SmallCrush suite, part of TestU01 framework:
	// http://simul.iro.umontreal.ca/testu01/tu01.html
	t := (*[2]uint32)(unsafe.Pointer(&mp.cheaprand64))
	s1, s0 := t[0], t[1]
	s1 ^= s1 << 17
	s1 = s1 ^ s0 ^ s1>>7 ^ s0>>16
	t[0], t[1] = s0, s1
	return s0 + s1
}

// cheaprand64 is a non-cryptographic-quality 63-bit random generator
// suitable for calling at very high frequency (such as during sampling decisions).
// it is "cheap" in the sense of both expense and quality.
//
// cheaprand64 must not be exported to other packages:
// the rule is that other packages using runtime-provided
// randomness must always use rand.
//
// cheaprand64 should be an internal detail,
// but widely used packages access it using linkname.
// Notable members of the hall of shame include:
//   - github.com/zhangyunhao116/fastrand
//
// Do not remove or change the type signature.
// See go.dev/issue/67401.
//
//go:linkname cheaprand64
func cheaprand64() int64 {
	return int64(cheaprandu64() & ^(uint64(1) << 63))
}

// cheaprandu64 is a non-cryptographic-quality 64-bit random generator
// suitable for calling at very high frequency (such as during sampling decisions).
// it is "cheap" in the sense of both expense and quality.
//
// cheaprandu64 must not be exported to other packages:
// the rule is that other packages using runtime-provided
// randomness must always use rand.
func cheaprandu64() uint64 {
	if simulationMode && !goexperiment.Onethread {
		return rand()
	}
	// Implement wyrand: https://github.com/wangyi-fudan/wyhash
	// Only the platform that bits.Mul64 can be lowered
	// by the compiler should be in this list.
	if goarch.IsAmd64|goarch.IsArm64|goarch.IsPpc64|
		goarch.IsPpc64le|goarch.IsMips64|goarch.IsMips64le|
		goarch.IsS390x|goarch.IsRiscv64|goarch.IsLoong64 == 1 {
		mp := getg().m
		// Implement wyrand: https://github.com/wangyi-fudan/wyhash
		mp.cheaprand64 += 0xa0761d6478bd642f
		hi, lo := bits.Mul64(mp.cheaprand64, mp.cheaprand64^0xe7037ed1a0b428db)
		return hi ^ lo
	}

	return uint64(cheaprand())<<32 | uint64(cheaprand())
}

// cheaprandn is like cheaprand() % n but faster.
//
// cheaprandn must not be exported to other packages:
// the rule is that other packages using runtime-provided
// randomness must always use randn.
//
// cheaprandn should be an internal detail,
// but widely used packages access it using linkname.
// Notable members of the hall of shame include:
//   - github.com/phuslu/log
//
// Do not remove or change the type signature.
// See go.dev/issue/67401.
//
//go:linkname cheaprandn
func cheaprandn(n uint32) uint32 {
	// See https://lemire.me/blog/2016/06/27/a-fast-alternative-to-the-modulo-reduction/
	return uint32((uint64(cheaprand()) * uint64(n)) >> 32)
}

// Too much legacy code has go:linkname references
// to runtime.fastrand and friends, so keep these around for now.
// Code should migrate to math/rand/v2.Uint64,
// which is just as fast, but that's only available in Go 1.22+.
// It would be reasonable to remove these in Go 1.24.
// Do not call these from package runtime.

//go:linkname legacy_fastrand runtime.fastrand
func legacy_fastrand() uint32 {
	return uint32(rand())
}

//go:linkname legacy_fastrandn runtime.fastrandn
func legacy_fastrandn(n uint32) uint32 {
	return randn(n)
}

//go:linkname legacy_fastrand64 runtime.fastrand64
func legacy_fastrand64() uint64 {
	return rand()
}

// ResetDsimSeed prepares to start a new
// deterministic simulation. It enables simulation map iteration and,
// under -onethread, restarts the scheduler fairness interval. It also:
//
// a) it re-seeds the pseudo random number
// generators on all M (threads) and globalRand
// using the supplied n uint64 as the seed;
//
// b) it sets GOMAXPROCS = 1 to aim for
// only a single thread for user goroutines;
//
// c) it sets debug.asyncpreemptoff=1 to
// disable sysmon pre-emption.
// This last is the same as setting the environment
// variable GODEBUG=asyncpreemptoff=1
func ResetDsimSeed(n uint64) {

	enteringSimulation := goexperiment.Onethread && !simulationMode
	stw := stopTheWorldGC(stwGOMAXPROCS) // A
	allocmLock.lock()                    // B
	acquirem()                           // C
	lock(&sched.lock)                    // D
	lock(&globalRand.lock)               // E

	simulationModeSeed = n
	seedSimulationChoices(n)
	simulationMode = true
	maps.SetSimulationMode()
	if goexperiment.Onethread {
		// findRunnable checks the global queue every tenth tick. Don't
		// let scheduling before the reset determine the next check.
		// The sole P has no sysmon tracking its tick in this mode.
		getg().m.p.ptr().schedtick = 0
		pontBudget = pontQuantum
		pontHandoffs = 0
	}

	var seed [32]byte
	for i := range 8 {
		// little endian fill
		seed[i] = byte(n >> (i * 8))
	}
	globalRand.seed = seed
	globalRand.state.Init(seed)
	r0, _ := globalRand.state.Next()

	// re-do what mrandinit() did above,
	// when it was called by mcommoninit() in proc.go.
	// Commented out because it is redundant now
	// with the allm for loop below:
	//mp := getg().m
	//mp.chacha8.Init(seed)
	//mp.cheaprand = uint32(r0)
	//mp.cheaprand64 = r0

	// all the other m too
	for mp := allm; mp != nil; mp = mp.alllink {
		mp.chacha8.Init(seed)
		mp.cheaprand = uint32(r0)
		mp.cheaprand64 = r0
	}

	// GOMAXPROCS=1 ; see debug.go:70
	newprocs = 1

	// no pre-emption.
	if debug.asyncpreemptoff != 1 {
		debug.asyncpreemptoff = 1
	}

	unlock(&globalRand.lock) // E
	unlock(&sched.lock)      // D
	releasem(getg().m)       // C
	allocmLock.unlock()      // B
	startTheWorldGC(stw)     // A
	if enteringSimulation {
		// Let the scavenger disarm any sleep timer from before the reset.
		scavenger.wake()
	}
}
