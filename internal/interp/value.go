// Package interp executes the internal form (decision 0002, #7).
//
// # What this package is, and the one thing it must not become
//
// The decoder's `[]binary.Instr` **is** the program. There is no second lowering pass and no
// bytecode: 0002 Q1 chose internal-form rewrite, and `binary.DecodeModule` already produces it —
// immediates pre-decoded, branch targets resolved to indices in the same slice. So the interpreter's
// input is the artifact with the conformance record (4162 vectors) rather than a translation of it.
//
// That is also the boundary this package must not cross. The text front end retains a *shallow*
// instruction list for emission (`internal/text/code.go`), and it is deliberately not this form; the
// two must never be joined. A module reaches here by having been **decoded**, which is 0011's
// sole-authority rule and the reason the text path encodes to bytes rather than handing over a
// structure.
//
// # Why the value stack is two arrays, from the first line
//
// 0002 pins this as a *consequence*, not a footnote, and at Scott's direction rather than as a
// preference: **references MUST live in a parallel array from the first line of interpreter code.**
// A Go pointer stored in a `uint64` is invisible to the garbage collector, and pure Go (no cgo)
// leaves no escape hatch — a collector that cannot see a reference is free to collect the object it
// names, so a single-array stack is a use-after-free waiting for WasmGC.
//
// The cost of getting this wrong is not a bug but a rewrite: by the time §8's M-4 arrives, every
// opcode touching the stack has assumed one array. So the split exists here before a single
// reference type is executable, which is the *whole* point — it is cheap now and GC-precision
// surgery later.
//
// **The array is live as of `global.get`, and this paragraph is kept in the past tense rather than
// deleted.** It read: *"v0 executes no reference-typed instruction, so `refs` is allocated and never
// pushed to … a reader finding it unused should read this paragraph rather than delete it (#6's
// declared-and-tracked ruling; #7 tracks the growth)."* That was true for the whole interval it was
// written for, and the record of a deferral that was honoured is worth more than a tidy file — the
// pin was made before any consumer existed and it held, which is the claim the paragraph was making.
//
// What retired it is `global.get` of an externref (`global.wast:30`, `get-r`): the first slot this
// engine pushes onto `refs` and pops back off. Note the shape, because it is the second time this
// exact deferral was spent by an unpredicted consumer — `ref` the *type* was first constructed by
// element-segment initialization, not by a reference opcode, and `refs` the *array* is first pushed
// by a global, not by `ref.null`. A pin's retirement condition is a guess about which consumer
// arrives first; the pin itself is not.
package interp

