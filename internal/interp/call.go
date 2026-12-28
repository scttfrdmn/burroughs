package interp

import (
	"fmt"
	"strings"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// The six call opcodes, named for control.go's reason: a bare 0x10 in a switch arm is a byte and
// these are a family.
//
// **`return_call` (0x12) joined this block when 0026's mechanism landed, and its previous absence
// is worth reading rather than deleting.** The old comment said 0x12 "needs nothing this file has:
// it is `call` with the frame reused", which was true of the *arm* and false of the file — frame
// reuse turns out to need `call`'s resolution split from `call`'s entry, which is this file's
// subject and nothing else's. So the three tail opcodes are here beside their non-tail siblings
// because each one *is* its sibling's resolution with a different ending (`resolveCall`,
// `resolveCallIndirect`, `resolveCallRef` below, each with two callers).
//
// Three opcodes, two gates: `return_call`/`return_call_indirect` are `gateTailCall`'s and
// `call_ref`/`return_call_ref` are `gateGC`'s — the function references proposal folded into GC, so
// on the default board a `return_call_ref` and a `return_call` are declined by different gates.
// Two proposals reaching one switch is the normal case here; the constants are grouped by
// *mechanism* (all six resolve a callee, and three of them then enter it) and `gatemap.go` is where
// the proposal each belongs to is recorded.
const (
	opCall               = 0x10
	opCallIndirect       = 0x11
	opReturnCall         = 0x12
	opReturnCallIndirect = 0x13
	opCallRef            = 0x14
	opReturnCallRef      = 0x15
)

// callBudget is how deep this engine will nest calls before reporting exhaustion.
//
// **The reference's own number, and it is a *number*** — `flags.ml:9` is `let budget = ref 256`,
// decremented per frame in `eval.ml:1080` and checked in `:1114`. `call.wast:337`'s `runaway`
// recurses without bound and must report `call stack exhausted` in finite time, which a counter
// guarantees and a host-stack probe does not.
//
// **The counter is not the reference's only exhaustion source, and this comment used to say it was**
// (grave #454, found while landing #440). The clause removed here read *"it is a number rather than a
// stack probe … so the spec's own interpreter models stack overflow with a counter, and
// `assert_exhaustion` is written against a counter's behaviour"*. `eval.ml:1167-1168` is the other
// half: `invoke` wraps evaluation in `try … with Stack_overflow -> Exhaustion.error at "call stack
// exhausted"`, so the reference reports the identical message from a genuine host-stack overflow.
// Both citations were right; the universal quantifier between them was invented, and it was invented
// in the direction that made this engine's choice look like a transcription.
//
// **The repair strengthens the decision rather than weakening it**, which is why the clause is
// replaced and not just cut. Go cannot take the reference's second path at all: a goroutine stack
// overflow is a fatal runtime error, not a recoverable panic, so there is no `recover` that turns it
// into a trap. The counter is therefore the *only* mechanism available here, and 10000 is chosen so
// it fires before the Go stack it runs on does — which is the same argument as before with the
// omission removed.
//
// **The omission was load-bearing on exactly one occasion, and it cost a forecast.** #440's
// pre-registration predicted `skip-stack-guard-page.wast`'s ten vectors would *fail*, reasoning that
// a file probing a host guard page cannot be answered by a host-independent counter. That inference
// runs directly off the deleted clause. All ten pass (see `unsupportedCeiling`'s account in
// `internal/spec/spec_test.go`) — the vectors recurse without bound, so the counter answers them —
// and the near-miss was escalating a design consequence to Scott on the strength of a sentence in
// this file. *A premise sourced from a paragraph when the authority was one fetch away*, third
// instance, and the second one inside this doc block.
//
// **Not 256, and the difference is a measurement rather than a preference.** The reference's 256 is
// low enough that `fac.wast:102`'s `fac-rec 25` — 25 frames — passes with room, but it is also low
// enough to refuse programs the spec permits: nothing in the spec bounds recursion at 256, and a Go
// guest's own call depth routinely exceeds it (a recursive descent parser, `encoding/json`'s
// decoder). The thesis workload is the deciding argument (§1): Burroughs is Go's engine, and a
// ceiling tuned to the reference's test convenience would refuse ordinary Go programs. So the
// figure is chosen the way `maxFrameLocals` was — high enough that a module refused here was
// constructed to recurse without bound, low enough that the Go stack this recursion runs *on* does
// not overflow first.
//
// 10000 frames of `callFrame` is the bound that matters, and it is the *host* stack that sets it:
// `run` recurses into itself per call, so a wasm frame costs a Go frame, and Go's default goroutine
// stack grows to 1 GB on 64-bit. Measured rather than assumed — see
// TestCallStackExhaustionIsReportedNotCrashed, which runs `runaway` and asserts the trap arrives.
//
// It is deliberately **not** derived from `debug.SetMaxStack` or from probing SP: a ceiling that
// varies by host makes the engine's verdict depend on where it runs, which is `maxFrameLocals`'
// stated rule and the same one here.
//
// **Postscript, 2026-12-06 ([ADR 0162]'s F3, #1523): the host stack no longer sets the bound, and the
// figure stays.** The paragraph above that says it does rests on `run` recursing per call. Since F3 a
// wasm call is a record and a turn of `runFrame`'s frame loop, so wasm depth costs no Go stack
// (`TestGoStackIsFlatInWasmDepth`). What 10000 bounds now is the memory the active chain holds: its
// records, locals windows, labels and operands, all on the heap. Go cannot recover from heap exhaustion
// either, so the counter is still the only way exhaustion becomes a verdict. The figure's other reasons
// stand as written: the spec does not bound recursion at the reference's 256, a Go guest's call depth
// routinely exceeds it, and a counter's verdict does not depend on the host. A tail call still consumes
// none, because its record keeps its depth (`tailRec`). `TestCallStackExhaustionIsReportedNotCrashed`'s
// postscript records how a deleted check now fails: by growing the heap, not the Go stack.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
const callBudget = 10000

// trapExhaustion is `assert_exhaustion`'s text — `eval.ml:1115`'s
// `Exhaustion.error e.at "call stack exhausted"`.
//
// **A Trap rather than a fourth sentinel, and the suite is what decides that.** Exhaustion is a
// distinct outcome in the reference (`Exhaustion` is its own exception, not `Trap`) and the wast
// grammar has its own directive for it — so a reading that made this `ErrUnsupported` would be
// claiming an engine gap where the spec has a defined result. What makes `Trap` right rather than
// merely convenient is that the reference's own `Exhaustion.error` produces a value carrying exactly
// this string, so the message is what an `assert_exhaustion` vector compares against.
//
// **The sentence that used to be here cited a consumer behaviour that did not exist**, and it is
// repaired rather than deleted because the design choice it argued for is still the right one. It
// read that "the harness matches `assert_exhaustion` by the same substring rule it matches
// `assert_trap` by" — in the present tense, while `classify` had no `assert_exhaustion` arm at all, so
// the comparison it described never happened and all 15 corpus vectors sat in the `unsupported`
// column. A justification asserting the property its neighbour lacks makes review confirm the gap
// (`docs/laws/errors-and-testimony.md`), and this one had the additional property of being *checkable
// and unchecked* for as long as it stood.
//
// It is true now, in #440's arm, with one correction the original got wrong independently of the
// missing arm: the reference matches by **prefix**, not substring (`assert_message`,
// `runner.ml:498-501`, `String.sub msg 0 (String.length re) <> re`). The harness matched by
// substring, which is looser; the two coincided on every `assert_exhaustion` vector because all 15
// expect this string exactly — counted, not assumed. So the sentence's *conclusion* held while both
// its premises were wrong — which is why it is worth the words rather than a quiet edit.
//
// The divergence was not local to this directive — one rule spelled at seven sites across every
// text-matching stratum — so it was filed as #455 rather than patched here, and #455 closed it by
// moving the harness to the reference's prefix rule (ADR 0045). Both rules now say the same thing
// about this string, for the reason above: the sentinel is the whole expectation.
var trapExhaustion = &Trap{Reason: "call stack exhausted"}

// call is the `call` arm's call: the `Invoke` arm of `eval.ml:1117-1129`. It checks the budget, resolves the
// callee, and either runs a host callee to completion or enters a wasm callee's frame on the stack (`pushCall`).
// **It answers true when it entered one**, and the arm then continues `runFrame`'s frame loop, which runs the
// callee's record; a host callee has returned by the time this does.
//
// # Why this recursed, and why it no longer does ([ADR 0162], F3)
//
// Until F3 (#1523), `run` called this and this called `run`, so a wasm frame was a Go frame. This doc's heading
// read *"Why this recurses rather than pushing onto an explicit frame stack"*, and its argument was 0002's: the
// recursion cost nothing per *instruction*, and the flat form's win would be paid at every dispatch. It also said
// why the shape had an expiry: *"v2's stack switching (contract §7) needs the explicit form: a continuation cannot
// be captured out of the Go stack."* §7 is the current phase, and the expiry arrived. A frame is now a record on the
// stack, and one frame loop in `runFrame` runs every frame on it, around an instruction loop whose code is the code
// it was, so the flat form is not paid at every dispatch, and the Go stack no longer grows with wasm call depth. A
// call is `pushCall` and a turn of the frame loop, where it was four nested Go calls.
//
// `Invoke`'s own value-stack sizing still makes a call cheap: the stack is shared across frames, so a call
// allocates nothing once a run has grown it, its control labels and numeric locals being on the shared stack beside
// its operands since ADR 0143, and its record beside them since ADR 0162.
//
// # The stack is shared and the operands are already on it
//
// `eval.ml`'s `split n1 vs` takes the callee's parameters off the caller's operand stack, so the
// arguments are *in place* when this is entered: pop them into the callee's locals, run, and the
// results the callee leaves are on the same stack the caller reads. That is why `st` is passed
// rather than a fresh stack per frame, and it is also the one place a wrong reading is invisible on
// most vectors — a call taking zero arguments behaves identically either way, which is most calls
// in the numeric corpus.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (in *Instance) call(idx uint32, st *stack, depth int) (entered bool, err error) {
	if depth >= callBudget {
		return false, trapExhaustion
	}
	c, err := in.resolveCall(idx)
	if err != nil {
		return false, err
	}
	if c.host != nil {
		// The host arm builds no frame and costs no depth, so it is answered before `pushCall` rather
		// than inside it — see `funcTarget` for why the branch is here and at every sibling site. A
		// canonical-ABI adapter (canon lower) takes the guest-adjacent `callAdapter` path; an embedder
		// host function the blocking `callHost` one (§5 H-2 amended, ADR 0084).
		return false, c.runHost(st, depth)
	}
	// A compiled instance's function runs on its tier, never inline (ADR 0204), and like a host
	// callee it has returned by the time this does. A default build compiles this to nothing.
	if ran, err := c.tierRun(st, depth+1); ran {
		return false, err
	}
	if err := st.pushCall(c.inst, c.fn, c.ft, depth+1, recFrame); err != nil {
		return false, err
	}
	return true, nil
}

