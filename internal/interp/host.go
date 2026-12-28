// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"context"
	"errors"
	"fmt"
	"runtime"
	"strings"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// HostFunc is an embedder-supplied function a module can import — contract §5's whole subject, and
// [ADR 0069][0069]'s option A as ruled.
//
// **The arguments arrive boxed and the results go back boxed, and that cost is the choice.** The
// alternative on the table was a raw-stack form where the host reads and writes the operand stack in
// place, which is faster and hands the embedder a soundness burden: an embedder who miscounts corrupts
// the interpreter's stack. Scott's ruling on the #647 review took A on reversibility rather than on
// speed — *"a soundness burden pushed onto embedders can't be taken back once anyone depends on it"* —
// so the per-call `[]Value` allocation and the boxing are accepted, and the fast path stays namable as a
// later opt-in rather than a default.
//
// **A returned error is a trap**, and it is the channel §5 H-3 needs: a call interrupted by shutdown
// must not return success, so an embedder that respects `Caller.Context` returns `ctx.Err()` and the
// engine renders it as a trap the guest cannot catch. There is deliberately no second out-parameter for
// "cancelled" — one channel, so a cancelled call cannot be spelled as a successful one.
//
// [0069]: ../../docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md
type HostFunc func(c *Caller, args []Value) ([]Value, error)

// Caller is what a host function is told about its caller, and **what it is deliberately not told.**
//
// # H-2 is enforced by absence
//
// §5 H-2: *"Host calls MUST NOT re-enter the guest on the caller's stack (no surprise reentrancy)."*
// There is no `Invoke` here, and no accessor that reaches an `*Instance`, so the method that would
// violate H-2 does not exist. That is the enforcement — Scott's fourth sub-choice, verbatim: *"H-2
// enforced by `Caller` having no entry point on it — no control needed, because the method that would
// violate it will not exist."* A control asserting "no reentrancy method" would be a control over a
// method's absence, which the compiler already asserts for every embedder in the world.
//
// # Guest memory is reachable, and it is **copied rather than viewed**
//
// This paragraph replaces one that said there was no accessor and named the gap as escalated surface.
// Scott ruled it on the #651 review: *"`Caller` gets guest-memory access — but as copying accessors,
// not a view. `Caller.Read(offset, n) ([]byte, error)` and `Caller.Write(offset, buf) error`."*
//
// **The reason is a soundness burden and not a taste in APIs**, and it is his: *"A retained slice would
// alias a memory that can grow and relocate — #575 and #622's exact subject — which is the soundness
// burden option B was rejected for. Exposing a view reopens the story A was chosen to close."* The
// mechanism is in `memory.grow`: the reserved-capacity arm reslices and the pointer holds, but the arm
// below it **reallocates and blits**, and a slice handed out before that runs names the abandoned array
// afterwards. A read through it is stale, and a *write* through it is worse than stale — it lands in an
// image no guest will ever load again, so the store is silently lost with nothing anywhere reporting it.
// `noMove` exists because ADR 0051's atomics hold a raw pointer for the duration of one access; a slice
// an embedder may hold for the duration of its own choosing is that hazard with no bound on it.
//
// **The cost is named rather than discovered, and it is a cost A has already agreed to pay.** Copying is
// an allocation per access — *"the same trade A already makes with boxed `[]Value`, so it's consistent
// rather than a new tax"* — and the escape hatch is additive: *"A view stays addable later as an additive
// fast path, exactly like C's identity and B's stack form."* So the shape of the eventual widening is
// known and none of it is foreclosed here.
//
// # Which memory, and why that is not the question the world was
//
// **Memory 0 of the instance that *declared* the import**, which is `callHost`'s receiver — deliberately
// *not* the thread-derived choice the world question took. The two look alike and are different
// questions. A world answers *who may cancel this thread*, which is a fact about the running agent, and
// taking it from the receiver was the defect `TestAHostCallIsCountedAndWaitedForByTheCallersWorld` now
// pins. "Memory 0" answers *whose index space is that*, which is a fact about the module that wrote
// `(import "h" "f" …)` — the embedder's function was written against that module's memory, so in the
// two-instance shape where `top` reaches a host import `mid` declared, the bytes are `mid`'s. Stated at
// length because the neighbouring question has the opposite answer, and a later reader who transfers one
// to the other has a defect in whichever direction they carry it.
//
// A module with no memory at all is `ErrNoMemory` rather than a panic or a zero-length success.
//
// # A `Caller` outliving its call is memory-safe, and that is not the same as being meaningful
//
// Nothing here refuses a retained `Caller`, and the accessors are safe on one anyway: they copy, and they
// load the image through `m.img` atomically, so a late read yields whatever image was current and never a
// freed array. What a late read does *not* have is a meaning — the call has returned, and after `Close`
// the bytes are a corpse the embedder is measuring. Invalidation was considered and not taken: nil'ing
// the field after the call is one store, but an embedder reading from another goroutine races that store,
// and buying a diagnostic with a data race is the wrong trade. The ruling asked for copying accessors and
// this is a copying accessor; the lifetime rule stays addable beside the view.
type Caller struct {
	// ctx is the *thread's* context, created in `world.addLocked` and cancelled by `Instance.Close`.
	// Per thread rather than per call, which is Scott's second sub-choice and the reason a host call
	// allocates no context: *"created once per thread so it is not a per-call allocation."*
	//
	// **`addLocked` and not `newThread`, which [ADR 0069][0069]'s third choice originally named.**
	// `newThread` is `Spawn`'s alone, and the *ordinary* host call — an embedder `Invoke`s, the guest
	// calls a host import — runs on `in.host`, which link.go builds by literal and `register`s. A
	// context created in `newThread` would therefore be nil on exactly the thread every host call in
	// the tree today runs on, and `Close` would cancel nothing. `addLocked` is where `t.w` is
	// established and is documented as *"the one place membership and `t.w` are established, so the
	// invariant … cannot be half-kept by one of two callers"* — which is the same invariant a
	// cancellable thread needs, so it is the same function.
	//
	// [0069]: ../../docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md
	ctx context.Context

	// tid identifies the calling thread. A `ThreadID` rather than a `*thread`, so nothing an
	// embedder holds can reach the world, the mutex, or the safepoint state.
	tid ThreadID

	// mem is memory 0 of the declaring instance, or nil when there is no memory to reach. A `*memory`
	// and not an `*Instance`, which is the same containment `tid` buys one field up: the accessors
	// need bytes, and handing over the instance would hand over `Invoke` and void H-2 by widening.
	mem *memory

	// memErr is why `mem` is nil, when the reason is one `memoryFor` can state better than
	// `ErrNoMemory` can. **It exists to stop a flattening, not to add a field.** Three different
	// facts produce no reachable memory 0: the module declares and imports none, an *imported* memory
	// went unsupplied (§3, `ErrUnsupported`), or a declared one failed to allocate
	// (`ErrNotValidated`). Only the first is what `ErrNoMemory`'s words say, and reporting the other
	// two as "defines and imports no memory" would be an error message asserting something the engine
	// knows to be false — `memoryFor`'s own comment is about that exact mistake, and grave #36 is
	// where this project paid for it.
	//
	// Resolved once in `callHost` rather than on each access, because a `Caller` holds no `*Instance`
	// to resolve through later, which is H-2 doing its job at a small cost in a field.
	memErr error

	// agent is the thread whose host call built this `Caller`, and the subject of its accesses' gate ([ADR 0155],
	// grave #1488): `callHost` sets it, and a `CanonCaller`'s embedded `Caller` leaves it nil, so a canon access is
	// ungated, because its agent executes while it runs and a stop waits for it. A pointer an embedder cannot reach,
	// for `tid`'s containment reason: nothing exported reads it.
	//
	// [ADR 0155]: ../../docs/decisions/0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md
	agent *thread

	// ended is set when the host call that built this `Caller` clears its blocked mark (`unmarkHostCall`), and from
	// then on an access through it is ungated: a retained `Caller` is used outside any host call, so no stop of its
	// agent's can be holding it. Guarded by `agent.w.mu` rather than atomic, because `callHost` sets it inside the
	// critical section that already clears the mark, and it is read only by an access that found a stop requested.
	ended bool
}

// Context is the thread's cancellation channel — §5 H-3's *"interruptible by engine shutdown"* half.
//
// It is `Done()` after `Instance.Close`, and a host function that intends to block MUST select on it:
// H-3 is a MUST on the engine, and the engine's half is cancelling and then waiting. An embedder that
// ignores it makes `Close` wait forever, which is a hang in the embedder's function and not in the
// engine — stated because the alternative reading is that `Close` should abandon the call, and
// abandoning a Go function is not a thing Go can do.
func (c *Caller) Context() context.Context { return c.ctx }

// Thread identifies the calling guest thread, so a host function serving N agents can tell them apart —
// which every one of §§3–5's N-agent litmus rows needs, and which is the whole reason this is here
// rather than a later widening.
func (c *Caller) Thread() ThreadID { return c.tid }

// Read copies n bytes of guest memory from offset, or reports why it could not.
//
// **The copy is the whole ruling** — see `Caller`'s own comment for why a view is refused. `memory.read`
// hands back a sub-slice of the live image, so returning its result would be exactly the aliasing
// forbidden; the `copy` here is what makes the returned bytes the embedder's own.
//
// **Bounds before allocation, and the order is load-bearing.** `read` checks the extent against the image
// it loaded and only then is `n` known to be no larger than the memory, so `Read(0, 1<<40)` fails with a
// trap rather than asking the allocator for a terabyte first. Writing the `make` above the check would be
// an out-of-memory kill on a path whose whole job is to refuse the access.
//
// **One image, entire.** `read` takes a single `m.view()` load and both checks and slices against it
// (decision 0058), so a concurrent `grow` cannot make one `Read` straddle two images. The copy is plain
// and a concurrent guest write to the same bytes may therefore be observed torn — permitted, since the
// threads proposal permits the guest's own racing accesses to tear, and classified as such in
// `guestMemoryRegimes`. An out-of-bounds `Read` returns the identical `*Trap` a guest `i32.load` would
// get, so an embedder's overrun and a guest's overrun are one error value rather than two dialects.
//
// **A read inside an open host call waits out a stop round** (`beginTouch`, [ADR 0155], grave #1488): §3 SP-2 says
// the thread *"cannot touch guest memory"*, and a read made while a stopper moves bytes could see them half-moved.
//
// [ADR 0155]: ../../docs/decisions/0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md
func (c *Caller) Read(offset, n uint64) ([]byte, error) {
	mem, err := c.guestMemory()
	if err != nil {
		return nil, err
	}
	t, err := c.beginTouch()
	if err != nil {
		return nil, err
	}
	defer t.endTouch()
	return readUnderGrowthLock(mem, offset, n)
}

// readUnderGrowthLock is `Caller.Read`'s access, factored out so `ReadBoundaryMemory` reaches the same lines
// rather than a second transcription of them: the write side's `writeUnderGrowthLock` split, for the same
// reason (one site, two entry points).
func readUnderGrowthLock(mem *memory, offset, n uint64) ([]byte, error) {
	// §4 B-MM-1, at the third site that runs no guest code: this reads guest storage directly, and a
	// stale read is what the acquire edge forbids — `Global`'s reason, one type over.
	enterGuest()
	defer leaveGuest()

	// **The growth lock, read-shared, for the duration of the load and the copy** — ADR 0073's decision
	// 6. A retained `Caller` is permitted (see `Caller`) and is an agent no `world` count can see: it
	// holds no `callers`, marks no `hostCalls`, and may be used from a goroutine that is in no world at
	// all, so `grow`'s sibling-agent predicate cannot exclude it and a relocation would strand it. This
	// is the exclusion instead, and it is here rather than inside `read` on purpose: `read`'s other
	// callers are `memAccess`, the SIMD accessors and `atomicNotify`, which is the guest path that must
	// not pay for an acquisition.
	mem.growMu.RLock()
	defer mem.growMu.RUnlock()

	// `offset` arrives as `read`'s *first* parameter and the second is zero. The pair is a wasm
	// address operand plus a static `offset` immediate, and a host access has no immediate; passing
	// the whole address as the dynamic half is what keeps `effectiveAddress`'s wrap check meaningful.
	bs, err := mem.read(offset, 0, n)
	if err != nil {
		return nil, err
	}
	out := make([]byte, n)
	copy(out, bs)
	return out, nil
}

