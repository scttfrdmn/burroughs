package interp

import (
	"fmt"
	"math"
	"runtime"
	"sync"
	"sync/atomic"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// pageSize is a wasm page: 64 KiB (`memory.ml:20`, `let page_size = 0x10000L`).
const pageSize = 0x10000

// maxPages32 is the page cap for an i32-addressed memory — `memory.ml:29`'s
// `valid_size`, which is `I64.le_u i 0xffffL` for I32AT and unconditionally true for I64AT.
//
// The bound is on *pages*, not bytes, and it is 0xffff rather than 0x10000: a 65536-page
// memory would be exactly 2^32 bytes, one past the largest i32 address. Reading it off the
// reference rather than deriving it from `math.MaxUint32/pageSize` because those differ by
// exactly this off-by-one and the derivation looks more principled than it is.
const maxPages32 = 0xffff

// trapOOB is the spec's out-of-bounds text (`eval.ml:30`, `Memory.Bounds`).
//
// One value rather than one per site, because the spec has one string: `assert_trap` matches
// it verbatim, and a second spelling would be the engine's testimony disagreeing with itself
// about the same event.
var trapOOB = &Trap{Reason: "out of bounds memory access"}

// memImage is one published state of a memory's contents — [decision 0058][0058]'s descriptor.
//
// **Immutable once published, and that is the whole mechanism.** The *contents* of the array are
// written all the time; the three words that name the array are written exactly once, before the
// descriptor is reachable, and never again. So a reader that holds a `*memImage` holds a pointer and
// a length that were published together, which is what makes it impossible to pair a new length with
// a stale pointer and index past the end of the old array.
//
// A struct rather than an `atomic.Pointer[[]byte]` because the type is where the immutability is
// stated: a reader of `atomic.Pointer[[]byte]` cannot tell from the type whether the header it is
// about to dereference is still being written.
//
// [0058]: ../../docs/decisions/0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md
type memImage struct {
	// bytes is the memory's contents. Its length is always a multiple of pageSize, and it is the
	// authority on the current size — the reference reads `size` back out of the array's dimension
	// (`memory.ml:47-50`) rather than keeping a counter, and a second place holding the same fact is
	// how the two drift.
	bytes []byte
}

// memory is one linear memory: a published image of its bytes and the type that bounds them.
//
// **A flat `[]byte` behind one atomic pointer**, which is `memory.ml`'s own shape for the array
// (`create` makes a zeroed Bigarray, `grow` allocates and blits) plus the one indirection
// [decision 0058][0058] pays for. What §1's workload wants — a Go guest that loads once and runs for
// hours — is a memory whose *steady state* is a single contiguous slice, which this is; the sentence
// here used to add *"with no indirection per access"* and that half is what 0058 falsifies, so it is
// removed rather than left for a reader to trust. The indirection's cost is not an estimate: it was
// pre-registered on #575 before the mechanism existed and measured on `internal/interp/membench`.
//
// **Growth moves the backing array for an unmarked memory and never for a marked one**, which is the
// question this comment used to defer to v1 — *"§4's boundary model and shared memories decide
// whether growth may move the backing array at all"* — and #556 is where v1 answered it. Recorded
// here because a deferral left standing after its subject is settled tells the next reader the tree
// is in a state it is not. It said *"unshared"* and *"shared"* until decision 0056 (#572) replaced the
// flag with the `noMove` mark below; the two coincide on every memory this engine can build today, and
// the sentence is written in the terms the code now uses rather than the terms that happen to agree
// with it. The reasons are on `allocate`, on `noMove`, and on `grow`.
//
// **Moving the array is now memory-safe for every memory, marked or not**, which is what 0058 buys
// and what `noMove` no longer has to buy: the mark's remaining job is *coherence*, not safety. See
// `grow`'s reallocating arm.
//
// [0058]: ../../docs/decisions/0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md
type memory struct {
	// img is the current published image. Read it once per operation and use the slice it names for
	// the whole of that operation — **two loads in one bounds-check-then-access pair is the defect
	// this field exists to prevent**, since the second load may name a different array than the one
	// the check approved.
	img atomic.Pointer[memImage]

	// limits is the **declared** type: what the module asked for, never what the memory currently is.
	// `grow` needs the max and the address width from it to decide whether a delta is legal, and
	// `newMemory` sizes the first image from `Min`.
	//
	// **Nothing writes it after construction, which is [#663]'s repair and [decision 0078][0078].**
	// `grow` used to end `m.limits.Min = newSize`, making the current size a fact stored twice — once
	// here and once as the published image's length — and that write was plain while its cross-thread
	// reader, import matching on another goroutine's `link`, held nothing. The repair is the deletion:
	// `typeOf` computes the current type from the image on demand, as the reference's `type_of` does,
	// so there is no second copy to keep current and no unsynchronised read of one. A reader who adds a
	// cached size back — under a lock, under an atomic, or as a third copy — is caught by
	// `TestImportMatchingDoesNotRaceAGrowingMemory` and its table twin, whose names are about the rule
	// rather than about the line this one was.
	//
	// **The citation was itself a repair, and it is kept because the trail is the point.** This
	// paragraph said *"filed with 0058's coherence residual, #586"*, which was not true of #586's body:
	// that issue is about a thread left on an abandoned array and says nothing about this field. A
	// tracking number that leads to an issue not about the subject still reads as tracked, which is the
	// only reason the wrong citation survived ADR 0073's own reading of #586.
	//
	// [#663]: https://github.com/scttfrdmn/burroughs/issues/663
	// [0078]: ../../docs/decisions/0078-the-sizes-second-copy-is-deleted-rather-than-locked-and-the-matchers-compute-the-current-type-on-demand-like-the-references-type-of.md
	limits binary.Limits

	// noMove records that this memory's backing array must never be replaced — decision 0056's
	// mark, and `grow`'s refusal arm is gated on it rather than on `limits.Shared`.
	//
	// **Set where the reservation happens.** `allocate` is the only site that reserves capacity,
	// so it is the site that sets this, and *reserved ⇒ marked* is an invariant of one function
	// rather than an agreement between two that can drift.
	//
	// **Why a mark and not the flag it replaces.** `limits.Shared` is not a sound answer to "can a
	// second thread reach this array": T-1's `Spawn` refuses an instance with no shared memory and
	// then runs the entry in the *same* instance, so a spawn-capable instance's **unshared** memories
	// are reachable from two threads too. The flag stays the producer's input at `allocate`; it stops
	// being the consumer's question. That reading is now load-bearing rather than anticipatory: spawn
	// has landed ([ADR 0068][0068]), so the two-thread instance is a state the engine reaches.
	//
	// **Never read racily, and now for one reason instead of two.** `allocate` is the *only* writer,
	// and it runs before the memory is reachable at all. This used to name `Spawn`'s walk as a second
	// writer, safe because it ran while exactly one thread existed; [ADR 0068][0068] deleted the walk,
	// so the "fact about the past" argument no longer rests on a spawn-time window at all. A flag
	// written before any second thread starts is what decision 0056 rejects option (C) for not being.
	noMove bool

	// mapped records that the backing array is a reservation (decision 0076) rather than Go heap, which is
	// what `grow`'s reslicing arm has to know on `windows`: there a reserved page faults until
	// `commitReservation` names it, so the grown range is committed before it is published
	// ([decision 0153][0153]). On every other port the commit is a constant `true` and this field is read by
	// nothing the compiler keeps.
	//
	// **Not `noMove`, which answers a different question.** A shared memory on the fallback is marked too,
	// and its capacity is a `make`'s, already committed and already zero. Written once, by `newMemory` from
	// `allocate`'s `mapped` return, before the memory is reachable, so it is never read racily, for `noMove`'s
	// reason.
	//
	// [0153]: ../../docs/decisions/0153-a-windows-memory-reserves-address-space-through-virtualalloc-and-commits-each-range-before-the-image-naming-it-is-published-because-a-reserved-page-faults-until-a-commit-names-it.md
	mapped bool

	// ws is every world whose index space holds this memory — one entry per instance that defines or
	// imports it, deduplicated by identity, and empty until an instance installs it.
	//
	// **This is the handle `grow`'s relocating arm needs and the reason it can have one at all**
	// ([ADR 0073][0073]): relocation is coherent exactly when no *other* agent holds the image being
	// abandoned, which is a question about a `world`'s callers, and a `memory` had no way to ask it.
	//
	// **A slice and not a `*world` plus a `manyWorlds` bool, because the board falsified the bool.** The
	// first draft kept one world and refused every relocation once a second instance appeared, on the
	// argument that answering for two worlds means holding two `world.mu`s and two concurrent grows could
	// take them in opposite orders. The premise about the locks was true; the premise about the *cost* was
	// asserted rather than measured, and it was wrong by 30 vectors — `memory_grow.wast` alone exports two
	// memories from one module and imports them into a second, so *the ordinary spec fixture for growing a
	// memory is the cross-instance case*. Refusing it turned 30 default-lane passes into fails. The
	// deadlock is closed by `relocMu` instead (see `relocate`), which is the smaller mechanism: one
	// process-wide mutex on an arm that is already O(size), rather than a total order over worlds that
	// somebody has to maintain.
	//
	// **Registered where reach is granted, not found by walking.** Every route to these bytes goes through
	// some instance's `mems` index space — `memoryFor` for instructions, `vecMemarg` for SIMD,
	// `hostMemory` for the boundary — so `build` attaches over the fully populated slice and an instance
	// created *later* that imports this memory attaches on its own pass. That is the inverse of ADR 0056's
	// walk, which traversed outward from a spawning instance to find memories and whose completeness
	// premise #575 falsified for exactly this reason: reachability grows after the walk has run. The event
	// that broke the walk is the event that maintains this.
	//
	// **Written under `growMu`, and read only there.** `attachWorld` takes it and `grow` already holds it,
	// so this field needs no atomic and appears on no access path: two goroutines instantiating modules
	// that import one memory is a real race on it, and the lock the grower already needs is the cheapest
	// place to settle it. Append-only — nothing ever un-installs a memory from an index space, and a
	// *missing* world is the unsafe answer, because its agents are the ones a relocation would strand.
	//
	// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
	ws []*world

	// growMu serialises `grow` against `grow`, which is decision 0061 and is what makes the length
	// change the single atomic read-modify-write the proposal's model calls for
	// (`relaxed.rst:246`).
	//
	// **A second lock rather than `waitMu`, because the two guard unrelated subjects and one of the
	// sections is O(memory size).** The reallocating arm of `grow` is a `make` plus a `copy` of the
	// whole memory; holding the futex queue's lock across that would block every
	// `memory.atomic.wait` and `memory.atomic.notify` on this memory for the duration of a
	// multi-megabyte blit, and those paths have nothing to do with growing.
	//
	// **There is no lock order to get wrong *among the two mutexes on this struct*, and that is a
	// property of the call graph rather than a rule anyone is keeping.** `grow` takes this and never
	// `waitMu`; `wait`, `notify` and `detach` take `waitMu` and never this. Neither section nests inside
	// the other, so no ordering exists to be violated between them — which is worth writing down because
	// a second mutex on one struct is exactly where such a rule usually has to appear.
	//
	// **A lock order does exist now, and it is `growMu` → `world.mu`.** This sentence said *"there is no
	// lock order to get wrong"* without the qualifier, and ADR 0073 falsified it: the relocating arm takes
	// the world's mutex inside this one, so the rule the paragraph above says nobody is keeping is now a
	// rule somebody is. It is one-directional by the call graph on the other side too — `spawn` calls
	// `hasSharedMemory` and `admit` without holding `w.mu` at the call site, and `Stop`, `Resume`,
	// `retire` and `beginHostCall` touch no memory at all — so no path runs `world.mu` → `growMu`. Stated
	// rather than left standing, because a comment asserting the absence of the constraint the code now
	// carries is the defect-stated-as-the-rule shape: review would confirm a nesting for a reason that
	// stopped holding.
	//
	// **An `RWMutex` and not a `Mutex`, which is ADR 0073's decision 6.** `Caller.Read` and `Caller.Write`
	// hold `RLock` across their image load and copy, because a **retained `Caller`** is an agent no
	// `world` count sees (`Caller`: *"Nothing here refuses a retained `Caller`"*) and the relocating arm
	// must exclude it some other way. Read-shared so two embedder accesses do not serialise on each other,
	// and taken at the boundary accessors and **not** inside `read`/`write`, whose other callers are
	// `memAccess`, the SIMD accessors and `atomicNotify` — the guest path 0073's option (C) exists to keep
	// free of an acquisition.
	growMu sync.RWMutex

	// waitMu guards `waiters`, and holding it across a compare-and-enqueue is what closes the futex
	// miss — decision 0060, and the argument is on `wait`. It adds no constraint on callers of this
	// struct: `img` above already contains an `atomic.Pointer`, so `copylocks` already forbade
	// copying a `memory` by value.
	waitMu sync.Mutex

	// waiters is the wait queue, keyed by **effective address** — one queue per address, not per
	// (address, width), because the proposal wakes the waiters *at an address* and the reference's
	// notify action carries an address and no type. A width-tagged key would decline to wake a
	// `wait32` from a `notify` at the same place, which is a correct program getting a wrong answer.
	//
	// **On `memory` and not on `memImage`, and keyed by an integer and not by a resolved pointer** —
	// both halves of decision 0060's first choice. `memImage` is what a relocating `grow` republishes
	// ([0058]), so a queue there would be abandoned with the array and its waiters orphaned (#586's
	// first half in a second place). And an integer key makes relocation *irrelevant* to a waiter
	// rather than excluded from it: a pointer key would be valid only because `allocate` reserves
	// shared memories, which holds only because `validate` rejects a shared memory with no maximum —
	// a soundness argument owned by another package, and bypassed entirely by a `memory` built as a
	// literal (grave #579's shape).
	//
	// `memory` is also the right identity for free: a shared memory spans instances (0052) and this
	// is the object they share, so two importers wait and notify on one queue without the queue
	// having to know that instances exist. Nil until the first waiter — a memory nobody waits on
	// pays one word, not a map.
	waiters map[uint64][]*waiter

	// grewInPlace, grewInPlaceOnASpawnedAgent and relocated count which of `grow`'s arms this memory's
	// successful grows took. They are contract §8 M-1's reading for its witness, W8 of the v0.24.0 plan
	// ([#1811](https://github.com/scttfrdmn/burroughs/issues/1811)), read through `Instance.MemoryGrowth`.
	//
	// Per memory and not package-level, as `growthRefusedPastReservation` is, because a witness asks about
	// one guest's memory, and a process-wide total also counts every test running beside it. Each is
	// written under `growMu`, and atomic only so that the accessor can read it without taking that lock.
	//
	// `grewInPlaceOnASpawnedAgent` is the subset of `grewInPlace` that a spawned agent made.
	//
	// `grewInPlaceBesideASibling` is the subset made while ADR 0073's predicate held: some other agent of one of
	// the memory's worlds was inside a call, so a relocating grow would have been refused. That is the grow M-1's
	// threaded case is about, whichever agent makes it. The witness read the spawned agent's count until grave
	// #1835, and CI read 0 of 12 there, because which agent calls `memory.grow` is the guest allocator's choice.
	grewInPlace, grewInPlaceOnASpawnedAgent, grewInPlaceBesideASibling, relocated atomic.Uint64

	// waitsWoken and waitsWokenOnTheHostAgent count the `memory.atomic.wait`s on this memory that a `notify` ended,
	// for §2 T-2's and T-3's witness (#1813). `countWoken` (futex.go) writes them, and `Instance.MemoryWaits`
	// reads them.
	waitsWoken, waitsWokenOnTheHostAgent atomic.Uint64

	// bind is a shared memory's binding for gate:compiler's tier (ADR 0207): the base and length compiled
	// code reads, which `grow` keeps current. It is made, under `growMu`, by the first compiled instance to
	// reach the memory, and read and written only under `growMu` after that. Zero-width in a default build
	// (tier_off.go), where `publish` is a no-op.
	bind memBinding
}

// newMemory allocates a memory at its declared minimum.
//
// It reports the reference's two *allocation* failures, and they are separate strings rather
// than one: `alloc` raises SizeOverflow when the minimum exceeds the address width's page cap
// and Type when the limits are inverted (`memory.ml:40-44`). Only the first is reachable here
// — inverted limits are #9's verdict, and this returns the layering debt for them rather than
// a trap, because "min > max" is a claim about the module.
func newMemory(m binary.Memory) (*memory, error) {
	lim := m.Limits
	if !validSize(lim, lim.Min) {
		// `memory size overflow` (eval.ml:31). A trap, not a verdict: the module said a
		// number the format allows and the address width does not.
		return nil, &Trap{Reason: "memory size overflow"}
	}
	if lim.HasMax && lim.Min > lim.Max {
		return nil, fmt.Errorf("%w: memory declares min %d above max %d",
			ErrEngineInvariant, lim.Min, lim.Max)
	}
	// The multiplication cannot overflow after validSize: an i32 memory is capped at 0xffff
	// pages and an i64 memory's min has already been bounded by what the host can allocate,
	// which is the OutOfMemory the reference also admits (`memory.ml:37`).
	n := lim.Min * pageSize
	if n > math.MaxInt {
		return nil, &Trap{Reason: "out of memory"}
	}
	bs, noMove, mapped, err := allocate(lim, n)
	if err != nil {
		return nil, err
	}
	if err := checkBaseAlignment(bs); err != nil {
		return nil, err
	}
	mem := &memory{limits: lim, noMove: noMove, mapped: mapped}
	if mapped {
		// **A mapping is not garbage, so something has to unmap it, and reachability is the only
		// lifetime that is already correct** (decision 0076, cited on `allocate` below).
		// `Instance.Close` cannot do it:
		// a memory may be imported into several instances and the closing one has no way to know it
		// is the last. When nothing can reach this `*memory`, nothing can reach the mapping either.
		//
		// The argument is the mapping at its full extent, which is what `Munmap` needs — it takes a
		// base and a length — and which holds no pointer back to `mem`, the condition `AddCleanup`
		// imposes. What makes this safe rather than a use-after-free with the GC's help is that no
		// exported method hands an embedder a slice aliasing this array:
		// `internal/interp/host.go:Caller.Read` copies. That property has a control rather than a
		// sentence, because it is what a future edit would break.
		runtime.AddCleanup(mem, releaseMapping, bs[:cap(bs):cap(bs)])
		// The gauge, beside the cleanup it is paired with: live up here, down in `releaseMapping`.
		noteReservation()
	}
	// The store is the publication, and it happens before the memory is reachable from anything.
	// `img` is therefore never nil for a memory this constructor returns, which is what lets `view`
	// dereference without a check — and a hand-assembled `&memory{}` would break that, which is
	// grave #163's reason for constructing through the real constructor in tests too.
	mem.img.Store(&memImage{bytes: bs})
	return mem, nil
}

// view is the memory's current contents: one atomic load of the published descriptor.
//
// **Call it once per operation and pass the slice down.** Every caller here binds the result to a
// local and does its bounds check and its access against that one slice, because two calls can return
// two different arrays and a check against the first authorises nothing about the second. That is not
// a style preference — it is the entire content of [decision 0058][0058], and
// `TestEveryOperationLoadsAPublishedImageAtMostOnce` is what keeps it true as arms are added — named
// for four subjects rather than one since decision 0065 gave `table` and both segment kinds the same
// mechanism and the same `view` selector, which is what let one control cover all four.
//
// [0058]: ../../docs/decisions/0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md
func (m *memory) view() []byte { return m.img.Load().bytes }

// allocate reserves the backing array: **address space through an anonymous mapping wherever the port
// and the host can serve one, and the Go allocator as the fallback** ([decision 0076][0076]).
//
// The mapping arm is the whole of contract §8 M-1 — *"address space reserved up front, commit on grow,
// no full-copy growth path"* — and it is the ordinary path rather than a special case: every memory with
// room to grow into gets one, shared or not, because M-1 does not distinguish them.
// `internal/interp/reserve.go:reservationFor` is the size rule,
// `internal/interp/reserve.go:reserveMapping` the primitive, and the `mapped` return says which arm ran,
// because `newMemory` owes a mapping a `runtime.AddCleanup` and owes an allocator array nothing.
//
// **Everything below this line describes the fallback**, kept in full rather than trimmed: it is the
// live path on the ports with no primitive (`plan9` and the wasm ports) and on any host that refuses a
// mapping, and it carries two measured
// results — #556's safety argument and ADR 0051's fired rollback — that deleting the prose would delete.
// This paragraph read *"and for a **shared** memory it reserves the declared maximum as capacity so that
// `grow` never has to move the array (#556)"* until 0076, which was true of the whole function and is now
// true of one of its two arms.
//
// The array moving is not a performance question, it is a memory-safety one. A slice header is
// three words and `grow` writes all three; a concurrent reader can observe the new length paired
// with the stale pointer and index past the end of the old array. The spec is explicit that a wasm
// data race is *not* undefined behaviour (`relaxed.rst:248`), so an engine that turns a permitted
// guest race into a Go out-of-bounds read has strengthened the guest's crime into its own. And
// under ADR 0051 the atomics hold a pointer into this array for the duration of an access, which an
// array that can be replaced underneath them makes meaningless — an atomic operation on a
// reallocatable array is not an atomic operation. That is why this is #542's floor rather than an
// arm beside it.
//
// **Reserving is available because the validator already guarantees the max exists.**
// `internal/validate/module.go:checkMemoryType` refuses a shared memory that declares no maximum
// (`ErrSharedMemoryNoMax`), which is the threads proposal's own requirement, so `lim.Max` is always
// known on the branch that needs it. Cited by symbol rather than by line per ADR 0047, so that
// `TestSymbolCitationsResolveToADeclaration` checks it and an insertion above it cannot re-point it.
//
// The branch on `Shared` is stated rather than hidden: §0's performance partisanship says leave an
// unshared memory's allocate-and-blit alone rather than reserve address space for a guarantee it does
// not need.
//
// **That reason is cost, and 0076 removed the cost rather than answering the argument.** The branch
// survives here because on this arm `make` still *commits* what it reserves, so reserving for an unshared
// memory really would charge it for a guarantee it does not need. On the mapping arm there is nothing to
// charge, so there is no branch: `reservationFor` never reads `lim.Shared`.
//
// **The reason used to be "an unshared memory has no second observer by construction", and spawn
// falsified it.** T-1's `Spawn` refuses an instance with no shared memory and then runs the entry in
// the *same* instance, so a spawn-capable instance's **unshared** memories are reachable from two
// threads — which is why `limits.Shared` was never a sound gate for anything downstream, and why ADR
// 0056 (#572) moved `grow`'s refusal onto the `noMove` mark this function returns. That is not what
// makes the branch sound now.
//
// **What makes it sound is [ADR 0058][0058]'s publication, not a reachability claim at all.** `img` is
// an `atomic.Pointer[memImage]`, so replacing a backing array is memory-safe for *every* memory, marked
// or not: a concurrent reader either sees the whole old image or the whole new one, never a fresh length
// against a stale pointer (#556). So an unreserved memory relocating under a second thread is no longer
// a safety question, and the reservation is a pure optimisation — which is the form §0 lets this
// function decide on its own. What remains is coherence: writes made through the older image are lost,
// which the spec permits for plain accesses on a non-shared memory and does not describe for atomics.
// That was filed as **#586** and read *"needing §4 (#10) to speak"*; [ADR 0073][0073] closed it without §4
// speaking, because the question turned out to have an empty answer set rather than a clause — an agent
// that cannot read its own store back is outside every memory model. `grow`'s relocating arm now refuses
// while any agent other than the grower could hold the image, so *"the reservation is a pure
// optimisation"* stands and the coherence residual it names does not.
//
// The census that keeps the *authorisation* honest is
// `internal/testenv/observer_test.go:TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`: every `go`
// in engine code must be at a site a decision names, module-wide. What it cannot see is an embedder
// calling `Invoke` on one instance from two goroutines — which used to be *"documented neither way"* and
// is now ADR 0073's central population: two callers on `in.host` are two agents, and `soleAgentLocked`
// counts them.
//
// **The reservation is capped, because reserving `max` outright was pre-registered and measured too
// expensive.** ADR 0051 forecast under 1 ms for the largest declaration the address width allows and
// stated the rollback in advance; the measurement came back at 4.3 ms best and **855 ms worst** for
// `(memory 1 65535 shared)`, three orders over, so the rollback fired. `sharedReservePages` is that
// cap. What is *not* the registered rollback is what happens above it — see `grow`.
//
// **And that measurement's diagnosis is what licensed 0076**, so the cap is not merely inherited here.
// The 855 ms is `needzero`: `make` hands back a fresh arena span already zero and clears a recycled one
// first, which means a capacity is committed and may be memset. That is a guarantee the language makes
// about `make` and not a cost to tune away, so the cap is right for *this* arm and the mapping arm exists
// because no cap can make this one conformant.
//
// [0058]: ../../docs/decisions/0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md
// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
// [0076]: ../../docs/decisions/0076-a-memory-reserves-address-space-through-an-anonymous-mapping-and-the-go-allocator-becomes-the-fallback-rather-than-the-mechanism.md
func allocate(lim binary.Limits, n uint64) (bs []byte, noMove, mapped bool, err error) {
	if reserve := reservationFor(lim, n); reserve == 0 {
		// Rule 3: nothing was asked for, so `reservationUnavailable` must not move — see its
		// doc comment for why the two populations are two counters.
		reservationDeclined.Add(1)
	} else {
		// The `math.MaxInt` bound is where the 32-bit ports drop out, and it is arithmetic rather
		// than a build tag: `linux/386` and `linux/arm` compile `reserveMapping` and cannot hold a
		// 4 GiB reservation in a 32-bit address space. Skipping the call is not a failure to count —
		// the memory took the fallback, which is what `reservationUnavailable` records.
		if reserve <= math.MaxInt {
			if full, ok := reserveMapping(int(reserve)); ok {
				// **The minimum is committed before anything can see it** (decision 0153). On
				// `windows` a reserved page faults until a commit names it, and `newMemory` publishes
				// this slice's length the moment this returns, so the commit has to come first. On
				// every other port `commitReservation` is a constant `true` and this `if` folds away.
				//
				// NEUTER, run on the Windows lane (run 47292679837, windows-latest): return
				// `full[:n:reserve]` without this commit, and TestAReservationsMinimumIsCommittedAtAllocate
				// fails with `the child died with an access violation (0xC0000005) at step "read the
				// minimum's first byte"`.
				if commitReservation(full, 0, n) {
					// Length is the guest's current size and capacity is the reservation, which
					// is exactly the shape `grow`'s reslicing arm already expects. `noMove` is
					// set because the array must not be replaced: `releaseMapping` unmaps this
					// base, and 0073's refusal is what keeps a relocation from orphaning it.
					return full[:n:reserve], true, true, nil
				}
				// The host reserved the address space and would not make the minimum real. The
				// reservation is released here rather than by `releaseMapping`, because no
				// cleanup or gauge was ever attached to it, and the memory takes the fallback
				// like any other refused reservation.
				reservationCommitRefused.Add(1)
				if err := unmapReservation(full); err != nil {
					reservationReleaseFailed.Add(1)
				}
			}
		}
		reservationUnavailable.Add(1)
	}
	if !lim.Shared || !lim.HasMax {
		return make([]byte, n), false, false, nil
	}
	reserve := min(lim.Max, sharedReservePages) * pageSize
	if reserve < n {
		// A declared minimum above the cap is allocated in full and simply cannot grow.
		// `grow` reports that as the spec's -1 rather than pretending otherwise.
		reserve = n
	}
	if reserve > math.MaxInt {
		// The reservation itself is what cannot be served. Reported as the same
		// out-of-memory trap the minimum would have raised, because from the module's
		// side that is what happened.
		return nil, false, false, &Trap{Reason: "out of memory"}
	}
	// **Decision 0056's condition 1 is this `min` and nothing more, which is worth stating
	// because it looks like it needs code.** Where the declared max is at or below the cap the
	// reservation *is* the max, so arm 1 covers every legal growth and the engine limit can never
	// bite: `grow` refuses above `limits.Max` on the module's own declaration, one check earlier.
	// The refusal therefore reaches only a memory whose max exceeds the cap, and that is now the whole
	// population rather than the first half of one. This used to add *"or, once #554's walk marks
	// memories that never declared one, a memory with no max at all"*; [ADR 0068][0068] deleted the
	// walk, so no memory without a declared max is ever marked and the second arm has no members.
	return make([]byte, n, reserve), true, false, nil
}

// growthRefusedPastReservation counts decision 0056's condition 2: the named engine limit, kept
// apart from every other reason a grow can fail.
//
// **Why a counter and not a distinct return value.** `memory.grow` does not trap and does not carry
// a reason — it reports failure as `-1` in its result (`memory.ml:60-67`), and inventing a second
// guest-visible answer would be a wrong verdict borrowed from the wrong channel. So the record the
// condition asks for is the engine's, not the guest's: this is incremented on exactly one arm, which
// makes an engine-limit refusal distinguishable from an out-of-memory or over-the-declared-max
// refusal by something an instrument can read. Testing that the two are distinguishable is what
// `TestTheEngineLimitRefusalIsDistinguishableFromEveryOtherRefusal` does with it.
//
// **The excluded programs, stated because the limit changes which programs run.** Decision 0076 changed
// this set on both sides, so it is stated as two populations rather than one:
//
//   - **On the fallback path** — `plan9`, the wasm ports and any host that refuses a mapping — a memory carrying
//     `noMove` whose declared max exceeds `sharedReservePages` cannot grow past that cap. That is a shared
//     memory declaring more than 128 pages, and nothing in either corpus reaches it, since no vector grows
//     a shared memory at all. This was the *whole* set before 0076.
//   - **On the mapping path** it is one program shape and a new one: a **memory64 that declares no
//     maximum**, which `internal/interp/reserve.go:reservationFor` rule 2 reserves to `maxPages32` because
//     the address type names no ceiling for it. Such a memory is refused past just under 4 GiB where it
//     would previously have relocated and copied. A memory with a declared max is refused *never* on this
//     path — the reservation is the max, and `grow` refuses past `limits.Max` a check earlier — and an i32
//     memory with no max is refused never either, since `maxPages32` is its own ceiling. Nothing in either
//     corpus declares a memory64 at all.
//
// **So this counter's population shrank rather than grew, and it is unreachable rather than repealed.** A
// memory reserved to its declared max never reaches the arm that increments this. That is not a reason to
// delete the counter: the fallback path reaches it, and a limit nothing currently hits is exactly the limit
// a board needs to be able to report.
//
// **The population did not widen when spawn landed, and it would have.** This used to read *"with #554
// it is also every memory in an instance that has spawned, including the unshared ones"* — which was
// true of ADR 0056's walk, since the walk reserved through `allocate` and every reservation is capped
// here. [ADR 0068][0068] deleted the walk on exactly that finding: keeping it would have narrowed which
// programs run, capping *unshared* memories in a spawned instance at 8 MiB of growth, in exchange for a
// coherence guarantee #575 proved the walk cannot deliver. So the excluded set is the same set it was
// before spawn existed.
//
// [0068]: ../../docs/decisions/0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md
var growthRefusedPastReservation atomic.Uint64

// growthRefusedWithASiblingAgent counts ADR 0073's refusal: a relocation declined because some agent
// other than the grower could be holding the image it would abandon.
//
// **A second counter rather than a wider meaning for the first**, on `growthRefusedPastReservation`'s own
// argument. The two answer different questions — *"this memory is past its reservation"* and *"this memory
// has company"* — and one counter over both would make the board unable to say which engine limit a guest
// hit, which is the whole reason the first one exists rather than an anonymous `-1`.
//
// **The excluded programs, stated because the limit changes which programs run.** A program with two agents
// on one instance cannot grow an *unreserved* memory past its allocated capacity: the grow returns `-1`
// where it succeeds in a single-agent program. Reserved memories are unaffected (they never reach the
// relocating arm), the reslicing arm is unaffected (the array does not move, so a stale descriptor names the
// same bytes), and a memory whose allocator rounded its size class up grows into that slack first. The
// refusal covers the whole window in which a sibling agent is inside `Invoke` rather than the instant it
// touches memory, because the engine cannot tell those apart at grow time without putting a reader
// indicator on every guest access — 0073's option (C), rejected on cost.
//
// No vector in either corpus reaches this arm — none spawns, and none grows past its capacity with a second
// agent live — so the witnesses are unit ones, in a pair: the refusal *and* a sole-agent grow that still
// relocates and succeeds, because a fix that refused everything would satisfy "no lost write" vacuously.
//
// **The pair is the whole guard, and the first draft of this comment shows why it has to be.** It said
// *"nothing in either corpus reaches this arm"* — one clause wider than the sentence above, covering the
// refusal's *cost* as well as its trigger, and it was asserted from reading the fixtures rather than from a
// board. The cost arm was reached 30 times: the draft also refused every memory held in two index spaces,
// and `memory_grow.wast` is exactly that shape. *An unmeasured stability claim is not a protection* — the
// over-refusal has a level, and only the board could name it. See `ws` for the mechanism that replaced it.
//
// **Decision 0076 emptied this arm on the mapping path, and the sentence above is why that is not a
// deletion.** The refusal only fires where a grow would *relocate*, and a memory reserved to its ceiling
// never relocates — so on `unix` or `windows` with a mapping available, ADR 0073's refusal for memories has no
// population. It keeps the whole of its mechanism and both of its witnesses because the fallback path
// reaches it, and because the analogous refusal for *tables* (ADR 0075) is not affected by 0076 at all: a
// table slot is a `ref` and a mapping is `[]byte`.
var growthRefusedWithASiblingAgent atomic.Uint64

// attachWorld records that `w`'s instance holds this memory in its index space — ADR 0073's registration,
// called from `build` over the fully populated `mems` slice.
//
// **Idempotent for one world, and that is a real case rather than defensiveness.** A module may import the
// same memory twice, which fills two slots with one `*memory`; a second entry for the same world would make
// `relocate` take that world's mutex twice and deadlock on the second. The identity test is what
// distinguishes *two slots* from *two instances*, and it is a linear scan because the slice is one entry
// long for every module in either corpus and two for the longest import chain in `linking.wast`.
//
// **Under `growMu`, so two concurrent instantiations of importers cannot both miss the other's entry.** The
// lock is the one the only reader already holds, which is why this field needs no atomic — see the field's
// comment for why the read side is off every access path.
func (m *memory) attachWorld(w *world) {
	m.growMu.Lock()
	defer m.growMu.Unlock()
	for _, have := range m.ws {
		if have == w {
			return // the same instance naming this memory at a second index
		}
	}
	m.ws = append(m.ws, w)
}

// sharedReservePages caps how much capacity a shared memory reserves at instantiation, in pages, **on
// the Go allocator's path** — which decision 0076 made `allocate`'s fallback rather than its mechanism.
// Where a mapping is available the reservation is `internal/interp/reserve.go:reservationFor`'s and this
// number is not consulted at all.
//
// **It survives the demotion because the table below is the reason 0076 exists.** Deleting the cap would
// delete a measured result: this is what asking the Go allocator to reserve costs, and it is the control
// arm every figure in 0076 is compared against. The population it now bounds is `plan9`, the wasm ports and
// any host that refuses a mapping — and `windows` until decision 0153 gave it a reservation, where a threaded
// Go guest reached this cap (#1165).
//
// **The value comes from the measurement that falsified ADR 0051's forecast, not from taste.** Best
// and worst of five `newMemory` calls per size, this host:
//
//	max pages   size     best        worst
//	       64   4 MiB     45.1 µs    474.7 µs
//	      128   8 MiB     12.2 µs    618.6 µs
//	      256  16 MiB     11.8 µs      1.161 ms
//	      512  32 MiB    334.5 µs      2.673 ms
//	     1024  64 MiB    367.9 µs     26.050 ms
//	    65535   4 GiB      4.288 ms  855.438 ms
//
// The spread is the allocator's `needzero`: a fresh arena span is already zero and costs nothing to
// hand out, where a span the allocator has recycled is cleared first — and a 4 GiB memclr is not a
// millisecond. So 128 is the largest size whose *worst* case clears the 1 ms bar the forecast set,
// and taking the worst column rather than the best is the point: the best case is the one a
// benchmark loop and a fresh process both see, and the worst is the one a long-running host hits.
//
// **A package-level var rather than a field, and that is a deliberate non-decision.** Making this
// configurable through the public API is API-surface design, which §0 makes partisan and which is
// therefore Scott's and chat-Claude's rather than this slice's. A var is settable from inside the
// package, which is all any test here needs, and it does not commit the boundary to a shape.
//
// The number limits which programs run — a shared memory declaring a larger max cannot grow past
// this — so it is flagged for review rather than merely recorded. Nothing observable in this tree
// depends on it: no vector grows a shared memory. This read *"nothing … depends on it **yet** … and no
// threaded guest can run at all until T-1 lands"*, which was a claim about the future that ADR 0068's
// spawn has since falsified — a threaded guest runs now — while leaving the present-tense half true. The
// clause is repaired rather than annotated, because a sentence that dates itself to an event that has
// happened tells the next reader the tree is in a state it is not. What decides the number now is 0076's
// arm E, and on the mapping path nothing decides it at all.
var sharedReservePages uint64 = 128

// checkBaseAlignment asserts the premise ADR 0051's atomics rest on: the backing array's base is
// 8-byte aligned in the host's address space.
//
// **It has a second dependent since #557, and that one is a conformance requirement rather than a
// mechanism choice.** ADR 0053 tests tear-freedom eligibility on a slice's own host address
// (`wordAligned`) instead of plumbing the guest effective address to the access site, and the two
// questions coincide *only* because of this assertion: with the base 8-aligned, `&m.view()[ea]` is
// aligned exactly when `ea mod width` is zero, which is the proposal's own condition
// (`runtime.rst:742-746`). So a platform where this failed would not merely lose the atomics — it
// would make the plain-access predicate answer a different question than the one it is documented to
// answer. Both dependents fail the same safe way: one loud refusal at construction, never a silent
// tear.
//
// The threads proposal guarantees an atomic access is naturally aligned *relative to the memory's
// base* (`relaxed.rst:242`), which the interpreter already traps on. `sync/atomic` needs absolute
// alignment, and **Go does document it — in a bug note, which is the whole of why this assertion is
// cheap insurance rather than the thing holding the premise up.** `sync/atomic`'s `BUG(rsc)` block:
// *"The first word in an allocated struct, array, or slice … can be relied upon to be 64-bit
// aligned."* That is this premise, for a slice, at the width wanted. What the Go **specification**
// promises is nothing of the kind — its size-and-alignment section is about `unsafe.Alignof` of
// *types*, not about an allocation's absolute address — so the guarantee exists outside the normative
// document, and one comparison per memory is the cheapest honest response to that gap. Measured
// across 800 allocations from 64 KiB to 16 MiB the base was 8-byte aligned every time, which is not
// the reason it holds: *a measurement is not a guarantee*, and here it is not even the available one.
//
// **The sentence this replaces said Go documents no alignment at all. It was false, and #585 was
// filed on it.** That issue read this function's single caller as a soundness hole: `grow`'s
// reallocating arm publishes a fresh `make([]byte, n)` without calling this, so a grown memory could
// hold an array the constructor would have refused. The narrower truth is that **both allocation
// sites rest on the same documented guarantee**, so the second one is missing a *redundant*
// assertion rather than a necessary one, and no refusal channel for `grow` — and therefore no second
// engine limit — is needed for it. What stands from #585 is a lesson about this comment's own shape
// rather than about the code: it stated coverage in the **constructor's** terms, which reads as a
// guarantee about the type, and one `grep` for this function's callers falsifies it. The coverage is
// now an oracle instead of a sentence — `TestWordAlignedAnswersTheProposalsGuestSpaceCondition` at
// this site and `TestAGrownMemorysPublishedImageIsWordAlignedToo` at the other.
//
// `-race` checks the same premise far more thoroughly, at every access, because it enables
// `checkptr` and every `unsafe.Pointer` conversion in `atomic.go` is instrumented with
// `runtime.checkptrAlignment`. This assertion earns its place by holding in non-race builds too.
//
// **A zero-length memory is legal** — `(memory 0)` appears in `align.wast:3` — so the slice may
// have no first element to take the address of, and there is nothing to check: no access into a
// zero-length memory is in bounds.
func checkBaseAlignment(bs []byte) error {
	if len(bs) == 0 {
		return nil
	}
	if base := uintptr(unsafe.Pointer(&bs[0])); base%8 != 0 {
		return fmt.Errorf("%w: linear memory base %#x is not 8-byte aligned, so the atomics in "+
			"atomic.go cannot use sync/atomic on it (ADR 0051)", ErrUnsupportedOp, base)
	}
	return nil
}

// validSize is `memory.ml:27`'s `valid_size`: an i32-addressed memory is capped at 0xffff
// pages, an i64-addressed one is not capped here at all.
//
// The i64 arm returning true unconditionally is the reference's, not an omission — a memory64's
// size is bounded by the host's allocator rather than by the address type, which is why
// newMemory checks MaxInt separately.
func validSize(lim binary.Limits, pages uint64) bool {
	if lim.Addr64 {
		return true
	}
	return pages <= maxPages32
}

// size is the memory's size in pages, read from the backing slice rather than from a counter
// (`memory.ml:47-50`).
func (m *memory) size() uint64 { return uint64(len(m.view())) / pageSize }

// typeOf is `instance.ml:76`'s `type_of` for a memory: the declared type with the minimum replaced
// by the size the memory *currently* has, which is what import matching must compare against
// (`imports4.wast:19-37`: "imported memory limits should match, because external memory size is 2
// now").
//
// **It computes rather than reads, and that is [decision 0078][0078] — the repair for
// [#663](https://github.com/scttfrdmn/burroughs/issues/663).** `grow` used to keep `limits.Min`
// equal to the current size with a plain write, which made the size a fact stored twice and gave
// import matching — running on another goroutine's `link`, holding nothing — an unsynchronised read
// of it. The repair is the deletion rather than a lock over the copy, because the published image's
// length is already the authority and a lock would only make two writers agree about a duplicate.
// The reference has no copy to keep current: `type_of` builds the type from the instance on demand,
// which is what this does.
//
// The maximum and the address type are **not** recomputed, because neither moves when a memory
// grows — `matchLimits`' `HasMax`/`Max` terms are about the declaration and stay declared.
//
// [0078]: ../../docs/decisions/0078-the-sizes-second-copy-is-deleted-rather-than-locked-and-the-matchers-compute-the-current-type-on-demand-like-the-references-type-of.md
func (m *memory) typeOf() binary.Limits {
	lim := m.limits
	lim.Min = m.size()
	return lim
}

// effectiveAddress is `memory.ml:96`'s `effective_address`: the 64-bit sum of the dynamic index
// and the static offset, trapping when it wraps.
//
// **The index arrives already zero-extended, and that is the whole width story.**
// `value.ml:292` maps an i32 operand through `extend_i32_u` before this is reached, so both
// address widths compute here in 64 bits and the only overflow that matters is the 64-bit one.
// An earlier draft of this engine's design branched on the address type here; the reference
// makes no such distinction, and inventing one would be an accept-direction defect — a wrapped
// i32 address that the reference traps on would instead read some other byte.
func effectiveAddress(idx, offset uint64) (uint64, error) {
	ea := idx + offset
	if ea < idx { // unsigned wrap, `I64.lt_u ea a`
		return 0, trapOOB
	}
	return ea, nil
}

// outOfBounds is `eval.ml:159`'s `oob i n j` — `lt_u (add i n) i || gt_u (add i n) j` — the
// bounds predicate the bulk operations share with each other and with `table.blit`.
//
// Two tests, and the first is not decoration: `i + n` can wrap when both are near 2^64, and
// without the wrap check a wrapped end lands below `j` and admits exactly the access this
// refuses. `read`/`write` express the same bound in the subtraction form (`i > j - n`) because
// they have a `len` in hand and it cannot overflow there; here the reference's form is
// transcribed directly, since these arms' `n` is an *operand* rather than an instruction width.
//
// **A zero-length run at exactly `j` is in bounds and one byte past it is not**, which is the
// whole reason the bulk arms cannot open with an `if n == 0 { return nil }` fast path: the
// reference tests `oob` *before* its `n = 0` exit (`eval.ml:549`, `:567`, `:395`), and
// `bulk.wast` says so in its own words — `:49` "Succeed when writing 0 bytes at the end of the
// region" against `:52` "Writing 0 bytes outside the memory traps". That is the early-return
// grave's shape (#41): a fast path that skips the check it was placed in front of.
func outOfBounds(i, n, j uint64) bool {
	end := i + n
	return end < i || end > j
}

// read returns n bytes at the effective address, or traps.
//
// The bound check is against the *end* of the access and is written so it cannot itself
// overflow: `ea > len - n` rather than `ea + n > len`, since the latter wraps for an ea near
// 2^64 and would admit exactly the accesses this is here to refuse.
func (m *memory) read(idx, offset, n uint64) ([]byte, error) {
	ea, err := effectiveAddress(idx, offset)
	if err != nil {
		return nil, err
	}
	// One load, then both the check and the slice against it (decision 0058).
	bs := m.view()
	if n > uint64(len(bs)) || ea > uint64(len(bs))-n {
		return nil, trapOOB
	}
	return bs[ea : ea+n], nil
}

// write copies bs to the effective address, or traps.
//
// **Nothing is written when the access is out of bounds**, and that is a real property rather
// than a consequence of the loop's shape: `memory.ml:87`'s `store_bytes` counts *downward*
// specifically so the highest address is touched first and a partial store cannot be observed.
// Checking the whole extent up front gets the same guarantee without depending on iteration
// order, which is the property `memory_trap.wast` asserts by reading the memory back after a
// failed store.
//
// **The `copy` is plain, and its SIMD callers are why that is worth saying here (#627).** ADR 0054's
// atomicity lives at the typed-word sites in `memAccess`, not on this function, so every caller of `write`
// stores without synchronisation at every alignment — including `vecStore` and the lane stores in
// `simd.go`, which reach it on a default-on gate. `execMemoryFill`'s comment carries the finding and the
// coupling to #10's B-MM-2 carrier; this note exists so a reader arriving from the SIMD side does not infer
// coverage from 0054's title.
//
// **That is now a decision rather than a finding, and the region has a checked extent.**
// [ADR 0064][0064] keeps this path plain, and the reason it could be kept plain rather than repaired is
// that the region is *enumerable*: this function and its callers are rows in `guestMemoryRegimes`, which
// `TestNoGuestMemoryAccessSiteJoinsWithoutAClassification` asserts against the AST. A new caller of `write`
// fails that control until someone classifies it — which is how the seventh site, `runData`, stopped being
// a site nobody had counted.
//
// **The SIMD stores no longer reach it** ([ADR 0112][0112], #1167). They go through `memory.writeEdges`, which
// writes an access's partial edge words atomically, and the paragraph above names them as they were. Its callers
// now are `runData` and the embedder's accessors.
//
// [0064]: ../../docs/decisions/0064-the-bulk-and-simd-region-stays-plain-and-is-confined-by-an-enumeration-a-control-asserts-because-the-guest-model-permits-the-tear.md
// [0112]: ../../docs/decisions/0112-a-bulk-or-simd-extent-touches-its-partial-edge-words-atomically-and-its-whole-words-plainly-because-only-an-edge-word-can-be-shared-with-a-disjoint-neighbour.md
func (m *memory) write(idx, offset uint64, bs []byte) error {
	ea, err := effectiveAddress(idx, offset)
	if err != nil {
		return err
	}
	n := uint64(len(bs))
	dst := m.view()
	if n > uint64(len(dst)) || ea > uint64(len(dst))-n {
		return trapOOB
	}
	copy(dst[ea:], bs)
	return nil
}

// writeNum stores width bytes of v at the effective address, or traps.
//
// **The value-taking twin of `write`, and the reason it exists is conformance and nothing else.**
// `write` receives a rendered `[]byte` and `copy`s it, and a `memmove`'s granularity is not a
// guest-visible guarantee — so an aligned `i32.store`, which the threads proposal marks `NOTEARS`,
// could observably decompose. Here an aligned access is one typed host-word store (ADR 0053, #557).
// The unaligned path may tear, and since ADR 0111 (#982) it writes through its containing words' atomics
// rather than a plain byte loop, so it cannot race a neighbouring aligned access on the host.
//
// **It is not here for an allocation, and that is a correction rather than a scruple.** ADR 0053
// forecast that deleting `storeBytes`' 4-byte `make` per store would be the larger of two speedups.
// It was no speedup at all: `storeBytes` inlined into this call site, the `make` was reported *does
// not escape*, and restoring the whole pre-change path measured **zero** heap allocations per store.
// A control written to witness the deletion could not be made to fail and was deleted as stillborn;
// the ADR records the withdrawal, which happened before any benchmark existed. `storeBytes` itself is
// still gone, on the conformance argument alone — a whole-word write needs nothing rendered, the
// fallback writes into the memory directly, and that removed its only caller. Nothing else in the tree
// wanted bytes from a slot (`simd.go` has its own `encode` and `laneBytes`), so it was deleted rather
// than left for `deadcode` to find.
//
// **Truncation is the spec's, and this is where it now lives**: `i32.store8` writes the low byte and
// discards the rest, with no range check, because a store is not a conversion. Both paths truncate —
// `atomicStoreWord` by converting to the width's type, the fallback by shifting — which is a partition a
// falsification has to cross twice, and `TestStoreTruncatesAndIsLittleEndian`'s note says so.
//
// **The out-of-bounds property is `write`'s and is preserved for the same reason**: the whole extent is
// checked before anything is touched, so a trapping store leaves the memory unchanged whichever path
// would have run — which is what `memory_trap.wast` asserts by reading the memory back.
func (m *memory) writeNum(idx, offset, width, v uint64) error {
	ea, err := effectiveAddress(idx, offset)
	if err != nil {
		return err
	}
	bs := m.view()
	if width > uint64(len(bs)) || ea > uint64(len(bs))-width {
		return trapOOB
	}
	dst := bs[ea : ea+width]
	// The aligned arm is atomic (ADR 0054) — see the twin comment in `memAccess`'s load tail for why
	// this is a Go-memory-model requirement rather than a tearing one, and why widths 1 and 2 fall
	// through to `atomicCell`. `cell` re-derives `ea` from `idx`/`offset`, which is the ≈5–8pp the
	// measurement isolated and the reason widths 4 and 8 do not go through it.
	if wordAligned(dst, width) {
		if atomicStoreWord(dst, v) {
			return nil
		}
		c, cerr := m.cell(idx, offset, width)
		if cerr != nil {
			return cerr
		}
		c.store(v)
		return nil
	}
	// The unaligned arm touches its containing words atomically too, so it cannot race an aligned narrow
	// access to a neighbouring byte (#982, ADR 0111). It was a plain byte loop.
	atomicStoreSpan(dst, v)
	return nil
}

// grow adds delta pages and returns the previous size, or -1 as the spec's failure value.
//
// **Three failure modes and one return convention.** `memory.grow` does not trap: it reports
// failure as `-1` in the result, so the reference's SizeOverflow/SizeLimit exceptions
// (`memory.ml:60-67`) become that value here rather than errors. Returning an error instead
// would make every failed grow a trap and turn ~53 assert_return vectors into assert_trap
// answers — the wrong verdict, arrived at by borrowing the wrong channel.
//
// **The whole function runs under `growMu`, which is what makes the length change one operation** —
// `relaxed.rst:246` models it as an atomic read-modify-write, and this reads the size, computes a new
// one and publishes, which is three.
//
// **Decision 0061 (#600) chose the lock over a compare-and-swap for a reason [decision 0078][0078]
// has since retired, and the lock stands on the others.** The retired one was *the size is stored
// twice*: `limits.Min` was a second copy that import matching read back, a CAS over `img` would have
// made only the image indivisible, and one critical section covered both. #663 deleted that copy, so
// there is now one size and that argument names nothing. What still rules a CAS out is the arm
// below: `relocate` is a multi-step protocol — it takes a second process-wide mutex, evaluates the
// sibling-agent predicate, blits and publishes — and a compare-and-swap cannot make a protocol
// indivisible, only a word. The retirement is recorded in ADR 0061 too rather than only here,
// because that document's *title* is the sentence this paragraph just gave up.
//
// The section is also why `img` is loaded **once** here. Two loads were correct before and would be
// correct now; one is what the lock makes *obviously* correct, so the argument that they agree no
// longer has to be made.
//
// **What the lock did not buy, because the racing party takes no lock:** a guest store into the old
// array racing the reallocating arm's `copy` was lost — it landed in the array this function was
// abandoning. That was decision 0058's coherence residual, filed as **#586**; it read *"it needs §4 to
// say what is permitted before code can be right about it"*, and `noMove` below excluded it for a shared
// memory. **`Spawn` reached it, which was the population change ADR 0068's slice made**: this used to say
// no engine code starts a goroutine, so the only racing party was an embedder calling `Invoke` on two
// goroutines, and [ADR 0068][0068] landed T-1, adding a spawned thread of the same instance storing into
// an **unshared** memory that another thread grows.
//
// **[ADR 0073][0073] closed it, so the whole paragraph above is history and is kept as history.** §4 did
// not have to speak: the answer set is empty, because an agent that stores through an abandoned array and
// reloads the same address at its next instruction fails to read its own store back in its own program
// order. The relocating arm now refuses while any agent other than the grower could hold the image, so
// there is no window for this critical section not to cover — the store either lands in the live image or
// the growth did not happen. The `growMu` section is still what makes `grow` atomic against `grow`
// (decision 0061); it is no longer the boundary of an unrepaired residual.
//
// **`self` is the thread asking to grow, and it is a parameter because the predicate is about the
// *other* agents** — ADR 0073. Nil is the conservative reading rather than an error: a caller with no
// thread is not a member of any world, so it is excluded from nothing and every live caller counts against
// it. `exec.go` passes `st.t`, which is never nil on any path that executes an instruction.
//
// [0058]: ../../docs/decisions/0058-the-memory-image-is-published-through-an-atomic-pointer-because-reachability-is-not-a-spawn-time-property.md
// [0068]: ../../docs/decisions/0068-spawn-drops-0056s-walk-and-refuses-the-two-cases-a-per-instance-world-cannot-express-because-a-thread-belongs-to-exactly-one-stop.md
// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
// [0078]: ../../docs/decisions/0078-the-sizes-second-copy-is-deleted-rather-than-locked-and-the-matchers-compute-the-current-type-on-demand-like-the-references-type-of.md
func (m *memory) grow(delta uint64, self *thread) int64 {
	m.growMu.Lock()
	defer m.growMu.Unlock()

	cur := m.view()
	old := uint64(len(cur)) / pageSize
	newSize := old + delta
	if newSize < old { // 64-bit wrap: `I64.gt_u old_size new_size`
		return -1
	}
	if !validSize(m.limits, newSize) {
		return -1
	}
	if m.limits.HasMax && newSize > m.limits.Max {
		return -1
	}
	n := newSize * pageSize
	if n > math.MaxInt {
		return -1
	}
	// **A memory with reserved capacity grows by reslicing into it; the pointer never moves.**
	// The condition is the capacity rather than `limits.Shared`, and that is deliberate in both
	// directions: `allocate` reserves capacity only for a shared memory (#556), so this is the
	// shared arm in practice — but an unshared memory whose allocator rounded its size class up
	// would also take it, and reslicing is *correct* there too, since `make` zeroes the whole
	// object and the reservation's tail is therefore already the zero page the spec requires.
	// Testing the property the code actually needs beats testing the flag that usually implies
	// it.
	//
	// The safety argument used to be about what a *concurrent* reader of the slice header can
	// observe — the pointer unchanged and the length only rising, so a torn header pairs a stable
	// pointer with either length, both in bounds, the tail already zero because the reservation came
	// from `make`. **That argument is no longer load-bearing and no longer the only one available.**
	// It was correct for this arm and had no counterpart on the arm below, which is what made *"there
	// is no way to write three words atomically"* the wrong conclusion: decision 0058 does not write
	// three words atomically, it publishes a pointer to three words that are never written again. So
	// both arms now write a fresh descriptor and store it once, and a reader holds whichever
	// descriptor it loaded, entire.
	//
	// The other arm reallocates and copies, matching `grow`'s allocate-and-blit. `append`
	// would also work and would leave the growth factor to the runtime; an explicit make is
	// what keeps the length an exact multiple of pageSize, which `size` reads back as the
	// authority.
	switch {
	case n <= uint64(cap(cur)):
		// The same array at a greater length. The old descriptor stays valid *and in bounds* — it
		// names the identical pointer with a smaller length — so a thread still holding it is
		// reading its own memory, not somebody's freed array.
		//
		// **A reservation's grown range is committed before the longer image is published**
		// (decision 0153). On `windows` a reserved page faults until a commit names it, and an agent
		// that loads the image below may index every byte of it at its next instruction, so the commit
		// has to precede the store: the loader synchronises with the store, and the store follows the
		// commit in this goroutine's program order. It is inside `growMu`, so a concurrent grow cannot
		// publish past a range this one has not committed. A refused commit is `-1` with nothing
		// published, which the spec's failure value allows and `reservationCommitRefused` names. On
		// every other port `commitReservation` is a constant `true` and this `if` folds away.
		//
		// NEUTER, run on the Windows lane (run 47293014765, windows-latest): delete this `if`, and
		// TestAGrownReservationIsCommittedBeforeItIsPublished fails with `the child died with an access
		// violation (0xC0000005) at step "write page 1, the first page grown into"`. Run with the whole
		// witness set instead (run 47292679837), the in-process
		// TestASharedMemoryGrowsPastTheFallbacksCapOnTheDefaultPath touches the uncommitted page first
		// and the test binary dies with `fatal error: fault`, which is why the Windows workflow runs the
		// child-process witnesses in their own invocation. NEUTER, run on the Windows lane (run
		// 47292679837): move the commit after the `Store`, and the same test fails with `commit-witness:
		// FAIL: the range [65536, 131072) was committed while the published image was already 131072
		// bytes long`. NEUTER, run there too: drop the `return -1` below, and
		// TestARefusedCommitFailsTheGrowAndSendsAllocateToTheFallback fails with `grow returned 1 after its
		// commit was refused`.
		if m.mapped && !commitReservation(cur, uint64(len(cur)), n) {
			reservationCommitRefused.Add(1)
			return -1
		}
		m.img.Store(&memImage{bytes: cur[:n]})
		// The tier's binding, where one exists, learns the length after the image it describes is
		// published (ADR 0207). Only a memory that never moves has one, so this arm is the only one that
		// reaches it.
		//
		// NEUTER, run (2026-12-31, darwin/arm64): delete this line, and under the tag
		// TestACompiledAgentSeesAGrowByAnotherInstancesInterpretedAgent fails with `the compiled memory.size is
		// 1 after the interpreter grew the memory to 2`, then its atomic load past the old end traps `out of
		// bounds memory access`.
		m.bind.publish(n)
		m.grewInPlace.Add(1)
		if self != nil && self.spawned {
			m.grewInPlaceOnASpawnedAgent.Add(1)
		}
		if m.siblingCouldHoldTheImage(self) {
			m.grewInPlaceBesideASibling.Add(1)
		}
	case m.noMove:
		// **Above the reservation a no-move memory refuses to grow, and this is a
		// deviation from ADR 0051's pre-registered rollback that has to be said out loud.**
		// The registration said *"falling back to allocate-and-blit above it, accepting
		// that a shared memory grown past the ceiling needs the header protected some
		// other way."* When this arm was written there was no other way that was both safe
		// and cheap, and worse, the registration did not account for its own decision: ADR
		// 0051 has the atomics holding a raw pointer into this array for the duration of an
		// access, so allocate-and-blit was not merely a torn header — it was a
		// use-after-free, an atomic operating on an array the engine had abandoned while
		// another agent worked on the replacement. *A failed pre-registration narrows, it
		// does not licence*, and shipping the registered fallback because it was registered
		// would have been honouring the letter of the discipline by breaking memory safety.
		//
		// **Half of that reason is now discharged, and the arm survives on the other half.**
		// Decision 0058 found *"some other way"*: the header is published through an
		// atomic pointer, the abandoned array stays alive and in bounds for every thread
		// still holding a descriptor naming it, and the use-after-free is gone for every
		// memory whether marked or not. What is not discharged is **coherence** — an atomic
		// RMW on an abandoned array is invisible to the agents on the new one, so it is not
		// an atomic operation in any sense the model recognises, and *that* is what a shared
		// memory cannot be allowed to reach. So this arm's subject changed while its code
		// did not: it refuses in order to keep an agent from being left behind, not in order
		// to keep an array from being freed. Recorded rather than rewritten silently,
		// because a comment stating a safety argument its decision has retired is the
		// defect-stated-as-the-rule shape: review would confirm the arm for a reason that no
		// longer holds.
		//
		// `-1` is the conforming alternative, and it is conforming rather than convenient:
		// `memory.grow` does not trap, it reports failure in its result, and the reference
		// itself fails a grow for reasons of its own (`memory.ml:60-67`'s SizeOverflow and
		// SizeLimit). An engine limit reported through the channel the spec provides for
		// engine limits is a true answer. A guest that needs more growth room than
		// `sharedReservePages` gets a legal refusal instead of a wrong success.
		//
		// Nothing in either corpus reaches this arm — no vector grows a shared memory at
		// all — so the board cannot witness it, and
		// `TestSharedMemoryGrowthKeepsItsBackingArray` is what stands in for one.
		//
		// **The condition is `noMove` and not `limits.Shared`, which is decision 0056.**
		// `limits.Shared` is not a sound answer to "may this array be replaced": T-1's
		// `Spawn` runs a second thread in the *same* instance, so a spawn-capable
		// instance's **unshared** memories are reachable from two threads too, and a
		// `Shared`-gated refusal drops them onto the arm below that moves the pointer. The
		// mark says what this arm needs to know; the flag says what `allocate` needed to
		// know. Behaviour is identical — shared ⇒ reserved ⇒ marked — which is why the
		// unit control above is the only witness there can be, and why spawn landing did
		// not change which memories reach which arm: ADR 0068 deleted the walk that would
		// have marked the unshared ones, deliberately, so the two-thread case just
		// described reaches the relocating arm below and is answered there by publication
		// rather than by refusal.
		//
		// **And it is a named engine limit rather than an anonymous `-1`**, which is the
		// second of the two conditions decision 0056's ruling carries. The `-1` is shared
		// with three other failure modes a few lines up, so the *record* is where the naming
		// has to happen: `growthRefusedPastReservation` is incremented on this arm and on no
		// other, which is what makes an engine-limit refusal distinguishable from an
		// over-the-declared-max or address-width one by something other than reading this
		// code. The excluded programs are stated on the counter.
		growthRefusedPastReservation.Add(1)
		return -1
	default:
		// **Relocation is memory-safe here and is not coherent, and decision 0058 says so rather
		// than leaving the difference to be discovered.** The abandoned array is not freed while any
		// thread holds a descriptor naming it, and every such descriptor is internally consistent, so
		// there is no out-of-bounds read and no use-after-free — which is the whole of what the
		// `noMove` arm above had to buy before 0058. What relocation still costs is *coherence*: a
		// thread left on the abandoned array loses the updates it makes there, and an atomic RMW it
		// performs there is invisible to every agent on the new array. The class of the defect
		// changed from memory unsafety to a lost update in the value domain, which the spec permits
		// for plain accesses on a memory that is not shared and does not describe for atomics on one.
		// That is why `noMove` stays: a reserved memory never reaches this arm, so no agent is ever
		// left behind on a shared memory. The residual is filed as **#586**.
		//
		// **It used to call #586 "a fifth precondition on unparking `Spawn`", and landing spawn
		// falsified that word rather than discharging the residual.** ADR 0068 states why: the
		// population #586 names is an **unshared** memory in an instance that has spawned, grown
		// while another thread holds an older image — narrow, not memory unsafety, and needing §4
		// (**#10**) to say what is permitted before code here can be right about it. Waiting for
		// that would have parked T-1 behind a subject that is itself parked. So spawn landed and
		// #586 is a named residual with a stated population instead of a gate, which is the honest
		// of the two readings and the one a reader of this arm needs.
		//
		// **And the residual is closed here rather than described, which is [ADR 0073][0073].** The
		// two paragraphs above are kept because they are the record of how the defect's class moved
		// — use-after-free to lost update — and the sentence they end on is overtaken: what #586
		// needed from §4 turned out to be a *reading* rather than a clause. An agent that stores
		// through an abandoned array and reloads the same address at its next instruction fails to
		// read its own store back **in its own program order**, which no memory model permits, and a
		// permanently invisible write also makes any later wake non-conforming under §4 B-MM-2's
		// *"MUST synchronize all writes that happened-before the wake"*. The outcome set is empty,
		// so the engine makes the state unreachable instead of stating what a stranded agent
		// observes.
		//
		// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
		if !m.relocate(n, cur, self) {
			growthRefusedWithASiblingAgent.Add(1)
			return -1
		}
		m.relocated.Add(1)
	}
	// **The declared type does not grow with the memory, and this function no longer writes
	// it** — decision 0078, the repair for #663. It used to end `m.limits.Min = newSize`, with
	// this argument: `memory.ml:64`'s `grow` sets `mem.ty <- MemoryT (at, lim')` with `lim'.min`
	// the new size, `type_of` (`instance.ml:76`) reads it back at import-match time, so a memory
	// re-exported after growing must satisfy an importer against its *current* size
	// (`imports4.wast:19-37`: "imported memory limits should match, because external memory size
	// is 2 now").
	//
	// **Every word of that is still true and none of it needed a second copy.** The published
	// image's length is the authority — `size()` reads it and `newSize` above is computed from it
	// — so `memory.typeOf` builds the current type on demand exactly as the reference's `type_of`
	// does, and the field that used to shadow it went with the write. What that removes is the
	// race: the write was plain, its reader is `link`'s matcher on another goroutine holding
	// nothing, and a lock over the copy would only have made two writers agree about a duplicate.
	return int64(old)
}

// relocMu serialises `relocate` against every other `relocate` in the process, and it is what lets a
// relocation hold more than one `world.mu` at a time.
//
// **Its subject is an *image*, not a memory, and that is decision 0075's decision 4 rather than a
// generalisation for tidiness.** `internal/interp/table.go:table.relocate` takes this same mutex, because a
// second process-wide ticket for tables would restore exactly the cycle this one exists to prevent: a table
// relocation holding world A's mutex and reaching for world B's, against a memory relocation holding B and
// reaching for A. One admission ticket for every relocation of every kind is what makes the multi-lock
// section safe. The sentence above therefore reads "every other `relocate`" literally, and it did not when
// only one existed.
//
// **A global mutex is here in place of a total order over worlds, and the trade is deliberate.** The hazard
// is two grows on two memories that each span the same two instances, taking those two `world.mu`s in
// opposite orders. The textbook repair is to give every `world` a rank and lock in rank order; this instead
// admits one relocation at a time, so the second holder of a `world.mu` never exists and no cycle can form.
// It is the smaller mechanism: no field on `world`, no rank to assign at a construction site `world` does
// not have (it is an embedded value in `Instance`, never built by a literal), and nothing for a later
// `world`-creating path to remember.
//
// **What it costs is bounded by what already costs more.** The arm it guards is the relocating one — a `make`
// plus a full-memory `copy`, taken only when a memory grows past its allocated capacity — so the
// serialisation it adds is over an operation that is already O(size) and already behind this memory's own
// `growMu`. It is off every guest access path, off the reslicing arm, and off the boundary accessors.
//
// The order is `growMu` → `relocMu` → `world.mu`…, and the last step is where the ordering property is
// spent: nothing in the engine takes a `world.mu` and then a `growMu` (see `growMu`'s comment), so a
// relocation blocked on a world can never be blocking that world's holder in turn.
var relocMu sync.Mutex

// relocate blits this memory into a fresh array of `n` bytes and publishes it, or reports that some agent
// other than `self` could be holding the image it would abandon. `growMu` held; ADR 0073's decision 1.
//
// # Two arms, and the empty one is what makes every unit fixture reach the subject
//
//   - **No world: relocate.** A `memory` that no instance has installed is unreachable by any agent — the
//     `newMemory`-and-nothing-else state, which is where every unit test starts. Not a special case for
//     tests: `build` attaches before the start function runs, so no *instantiated* memory is ever in it.
//   - **One world or several: hold every one of their mutexes across the check, the blit and the
//     publication, and refuse unless `self` is the sole agent in all of them.** A memory in two index
//     spaces has agents in two worlds and both must answer; `relocMu` above is what makes holding two locks
//     safe. The first draft refused this case outright and the board priced that refusal at 30 vectors —
//     see `ws`.
//
// # Why the locks span the blit and are not merely taken before it
//
// Checking and then blitting leaves the arrival window open: a caller admitted during a multi-megabyte
// `copy` loads the **old** image, writes into it after the copy has read those bytes, and the `Store` below
// swallows that write — the defect moved rather than repaired. `enterCall` and `admit` both take `w.mu`, so
// holding it is what makes *"no sibling agent"* true for the duration instead of at an instant.
//
// The section is O(size), which is unusual and is bounded by what it excludes: the only caller it can block
// is one whose arrival would have made this relocation unsafe. That is also why the locks are the *worlds*'
// and not the futex queue's — `growMu`'s comment rejects holding `waitMu` here for the same shape of reason,
// and every `memory.atomic.wait` on this memory would otherwise stall on a blit it has nothing to do with.
//
// `Stop` releases `w.mu` before it waits for arrivals (`Stop`, at the `total := len(w.live)` line), so a
// grower queued behind a stop's *setup* proceeds and then parks at its own next safepoint. There is no
// deadlock to argue about, only latency.
func (m *memory) relocate(n uint64, cur []byte, self *thread) bool {
	if len(m.ws) == 0 {
		m.publish(n, cur)
		return true
	}
	relocMu.Lock()
	defer relocMu.Unlock()
	for _, w := range m.ws {
		w.mu.Lock()
	}
	// Released in reverse, in one deferred pass rather than a `defer` per iteration: `m.ws` cannot change
	// while `growMu` is held, so the set unlocked here is exactly the set locked above.
	defer func() {
		for i := len(m.ws) - 1; i >= 0; i-- {
			m.ws[i].mu.Unlock()
		}
	}()
	for _, w := range m.ws {
		if !w.soleAgentLocked(self) {
			return false
		}
	}
	m.publish(n, cur)
	return true
}

// siblingCouldHoldTheImage is ADR 0073's predicate asked without relocating: whether some agent other than self, in
// one of the memory's worlds, is inside a call and so could hold the current image. It is `grewInPlaceBesideASibling`'s
// test (grave #1835). The caller holds `growMu`, as `relocate`'s does, so the lock order is relocate's: `growMu`, then a
// world's `mu`. Each world is locked alone, because nothing is published under them, so `relocMu` is not needed.
//
// NEUTER, run: return false, and TestM1GrowsInPlaceOnBothWasip3Profiles' threaded arm fails "no grow took the in-place
// arm while a sibling agent could hold the image".
func (m *memory) siblingCouldHoldTheImage(self *thread) bool {
	for _, w := range m.ws {
		w.mu.Lock()
		sole := w.soleAgentLocked(self)
		w.mu.Unlock()
		if !sole {
			return true
		}
	}
	return false
}

// publish allocates the new array, copies the old one into it, and stores the image. `grow`'s
// allocate-and-blit, split out only so that `relocate`'s three arms each name one operation.
//
// An explicit `make` rather than `append`: it keeps the length an exact multiple of `pageSize`, which
// `size` reads back as the authority. See `grow`'s reslicing arm for the rest of that argument.
func (m *memory) publish(n uint64, cur []byte) {
	grown := make([]byte, n)
	copy(grown, cur)
	m.img.Store(&memImage{bytes: grown})
}

// runData performs one data segment's instantiation-time effect — `run_data`
// (`eval.ml:1278-1291`), the trapping half of 0015.
//
// **Two modes, not three, and one of them drops.** A data segment is Passive (no effect) or
// Active (copy, then `data.drop`); the reference's Declarative arm is `assert false` for data,
// which is why `DataSegment.Passive` is a bool where `ElemMode` is an enum. So this is
// `runElem`'s shape minus the declarative case, and the drop is load-bearing for the same
// reason — `bulk.wast:153-173` is the memory twin of the `init_passive`/`drop_passive` pattern,
// with `:172` asserting `out of bounds memory access` for a one-byte init out of a dropped
// segment.
//
// **The trap is the point.** `data1.wast` is 14 vectors of `assert_trap` wrapping a bare module,
// every one expecting `out of bounds memory access`, none of them invoking anything: a segment
// whose extent exceeds its memory is a module that *traps while coming to life*, not a module
// that is invalid. That distinction is the suite's, which is what made it the design's (0015).
//
// A segment naming a memory the module does not have is #9's verdict and is reported as the
// layering debt — the module is wrong, not the run. Note that `data1.wast:3` deliberately
// exercises the *other* case: `(data (memory 1) …)` against three declared memories is a
// legal index whose target is too small, which traps.
//
// **Resolution goes through memoryFor rather than indexing `in.mems` directly**, which is one
// concept getting one trigger. The first draft wrote its own bound check here — `MemIndex >=
// len(in.mems)` — and got half of memoryFor's job: it caught the out-of-range index and not the
// *reserved-but-empty* slot, so as soon as import slots became reachable a data segment aimed at
// an imported memory dereferenced nil and panicked. Two places knowing "how to turn a memory
// index into a memory" is the shape that produced graves #78, #105 and #106; there is now one.
//
// **This is [ADR 0064][0064]'s seventh site, and it is the one no hand-derived list had.** The `write`
// below is plain at every alignment, like every other caller of `write`, and #627's population was
// derived from *guest-reachable instructions* — where this arm is instantiation, so it was outside the
// frame the list was drawn in. *An issue's list is a registry, not an inventory.*
//
// **Instantiation looks single-threaded and is not necessarily.** A second module importing an
// already-shared memory can be instantiated while another instance's threads are running on it, which is
// why this is a member of the plain region rather than an exception to it. Nothing in the suite exercises
// that and it has not been measured; it is enumerated because the enumeration's job is to hold the sites
// nobody has looked at, and `TestNoGuestMemoryAccessSiteJoinsWithoutAClassification` is what keeps the
// next one from arriving uncounted.
//
// [0064]: ../../docs/decisions/0064-the-bulk-and-simd-region-stays-plain-and-is-confined-by-an-enumeration-a-control-asserts-because-the-guest-model-permits-the-tear.md
func (in *Instance) runData(idx int, seg *binary.DataSegment) error {
	if seg.Passive {
		return nil
	}
	inst, err := in.dataFor("data segment", uint64(idx))
	if err != nil {
		return err
	}
	mem, err := in.memoryFor("data segment", uint64(seg.MemIndex))
	if err != nil {
		return err
	}
	off, err := in.constAddr(seg.Offset, "a data segment's offset")
	if err != nil {
		return err
	}
	// Offset 0 with an empty segment is in bounds for a zero-length memory, which `write`
	// gets right for free: `n == 0` makes the extent check `ea > len`, and ea is 0.
	//
	// A trapping copy does not drop, for `runElem`'s reason and with the same ordering.
	if err := mem.write(off, 0, inst.view()); err != nil {
		return err
	}
	inst.drop()
	return nil
}

// The offset evaluator that used to live here is `constAddr` in constexpr.go, one of the four call
// sites of #241's single constant-expression evaluator. It moved rather than stayed because it was
// never a memory concern: it was the *general* const-expr path with a data segment's name on its
// error message, which is exactly the misattribution grave #240 filed.

// memoryFor resolves a memory index to a memory. It is the *only* place that does, which is what
// keeps its two failure modes from being half-remembered elsewhere (see initData).
//
// `what` names the thing holding the index — "instruction", "data segment" — because the error is
// read by someone looking for it in their module, and "instruction names memory 3 of 2" sends
// them to the wrong line when the index was in a `(data (memory 3) …)`.
//
// Reported as the layering debt rather than as a trap: an index past the end of the memory
// index space is a module the validator rejects, and this package's rule is that it never
// invents a verdict about a module.
func (in *Instance) memoryFor(what string, idx uint64) (*memory, error) {
	if idx >= uint64(len(in.mems)) {
		return nil, fmt.Errorf("%w: %s names memory %d of %d",
			ErrEngineInvariant, what, idx, len(in.mems))
	}
	if in.mems[idx] == nil {
		// A reserved slot with nothing in it, and the two reasons are reported apart because
		// they are different facts about the engine. An index below the import offset is an
		// **imported** memory *nothing supplied* — nothing went wrong with the module. Above
		// it, a declared memory whose allocation failed for a verdict-shaped reason, and the
		// reason is quoted rather than paraphrased: without it this reads "memory %d exists but
		// is nil", which tells the reader nothing about their module.
		//
		// **This arm is now the unlinked case rather than the only case, and no line of the
		// *logic* changed to become that.** `InstantiateLinked` fills the reserved slot, so a
		// supplied memory reaches the check below and is simply returned — supplying an import is
		// *filling*, never restructuring an index space, which is what the reserved-not-omitted
		// convention bought (22 vectors, see Instance.mems). The sentence that used to say v0
		// "cannot supply" this was true when written and is the prose a landing falsifies.
		//
		// **The message did change, and it had to**: it said `linking is not implemented`, which
		// this engine falsifies the moment it links, and an error naming a component's absence
		// while the component runs is the fabricated-evidence grave (#36) — the right verdict
		// quoting a fact the engine does not hold. The bucket-preservation argument that licensed
		// keeping it verbatim was discharged when the drain was measured: **624 → 13** under the
		// old string, so the key it protected has served its one purpose, and the 13 that remain
		// are unsupplied imports rather than an engine without a linker. Still ErrUnsupported —
		// "this phase does not run a module whose import went unsupplied" is true and is §3's.
		if idx < uint64(in.mod.ImportedMems()) {
			return nil, fmt.Errorf("%w: memory %d is an import nothing supplied (contract §3)",
				ErrUnsupported, idx)
		}
		return nil, fmt.Errorf("%w: memory %d was declared but not allocated: %w",
			ErrEngineInvariant, idx, in.deferred)
	}
	return in.mems[idx], nil
}

// memAt is memoryFor's answer for a filled slot, read without a call ([ADR 0145][0145]): the memory at idx, or nil
// when idx is past the end or its slot is empty, which are exactly the two cases memoryFor refuses.
//
// **A caller that gets nil asks memoryFor**, so every refusal is still memoryFor's, with its message. This exists
// because memoryFor is not inlinable (its error arms put it over the budget), so on the per-access path it was a
// call, and on amd64 a call in the dispatch loop spills what the loop holds. `in.mems` is filled at instantiation
// (`build`, and `link` for imports) and not written afterwards.
//
// [0145]: ../../docs/decisions/0145-a-load-or-store-reads-its-access-facts-from-a-per-opcode-array-derived-once-from-the-memop-table-and-finds-its-memory-without-a-call.md
func (in *Instance) memAt(idx uint64) *memory {
	// NEUTER, run (2026-11-29, darwin/arm64): in.mems[0] whatever the index. TestMemAtAnswersWhatMemoryForAnswers fails
	// on 10 of its 12 rows, and the board reads 63426 pass and 343 fail over 22 files, every one a multi-memory
	// module's load or store reaching memory 0.
	if idx < uint64(len(in.mems)) {
		return in.mems[idx]
	}
	return nil
}

// memAccess executes one load or store from the 0x28-0x3e family.
//
// **Operand order is the stack's, and it is the half of this that a plausible-looking arm gets
// backwards.** A store pops the *value* first and the *address* second (`eval.ml:462`,
// `Store …, Num n :: Num i :: vs'`), because the address was pushed first. Reversing them
// produces a store to the value's address with the address's value — which for the many vectors
// whose address and value are both small integers writes plausible bytes to the wrong place.
func (in *Instance) memAccess(ins binary.Instr, st *stack) error {
	// From the array, not the map: the facts are the opcode's, so a hash probe per access bought nothing (ADR
	// 0145).
	m, ok := memopFor(ins.Op)
	if !ok {
		// Not reachable from run's case list, which is derived from the same table's
		// domain; stated rather than assumed, since a divergence here would silently make
		// a load a no-op.
		return unsupported(ins)
	}
	// `resolveErr`, not `err`: the two `needNum` checks below bind their own `err` in inner
	// scopes, and reusing the name here would shadow this one — flagged by `govet`, and worth
	// renaming rather than suppressing because the two errors mean different things (no memory
	// versus no operands) and a single name invites returning whichever is in scope.
	// **Through binary.Memarg, not `ins.Imm1` bare.** This line read the whole second word
	// as a memory index, which was correct only for as long as nothing packed above bit 32
	// on these 23 rows — the SIMD lane paths next door already masked, because their lane
	// index had taught them to. #306 packs an alignment exponent at bits 40-45, so the bare
	// read would resolve `i32.load align=4` to memory index `2<<40`: not a subtle wrong
	// answer but every aligned load in every module failing to find its memory. The accessor
	// is the fix for the class rather than for this line (module.go's memarg comment).
	offset, memIdx, _ := binary.Memarg(ins.Imm0, ins.Imm1)
	// A filled slot is read without a call, and `memoryFor` is asked only about a slot it refuses (ADR 0145).
	mem := in.memAt(uint64(memIdx))
	if mem == nil {
		var resolveErr error
		if mem, resolveErr = in.memoryFor("instruction", uint64(memIdx)); resolveErr != nil {
			return resolveErr
		}
	}
	if isStore(ins.Op) {
		if err := st.needNum(2); err != nil {
			return err
		}
		v := st.popNum()   // the value, pushed second
		idx := st.popNum() // the address, pushed first
		// `writeNum`, not `write(…, storeBytes(…))`: an aligned store must not tear, and a
		// rendered byte slice reaching `copy` is exactly the decomposition the proposal forbids
		// (ADR 0053).
		return mem.writeNum(mem.addr(idx), offset, m.width, v)
	}
	if err := st.needNum(1); err != nil {
		return err
	}
	idx := st.popNum()
	bs, err := mem.read(mem.addr(idx), offset, m.width)
	if err != nil {
		return err
	}
	// **The tear-freedom branch lives here rather than inside `loadValue`, and its placement is a
	// measurement.** An aligned integer access up to 32 bits must not tear (`runtime.rst:742-746`),
	// which a byte loop violates by construction — but hosting the branch in `loadValue` made that
	// function too complex to inline (cost 65 → 165 against an 80-point budget) and cost 6.24% on
	// every *unaligned* load, the one class the change was supposed to leave alone. Both arms here are
	// inlinable on their own, so the branch is free and the cost lands nowhere. ADR 0053 records the
	// figure, and this is what its registered rollback was for — the mechanism it named (a precomputed
	// width flag) would not have touched the cause.
	//
	// **The aligned arm is atomic, not merely untorn (ADR 0054).** 0053 chose one typed word access
	// here so an aligned access could not decompose; 0054 makes that same access sequentially
	// consistent, because a plain host read racing a host atomic write is a Go data race whether or not
	// it tears — and a scoped gate that would confine the racy region is *unavailable* rather than
	// unwritten, `Spawn` being ambient on any instance. `atomicLoadWord` declines widths 1 and 2, which
	// have no single atomic instruction, and those route through `atomicCell`'s CAS loop at the cost of
	// re-resolving the effective address.
	if wordAligned(bs, m.width) {
		if v, ok := atomicLoadWord(bs); ok {
			st.pushNum(extendSlot(v, m))
			return nil
		}
		c, cerr := mem.cell(mem.addr(idx), offset, m.width)
		if cerr != nil {
			return cerr
		}
		st.pushNum(extendSlot(c.load(), m))
	} else {
		// Through the containing words' atomics, not `loadValue`'s byte loop, for writeNum's reason (#982,
		// ADR 0111). `loadValue` stays the byte-loop authority the agreement tests compare against, and
		// `gcobj.go`'s field reads, whose bytes are not linear memory, keep it.
		st.pushNum(extendSlot(atomicLoadSpan(bs), m))
	}
	return nil
}

// addr narrows a popped slot to the memory's address width.
//
// **Zero-extension, not sign-extension**, and the reference is explicit: `value.ml:292` maps an
// i32 operand through `extend_i32_u`. So `i32.load` at address `-1` is address `0xFFFFFFFF` —
// far out of bounds and trapping — rather than address `0xFFFFFFFFFFFFFFFF` or a wrap to 0. An
// i64 memory's slot is already the address.
//
// The mask is applied here rather than at the pop site because the *memory* decides the width,
// not the instruction: the same `i32.load` opcode is 32-bit addressed against a memory32 and
// (with the memory64 gate on) 64-bit addressed against a memory64.
func (m *memory) addr(slot uint64) uint64 {
	if m.limits.Addr64 {
		return slot
	}
	return uint64(uint32(slot))
}

// An `errIsTrap` predicate stood here and was **never called**, `asTrap` (interp.go) having been
// written for the same job one file over and actually used. `deadcode` found it, which is the
// classification question working as decision 0005 intends: two helpers for one concept is the
// two-places-know-one-fact shape, and the one to keep is the one the instantiation boundary calls.
// Recorded rather than silently deleted because the *reason* it existed — 0015's channel split must
// be decided by type, not by convention — is a live requirement that `asTrap` now carries alone.