// funcTarget is what a function index finally names once the import chain has been walked: either a
// wasm function in some instance, or an embedder's host function. **Exactly one of `fn` and `host` is
// non-nil**, and `inst` is set on both arms.
//
// # Why `resolveCall` returns this rather than keeping its triple and being probed at each call site
//
// [ADR 0069][0069] settles that the dispatch seam is where the callee is *named*, and the shape of the
// seam is this type. The alternative considered and rejected was leaving `resolveCall`'s
// `(*Instance, *binary.Func, *binary.FuncType, error)` alone and asking `in.hostImport(idx)` at each
// site that can reach an import. It loses on **who is forced to look**: a probe is a line a new call
// site can omit and still compile, and what it gets for omitting it is `ext.owner` — nil for a host
// extern — dereferenced one line later. Five sites reach a resolved callee (`call`, the tail call,
// `Spawn`'s entry, `invokeIndex`'s delegation, `funcRefTarget`), of which two dispatch and three refuse,
// so the property worth buying is that a sixth cannot be written without the compiler making its author
// name an arm.
//
// `inst` on the host arm is the instance whose **import slot** held the host function, not an owner:
// there is no owner. It is carried because `callHost` needs an instance for two things a host function
// has none of — `pushHostResults`'s `castTarget` needs a module to read a result type's indices in, and
// `world` is where the call is counted for `Close`.
//
// [0069]: ../../docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md
type funcTarget struct {
	inst *Instance
	fn   *binary.Func
	ft   *binary.FuncType
	host *hostFunc
}

// runHost runs a host callee to completion for a call arm, as a Go call, which it always was ([ADR 0162]): a canon
// lower's adapter (`callAdapter`), which may re-enter the guest on this stack through its realloc, or an embedder's
// host function (`callHost`). t's host is non-nil.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (t funcTarget) runHost(st *stack, depth int) error {
	if t.host.canon != nil {
		return t.inst.callAdapter(t.host, st, depth)
	}
	return t.inst.callHost(t.host, st)
}