// guestMemory answers with memory 0 or with the best available reason there is none — `memErr`'s
// distinction, at the one place both accessors reach it.
func (c *Caller) guestMemory() (*memory, error) {
	if c.memErr != nil {
		return nil, c.memErr
	}
	if c.mem == nil {
		return nil, ErrNoMemory
	}
	return c.mem, nil
}

// Write copies buf into guest memory at offset, or reports why it could not.
//
// **The copy runs the other way and the engine retains nothing** — `memory.write` copies out of `buf`, so
// an embedder may reuse or mutate the slice the instant this returns. That is the same no-aliasing
// property `Read` buys in the other direction, and it holds here for free rather than by a deliberate
// copy, which is why this method is the short one.
//
// **Nothing is written when the access is out of bounds**, inherited from `write`: the whole extent is
// checked before a byte moves, so a refused `Write` leaves the memory as it was. A partial write followed
// by an error would be the worst of the available behaviours, and it is the one `memory_trap.wast` reads
// the memory back to exclude for the guest's stores.
//
// **A write inside an open host call waits out a stop round**, as `Read` does and for grave #1488's reason: it is
// `poll_oneoff`'s event count and `fd_read`'s bytes, written while a stop was held.
func (c *Caller) Write(offset uint64, buf []byte) error {
	mem, err := c.guestMemory()
	if err != nil {
		return err
	}
	t, err := c.beginTouch()
	if err != nil {
		return err
	}
	defer t.endTouch()
	return writeUnderGrowthLock(mem, offset, buf)
}

// CheckRange reports whether `[offset, offset+n)` is readable, **without copying any of it**.
//
// # Why this exists beside Read
//
// [Caller.Read] allocates `n` bytes and copies into them. That is right when the caller wants the bytes,
// and wrong when it only wants to know the range is valid: a framing check over a guest-supplied length
// would then copy — and discard — up to the whole addressable span before reading a single element.
// `canon.LoadList` is that caller; the chair caught it on the #921 review.
//
// It reuses `read`, which returns a **sub-slice** of the live image rather than a copy — the copy in
// `Read` is at this boundary, not in `read` — so the effective-address and wrap checks are the same ones
// an element read would make. Validating by reimplementing `offset+n <= size` here would be a second
// opinion about bounds, which is the arithmetic those checks exist to centralise.
//
// The returned slice is deliberately discarded: handing it out would hand out a window onto the live
// image, which is exactly what ADR 0073's copy-at-the-boundary prevents.
//
// # Why it takes the growth lock, stated accurately after two wrong reasons
//
// **It does not need it for correctness, and that is measured.** Two facts make the check safe with no
// lock at all: the image is an `atomic.Pointer[memImage]` whose pointee is never mutated after its
// `Store`, so the header read cannot tear or race; and **wasm memory never shrinks** — both arms of
// `grow` only lengthen (`cur[:n]` reslices up, `publish` allocates larger and copies) — so a range valid
// against any image is valid against every later one. With the lock removed: **5 runs under `-race`, zero
// races**, and **6088 concurrent checks against 8 relocating grows, zero spurious refusals.**
//
// It takes the lock because [ADR 0073][0073]'s decision 6 is that *the boundary accessors* take it, and
// an accessor that opts out is an exception the next reader has to re-derive. That is **uniformity**, and
// it is recorded as uniformity rather than dressed as necessity.
//
// Two reasons previously attached here were wrong and are named so they are not re-derived. *"A
// concurrent relocation would make the answer stale on return"* — incoherent, since the lock is released
// before the caller uses the result, and wrong anyway because memory never shrinks. *"`-race` would flag
// the image header read, and a torn read could report a false bound"* — falsified by the measurement
// above; the atomic pointer is what rules it out.
//
// **It is gated as `Read` is** (`beginTouch`), on uniformity's ground again: it copies nothing, but it is one of the
// three ways a host function reaches guest memory, and an accessor that opts out of the gate is an exception the
// next reader has to re-derive.
//
// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
func (c *Caller) CheckRange(offset, n uint64) error {
	mem, err := c.guestMemory()
	if err != nil {
		return err
	}
	t, err := c.beginTouch()
	if err != nil {
		return err
	}
	defer t.endTouch()
	return checkRangeUnderGrowthLock(mem, offset, n)
}

// checkRangeUnderGrowthLock is `Caller.CheckRange`'s access, factored out so `CheckBoundaryRange` reaches the
// same lines (ADR 0103), as `readUnderGrowthLock` is for the read.
func checkRangeUnderGrowthLock(mem *memory, offset, n uint64) error {
	enterGuest()
	defer leaveGuest()

	mem.growMu.RLock()
	defer mem.growMu.RUnlock()

	_, err := mem.read(offset, 0, n)
	return err
}

// CheckBoundaryRange is `ReadBoundaryMemory`'s span check: it validates `[offset, offset+n)` in the memory
// `mem` names without copying it, for a list's framing (ADR 0103).
func CheckBoundaryRange(mem *Extern, offset, n uint64) error {
	if mem == nil || mem.mem == nil {
		return fmt.Errorf("%w: a boundary range check names no memory", ErrEngineInvariant)
	}
	return checkRangeUnderGrowthLock(mem.mem, offset, n)
}

// writeUnderGrowthLock is the one locked boundary write, shared by [Caller.Write] and
// [WriteBoundaryMemory] (#902's string arguments).
//
// **Factored rather than copied.** It is ADR 0073's decision 6 in three lines — take `growMu` read-shared
// across the image load and the copy — and a second transcription of it is how the two would drift. The
// `RLock` is what excludes the relocating arm of `grow`: a write through an abandoned image is the lost
// write #586 names, and this is the direction that hazard was found in.
//
// **The image is resolved inside the lock, not before it**, because `mem.write` loads the base and the
// length itself. A caller that read the size first and wrote after would be describing a buffer a
// concurrent `grow` may already have replaced — which matters especially for a host lowering, where the
// `cabi_realloc` that produced the pointer **can grow the memory on the way to returning it**.
func writeUnderGrowthLock(mem *memory, offset uint64, buf []byte) error {
	enterGuest()
	defer leaveGuest()

	mem.growMu.RLock()
	defer mem.growMu.RUnlock()

	return mem.write(offset, 0, buf)
}

// WriteBoundaryMemory writes buf at offset in the memory `mem` names, for a host that must place bytes in
// guest memory **outside** a guest call.
//
// # Why this exists, and why it is a function rather than a Caller
//
// Lowering a `string` argument for a component export has to allocate in the guest (through its own
// `cabi_realloc`) and then write the bytes — and both happen **before** the export is entered, so there
// is no `Caller` and no `CanonCaller` in hand. Every other guest-memory write in the engine has one.
//
// It is a free function taking the memory's extern rather than a constructor handing out a `Caller`,
// because a `Caller` carries a thread identity and a context this path has neither of, and fabricating a
// zero `ThreadID` to satisfy a field nothing on this path reads would be a value that looks like an
// answer. `Caller`'s own doc argues the same containment one level in — it holds a `*memory` and not an
// `*Instance` precisely so the accessors cannot widen into `Invoke`.
//
// It runs no guest code, so §5 **H-2** is untouched: the guest is not re-entered, only its bytes are
// written. The allocation that makes the offset legal is a separate, ordinary guest call.
func WriteBoundaryMemory(mem *Extern, offset uint64, buf []byte) error {
	if mem == nil || mem.mem == nil {
		return fmt.Errorf("%w: a boundary write names no memory", ErrEngineInvariant)
	}
	return writeUnderGrowthLock(mem.mem, offset, buf)
}

// ReadBoundaryMemory is `WriteBoundaryMemory`'s read: n bytes at offset in the memory `mem` names, copied,
// for a host that must read guest memory **outside** a guest call (ADR 0103). A sync callee's spilled
// result points into its own memory, and the callee has returned by the time the adapter lifts it, so
// there is no `Caller` in hand. The access is `Caller.Read`'s (`readUnderGrowthLock`): B-MM-1's edge, the
// growth lock read-shared, and a copy, so no window onto the live image is handed out. An out-of-bounds
// read returns the guest's own trap.
func ReadBoundaryMemory(mem *Extern, offset, n uint64) ([]byte, error) {
	if mem == nil || mem.mem == nil {
		return nil, fmt.Errorf("%w: a boundary read names no memory", ErrEngineInvariant)
	}
	return readUnderGrowthLock(mem.mem, offset, n)
}

// hostMemory resolves the memory a `Caller`'s accessors reach, keeping `memoryFor`'s three distinct
// reasons for having none instead of flattening them (see `Caller.memErr`).
//
// **`(nil, nil)` is a real answer here and means "this module has no memory".** `memoryFor` would call
// that `ErrNotValidated: … names memory 0 of 0`, which is false of a perfectly valid memoryless module —
// so the empty index space is answered before asking it, and the accessor supplies `ErrNoMemory` as the
// word for it. A host function in a memoryless module must still *run*, so this cannot be an error on the
// call path: it is only an error when somebody asks for bytes.
func (in *Instance) hostMemory() (*memory, error) {
	if len(in.mems) == 0 {
		return nil, nil
	}
	return in.memoryFor("a host function's guest-memory access", 0)
}

// ErrNoMemory reports a guest-memory access from a host function whose declaring module defines and
// imports no memory. Distinct from a trap on purpose: an out-of-bounds access is the guest's error
// vocabulary and is reported in it, while asking a module with no memory for bytes is a mismatch between
// the embedder's function and the module it was linked into — nothing the guest did.
var ErrNoMemory = errors.New("the instance that declared this host function has no memory 0")

// hostFunc is a host function plus the type it presents to the linker. Unexported, and reached only
// through `HostExtern`, so an embedder cannot build one with a type that does not match its body.
type hostFunc struct {
	ft binary.FuncType
	fn HostFunc
	// mem, when non-nil, is the memory this host function lifts and lowers against, overriding the
	// declaring instance's memory 0. It is the canonical-ABI adapter's need (ADR 0084): a canon lower's
	// `(memory $m)` option names the memory the guest's arguments index, which the memory-less
	// `$imports` trampoline that dispatches the adapter does not have. Reading and writing it runs no
	// guest code, so H-2 holds.
	mem *Extern

	// canon, realloc and stringEncoding are set only for the **canonical-ABI adapter** (a canon lower),
	// which is dispatched by `callAdapter` rather than `callHost` and is *not* an embedder `HostExtern`.
	// This is the distinction §5 H-2's amendment turns on: the adapter may invoke, on the calling
	// agent's stack, the `realloc` its options name (ordinary guest execution — `Realloc` on the
	// `CanonCaller`), while an embedder host function, dispatched by `callHost`, is handed a plain
	// `Caller` with no way to re-enter the guest. `canon != nil` selects the adapter dispatch.
	//
	// Post-return is deliberately absent: it is a `canon lift` option (definitions.py `canon_lift`
	// runs `opts.post_return` after lifting results), never a `canon lower` one — the wasi imports this
	// adapter serves are lowered, so there is no post-return for it to invoke.
	canon          CanonFunc
	realloc        *Extern
	stringEncoding string

	// scopedArgs is `CanonOptions.ScopedArgs`: this adapter's impl keeps no part of its argument slice past its
	// return, so `callAdapter` lends it one from the calling stack ([ADR 0144]).
	scopedArgs bool
}

// HostExtern makes an `Extern` that satisfies a function import with an embedder's Go function.
//
// **The type is given rather than inferred, because Go's type system cannot spell a wasm functype.**
// `func(*Caller, []Value) ([]Value, error)` is the same Go type for every wasm signature, so the linker
// has nothing to match an import against unless the embedder says what the function's wasm type is. A
// mismatch between `ft` and what `fn` actually reads and returns is caught at the call — `callHost`
// checks the results against `ft` — rather than being trusted.
//
// **A `binary.FuncType` from outside a module may not name type indices**, and that is a named engine
// limit rather than an oversight: a type-index-bearing ref type such as `(ref $t)` is an index into some
// module's type section, a host function has no type section, and `importTypeMismatch`'s func arm
// compares through `internal/validate`'s relation over *two* modules' type spaces. `hostTypeIsLinkable`
// refuses those at link time with their own message. Widening it is the component model's business
// (contract §6), and refusing is what keeps this slice from pre-deciding it.
func HostExtern(ft binary.FuncType, fn HostFunc) Extern {
	return Extern{Kind: binary.ExternFunc, host: &hostFunc{ft: ft, fn: fn}}
}