import (
	"fmt"
	"math"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// ref is a reference value's slot in the parallel array.
//
// A struct rather than a bare `any` or a pointer, because a reference is *two* facts — whether it is
// null, and what it points at — and `nil` cannot carry the first without conflating `ref.null func`
// with an absent slot. The stack still pushes none of these; the type exists so that the array it
// lives in has an element type chosen by the design rather than by the first opcode that needs one.
//
// **The declared-and-tracked suppression is spent, and it is worth recording that it was spent by a
// consumer it did not predict.** The nolint read "retired by the first reference opcode (#7)", and no
// reference opcode has an arm yet — what constructs a `ref` is `table.go`'s element-segment
// initialization, which fills a new table with nulls and evaluates `ref.func`/`ref.null` out of a
// segment's expressions without any of them ever reaching the stack. So the *type* found its
// consumer one layer below the one named. That is the intended ending either way (#6's ruling, and
// the `reader.u64` precedent at binary.go:681): a deferral retired by a production caller, never by
// a suppression outliving its reason.
//
// That last sentence read *"`stack.refs` is still unpushed, which is #7's half"* — true when written
// and now spent too, by `global.get` of an externref. Both halves of the pin therefore retired to
// production callers and neither retired to the consumer its comment predicted, which is the
// paragraph in the package doc above.
type ref struct {
	// Null is whether this is a null reference. Separate from Addr being zero, because address
	// zero is a legitimate function index and `ref.null func` is a *value*, not an absence.
	Null bool

	// IsI31 is whether this reference's payload is the I31 field below — the fifth payload kind
	// (rung 4, #255), and the first one that needs a *discriminator* rather than being its own.
	//
	// Every earlier kind announces itself by a non-nil pointer, so `Exc != nil` both selects and
	// carries. An i31 payload is 31 bits of guest integer with no distinguished value — 0 is a
	// perfectly ordinary `ref.i31` — which is the same argument `Null`'s own comment makes about
	// address zero one field up, arriving a second time. So the kind is a separate bit.
	//
	// Declared beside `Null` because the two discriminators read together, and for **no** size
	// reason — a claim worth stating in the negative, because the size reason was written here
	// first and measurement killed it. `ref` was 32 bytes and is now **40**, and both placements
	// give 40: `Null` does share its four-byte hole with this bit, but `Addr` already occupies the
	// only other one, so `I31` opens a fresh word wherever it is declared. The floor for two
	// bools, two `uint32`s and three pointers is 34 bytes, which aligns to 40, and the only way
	// under it is to union `I31` with `Addr` — the second-representation option 0020 declines by
	// name. So the payload costs one word per reference slot in the engine, that cost is
	// unavoidable at this rung, and `TestRefWidthIsMeasuredNotAssumed` pins it so the *next*
	// payload kind's widening is a red board rather than a silent 25%.
	IsI31 bool

	// Externalized is whether this reference is an `ExternRef` *wrapping* the payload the other
	// fields describe — `extern.ml:7`'s `ExternRef of extern`, decision 0027's Q2 option A.
	//
	// **A bit, not a `*ref` wrapper**, and the argument is the type system's rather than the
	// allocator's: `extern.convert_any` is `anyref → externref`, so its result is never its own
	// input and **the type system permits exactly one level of wrapping**. A one-bit encoding of a
	// one-level wrapper is not a shortcut, it is the wrapper's actual information content. A real
	// `Extern *ref` would cost a pointer *and* an allocation per externalization and make `refEq`
	// recursive, to represent a depth that cannot exceed one.
	//
	// The payload is untouched by either conversion, which is what makes `extern.wast:53-56`'s
	// round trip (`any.convert_extern (extern.convert_any x)` returning `(ref.i31)`,
	// `(ref.struct)`, `(ref.array)`, `(ref.host 0)`) an identity **by construction** rather than by
	// four arms agreeing with each other. Set by `extern.convert_any`, cleared by `any.convert_extern`, and
	// read by `typeOfRef` *before* the payload discriminators — an externalized i31's dynamic
	// heaptype is `extern`, not `i31` (`extern.ml:19`).
	//
	// **Declared here for a size reason, which is the exact inverse of `IsI31`'s recorded negative
	// two fields up** — and both facts were measured rather than reasoned, which is the only way
	// either could have been known. `IsI31`'s comment says its placement made no difference (40
	// bytes either way) because `Addr` had already taken the one other hole. These two bools *do*
	// have a free hole to take: written where they were first drafted, below `Exc`, they open a
	// fresh word and `ref` goes 40 → **48**; grouped here with `Null` and `IsI31` they land in the
	// padding before `Addr` and `ref` stays at **40**. So the second bit of the two is free and the
	// first one was already paid for. Recorded because the previous field's negative reads as a
	// general fact about this struct ("placement never matters here") and it is not one — the
	// answer depends on which holes are still open, so the next payload kind measures again rather
	// than inheriting either result. `TestRefWidthIsMeasuredNotAssumed` pins the 40.
	Externalized bool

	// IsHost is whether this reference is a host reference, whose identity is `Addr` — the
	// harness's `(ref.host N)`, `script.ml`'s `HostRef of int`. The sixth payload kind, and the
	// second (after `IsI31`) that needs a discriminator rather than being its own, for the same
	// reason: identity 0 is an ordinary host reference, so a zero `Addr` cannot select the kind.
	//
	// **`Addr` is reused rather than a seventh field added**, which is the one place this ADR
	// departs from 0020's one-field-per-payload-kind shape and it is worth saying why: a host
	// identity and a function index are both "an opaque `uint32` this reference names", the
	// definition `Addr`'s own comment already gives, and the discriminator is what says which
	// index space it belongs to. That makes `IsHost` the field carrying the new *fact*; a second
	// `uint32` would carry the same bits under a different name.
	//
	// A host reference's dynamic heaptype is **`any`** (`script.ml:80`) — not `eq`, `i31` or
	// `struct`. `ref_test.wast:127`'s `ref_test_eq(6) = 0` against `:118`'s `ref_test_any(6) = 2` is
	// the corpus asserting exactly that placement, and it is why `ref.eq` on a host reference is
	// something validation rejects rather than something `refEq` must answer.
	IsHost bool

	// Addr is what the reference names, read according to the reference's static type — a
	// function index for `funcref`, and for the GC types an object handle this package does not
	// have yet.
	Addr uint32

	// I31 is the payload of an `i31ref`, meaningful exactly when IsI31 is true and Null is false —
	// `i31.ml`'s `I31Ref of int`, decision 0020's one-field-per-payload-kind shape reaching a
	// payload that is not a pointer at all.
	//
	// **Already masked to 31 bits by whoever stored it** (`i31op.go`'s `i31Mask`, the reference's
	// own `of_i32`), which is what makes `i31.get_u` an identity and `ref.eq` a plain `==`. A
	// value in this field with bit 31 set is an engine bug, not a guest value; nothing narrows on
	// read, exactly as `loadStorage`/`pushField`'s narrow-on-store contract does one file over —
	// the contract #250's M15 falsification established by killing the prose that denied it.
	//
	// **The one payload the collector need not trace**, and stating that is the point of the
	// field's placement in this list: `Inst` and `Obj` carry the GC-precision argument 0002 exists
	// for, and an i31 is a scalar that owns nothing. It lives in `refs` regardless, because which
	// array a slot uses is a question about its *static type* and `i31ref` is a reference type —
	// `stack`'s own doc below, and grave #239's arity lesson.
	I31 uint32

	// Inst is the instance Addr's index space belongs to (0017 Q2, grave #163). A funcref is a
	// *pair* — which instance, which index — because index 3 names two different functions once
	// one instance's table can hold a slot another instance's element segment filled. Nil for a
	// null reference, since there is nothing to name; every non-null construction site sets it
	// to the instance whose index space Addr was read from, which is always in scope at
	// construction — `segmentRefs`'s index form is an `*Instance` method, and `ref.func`'s arm
	// in exec.go has the running instance in hand. Those are now the *only* two sites, #241
	// having deleted the third (`constExprRef`, which built the same pair by pattern-matching an
	// element expression); an expression-form element segment reaches the arm instead.
	//
	// This is option A of the three the ADR priced: `ref{Null, Addr}` gains an `*Instance`
	// field, matching `instance.ml:21`'s `funcinst = moduleinst … Func.t` — the reference's
	// funcref carries its module instance too. Rejected: a flat store with Addr indexing into it
	// (denser, but makes Addr mean something the module cannot resolve on its own — the
	// premature-generality option 0016 also declined) and copying the callee's Func into the
	// slot (wrong once the callee reads its own memory or globals, not merely slower).
	//
	// **The GC-precision pin this field is *for*.** 0002 requires references to live in a
	// parallel array so the collector can trace them (package doc above); Inst is the first
	// thing that array has ever held that the collector genuinely must trace, an *Instance
	// outliving the frame that pushed it. A funcref surviving in a table after its originating
	// instance's own call frames have returned is the ordinary case, not an edge one.
	Inst *Instance

	// Exc is the exception this reference names, non-nil exactly when the reference's
	// runtime type is exnref and Null is false (0022 §1). Addr/Inst are meaningless for
	// this case, the same way Inst's own comment states about Addr needing an instance to
	// resolve against — an exception's identity is the allocation itself, resolving
	// against nothing but its own tag and payload.
	//
	// A new field rather than a union with Inst, matching 0020's own rejected-alternative
	// reasoning one payload kind later: `ref` grows one field per new payload kind it must
	// carry, not a second representation, so a funcref never sets Exc and an exnref never
	// sets Addr/Inst.
	Exc *excObj

	// Obj is the struct or array instance this reference names, non-nil exactly when the
	// reference's runtime type is a concrete aggregate and Null is false — decision 0020, and
	// `gcobj.go` carries the model's own reasoning.
	//
	// The fourth payload field, and its arrival is the `Exc` comment above being right about the
	// shape rather than about one instance of it: `ref` grows one field per payload kind it must
	// carry, so a funcref never sets Obj and a struct never sets Addr/Inst/Exc. That the
	// prediction held one rung later is the reason it is worth keeping written down.
	//
	// **This is the field the collector most obviously must trace**, and therefore the strongest
	// vindication of 0002's parallel-array pin: a `*gcObj` is guest-allocated, guest-reachable
	// only through this array, and outlives every frame that touched it once it is stored in a
	// table or a global. Under a tagged-uint64 representation it would be a pointer the Go
	// collector cannot see, i.e. a use-after-free with no diagnostic. Here it is an ordinary Go
	// pointer field in an ordinary Go struct.
	Obj *gcObj
}

// fiber is the state of a run of wasm frames: its operands, its push-sequence tracking, its labels, its locals, its
// frame pool and its records ([ADR 0162]'s F4, #1524). A stack runs one fiber at a time and holds it by value as
// its first field (`stack.fiber`), so each field below is read as `st.num`, `st.ctrl` and so on. A continuation's
// frames are a fiber of their own (`contObj.fib`, since E1, #1526), and the continuation instructions exchange the
// stack's fiber with one through one helper (`swapFiber`). The fields' docs say "this stack", which since F4 means the
// fiber the stack is running.
//
// **The layout keeps every instruction's encoding.** The first 128 bytes, from `num` to `tracking`, are where
// they were when these were `stack`'s own fields. Every field that was past them is still past them, so on amd64
// a displacement that needed four bytes still does, and one that needed one still does
// (`TestEveryStackFieldIsTheFibersOrTheAgents`). The agent's fields that
// stood between `tracking` and `ctrl` moved after the fiber (`stack`).
//
// **Its operands are the value stack**: 0002 Q3's bare `uint64` slots plus the pinned parallel reference array.
//
// **Two arrays, one logical stack, and the validator decides which array a slot uses.** That is
// 0002's phrasing and it matters here: `num` and `refs` are not two stacks that happen to be pushed
// in step, they are one stack whose slots live in whichever array their static type requires. Since
// the validator knows every slot's type statically (#9), no slot is ever ambiguous and no tag is
// stored — which is what makes the numeric side a bare `uint64` rather than a tagged union.
//
// Depth is therefore tracked **per array**, not once. A single `sp` would be wrong in both
// directions: it would over-count the numeric array when a reference is pushed, and it cannot be
// used to index either array. The invariant a validated module guarantees is that each pop finds its
// value in the array its type names — not that the two depths bear any relation to each other.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
type fiber struct {
	// num holds every numeric slot — i32, i64, f32, f64, and v128's two halves when SIMD
	// arrives. Bare `uint64` rather than a tagged value: the reinterpretation is the opcode's
	// business, which is what `math.Float64bits` and friends are for below.
	num []uint64

	// edgeBuf is where a SIMD load with partial edge words assembles its bytes (`memory.readEdges`, ADR 0112).
	// It is per stack, so per thread, and so the unaligned load allocates nothing.
	edgeBuf [16]byte

	// refs holds every reference slot.
	//
	// **No longer empty, and the suppression is gone rather than kept.** It carried
	// `//nolint:unused // pinned by 0002 before its first consumer; retired by the first
	// reference opcode (#7)` — a claim about a design the code could not yet demonstrate — and
	// `global.get` of an externref is that first consumer, so the directive is deleted rather
	// than left to suppress nothing. That is the honest end for a suppression, and the same
	// end `pc`'s `intrange` directive came to one file over: the prose keeps the reason, the
	// directive does not outlive its subject.
	refs []ref

	// numSeq/refSeq/nextSeq/tracking are grave #206's fix (decision 0023): a monotonic push
	// sequence number per slot, lazily activated. `drop` (exec.go, opcode 0x1a) has no static
	// signal for which array holds the logical top-of-stack — no validator (#9) exists to
	// supply one, and the wire form carries no immediate at all — so it consults these instead.
	//
	// **Lazy, not always-on, and the reason is measured rather than assumed** (0023's own
	// `dropbench`): tagging every push costs +72-75% on this array's own operations regardless
	// of whether a reference is ever pushed, because 0 of the numeric core's corpus needs one at
	// all (exec.go's own header) — so the tax would be paid by nearly every function for a
	// question nearly no function asks. `tracking` stays false, `numSeq` stays nil, until the
	// first `pushRef` — mirroring `frame`'s own lazy `refs`/`isRef` allocation (value.go) for
	// the identical reason.
	//
	// **Retired, not merely made cheaper, the day #9 exists** — 0023's own stated consequence:
	// a validated `drop` reads a statically-known operand type and needs none of this.
	numSeq   []uint64
	refSeq   []uint64
	nextSeq  uint64
	tracking bool

	// The fields below are ADR 0143's, a frame's storage on its stack. They were last among `stack`'s fields so
	// that every field above kept its offset. Since F4 they follow the operands in the fiber, and each is still
	// past the first 128 bytes (`fiber`).

	// ctrl and ctrlTop are the label array every frame on this stack takes its control labels from, and
	// the top of the labels below the frame about to enter ([ADR 0143]). `runFrame` works on its labels
	// through a local view into the array from its top (the section above `roomForLabels` in control.go
	// says why a view needs nothing else). Only the capacity of `ctrl` is used; its length stays zero.
	//
	// **The labels were a local of `runFrame`, nil at entry**, so every call grew them from nothing by
	// append, and a Go function's entry is a nest of blocks: R1 (#1423) measured that append as 92% of a
	// warm Go request's bytes. From the array, a run grows it on its first descent and reuses it after.
	//
	// **ctrlTop is set by a call arm before each call and put back where the frame ends** (`popCall`, and
	// `stack.unwind` for an error), which until ADR 0162's F3 was `enterFrame`, after every `runFrame`
	// return. A frame unwound by a panic skips the put-back, and the stack is then never run again: every
	// `recover` on a non-test path ends the run whose stack it unwound. A `recover` that resumed guest code
	// on this stack, or a pool that reused stacks, would have to restore it first.
	//
	// [ADR 0143]: ../../docs/decisions/0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md
	ctrl    []label
	ctrlTop int

	// locals is the region every non-tail callee's numeric locals are taken from ([ADR 0143]). `invoke`
	// takes the callee's window from the top with `takeLocals` and truncates back when the callee has
	// ended, so a warm call allocates no locals. See `takeLocals` for why growing the region copies nothing.
	locals []uint64

	// frames and frameTop are the frame structs of this stack's non-tail calls, one per call depth,
	// allocated the first time a run reaches that depth and reused by every call at it after
	// ([ADR 0143], `takeFrame`). On the heap, as `newFrame`'s were: see `takeFrame` for why not on
	// `invoke`'s Go stack.
	frames   []*frame
	frameTop int

	// recs is the record of every wasm frame on this stack, the oldest first (ADR 0162, `callRec`). Its length is
	// the top. **Since F3 (#1523) it is where the frames are**: `runFrame`'s frame loop runs the top record, a call
	// pushes one (`pushCall`), a return pops one (`popCall`), and a tail call rebuilds the top one in place
	// (`tailRec`). The first record a driver pushes is its floor (`recKind`). A panic skips the pops as it skips
	// `ctrlTop`'s put-back, and for `ctrlTop`'s reason that needs no repair: every `recover` on a non-test path ends
	// the run whose stack it unwound. Nothing resets the stores above between runs either, since each `stack`
	// literal outside the tests makes a stack for the run it starts, and a pool that reused stacks would have to
	// empty this first. The array is reached by index, grows by doubling (`growRecs`) and is held for the stack's
	// life, as the stores above are. A root's first array is its root block's (`rootBlock`), which is why `stack`
	// has no record storage of its own.
	recs []callRec

	// cont is the continuation whose fiber this is, and nil for an agent's root fiber (ADR 0164 (b)). Because the
	// stack embeds its fiber, `s.cont` is the running continuation. A switch is one `swapFiber`, which carries this
	// field with the rest, and that keeps one invariant over every continuation `c`:
	//   - **while `c` runs, `c.fib` holds its parent's fiber**, so `c.fib.cont` is its parent, and the top record of
	//     `c.fib` is the frame whose `resume` started `c`;
	//   - **while `c` is suspended, `c.fib` holds the innermost fiber of the chain it heads**, so `c.fib.cont` is the
	//     continuation that was running at the suspend.
	// So the chain needs no parent or child pointers of its own, and a suspend through any nesting is one swap.
	//
	// **Last, so the fiber's first 128 bytes stay base's** (`TestEveryStackFieldIsTheFibersOrTheAgents`). Its 8 bytes
	// are paid for by `mayNotLeave`'s width, so the stack keeps its size class.
	cont *contObj
}

// stack is an agent's execution state: the fiber it is running (`fiber`), and what belongs to the agent whichever
// fiber that is (ADR 0162's F4, #1524). The agent's part is its thread (`t`), the component model's per-caller
// state (`ctxSlots`, `cmThreadIdx`), the realloc depth (`mayNotLeave`), and the canon call state of ADR 0144
// (`canonCallers`, `argRegion`). A switch to another fiber changes the frames the stack runs and nothing the
// agent is: the thread a guest is stopped on, the context `context.get` reads, and whether a built-in may leave
// are the agent's, wherever its frames came from.
//
// **One helper moves fibers** (`swapFiber`), and `TestEveryStackFieldIsTheFibersOrTheAgents` makes each field
// one or the other: a field added to `stack` that is neither fails it by name.
type stack struct {
	fiber

	// t is the thread this stack is executing on — decision 0050's chosen representation for
	// contract §2's T-4 slot, and the object §§3–5's per-thread state will hang off (see
	// `thread`, thread.go).
	//
	// **A pointer here rather than the slot itself, and the difference is what 0050 is about.**
	// `stack` is per-*invocation*; T-4 asks for per-*thread*. Those coincide today because a wasm
	// call reuses its caller's stack, and §7's growable continuations (v2) will make them differ by
	// creating stacks *within* one thread. A slot stored directly would then be per-continuation,
	// and a fresh stack that forgot to copy it would hold a **zero value indistinguishable from a
	// legitimate first thread** — a plausible wrong answer rather than a crash. A pointer copies
	// idempotently, and a stack that forgot holds nil.
	//
	// **ADR 0162 made §7's continuations fibers rather than stacks, and F4 (#1524) put `t` on the agent's side**
	// (`stack`). A continuation's frames run on the agent's stack when it is resumed, so `stack` is still one per
	// agent's run, and a switch moves the frames and not the thread (`TestSwapFiberMovesEveryFiberField`). The
	// paragraph above is 0050's argument as it was made, and it chose the pointer, which is unchanged.
	//
	// **Nil is legal and means "no thread context", which is every stack the host creates for its
	// own bookkeeping.** Nothing on the hot path reads this in #514's slice — the first reader is
	// #515's safepoint check — so a nil here is not yet a defect, and the three creation sites that
	// do set it (`runConst`, the start function, `invokeIndex`) hand over `&in.host`.
	//
	// **Carrying it costs the dispatch loop nothing beyond `stack`'s width, and that is measured
	// rather than assumed** — 0050's forecast 1, discharged: with the arms interleaved at
	// `-count=1` over ten rounds, no `scanbench` row moves by more than **1.32%** against the
	// registered 2% ceiling and the geomean is **-0.05%**. The forecast passed, which 0050 said it
	// would have to explain rather than bank: 8 bytes on a struct allocated once per `Invoke`
	// cannot register against bodies of 30µs to 2ms, so the ceiling was never within reach of the
	// mechanism it was aimed at. What did fail first was the instrument: three rounds of figures,
	// including a "falsified" pre-registration, were thermal drift read through sequentially-run
	// benchmark arms (grave #552).
	t *thread

	// ctxSlots is the async component-model context storage for `context.get`/`set` (gate:async
	// increment 4). It lives on the stack, not on `t`, deliberately: the model's storage is per-thread,
	// but Burroughs' thread object is shared by concurrent callers (two agents, one `in.host`), so the
	// per-caller unit is the stack — one per `Invoke`, reused by the run's nested calls (decision 0050).
	// The zero value is the model's `[0,0]`, so an unset `context.get` reads 0. This coincidence of
	// per-invocation and per-thread held under v1, and this said it was revisited when §7 growable
	// continuations split them (0050's expiry, recorded on #739). ADR 0162's F4 (#1524) is that split, and it
	// keeps the slots the agent's: a core continuation is not a component-model Thread, so a switch between
	// fibers changes nothing `context.get` reads. Two slots, matching the model's fixed storage.
	ctxSlots [2]uint32

	// cmThreadIdx is the component-model Thread index of the implicit Thread this invocation IS
	// (`canon thread.index`, ADR 0100 phase 1). Beside `ctxSlots` and for exactly its reason: the
	// model's numbering is per-Thread, Burroughs' `thread` object is shared by concurrent callers, so
	// the per-caller unit is the stack.
	//
	// **Zero means unallocated**, which is unambiguous because the reference reserves index 0
	// (`Table.array` starts as `[None]`), so no Thread can ever hold it. That is what lets the
	// component package allocate on first use without a second flag.
	cmThreadIdx uint32

	// Two fields of ADR 0162's slices stood here, in the padding after cmThreadIdx, and went with F3 (#1523):
	// `floorKind`, the kind a driver said for the next record pushed, a field rather than a parameter because
	// a parameter was a register argument on the recursive call path; and `unwound`, the verdict a frame's
	// driver left for its caller's call arm while calls recursed. With no recursive call path, the kind is a
	// parameter of the push (`stack.pushCall`), and the driver resumes a frame a catch takes itself.

	// mayNotLeave counts how deep this stack is inside a `cabi_realloc` call (#990): the reference's
	// `may_leave = False`, which `LiftLowerContext.reallocate` sets around the call, and which every canon
	// built-in but five, and every `canon_lower`, trap on. Raised by `CanonCaller.Realloc` and by
	// `Instance.InvokeMayNotLeave`, read through `CanonCaller.MayLeave`.
	//
	// **Per stack rather than per instance.** The reference's flag is the instance's. But a `realloc`
	// runs on the calling agent's own stack (`CanonCaller.Realloc` invokes it on `c.st`), and every
	// built-in it calls is dispatched by `callAdapter` from that same stack. So the stack carries the
	// flag to exactly the calls the reference checks.
	//
	// **Per stack is per agent, and that is the argument now** (#1336, ADR 0130). This said the per-stack flag
	// was sound because one agent of a component instance executes at a time (ADR 0101's run slot). In an
	// instance whose canonical memory is shared, several do. The flag stays right without that premise: a
	// realloc runs on its caller's own stack, so it marks exactly that agent's calls, and another agent's
	// built-ins are inside no realloc. The reference's instance-wide flag has no parallel agents to scope.
	//
	// **An `int32`, beside `cmThreadIdx`, since E1 (ADR 0164 (b)).** It was an `int`, and the four bytes of padding
	// after `cmThreadIdx` were wasted. Narrowing it takes that padding and frees the 8 bytes the fiber's `cont`
	// needs, so the stack stays in the 320 B class `TestAnInvokeAllocatesInBasesSizeClasses` bounds it to. A
	// nesting count of reallocs has no use for more than 2³¹.
	mayNotLeave int32

	// The fields below are ADR 0144's, a canon call's state on its stack. **They stay the agent's rather than the
	// fiber's**, the call ADR 0162 left to F4. Both serve host calls, and under ADR 0162 no host call spans a switch:
	// a suspend whose handler search reaches a barrier is unhandled rather than capture a host call's Go frames
	// (ADR 0164 (f), which made it the reference's suspension where this said it trapped). So the
	// region's lent windows, LIFO with host calls, belong at a switch to host calls below the frames that switch,
	// and a fiber that runs next lends above them and gives back before it can switch away. The callers are a cache
	// keyed by the stack and a call's depth whose entries are never written, so a canon call gets the caller a new
	// one would equal, whichever fiber's call built it. What an async lower's later realloc does to this, since it
	// runs on its caller's stack after the adapter returns, was E1's question (#1526), not F4's. ADR 0164 (f)
	// answers it for now: no component path decodes with the gate, so no realloc runs on a continuation's fiber, and
	// public reach for the gate reopens the question.

	// canonCallers is, for each call depth, the caller the last canon call at that depth on this stack built, which
	// the next call there reuses if its inputs are the same (`canonCaller`). A caller in it is never written, so one
	// a completion has stored stays as it was when the slot is replaced.
	canonCallers []*CanonCaller

	// argRegion is the region a scoped canon binding's arguments are lent from (`lendArgs`, `giveArgs`): its length
	// is the top, and a window is given back when its call returns.
	argRegion []Value
}

// swapFiber makes f the fiber the stack runs, and leaves in f the fiber it was running (ADR 0162's F4, #1524).
// Every field of the fiber moves and no field of the agent does (`stack`), which `TestSwapFiberMovesEveryFiberField`
// reads field by field.
//
// **An exchange rather than a copy, because a fiber's slices are its storage.** A fiber copied into a stack while
// the copy's source lived on would give two owners one operand array, one label array and one record array, and the
// first push through either would write the other's frames, with no error. An exchange leaves every array with one
// owner. So a whole fiber moves only here: `TestEveryFiberIsMadeInsideItsOwner` refuses a `.fiber` read or write
// anywhere else, and a `fiber` literal anywhere but inside the literal of the stack that owns it.
//
// Since E1 (#1526) its callers are cont.go's: `resume` installing a continuation, `suspend` capturing a chain, and
// a continuation's return and unwind putting its resumer's fiber back (ADR 0164 (b)). Since E2 (#1527), `cont.bind`
// visits a continuation's fiber and comes back, and a `resume_throw` installs one as `resume` does (ADR 0164 (k), (l)).
// Since E3 (#1528), a suspend's capture is `capture`, which `switchTo` shares, and a switch installs its target as
// `resume` does, visiting a bound host target's fiber as `resume`'s host branch does (ADR 0164 (n)).
func (s *stack) swapFiber(f *fiber) {
	s.fiber, *f = *f, s.fiber
}

// rootBlock is a root's first label array, its record and its frame struct, as one allocation: what a stack's root
// needs before it makes a call, at the cost the label array alone had before records (#1521).
//
// **One allocation, because an `Invoke`'s cost is its bytes.** A stack is made per `Invoke`, and the root's record
// and frame struct have to be on the heap with it, since a record is reached through the stack and holds its frame's
// pointer. F3's first build (aeb59613) held them in the stack as `recRoot` and `frameRoot`. That took the stack from
// 296 B to 584 B and from Go's 320 B size class to its 640 B class, and `invokebench`'s `Empty` read +10.73% on
// janus.local. Base's stack padded to those 584 B with pointer words read +10.59% (task 331), and padded to 512 B,
// the largest size class without a malloc header, read +7.38% (task 332). So the cost was the bytes an `Invoke`
// allocates, not the code that runs it or the header. This block puts the 264 B in the slack of the allocation the
// root's label array already made. 14 labels with the record and the frame struct are 1272 B, inside the 1280 B
// class that base's label array took, and the stack is back to its own 320 B class
// (`TestAnInvokeAllocatesInBasesSizeClasses`).
//
// **The block's labels are minLabels, and minLabels is 14 for that.** A frame is guaranteed minLabels of room above
// its top when it enters, so the root's array has to hold minLabels or its first `roomForLabels` would replace it.
// It was 16. Two labels fewer of entry room is a new label array at a call two labels sooner, and the array a call
// takes is still twice the last.
//
// A block is taken where a stack's root is pushed (`takeRoot`): the boundary (`invokeIndex`), a constant expression
// (`runConst`), the start function and a spawned agent's entry (`runEntry`). A stack with no block, which only a
// test makes, takes a record array of minRecs at its first push, as any full array grows. The record leaves the
// block at the root's first call, when the record array grows and copies it. The frame struct is the root's for
// its run, and the labels are its until a frame enters without room above them.
type rootBlock struct {
	labels [minLabels]label
	rec    [1]callRec
	frame  frame
}

// takeRoot gives a stack about to push its root a new root block (`rootBlock`), installed as its label array and
// its record array. Its frame struct is the caller's to fill if its root uses it, which only the boundary does,
// since a constant expression has no frame, and the start function and a spawned agent's entry take theirs from the
// stack's pool (`invoke`).
func (s *stack) takeRoot() *rootBlock {
	b := new(rootBlock)
	s.ctrl = b.labels[:0]
	s.recs = b.rec[:0]
	return b
}

// frame is a call's local-variable storage: 0002's parallel-array split applied to *locals*
// rather than to the value stack, since #196/#197.
//
// **Two arrays, one logical vector, same reasoning `stack` already gives.** A local's declared
// type decides which array its index lives in — `global.go`'s `get`/`set` make the identical
// choice for a global's storage, and `IsRef()` is the predicate in both places, per 0002's
// GC-traceability pin (package doc above): a Go pointer inside a `uint64` slot is invisible to
// the collector, and a ref-typed local surviving across many instructions of straight-line code
// is the ordinary case, not an edge one.
//
// **Both arrays are sized `total` and indexed by the same flat local index**, unlike `stack`'s
// two independently-sized arrays — a local's index is fixed for the function's lifetime (it
// names a *slot*, not a stack position), so `num[i]` and `refs[i]` are simply the two possible
// homes for local `i`'s value and exactly one is ever read or written, per isRef. This wastes one
// slot's width in the array a local's index does *not* use, which is the cost 0002's own
// `ref`-versus-`uint64` slot-width tradeoff already accepts elsewhere for simplicity over
// density (see ref's own doc comment on the rejected "flat store with Addr indexing into it").
//
// **`refs` and `isRef` are allocated lazily, not always alongside `num`.** Every numeric-only
// function — which is the overwhelming majority of the corpus, per exec.go's own header (0 of
// the 139-opcode numeric core's answerable population needs a reference) — pays nothing beyond
// two `nil` slices' zero cost; only a function whose signature or locals contain a reference
// type allocates either array at all. See newFrame.
type frame struct {
	num  []uint64
	refs []ref

	// isRef is a per-index bitmap: isRef[i] is true when local i is a reference type. Built
	// once at frame construction (newFrame) from the callee's params and declared locals,
	// rather than re-derived at every local.get/set/tee — the same "ask once, not per access"
	// reasoning Func.EachLocal's own doc comment gives for iterating rather than indexing a
	// flattened local-type vector. Nil when the frame has no reference locals at all, which
	// getLocal/setLocal/teeLocal treat identically to "every entry false".
	isRef []bool

	// numHi and isV128 are decision 0024's answer for a v128 local: `frame.num` is flatly
	// indexed by local index (`num[i]` is local `i`'s fixed slot for the function's whole
	// lifetime), so the stack's own "two adjacent slots" trick does not transfer — there is no
	// "push a second slot" operation for a flat array. Instead `numHi[i]` carries a v128 local's
	// high 64 bits (Bits/`num[i]` carries the low), gated by `isV128`'s bitmap exactly as `refs`
	// is gated by `isRef` — nil until the first v128 local, and every non-v128 local's access
	// cost is unchanged. See getLocal/setLocal/teeLocal's own v128 arms.
	numHi  []uint64
	isV128 []bool
}

// newFrame allocates a call frame sized for total locals on the heap: the boundary frame
// `invokeIndex` builds before its stack exists, which it then copies into its stack's root block
// (`rootBlock`). A tail callee's was one too until ADR 0162's F3 (`buildFrame`); it now takes
// the dying frame's struct and place (`tailRec`). Every other frame is a struct from the stack's
// frame pool (`takeFrame`) over a window of its stack's locals region ([ADR 0143], `takeLocals`),
// and both are filled by initFrame.
//
// [ADR 0143]: ../../docs/decisions/0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md
func newFrame(total uint64, paramTypes []binary.ValType, fn *binary.Func) *frame {
	f := &frame{}
	initFrame(f, make([]uint64, total), paramTypes, fn)
	return f
}

// initFrame makes f the frame of a call to fn over num, its numeric locals, which must be zero and
// sized for every parameter and declared local. It allocates the reference array and the isRef
// bitmap only when the function actually declares a reference-typed parameter or local — see
// frame's own doc comment for why that laziness exists. paramTypes is the callee's declared
// parameter types (for the isRef bitmap's leading entries) and fn's local groups are the declared
// locals beyond them, mirroring exactly the two sources invokeIndex's and invoke's own
// pre-#196/#197 code read to build `locals` — this is one place doing what both used to do
// separately, per the one-authority reasoning memoryFor's own doc comment gives.
//
// **The census reads `fn.Locals`' run-length groups directly, not through `Func.EachLocal`**
// (ADR 0143). The closure it passed `EachLocal` was called through a function value, so escape
// analysis sent the closure and both counters to the heap: three of the five allocations every
// call made here. A group is `EachLocal`'s own unit, so this is the same flat reading without
// materialising it, which is what #138 asks of every reader.
func initFrame(f *frame, num []uint64, paramTypes []binary.ValType, fn *binary.Func) {
	*f = frame{num: num}
	total := uint64(len(num))
	var refTotal, v128Total uint64
	for _, p := range paramTypes {
		if p.IsRef() {
			refTotal++
		} else if p == binary.V128 {
			v128Total++
		}
	}
	for _, g := range fn.Locals {
		if g.Type.IsRef() {
			refTotal += uint64(g.Count)
		} else if g.Type == binary.V128 {
			v128Total += uint64(g.Count)
		}
	}
	if refTotal > 0 {
		f.refs = make([]ref, total)
		f.isRef = make([]bool, total)
		for i, p := range paramTypes {
			f.isRef[i] = p.IsRef()
		}
		i := uint64(len(paramTypes))
		for _, g := range fn.Locals {
			for range g.Count {
				f.isRef[i] = g.Type.IsRef()
				i++
			}
		}
		// **Grave #246: a reference local defaults to `ref.null`, and Go's zero `ref` is not
		// null.** `make([]ref, total)` yields `{Null: false, Addr: 0, Inst: nil}`, which this
		// package reads as *a funcref to function 0 of the current instance* — see `ref`'s own
		// doc comment, which makes the zero value non-null deliberately, because a null and a
		// reference to function 0 must not be the same bits. So the allocation above is a claim
		// about function 0 unless this loop follows it. `eval.ml` builds locals from
		// `default_value t`, and `default_value` of a nullable reference type is `Some NullRef`
		// (`value.ml:150-152`); a non-nullable reference local is non-defaultable and validation
		// rejects the function, so every reference local that can exist defaults to null.
		//
		// **That last clause holds from 2026-08-22 and was false when this comment was written.**
		// The validator had no local-initialization rule until #452, so a non-defaultable local
		// reached this loop and was zeroed to `{Null: false, Addr: 0}` — the funcref-to-function-0
		// bits this comment is about — and the clause asserting such a local could not exist was a
		// premise about a check nobody had implemented. What it cost is worth recording as a bound
		// rather than as a scare: a `local.get` of one trapped as a null dereference at every site
		// that reads a reference, so the reachable failure was a *spurious trap* in a module the
		// spec says is invalid, never a wrong value flowing on. The clause is true now because
		// `validate.ErrUninitializedLocal` refuses the module, which is what it always claimed.
		// Dated because a comment asserting the property its own package lacks is the shape that
		// makes review confirm the bug.
		//
		// **The type was right and the allocation site did not honour it** — `table.go:156-171`
		// writes the initializer's reference into every fresh table slot *explicitly*, rather than
		// letting `make` decide, for this exact reason, so the sibling had the arm and this site
		// re-derived the allocation without it (graves #105/#243). One rung up, the lesson
		// generalizes past references: *where a domain's default differs from Go's zero value,
		// every allocation site must say so, because the type cannot.*
		//
		// **This paragraph said `table.go:134` "already writes `ref{Null: true}` into every fresh
		// table slot" until 2026-08-22 (grave #491).** Both halves had expired: #419 made that fill
		// read the *retained* initializer, so the value written is `v.ref` and a fresh table's slots
		// hold whatever the initializer said — the all-null case is now only the plain wire form,
		// whose initializer is the `ref.null ht` the decoder synthesizes. The refutation was written
		// at the referent, in words, directly above the loop, and this sentence went on asserting
		// the refuted version anyway. What let it: the only thing pointing here was a line number,
		// and a cross-file claim about a sibling's *behaviour* is in no sweep's domain. It surfaced
		// from a **line-shift** sweep — the pointer moved, and repairing the number is what made a
		// reader visit the referent. *A stale citation is a cheap tell for an expired claim.*
		//
		// Params are overwritten by the caller's arguments a moment later, so filling them is
		// redundant rather than wrong; the loop covers the whole array rather than only the
		// declared locals because "which indices are params" is a second fact to get right and
		// the redundant writes cost nothing a call does not already pay.
		for i := range f.isRef {
			if f.isRef[i] {
				f.refs[i] = ref{Null: true}
			}
		}
	}
	if v128Total > 0 {
		f.numHi = make([]uint64, total)
		f.isV128 = make([]bool, total)
		for i, p := range paramTypes {
			f.isV128[i] = p == binary.V128
		}
		i := uint64(len(paramTypes))
		for _, g := range fn.Locals {
			for range g.Count {
				f.isV128[i] = g.Type == binary.V128
				i++
			}
		}
	}
}

// minLocalsRegion is the first array a stack's locals region gets, in words. Small, because a run
// that makes no call never takes a window and one that makes a few takes a few words; the region
// doubles from there, so a deep first descent costs a logarithmic number of arrays.
const minLocalsRegion = 32

// takeLocals reserves the next `total` words of the locals region as a frame's numeric locals,
// zeroed, and returns them with the mark the caller truncates `st.locals` back to when the frame has
// ended ([ADR 0143]).
//
// **The window is a three-index slice**, so no append through it can reach the next frame's words.
//
// **Growing the region makes a new array and copies nothing into it.** Every live frame holds its own
// window into the array that was current when it was entered, and windows are taken in stack order,
// so live windows occupy disjoint positions whichever array each is in. The new array's words below
// `mark` are therefore never read through it, and an old array lives exactly as long as a window
// into it does.
//
// [ADR 0143]: ../../docs/decisions/0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md
func (s *stack) takeLocals(total uint64) (num []uint64, mark int) {
	mark = len(s.locals)
	end := mark + int(total)
	// NEUTER, run (2026-11-29, darwin/arm64): make([]uint64, mark, end) on every call, and
	// TestAWarmCallAllocatesNoLabelsOrLocals reads 1.00 allocations a call.
	if end > cap(s.locals) {
		s.locals = make([]uint64, mark, max(2*cap(s.locals), end, minLocalsRegion))
	}
	s.locals = s.locals[:end]
	num = s.locals[mark:end:end]
	// The zero default `make` gave a heap frame, which a reused window does not have.
	clear(num)
	return num, mark
}

// takeFrame is the frame struct for the next non-tail call on this stack: the one this depth used
// last, or a new one the first time a run reaches the depth ([ADR 0143]). `giveFrame` hands it back.
//
// **On the heap, and not a local of `invoke`, which is what the first build of ADR 0143 made it.** A
// local stays on the Go stack, since neither `enterFrame` nor `runFrame` leaks the pointer, so it costs
// nothing to allocate, and it was the first suspect when the janus A/B (task 283) read BigBody p3serve
// 6.39% slower: a darwin CPU profile of that row put more of `getLocal`'s time on the loads through the
// frame pointer. **That reading did not survive a controlled one.** On a local replica of the row's
// loop, interleaved ten rounds, a frame on `invoke`'s stack and a frame from here read the same, so
// darwin/arm64 does not price where the frame is, and the profile's difference was the machine's load.
//
// It stays here for amd64's sake, and that reason is an expectation, not a measurement. With the struct
// on it, the first build's `invoke` had a 0x170-byte amd64 frame against main's 0xd0; from here it is
// 0x108. So each wasm call moves the Go stack under the frames above it by less than it would, and #1036
// found janus's hot loop priced by where those frames land. From the heap, the frame is where `newFrame` put it, and a run
// allocates one per depth it reaches.
//
// **Since ADR 0162's F3 (#1523) the choice is no longer open.** A wasm call is not a Go call, and the frame's record holds
// its pointer (`callRec.locals`), so a frame on a Go stack would escape to the heap at every call. The boundary's frame,
// which `invokeIndex` builds, did escape in F3's first build, one allocation an `Invoke` more. So it is copied into the
// heap with its stack, now into its root block (`rootBlock`).
//
// [ADR 0143]: ../../docs/decisions/0143-a-frames-control-labels-and-numeric-locals-live-on-its-stack-beside-its-operands-and-the-frame-owner-gives-them-back-when-the-frame-ends.md
func (s *stack) takeFrame() *frame {
	// NEUTER, run (2026-11-29, darwin/arm64): a new(frame) on every call, and TestAWarmCallAllocatesNoLabelsOrLocals
	// reads 1.00 allocations a call.
	if s.frameTop == len(s.frames) {
		s.frames = append(s.frames, new(frame))
	}
	f := s.frames[s.frameTop]
	s.frameTop++
	return f
}

// giveFrame hands back the frame `takeFrame` gave out last. A frame with reference locals lets them go
// here, so a reference a dead frame held is not kept alive until a later call reuses the struct.
func (s *stack) giveFrame(f *frame) {
	s.frameTop--
	if f.refs != nil {
		f.refs, f.isRef = nil, nil
	}
}

// callRec is one wasm frame on its stack ([ADR 0162]): what `runFrame` held in Go locals and parameters while a wasm
// call was a Go call. **Since F3 (#1523) it is the frame**: `runFrame`'s frame loop reads the top record into Go locals
// at the head of each turn and runs it, a call pushes the callee's (`pushCall`), a return pops it (`popCall`) and the
// loop runs the caller's again from where its record says, and a tail call rebuilds it in place (`tailRec`). A walk
// of the records at a §3 stop names every frame (F1), and a catch across frames reads the caller's (F2, `stack.unwind`).
//
// **The record is written at a call, a return, a tail call and a catch, and never per instruction.** Of the frame's
// state, only `pc` and `ctrl` are assigned inside the instruction loop, and those are Go locals of it: ADR 0143's
// constraint, that nothing the loop reads per instruction is reached through `st` or the record. The head loads only
// the fields an instruction reads. `base`, `results`, `refResults` and `depth` are read from the record on the call
// and return paths that use them (`returnCall`, `callFrom`); `runFrame`'s section on its head lists every site.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
type callRec struct {
	// owner is the frame's receiver, the instance whose module fn belongs to. A call or a tail call can cross
	// instances, so it is not the caller's.
	owner *Instance
	// fn is the function the frame runs. A tail call replaces it (and owner) and keeps the record.
	fn *binary.Func
	// locals is the frame's local storage, from the stack's frame pool (`takeFrame`) for a frame `pushCall` built,
	// or the boundary's own for a root `run` entered. A tail call re-initializes the same struct for its callee.
	locals *frame
	// ends is fn's end table (`frameEnds`), read once where the frame is entered rather than at every turn.
	ends endTable
	// ctrl is the frame's label view: empty at its entry, at the label top its caller set (`base.ctrl`), and as of
	// its last call after that, or as a catch in it left it. **It is the view an exception a callee throws is matched
	// against** (`stack.unwind`), so the handlers a catch across frames sees are the ones the call arm published, and
	// no others; and it is the view the frame loop resumes the frame with, so a caller's labels after a call are the
	// ones it had.
	ctrl []label
	// base is the height of both operand stacks and the label top at the frame's entry, after its arguments were
	// popped: what a return truncates to, and what `popCall`'s arity check measures from. It is grave #251's fix,
	// which every `returnFrom` truncates to; see returnFrom for the defect and for why `branch` never had it.
	//
	// **Captured by the push after the frame's arguments were popped** (`pushCall`, and `run` for a root), which is
	// where `runFrame` captured it at its entry until F3: the entry height already *is* the base, so there is nothing
	// for a caller to compute and nothing for a caller to get wrong. A tail call keeps it (`tailRec`), as 0026's
	// trampoline kept it by re-capturing the same height. `base.ctrl` is the stack's label top at the push, for the
	// same reason (ADR 0143): a caller set it to the top of its own labels before the call, so this frame's labels
	// start there. It is read on a return (`returnCall`, `popCall`) and a call (`callFrom`), and the frame loop does
	// not load it at its head (`runFrame`); this paragraph and the neuter below sat at that load until it went.
	//
	// NEUTER, run (2026-11-29, darwin/arm64): ctrl: 0, so every frame's view starts at the array's bottom, and
	// TestACallerAndItsCalleeInOneLabelArrayKeepTheirOwnLabels reads 1015 for 3015 while the board stays green: a
	// callee overwrites its caller only when both views are in one array, and no vector has that shape.
	base frameBase
	// pc is where the frame resumes: its last call's pc+1, 0 at its entry, or the branch target of a catch that
	// caught a callee's exception in it (`stack.unwind`). **A back-edge poll does not publish it** (ADR 0162), so at a
	// stop the running frame's record names its last call, its last catch or its entry, and every record below it is
	// exact: each of those frames is suspended at its last call.
	pc int
	// results and refResults are the frame's declared result arities, by array: the original frame's, which a tail
	// call keeps (ADR 0026, property 4).
	results, refResults int
	// depth is the frame's call depth, what `callBudget` bounds. A tail call keeps it.
	depth int
	// mark is the locals region's length below the frame's window (`takeLocals`), which the region is truncated back
	// to when the frame ends.
	mark int
	kind recKind
}

// recKind is why a record is on its stack. A frame a call entered, or the floor of a driver: a Go call that runs
// guest code, from the host or from host code under a frame. **A floor ends its driver**: when the frame loop pops
// one (`popCall`), or an unwind reaches one (`stack.unwind`), `runFrame` returns to the driver, and the Go code that
// pushed the floor gives back what it took for it (`invoke`, `run`).
type recKind uint8

// The kinds start at 1, so a record that no push wrote reads as no kind rather than as a frame.
const (
	// recFrame is a frame a call arm entered, through `call`, `callIndirect` or `callRef`. Every record above a
	// floor is one.
	recFrame recKind = iota + 1
	// recRoot is a stack's first driver: the boundary and a constant expression (`run`), a spawned agent's entry
	// (`runEntry`) and the start function.
	recRoot
	// recBarrier is a driver nested on a stack that may already hold frames: a canon lower's realloc
	// (`CanonCaller.Realloc`), and under `gate:compiler` a compiled call's import call into another instance
	// (`CallImport`, ADR 0204), the two paths that re-enter guest code from Go code on the caller's stack. This
	// sentence called the realloc the one path until the compiler tier's imports slice. A realloc's
	// records sit above the adapter's caller's, with a host function's Go frames between them. The realloc is
	// not always under the adapter that was handed the caller: an async lower's result store calls it through
	// that caller later, possibly on another goroutine, so a barrier can sit above a frame suspended in a
	// different host call.
	//
	// A barrier on a continuation's fiber counts itself on that continuation while its driver runs (`Realloc`,
	// `CallImport`), and a suspend's handler search stops there (ADR 0164 (f)), so no suspension captures the Go
	// frames under it.
	recBarrier
	// recCont is a continuation's bottom record: the frame of the function `cont.new` named, pushed by that
	// continuation's first `resume` on its own fiber (ADR 0164 (d)). **It is a frame, not a floor**: its return is
	// the continuation's, which goes back to the resumer's fiber and moves the results there (`contReturned`), and the
	// frame loop goes on in the resumer. An unwind that pops one leaves the fiber the same way and goes on in the
	// resumer's records. A tail call from the bottom function keeps the kind, as `tailRec` keeps every kind.
	recCont
)

// minRecs is the first record array a stack takes past its root block's one record (`rootBlock`), in records:
// enough for a run that makes a few calls, doubling from there. It was as many as minLabels until minLabels became
// the root block's label count.
const minRecs = 16

// nextRec is the slot for a record being pushed, the new top: the array grows first if it is full (`growRecs`). The
// caller writes the whole record, before anything else can push.
func (s *stack) nextRec() *callRec {
	n := len(s.recs)
	if n == cap(s.recs) {
		s.growRecs()
	}
	s.recs = s.recs[:n+1]
	return &s.recs[n]
}

// growRecs makes room for one more record, for a push (`nextRec`): an array of minRecs past the root block's one
// record (`rootBlock`), then twice the last. A stack with no root block, which only a test makes, takes minRecs at
// its first push.
//
// **The records are copied into the new array, which the locals region and the label array never do.** A frame
// holds its own window and its own view, so those stores can leave the frames below in the old array. Nothing
// holds a record: it is reached by its index in `s.recs`, never by a pointer kept across a push, since a push can
// move the array and a kept pointer would then be a stale view of it (ADR 0143's option 5). So the array is the
// records, and growing it copies them.
func (s *stack) growRecs() {
	n := make([]callRec, len(s.recs), max(2*cap(s.recs), minRecs))
	copy(n, s.recs)
	s.recs = n
}

// popCall ends the frame at the top of the stack when it returns: **the one place a frame a call entered ends**
// ([ADR 0162]), which is ADR 0143's frame owner moved out of `invoke`. It puts the label top back to the frame's
// base, truncates the locals region to the frame's mark, gives back its frame struct, pops its record, and checks
// that the frame left exactly its declared results above its base, which is `invoke`'s check as it was.
//
// It answers whether the frame loop goes on: true when a frame a call entered returned, so the caller's record is the
// top and runs again; false when the record was its driver's floor, and then err is nil, or when the arity check
// failed, and then the error is the caller's, as `invoke`'s was its caller's call arm's.
//
// **A floor's frame struct and its results are its driver's**, so a floor is only popped here, with the label top
// and the locals region put back as for any frame. `invoke` gives back the struct it took and checks the results
// against its own call, and a root `run` entered has a struct its caller built and checks its results at the
// boundary (`invokeIndex`'s check, with its own text).
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (s *stack) popCall() (again bool, err error) {
	n := len(s.recs) - 1
	r := &s.recs[n]
	s.ctrlTop = r.base.ctrl
	s.locals = s.locals[:r.mark]
	s.recs = s.recs[:n]
	if r.kind != recFrame {
		// A continuation's bottom record is the one non-frame kind that is not a floor (ADR 0164 (d)). Tested
		// here, behind the frame test every return already makes, so a frame's return executes nothing new.
		if r.kind == recCont {
			return s.contReturned()
		}
		return false, nil
	}
	s.giveFrame(r.locals)
	if gotNum, gotRef := len(s.num)-r.base.num, len(s.refs)-r.base.ref; gotNum != r.results || gotRef != r.refResults {
		return false, fmt.Errorf("%w: a called function declares %d numeric and %d reference results "+
			"and left %d numeric, %d reference values on the stack",
			ErrEngineInvariant, r.results, r.refResults, gotNum, gotRef)
	}
	return true, nil
}

// returnCall is a return from the frame at the top of the stack: `returnFrom` against the frame's base and declared
// results, then the frame's end (`popCall`). It answers as `popCall` does, and false with returnFrom's error.
//
// **It reads `base`, `results` and `refResults` from the record**, since a return is a per-call path and the frame
// loop does not hold them in Go locals (`runFrame`'s section on its head: ADR 0143's constraint governs what an
// instruction reads, and a return is not one). In F3's first build the frame loop read them at its head and passed
// them here, as it had passed them to `returnFrom` when they were its parameters, and the driver's catch passed the
// record's own (`stack.unwind`).
func (s *stack) returnCall() (again bool, err error) {
	r := &s.recs[len(s.recs)-1]
	if err := returnFrom(s, r.base, r.results, r.refResults); err != nil {
		return false, err
	}
	return s.popCall()
}

// publishCall writes the call a frame is about to make into its own record, the top one: the frame resumes at
// pc+1, the instruction after the call, and its labels are ctrl. Every call arm in `runFrame` does this before the
// call (through `callFrom` for the three that can enter guest code), host callees included, since a host call is
// where a frame is suspended at a stop that a blocked caller satisfies (contract §3 SP-2). It is a store at a call
// and never at an instruction: `runFrame` reads `pc` and `ctrl` only from its locals (ADR 0143's constraint).
//
// **Since F3 it is also how a caller resumes**: the frame loop reads the caller's record back when its callee
// returns, so the pc and view published here are where it goes on. And the view published here is the one a wasm
// callee's exception is matched against (`stack.unwind`, since F2). A host callee's error reaches the arm itself
// and is matched there, against the local view.
//
// The top record is the frame's because every record a callee pushes is popped before the frame's instruction
// loop runs again, whatever the callee returned. Only a panic skips that, and a panic ends the run.
func (s *stack) publishCall(pc int, ctrl []label) {
	r := &s.recs[len(s.recs)-1]
	r.pc, r.ctrl = pc+1, ctrl
}

// callFrom is a call arm's half of a call that can run guest code (`call`, `call_indirect` and `call_ref`). It
// raises the stack's label top to the top of the calling frame's labels (ADR 0143; opCall's arm says why), publishes
// the call into the frame's record as `publishCall` does, and answers the frame's depth for the callee's budget
// check (`callBudget`).
//
// **It reads `base.ctrl` and `depth` from the record**, the top one, which is the calling frame's for
// `publishCall`'s reason. A call is a per-call path, so these reads are not the per-instruction reads ADR 0143's
// constraint forbids, and the frame loop holds neither in a Go local (`runFrame`'s section on its head). A
// `return_call` to a host function publishes with `publishCall` alone: its frame is ending, so it has no labels to
// keep above a callee's and no depth to charge.
func (s *stack) callFrom(pc int, ctrl []label) (depth int) {
	r := &s.recs[len(s.recs)-1]
	s.ctrlTop = r.base.ctrl + len(ctrl)
	r.pc, r.ctrl = pc+1, ctrl
	return r.depth
}

// getLocal, setLocal, and teeLocal read/write local index idx, dispatching on the frame's own
// isRef/isV128 bitmaps exactly as global.go's get/set dispatch on a global's declared type — the
// local.get/set/tee arms in exec.go are these three's only callers, and none of them needs to
// know which array (or array pair, for v128) backs an index because the frame does.
func (f *frame) getLocal(idx uint64, st *stack) {
	if len(f.isRef) > 0 && f.isRef[idx] {
		st.pushRef(f.refs[idx])
		return
	}
	if len(f.isV128) > 0 && f.isV128[idx] {
		st.pushV128(f.numHi[idx], f.num[idx])
		return
	}
	st.pushNum(f.num[idx])
}

func (f *frame) setLocal(idx uint64, st *stack) error {
	if len(f.isRef) > 0 && f.isRef[idx] {
		if st.lacksRef(1) {
			return st.refUnderflow(1)
		}
		f.refs[idx] = st.popRef()
		return nil
	}
	if len(f.isV128) > 0 && f.isV128[idx] {
		if st.lacksNum(2) {
			return st.numUnderflow(2)
		}
		f.numHi[idx], f.num[idx] = st.popV128()
		return nil
	}
	if st.lacksNum(1) {
		return st.numUnderflow(1)
	}
	f.num[idx] = st.popNum()
	return nil
}

// teeLocal is setLocal without consuming the stack's top — local.tee's own semantics, peeking
// rather than popping so the value survives for the next instruction.
func (f *frame) teeLocal(idx uint64, st *stack) error {
	if len(f.isRef) > 0 && f.isRef[idx] {
		if st.lacksRef(1) {
			return st.refUnderflow(1)
		}
		f.refs[idx] = st.refs[len(st.refs)-1]
		return nil
	}
	if len(f.isV128) > 0 && f.isV128[idx] {
		if st.lacksNum(2) {
			return st.numUnderflow(2)
		}
		// Peek the top two slots without popping: pushV128's own order is hi then lo, so lo is
		// the stack's true top and hi sits one slot below it.
		f.numHi[idx] = st.num[len(st.num)-2]
		f.num[idx] = st.num[len(st.num)-1]
		return nil
	}
	if st.lacksNum(1) {
		return st.numUnderflow(1)
	}
	f.num[idx] = st.num[len(st.num)-1]
	return nil
}

// len reports the frame's declared local count, for badLocal's bounds message.
func (f *frame) len() int { return len(f.num) }

// pushNum pushes a raw numeric slot.
//
// Every numeric push funnels through here rather than appending at each opcode, so the one place
// that knows the stack's representation is the stack. The i32 case is worth naming: a 32-bit value
// occupies a full slot with its high bits **zero**, because `i32.const -1` is `0xFFFFFFFF` and not
// `0xFFFFFFFFFFFFFFFF` — an i32 is not a sign-extended i64, and conflating them makes `i64.extend_i32_u`
// a no-op when it is not one. The decoder already sign-extends s32 immediates into `Imm0`, so the
// truncation belongs at the push rather than in each opcode.
//
// **Tags the slot with a push sequence number, but only when `tracking` is on** (0023, grave
// #206) — `drop`'s own signal for which array holds the logical top, and lazily maintained for
// 0023's own measured reason: tagging unconditionally costs **+71.9–75.1% even on runs that never
// push a reference at all**, since the cost is the extra append/reslice on this array's own
// operations, not anything about references.
//
// **That sentence used to read "costs the same whether or not a reference is ever pushed," and the
// equality is withdrawn** (ADR 0023's amendment of 2026-09-03, from the [#612] audit): it rested on
// two overlapping ranges measured with the arms run consecutively rather than interleaved, which
// cannot resolve a difference that small. The *level* is what carries the gating decision and the
// level is what this comment now states — a figure an order of magnitude outside this hardware's
// own 4.1–9.1% same-code drift. Kept as a comment rather than deleted because this is the one place
// in the engine that cited the withdrawn claim as a measured reason, and a withdrawal with no site
// in the tree is a withdrawal only the ADR's own readers ever learn about.
//
// [#612]: https://github.com/scttfrdmn/burroughs/issues/612
func (s *stack) pushNum(v uint64) {
	s.num = append(s.num, v)
	if s.tracking {
		s.numSeq = append(s.numSeq, s.nextSeq)
		s.nextSeq++
	}
}

// popNum pops a raw numeric slot.
//
// **No underflow check, and that is a layering decision rather than an omission.** Stack underflow
// is `type mismatch` — a *validation* verdict (#9) — so a validated module cannot underflow, and
// checking here would either duplicate the validator or make the interpreter reject a module for a
// reason the spec assigns to another layer. Until #9 exists this is a real precondition on the
// caller, which is why `Invoke` refuses to run a module it has not been able to check the arity of;
// stated here because an unchecked pop is the kind of thing that reads as an oversight.
func (s *stack) popNum() uint64 {
	v := s.num[len(s.num)-1]
	s.num = s.num[:len(s.num)-1]
	if s.tracking {
		s.numSeq = s.numSeq[:len(s.numSeq)-1]
	}
	return v
}

// pushV128 pushes a v128 value as two adjacent numeric slots, hi then lo, sharing **one**
// sequence number across both slots (decision 0024).
//
// **Never two independent `pushNum` calls.** That would give the two slots two different push
// sequence numbers under 0023's tracking, and a `drop` or `branch` landing between them would see
// two different ages for what is logically one value — grave #206's shape one layer up, since
// nothing would signal that the two slots are a single unit rather than two independent numerics.
// This function is the one place a v128 enters the stack, so the atomicity is structural rather
// than a discipline every future 0xfd arm has to remember. TestV128SharesOneSequenceNumberAcrossBothSlots
// (0024's own vecbench) pins this by mutation: reverting to two independent appends is watched to
// fail before this shape is trusted.
//
// Hi first, lo second, matching `Instr.Imm0`/`Imm1`'s own little-endian half ordering
// (`binary/instr.go`'s `immV128` decode arm) and `popV128`'s own pop order below.
func (s *stack) pushV128(hi, lo uint64) {
	// **A v128 push activates tracking itself, exactly as pushRef does, and for the identical
	// reason: `drop` needs the two slots' shared sequence number to recognize a v128 top even
	// in a function that never pushes a reference at all.** Without this, a v128-only function
	// would leave `tracking` false, `numSeq` nil, and `drop`'s own v128-pair check (which reads
	// `numSeq`) could never fire — reproducing grave #206's shape for the population 0023's own
	// gating was never measured against, since no v128 value existed when that ADR was written.
	//
	// **Grave #215: the interaction-defect class.** 0023's activation condition named its
	// historical trigger (the first reference pushed) rather than the property it protects
	// (every live multi-slot unit carries orderable sequence numbers) — refs were the first
	// customer, not the only possible one, and 0024 introduced a second without either ADR's
	// author knowing to check the other's gate. The fix states the property, not the trigger:
	// this activation runs on *any* multi-slot push, matching the guarantee's real scope.
	if !s.tracking {
		s.tracking = true
		s.numSeq = make([]uint64, len(s.num))
		for i := range s.numSeq {
			s.numSeq[i] = s.nextSeq
			s.nextSeq++
		}
	}
	seq := s.nextSeq
	s.nextSeq++
	s.num = append(s.num, hi, lo)
	s.numSeq = append(s.numSeq, seq, seq)
}

// popV128 pops a v128 value pushed by pushV128, returning its hi and lo halves in that order.
//
// Two `popNum` calls in LIFO order — lo pops first (it was pushed last), hi second — which is
// why the return is `(hi, lo)` rather than pop order: the caller wants the value's own two
// halves, not the mechanics of how they left the stack.
func (s *stack) popV128() (hi, lo uint64) {
	lo = s.popNum()
	hi = s.popNum()
	return hi, lo
}

// pushRef pushes a reference slot, and popRef pops one.
//
// The reference half of `pushNum`/`popNum`, deliberately written to the same contract: the pop
// does **not** check depth, because underflow is `type mismatch` and that verdict is #9's (see
// popNum, which states the reasoning this pair inherits rather than restating it). Callers that
// cannot rely on a validator call needRef first, exactly as the numeric arms call needNum.
//
// These are the first writers to `refs` since 0002 pinned it — the event that field's comment
// named as its retirement condition for the `unused` suppression.
//
// **The first `pushRef` in a frame's life activates sequence tracking and backfills `numSeq`**
// (0023) — every numeric slot already on the stack needs a sequence number too, ascending in
// push order starting below `nextSeq`, or the invariant "every live slot has one" breaks the
// moment `drop` is asked about a stack mixing pre- and post-activation slots. Correct because
// nothing has been popped between actual push order and now, so ascending backfill order matches
// the slots' real relative age.
func (s *stack) pushRef(r ref) {
	if !s.tracking {
		s.tracking = true
		s.numSeq = make([]uint64, len(s.num))
		for i := range s.numSeq {
			s.numSeq[i] = s.nextSeq
			s.nextSeq++
		}
	}
	s.refs = append(s.refs, r)
	s.refSeq = append(s.refSeq, s.nextSeq)
	s.nextSeq++
}

func (s *stack) popRef() ref {
	r := s.refs[len(s.refs)-1]
	s.refs = s.refs[:len(s.refs)-1]
	s.refSeq = s.refSeq[:len(s.refSeq)-1]
	return r
}

// drop implements opcode 0x1a: pop whichever of `num`/`refs` holds the logical top-of-stack
// value, decided by comparing the two arrays' top sequence numbers (0023, grave #206) — an
// absent array (nothing tracked yet, or empty) reads as older than everything, so a `drop` on a
// stack that has never pushed a reference is exactly today's `popNum`, at the cost of one
// length check.
//
// **Before this, `drop` always called `popNum`, silently corrupting the stack whenever the
// logical top was actually a reference** — confirmed with a three-instruction reproducer
// carrying no exception-handling machinery at all: `(ref.null func) (drop) (i32.const 7))`
// returned garbage instead of 7. See grave #206 and decision 0023 for the diagnosis and the
// measurement behind this fix.
func (s *stack) drop() {
	numTop, refTop := int64(-1), int64(-1)
	if s.tracking && len(s.numSeq) > 0 {
		numTop = int64(s.numSeq[len(s.numSeq)-1])
	}
	if len(s.refSeq) > 0 {
		refTop = int64(s.refSeq[len(s.refSeq)-1])
	}
	if refTop > numTop {
		s.popRef()
		return
	}
	// **A v128's two slots share one sequence number (decision 0024's own `pushV128`), so a
	// single matching pair at the numeric top is the signal that the logical top is one v128
	// value, not two independent numerics** — `popNum` alone would remove only the low half,
	// leaving the high half behind as a stray slot the next instruction reads as garbage. This
	// is `drop`'s own gap in 0024's ADR: the ADR named the push/pop *atomicity* but not that
	// `drop` itself, having no static operand type (#9's absence, same reason the sequence
	// numbers exist at all), must recognize the two-slot pair before popping either half.
	if s.topIsV128() {
		s.popV128()
		return
	}
	s.popNum()
}

// topIsV128 reports whether the logical top of the numeric stack is one v128 value rather than
// two independent numeric slots, by the shared sequence number `pushV128` gives both halves
// (decision 0024).
//
// **Extracted rather than inlined twice, and grave #242 is why.** `drop` and `select` are Wasm's
// two *parametric* instructions — the two whose operand types the opcode does not name — so they
// are exactly the two arms that must recognize a multi-slot value at runtime instead of being told
// its width. `drop` was taught this (grave #206's fix, extended for 0024); `select` was not, and
// re-derived the naive "one operand is one slot" shape, popping three slots for a v128 select's
// five and orphaning two halves on the stack. One predicate, both callers: the next parametric
// arm finds the mechanism instead of re-deriving it, which is the whole content of *lessons are
// indexed by shape, not by file*.
//
// Requires `tracking`, and that is not a caveat: `pushV128` activates tracking itself (grave
// #215), so any stack that has ever held a v128 has the sequence numbers this reads.
func (s *stack) topIsV128() bool {
	return s.tracking && len(s.numSeq) >= 2 &&
		s.numSeq[len(s.numSeq)-1] == s.numSeq[len(s.numSeq)-2]
}

// needRef is needNum for the reference array.
//
// **A separate check, not a shared one taking a length**, because the two arrays are one logical
// stack with *independent* depths (see the stack type): a single helper reading one array would
// answer the other's question wrongly, and the invariant a validated module gives is per-array.
// The message names references so that a shortfall is not read as a missing numeric operand.
//
// Its message is built out of line, for needNum's reason, so it inlines (ADR 0147), and `runFrame` and the locals
// accessors use lacksRef and refUnderflow at the site instead, for needNum's measured reason.
func (s *stack) needRef(n int) error {
	if s.lacksRef(n) {
		return s.refUnderflow(n)
	}
	return nil
}

// lacksRef reports whether the reference stack holds fewer than n references: needRef's check without its error
// (ADR 0147).
func (s *stack) lacksRef(n int) bool { return len(s.refs) < n }

// refUnderflow is needRef's error, built out of line so needRef inlines (ADR 0147).
func (s *stack) refUnderflow(n int) error {
	return fmt.Errorf("%w: stack has %d references, an instruction wanted %d",
		ErrEngineInvariant, len(s.refs), n)
}

// pushI32 pushes an i32, zero-extended into its slot.
//
// The zero-extension is the whole function. `uint64(uint32(v))` rather than `uint64(v)`: the latter
// sign-extends a negative i32 across the high 32 bits, which makes the slot hold a *different value*
// than the module's, invisibly, on every negative constant. Wrapped as a named helper so that the
// conversion is written once rather than at each of the arithmetic opcodes.
func (s *stack) pushI32(v int32) { s.pushNum(uint64(uint32(v))) }

// popI32 pops an i32 from its slot, discarding the high bits.
//
// Symmetric with pushI32, and the truncation is deliberate rather than defensive: a validated module
// only ever finds an i32 here, but `i32.wrap_i64` and the load instructions produce slots whose high
// bits are meaningful to a *different* type, so reading the low 32 is the type's own semantics.
func (s *stack) popI32() int32 { return int32(uint32(s.popNum())) }

// pushI64 and popI64 are the identity cases, present so that every opcode reads the same way.
//
// A no-op wrapper earns its place here by making the *absence* of a conversion explicit: an i64 slot
// needs no adjustment, and a reader comparing the i32 and i64 arms should see that difference stated
// rather than infer it from one arm calling a helper and the other not.
func (s *stack) pushI64(v int64) { s.pushNum(uint64(v)) }

func (s *stack) popI64() int64 { return int64(s.popNum()) }

// pushF32 pushes an f32 by its bit pattern, zero-extended.
//
// **`math.Float32bits`, never a numeric conversion**, and this is the reason the whole family exists
// as helpers. `uint64(f)` truncates a float to an integer; `Float32bits` reinterprets its bits, which
// is what a wasm value stack holds. The two compile without complaint and differ on every non-integral
// value — and every NaN, which is the case the suite tests hardest: a payload-preserving NaN is
// exactly what a numeric conversion destroys.
func (s *stack) pushF32(v float32) { s.pushNum(uint64(math.Float32bits(v))) }

func (s *stack) popF32() float32 { return math.Float32frombits(uint32(s.popNum())) }

// pushF64 and popF64 are the 64-bit pair, and the bit-pattern discipline is identical.
//
// This is the first pair the engine actually uses: `float_literals.wast:233` is
// `(assert_return (invoke "4294967249") (f64.const 4294967249))`, whose body is one `f64.const` and
// an `end`. So the first instruction Burroughs ever executes reads its immediate through
// `Float64frombits`, and getting that reinterpretation wrong would produce a plausible number
// (4294967249 is integral) while being wrong for every value that is not.
func (s *stack) pushF64(v float64) { s.pushNum(math.Float64bits(v)) }

func (s *stack) popF64() float64 { return math.Float64frombits(s.popNum()) }

// RefPayload names which constructor a non-null reference value's payload is — the boundary's
// mirror of `ref`'s own payload discriminators, carried as **one enumerated field rather than a
// family of bools** (decision 0039 decision 1).
//
// **Why an enum and not the three or four bools `ref` itself uses.** The kinds are mutually
// exclusive and a bitfield does not say so, so `IsI31 && IsStruct` would be constructible at a
// boundary the host writes to and every reader would need a precedence order to be safe. Inside
// `ref` the bools are right — each earlier kind announces itself by a non-nil pointer, and 0020's
// one-field-per-payload-kind shape is that package's own — but a *boundary* value should not be
// able to spell a value the engine cannot produce. 0039 priced both and chose this; the ADR's
// option 1 is the bool family, declined on exactly that invalid-combination ground.
//
// **It reads against the authority rather than against `ref`.** `assert_ref_pat`
// (`script/runner.ml:464-476`) dispatches on the runtime **value constructor** and reads no static
// type at all, and a constructor is what OCaml's own `ref_` type is: `NullRef`, `HostRef`,
// `I31Ref`, `StructRef`, `ArrayRef`, `FuncRef`, `ExnRef`. So the harness's oracle needs the
// constructor, which is the fact `fromRef` used to drop.
//
// **`IsHost` migrated into this rather than being joined by it.** `RefKind == PayloadHost` is the
// same fact the bool stated, and keeping both would be two places holding one fact. 0027 decision
// 3's stamped bit is not repudiated — it is member one of the enum that generalizes it, and its
// argument (identity 0 is a legitimate host reference, so a zero `RefID` cannot select the kind) is
// *why* the discriminator has to be a field at all.
type RefPayload uint8

// The payload kinds. Members are the reference's own constructor set; `PayloadNone` is the zero
// value so a `Value` nobody set names no payload rather than naming the first one.
const (
	// PayloadNone is the zero value, and it covers three separate situations rather than one: a
	// numeric Value, a **null** reference (whose payload is the absence of one — `NullRef` is
	// nullary, grave #266), and a non-null reference with no discriminator set at all, which is
	// the engine inconsistency `typeOfRef`'s own default arm reports rather than a payload kind.
	PayloadNone RefPayload = iota

	// PayloadHost is `script.ml`'s `HostRef of int32` — the harness's `(ref.host N)`, whose
	// identity is RefID. Member one because it is `IsHost` generalized (see the type's comment).
	PayloadHost

	// PayloadI31 is `i31.ml`'s `I31Ref of int` — the payload itself crosses, in I31.
	PayloadI31

	// PayloadStruct and PayloadArray are `aggr.ml`'s `StructRef`/`ArrayRef`. The payload itself
	// does **not** cross: a `*gcObj` is guest-allocated and is not expressible in a Value (0002's
	// GC-precision pin, and 0039's option 4 declines exporting a predicate over it instead). What
	// crosses is which of the two constructors it is, which is all `assert_ref_pat` reads.
	PayloadStruct
	PayloadArray

	// PayloadFunc is `instance.ml`'s `FuncRef of func_inst`. The function index rides in Bits and
	// the defining instance does not cross at all — Value.RefID's own scope statement.
	PayloadFunc

	// PayloadExn is `exn.ml`'s `ExnRef of exn`, and like the aggregates only the constructor
	// crosses.
	PayloadExn

	// PayloadPastEnd is **not a payload kind**, and it is *exported anyway* — the one thing about it
	// that needs an argument, since a sentinel that is not part of the vocabulary would naturally be
	// unexported. It is exported because the boundary it guards is crossed by **two other packages**:
	// the public `burroughs` package maps this enum at `convert.go`, and `internal/spec`'s harness
	// glue maps it again, and a control in either one can only derive the domain from the type's own
	// definition if it can name the bound. Unexported, each would have to enumerate the members it
	// knew about — which is the enumerated-domain defect the sentinel exists to prevent, reappearing
	// in the instrument built to prevent it. The name carries the warning that unexportedness would
	// have carried, and no switch treats it as a kind.
	//
	// It is the domain's upper bound, declared inside
	// this block so that `iota` maintains it: a member added above this line moves it, and every
	// control that iterates `PayloadNone`..`PayloadPastEnd` sees the new member without anyone
	// remembering to update a count written down somewhere else. That is the difference between a
	// domain derived from the type's own definition and one enumerated beside it, which is Scott's
	// condition on the 0039 stamp — *an enum whose whole purpose is to grow must fail loudly the
	// first time it does*. Every switch over this type names it, for the same reason the RefClass
	// switches in `internal/spec` name their own unreachable members: so `exhaustive` can confirm a
	// stated reading exists for each, rather than one being absorbed by a `default`.
	PayloadPastEnd
)

// payloadNames spells each member for String, and is the domain the exhaustiveness control checks
// the conversion tables against — one map, so a member added without a name is a missing row.
var payloadNames = map[RefPayload]string{
	PayloadNone:   "none",
	PayloadHost:   "host",
	PayloadI31:    "i31",
	PayloadStruct: "struct",
	PayloadArray:  "array",
	PayloadFunc:   "func",
	PayloadExn:    "exn",
}

func (p RefPayload) String() string {
	if n, ok := payloadNames[p]; ok {
		return n
	}
	return fmt.Sprintf("RefPayload(%d)", uint8(p))
}

// Value is one wasm value crossing the host boundary, carrying its type.
//
// **Tagged, unlike the stack**, and the asymmetry is the point rather than an inconsistency. On the
// stack the validator knows every slot's type statically, so a tag would be redundant weight in the
// hottest structure in the engine. At the boundary there is no validator: a host calling `Invoke`
// hands over values whose types must be *checked* against the function's signature, and a caller
// receiving results has no other way to know what it got. So the tag exists exactly where the static
// knowledge stops.
//
// This is the shape the §4 host contract will need too, which is why it is exported now rather than
// kept internal.
//
// **Widened for a reference value, since #196/#197** — the internal `ref` struct's fields, made
// safe to export by *narrowing* rather than by exposing `*Instance` directly (§4's host contract
// cannot construct a `ref{Inst: *Instance}` from outside this package, and should not need to):
// Null and RefID are exported directly, and what `ref.Inst`/`ref.Addr` mean externally is scoped
// down to exactly what #197's own population measurement found the corpus needing — see RefID's
// own doc comment for the reasoning, and invokeIndex/toRef for the two directions this crosses.
type Value struct {
	Type binary.ValType

	// Bits is the value's representation, read according to Type — the same discipline as the
	// numeric stack, so crossing the boundary is a tag being attached rather than a
	// representation being converted. A reference's representation is Null/RefKind/RefID/I31
	// below, never a bit pattern, because a Go pointer (what `ref.Inst` carries internally)
	// cannot honestly be flattened into a `uint64` without reintroducing the GC-invisibility
	// hazard 0002's whole parallel-array pin exists to avoid.
	//
	// **One exception, and it is stated because this sentence used to deny it.** It read "unread
	// when Type.IsRef()", while `fromRef` had been writing a **funcref's function index** here for
	// as long as it had a non-externref arm, and `toRef` had been reading it back — so the comment
	// asserted the property the code lacked, which is the shape that makes review confirm a bug.
	// The index rides here rather than in RefID because RefID's own scope statement is about a
	// funcref's *identity* (which needs the defining instance too, and does not cross); a bare
	// index in the caller's own instance is the one thing that does. Read exactly when
	// RefKind == PayloadFunc, and measured: 0 corpus vectors read it in either direction, so it is
	// a shape the boundary carries rather than one it is exercised on.
	Bits uint64

	// Hi is a v128 value's high 64 bits (decision 0024) — meaningful only when Type == V128, in
	// which case Bits holds the low 64 bits. A v128 is the one type this boundary carries in two
	// words rather than one, mirroring `Instr.Imm0`/`Imm1`'s own wire-format packing and
	// `stack.pushV128`/`popV128`'s own hi/lo pair; every other numeric type leaves this zero and
	// unread, exactly as Null/RefID are unread for a numeric Value.
	Hi uint64

	// Null is this reference's nullity — meaningful only when Type.IsRef(). A null reference
	// crosses the boundary as `Value{Type: <ref type>, Null: true}` in both directions and
	// needs nothing else, which is also the *only* funcref shape #197's own population
	// measurement found any corpus vector passing as an **argument**: 0 vectors pass a
	// non-null funcref through `Invoke`, so a non-null funcref argument is out of this
	// widening's scope exactly as `readRefConst`'s own doc comment states for `ref.func` as a
	// harness-side literal — the two scope statements are the same measurement, cited once.
	Null bool

	// RefKind is **which constructor** this non-null reference is — see RefPayload above for why
	// it is one enumerated field and not a family of bools, and for what it replaced. Meaningful
	// only when Type.IsRef() && !Null, where it is also the field that selects which of RefID and
	// I31 below carries a payload at all.
	//
	// **This is `IsHost` generalized, and the generalization was forced by measurement rather than
	// by taste.** The bit's own argument survives verbatim in the enum: until slice 3 the only
	// non-null reference this boundary could carry with an identity was an externref, and the only
	// externref the corpus spells is `(ref.extern N)` — so `Type == ExternRef && !Null` implied
	// "identity in RefID" and no discriminator was needed. It stopped implying it the moment
	// `extern.convert_any` got an arm: `externalize-i` (`extern.wast:29-31`) returns an externref
	// wrapping an **i31**, a **struct** or an **array**, none of which has an identity at all, and
	// `r.Addr` is 0 for every one of them. Without a discriminator `fromRef` would hand those
	// results out as `RefID: 0` — i.e. as `(ref.extern 0)`, a host identity the value does not have
	// and that `extern.wast:37` genuinely uses for a *different* reference. No vector catches that
	// (`:46-49` expect the bare `(ref.extern)` pattern, which admits any non-null externref), which
	// is the accept direction: the fabrication is green by construction, so the discriminator is the
	// only thing that can be wrong instead.
	//
	// What #270/0039 added is that **naming three kinds is not enough when the corpus asks about
	// five**: `assert_ref_pat` dispatches on the constructor, so `(ref.i31)`, `(ref.struct)` and
	// `(ref.array)` as expected results each need the constructor to arrive here, and a bool that
	// only distinguishes host-from-not answers none of them.
	//
	// PayloadHost for `(ref.extern N)` in both directions — `parser.mly:1502` is
	// `Extern.ExternRef (Script.HostRef N)`, an externalized *host* reference, which is why
	// `ExternRef` below sets it, and equally for a **bare** `(ref.host N)` at an `anyref` parameter
	// (`parser.mly:1501`, `extern.wast:42`), which differs in its static Type and not in its
	// payload. `PayloadNone` for a non-null reference whose constructor the engine could not
	// determine, which is an engine inconsistency rather than a kind (see the member's comment).
	RefKind RefPayload

	// RefID is a **host** reference's opaque identity — this Value's mirror of `ref.extern N`'s
	// and `ref.host N`'s N, present so a caller can construct and inspect one without reaching
	// into the package-internal `ref`/`Extern` types. Meaningful exactly when
	// **RefKind == PayloadHost** — a condition that used to read "when Type == ExternRef and
	// !Null", stopped being equivalent when an externref could wrap a GC payload, and was `IsHost`
	// before the kind subsumed it. Zero is a legitimate identity, exactly as spec.Val.Extern's own
	// comment states, so RefID must never be read as "unset" — Null is the field that means that,
	// and RefKind is the field that says whether this one is a value at all.
	//
	// **No funcref-identity field, and that is a scope boundary stated rather than hidden.** A
	// non-null funcref crossing this boundary would need to name *which* function in *which*
	// instance (ref.Addr, ref.Inst) — the pair 0017 Q2/grave #163 established a funcref
	// always needs — and the only two ways to spell that publicly are exposing `*Instance`
	// (declined; see this type's own doc comment) or accepting a function *index in the
	// callee's own instance* (which is what a hypothetical `ref.func $name`-as-argument would
	// operationally mean). The corpus needs neither: measured over testdata/spec, 0 vectors
	// pass a non-null funcref as an invoke argument. Building either shape now would be
	// premature generality for a consumer that does not exist (0006), so this stays a stated
	// gap rather than a silent one — a future non-null funcref argument surfaces as
	// ErrUnsupportedOp at invokeIndex's parameter loop, named, rather than as a wrong value.
	RefID uint32

	// I31 is an i31 reference's payload — the 31-bit value itself, held unsigned exactly as
	// `ref.I31` holds it internally, so the sign interpretation stays the one decision that made
	// it (`i31.get_s`/`i31.get_u` are two instructions over one representation) and this boundary
	// does not pick a side. Meaningful exactly when RefKind == PayloadI31.
	//
	// **Separate from RefID rather than sharing it**, though they are the same width and never both
	// live. A shared field would need every reader to consult RefKind before it could name what it
	// read, and the two are different *kinds* of thing: RefID is an identity the host chose and the
	// engine only carries, I31 is a value the guest computed. `extern.wast:53` round-trips one
	// through `externalize`/`internalize` and asserts `(ref.i31)`, so the payload crosses outward;
	// nothing in the corpus passes one inward, and `toRef` reconstructs it anyway because the
	// reconstruction is total and a one-directional field would be the asymmetry needing the
	// comment.
	I31 uint32
}

// F64 constructs an f64 Value from a float.
func F64(v float64) Value { return Value{Type: binary.F64, Bits: math.Float64bits(v)} }

// F32 constructs an f32 Value from a float.
func F32(v float32) Value { return Value{Type: binary.F32, Bits: uint64(math.Float32bits(v))} }

// I32 constructs an i32 Value, zero-extended into its slot.
func I32(v int32) Value { return Value{Type: binary.I32, Bits: uint64(uint32(v))} }

// I64 constructs an i64 Value.
func I64(v int64) Value { return Value{Type: binary.I64, Bits: uint64(v)} }

// NullRef constructs a null reference Value of the given reference type — the only funcref
// argument shape the corpus needs (see Value.RefID's doc comment) and one of two externref
// argument shapes.
func NullRef(t binary.ValType) Value { return Value{Type: t, Null: true} }

// ExternRef constructs a non-null externref Value carrying the given opaque host identity —
// the harness's `(ref.extern N)`, which is `Extern.ExternRef (Script.HostRef N)` in the
// reference's own script parser (`parser.mly:1502`).
//
// **So this is an *externalized host* reference and not a bare one, which is a correction rather
// than a clarification.** The distinction had no referent before slice 3: `toRef` produced
// `ref{Addr: id}` with no discriminator at all, so the value was neither externalized nor host
// and nothing could tell. It acquired one the moment `any.convert_extern` got an arm — that arm
// refuses a non-null operand whose `Externalized` bit is clear (`externop.go`, and `eval.ml:929-933`
// has no arm for one), so `extern.wast:37`'s `(invoke "init" (ref.extern 0))` reached the engine as
// a shape the reference cannot produce and was reported as unvalidated. `(ref.host N)` is the bare
// spelling (`parser.mly:1501`) and is HostRef below: the two differ in their static Type — an
// externalized host reference is an `externref`, a bare one is an `anyref` (`script.ml:80`) — and
// not at all in their payload, which is why one enumerated kind serves both.
func ExternRef(id uint32) Value {
	return Value{Type: binary.ExternRef, RefKind: PayloadHost, RefID: id}
}

// HostRef constructs a **bare** host reference Value carrying the given opaque identity, at the
// given reference type — the harness's `(ref.host N)`, which `parser.mly:1501` makes a plain
// `Script.HostRef N` with no `Extern.ExternRef` wrapper around it.
//
// The type is a parameter rather than fixed, because a bare host reference's static type is
// whatever the signature it is crossing at says: `extern.wast:42` passes one at an **`anyref`**
// parameter, and `script.ml:80` places a host reference's own dynamic heaptype at `any`, so
// `anyref` is the type the corpus needs and `binary.AbstractRefType(binary.HeapAny, true)` is where
// it comes from. Not defaulted here, so that a caller crossing at a *narrower* type cannot get a
// silently-widened one.
//
// **Distinct from ExternRef by the Type it is given, not by anything this constructor does
// differently** — which is exactly the fact `toRef` reads to decide whether `Externalized` is set,
// and the reason the corpus can tell `(ref.host 2)` from `(ref.extern 2)` at all.
func HostRef(t binary.ValType, id uint32) Value {
	return Value{Type: t, RefKind: PayloadHost, RefID: id}
}

// Float64 reads a Value as an f64, by bit pattern.
func (v Value) Float64() float64 { return math.Float64frombits(v.Bits) }

// Float32 reads a Value as an f32, by bit pattern.
func (v Value) Float32() float32 { return math.Float32frombits(uint32(v.Bits)) }

// Int32 reads a Value as an i32.
func (v Value) Int32() int32 { return int32(uint32(v.Bits)) }

// Int64 reads a Value as an i64.
func (v Value) Int64() int64 { return int64(v.Bits) }

// toRef converts a reference-typed Value to the internal ref shape, **or refuses it** — the two
// halves of one question, which is why this returns an error rather than leaving the refusal to its
// callers ([decision 0079][0079]).
//
// # What the error is for, and why it lives here rather than at the two call sites
//
// A `Value` carries a reference as Null/RefKind/RefID/I31, and only two of the payload kinds have
// their whole payload in those fields: PayloadHost's is RefID and PayloadI31's is I31. Every other
// non-null kind names something this boundary cannot rebuild — a guest-allocated `*gcObj` or
// `*excObj` (0002's GC-precision pin), or a bare function index that names no instance (RefID's own
// scope statement) — and a `Value` naming *no* kind on a non-null reference is malformed outright.
//
// This function is the only place that enumerates the kinds, so it is where the refusal belongs: the
// alternative is the same predicate copied at each call site, which is one fact in two places and
// the shape #663 paid for. The switch names every member from PayloadNone to PayloadPastEnd so
// `exhaustive` fails the build when a kind is added without a stated reading, which is what
// PayloadPastEnd is exported to make possible.
//
// **The refused set's complement is exactly what this package's own constructors build** — NullRef,
// ExternRef, HostRef — and `TestAnUnexpressibleReferenceArgumentIsRefusedAtTheBoundary` checks that
// property rather than a hand-written list of expectations.
//
// # Two registers, split on whether a widening could lift the refusal
//
// PayloadFunc and the three aggregate kinds are real references the engine declines to carry *inward*
// and [#680][680] could carry later, so they get `ErrUnsupportedOp` — the register for *this engine
// cannot*, which the engine's named host-callee limits (a tail call or GC cast of a host function)
// state as the rule. A non-null reference
// naming no kind, and the domain's PayloadPastEnd bound, get a plain error: no widening makes them
// meaningful, they are a bad argument, and `publicError` puts a bad argument in its
// travels-unchanged class.
//
// # It takes no *Instance, and that absence is the under-refusal made structural
//
// This used to take one, and the only arm that read it was PayloadFunc's — it built
// `ref{Inst: in, Addr: index}`, resolving a bare index the caller supplied against the *callee's*
// index space, which is what made a fabricated funcref admissible at a `(ref func)` parameter. With
// that arm refusing, `unparam` reported the parameter unused, and the honest response was to delete
// it rather than to keep a parameter for symmetry: **a conversion that cannot reach an instance's
// index space cannot fabricate a reference into one.** The lint finding is the defect's own shape
// arriving from the other direction.
//
// # site is pre-rendered, not a format argument
//
// `funcRefTarget`'s arrangement and for its reason: the caller supplies `parameter 3 of "f"` or
// `result 0` already spelled, so the funcref message both call sites had before 0079 survives byte
// for byte — and that text is what the board's bucket keys were measured against.
//
// # Externalization is read off the static type and not off the payload
//
// The one place this pair deliberately does not mirror `typeOfRef`'s dispatch: `ref.Externalized` is
// set exactly when t is `externref`, because that is what the two spellings differ in (`ExternRef`
// vs `HostRef` above) and what `any.convert_extern` clears. The payload kind says what is
// *underneath* the wrapper; the type says whether there is one. It is also why the refusal cannot
// live in `typeOfRef` instead: that function answers `extern` from its first arm without reading the
// discriminator at all, so for an `externref` parameter a discriminator-less reference used to be
// *admitted* rather than reported — the silent half of #677, measured rather than assumed.
//
// [0079]: ../../docs/decisions/0079-the-boundary-refuses-a-reference-argument-by-its-own-payload-kind-rather-than-by-the-parameters-spelling-and-the-register-splits-on-whether-a-widening-could-lift-it.md
// [680]: https://github.com/scttfrdmn/burroughs/issues/680
func (v Value) toRef(site string) (ref, error) {
	if v.Null {
		// RefKind is not read for a null and must not be: there is exactly one heaptype-free null
		// (grave #266), so `NullRef(t)` leaves the field at PayloadNone and a null spelled at any
		// reference type is the null every nullable reference type admits.
		return ref{Null: true}, nil
	}
	// Set for an `externref` and clear for every other reference type — including `anyref`, which
	// is how a bare `(ref.host N)` stays bare. `any.convert_extern` refuses a non-null operand
	// whose bit is clear (`externop.go`, and `eval.ml:929-933` has no arm for one), so getting this
	// backwards is reported rather than absorbed.
	ext := v.Type == binary.ExternRef
	switch v.RefKind {
	case PayloadHost:
		// The opaque host identity goes in the same Addr field a funcref's function index uses —
		// the two never collide because a slot's Kind decides which reading applies, exactly as
		// ref's own Addr field comment already states for the function-index case. Inst is left
		// nil: a host reference never resolves through an instance's index space.
		return ref{Externalized: ext, IsHost: true, Addr: v.RefID}, nil
	case PayloadI31:
		return ref{Externalized: ext, IsI31: true, I31: v.I31}, nil
	case PayloadFunc:
		// **Refused, and the refusal keys on this kind rather than on the parameter's declared
		// type** — which is 0079's own repair, because the guard it replaces read
		// `p == binary.FuncRef` and that value is the *nullable abstract* spelling alone. A
		// `(ref func)` parameter is a different ValType, so the old guard let a fabricated funcref
		// through to be resolved against the callee's own index space, and an `externref` argument
		// at a `funcref` parameter was told it "is a non-null funcref" when it is not one. Both
		// follow from reading the parameter for a property of the argument.
		//
		// What cannot cross is `Value.RefID`'s stated scope: a bare module-local index names no
		// instance, so the only reading available would be "a function index in the callee's own
		// module", which is a reference the caller did not have. Measured at 0 corpus vectors.
		return ref{}, fmt.Errorf("%w: %s is a non-null funcref, which this "+
			"boundary cannot accept from outside the engine (see interp.Value.RefID)",
			ErrUnsupportedOp, site)
	case PayloadStruct, PayloadArray, PayloadExn:
		// **The payload cannot cross inward, so the argument is refused rather than converted.** A
		// `*gcObj`/`*excObj` is guest-allocated and not expressible in a Value (0002's
		// GC-precision pin), so the kind arrives here with nothing to rebuild from.
		//
		// This used to return `ref{Externalized: ext}` — a non-null reference with no discriminator
		// — on the argument that `typeOfRef`'s default arm would report it as an engine
		// inconsistency. Measurement falsified the argument for the reference type the corpus uses
		// most: `typeOfRef`'s first arm answers `extern` off the Externalized bit without reading
		// the discriminator, so at an `externref` parameter the value was *admitted*, and an
		// embedder who handed back a reference the engine itself produced got `(ref.extern 0)` — a
		// host identity it does not have. Same register as PayloadFunc above: a real reference this
		// engine declines to carry inward, which [#680][680] is the widening for.
		return ref{}, fmt.Errorf("%w: %s is a non-null %s reference, whose payload is "+
			"guest-allocated and cannot cross into the engine (0002's precision pin; see "+
			"interp.Value.RefKind)", ErrUnsupportedOp, site, v.RefKind)
	case PayloadNone:
		// A non-null reference naming no kind is malformed rather than unsupported, so it gets a
		// plain error and no sentinel: there is no widening that gives it a meaning, and
		// `publicError` puts a bad argument in its travels-unchanged class. Separate from the arm
		// above because the cause is different — there, a kind whose payload cannot cross; here, no
		// kind at all — and separate registers is 0079's decision on the split #677 left open.
		return ref{}, fmt.Errorf("interp: %s is a non-null reference naming no payload kind, so "+
			"there is nothing to convert (interp.Value.RefKind selects the payload, and a non-null "+
			"reference must name one)", site)
	case PayloadPastEnd:
		// The domain's upper bound is not a kind, and this arm exists so `exhaustive` can confirm a
		// stated reading for it rather than letting a default absorb it — the same reason every
		// other switch over this type names it. A Value carrying it is a caller that computed a
		// RefPayload arithmetically; same register as PayloadNone, for the same reason.
		return ref{}, fmt.Errorf("interp: %s names payload kind %s, which is the domain's bound "+
			"and not a reference constructor (see interp.PayloadPastEnd)", site, v.RefKind)
	}
	// Reached only by a RefPayload above the domain's bound, which `exhaustive` cannot see because it
	// is not a member: a caller that built one arithmetically rather than by name. Also Go's required
	// terminating statement.
	return ref{}, fmt.Errorf("interp: %s names payload kind %s, which is not a member of "+
		"interp.RefPayload", site, v.RefKind)
}

// payloadOf reports which constructor a non-null internal ref is, and is the one place `ref`'s
// discriminator family collapses into RefPayload.
//
// **It mirrors `typeOfRef`'s dispatch order minus the Externalized arm**, deliberately: `typeOfRef`
// answers "what heaptype is this", so externalization overrides the payload there and must, while
// this answers "what constructor is this", where externalization is the wrapper and not the thing.
// The rest of the order is `typeOfRef`'s and is load-bearing for the same reasons — a host reference
// is checked before an i31 because both are payload-carrying non-pointer kinds, and `Inst != nil`
// comes last because an aggregate carries one too.
func payloadOf(r ref) RefPayload {
	switch {
	case r.IsHost:
		return PayloadHost
	case r.IsI31:
		return PayloadI31
	case r.Obj != nil:
		// **Struct versus array is not a field on `gcObj`** — it is the composite type's own kind,
		// read back through the defining module exactly as every other aggregate operation reads
		// it. So the discrimination the corpus's `(ref.struct)`/`(ref.array)` patterns need comes
		// from the type section rather than from the object.
		ct, ok := compTypeAt(r.Obj.mod, r.Obj.typeIdx)
		if !ok {
			// An allocated object whose type index does not resolve is an engine inconsistency, not
			// a payload kind; PayloadNone is what carries that outward (see its own comment).
			return PayloadNone
		}
		switch ct.Kind {
		case binary.CompStruct:
			return PayloadStruct
		case binary.CompArray:
			return PayloadArray
		case binary.CompFunc, binary.CompCont:
			// A gcObj allocated against a functype or a continuation type (ADR 0163) cannot be
			// produced by `struct.new`/`array.new`, so this is the same inconsistency as the
			// unresolved index above.
			return PayloadNone
		}
		return PayloadNone
	case r.Exc != nil:
		return PayloadExn
	case r.Inst != nil:
		return PayloadFunc
	}
	return PayloadNone
}

// fromRef converts an internal ref back to its public Value, at static type t.
//
// **This is where the payload kind used to be dropped**, which is what #270/0039 is: for any t that
// was not `externref` the whole discriminator family collapsed to `Bits: uint64(r.Addr)`, so an
// `internalize`d host reference arrived as `Value{Type: anyref, Bits: 1}` and an `externalize`d i31
// could not say which constructor it wrapped. The harness could then neither build nor recognise
// five of the eight patterns `assert_ref_pat` dispatches on.
func fromRef(r ref, t binary.ValType) Value {
	if r.Null {
		// `NullRef` is nullary in the reference's own value type, so a null reference's payload is
		// the absence of one and RefKind stays PayloadNone — grave #266's fact, restated as the
		// enum's zero value rather than as a special case.
		return Value{Type: t, Null: true}
	}
	v := Value{Type: t, RefKind: payloadOf(r)}
	switch v.RefKind {
	case PayloadHost:
		// **The identity is reported only when there is one.** `r.Addr` is read under the kind
		// rather than unconditionally: a non-host reference's Addr is 0, and handing out
		// `RefID: 0` with a host kind versus without one is exactly the distinction between
		// "identity zero" and "no identity", which `extern.wast` uses for two different references
		// in one file (`:37`'s `(ref.extern 0)` and `:46`'s i31).
		v.RefID = r.Addr
	case PayloadI31:
		v.I31 = r.I31
	case PayloadFunc:
		v.Bits = uint64(r.Addr)
	case PayloadStruct, PayloadArray, PayloadExn:
		// The constructor crosses and the payload does not — which is enough for every pattern in
		// `assert_ref_pat`, since it dispatches on the constructor and reads no contents. The
		// unexpressibility is stated at PayloadStruct's own declaration.
	case PayloadNone:
		// Either a payload kind the engine could not determine (see payloadOf) or a non-null
		// reference with no discriminator at all. Nothing to carry; the kind itself is the report.
	case PayloadPastEnd:
		// Not a payload kind. Named so `exhaustive` can see a reading exists for every member.
	}
	return v
}

// Equal reports whether two values are identical, **bit for bit**, which is what
// `assert_return` means.
//
// **Not `==` on the float, and this is the one comparison in the engine where that would be wrong
// twice over.** `assert_return`'s expected value is a bit pattern: `NaN == NaN` is false in Go so a
// float comparison fails a vector that should pass, and `+0.0 == -0.0` is true so it passes a vector
// that should fail. Both directions appear in the suite. Comparing `Bits` gets both right and needs
// no special cases — which is the argument for holding values as bit patterns in the first place.
//
// The type is compared too, because `i32 0` and `f32 0.0` share a bit pattern and are different
// values; a comparison that ignored the tag would score a wrongly-typed result green.
//
// **Reference-typed values compare Null and RefID instead of Bits (#196/#197)** — Bits is unread
// for a reference Value (see its own doc comment), so a bit-for-bit comparison here would compare
// two zero values and call every pair of distinct non-null funcrefs equal.
//
// **Declared and tracked: this method has no caller anywhere in the module (#271).** Measured, not
// assumed — and re-measured as of 0042 against the *conclusion* rather than against a token count:
// `grep -rn '\.Equal(' --include='*.go'` minus the standard-library families (`slices`, `bytes`,
// `reflect`, `maps`) returns exactly one line in the whole tree, and it is **this sentence**. No call
// site invokes this method. Its one cross-reference in prose is `exec.go:1096` (:1090 before #136).
//
// The first version of this paragraph counted tokens instead — "32 occurrences of the token `Equal`,
// of which the only three that are not `slices.Equal`/`bytes.Equal`/`reflect.DeepEqual`/
// `structFuncTypeEqual`/`compTypeEqual` are …" — and every part of it had rotted, by two mechanisms
// with nothing to do with each other: two of the five exclusions were engine functions that 0042
// deleted, and the count is now **82** because `internal/spec` and `internal/validate` grew
// `Equal`-named identifiers of their own. *A census measures a moment; a call-site query measures the
// claim* — and the census was the more impressive-looking of the two, which is how it survived.
// **The decisive objection is that 13 of those 82 are in this file**, most of them in this paragraph:
// a comment that counts a token it contains is measuring itself, so revising it moves the figure it
// asserts. The call-site query has no such property, which is the whole reason to prefer it.
// The harness compares in
// `spec.Val.Matches` instead, across the `fromInterpValue` seam, so this is a second comparator for
// the same fact with nothing on the other end of it.
//
// **And `deadcode` cannot say so, which is why it went unnoticed: the gate is blind to uncalled
// *exported methods*.** Measured with a positive control — the identical uncalled body is reported by
// `deadcode -test ./...` as a free function and as an *unexported* method on `Value`, and is silent as
// an exported method on `Value` or on the unexported `ref`. The trigger is the exported method name
// (RTA must assume `MethodByName` can reach it), not the receiver's exportedness, so the entire
// exported-method surface is outside what `make check`'s last stage can see. #271 carries both halves:
// this method's fate, and whether the blind spot wants an instrument.
func (v Value) Equal(w Value) bool {
	if v.Type != w.Type {
		return false
	}
	if v.Type.IsRef() {
		// **RefKind joins the comparison, and it is not decoration**: without it a non-null
		// reference with no identity (`externalize-i`'s result, RefID 0) compares equal to
		// `(ref.extern 0)`, which is a different reference — the same fabrication `fromRef` is
		// guarded for, arriving here as a wrong *equality* rather than a wrong value. Since 0039 it
		// also separates the five constructors that were one shape before: an i31 and a struct at
		// the same static type are not equal, and no field they share could have said so.
		//
		// I31 joins for the same reason RefID does — it is a payload, so two i31 references are
		// equal exactly when their payloads are. Bits is left out: it carries only a funcref's
		// index (see its own comment), and comparing two funcrefs by index alone would call
		// same-index functions in *different instances* equal, which is grave #163's shape. So a
		// funcref comparison here is deliberately coarse and 0 vectors reach it — the harness
		// compares in `spec.Val.Matches` instead.
		return v.Null == w.Null && v.RefKind == w.RefKind && v.RefID == w.RefID && v.I31 == w.I31
	}
	return v.Bits == w.Bits
}