// resolveCall is `call`'s half that answers *which function* — the index lookup, the import
// crossing, and the callee's declared type — with no frame built and nothing entered.
//
// **Split from entry because a tail call needs exactly this half and nothing after it** (0026,
// #253). `eval.ml:282-284`'s `ReturnCall` arm literally `step`s the plain `Call` and re-tags the
// resulting `Invoke`, so resolution is *shared verbatim* between the tail and non-tail opcodes by
// the reference's own construction. Two callers, one place that knows how a callee is named — the
// same rule `invoke` states for how a frame is built, and `funcRefTarget`'s reason for existing.
//
// **The crossing is a change of receiver and nothing else** — the operands stay on the caller's
// stack and the results come back onto it, exactly as for a module-local call, because
// `eval.ml`'s `Func.FuncInst` carries its own instance and `invoke` reads locals from the frame
// rather than from the caller. What changes is which instance the callee's `memory`,
// `global.get` and `call` resolve against, which is the entire content of linking at this layer.
// The returned `*Instance` is that receiver, and every caller must use it rather than its own — a
// tail call to an import is the case where getting this wrong is silent, see tailcall.go.
//
// **The import crossing costs no depth, and it can no longer be spelled otherwise.** This used to
// be `callImport`, which took `depth` and passed it through unincremented on the stated ground
// that the budget counts wasm *frames* and resolving an import builds none. That reasoning was
// right and is now structural instead: resolution has no depth parameter at all, so the frame
// arrives when the callee's own `invoke` increments and nothing on this path can charge for
// re-export plumbing. An import chain cannot cycle — a supplier is instantiated before its
// importer — so the recursion terminates.
//
// An unfilled slot is contract §3's gap, reported as the engine gap it is rather than as a module
// fault (`tableFor`'s rule: nothing is wrong with the module); `importedFunc` renders it.
// **The host arm terminates the walk instead of recursing, and it must, because `ext.owner` is nil for
// a host extern.** The recursion below is `ext.owner.resolveCall(ext.fnIdx)`, so a host function
// reached through any number of re-export hops would nil-deref on the receiver — and *through any
// number* is the load-bearing part: a probe at `call` would catch a directly-imported host function and
// miss `A imports from B, B imports the host`, which is the shape that compiles, passes a one-module
// test, and crashes on a two-module one.
func (in *Instance) resolveCall(idx uint32) (funcTarget, error) {
	fn, ok := in.mod.DefinedFunc(idx)
	if !ok {
		if idx < uint32(in.mod.ImportedFuncs()) {
			ext, err := in.importedFunc(idx)
			if err != nil {
				return funcTarget{}, err
			}
			if ext.host != nil {
				// `in` and not `ext.owner`: the instance carried is the one whose import slot holds
				// the host function, which is *this* one, and is what `funcTarget.inst` documents
				// itself as. A host function has no owner to hand over.
				return funcTarget{inst: in, host: ext.host}, nil
			}
			return ext.owner.resolveCall(ext.fnIdx)
		}
		// Past the end of the index space, which is #9's `unknown function`.
		return funcTarget{}, fmt.Errorf("%w: call names function %d of %d",
			ErrEngineInvariant, idx, in.mod.ImportedFuncs()+len(in.mod.Funcs))
	}
	ft, err := in.funcType(fn)
	if err != nil {
		return funcTarget{}, err
	}
	return funcTarget{inst: in, fn: fn, ft: ft}, nil
}

// importedFunc resolves an imported function index to whatever fills its slot.
//
// **The unfilled slot keeps its old *behaviour* verbatim** — an unlinked module degrades to
// exactly what it did before there was a linker — but not its old words. The draft of this
// comment argued for keeping the message too, so the 624-vector bucket would not split mid-drain,
// and that argument was sound and is now spent: the drain measured **624 → 13** under the old
// string, so the key has served its purpose, and holding `linking is not implemented` past that
// point would be the engine testifying to an absence that no longer exists (grave #36). See
// memoryFor, where the same swap is argued at length for the same four sites.
func (in *Instance) importedFunc(idx uint32) (*Extern, error) {
	if int(idx) >= len(in.funcs) || in.funcs[idx] == nil {
		return nil, fmt.Errorf("%w: function %d is an import nothing supplied (contract §3)",
			ErrUnsupported, idx)
	}
	return in.funcs[idx], nil
}

// invoke runs a wasm function to completion from Go code that is not a call arm, the arguments coming off the
// shared stack: a spawned agent's entry (`runEntry`), the start function, and a canon lower's realloc
// (`CanonCaller.Realloc`). It enters the callee's frame as a floor of the kind its caller says (`pushCall`), runs the
// stack's driver from it (`execute`), and gives back what the floor took.
//
// **It was every wasm call's frame building until F3** ([ADR 0162], #1523), with `call`, `callIndirect` and `callRef`
// for its callers and the trampoline `enterFrame` under it. A call arm now pushes the callee's record and continues
// the frame loop, and the frame building it shared with this is `pushCall`. What is left here is a driver's floor:
// the Go call that runs guest code until the frame it entered has ended, and the floor's give-back, which the frame
// loop leaves to it (`popCall`).
//
// **The callee's results must be exactly its arity, and the check is here rather than at the boundary**, because a
// call's results become the caller's operands: a callee leaving scratch behind would silently corrupt the caller's
// stack, where at the boundary `Invoke` merely reports a mismatched count. A return's own `returnFrom` truncates, so
// the case this catches is a body falling off its end with extra values — #9's arity question, arriving late. A
// frame a call arm entered is checked the same way when it ends (`popCall`).
//
// **Two arrays, two deltas — checking only `st.num` reported every ref-typed result as missing, unconditionally.**
// `table.get`/`ref.func`/`ref.null` had no arms until #7's opcode-arm stream reached them, so nothing before that
// could call a function returning a funcref/externref through `call` or `call_indirect` and observe this:
// `table_get.wast`'s `is_null-funcref` is `ref.is_null (call $f3 …)`, where `$f3` returns a `funcref` and left it
// correctly on `st.refs` — but `len(st.num)-base` read `0` against a declared arity of `1` every time, regardless of
// what actually happened on the ref side. Counting `ft.Results` by kind and checking each array against its own count
// is what `#9`'s arity question actually asks; one array can be exactly right while the other is wrong, and a shared
// counter cannot tell the two apart.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (in *Instance) invoke(fn *binary.Func, ft *binary.FuncType, st *stack, depth int, kind recKind) error {
	// A driver into a compiled instance is a call on its tier (ADR 0204): the start function's callee
	// in another instance, a realloc, and a compiled call's own import calls into another instance.
	if ran, err := (funcTarget{inst: in, fn: fn, ft: ft}).tierRun(st, depth+1); ran {
		return err
	}
	if err := st.pushCall(in, fn, ft, depth+1, kind); err != nil {
		return err
	}
	// The floor's record is popped by the time the driver returns, so what the check and the give-back need is read
	// now. A tail call in the floor keeps all four (`tailRec`).
	r := &st.recs[len(st.recs)-1]
	locals, base, wantNum, wantRef := r.locals, r.base, r.results, r.refResults
	err := st.execute()
	st.giveFrame(locals)
	if err != nil {
		return err
	}
	if gotNum, gotRef := len(st.num)-base.num, len(st.refs)-base.ref; gotNum != wantNum || gotRef != wantRef {
		return fmt.Errorf("%w: a called function declares %d results (%d numeric, %d reference) "+
			"and left %d numeric, %d reference values on the stack",
			ErrEngineInvariant, len(ft.Results), wantNum, wantRef, gotNum, gotRef)
	}
	return nil
}

// pushCall enters a callee's frame on the stack: **the one place a frame is built** ([ADR 0162]; ADR 0026's property
// 2), for a call arm (`call`, `callIndirect`, `callRef`, with `recFrame`) and for a driver's floor (`invoke`). It
// checks the frame fits (`frameFits`), takes the callee's frame struct and its window of the locals region
// (`takeFrame`, `takeLocals`, ADR 0143), initializes the frame and pops the arguments into it (`initFrame`,
// `popArgs`), makes room for its labels at the label top the call arm set (`roomForLabels`), and pushes its record:
// at pc 0, with an empty view at that top, a base captured after the arguments were popped, which is where
// `runFrame` captured it while calls recursed, and the callee's declared results. A refusal leaves the stack as it
// was. A tail call's rebuild goes through the same helpers (`tailRec`).
//
// No frame runs here: the caller continues the frame loop, or runs the driver, and the frame loop reads the record.
//
// [ADR 0162]: ../../docs/decisions/0162-a-wasm-frame-is-a-record-on-its-stack-rather-than-a-go-frame-so-a-call-a-return-and-a-tail-call-are-turns-of-one-frame-loop-and-adr-0026s-option-c-is-taken-on-the-trigger-it-named.md
func (s *stack) pushCall(owner *Instance, fn *binary.Func, ft *binary.FuncType, depth int, kind recKind) error {
	total, err := frameFits(fn, ft, s)
	if err != nil {
		return err
	}
	locals := s.takeFrame()
	num, mark := s.takeLocals(total)
	initFrame(locals, num, ft.Params, fn)
	popArgs(locals, ft, s)
	results, refResults := countByArray(ft.Results)
	ends := owner.frameEnds(fn)
	top := s.ctrlTop
	s.roomForLabels(top)
	r := s.nextRec()
	r.pc, r.results, r.refResults, r.depth, r.mark, r.kind = 0, results, refResults, depth, mark, kind
	r.base = frameBase{num: len(s.num), ref: len(s.refs), ctrl: top}
	r.ctrl = s.ctrl[top:top]
	r.ends = ends
	r.owner, r.fn, r.locals = owner, fn, locals
	return nil
}