// HostExternWithMemory makes a host function that lifts and lowers against a given memory rather than
// its declaring instance's memory 0 — the canonical-ABI adapter's shape (ADR 0084). A canon lower runs
// against the memory named in its `(memory $m)` option, but the guest reaches the lowered function
// through a `$imports` trampoline whose own core module has no memory; binding the memory here is what
// lets `Caller.Read`/`Write` reach the guest's arguments. `mem` must be a memory `Extern` (the lower's
// resolved memory); an embedder never needs this constructor, since a plain host import's memory is
// correctly its declaring instance's.
//
// **This is H-2-clean and only the memory half of the options bundle.** Reading and writing the bound
// memory runs no guest code. Binding the lower's `realloc` — which the ABI invokes on the calling
// agent's stack — is `CanonLowerExtern` below, a distinct adapter form (not this constructor) so that an
// embedder `HostExtern` still has no way to re-enter the guest.
func HostExternWithMemory(ft binary.FuncType, fn HostFunc, mem Extern) Extern {
	return Extern{Kind: binary.ExternFunc, host: &hostFunc{ft: ft, fn: fn, mem: &mem}}
}

// CanonFunc is the impl of a canonical-ABI adapter (a canon lower). Unlike a `HostFunc`, it is handed a
// `*CanonCaller`, which can invoke the lower's `realloc` — because the Component Model's lowering calls
// the callee's allocator on the calling agent's stack (§5 H-2's amendment). Its `[]Value` arguments and
// results are the lower's *flattened core* values, as for a `HostFunc`.
type CanonFunc func(*CanonCaller, []Value) ([]Value, error)

// CanonOptions is the canon lower's options bundle, resolved to engine `Extern`s (ADR 0084). Memory and
// Realloc are the memory and `cabi_realloc` the lower names; each is nil when the lower omits it (a
// lower with no result to lower into guest memory needs neither). StringEncoding defaults to utf-8.
// Post-return is intentionally not here: it is a `canon lift` option, not a lower's.
//
// ScopedArgs is not a canon option. It is the binder's statement that the impl reads its argument slice only during
// the call and keeps no part of it, no sub-slice and nothing that captures one, so the engine may lend it a slice of
// the calling stack and take it back when the impl returns ([ADR 0144]). A binding that does not say so gets a slice
// of its own, as every binding did: an impl that keeps its arguments (an async lower hands `onStart`'s to a
// goroutine) must never set it.
//
// [ADR 0144]: ../../docs/decisions/0144-a-canon-calls-caller-is-built-once-per-stack-depth-and-never-written-a-type-its-signature-fixes-is-resolved-once-and-a-served-bodys-buffer-is-pooled.md
type CanonOptions struct {
	Memory         *Extern
	Realloc        *Extern
	StringEncoding string
	ScopedArgs     bool
}

// CanonLowerExtern makes the canonical-ABI adapter extern for a canon lower (ADR 0084, §5 H-2 amended).
// It is **distinct from `HostExtern`**: dispatched by `callAdapter` as guest-adjacent work rather than
// as a blocking host call, and its impl receives a `*CanonCaller` that can `Realloc` — invoking the
// lower's `cabi_realloc` as ordinary guest execution of the calling agent (safepoints honored, faults
// attributed to the guest). An embedder never builds one; the component walk does, from a canon lower's
// resolved options.
//
// **The distinction is H-2's enforcement.** An embedder `HostExtern` is dispatched by `callHost` and
// handed a plain `Caller` with no guest-entry method; only this adapter, dispatched by `callAdapter`,
// carries a `realloc` and a `CanonCaller` that can call it. So the amendment's carve-out reaches exactly
// the engine's own ABI machinery and no embedder function.
//
// **Scope: non-blocking impls only.** `callAdapter` does not park the thread (no `enterBlocked`), on the
// ground that an ABI lower's marshaling is brief and does not block. A host impl that genuinely blocks
// (a real `stdin` read) needs §5 H-1/H-3's blocked machinery this path skips; that is a later concern,
// and the p3 exit's impls (stdio, streams write, exit, the empty-list getters) do not block.
func CanonLowerExtern(ft binary.FuncType, fn CanonFunc, opts CanonOptions) Extern {
	return Extern{Kind: binary.ExternFunc, host: &hostFunc{
		ft:             ft,
		canon:          fn,
		mem:            opts.Memory,
		realloc:        opts.Realloc,
		stringEncoding: opts.StringEncoding,
		scopedArgs:     opts.ScopedArgs,
	}}
}

// ErrHostTrap wraps whatever a host function returned as an error. The guest sees a trap; the
// embedder's own error is joined with `%w` so `errors.Is(err, context.Canceled)` still answers on a
// cancelled call, which is what `h3-shutdown-interrupts-a-parked-agent` reads.
var ErrHostTrap = errors.New("host function trapped")

// ErrHostSignature reports a host function that returned something other than what its declared
// `binary.FuncType` promises. An engine-side refusal rather than a trap: nothing is wrong with the
// module, and blaming the guest for an embedder's arity error is the mistake `tableFor`'s rule names.
var ErrHostSignature = errors.New("host function result does not match its declared type")

// ErrClosed reports an operation on an instance `Close` has terminated. Terminal by construction —
// there is no `Resume` counterpart, because §5 H-3's shutdown is a teardown and §3 SP-4's stop is a
// pause. That distinction is Scott's own correction on the #646 review (recorded at
// [#602](https://github.com/scttfrdmn/burroughs/issues/602)): *"A pause must not disturb a blocked host
// call; a teardown must interrupt it."*
var ErrClosed = errors.New("instance is closed")

// ErrCloseDeadline reports a `Close` that could not bring the instance to quiescence within
// `closeQuiesceInterval` — contract §2 T-5.4's *"reported as shutdown's error"*.
//
// **Distinct from `ErrStopDeadline` because the two say different things about what to do next.** A stop's
// expiry leaves a world that `Resume` puts back; this one leaves a world with no next call at all — the
// instance is closed, its threads are marked terminal, and nothing the embedder can do will end the thing
// that is not cooperating. It is a report, not a state to recover from.
var ErrCloseDeadline = errors.New("burroughs: close deadline expired before the instance fell quiet")

// callHost runs a host function with the arguments already on the shared operand stack, and leaves its
// results there — `invoke`'s contract with none of `invoke`'s frame.
//
// # The three things that happen around the embedder's function, and why each is not optional
//
// **The boundary crossings.** `leaveGuest` out and `enterGuest` back, which is §4 B-MM-1's release edge
// and its acquire edge for *"host-call return"* — the site B-MM-1 names **first** and the engine has not
// had (grave #645). Unannotated, so sequentially consistent under B-MM-4's convention in `boundary.go`.
//
// **The blocked mark.** `enterBlocked` and `leaveHostCall`, which is `leaveBlocked` ending the `Caller` as well
// (`hosttouch.go`, [ADR 0155]): the same pair `memory.atomic.wait` uses, and the line that makes three litmus
// rows true rather than hoped for. SP-1's predicate counts a caller as
// stopped when it is `blocked` or `parked` (ADR 0067's `callers` denominator, [ADR 0074]'s numerator): the
// guest frame that made this call is still counted as a caller, so **without the mark a thread parked in an
// embedder's `select` reads to `Stop` as running guest code** and the stop waits out its whole deadline.
// With it, SP-2 counts the parked thread as stopped without waking it, which is SP-4's requirement in the
// same clause. `enterBlocked` also parks first when a stop is already
// in flight, so a host call cannot *begin* during a stop.
//
// **The closed check.** A `Close`d instance refuses to begin a host call, because `Close` returns when
// every in-flight call has returned and a call admitted after that would be outside the wait it just
// completed — `admit`'s indivisibility argument, one subject over.
//
// # An embedder panic tears three of those four, and the guard cannot see it — #650
//
// Only `endHostCall` is `defer`red. The two crossings are straight-line because `enterGuest` must be
// established *before* `pushHostResults` touches guest state and a `defer` would run it after; the blocked
// mark is straight-line beside it, and `enterCall`/`leaveCall` one layer out are straight-line for a
// **measured** reason recorded at their own site (a second `defer` there took `defer leaveGuest()` off the
// open-coded path — ADR 0067). So a panic out of `h.fn` skips `leaveHostCall`, `enterGuest`, and
// `leaveCall`.
//
// **And `blocked` and `callers` leak *together*, which is why nothing fires.** `Stop`'s walk panics on
// `blocked > callers`; here both are one too high, so `atSafepointLocked` reads `parked+blocked >= callers`
// — SP-1's *stopped* — on a thread that is executing nothing. An embedder that
// recovers the panic above its own `Invoke` then has a live instance whose next `Stop` returns `nil` while
// that thread is free to re-enter the guest. A silent §3 SP-2 breach, and the boundary counter left odd
// beside it.
//
// **What this slice changed is the trigger, not the mechanism.** The straight-line pairs are older than
// #602; what is new is that embedder code runs inside the interpreter's own call frames at all, so a panic
// can now originate inside a crossing and be recovered by the party that raised it. Before host functions
// a panic here meant an engine bug and process death, which has no state to corrupt afterwards.
//
// Filed with its four options rather than repaired in this slice, because every candidate either pays
// 0067's measured cliff or changes what an embedder observes:
// [#650](https://github.com/scttfrdmn/burroughs/issues/650).
//
// # Why the results are checked and the arguments are not
//
// The validator has already agreed the *guest* passes what the import declares, so the arguments on the
// stack are the declared parameters by construction. Nothing has agreed anything about what an
// embedder's Go function returns, and a host function returning two values where its type declares one
// would corrupt the caller's operand stack exactly as a wasm callee doing so would — which is why
// `invoke` checks its callee's arity too, and for the same reason.
//
// [ADR 0074]: ../../docs/decisions/0074-stop-waits-on-sp-1s-own-predicate-over-the-caller-marks-because-an-arrival-is-a-caller-and-the-protocol-named-neither-end-of-it.md
// [ADR 0155]: ../../docs/decisions/0155-a-host-functions-guest-memory-access-waits-out-a-stop-round-while-its-host-call-is-open-because-a-plain-host-call-holds-its-blocked-mark-across-the-access.md
func (in *Instance) callHost(h *hostFunc, st *stack) error {
	t := st.t
	// **The world comes from the thread and not from `in`**, and the two differ on a cross-instance
	// call: see `thread.world` for why the counter and the cancellation have to have one subject.
	w := t.world()
	if w == nil {
		// Unreachable as an engine fact — every thread that can reach a guest body was `register`ed or
		// `admit`ted, and `addLocked` is the one place membership is established — and reported rather
		// than dereferenced, per grave 0003's rule for an invariant a caller could break later. A panic
		// here would name the crash site instead of the invariant.
		return fmt.Errorf("%w: a host call on a thread no world admitted (world.addLocked)", ErrEngineInvariant)
	}
	if err := w.beginHostCall(); err != nil {
		return err
	}
	// **One `defer`, doing two jobs, because a second one is a measured cliff** — ADR 0070, and 0067's
	// number is what makes the shape rather than the flag the interesting part. `embedderRunning` is true
	// across exactly `h.fn` and nowhere else, which is what makes the repair unable to fire on the
	// argument-marshalling error return below: on that path no crossing has been left open and no mark
	// set, and an unconditional repair here would take `blocked` to -1.
	embedderRunning := false
	var c *Caller
	defer func() {
		if embedderRunning {
			// `unmarkHostCall` and not `leaveHostCall`: no park on an unwinding thread, argued at
			// `unmarkBlocked`. It ends `c` as well, so a `Caller` the panicking function handed out is ungated
			// from here on, as every other exit leaves it. `enterGuest` closes the excursion this frame opened,
			// so the crossing count is even again by the time `invokeIndex`'s own `defer leaveGuest()` runs above us.
			t.unmarkHostCall(c)
			enterGuest()
		}
		w.endHostCall()
	}()

	args, err := hostArgs(st, h.ft.Params)
	if err != nil {
		return err
	}

	// `in` and not `t`, and the neighbouring line is why the distinction is worth a comment: the world
	// three lines up comes from the *thread*, because cancellation follows the running agent, while
	// memory 0 comes from the *declaring instance*, because an index space belongs to the module that
	// wrote the import. `Caller`'s own comment argues both directions at length.
	mem, memErr := in.hostMemory()
	if h.mem != nil {
		// A memory-bound host function (the canon-lower adapter) lifts/lowers against the memory named
		// in its options, not the declaring instance's — the guest reaches it through a memory-less
		// trampoline (ADR 0084). Reading/writing this memory runs no guest code, so H-2 is untouched.
		if h.mem.mem != nil {
			mem, memErr = h.mem.mem, nil
		} else {
			mem, memErr = nil, fmt.Errorf("%w: a memory-bound host function's bound memory is nil", ErrEngineInvariant)
		}
	}
	// **`agent` is what makes the mark below safe to hold across the function's accesses**: grave #1488,
	// [ADR 0155]. The mark tells `Stop` this thread is at a safepoint for the whole of `h.fn`, and §3 SP-2 then requires
	// that it touch no guest memory until it re-enters through a boundary that observes the stop. The poll in
	// `leaveHostCall` was that boundary for the return, and nothing was for an access `h.fn` made before returning:
	// `poll_oneoff`'s event count after its timer, and `fd_read`'s bytes, landed while a stop was held. Each access
	// through `c` now waits out a round at `beginTouch`, and every exit below ends `c` (`unmarkHostCall`), so a
	// retained one is ungated after the call.
	c = &Caller{ctx: t.context(), tid: t.threadID(), mem: mem, memErr: memErr, agent: t}

	leaveGuest()
	t.enterBlocked()
	embedderRunning = true
	results, callErr := h.fn(c, args)
	embedderRunning = false
	// **`enterGuest` comes before `leaveHostCall`, and the order is a repair rather than a tidy-up.**
	// `leaveHostCall` polls, and after [ADR 0071] a poll can *terminate* the thread — `Close` during a host
	// call is the ordinary way to reach it: the context is cancelled, the embedder returns here, and the
	// safepoint this poll reaches is terminal. With the calls the other way round the sentinel would unwind
	// with the excursion still open: `leaveGuest` above would have no `enterGuest` to pair with, and
	// `invokeIndex`'s `defer leaveGuest()` would run on top of it. The `defer` above cannot repair it
	// either, because `embedderRunning` is already false by then — correctly, since `h.fn` has returned.
	//
	// Closing the crossing first is also the reading `parkAtSafepoint` already documents for an ordinary
	// stop: a parking thread *"never leaves: it is already inside the crossing `Invoke` opened"*, which was
	// true of every other park site and not of this one.
	enterGuest()

	// **A trap unmarks without polling, so a shutdown cannot overwrite §5 H-3's own answer.**
	//
	// This is the one branch where the two clauses want different words for the same event. H-3 says a call
	// interrupted by shutdown *"must not return success"* and the mechanism is the embedder returning
	// `ctx.Err()`, which arrives here as `callErr` and becomes an `ErrHostTrap` wrapping
	// `context.Canceled` — the identity `TestCloseCancelsTheHostCallsContextAndWaitsForItToReturn` reads.
	// T-5.4 says shutdown ends the thread, and after [ADR 0071] the poll below is where that happens. Run
	// in that order, the terminal unwind discards `callErr` and the embedder is told `ErrTerminated` for a
	// call that had already told it *why* — the specific cause replaced by the generic one.
	//
	// So the trap path takes `unmarkHostCall`, which is **ADR 0070's argument with "panic" replaced by
	// "trap"**: SP-2's second half — *"cannot touch guest memory until it re-enters through a boundary that
	// observes the stop"* — has no subject on a thread that touches no guest memory on its way out. A trap
	// is terminal for the invocation in this engine (the exception-handling family is validated and not
	// executed), so what follows is `defer`s and returning frames.
	//
	// **The thread still ends, and that is what keeps T-5.4 true rather than merely unbroken.** `exitReq`
	// and `stopReq` stay set, so a thread that somehow does execute guest code again terminates at its
	// next safepoint; a spawned one reaches `retire` with this trap as its record; the embedder's own gets
	// this error back out of `Invoke`. Skipping the poll defers the termination, it does not decline it.
	if callErr != nil {
		t.unmarkHostCall(c)
		return fmt.Errorf("%w: %w", ErrHostTrap, callErr)
	}
	t.leaveHostCall(c)

	return in.pushHostResults(st, h.ft.Results, results)
}

// callAdapter dispatches a canonical-ABI adapter (a canon lower) as **guest-adjacent** work (ADR 0084,
// §5 H-2 amended), distinct from `callHost`. It does not park the thread: an ABI lower's marshaling is
// brief and does not block, and the `realloc` it may invoke through the `CanonCaller` is ordinary guest
// execution that polls at frame entry — so a Stop parks the agent *inside* realloc and a Close
// terminates it there, both attributed to the guest. The thread is already a caller (the adapter is
// reached from `call_indirect` mid-guest-run), so `Stop`'s predicate stays unsatisfied while the adapter
// runs, exactly as for any stretch of guest code between safepoints.
//
// `beginHostCall`/`endHostCall` are kept — the closed-instance guard, and Close's quiescence accounting
// (a terminal `realloc` unwinds through the `defer`, releasing Close's wait) — but `enterBlocked` and
// `leaveGuest` are not: the adapter never leaves guest execution, so there is no blocked mark to restore
// on a terminal unwind. That absence is why this path, rather than a reentrant fold into `callHost`, is
// the safe shape.
func (in *Instance) callAdapter(h *hostFunc, st *stack, depth int) error {
	t := st.t
	w := t.world()
	if w == nil {
		return fmt.Errorf("%w: an adapter call on a thread no world admitted (world.addLocked)", ErrEngineInvariant)
	}
	if err := w.beginHostCall(); err != nil {
		return err
	}
	defer w.endHostCall()

	// **A scoped binding's arguments are lent from the stack, and every other binding's are its own** ([ADR
	// 0144]). An impl may keep its argument slice past its return: an async lower hands `onStart`'s parameters,
	// a sub-slice of it, to a goroutine. Which impls keep theirs is not enumerated, so a lent window is only for
	// a binding whose `CanonOptions.ScopedArgs` says its impl keeps none, and it is given back as soon as the
	// impl returns, whatever it returns. A realloc's calls take windows above it.
	//
	// NEUTER, run (2026-11-30, darwin/arm64): make the slice for a scoped binding too, and
	// TestAWarmCanonCallAllocatesNoCallerOrArguments reads 1.00 allocations a call.
	var args []Value
	argMark := -1
	if h.scopedArgs {
		args, argMark = st.lendArgs(len(h.ft.Params))
	} else {
		args = make([]Value, len(h.ft.Params))
	}
	if err := hostArgsInto(st, h.ft.Params, args); err != nil {
		st.giveArgs(argMark)
		return err
	}

	mem, memErr := in.hostMemory()
	if h.mem != nil {
		if h.mem.mem != nil {
			mem, memErr = h.mem.mem, nil
		} else {
			mem, memErr = nil, fmt.Errorf("%w: a canon lower's bound memory is nil", ErrEngineInvariant)
		}
	}
	cc := st.canonCaller(t.context(), t.threadID(), mem, memErr, h.realloc, h.stringEncoding, t, depth)

	results, callErr := h.canon(cc, args)
	st.giveArgs(argMark)
	if callErr != nil {
		return fmt.Errorf("%w: %w", ErrHostTrap, callErr)
	}
	return in.pushHostResults(st, h.ft.Results, results)
}

// canonCaller is the caller for a canon call at `depth` on this stack with these inputs: the one the last canon
// call at that depth built, if its inputs are these, or a new one, which takes the depth's slot ([ADR 0144]).
//
// # A caller is never written after it is built, and that is what makes reusing one safe
//
// A `CanonCaller` outlives its call by design: a future's and a stream's ends, a host stream copy and a served
// response store the one they were handed, and read and write guest memory through it when a completion comes,
// often on another agent or a host goroutine. A caller reused by writing into it would hand a stored one the next
// call's stack, depth, memory and realloc, with no error. So a slot is only ever *replaced*: the caller it held is
// left as it was, to whoever stored it, and a reused caller is one whose every field is what a new one would have
// had.
//
// **The key is every input `newCanonCaller` takes.** The slot fixes two, the stack and the depth, and the other
// five are compared. So a field added to `CanonCaller` or `Caller` must be added to the comparison, or two calls
// that differ in it would share a caller. `Caller.agent` and `Caller.ended` are not inputs: `newCanonCaller` takes
// neither, so every canon caller's are nil and false, and no two calls differ in them (ADR 0155). A call whose memory came with an error builds its own caller and takes no
// slot, because comparing it would compare error values. The context is compared as an interface, which is sound
// because a thread's is `context.WithCancel`'s or `context.Background()` (`thread.context`), and both are comparable.
//
// **Nothing compares two callers by identity**, so a call that reuses one cannot be told from a call that built it.
//
// **A realloc's calls are at deeper depths**, since the realloc's frame is entered at the adapter's depth and its
// calls are made one deeper, so a re-entry on this stack does not take the adapter's slot. It could not change the
// adapter's caller if it did: replacing a slot writes no caller.
//
// NEUTERS, each run (2026-11-30, darwin/arm64) and each failing a different witness:
//   - build a new caller on every call: TestAWarmCanonCallAllocatesNoCallerOrArguments reads 1.00 allocations a call,
//     and TestACanonCallersKeyIsEveryInputItsConstructorTakes says the same inputs built a second caller;
//   - compare the memory alone: the key witness's context, thread id, realloc and thread rows each reuse the slot's
//     caller, and every other witness passes, since none varies another input at one depth;
//   - write a new caller into the slot's old one rather than replacing the slot: TestAStoredCanonCallerKeepsItsFields
//     reads every caller `keep` stored naming `other`'s realloc;
//   - one slot for the whole stack, written in place: TestAReentryThroughReallocKeepsTheAdaptersCallerAndArguments
//     reads each outer adapter's caller at its nested call's depth;
//   - the slots shared by every stack, as a store on the thread or the binding would be:
//     TestConcurrentCanonCallsOnOneInstanceShareNothing traps "unreachable" in most of its agents, each having read
//     another agent's context, and under -race reports a data race in this function.
//
// [ADR 0144]: ../../docs/decisions/0144-a-canon-calls-caller-is-built-once-per-stack-depth-and-never-written-a-type-its-signature-fixes-is-resolved-once-and-a-served-bodys-buffer-is-pooled.md
func (s *stack) canonCaller(ctx context.Context, tid ThreadID, mem *memory, memErr error, realloc *Extern, enc string, t *thread, depth int) *CanonCaller {
	if memErr != nil {
		return newCanonCaller(ctx, tid, mem, memErr, realloc, enc, t, s, depth)
	}
	if depth < len(s.canonCallers) {
		if c := s.canonCallers[depth]; c != nil && c.mem == mem && c.memErr == nil && c.realloc == realloc &&
			c.enc == enc && c.t == t && c.tid == tid && c.ctx == ctx {
			return c
		}
	}
	for len(s.canonCallers) <= depth {
		s.canonCallers = append(s.canonCallers, nil)
	}
	c := newCanonCaller(ctx, tid, mem, memErr, realloc, enc, t, s, depth)
	s.canonCallers[depth] = c
	return c
}

// minArgRegion is the first array a stack's argument region gets, in values: a scoped binding takes one or two.
const minArgRegion = 8

// lendArgs reserves the next n values of the stack's argument region for a scoped binding's arguments, and returns
// them with the mark `giveArgs` gives them back to ([ADR 0144]). It is `takeLocals`'s design over `Value`s: the
// window is a three-index slice, so no append through it reaches the next window, and growing the region makes a new
// array and copies nothing, since a live window stays in whichever array was current when it was taken. A `Value`
// holds no pointer, so a window left in an old array keeps nothing alive. `hostArgsInto` writes every value in it.
//
// **A panic through the call skips the give-back**, as it skips a frame's (`popCall`), and for ADR 0143's reason that is
// sound: every `recover` on a non-test path ends the run whose stack it unwound, so the stack is never run again.
//
// NEUTER, run (2026-11-30, darwin/arm64): lend every window from the bottom of the region, and
// TestAReentryThroughReallocKeepsTheAdaptersCallerAndArguments reads each nesting adapter's arguments, after its
// re-entries, as a call above it left them: lower(2) reads (1, 107) where it was entered with (2, 207).
//
// [ADR 0144]: ../../docs/decisions/0144-a-canon-calls-caller-is-built-once-per-stack-depth-and-never-written-a-type-its-signature-fixes-is-resolved-once-and-a-served-bodys-buffer-is-pooled.md
func (s *stack) lendArgs(n int) (args []Value, mark int) {
	mark = len(s.argRegion)
	end := mark + n
	if end > cap(s.argRegion) {
		s.argRegion = make([]Value, mark, max(2*cap(s.argRegion), end, minArgRegion))
	}
	s.argRegion = s.argRegion[:end]
	return s.argRegion[mark:end:end], mark
}

// giveArgs gives back the window `lendArgs` lent at mark. A mark below zero is a binding that was lent nothing.
func (s *stack) giveArgs(mark int) {
	if mark >= 0 {
		s.argRegion = s.argRegion[:mark]
	}
}