// frameFits checks a callee's frame can be built from the shared stack — the frame ceiling, and both
// arrays' argument counts — and returns its local count. Nothing is popped and nothing is allocated,
// so a refusal leaves the stack and the locals region as they were.
func frameFits(fn *binary.Func, ft *binary.FuncType, st *stack) (uint64, error) {
	total := fn.TotalLocals() + uint64(len(ft.Params))
	if total > maxFrameLocals {
		// `Invoke`'s ceiling, reached from the inside. Same reading: an engine limit, not a
		// verdict and not a trap.
		return 0, fmt.Errorf("%w: a called function declares %d locals, and this engine's frame ceiling is %d",
			ErrUnsupported, total, maxFrameLocals)
	}
	// **Both arrays' arity is checked before either is popped from**, for `needNum`/`needRef`'s
	// own reason repeated at a second call site: a shortfall is `type mismatch`, #9's verdict,
	// not something this package enforces past reporting the layering debt. Counted once via
	// countByArray (control.go) rather than inlined — the same split `blockArity` needs for a
	// block's parameters, and the reason a called function's params needed it is the identical
	// reason a block's do (#196/#197): a ref-typed parameter reaching here used to refuse
	// unconditionally, below, and that refusal is exactly what #197 lifts now that the frame has
	// somewhere to put the value.
	paramNum, paramRef := countByArray(ft.Params)
	if err := st.needNum(paramNum); err != nil {
		return 0, err
	}
	if err := st.needRef(paramRef); err != nil {
		return 0, err
	}
	return total, nil
}

// popArgs pops a callee's arguments off the shared stack into its frame, which `initFrame` has just
// made: the half of building a frame that `pushCall` and a tail call's rebuild (`tailRec`) share once
// `frameFits` has passed, as `invoke` and `buildFrame` did until ADR 0162's F3.
func popArgs(locals *frame, ft *binary.FuncType, st *stack) {
	// **The parameters come off the stack in reverse and land in declaration order**, which is
	// `eval.ml:1126`'s `List.(rev (map Option.some args) @ map default_value ts)`: `args` is
	// popped from the top, so reversing it puts parameter 0 in local 0. Filling forward instead
	// would swap every argument list of length ≥ 2 and be invisible on the 1-parameter majority.
	//
	// **This one is oracle-covered, and the figure is measured rather than assumed**: replacing
	// the loop with `for i := range ft.Params` moves the board 27451 → 27406 pass, 3682 → 3727
	// fail. So it gets no control of its own — #38's refinement is to read the vectors and know
	// which case you are in, and 45 of them fail on this. The rule the *sibling* facts needed
	// (§9 G-3, an accept-direction defect the suite scores green) does not apply here.
	//
	// **A ref-typed parameter now pops from `st.refs` rather than refusing (#196/#197)** — the
	// frame's own parallel array (`newFrame`, value.go), the same split 0002 pins for the value
	// stack, keyed by the same local index. A local's array is decided by its declared type
	// exactly as a stack slot's is (global.go's `get`/`set` give the identical reasoning), so
	// the frame's own isRef bitmap chooses which array both the write here and every `local.*`
	// arm in exec.go reads.
	//
	// **A `v128` parameter pops two slots, and popping one was grave #243.** Decision 0024 puts a
	// v128 in *two adjacent numeric stack slots* while the frame keeps it as one index across the
	// `num`/`numHi` pair — so this loop is the conversion between the two representations, and it
	// used to do the ref case, the numeric case, and nothing else. The consequence was worse than a
	// dropped high half: `popNum` left the caller's stack **one slot deep per v128 argument**, so
	// the *next* call read its own arguments from the leftovers. `simd_const.wast:1072-1074`
	// measures exactly that cascade — `$set_g0` answers `hi=0`, and `$set_g1_g2`, reading two slots
	// off a five-slot stack, gives `$g1` and `$g2` the *same* value, which is `$g2`'s high half.
	//
	// The sibling was right the whole time: `Invoke`'s boundary loop (interp.go) has carried the
	// `p == binary.V128` arm since 0024 landed, and this one re-derived the same conversion instead
	// of reading it — grave #105's shape, a lesson indexed by file rather than by shape. Both loops
	// now dispatch on the same three cases in the same order.
	//
	// **Oracle-covered, so it gets no control of its own** — the reverse-order fact above cites its
	// 45 vectors and declines a control for this reason, and the figure here is measured the same
	// way: deleting the `V128` case moves the default lane 142 → 150 fail, in three signatures (3
	// value mismatches, 4 `left 5 values`, 1 `left 3 values`). Both lanes, identically. §9 G-3's
	// rule — the one the *sibling* facts needed, an accept-direction defect the suite scores green
	// — does not apply to a defect eight vectors report.
	for i := len(ft.Params) - 1; i >= 0; i-- {
		switch {
		case ft.Params[i].IsRef():
			locals.refs[i] = st.popRef()
		case ft.Params[i] == binary.V128:
			// Destinations named rather than positional, `global.set`'s v128 arm's reason:
			// `popV128` returns (hi, lo) because `pushV128`'s order makes lo the stack's true
			// top, and a transposition here is a wrong answer no arity check can see.
			locals.numHi[i], locals.num[i] = st.popV128()
		default:
			locals.num[i] = st.popNum()
		}
	}
	// The declared locals are already zero — `make` gives that to a heap frame, and `takeLocals`'
	// clear to a window — and zero is the correct default for every numeric type (`default_value`).
	// **A ref-typed local is not covered by `make`, and `initFrame` writes its default explicitly:
	// grave #246.**
	//
	// This comment used to say the opposite, and the way it was wrong is worth keeping. It
	// observed correctly that `locals.refs[i]`'s zero value is `ref{}` — i.e. `ref.func 0`, not
	// null — and then argued the gap was acceptable *because* `func.wast:662` and all three
	// `local_init.wast` vectors write such a local before reading it, so "the corpus never
	// exercises the uninitialized-ref-local default." That is a wrong answer defended on the
	// grounds that no vector reports it, which is the accept-direction reasoning §9 G-3 exists to
	// forbid, stated in the one place a reviewer checks code against claims: *the defect stated as
	// the rule*.
	//
	// The substantive error underneath the rhetorical one was a conflation of two cases the spec
	// keeps apart:
	//
	//   - A **nullable** ref-typed local has a default, and it is `ref.null` — `value.ml:150-152`'s
	//     `default_value` returns `NullRef` for a nullable reference type. So this needs an engine
	//     default and nothing from #9, which is the half the old comment denied.
	//   - A **non-nullable** ref-typed local has *no* default value, and validation must prove
	//     `local.set` precedes every `local.get`. That is genuinely #9's "uninitialized local"
	//     concept and `local_init.wast`'s actual subject, and it is still open.
	//
	// One case was closed and the other was not; citing the open one to excuse the closed one made
	// the whole paragraph read as a deferral. See `initFrame` for the fill and for why it covers
	// the parameter slots redundantly rather than wrongly.
}

// funcRefTarget resolves a non-null funcref to the `(instance, defined function)` pair that owns
// its body. `site` names where the reference came from, and appears verbatim in every error this
// returns.
//
// # Why this is a function rather than two copies
//
// `call_indirect` reads a funcref out of a table and `call_ref` pops one off the stack, and past
// that first step the resolution is identical — including the cross-instance subtlety below, which
// is a grave. Two copies would be two places for grave #163 to be reintroduced in one of them, and
// the copy that gets it wrong is invisible on the whole numeric corpus.
//
// **`site` is a pre-rendered string, not a format argument**, so that `call_indirect`'s three
// existing messages survive the extraction byte for byte: it passes `fmt.Sprintf("table slot %d",
// i)` and gets back exactly `table slot 3 names function 5 of 7`, the text the board's bucket keys
// were measured against. Confirmed rather than intended — the default lane is bit-identical across
// this refactor (58429/279/2689/3625/0 before and after). A `site string, idx int` pair would have
// been the natural signature and would have forced this function to know that a slot is numbered,
// which `call_ref`'s operand is not.
//
// # The cross-instance resolution, which is grave #163's
//
// **`target` is the instance the callee's body belongs to, resolved through `r.Inst` and never
// through the calling instance (grave #163, 0017 Q2).** A table slot may hold *another instance's*
// funcref — `r.Inst` is the instance whose index space `r.Addr` was read from when the element
// segment that filled this slot was evaluated, which is the caller for a module-local function and
// a different instance whenever this table was imported and someone else's segment wrote into it.
// Resolving `r.Addr` against the caller's module instead would land on whatever function it happens
// to have at that index — the exact defect the issue's synthetic reproducer isolates (a decoy
// function at the same index, `got 99, want 11`) and the exact vector `linking.wast:342-353` pins:
// `$Ot` writes its own functions into `$Mt`'s table, and `$Mt.call` must resolve them against
// `$Ot`, not against itself. Getting this right is invisible on the whole numeric corpus and wrong
// on any cross-instance table.
//
// The same argument makes this the right shape for `call_ref`, and there it is not even a subtlety:
// `ref.func` records `Inst` at the point the reference is *made* (`opRefFunc` pushes `ref{Addr:
// …, Inst: in}`), so a funcref that crossed an instance boundary through a global or a parameter
// carries its definer with it, and reading `Addr` against the *current* instance is the same bug
// with a shorter path to it.
func funcRefTarget(r ref, site string) (funcTarget, error) {
	// **A non-null reference with no defining instance is this engine's bug, not the module's**, and
	// the line below is why it needs saying here rather than at the fill sites alone: `target.mod`
	// dereferences a pointer that Go's zero `ref` leaves nil (`{Null: false, Addr: 0, Inst: nil}` —
	// grave #246's value), so without this branch the failure is a panic repanicked out of
	// `invokeIndex` and an embedder sees a crash instead of a report ([#669][669]).
	//
	// **Second line of defence, and the fill sites are still the first.** Every `[]ref` allocation in
	// the engine fills — `newTable`'s initializer, the reservation arm, `publish`, `newFrame` — which
	// is what makes this branch unreachable on main, and #246's lesson is that a property
	// re-established by hand once per site is a property a new site will forget. Reached from
	// `call_indirect` and `call_ref`; `typeOfRef`'s call is guarded already by the `r.Inst != nil`
	// discriminator it dispatches on, so two of the three callers are the ones this can fire for.
	//
	// `ErrEngineInvariant` and **not `ErrNotValidated`**, which is the register [#669][669]'s own
	// option 1 proposed: that sentinel's text blames the module, its doc promises its call sites go
	// unreachable when a validator lands, and a validator cannot reach an engine allocation site.
	// [Decision 0077][0077] has the option set, including why a `uninitialized element` trap here
	// would be worse than either — it would score as a verdict the guest earned.
	//
	// [669]: https://github.com/scttfrdmn/burroughs/issues/669
	// [0077]: ../../docs/decisions/0077-a-non-null-reference-with-no-defining-instance-is-the-engines-own-broken-invariant-so-it-gets-its-own-sentinel-rather-than-the-modules-blame.md
	if r.Inst == nil {
		return funcTarget{}, fmt.Errorf("%w: %s holds a non-null reference with no defining instance, "+
			"so function %d has no index space to resolve in (an engine []ref allocation site "+
			"published unfilled slots; decision 0077)", ErrEngineInvariant, site, r.Addr)
	}
	target := r.Inst
	fn, ok := target.mod.DefinedFunc(r.Addr)
	if ok {
		return funcTarget{inst: target, fn: fn}, nil
	}
	if r.Addr >= uint32(target.mod.ImportedFuncs()) {
		return funcTarget{}, fmt.Errorf("%w: %s names function %d of %d",
			ErrEngineInvariant, site, r.Addr, target.mod.ImportedFuncs()+len(target.mod.Funcs))
	}
	// **Resolved here and then type-checked by the *caller*, sharing the defined path's check.**
	// `call` names a function statically and the validator has agreed its signature;
	// `call_indirect` names a *type index* and must compare it against the callee's actual type at
	// run time. So the import is turned into a `(instance, defined function)` pair and then falls
	// into the same comparison the defined case uses — one trap message, one
	// `validate.MatchDefType` call, because two copies of a check the suite reads by prefix are
	// two places to spell it differently. `call_ref` performs no such comparison at all; see its arm for the reference's
	// reason (`CallRef _x` — the type immediate is unused).
	//
	// **`target.importedFunc`, not the caller's** — the import slot being resolved is the *naming*
	// instance's own import, one level of indirection past `r.Inst` when the funcref chains through
	// more than one `register`. `r.Inst` is the instance whose segment wrote this slot, and if that
	// instance's own function 0 is itself an import, its resolution lives in its own `funcs` slice.
	ext, ierr := target.importedFunc(r.Addr)
	if ierr != nil {
		return funcTarget{}, fmt.Errorf("%w (%s)", ierr, site)
	}
	if ext.host != nil {
		// **A host function is a first-class funcref (ADR 0069 amendment, Option C).** The reference
		// already names it — `r.Addr` is the import index and `r.Inst` the instance whose import slot
		// `importedFunc` just resolved to `ext.host` — so the funcref-is-a-pair representation carries
		// the host callee with no new field. What lands here is the *dispatch*: the host arm of a
		// `funcTarget`, the same shape `call` already routes through `callHost`, so `call_indirect` and
		// `call_ref` reach an embedder's function through a table exactly as a guest built by the
		// component toolchains (a `$imports` trampoline table + `call_indirect`) requires. `inst` is the
		// instance whose import slot held it — `callHost`'s `world`/result-type receiver, not an owner
		// (a host extern has none).
		//
		// [0069]: ../../docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md
		return funcTarget{inst: target, host: ext.host}, nil
	}
	target = ext.owner
	fn, ok = target.mod.DefinedFunc(ext.fnIdx)
	if !ok {
		// Unreachable while `Export` resolves re-exported imports through to their definer, which
		// is the invariant `Instance.funcs` is documented to hold. Stated as a reachable check
		// rather than a panic, per grave 0003: this asserts a property of a *sibling function*, and
		// a future arm could falsify it silently.
		return funcTarget{}, fmt.Errorf("%w: %s resolves to function %d of a supplier that does not define it",
			ErrEngineInvariant, site, ext.fnIdx)
	}
	return funcTarget{inst: target, fn: fn}, nil
}