// CanonCaller is what a canonical-ABI adapter's impl is told about its call: everything a `Caller` is
// (bound guest memory, context, thread identity), plus the ability to invoke the lower's `realloc` as
// guest execution. It is the type §5 H-2's amendment authorizes to re-enter the guest, and an embedder
// `HostFunc` never receives one — that is how the carve-out stays confined to the engine's own ABI
// machinery.
//
// **Nothing writes a `CanonCaller` after `newCanonCaller` returns it**, and `stack.canonCaller` depends on it: a
// caller is reused by every canon call at its depth on its stack whose inputs are its own ([ADR 0144]). The `Caller`
// is embedded by value, so a caller is one object; it was a pointer, and so two.
//
// [ADR 0144]: ../../docs/decisions/0144-a-canon-calls-caller-is-built-once-per-stack-depth-and-never-written-a-type-its-signature-fixes-is-resolved-once-and-a-served-bodys-buffer-is-pooled.md
type CanonCaller struct {
	Caller
	realloc *Extern
	// enc is the lower's `string-encoding` (CanonOptions.StringEncoding, #1663), which every string the adapter
	// reads from or writes to the caller's memory is read and written in. "" is the canonopt's default, utf8.
	enc   string
	t     *thread
	st    *stack
	depth int
}

// StringEncoding is the canon lower's `string-encoding` canonopt, by its text name: "", "utf8", "utf16" or
// "latin1+utf16" (#1663).
func (c *CanonCaller) StringEncoding() string {
	if c == nil {
		return ""
	}
	return c.enc
}

// newCanonCaller builds the canonical-ABI adapter's caller. `callAdapter` (through `stack.canonCaller`) and the test
// harness (NewCanonCallerForTest) both go through it, so a test drives the *same* caller shape production does —
// same options bundle, same memory binding — rather than a parallel convenience constructor that could
// pass tests against a caller no guest produces.
func newCanonCaller(ctx context.Context, tid ThreadID, mem *memory, memErr error, realloc *Extern, enc string, t *thread, st *stack, depth int) *CanonCaller {
	return &CanonCaller{
		Caller:  Caller{ctx: ctx, tid: tid, mem: mem, memErr: memErr},
		realloc: realloc,
		enc:     enc,
		t:       t,
		st:      st,
		depth:   depth,
	}
}

// NewCanonCallerForTest builds a CanonCaller over a fresh memory of `minPages` pages, via the SAME
// construction `callAdapter` uses (newCanonCaller), for tests of canon-lower adapters in other packages.
// The memory binding is the production one; `t`/`st`/`realloc` are nil, which are exercised only by
// `Realloc` and the blocking path — so a lower whose marshaling reaches those is out of this harness's
// scope, and a scalar retptr write (the async-lower sync-resolving arm's cases) is fully faithful. Read
// and Write (the embedder methods) inspect and seed the memory for assertions.
func NewCanonCallerForTest(minPages uint32) (*CanonCaller, error) {
	mem, err := newMemory(binary.Memory{Limits: binary.Limits{Min: uint64(minPages)}})
	if err != nil {
		return nil, err
	}
	return newCanonCaller(context.Background(), 0, mem, nil, nil, "", nil, nil, 0), nil
}

// Realloc invokes the canon lower's `cabi_realloc(orig_ptr, orig_size, align, new_size) -> i32` on the
// calling agent's stack and returns the pointer it yields — the Component Model's allocation during a
// lower (definitions.py `cx.allocate` → `cx.opts.realloc`), called even for a zero-length list. It runs
// as ordinary guest execution: the invoked frame polls at entry, so a Stop parks the agent inside
// realloc and a Close terminates it there (the `threadTerminated` unwind reaches `invokeIndex`'s
// recover, so the call reports `ErrTerminated` — guest work, not host code).
// ContextGet reads the calling agent's async context slot i (gate:async increment 4, canon context.get).
// The storage is per-caller — on the agent's own stack — so concurrent agents do not share it; an unset
// slot reads 0 (the stack's zero value). Slot i must be in range or it traps, mirroring the model's
// `assert(i < len(thread.storage))`.
func (c *CanonCaller) ContextGet(i uint32) (uint32, error) {
	if c.st == nil {
		return 0, fmt.Errorf("%w: context.get on a caller with no stack", ErrUnsupportedOp)
	}
	if int(i) >= len(c.st.ctxSlots) {
		return 0, &Trap{Reason: fmt.Sprintf("context slot %d out of range (%d slots)", i, len(c.st.ctxSlots))}
	}
	return c.st.ctxSlots[i], nil
}

// ContextSet writes the calling agent's async context slot i (canon context.set). Same per-caller storage
// and bounds as ContextGet.
func (c *CanonCaller) ContextSet(i, v uint32) error {
	if c.st == nil {
		return fmt.Errorf("%w: context.set on a caller with no stack", ErrUnsupportedOp)
	}
	if int(i) >= len(c.st.ctxSlots) {
		return &Trap{Reason: fmt.Sprintf("context slot %d out of range (%d slots)", i, len(c.st.ctxSlots))}
	}
	c.st.ctxSlots[i] = v
	return nil
}

// CMThreadIndex reads the calling agent's component-model Thread index, and reports whether one has been
// allocated. **Zero is the unallocated answer rather than a valid index**, because the reference reserves
// index 0 — `Table.array` begins as `[None]` — so no Thread can hold it and the sentinel costs no flag.
//
// Per-stack for `ContextGet`'s reason: the model numbers Threads, and the per-caller unit here is the
// stack rather than the `thread` object, which concurrent callers share.
func (c *CanonCaller) CMThreadIndex() (uint32, bool) {
	if c.st == nil {
		return 0, false
	}
	return c.st.cmThreadIdx, c.st.cmThreadIdx != 0
}

// There is deliberately no setter. `SetCMThreadIndex` existed for one slice, while the component package
// allocated the index lazily from inside the `thread.index` built-in — and that laziness was the cause of
// a leak: the index landed on the stack, the stack died with the call, and nothing ever freed the table
// entry, so successive calls on one instance read 1, 2, 3 instead of 1, 1, 1. Allocation moved to call
// entry, where the free has an obvious home, and the setter lost its only caller. **Removed rather than
// kept for a later slice**, because a setter here is a second way to establish a value the carrier
// already establishes, and the reference writes `thread.index` exactly once per Thread.

func (c *CanonCaller) Realloc(origPtr, origSize, align, newSize uint32) (uint32, error) {
	if c.realloc == nil {
		return 0, fmt.Errorf("%w: this canon lower declared no realloc option", ErrUnsupportedOp)
	}
	if c.depth >= callBudget {
		return 0, trapExhaustion
	}
	// A host-function realloc is valid in the component model and beyond this engine, which calls realloc as
	// guest code on the caller's stack. So it is unsupported, reported when it is reached (#1134 class C). It
	// is answered before `resolveCall`, because a host extern has no owner to resolve through.
	if c.realloc.host != nil {
		return 0, fmt.Errorf("%w: a canon lower's realloc is a host function", ErrUnsupported)
	}
	target, err := c.realloc.owner.resolveCall(c.realloc.fnIdx)
	if err != nil {
		return 0, err
	}
	if target.host != nil {
		return 0, fmt.Errorf("%w: a canon lower's realloc resolves to a host function", ErrUnsupported)
	}
	ft, err := target.inst.funcType(target.fn)
	if err != nil {
		return 0, err
	}
	// The component walk refuses a mistyped realloc before instantiation (`component.ErrCanonOptionInvalid`),
	// so reaching this is the engine's failure, not the component's.
	if len(ft.Params) != 4 || len(ft.Results) != 1 {
		return 0, fmt.Errorf("%w: cabi_realloc declares %d params and %d results, want 4 and 1",
			ErrEngineInvariant, len(ft.Params), len(ft.Results))
	}
	c.st.pushI32(int32(origPtr))
	c.st.pushI32(int32(origSize))
	c.st.pushI32(int32(align))
	c.st.pushI32(int32(newSize))
	// **may_leave is false for the call (#990)**: the reference's `LiftLowerContext.reallocate` sets
	// `inst.may_leave = False` around it, so a canon built-in or lowered import the realloc calls traps.
	// The realloc runs on this stack, so the built-ins it calls see the mark through `MayLeave`.
	//
	// **And its context storage is its own, starting at zero** (grave #1260, ADR 0119). The reference does not call the
	// realloc inside the caller's thread: `reallocate` lifts it and invokes it as a call of its own
	// (def:LiftLowerContext.reallocate:"self.inst.store.invoke(realloc, on_start, on_resolve)"), which runs on
	// a new Thread whose context starts [0, 0]. A `wasm32-wasip3` std guest depends on that: its realloc is
	// wrapped in task hooks that switch the shadow stack pointer, context slot 0, to a scratch stack on entry
	// and set it to 0 on exit, which is right for a fresh context and, run on the caller's, left the caller's
	// stack pointer at 0, so its next frame stored below address 0 and trapped. The caller's slots are saved
	// and restored around the call, whatever it returns.
	//
	// NEUTER THIS (run realloc over the caller's slots, removing both the zeroing and the restore), and
	// internal/component's TestP3SysMatchesWasmtime traps out of bounds after its first get-random-bytes,
	// and TestReallocRunsWithItsOwnContext reads 0xdead << 16 | 12345 where wasmtime reads 12345 << 16 | 0.
	// Removing the zeroing alone, or the restore alone, fails the second as well.
	//
	// **The realloc runs a nested driver whose floor is a barrier record** (ADR 0162, `recBarrier`): it runs
	// under a host call, so its records sit above the adapter's caller's with this function's Go frames between
	// them, and its driver ends at the barrier, popping them before this returns. Since F3 (#1523) the kind is a
	// parameter of the push. Until then it was said through a stack field, `floorKind`, which the push cleared and
	// this cleared too, so an invoke that refused before its push left no kind for the stack's next one: a
	// parameter leaves nothing to clear.
	//
	// **On a continuation's fiber, the nested driver counts itself there while it runs** (ADR 0164 (f)), so a
	// suspend's handler search stops at that continuation rather than capture this function's Go frames. The driver
	// ends on the fiber it began on: everything it resumed has finished, suspended back to it or unwound through it
	// by then. The count is here and not in `invoke`, because nested drivers are two, this and a compiled call's
	// import call (`CallImport`, under `gate:compiler`, which counts itself the same way), and `invoke` is every
	// `Invoke`'s path. This sentence called this the one nested driver until the compiler tier's imports slice (ADR
	// 0204). E1's first build counted in `invoke`, eight instructions there, and its A/B on #1526 broke a
	// null forecast at invokebench `Empty` +2.10% (p=0.035), a line the frame loop's arm and `popCall` were also on
	// (ADR 0164's postscript).
	if w := c.t.world(); w != nil {
		w.reallocEntries.Add(1) // `world.reallocEntries`, §5 H-2's count
	}
	saved := c.st.ctxSlots
	c.st.ctxSlots = [2]uint32{}
	c.st.mayNotLeave++
	k := c.st.cont
	if k != nil {
		k.barriers++
	}
	err = target.inst.invoke(target.fn, ft, c.st, c.depth, recBarrier)
	if k != nil {
		k.barriers--
	}
	c.st.mayNotLeave--
	c.st.ctxSlots = saved
	if err != nil {
		return 0, err
	}
	return uint32(c.st.popNum()), nil
}

// Poll is the calling agent's safepoint poll, for host code that runs on the agent's thread for as long as
// its data takes: ADR 0103's sync adapter copies (contract §3 SP-1, ADR 0104). It is the poll a back-edge
// takes, so a `Stop` parks the agent here and a `Close` terminates it here, by the same sentinel unwind a
// guest frame's poll raises.
//
// **It must not be called inside `Blocking`'s fn.** A blocking agent already holds a blocked mark, so parking
// it too would count one caller twice in `atSafepointLocked`. The adapter copies before `Blocking` and after
// it, never inside. A caller with no thread (a test harness's) has nothing to poll.
func (c *CanonCaller) Poll() { c.t.poll() }

// MayLeave reports the reference's `may_leave` for this call (#990): false while the call is nested inside
// a `cabi_realloc`, where the reference traps every canon built-in but five and every `canon_lower`. The
// component package checks it at each of those. A caller with no stack (a test harness's) may leave.
func (c *CanonCaller) MayLeave() bool { return c.st == nil || c.st.mayNotLeave == 0 }