// callIndirect resolves a table slot to a function and calls it — `eval.ml:272-280`.
//
// # The three failures, in the reference's order
//
// They are three *different* outcomes and the order they are checked in is the order the reference
// checks them, because a vector exists for each and two of them are distinguishable only by which
// string arrives:
//
//  1. the index is past the table's end — `undefined element i` (`any_ref`, `:122-124`);
//  2. the slot holds null — `uninitialized element i` (`func_ref`, `:129`);
//  3. the slot's function has the wrong type — `indirect call type mismatch` (`:277-280`).
//
// Checking 2 before 1 would report `uninitialized element` for an out-of-bounds index on every table
// whose slots are null. That used to be *every* table this engine builds, on the strength of
// `newTable` null-filling unconditionally; as of #419 it fills from the table's initializer, so a
// `(table 1 funcref (ref.func $f))` has no null slot in it at all. **The ordering argument survives
// the premise it was written on, and is stronger without it**: the population at risk is now "every
// table with a null slot" rather than "every table", and the 6 `call_indirect.wast` vectors wanting
// `undefined element` still name in-range-looking indices into tables that are null where it counts —
// so a swapped pair fails those 6 and `elem.wast`'s 5 in opposite directions exactly as before.
//
// Restated rather than left standing, because a parenthetical asserting what `newTable` does is a
// citation to a sibling function, and this one had gone false while the sentence around it stayed
// true. A reader checking the claim would have found the code disagreeing and no way to tell which
// half was stale.
//
// # Why the type check compares functypes structurally
//
// `eval.ml:276` is `Match.match_deftype [] (Func.type_of f) (type_ c.frame.inst y)` — a *subtyping*
// test, not an index comparison. Comparing type indices would reject `call_indirect (type $a)` on a
// function declared with a structurally identical `$b`, which `type-rec.wast` has 2 vectors for and
// which is the accept direction: a valid module refused, invisible to a rejection corpus.
//
// It is a structural equality here rather than the full subtyping relation, and the difference is
// exactly GC's: `match_deftype` reduces to equality for MVP functypes, since the only subtyping
// among them is through GC's `sub` declarations. So this is right on the default board and is a
// declared shortfall in the all-gates-on lane — stated rather than left for a reader to discover,
// per *unreachability is a grave only when it's silent*.
//
// It answers as `call` does: true when it entered a wasm callee's frame, for the arm to continue the frame loop.
func (in *Instance) callIndirect(ins binary.Instr, st *stack, depth int) (entered bool, err error) {
	t, ft, err := in.resolveCallIndirect(ins, st)
	if err != nil {
		return false, err
	}
	if t.host != nil {
		// The host arm builds no frame and costs no depth — answered before the budget check, as
		// `call`'s own host arm is (ADR 0069's dispatch seam, now reached indirectly too). A
		// canonical-ABI adapter reached through the `$imports` trampoline takes `callAdapter`.
		return false, t.runHost(st, depth)
	}
	if depth >= callBudget {
		return false, trapExhaustion
	}
	// `call`'s crossing, for `call`'s reason: a table can hold another instance's function.
	if ran, err := (funcTarget{inst: t.inst, fn: t.fn, ft: ft}).tierRun(st, depth+1); ran {
		return false, err
	}
	if err := st.pushCall(t.inst, t.fn, ft, depth+1, recFrame); err != nil {
		return false, err
	}
	return true, nil
}

// resolveCallIndirect is `callIndirect`'s half that answers *which function* — the table read, the
// three failures in the reference's order, and the structural type comparison — with no frame built
// and nothing entered. `resolveCall`'s reason, at the second of three sites: `eval.ml:286-292`
// re-tags the plain opcode's `Invoke`, so a tail call resolves through exactly this and then ends
// differently.
//
// **The budget check is *not* here, and its absence is load-bearing.** A tail call consumes no
// budget — `eval.ml:1080` decrements on `Frame` entry and `:1114` checks at `Invoke`, and a
// re-tagged `Invoke` arrives in the *parent's* instruction list (`:1072-1074`), so the frame that
// would have been charged is the one being replaced. Leaving the check at the two `invoke` call
// sites rather than lifting it into resolution is what keeps `return_call`'s own unbounded
// recursion (`return_call.wast`'s 1M-deep `even`/`odd`) from exhausting while `call.wast:337`'s
// `runaway` still does.
//
// The *placement* is load-bearing in that sense; a check merely **added** to a `return_call*` arm
// would be nearly inert, because `depth` does not grow along a tail chain. Measured: it costs
// nothing on any of the 141 tail-call vectors and shows up only on a tail call made from the
// deepest frame the budget permits, which is the row
// TestTailCallConsumesNoBudgetButNestingStillDoes adds for it.
func (in *Instance) resolveCallIndirect(ins binary.Instr, st *stack) (funcTarget, *binary.FuncType, error) {
	// **Imm0 is the *type* index and Imm1 the *table* index, which is the reverse of how the text
	// reads them.** `encode.ml:275` is `op 0x11; idx y; idx x` where `x` is the table and `y` the
	// type, and `decode.ml:397` reads them back in that order — so the wire form puts the type
	// first. Measured rather than read off the grammar: `wat2wasm --enable-all` on
	// `(call_indirect 1 (type $t2) …)` with type 2 and table 1 emits `11 02 01`.
	typeIdx, tabIdx := ins.Imm0, ins.Imm1
	tab, err := in.tableFor("instruction", tabIdx)
	if err != nil {
		return funcTarget{}, nil, err
	}
	// The index operand is an **i32 read unsigned**, and widening it to 64 bits before the bounds
	// test is what makes the test right: a table64's index is genuinely 64-bit
	// (`addr_of_num`), and truncating would wrap a large index into a legal slot.
	//
	// Through `tableAddr` rather than open-coding the two lines, which is what stood here: the
	// width decision belongs to one function or it belongs to two that can disagree, and
	// `table.copy` needing the same narrowing is what made the second copy visible. One concept,
	// one trigger — see `tableAddr` for why the i32 branch is an identity on every input this
	// engine can present, and why it is kept anyway.
	//
	// **The lines removed from here were unreachable too, and that was measured after the
	// retrofit rather than assumed by analogy.** Collapsing `tableAddr` to `return slot` leaves
	// both boards identical (29005/1961, exec 608) and this package green, so the narrowing that
	// stood at this call site was as unobservable as the one in `bulk.go` — for the same reason,
	// `pushI32` having already zero-extended the operand. The comment above about a large index
	// wrapping into a legal slot describes what would happen *if* a raw i64 could arrive here; it
	// cannot today, and memory64 is when that changes.
	if needErr := st.needNum(1); needErr != nil {
		return funcTarget{}, nil, needErr
	}
	i := tableAddr(tab, st.popNum())
	r, err := tab.load(i) // `undefined element i` when out of bounds
	if err != nil {
		return funcTarget{}, nil, err
	}
	if r.Null {
		return funcTarget{}, nil, uninitializedElem(i)
	}
	t, err := funcRefTarget(r, fmt.Sprintf("table slot %d", i))
	if err != nil {
		return funcTarget{}, nil, err
	}
	want, err := in.declaredFuncType(typeIdx)
	if err != nil {
		return funcTarget{}, nil, err
	}
	if t.host != nil {
		// **A host callee's type check is structural equality, which is `match_deftype` for it** (ADR
		// 0069 amendment): its `binary.FuncType` names no type index (`hostTypeIsLinkable` refuses
		// those), so it carries no GC subtyping and equality of value types is the whole judgement. It
		// is compared directly rather than through `validate.MatchDefType`, which needs the module and
		// type index a host function has neither of. The mismatch trap is the reference's own text.
		if !funcTypesMatch(want, &t.host.ft) {
			return funcTarget{}, nil, &Trap{Reason: fmt.Sprintf("indirect call type mismatch, expected %s but got %s",
				funcTypeString(want), funcTypeString(&t.host.ft))}
		}
		ftHost := t.host.ft
		return t, &ftHost, nil
	}
	target, fn := t.inst, t.fn
	ft, err := target.funcType(fn)
	if err != nil {
		return funcTarget{}, nil, err
	}
	// **`validate.MatchDefType` is `match_deftype`, and it is the only one in the tree as of
	// 0042** — this line called `sameFuncType`, a second implementation of the same judgement
	// that diverged from the reference in both directions at once (three over-strict rows in
	// `type-equivalence.wast`, two under-strict in `type-rec.wast`). It is deleted rather than
	// canonicalized, per 0019's stamp: one comparator with two callers, execution and
	// validation, so a runtime verdict and a validation verdict cannot disagree.
	//
	// **Modules and type indices, not bare functypes, and that requirement is unchanged.** The
	// declared-supertype walk climbs `target.mod.Types` from the callee's own declared type
	// (`fn.TypeIndex`), and the equality disjunct reads `RecStart`/`RecLen` off both sides, so
	// both halves need the *module* an index is relative to rather than the functype
	// `funcType` already resolved out of it. Argument order matches the reference's own call
	// (`Match.match_deftype [] (Func.type_of f) (type_ c.frame.inst y)`, eval.ml:274) and
	// `MatchDefType`'s own documented order: the callee's actual type first, the call site's
	// declared type second — load-bearing, since only the first argument's supertype chain is
	// walked.
	//
	// **Two rulings from the deleted reduction's graves, kept here because the surviving
	// relation's comments do not carry the reductions they ruled out.** Grave #261: the
	// equality disjunct is *equality, not subtyping*, and its recursion must stay inside
	// equality — recursing back through the subtyping relation made two structurally identical
	// structs with different-but-related declared supertypes compare equal, two false
	// positives on `br_on_cast.wast`. Grave 0003's direction: an index naming nothing is
	// `false` rather than a panic, because every call site here has already resolved both
	// sides. Both properties hold of `validate`'s relation (`match.go:320`'s disjunct split,
	// `match.go:388-393`'s resolution arm); they are restated rather than re-derived, so the
	// graves are not re-dug by a future reader who finds no record of them.
	if !validate.MatchDefType(target.mod, fn.TypeIndex, in.mod, uint32(typeIdx)) {
		// **The trap names both types because the reference's does** — `eval.ml:278-280` is
		// `"indirect call type mismatch, expected " ^ string_of_deftype … ^ " but got " ^ …` —
		// and *not* because a vector asks for it: the harness matches by prefix (ADR 0045) and every
		// one of the 25 vectors stops at the sentinel (counted, see funcTypeString). So the tail
		// is ours alone to keep honest, which is why it is rendered from the functypes actually
		// compared rather than from the indices — the fabricated-evidence rule (grave #36): a
		// message naming a value must name the value the engine used.
		//
		// The first version of this comment said `call_indirect.wast:552` "wants it to". That
		// line is a `fib-i64` assert_return, and no vector in the corpus reads past the
		// sentinel; the citation was invented in the direction of claiming oracle cover for the
		// half of the message that has none, which is the reverse of the honest reading and the
		// exact thing #38's refinement exists to keep straight (grave #147).
		return funcTarget{}, nil, &Trap{Reason: fmt.Sprintf("indirect call type mismatch, expected %s but got %s",
			funcTypeString(want), funcTypeString(ft))}
	}
	return t, ft, nil
}

// funcTypesMatch is structural equality of two function types: same arity and identical value types in
// order. It is `match_deftype` reduced to equality for index-free MVP functypes — the only shape a host
// function's declared type can take (`hostTypeIsLinkable` refuses a host type that names type indices),
// which is why a host callee's `call_indirect` check uses it rather than `validate.MatchDefType`. A
// `binary.ValType` is a comparable struct (a kind byte, a nullability bool, a resolved index), so `==`
// is the whole element comparison.
func funcTypesMatch(a, b *binary.FuncType) bool {
	if len(a.Params) != len(b.Params) || len(a.Results) != len(b.Results) {
		return false
	}
	for i := range a.Params {
		if a.Params[i] != b.Params[i] {
			return false
		}
	}
	for i := range a.Results {
		if a.Results[i] != b.Results[i] {
			return false
		}
	}
	return true
}

// callRef is `call_ref` — `eval.ml:263-267`'s
// `Ref (FuncRef f) -> … call_func f` with `NullRef _ -> Trap "null function reference"`.
//
// The trap and the resolution are both shared: null goes to `trapNullFuncRef` (a *different* string
// from `ref.as_non_null`'s, the reference's own distinction — see refop.go), and the non-null path
// goes through `funcRefTarget`, so grave #163's cross-instance rule is obeyed here by construction
// rather than by a second author remembering it. A funcref that crossed an instance boundary through
// a global or a parameter is the *normal* case for `call_ref`, not the exotic one it is for
// `call_indirect`, so this arm is the one where getting `r.Inst` wrong would bite hardest.
//
// # No type check, and that is the reference's reading rather than a shortcut
//
// `call_ref` carries a type immediate and `eval.ml` ignores it: the arm is `CallRef _x`, underscore
// and all. Unlike `call_indirect`, whose table slot's type is unknown until run time, `call_ref`'s
// operand is *statically* typed `(ref null $x)`, so the validator has already established the match
// and there is nothing left to compare. So this arm reads no type at all — and the fabricated-check
// alternative would be worse than useless: it would spend a `validate.MatchDefType` walk to answer
// a question #9 owns, and get its trap text from nowhere, the reference having no such trap to
// quote.
//
// **Measured, because the first version of this paragraph claimed something false.** I wrote that no
// vector in the two files asserts any mismatch text; there are 19 such strings. What is actually
// true is stronger and settles the question: all **15** `type mismatch` vectors across the two files
// (4 in `call_ref.wast`, 11 in `return_call_ref.wast` — each file's whole count) are
// `assert_invalid`, and **zero** are `assert_trap`. So the corpus itself says the check belongs to
// the validator, and an engine that trapped here would be answering a question the suite asks only
// of #9.
//
// It answers as `call` does: true when it entered a wasm callee's frame, for the arm to continue the frame loop.
func (in *Instance) callRef(st *stack, depth int) (entered bool, err error) {
	t, ft, err := resolveCallRef(st)
	if err != nil {
		return false, err
	}
	if t.host != nil {
		return false, t.runHost(st, depth)
	}
	if depth >= callBudget {
		return false, trapExhaustion
	}
	// `call`'s crossing, for `call`'s reason: a reference can name another instance's function.
	if ran, err := (funcTarget{inst: t.inst, fn: t.fn, ft: ft}).tierRun(st, depth+1); ran {
		return false, err
	}
	if err := st.pushCall(t.inst, t.fn, ft, depth+1, recFrame); err != nil {
		return false, err
	}
	return true, nil
}