// Blocking runs fn as a blocking excursion of the calling agent — the §5 H-1/H-3 path, now on the canon
// adapter. For fn's duration the agent is marked blocked (parked, and a concurrent Stop sees it at a
// safepoint; H-1: only this agent, siblings run); on return the mark is cleared and the thread polls, so
// a Close that raced fn terminates the agent here (`threadTerminated` → the call reports `ErrTerminated`,
// H-3).
//
// **The H-3 bound is the wake's poll, not mid-fn, unless fn waits on the context.** An fn that selects on
// `c.Context().Done()` is cancelled *during* the block; an fn that does not — a direct blocking `Read` — is
// cancelled only at the poll *after* it returns, and a source that never returns holds Close until it does. So H-1
// holds unconditionally, and H-3 mid-fn only for an fn that waits on the context.
//
// Every component wait that can wait outside the engine does, since ADR 0159 (grave #1502): WASI 0.2's
// `blockingRead` reads through preview 1's read stream (`wasi.ReadStream`), a stdio write whose writer can block
// writes through its write stream (`wasi.WriteStream`), and WASI 0.3's `open-at` of a target that can block opens
// through `wasi.OpenOffAgent`. Each makes the call on a goroutine of its own and waits on the outcome and on the
// context, the sites ADR 0157 (grave #1492) and ADR 0158 (grave #1499) authorised for preview 1's `fd_read`,
// `fd_write` and `path_open`, which the goroutine census (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`)
// names. `blockingRead` read its source directly inside fn until then, and kept the poll's bound. Preview 1's reads
// of a regular file keep it, and they are a disk's.
//
// WASI 0.3's stdin is a site of its own (internal/component's stream producer, ADR 0122), and it does not read
// through Blocking: its Read runs on a goroutine of its own, so the guest suspends on a waitable set instead,
// and Close abandons a Read that never returns rather than waiting for it. What the abandoned goroutine reads
// is discarded. ADR 0158's census (`TestEveryBlockingHostCallIsInterruptibleByShutdown`) says, for each component
// wait, how Close reaches it.
//
// **The calling agent's own realloc and post-return must not run inside fn.** The adapter lifts before
// Blocking and lowers after it returns; guest allocation *in the caller's instance* while the agent is in the
// blocked state is the reentrancy-while-blocked hazard the Model-2 adapter avoids by never blocking during the
// lower (#694/#715 registered assertion). **Another instance's code may run inside fn**: a sync
// cross-component callee and its `post-return` do (ADR 0104's amendment of 2026-10-18). The callee has its own
// memory, so nothing in the span writes the caller's, and a callback into the caller is a new entry that polls
// at its first frame.
// The crossing/blocked pair here is balanced (leaveGuest+enterBlocked … enterGuest+leaveBlocked), the
// same order `callHost` uses, so `callAdapter`'s own accounting is untouched.
//
// **The excursion holds a timer that never fires** (#1303, ADR 0128), so a wait nothing can ever wake leaves
// the host blocked, as the pin and wasmtime 49.0.3 do, rather than ended by Go's deadlock detector. It is held
// here rather than at each wait because every canon function's wait is inside this call (H-1), so a wait added
// later holds it without anyone having to remember it. It changes nothing about how fn waits or wakes. A defer
// stops it, so the sentinel panic a termination raises from the poll in `leaveBlocked` stops it too.
//
// NEUTER: drop the two lines below, and the unwakeable-wait arm of TestAnUnwakeableWaitHangsThroughBurroughsRun,
// and of the library test, ends with exit 2 and "fatal error: all goroutines are asleep - deadlock!" on stderr.
func (c *CanonCaller) Blocking(fn func() error) error {
	leaveGuest()
	c.t.enterBlocked()
	awake := holdHostAwake()
	defer awake.Stop()
	err := fn()
	enterGuest()
	c.t.leaveBlocked()
	return err
}

// hostArgs takes the declared parameters off the shared stack, innermost last.
//
// **Popped in reverse and filled in place**, because the stack's top is the *last* argument: reading
// forward and appending would hand the host its arguments backwards, which is invisible for a
// one-argument function and for any function whose parameters are all the same value.
func hostArgs(st *stack, params []binary.ValType) ([]Value, error) {
	args := make([]Value, len(params))
	if err := hostArgsInto(st, params, args); err != nil {
		return nil, err
	}
	return args, nil
}

// hostArgsInto is `hostArgs` into a slice the caller supplies, which is `len(params)` long: the embedder's fresh one,
// or a scoped canon binding's window lent from the stack ([ADR 0144], `callAdapter`).
//
// [ADR 0144]: ../../docs/decisions/0144-a-canon-calls-caller-is-built-once-per-stack-depth-and-never-written-a-type-its-signature-fixes-is-resolved-once-and-a-served-bodys-buffer-is-pooled.md
func hostArgsInto(st *stack, params []binary.ValType, args []Value) error {
	for i := len(params) - 1; i >= 0; i-- {
		p := params[i]
		switch {
		case p.IsRef():
			if err := st.needRef(1); err != nil {
				return err
			}
			args[i] = fromRef(st.popRef(), p)
		case p == binary.V128:
			if err := st.needNum(1); err != nil {
				return err
			}
			hi, lo := st.popV128()
			args[i] = Value{Type: p, Bits: lo, Hi: hi}
		default:
			if err := st.needNum(1); err != nil {
				return err
			}
			args[i] = Value{Type: p, Bits: st.popNum()}
		}
	}
	return nil
}

// pushHostResults puts the host's results on the shared stack in declaration order, having first
// checked that they *are* its results.
//
// # A result is checked exactly as `invokeIndex` checks a parameter, and for the same measured reason
//
// A host result travels **inward** — from outside the engine to the guest — which is the direction
// `invokeIndex`'s *parameters* travel, not the direction its results do. So this borrows that loop's
// discipline rather than the outward one's, and specifically it compares a reference by **subtyping**
// (`typeOfRef` + `matchRefType`) rather than by type identity. Identity is wrong in the two directions
// `invokeIndex` records as measured refusals of programs the reference runs: there is exactly one
// heaptype-free null, so a null spelled at any type serves any nullable reference result (grave #266);
// and a host reference's dynamic type is `(ref any)`, which a nullable `anyref` result admits and `==`
// never could.
//
// The non-null funcref refusal comes across too, ahead of `toRef`, for `Value.RefID`'s stated reason —
// a bare module-local function index arriving from outside the engine names no instance. It is worse
// here than at `invokeIndex`: there the index could at least be read in the callee's own module, and a
// host function has no module at all.
//
// # The count is checked before anything is pushed
//
// A wrong-arity host function leaves the stack exactly as it found it rather than half-written, because
// the caller's own operands are on that stack. The two loops are therefore not merged: checking and
// pushing in one pass would push result 0 and then discover result 1 is wrong.
func (in *Instance) pushHostResults(st *stack, want []binary.ValType, got []Value) error {
	if len(got) != len(want) {
		return fmt.Errorf("%w: declares %d result(s) and returned %d",
			ErrHostSignature, len(want), len(got))
	}
	// refs carries a converted reference result from this loop to the push loop, so it is made at the first
	// reference result and not before ([ADR 0144]): a canon adapter's results are never references, and every call
	// made it.
	//
	// NEUTER, run (2026-11-30, darwin/arm64): make it before the loop again, and
	// TestAWarmCanonCallAllocatesNoCallerOrArguments reads 1.00 allocations a call.
	//
	// [ADR 0144]: ../../docs/decisions/0144-a-canon-calls-caller-is-built-once-per-stack-depth-and-never-written-a-type-its-signature-fixes-is-resolved-once-and-a-served-bodys-buffer-is-pooled.md
	var refs []ref
	for i, w := range want {
		if w.IsRef() {
			if !got[i].Type.IsRef() {
				return fmt.Errorf("%w: result %d is %s and returned %s",
					ErrHostSignature, i, w, got[i].Type)
			}
			// **The conversion refuses what it cannot carry, keyed on the result's own payload
			// kind** — [decision 0079][0079]. What stood here was `if w == binary.FuncRef &&
			// !got[i].Null`, the outward loop's guard borrowed along with the rest of its
			// discipline, and it read the *declared result type*: `binary.FuncRef` is the nullable
			// abstract spelling alone, so a `(ref func)` result let a fabricated index through and
			// an externref result at a `funcref` result type was told it "is a non-null funcref"
			// when it is not one. The externref case now reaches `matchRefType` below, which
			// answers it as the `ErrHostSignature` mismatch it is.
			//
			// [0079]: ../../docs/decisions/0079-the-boundary-refuses-a-reference-argument-by-its-own-payload-kind-rather-than-by-the-parameters-spelling-and-the-register-splits-on-whether-a-widening-could-lift-it.md
			r, rerr := got[i].toRef(fmt.Sprintf("result %d", i))
			if rerr != nil {
				return rerr
			}
			dyn, terr := typeOfRef(r, fmt.Sprintf("host function result %d", i))
			if terr != nil {
				return terr
			}
			if !matchRefType(dyn, castTarget(w, in.mod)) {
				return fmt.Errorf("%w: result %d is %s and returned %s",
					ErrHostSignature, i, w, dyn)
			}
			if refs == nil {
				refs = make([]ref, len(want))
			}
			refs[i] = r
			continue
		}
		if got[i].Type != w {
			return fmt.Errorf("%w: result %d is %s and returned %s",
				ErrHostSignature, i, w, got[i].Type)
		}
	}
	for i, w := range want {
		switch {
		case w.IsRef():
			st.pushRef(refs[i])
		case w == binary.V128:
			// decision 0024: a v128's high half crosses through Value.Hi, never through Bits alone.
			st.pushV128(got[i].Hi, got[i].Bits)
		default:
			st.pushNum(got[i].Bits)
		}
	}
	return nil
}

// hostTypeIsLinkable reports why a host function's declared type cannot be linked, or "" if it can.
//
// The one refusal is a type-index-bearing reference type — `IsIndexed`, `binary.ValType`'s own
// predicate for the `(ref $t)` / `(ref null $t)` form. See `HostExtern` for why such a type cannot be
// resolved against anything here, and why refusing is a named limit rather than a defect.
func hostTypeIsLinkable(ft binary.FuncType) string {
	for i, p := range ft.Params {
		if p.IsIndexed() {
			return fmt.Sprintf("parameter %d is %s, and a host function has no type section for that "+
				"index to name (engine limit, decision 0069)", i, p)
		}
	}
	for i, r := range ft.Results {
		if r.IsIndexed() {
			return fmt.Sprintf("result %d is %s, and a host function has no type section for that "+
				"index to name (engine limit, decision 0069)", i, r)
		}
	}
	return ""
}

// hostTypeMatches reports whether a host function's declared type is the one an import declares —
// `importTypeMismatch`'s func arm's job, done here because that function cannot do it for a host
// extern at all: it reads both sides' type indices out of a *module*, and `Extern.typeSpace` returns
// nil for a host function, which it renders as *"a supplier with no defining module"*.
//
// **Structural equality, and it is deliberately stricter than `match_deftype`.** The reference's
// linker admits a supplier whose type is a *subtype* of what the importer declares — contravariant in
// the parameters, covariant in the results. Reproducing that here would mean running
// `validate.MatchDefType` with a synthetic type section on one side, which is the same
// index-against-whichever-module-is-at-hand move `hostTypeIsLinkable` refuses. So an embedder must
// declare the imported type exactly, and this is an **over-rejection named as one**: a host function
// declaring `(ref null func) -> []` against an import of `(ref func) -> []` is refused where the spec
// would accept it. No corpus vector is affected — the suite has no embedder-supplied functions — and
// the direction is the safe one, since an over-rejection reports itself and an over-acceptance links a
// function whose type the guest then trusts.
// hostImportMismatch reports why import `im` and host function `h` disagree, or "" if they match —
// `importTypeMismatch`'s func arm for the one supplier that has no module. Called from
// `InstantiateLinked`'s import loop, which explains there why it is a separate arm rather than a
// widening of that function.
//
// The two refusals in order, and the order matters because the second cannot be asked before the
// first: a host type naming a type index cannot be *compared* to anything, so it is refused for what it
// is before it is compared for what it says.
func (in *Instance) hostImportMismatch(im *binary.Import, h *hostFunc) string {
	if why := hostTypeIsLinkable(h.ft); why != "" {
		return why
	}
	if int(im.Index) >= len(in.mod.Types) {
		// #9's territory arriving at link time — a type index past the end of the type section. Said
		// as the layering debt it is rather than as a supplier's fault: nothing is wrong with the host
		// function, and blaming it for the importing module's index would be `tableFor`'s mistake.
		return fmt.Sprintf("declares type %d of %d, which this engine's validator (#9) would have refused",
			im.Index, len(in.mod.Types))
	}
	ct := &in.mod.Types[im.Index]
	if ct.Kind != binary.CompFunc {
		return fmt.Sprintf("declares type %d, which is a %s rather than a func", im.Index, ct.Kind)
	}
	if hostTypeMatches(ct.Func, h.ft) {
		return ""
	}
	// `expected …, got …` — eval.ml's `Link.error` wording, so the caller's sentinel plus this detail
	// reads as the reference's message. The importer's side is spelled by `speller` against its own
	// module, as the sibling arms do; the host's side is spelled from the bare types it declared, which
	// is all there is to spell.
	want := speller{mod: in.mod}
	return fmt.Sprintf("expected %s, got a host function %s",
		want.externFunc(im.Index), hostFuncTypeString(h.ft))
}