// resolveCallRef is `callRef`'s half that answers *which function* — pop the operand, trap on null,
// resolve through `funcRefTarget` — with no frame built and nothing entered. `resolveCall`'s reason,
// at the third of three sites (`eval.ml:295-305`).
//
// No receiver, and here it is not a style choice but the *fact*: `call_ref`'s callee is named
// entirely by the operand's own `r.Inst` (grave #163), so the calling instance contributes nothing
// to the resolution. `resolveCall` and `resolveCallIndirect` both need one — an index and a table
// index are relative to the naming module — and this one does not, which is worth being able to see
// in the signature. The budget check stays at the two entry points; see `resolveCallIndirect` for
// why that placement is load-bearing.
func resolveCallRef(st *stack) (funcTarget, *binary.FuncType, error) {
	if err := st.needRef(1); err != nil {
		return funcTarget{}, nil, err
	}
	r := st.popRef()
	if r.Null {
		return funcTarget{}, nil, trapNullFuncRef
	}
	// An exnref reaching here is #9's, for refEq's stated reason: `call_ref`'s operand is typed
	// `(ref null $x)` with `$x` a functype, so nothing under `exn` can arrive in a validated module,
	// and inventing a verdict in the accept direction is what §9 G-3 says the suite cannot see.
	if r.Exc != nil {
		return funcTarget{}, nil, fmt.Errorf(
			"%w: call_ref on an exception reference, which is not a function reference",
			ErrEngineInvariant)
	}
	t, err := funcRefTarget(r, "call_ref operand")
	if err != nil {
		return funcTarget{}, nil, err
	}
	if t.host != nil {
		// A host funcref reached by call_ref: no type check (the validator established the operand's
		// static type, `CallRef _x`), just its declared type for `callHost`'s result cast.
		ftHost := t.host.ft
		return t, &ftHost, nil
	}
	ft, err := t.inst.funcType(t.fn)
	if err != nil {
		return funcTarget{}, nil, err
	}
	return t, ft, nil
}

// declaredFuncType resolves a type index to a functype — `funcType`'s other half, reaching the
// type section by index rather than through a function.
//
// Both failures are #9's, and the second is reachable only in the all-gates-on lane, for
// `funcType`'s reason: `Module.Types` keeps struct and array slots so GC type indices do not shift,
// so a `call_indirect (type $s)` naming a struct is a module the decoder accepts.
func (in *Instance) declaredFuncType(idx uint64) (*binary.FuncType, error) {
	if idx >= uint64(len(in.mod.Types)) {
		return nil, fmt.Errorf("%w: call_indirect names type %d of %d",
			ErrEngineInvariant, idx, len(in.mod.Types))
	}
	ct := &in.mod.Types[idx]
	if ct.Kind != binary.CompFunc {
		return nil, fmt.Errorf("%w: call_indirect names type %d, which is a %s",
			ErrEngineInvariant, idx, ct.Kind)
	}
	return &ct.Func, nil
}

// compTypeAt resolves a type index to its CompType, reporting false when the index is out of range
// — the condition `declaredFuncType`/`funcType` already check at their own call sites, restated
// here because this function's callers are internal to the walk and have no Instance to report
// through.
//
// **No kind filter, unlike the `funcCompTypeAt` it replaces** (0027). That function reported false
// for a struct or array index, which was right while the only relation was over functypes and is
// wrong now that `ref.cast` asks about the other two: a filter here would make every struct cast
// answer *no* for a reason that reads as an out-of-range index. The kinds are compared where they
// are actually a comparison — `validate.sameCompType`'s first line (`match.go:482`), which as of
// 0042 is where the deleted `compTypeEqual` used to do it — so a functype and a structtype are
// unequal rather than unresolvable, and #9's layering debt keeps exactly one meaning at this seam.
func compTypeAt(mod *binary.Module, idx uint32) (*binary.CompType, bool) {
	if int(idx) >= len(mod.Types) {
		return nil, false
	}
	return &mod.Types[idx], true
}

// funcTypeString renders a functype for the mismatch trap, in the reference's own spelling:
// `func [i32] -> [i32]`, with an empty result type written `[]` rather than omitted.
//
// **The spelling is `types.ml`'s and it is not the wat one, which is what the first version of
// this function got wrong.** `string_of_deftype` on an MVP functype reduces through
// `DefT (RecT [st], 0l) → string_of_subtype (SubT (Final, [], ct)) → string_of_comptype`, whose
// functype arm (`types.ml:382-383`) is `"func " ^ string_of_resulttype ts1 ^ " -> " ^
// string_of_resulttype ts2`; and `string_of_resulttype` (`:361-362`) brackets unconditionally, so
// the empty functype renders `func [] -> []`. The old comment claimed `(func (param i32) (result
// i32))` and claimed empty clauses were *dropped* — the wat spelling, and wrong twice, because
// wat is what one reaches for when writing a functype by hand.
//
// # Why the reference's spelling rather than a wat one, when nothing checks either
//
// All 25 `indirect call type mismatch` vectors stop at the sentinel — 11 in `call_indirect.wast`,
// 7 in `type-subtyping.wast`, 4 in `return_call_indirect.wast`, 2 in `type-rec.wast`, 1 in
// `linking.wast` — so **the entire "expected … but got …" tail is un-oracle-covered by
// construction**, which is grave #36's territory: the half of a message the suite cannot read is
// the half nothing else will check. Given no oracle either way, the choice is between a local
// invention and an *external authority*, and the authority is checkable — see
// TestFuncTypeStringIsTheReferenceSpelling, which pins the algorithm including the empty case the
// old comment had backwards.
//
// It is deliberately the opposite call from `text.resolvedVal.String`, which renders wat and says
// so. That one is read by someone holding a `.wat` file and matched by nothing; this one is the
// tail of a spec trap, so agreeing with the interpreter that defines the trap is what makes it
// verifiable rather than merely plausible.
func funcTypeString(ft *binary.FuncType) string {
	var b strings.Builder
	b.WriteString("func ")
	writeResultType(&b, ft.Params)
	b.WriteString(" -> ")
	writeResultType(&b, ft.Results)
	return b.String()
}

// writeResultType is `string_of_resulttype` (`types.ml:361-362`): the brackets are
// unconditional and the separator goes *between* entries, so the empty vector is `[]`.
//
// Its own function because the reference has it as its own function and both sides of the arrow
// go through it — which is the whole reason `func [] -> []` is right, and is the fact the first
// version of this file got backwards in prose. One concept, one writer.
func writeResultType(b *strings.Builder, ts []binary.ValType) {
	b.WriteByte('[')
	for i, t := range ts {
		if i > 0 {
			b.WriteByte(' ')
		}
		b.WriteString(t.String())
	}
	b.WriteByte(']')
}