// hostFuncTypeString renders a host function's declared type in the reference's `func [params] ->
// [results]` shape.
//
// **Its own renderer rather than `speller.externFunc`, because that one takes a type *index*.** Every
// spelling in this package resolves indices against a module so a reader can follow them (grave #368's
// testimony half), and a host function's type has neither an index nor a module. So this prints the
// types directly — which is honest here for the same reason it would be dishonest there.
func hostFuncTypeString(ft binary.FuncType) string {
	one := func(ts []binary.ValType) string {
		parts := make([]string, len(ts))
		for i, t := range ts {
			parts[i] = t.String()
		}
		return "[" + strings.Join(parts, " ") + "]"
	}
	return fmt.Sprintf("func %s -> %s", one(ft.Params), one(ft.Results))
}

func hostTypeMatches(want, got binary.FuncType) bool {
	if len(want.Params) != len(got.Params) || len(want.Results) != len(got.Results) {
		return false
	}
	for i := range want.Params {
		if want.Params[i] != got.Params[i] {
			return false
		}
	}
	for i := range want.Results {
		if want.Results[i] != got.Results[i] {
			return false
		}
	}
	return true
}

// closeQuiesceInterval bounds how long `Close` waits for the instance to fall quiet — contract §2 T-5.4's
// *"named in the engine's documentation and reported as shutdown's error"* for a case that cannot be
// ended.
//
// **An engine constant and not a parameter**, because `Close() error` is public API and widening a
// published signature is an escalation subject rather than an implementation choice. A configurable form
// is a later decision if an embedder asks for one; the two cases the bound exists for are named on `Close`
// and neither is made better by being waited on longer.
//
// **Generous on purpose, for the reason the expiry error does not claim un-endability**: slow is not
// distinguishable from impossible from out here. The interval is set well above any stretch a real module runs
// between two polls, so that an expiry means *something is not cooperating* rather than *something was busy*.
// This paragraph used to give 40 straight-line `memory.fill`s of 4MiB as a stretch with no poll. ADR 0104
// overtook that: the fills now poll per `bulkChunk`, and #1133's first witness found it, when `Close` fell
// quiet at once inside such a run.
//
// **A `var` and not a `const`, and the reason is that the alternative is an untested arm.** The only way to
// witness the expiry on the real path is to reach it, and at ten seconds that is a test whose cost is the
// bound itself — so the arm would be covered by a helper call, which is *a control can test the helper, not
// the path* stated as a design. `TestCloseReportsAnInstanceItCouldNotQuiesce` shortens it through
// `withCloseInterval` and restores it, which is safe because no test in this tree calls `t.Parallel()` (the
// premise `boundary.go` already relies on and states). Unexported, so nothing outside this package can
// reach it and no embedder inherits a tunable the API does not offer.
var closeQuiesceInterval = 10 * time.Second

// Fault is contract §2 T-5.3's second channel: the first trap that ended any thread of this instance,
// wrapped in `ErrThreadFault`, or nil if none has.
//
// **It needs no host entry, which is the whole reason it exists** — Scott's addition to the T-5 ruling,
// *"the retained trap must also be retrievable by the embedder independently of any host entry"*, on the
// ground that *"a guest that spawns, traps, then blocks forever in a futex never makes a host entry."*
// `Invoke` reports the same value once; this answers it any number of times and takes nothing away.
//
// **First trap wins, and a shutdown is not a trap.** A later thread's trap does not displace the first,
// because the second report would replace a cause with a consequence; and a thread the engine itself ended
// records `ErrTerminated` as its *status* and never as a fault, so an embedder that calls `Close` and then
// reads this is not told its guest trapped. Per-thread detail is `Join`'s.
//
// Safe after `Close`: the fault slot is one slot and is never dropped, where the per-`tid` records are.
func (in *Instance) Fault() error { return in.world.faultValue() }

// PeakLiveAgents is the most agents this instance has had alive at once: its initial agent plus every spawned one
// not yet exited, at the high-water mark. It is v0.12.0's witness that a guest's threads ran on several agents
// (#1122). It counts agents that EXISTED at once, not ones that executed at the same instant.
func (in *Instance) PeakLiveAgents() int {
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	return in.world.peakLive
}

// ExecutingAgents is how many of this instance's live agents are executing guest code at this moment: inside a
// call (`callers`) and not parked in a host call or a wait (`blocked`). A witness samples it while a guest runs,
// because `PeakLiveAgents` cannot separate parallel execution from idle Ms. A Go runtime keeps several Ms alive
// even at GOMAXPROCS = 1 (measured: a peak of 3), and its idle Ms park in a futex wait, which this does not count.
// It takes `world.mu`, so it is for witnesses, not hot paths. A sample of it can miss a peak, so a witness that
// asserts one reads `PeakExecutingAgents`, its exact high-water mark (grave #1360).
func (in *Instance) ExecutingAgents() int {
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	n := 0
	for _, t := range in.world.live {
		if t.callers > t.blocked {
			n++
		}
	}
	return n
}

// PeakExecutingAgents is the most of this instance's agents that have executed guest code at once: the high-water
// mark of what `ExecutingAgents` reports, raised at the transition of a caller mark that reaches it, under the lock
// that transition holds (`world.executing`). So it is exact where a sampler of `ExecutingAgents` is not: no
// interval between two readings can hide a peak from it (#1448, grave #1360). A witness reads it once, after the
// work; it takes `world.mu`. Like `PeakLiveAgents` it is for witnesses, and it is not on the public API, which
// holds this instance in a named field.
func (in *Instance) PeakExecutingAgents() int {
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	return in.world.peakExecuting
}

// MemoryGrowth is contract §8 M-1's reading of one memory: whether it is a reservation, how far it has grown,
// and which of `grow`'s arms its grows took. It is the witness's place-read for W8 of the v0.24.0 plan
// ([#1811](https://github.com/scttfrdmn/burroughs/issues/1811)). Like `PeakLiveAgents` it is for witnesses, and
// it is not on the public API.
type MemoryGrowth struct {
	// Mapped is true when the memory is an address-space reservation (ADR 0076), M-1's primitive, rather than
	// the allocator's fallback.
	Mapped bool
	// MinPages is the declared minimum, and Pages the current size, both in 64 KiB pages.
	MinPages, Pages uint64
	// InPlace counts the grows that resliced into the reservation, so the base never moved and nothing was
	// copied. InPlaceOnASpawnedAgent is the part of InPlace that a spawned agent made. InPlaceBesideASibling is the
	// part made while another agent was inside a call, so that ADR 0073 would have refused a relocation (grave #1835).
	InPlace, InPlaceOnASpawnedAgent, InPlaceBesideASibling uint64
	// Relocated counts the grows that copied the memory into a fresh array.
	Relocated uint64
}

// MemoryGrowth reads memory idx of this instance's memory index space, imports first. It reports false where
// the index names no memory. It takes no lock, and a grow running beside it may or may not be counted.
func (in *Instance) MemoryGrowth(idx int) (MemoryGrowth, bool) {
	if idx < 0 || idx >= len(in.mems) || in.mems[idx] == nil {
		return MemoryGrowth{}, false
	}
	m := in.mems[idx]
	return MemoryGrowth{
		Mapped:                 m.mapped,
		MinPages:               m.limits.Min,
		Pages:                  m.size(),
		InPlace:                m.grewInPlace.Load(),
		InPlaceOnASpawnedAgent: m.grewInPlaceOnASpawnedAgent.Load(),
		InPlaceBesideASibling:  m.grewInPlaceBesideASibling.Load(),
		Relocated:              m.relocated.Load(),
	}, true
}

// EndedByShutdown is how many of this instance's spawned threads `Close` ended: §2 T-5.4's place-read for W2 of the
// v0.24.0 plan ([#1813](https://github.com/scttfrdmn/burroughs/issues/1813)). Read after `Close` has returned, it is
// complete, because `Close` waits for every unwind. It takes `world.mu`, and like `PeakLiveAgents` it is for
// witnesses.
func (in *Instance) EndedByShutdown() int {
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	return in.world.endedByShutdown
}

// GuestEntries is every entry into this instance's guest code since it was instantiated, by the three ways one is
// made: §5 H-2's place-read for W5 of the v0.24.0 plan ([#1817](https://github.com/scttfrdmn/burroughs/issues/1817)).
// Like `PeakLiveAgents` it is for witnesses, and it is not on the public API.
type GuestEntries struct {
	// Boundary counts an embedder's calls (`invokeIndex`), and AgentStarts the spawned agents' entries (`runEntry`).
	Boundary, AgentStarts int
	// Reallocs counts the canon lowers' realloc calls (`CanonCaller.Realloc`), each made on the stack of an agent
	// inside a canon call. It is the one entry H-2's amendment admits there beside post-return, which this engine
	// runs after the lifted call returns, as a Boundary entry.
	Reallocs uint64
}

// GuestEntries reads the instance's entry counts. It takes `world.mu`. A start function, which runs before
// instantiation returns, is in none of them.
func (in *Instance) GuestEntries() GuestEntries {
	in.world.mu.Lock()
	defer in.world.mu.Unlock()
	return GuestEntries{
		Boundary:    in.world.boundaryEntries,
		AgentStarts: in.world.agentStarts,
		Reallocs:    in.world.reallocEntries.Load(),
	}
}

// HostCallsEnded is how many host and canon calls of the caller's instance have ended (`world.hostCallsEnded`). A
// rise across a blocking excursion is a sibling agent's call, since the agent in the excursion ends none of its own:
// §5 H-1's and H-4's place-read for W5. Zero for a caller with no world. It takes `world.mu`.
func (c *CanonCaller) HostCallsEnded() uint64 {
	w := c.t.world()
	if w == nil {
		return 0
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.hostCallsEnded
}

// MemoryWaits is §2 T-2's and T-3's reading of one memory's futex: how many `memory.atomic.wait`s on it a `notify`
// ended, and how many of those the instance's host agent made. It is the place-read for W2 of the v0.24.0 plan
// ([#1813](https://github.com/scttfrdmn/burroughs/issues/1813)). Like `MemoryGrowth` it is for witnesses.
type MemoryWaits struct {
	// Woken counts the waits a notify ended, and WokenOnTheHostAgent the part of Woken the host agent made.
	Woken, WokenOnTheHostAgent uint64
}

// MemoryWaits reads memory idx's futex counts, as `MemoryGrowth` reads its growth. It reports false where the index
// names no memory.
func (in *Instance) MemoryWaits(idx int) (MemoryWaits, bool) {
	if idx < 0 || idx >= len(in.mems) || in.mems[idx] == nil {
		return MemoryWaits{}, false
	}
	m := in.mems[idx]
	return MemoryWaits{Woken: m.waitsWoken.Load(), WokenOnTheHostAgent: m.waitsWokenOnTheHostAgent.Load()}, true
}

// Close is contract §5 H-3's engine shutdown and §2 T-5.4's: terminal, cancelling, *ending every thread*,
// and waiting for the unwinds.
//
// **Terminal, with no `Resume` after it.** `Stop`/`Resume` are a pause and this is a teardown, which is
// the distinction that dissolved the apparent SP-4-versus-H-3 conflict: *"A pause must not disturb a
// blocked host call; a teardown must interrupt it"* (Scott, on the #646 review, recorded at #602). A stop
// in progress is *absorbed* rather than respected: the parked threads are released so that they can
// observe the terminal mark, and `w.resume` is nil'd so no later `Resume` can revive them.
//
// # What "ends every thread" is, mechanically
//
// The paragraph this replaces said shutdown *"does not touch `stopReq`, does not park anything"*, and that
// was H-3 alone. T-5.4 asks for more, and it is measured: **`Close` returned in 39µs while a spawned
// counter ran on to 23008** — a terminal operation returning while guest code executed ([ADR 0071]'s fact
// 4). Three routes in, one per way a thread can be:
//
//   - **Running guest code** — `exitReq` and `stopReq` are set, so its next safepoint is terminal
//     (`parkAtSafepoint`). It unwinds through `runEntry`'s `recover` and retires.
//   - **Suspended in `memory.atomic.wait`** — its context is cancelled, and `wait`'s third `select` arm
//     leaves the queue and terminates. T-5.4's *"trapping it out of the wait"*, rather than returning one
//     of that instruction's three defined results, which would lie to the guest about what happened.
//   - **Inside a host call** — §5 H-3's cancellation, unchanged. The embedder returns, and the poll on the
//     way back into the engine is the terminal safepoint.
//
// # The wait, and the two cases that can defeat it
//
// It waits on a *signal* — quiescence, released from `endHostCall`, `leaveCall` and `retire` — because *a
// duration is not a completion signal*. The bound on top of it is not a substitute for the signal but a
// report of its absence, and T-5.4 requires the case be **named**:
//
//  1. **A host function that ignores its cancelled context.** Stated on `Caller.Context`: pure Go cannot
//     take a running function's goroutine away.
//  2. **`Close` called from inside a host function of the same instance.** That call's own marks are what
//     quiescence waits for, so the wait is on the caller itself, and it **provably cannot end**. Go offers no
//     goroutine identity, and this used to read "nameable but not distinguishable" for that reason. The
//     closer's own stack can answer it, though, on the cold path (`closerInsideOwnHostCall`, #1133).
//
// **The expiry error claims un-endable only for case 2, the one it can prove.** When this `Close` is running
// inside one of this instance's own host calls, the error says so and says it cannot end, as T-5.4 requires.
// Otherwise it names the threads still live and, for each, what its callers are doing: suspended (a host call
// or a wait, which after cancellation is case 1, or case 2 from another goroutine's `Close`) or executing
// (neither case). That is what the marks can say (`unquiesced`). Case 1 is never claimed un-endable: from out
// here, a host function about to return and one that never will look the same (`closeQuiesceInterval`).
//
// # Idempotence, and what is dropped
//
// A second `Close` returns nil once the instance is quiet, having nothing left to cancel. On the way out
// the per-`tid` status records go — T-5.2's other bound, *"consumed by a join, or dropped at `Close`"* — so
// a `Join` after a `Close` is `ErrUnknownThread`. The fault slot is *not* dropped: `Fault` stays answerable,
// which is the asymmetry [ADR 0071] argues for at length. A join already waiting when this runs keeps its
// thread's record and consumes it, so it answers that thread's status ([ADR 0152], `world.dropRecordsLocked`).
//
// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
// [ADR 0152]: ../../docs/decisions/0152-a-wasi-preview-1-run-returns-a-handle-that-joins-faults-stops-and-closes-the-threads-its-guest-starts-a-thread-is-named-by-its-tid-a-fault-is-a-method-and-a-join-that-close-wakes-answers-its-threads-own-status.md
func (in *Instance) Close() error {
	w := &in.world

	w.mu.Lock()
	w.closed = true
	// Copied rather than walked outside the lock, because `admit` appends to this slice and a
	// concurrent `Spawn` would otherwise be a data race on the header. Cancelling happens outside
	// the lock: `context.CancelFunc` runs the context's own machinery, and a host function's
	// `select` waking while we hold `w.mu` would find `endHostCall` unable to take it.
	live := make([]*thread, len(w.live))
	copy(live, w.live)
	// **`exitReq` before `stopReq`, on every live thread including the instantiation thread.** A poll
	// diverts on `stopReq` and decides on `exitReq`, so setting the deciding flag first is what makes the
	// two reads in `parkAtSafepoint` unable to see a half-set request. The instantiation thread is included
	// because an `Invoke` in flight is guest code executing, which is exactly what T-5.4 forbids after this
	// returns.
	for _, t := range live {
		t.exitReq.Store(true)
		t.stopReq.Store(true)
	}
	// A stop in progress is absorbed. Claimed here and closed below `mu` for §4 B-MM-3's reason —
	// `Resume`'s own — and nil'd so that a later `Resume` is a no-op and cannot clear the terminal
	// `stopReq` this just set.
	release := w.resume
	// `stopped` is nil'd and **not closed**, which is the same asymmetry `Resume` states: a `Stop` still
	// waiting must not be told the world reached a safepoint by a teardown, because a `nil` about a
	// torn-down world is the outcome `Stop`'s own closed-world refusal calls worse than refusing. It
	// reaches its deadline and names this case (`world.stopExpired`).
	w.resume, w.stopped = nil, nil
	// A `Close` racing another `Close` must wait on the *same* channel rather than replace it, or the first
	// waiter's channel is dropped on the floor and never closed. The predicate is quiescence rather than
	// `hostCalls > 0`, which is T-5.4's widening of what shutdown waits for.
	if !w.quiescentLocked() && w.idle == nil {
		w.idle = make(chan struct{})
	}
	idle := w.idle
	w.mu.Unlock()

	if release != nil {
		close(release)
	}
	for _, t := range live {
		t.cancelCtx()
	}

	if idle != nil {
		// A closed channel rather than a re-checked count, for `world.resume`'s own stated reason:
		// *"a closed channel is the only release that cannot be missed by a thread that started
		// waiting after the close."* The channel is created under the same mutex the release sites
		// *claim* it under — the close itself is outside both critical sections, because §4 B-MM-3
		// forbids holding an engine lock across a channel operation — so a thread reaching quiescence in
		// the window between the unlock above and this receive has already claimed the channel under the
		// lock and will close it, and this receive completes when it does.
		timer := time.NewTimer(closeQuiesceInterval)
		defer timer.Stop()
		select {
		case <-idle:
		case <-timer.C:
			return in.unquiesced()
		}
	}

	// T-5.2's other bound. Under the lock because `retire` writes this map, and after the wait because
	// until then there are threads that will still write to it.
	w.mu.Lock()
	w.dropRecordsLocked()
	w.mu.Unlock()
	return nil
}

// unquiesced is `Close`'s expiry report: which threads were still live, and no claim about why.
//
// **The `exited` records are *not* dropped on this path**, which is the one place the bound and the report
// disagree and it is deliberate: threads are still running, so `retire` will still write to the map, and
// clearing it here would be a write racing them for no benefit. An embedder holding an expired `Close` has
// a live instance it could not tear down, and a `Join` is one of the few things left that can tell it
// anything.
//
// # Which case, where the marks can say (#1133)
//
// T-5.4 wants a case that cannot be ended reported as shutdown's error. **Case 2 is asked first**, of this
// goroutine's own stack: a `Close` inside its own instance's host call cannot end, and the error says so
// (`closerInsideOwnHostCall`). Otherwise each thread's own marks tell its callers apart, read under `w.mu`,
// where every one of them is guarded:
//   - **suspended** (`blocked`): in a host call, or in `memory.atomic.wait`. After cancellation that is
//     `Close`'s case 1, or case 2 if `Close` was called from inside it, because the engine's own wait leaves on
//     cancellation. The mark names no reason by design (grave #645), so the error says "a host call or a wait"
//     and gives the reason a wait is unlikely. It does not pretend to know which.
//   - **executing** (`callers - blocked - parked`): guest code, or the canon adapter's own copying between its
//     polls (`callAdapter` takes no blocked mark outside `CanonCaller.Blocking`). It has not reached a
//     safepoint since `exitReq` was set. That is neither named case. It is a stretch with no poll, and slow can
//     explain it.
//
// Why not split suspended callers by `hostCalls`: both host-call paths (`callHost`, `callAdapter`) count in
// `hostCalls`, but only `callHost` and an adapter inside `Blocking` hold a blocked mark. So `blocked -
// hostCalls` is not a count of waits. The world's `hostCalls` is still reported, as a figure in its own right.
func (in *Instance) unquiesced() error {
	w := &in.world

	// Case 2 is the one a Close can prove from where it stands, so it is asked first and outside the lock.
	if fr, ok := in.closerInsideOwnHostCall(); ok {
		w.mu.Lock()
		n := len(w.live)
		w.mu.Unlock()
		return fmt.Errorf("%w: this Close is running inside one of this instance's own host calls (%s), which is "+
			"Close's case 2, and it cannot end: that host call's caller mark is what quiescence waits for, and the "+
			"call cannot return until this Close does. %d thread(s) still live after %s (contract §2 T-5.4; "+
			"Instance.Close names both cases)", ErrCloseDeadline, fr, n, closeQuiesceInterval)
	}

	w.mu.Lock()
	names := make([]string, 0, len(w.live))
	for _, t := range w.live {
		names = append(names, fmt.Sprintf("%s (%s)", t, t.closeStateLocked()))
	}
	hostCalls := w.hostCalls
	w.mu.Unlock()

	return fmt.Errorf("%w: %s elapsed with %d thread(s) still live: %s; %d host call(s) in flight. A suspended "+
		"caller is Close's case 1, a host function ignoring its cancelled context, or case 2, Close called from "+
		"inside one of this instance's host functions; the engine's own memory.atomic.wait leaves on "+
		"cancellation. An executing caller (guest code, or the canon adapter between its polls) is neither: it has "+
		"not yet reached a safepoint, and slow "+
		"is not told apart from impossible (contract §2 T-5.4; Instance.Close names both cases)",
		ErrCloseDeadline, closeQuiesceInterval, len(names), strings.Join(names, "; "), hostCalls)
}

// closerInsideOwnHostCall reports whether the goroutine running `Close` is inside one of this instance's own
// host calls, and which kind of call it is. That is case 2: the call's caller mark is what `Close` waits on, so
// the wait is on its own caller and provably cannot end (#1133, the chair's ruling of 2026-11-01, item 4).
//
// # Why a traceback, and why that is exact
//
// The question is goroutine identity: is the closer the goroutine that entered the host call? Go offers no
// goroutine identity, and recording one on the way into every host call would cost 1.5µs at a shallow depth
// and 10µs at depth 30 (`runtime.Stack`, measured on darwin/arm64). That is far too much for the call path,
// for a diagnostic only a failing `Close` reads. So it is asked here, on the cold path, of the closer's own
// stack, which is the one stack this function runs on.
//
// A traceback prints each frame's arguments. It marks with `?` a value that may be stale, and prints a value
// it knows exactly with no mark. `callHost` and `callAdapter` keep `in` live across the host call (each uses
// it after `h.fn` returns), so the receiver is printed exactly. The match is `callHost(0x<this instance>,`,
// with the receiver followed directly by `,` or `)`. A stale value carries a `?`, so it cannot match.
// Different instances have different pointers, so a host call of another instance cannot match either. The
// one way to miss is a receiver the traceback cannot print exactly. That gives `false`, and the report
// falls back to "case 1 or 2", which is what it said before.
//
// Tracebacks print the innermost 50 frames before eliding, and a host function calling `Close` is a few
// frames above its `callHost`. The witness, `TestCloseFromInsideItsOwnHostCallIsReportedAsCaseTwo`, drives the
// real path, so a change in the format or in the receiver's liveness fails it.
func (in *Instance) closerInsideOwnHostCall() (string, bool) {
	buf := make([]byte, 64<<10)
	tb := string(buf[:runtime.Stack(buf, false)])
	for _, fn := range []string{"callHost", "callAdapter"} {
		frame := fmt.Sprintf("interp.(*Instance).%s(%p", fn, in)
		for i := strings.Index(tb, frame); i >= 0; {
			if j := i + len(frame); j < len(tb) && (tb[j] == ',' || tb[j] == ')') {
				return fn, true
			}
			next := strings.Index(tb[i+1:], frame)
			if next < 0 {
				break
			}
			i += 1 + next
		}
	}
	return "", false
}

// closeStateLocked describes this thread's callers for `unquiesced`, from the marks `world.mu` guards. `mu`
// held.
func (t *thread) closeStateLocked() string {
	executing := t.callers - t.blocked - t.parked
	var parts []string
	if t.blocked > 0 {
		parts = append(parts, fmt.Sprintf("%d suspended in a host call or a wait", t.blocked))
	}
	if executing > 0 {
		parts = append(parts, fmt.Sprintf("%d executing", executing))
	}
	if t.parked > 0 {
		parts = append(parts, fmt.Sprintf("%d parked at a safepoint", t.parked))
	}
	if len(parts) == 0 {
		return "no caller in it"
	}
	return fmt.Sprintf("%d caller(s): %s", t.callers, strings.Join(parts, ", "))
}
