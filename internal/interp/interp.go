package interp

import (
	"errors"
	"fmt"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// Instance is a module ready to be invoked.
//
// **Not a full instantiation, and the name is the honest one available.** Contract §3's
// instantiation links imports, evaluates global initializers, and runs the start function; none
// of that is here. What *is* here as of 0015 is linear memory: allocated at its declared minimum
// and initialized from the module's active data segments.
//
// # Two kinds of failure, two channels (0015)
//
// The constructor used to promise it **could not fail**, on this reasoning, which was right
// about what it was defending and is preserved because of that:
//
//	An `Instantiate` returning an error would be a second place judging modules, and the
//	judgement it would be making is #9's.
//
// That intent survives intact — the interpreter never judges a module — but the promise was
// stated one step too strongly. Copying an active data segment past the end of its memory is
// not a judgement about the module; it is a **runtime event**, and `Trap` is the carrier built
// for events. So:
//
//   - **Verdicts belong to the validator, forever.** A global initializer that is not a constant
//     expression, an unlinkable import, a table whose element type disagrees: this package never
//     reports these, under any name. Where one is unavoidably reached before #9 exists, it comes
//     out as ErrNotValidated — the layering debt said out loud, not a spec verdict.
//   - **Traps belong to execution**, and instantiation *is* execution at time zero.
//
// The taxonomy is the suite's rather than this engine's, which is what settled it: `data1.wast`
// is 14 vectors of `assert_trap` wrapping a bare `(module …)`, every one expecting `out of bounds
// memory access`, with no invoke anywhere in the form. The oracle already distinguishes a module
// that is invalid from a module that traps while coming to life, so the design has to answer a
// question the judge is asking.
//
// Enforced by the return type rather than by this comment: Instantiate returns `*Trap`, so a
// verdict cannot travel through it even by mistake.
type Instance struct {
	// lazyEnds is lane C's per-instance pairing-table store (#136's lazy prototype) and is a zero-width
	// struct in every other lane. Embedded for the reason `binary.Module` embeds `moduleEnds`: a field that
	// existed only under a build tag would make this declaration differ between lanes, and the A/B rests on
	// the two builds sharing every other line.
	lazyEnds

	// memo is lane D's per-instance site memo (#136's sparse prototype), zero-width elsewhere.
	memo siteMemo

	// tier is the compiler tier's state for this instance under gate:compiler (ADR 0203), and zero-width
	// in a default build, embedded for lazyEnds's reason: the declaration is the same in every build.
	tier tierState

	mod *binary.Module

	// mems is the memory index space, in index order — **imports first, then definitions**,
	// which is the space's shape and not a convenience. A slot is nil when there is nothing
	// to put in it: an imported memory that no supplier filled, or a declared one whose
	// allocation failed for a reason that is #9's rather than a trap's. See Instantiate on why
	// a nil slot beats a shorter slice.
	//
	// **The import slots are reserved rather than omitted, and the difference is 22 vectors.**
	// The first draft sized this `len(m.Memories)` and argued in this comment that a module
	// importing a memory "has no memory to allocate and its accesses reach memoryFor's index
	// check" — which is true only if the import consumed no index. It consumes one, so
	// `memory.size $mem1` in `memory_grow.wast` read $mem3 and returned 3 pages instead of 2:
	// not an unimplemented import reported honestly, a *wrong answer* about a different
	// memory. The nil-slot rule was already written down one paragraph over for allocation
	// failures; it stopped at the import boundary because nothing had crossed it yet.
	mems []*memory

	// tables is the table index space, in index order — imports first, then definitions, for
	// mems's reason and by the same measured lesson. Nothing new is being decided here: the
	// nil-slot rule, the reserved-not-omitted rule, and the reason both are stated on the field
	// rather than at the constructor all transfer intact, which is what makes this a
	// three-line addition rather than a second design.
	tables []*table

	// globals is the global index space, in index order — imports first, then definitions, for
	// mems's reason and by the same measured lesson, which transfers without new argument (see
	// `binary.ImportedGlobals`). Nothing new is decided here either: nil slot, reserved not
	// omitted, reason stated on the field.
	//
	// A slice of pointers rather than values, and that *is* a decision: `global.set` mutates a
	// slot in place, so a value slice would need indexing at every write and `globalFor` could
	// not hand out something writable. The nil-slot convention needs the pointer anyway.
	globals []*global

	// elems and datas are the element and data segments' *runtime* instances, in index order
	// and one per segment in the image — see segment.go for why the image is not enough, and
	// for the observable `bulk.wast` vector that makes the drop state load-bearing.
	//
	// **No import offset and no nil slots**, and neither is an oversight. There is no import
	// kind for a segment — `ast.ml`'s `externtype` is func/table/memory/global/tag — so these
	// spaces are module-local and every index in them names something the module declared. The
	// mems/tables nil-slot convention exists for imports and failed allocations, and a segment
	// has neither: `allocElem` can fail (an element expression this phase cannot evaluate), and
	// that failure goes to `deferred` with the *slot filled* by an empty instance, so a later
	// `table.init` reads an empty segment rather than dereferencing nil. That is a weaker
	// guarantee than the tables' and it is stated rather than assumed: the empty instance makes
	// the arm answer "out of bounds" where the truth is "unevaluated", which `deferred` carries
	// and `Deferred()` reports.
	elems []*elemInstance
	datas []*dataInstance

	// funcs is the *imported* function range only — length `ImportedFuncs()`, indexed by
	// function index directly, with a nil slot for an import nothing supplied.
	//
	// **Asymmetric with mems/tables/globals, and the asymmetry is the index space's own.** For
	// those three the imports and the definitions share one slice because both need a runtime
	// object. A defined function needs none: `binary.Module.DefinedFunc(idx)` already resolves
	// the definition side from the image, subtracting the import offset itself. So a
	// full-length slice here would be `ImportedFuncs()` entries followed by nils that nothing
	// reads, and the nil would then mean two different things — "not linked" below the offset
	// and "look in the module" above it. Half a slice with one meaning beats a whole slice
	// with two.
	funcs []*Extern

	// tags is the tag index space, in index order — imports first, then definitions, for
	// mems's reason and by the same measured lesson (0022 §3): reserved-not-omitted, not a
	// shorter slice. Unlike funcs, a defined tag *does* need a runtime object — a tag's
	// identity is its allocation (`tagInst`, not a module-relative index), matching
	// `mems`/`tables`/`globals`'s shape rather than `funcs`'s, since a tag has no body a
	// module-relative lookup could resolve lazily the way `DefinedFunc` does.
	tags []*tagInst

	// deferred holds the validation-shaped failures instantiation met and could not report,
	// because 0015's trap channel may not carry a verdict.
	//
	// **Retained rather than dropped, and read at the point of use** (memoryFor): a nil
	// memory slot with no reason attached would make an access report "memory 0 of 1" when
	// the truth is "this memory declared min above max", which is the engine being vague
	// about its own input. Every one of these becomes unreachable once a validator rejects
	// such a module ahead of instantiation — the same declared-and-tracked shape as
	// ErrNotValidated itself, and the same condition, which is a state of the code rather
	// than #9's closure (ADR 0043).
	deferred error

	// nextTID hands out contract §2 T-1 thread ids, monotonic from 1 — see `InstantiateLinked`,
	// which takes the first.
	//
	// **Atomic for the second incrementer, and today there is exactly one.** Instantiation takes id
	// 1 and nothing else calls this, so no race exists in the landed tree and this comment does not
	// claim one. It is typed for T-2's requirement rather than retyped when that arrives: T-2
	// forbids a main-thread special case, so once spawn lands *any* thread may spawn and two can
	// race for an id — and a field's type flipping back and forth across two PRs is worse than a
	// word of explanation here.
	nextTID atomic.Uint64

	// host is the thread the *host's* calls run on — the thread handed to every stack this engine
	// creates (`runConst`, the start function, `invokeIndex`).
	//
	// **Named `host` and not `main`, because T-2 forbids a main thread and this is not one.** It
	// carries no privilege, no special id, and nothing would distinguish it from a spawned thread
	// except which side created it. Calling it `main` would assert the special case T-2 rules out,
	// in the one channel that gets no review, and the field would be cited later as evidence the
	// engine has one.
	//
	// **A value and not a pointer, and the reason is *not* a measurement — that is worth saying,
	// because for three rounds it looked like one.** A `*thread` here was measured at +2.73% and then
	// +3.10% on `scanbench`'s `Instantiate/funcs=1/openers=1` row, against decision 0050's
	// pre-registered 2% ceiling, and by-value was adopted as the repair. Both figures were artifacts
	// of the measurement protocol: the arms ran sequentially, so run order was a confounder perfectly
	// correlated with the arm (grave #552). Interleaved at `-count=1` across ten rounds the two forms are
	// indistinguishable on that row and on every other (see 0050's result section). So this field's
	// shape is a design choice with the performance question answered *neutral*: it rides `Instance`'s
	// own allocation, so there is one fewer object to allocate, and it cannot be nil on an instance
	// the constructor built. The propagation sites take `&in.host`, so what `stack` carries is still
	// one pointer either way.
	//
	// Non-nil by construction on any instance `InstantiateLinked` built, which is every instance
	// outside this package's own tests, so `stack.t` is set from the first instruction and #515's
	// safepoint check does not have to treat a threadless stack as a live state. That forecast is
	// now landed and holds: `poll` still returns nil on a nil receiver, but the path exists for
	// stacks this package's own tests build by literal and not for anything a caller can reach.
	host thread

	// world is contract §3 SP-1's stop-the-world state — `Stop`, `Resume`, and the members every
	// safepoint poll parks into. See `world` in safepoint.go for why its extent is one instance and
	// why that is a stated limit rather than the end state.
	//
	// A value for `host`'s reason: it rides this allocation, `register` takes `&in.world`, and an
	// instance whose world could be nil would make every poll's fast path answer a question about
	// the engine's own construction.
	world world
}

// Instantiate allocates a module's memories and copies its active data segments in.
//
// The module is retained, not copied: `binary.Module`'s payloads already alias the caller's
// image (the decoder's in-place posture), so a copy here would be a second aliasing of the same
// bytes under the illusion of ownership. The segments' bytes are copied, because a memory is
// mutable and the image is not.
//
// **Three channels, because a link failure is now reachable here** — decision 0082's refuse-at-link.
// `Instantiate` is `InstantiateLinked` with a nil resolver, and a nil resolver supplies nothing, so an
// import-bearing module refuses with a *link error* (the third return). The three are 0015's split made
// whole: the trap is *came to life and died* (`assert_trap`), the error is *could not be linked*
// (`assert_unlinkable`), and they are different claims that must not share a channel — which is the
// same category `#686` fixed one site down, not repeated here as a link failure wearing a trap's
// clothes. An import-free module never reaches `link`'s refusal, so its error is always nil and
// `Instantiate` stays the no-resolver convenience for exactly those modules. 0015's *"never a bare
// error"* is preserved in spirit and amended in letter: it forbade an untyped `error` hiding traps,
// not a *typed* link failure as a distinct value (0015's 2026-09-08 append).
func Instantiate(m *binary.Module) (*Instance, *Trap, error) {
	return InstantiateLinked(m, nil)
}

// build allocates and initializes an instance whose import slots are already filled.
//
// **Split out of Instantiate rather than duplicated**, so the linked and unlinked paths
// cannot disagree about the reference's evaluation order — globals before tables before
// memories, elements before data, allocation before copying. That ordering is load-bearing
// four separate ways (see the comments below, each with the vector that proves it), and a
// second copy of it is four opportunities to drift.
func (in *Instance) build() *Trap {
	// §4 B-MM-1, at the enclosing function of the start-function `stack` literal below — the
	// interpreter is entered here, so the transition is here (`boundary.go`, decision 0052, #516).
	enterGuest()
	defer leaveGuest()

	m := in.mod
	memOff, tabOff := m.ImportedMems(), m.ImportedTables()
	globOff := m.ImportedGlobals()
	// **Tags first, ahead of even globals** — `eval.ml:1310-1319`'s own fold order
	// (`init_tag` before `init_func`/`init_global`/`init_table`/`init_memory`), and it needs
	// nothing from the loops below: a tag's allocation is pure, from its declared type alone,
	// with no initializer to sequence against an earlier tag or an earlier global (0022 §3).
	// A new, small loop rather than an insertion into the interleaved global/table/memory
	// one below — that loop's three concerns already interleave for a real dependency
	// (globals reading earlier globals); a tag has no such dependency to thread through it.
	if err := in.newTags(); err != nil {
		if t := asTrap(err); t != nil {
			return t
		}
		in.deferred = errors.Join(in.deferred, err)
	}
	// One slot per memory *index*, filled positionally and **never skipped**: the imported
	// memories first — already filled by `link` if a resolver supplied them, still nil if
	// nothing did — then the defined ones at the offset the index space gives them. A failed allocation likewise leaves a nil slot rather than
	// shortening the slice, because appending only the successes would shift every later
	// memory's index — the same defect `Module.Types` keeps struct and array slots to avoid,
	// and one no board could see, since the affected vectors are ones the suite expects to
	// pass. That last clause was written before the import offset was measured, and the
	// measurement is what made it concrete rather than cautionary: 22 vectors, all "passing"
	// with the wrong memory's answer.
	// **Globals first, and the position comes from the reference's fold rather than from
	// convenience.** `eval.ml:1310-1318` runs `init_global` *before* `init_table` and
	// `init_memory`, and it matters for a reason no ordering of the other three has: a global's
	// initializer is a const-expr that may read an *earlier global*, and a table's or memory's
	// segment offset may read a global too. So globals must be complete before anything else is
	// evaluated, and each global must see the ones below it.
	//
	// That second half is why this loop fills `in.globals[globOff+i]` as it goes rather than
	// building a slice and assigning at the end: `newGlobal` evaluates against `in`, so the slot
	// for global N must be visible while global N+1's initializer runs.
	//
	// **Falsified rather than asserted, and the prediction was wrong in the engine's favour.**
	// This comment first said an allocate-then-evaluate engine "would answer 0 for `(global i32
	// (global.get 0))`" — a wrong value. Running that mutation says otherwise: the slot is still
	// nil when the next initializer reads it, so `globalFor`'s nil-slot arm fires and the module
	// reports `global 0 was declared but not initialized` through the deferred channel. So the
	// nil-slot convention converts what would have been a silent wrong answer into a loud one,
	// which is the convention paying for itself in a place it was not designed for. Recorded
	// because the wrong version was the plausible one: a reader checking the code against the
	// claim would have found agreement, which is the defect-stated-as-the-rule shape.
	for i := range m.Globals {
		g, err := in.newGlobal(m.Globals[i])
		if err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			in.deferred = errors.Join(in.deferred, err)
			continue
		}
		in.globals[globOff+i] = g
	}
	// **After the globals loop, which is `eval.ml:1314-1315`'s order and is now load-bearing twice
	// over.** It always mattered for the reason the paragraph above gives — a global's initializer
	// reads earlier globals — and as of #419 a *table's* initializer is evaluated too, against the
	// same partially built instance, so `(global funcref (ref.func $f)) (table 1 funcref
	// (global.get 0))` needs global 0's slot filled before this loop runs. Moving these two loops
	// past each other answers that module with a nil-slot report instead of a table of `$f`.
	for i := range m.Tables {
		tab, err := in.newTable(m.Tables[i])
		if err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			in.deferred = errors.Join(in.deferred, err)
			continue
		}
		in.tables[tabOff+i] = tab
	}
	for i := range m.Memories {
		mem, err := newMemory(m.Memories[i])
		if err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			// A verdict-shaped failure, which cannot travel this channel (0015). It is
			// **retained, not dropped**: silent degradation is a skip one step quieter,
			// and a nil slot with no recorded reason would make the eventual access
			// report a missing memory instead of the reason it is missing.
			in.deferred = errors.Join(in.deferred, err)
			continue
		}
		in.mems[memOff+i] = mem
	}
	// **Every memory this instance can reach learns which world's agents can reach it** — ADR 0073's
	// registration, and the position is forced twice over. It is *after* the memories loop because the
	// index space is not fully populated until then (imports are filled by `link`, definitions here), and
	// it is *before* the start function below because a start function may call `memory.grow` and the
	// relocating arm's predicate is unanswerable without the handle.
	//
	// **The whole index space, imports included, and that is the ordinary case rather than the exotic one.**
	// An imported memory collects a second world here, and from then on a relocation must find `self` sole
	// in both — `memory_grow.wast` is precisely this shape, exporting two memories from one module and
	// growing them from a second, so a mechanism that refused two worlds would refuse the suite's own
	// fixture for growing a memory. Skipping nil slots is not defensiveness — a `newMemory` that failed left
	// one, and its reason is already on `deferred`.
	for _, mem := range in.mems {
		if mem != nil {
			mem.attachWorld(&in.world)
		}
	}
	// **And every table, for decision 0075's arm of the same mechanism.** A second loop rather than a
	// widened one: the two index spaces are separate slices of unrelated types, and the paragraph above
	// holds word for word with `table.grow` in place of `memory.grow` — after the definitions loop because
	// `link` fills the imported slots, before the start function because a start function may grow a table.
	// `linking.wast` is the cross-instance shape for tables, so the imports are attached here for the same
	// reason `memory_grow.wast` made it the ordinary case for memories.
	for _, tab := range in.tables {
		if tab != nil {
			tab.attachWorld(&in.world)
		}
	}
	// **Elements before data, which is the reference's order** — `eval.ml:1316-1317` builds
	// `es_elem @ es_data @ es_start` and evaluates the concatenation, so every active element
	// segment is copied before any data segment is.
	//
	// It is observable, and *not* by the mechanism first written here. The plausible-sounding
	// claim was that a module whose table and memory segments both overrun would report the
	// table's trap, so a data-first engine would quote the wrong event — measured, and there are
	// **zero** such vectors: of the six `assert_trap (module …)` forms holding both an `(elem` and
	// a `(data`, two trap on the elem, two on the data, two on a start function, and none on
	// both. That comment would have cited a discriminator the corpus does not contain.
	//
	// What does discriminate is the **persisted side effect**: `linking.wast:413` has an
	// in-bounds elem at index 7 and an out-of-bounds data segment, traps on the memory, and is
	// followed by `(assert_return (invoke $Mt "call" (i32.const 7)) (i32.const 0))` — the table
	// write survives the failed instantiation, which is only true if it happened first. A
	// data-first engine passes the trap vector and fails the line after it.
	//
	// Both halves of that are the same lesson from opposite sides: the order is load-bearing, and
	// the reason it is load-bearing had to be looked up rather than reasoned out.
	//
	// **Allocation is a separate pass from copying, which is also the reference's shape and is
	// load-bearing for a second reason.** `init` runs `init_list init_data` and `init_list
	// init_elem` over *every* segment (`eval.ml:1317-1318`) and only then evaluates
	// `es_elem @ es_data @ es_start`, so all segment instances exist before the first copy. Merging
	// the two passes would make an active segment's instance unobservable — `run_elem` drops it
	// immediately after copying, so there would be nothing for the *next* segment's failure to
	// leave behind, and more to the point a `table.init` naming segment 3 from inside segment 1's
	// offset expression would find an unallocated slot. Two passes, in the reference's order.
	for i := range m.Elems {
		seg, err := in.allocElem(&m.Elems[i])
		if err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			// The slot is filled with an *empty* instance rather than left nil, per the field's
			// comment: a later `table.init` then reports out-of-bounds instead of panicking, and
			// the real reason travels on `deferred`.
			in.deferred = errors.Join(in.deferred, err)
			seg = newElemInstance(nil)
		}
		in.elems[i] = seg
	}
	for i := range m.Datas {
		in.datas[i] = newDataInstance(m.Datas[i].Init)
	}
	for i := range m.Elems {
		if err := in.runElem(i, &m.Elems[i]); err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			in.deferred = errors.Join(in.deferred, err)
		}
	}
	for i := range m.Datas {
		if err := in.runData(i, &m.Datas[i]); err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			in.deferred = errors.Join(in.deferred, err)
		}
	}
	// **The start function, last, after every segment has been copied** — `es_elem @ es_data @
	// es_start` (`eval.ml:1325`), and the position is the whole reason a start section is worth
	// having: `start.wast:20`'s module has `(memory (data "A"))` and a start function that increments
	// byte 0 three times, then asserts `(get) = 68` at :44 — 65 for the `"A"` plus three. A start that
	// ran before the data copy would read zero, increment a byte the copy then overwrites, and the
	// module would answer `65` — the `"A"` alone — which is a *plausible* wrong answer rather than a
	// crash. Measured, not asserted: moving this block above the data loop costs 8 board rows in the
	// default lane and 11 with every gate on, and the bill in `internal/validate/start_test.go` names
	// them (mutation M6).
	//
	// **A call's resolution rather than `in.invokeIndex`, because the reference's `run_start` is
	// literally `[Call x]`** (`eval.ml:1294-1296`): a wasm call inside the instance's own config, not a
	// host boundary crossing. The two differ where it is observable — `invokeIndex` applies the
	// boundary's argument and frame-ceiling checks and would report a missing export by name — and the
	// import crossing this needs (`start.wast:94` is `(start $print)` on an *imported* function) is
	// `resolveCall`'s. Until F3 (ADR 0162, #1523) this was `in.call`, which entered a wasm callee
	// through `invoke`; since F3 `call` only pushes the callee for a frame loop that is already running,
	// so the start function runs `call`'s two halves itself: a host callee through `runHost`, and a wasm
	// one through `invoke`, whose driver runs it with its frame as the stack's root (`recRoot`).
	//
	// Depth 0, so the start function gets a full exhaustion budget minus its own frame. That is one
	// frame less than a boundary `Invoke` grants and it is the reference's shape rather than a
	// rounding: `Call x` is an administrative instruction at the top of the config, so the start
	// function's frame is the first one pushed. `call`'s budget check is not asked, since depth 0 is
	// below every budget.
	//
	// The empty stack is the config's `[]` operand stack. A `[] -> []` start leaves it empty, and
	// nothing reads it afterwards either way — the validator's `check_start` is what makes the arity
	// true (`moduleStart`), and this path does not depend on having run it.
	if m.HasStart {
		// `t: &in.host` — propagation site 2 of 3 (decision 0050). The start function runs on the
		// host's thread by definition: no guest code has run yet, so nothing could have asked for a
		// second thread even once T-1's spawn lands.
		st := &stack{t: &in.host}
		c, err := in.resolveCall(m.Start)
		if err == nil {
			if c.host != nil {
				err = c.runHost(st, 0)
			} else {
				st.takeRoot() // its label array and record (`rootBlock`); the frame struct is the pool's
				err = c.inst.invoke(c.fn, c.ft, st, 0, recRoot)
			}
		}
		if err != nil {
			if t := asTrap(err); t != nil {
				return t
			}
			in.deferred = errors.Join(in.deferred, err)
		}
	}
	return nil
}

// Deferred reports the failures instantiation met that could not travel the trap channel, or nil.
//
// **Exported because a caller can otherwise be told "nothing went wrong" when something did.**
// A trap answers "this module died coming to life"; a nil trap is *not* the same claim as "this
// module came to life completely". Between them sits the case this accessor exists for: an active
// data segment that could not be copied because its target memory is imported and nothing
// supplied it. Instantiation cannot trap for that — the reason is not a runtime event — and it cannot
// return a verdict either (0015), so the instance comes back usable with the shortfall recorded.
//
// Found on the board, which is the only reason it is exported: `data1.wast`'s :80, :117 and :136
// wrap modules whose data segments target imported memories, and all three were scored "the
// module instantiated without trapping" — true, unhelpful, and naming no missing component. With
// this the bucket names linking (contract §3), which is what a work plan is for.
//
// It is *not* an error channel in disguise: an accesses to a memory whose slot is empty still
// reports the reason at the point of use (memoryFor). This is for a caller that needs to know
// whether the instance is complete before deciding what a nil trap means.
func (in *Instance) Deferred() error { return in.deferred }

// asTrap extracts the trap in err, or nil if err is not one.
//
// The one place 0015's channel split is enforced, so that "traps travel, verdicts do not" is a
// single predicate rather than a convention repeated at each site.
func asTrap(err error) *Trap {
	var t *Trap
	if errors.As(err, &t) {
		return t
	}
	return nil
}

// Module returns the instance's module.
func (in *Instance) Module() *binary.Module { return in.mod }

// Trap is a wasm trap: the module executed correctly and the *program* went wrong.
//
// **A distinct type from every other error this package returns, because the suite scores the
// two in opposite directions.** `assert_trap` wants a trap and `assert_return` wants a value, so
// an engine that reported "integer divide by zero" the same way it reports "this opcode has no
// arm yet" would make 4963 assert_trap vectors indistinguishable from 4963 engine gaps — the
// fail-column dilution decision 0010 exists to prevent, one layer down.
//
// The Reason strings are the spec's own trap texts, because that is what `assert_trap`'s second
// argument matches against. They are *testimony* in the sense the doctrine means: a trap
// reporting the wrong reason is right about the verdict and wrong about the evidence, and the
// suite reads far enough to catch it.
type Trap struct {
	Reason string
}

// Error renders the reason first and the word "trap" after it, which is the reverse of Go's
// context-prefix convention and is ADR 0045's decision: `assert_trap` matches its expected text by
// **prefix** (`runner.ml:498-501`), so a leading `"trap: "` made 4262 default-lane vectors pass under
// the harness's then-looser substring rule for a reason the reference would have refused. The Reason is
// the spec's own phrase, so putting it at position 0 is what makes the two rules agree.
//
// **The public `burroughs.Trap` deliberately renders the other way** — `"trap: " + Reason`, the Go
// idiom — because the reference's domain is this package and the root package's invariant is that the
// *Reason* is the engine's, not that its rendering is. See burroughs.go's Error, which says the same
// thing from the other side.
func (t *Trap) Error() string { return t.Reason + " (trap)" }

// The trap reasons the numeric core can produce, spelled as the spec spells them.
//
// Three of them, and that is the complete set for arithmetic — every other trap in the suite
// (`out of bounds memory access`, `undefined element`, `uninitialized element`, `indirect call
// type mismatch`) belongs to a construct this package does not execute yet, and `unreachable`
// is declared beside the instruction that raises it (exec.go). Named constants rather than
// inline strings so that a fourth one arriving is a declaration rather than a literal in a
// switch arm.
//
// It said "Four of them" over a block of three, having counted `unreachable` and then not
// declared it here — a comment asserting a property of its own declaration block, which is the
// cheapest kind to check and was not checked. Corrected by counting the vars.
var (
	trapDivByZero   = &Trap{Reason: "integer divide by zero"}
	trapIntOverflow = &Trap{Reason: "integer overflow"}
	trapBadConvert  = &Trap{Reason: "invalid conversion to integer"}
)

// maxFrameLocals is the most locals this engine will build a frame for: 2^24, so 128 MiB of
// slots at eight bytes each.
//
// **An engine limit with a stated basis, which is the difference between a bound and a round
// number.** The spec's own limit is 2^32 (the decoder's `too many locals`), and honouring it
// literally means a well-formed module can demand a 32 GiB frame — the execution-side half of
// grave #138, which the decoder no longer pays and which does not vanish by being moved. The
// figure is chosen so that the refusal cannot be mistaken for a policy about reasonable code:
// 16.7 million locals in one function is four orders of magnitude past anything a compiler
// emits, so a module refused here was constructed to be refused.
//
// It is deliberately **not** derived from available memory. A ceiling that varies by host
// makes the engine's verdict depend on where it runs, and a module that executes on the dev
// box and is refused in CI is the least debuggable failure this package could offer. Fixed,
// stated, and the same everywhere.
//
// When #9 lands this stays: the validator's job is to reject invalid modules, and this module
// is valid. It is an engine capability limit, which is why it reports ErrUnsupported.
const maxFrameLocals = 1 << 24

// ErrUnsupportedOp is the engine saying **this engine cannot**, and its commonest instance is having
// no arm for an instruction.
//
// **Not a verdict on the module, and the distinction is the whole reason it is a separate
// sentinel from Trap.** The module is well-formed and the instruction is a real one; what is
// missing is engine, and the honest report names the engine's gap. That makes the board's
// failure bucket a work plan keyed by opcode — `interp: no arm for opcode 0xfd 0x03` names SIMD,
// `0x3f` names memory — which is the bucketed-failures discipline pointed at this layer.
//
// **The first sentence read *"the engine saying it has no arm for an instruction"* until
// [decision 0079][0079], and landed call sites had no opcode at all**: the reference-argument
// refusals in `invokeIndex`'s parameter loop and in `pushHostResults` (`Value.toRef`'s two
// `ErrUnsupportedOp` arms), the re-exported-host-function refusal in `invokeIndex`, the
// unaligned-atomic-base limit in `checkBaseAlignment`, and — since [ADR 0069][0069]'s Option C
// amendment retired the funcref-identity refusal in `funcRefTarget` — the two named host-callee limits
// that remain: a `return_call*` tail call to a host function and a GC cast of one, each refusing for a
// reason its own comment states. The broader reading is the rule these share, *"the register for **this
// engine cannot**, never `ErrNotValidated`, which would blame a module that is well-formed"* — so the
// practice was settled and the sentence was the stale artifact. Widened rather than narrowed, because
// the alternative was a sentinel per gap distinguishing gaps that an embedder acts on identically:
// `publicError` maps all of it to `ErrUnsupported`.
//
// The bucket-keyed-by-opcode property survives the widening because none of these is keyed by an
// opcode: each names its own subject — a Go caller's argument, a host function's result, a tail call or
// GC cast of a host function, the allocator's alignment — so a bucket built by grouping these messages
// separates them from the opcode gaps rather than diluting them. What the widening gives up is the
// inference *from the sentinel alone* that an opcode is missing, and reading the message was always
// required to name which one.
//
// [0069]: ../../docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md
// [0079]: ../../docs/decisions/0079-the-boundary-refuses-a-reference-argument-by-its-own-payload-kind-rather-than-by-the-parameters-spelling-and-the-register-splits-on-whether-a-widening-could-lift-it.md
//
// It is reported when the instruction is *reached*, never by scanning a body in advance. A
// pre-scan would refuse a function over an instruction on a path that never executes, which
// would be an engine gap masquerading as a module property; and it would make the pass column
// claim less than the engine actually did. With no control flow in the numeric core the two are
// the same set today, which is exactly when the cheaper-looking choice should be inspected
// rather than taken.
var ErrUnsupportedOp = errors.New("interp: no arm for opcode")

// ErrNotValidated is the interpreter declining to execute something #9 would have rejected.
//
// **A declared layering debt, not a validation verdict** (#6's declared-and-tracked ruling). The
// validator does not exist, so a body reaching this package can index a local that is not there
// or pop a stack that is empty — and the choice is between panicking, checking, and being wrong.
// This is the check: it returns rather than panics, it says which invariant failed, and it says
// in this comment that every one of its call sites becomes unreachable **when a validator refuses
// these modules before they reach this package** — a state of the code, not #9's closure, which is
// a bookkeeping event this sentinel survives (ADR 0043 amended G-1's retirement condition for
// exactly that reason, and this comment is the authority G-1's own clause used to cite). A fuzz
// target over decoded-but-invalid modules is the reason it exists at all, because such a module
// is exactly what the decoder accepts and the validator would not.
//
// **That promise was false for 11 sites until #1134's class B refile.** They asserted the engine's
// own wiring (a thread no world admitted, a bound memory that is nil, a boundary access naming no
// memory, an atomic kind with no arm, a re-export resolving to a non-definer, an element type the
// decoder cannot emit), and no validator can make those unreachable. They return ErrEngineInvariant
// now, ADR 0077's sentinel for that category, so every site left here is one a validator can retire.
//
// **Class A's 42 module-validity sites are retired the same way** (#1134, the chair's ruling of
// 2026-10-31, item 1). `validate`'s `TestNoAdmittedOpcodeReachesADeclineArm` shows that no opcode
// the decoder admits under default features reaches a validator decline. So ADR 0029's
// decline-runs-anyway path cannot carry an unvalidated instruction here, and every public path
// validates first (#1162). A validated module reaching one of those checks is therefore the
// engine's failure, and they return ErrEngineInvariant.
//
// **Class D's 23 GC and exception-handling sites followed** (D1, item 2 of the same ruling). The
// same control runs on the gate:gc and gate:exceptions lanes and reads 0 there too, and neither gate
// can flip while its lane has a reachable decline (`binary.DefaultFeatures`' doc records that
// precondition).
//
// **Class C's two component canon-option sites were the last** (item 3 of the same ruling). A mistyped
// `realloc` is now refused by the component walk (`component.ErrCanonOptionInvalid`), so its arity check
// here reports ErrEngineInvariant. A host-function `realloc` is valid in the component model and beyond
// this engine, so it reports ErrUnsupported.
//
// **So this sentinel has no producer: it is retired, and G-1's carve-out with it** (ADR 0043's condition,
// *"no reachable call site"*, is met by there being no call site at all). It stays declared because
// contract §9 and ADRs 0025, 0043 and 0077 cite it by name, and tests use it to assert that an error does
// *not* blame the module. A new use is a regression of #1134, not a fresh category: a check a validator
// rules out belongs under ErrEngineInvariant.
//
// What it must never become is a spec verdict: `type mismatch` is the validator's string, and
// reporting it from here would put #9's answer in a place #9 cannot be tested from.
var ErrNotValidated = errors.New("interp: module reached the interpreter unvalidated")

// ErrUnsupported is an engine feature the module legitimately asked for and this phase does not
// implement.
//
// **The third category, and it exists because the first two would have lied.** A module importing
// a memory is well-formed (not ErrNotValidated) and the instruction reaching for it is a real
// arm that this engine has (not ErrUnsupportedOp); what is missing is the *supplier*. Reporting
// either sibling would have named the wrong gap — one blames the module, the other blames a
// table — and the board's buckets are a work plan only while each key names the thing actually
// missing.
//
// **The gap this names narrowed and did not close**, which is why the category survived the
// linker. It said "what is missing is *linking*, which is contract §3 and v2-or-later work",
// and a script-level registry falsified the second half of that sentence: `InstantiateLinked`
// fills the slot, so the reached-import case is now specifically an import *nothing supplied*
// — an unregistered module, or a supplier whose own instantiation failed. Still this category
// and not ErrNotValidated, because such a module is well-formed and the engine's shortfall is
// a component it does not have (a host-import surface, §3) rather than a fault in the module.
//
// Like ErrUnsupportedOp it is reported when the feature is *reached*, so a module that imports a
// memory and never touches it still runs.
var ErrUnsupported = errors.New("interp: feature not implemented in this phase")

// ErrEngineInvariant is this engine reporting that its own internal state is inconsistent.
//
// **The fourth category, and it exists for the reason the third one states**: the first three would
// have lied. A guest reaching one of these sites has a well-formed module (not ErrNotValidated), an
// instruction with a real arm that ran (not ErrUnsupportedOp), and asked for nothing this phase
// lacks (not ErrUnsupported). What failed is a property some *other* part of this package was
// supposed to establish and did not.
//
// **The register matters because this text is what an embedder reads.** `publicError` translates
// traps and the two unsupported sentinels and passes everything else through, so reporting an
// unfilled engine array as `module reached the interpreter unvalidated` would send someone to audit
// a module with nothing wrong with it. This sentinel names the engine, so the bug gets filed here.
//
// **Returned, never panicked**, on grave 0003's argument as `funcRefTarget`'s own last arm cites it:
// a condition asserting a property of *sibling* code is one a future arm can falsify silently, and a
// crash out of an embedder's call is a worse report than a named error. It is also **not** a trap —
// dressing an engine bug as a spec verdict the guest earned is what makes it invisible rather than
// merely misfiled ([decision 0077][0077] option 5).
//
// Unlike ErrNotValidated this carries no retirement promise. Its call sites are of two kinds, and
// neither is a module's fault:
//   - properties of this engine's own allocation and initialization sites, which no validator can
//     make unreachable (ADR 0077, and #1134's class B);
//   - module-validity checks a validated module cannot fail (#1134's classes A and D). They are filed
//     here because the validator has been shown to type every opcode the decoder admits, on the
//     default lane and on the gate:gc and gate:exceptions lanes, so reaching one
//     means the validator, the decoder or this package disagree about a rule, which is the engine's
//     bug and not the module's.
//
// [0077]: ../../docs/decisions/0077-a-non-null-reference-with-no-defining-instance-is-the-engines-own-broken-invariant-so-it-gets-its-own-sentinel-rather-than-the-modules-blame.md
var ErrEngineInvariant = errors.New("interp: engine invariant broken")

// Invoke calls an exported function by name.
//
// Argument checking is by type and arity against the declared functype, and it happens *before*
// the frame is built — the boundary is where the static knowledge stops (see Value), so it is
// also where the check belongs. A host passing an i64 where an i32 is declared gets an error
// naming both types rather than a silently truncated slot.
//
// Results come back in stack order, which is declaration order: wasm pushes results left to
// right, so popping fills the slice from the end. Getting that backwards is invisible for the
// 12799 single-result vectors in the corpus and wrong for the 1188 multi-result ones, which is
// the shape of defect a majority-of-the-corpus check scores green.
//
// # T-5.3's first channel: a spawned thread's trap is reported here, once
//
// Contract §2 T-5.3 requires a trap that ends a spawned thread to reach the embedder *"at the next host
// entry into the instance"*, and this is that entry. The report **pre-empts the call**: a pending fault is
// returned instead of running the function, wrapped in `ErrThreadFault`, and the flag that says it has
// been reported is set in the same critical section so exactly one caller gets it.
//
// **Ahead of the name lookup, deliberately.** A fault is a fact about the instance and a bad name is a
// fact about the call; reporting the fault first means an embedder whose guest has already broken is told
// so rather than being told about the argument it got wrong on the way in. The narrower ordering would
// make the report depend on the caller passing a name that resolves.
//
// **Reported once, retained forever** — [ADR 0071]. The value itself is never consumed, so
// `Instance.Fault` keeps answering after this; what is consumed is the *report*, because an instance whose
// thread trapped once must not fail every subsequent `Invoke` with the same news. That is T-5.3's two
// channels being two views of one value rather than a race over one payload.
//
// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
func (in *Instance) Invoke(name string, args ...Value) ([]Value, error) {
	if fault := in.world.takeFaultReport(); fault != nil {
		return nil, fault
	}
	idx, ok := in.exportedFunc(name)
	if !ok {
		return nil, fmt.Errorf("interp: no exported function %q", name)
	}
	return in.invokeIndex(idx, name, args, 0, false)
}

// InvokeCMThread is [Instance.Invoke] carrying the component-model Thread index this invocation runs as
// (`canon thread.index`, ADR 0100 phase 1). **A carrier and nothing more**: this package allocates no
// index, frees none, and reads none — the component package owns the table and its lifetime, and the only
// thing `interp` does is put the number where `CanonCaller.CMThreadIndex` can read it.
//
// **Zero means "no component-model Thread"**, which is unambiguous because the reference reserves index 0
// (`Table.array` begins as `[None]`), so no Thread can hold it. `Invoke` therefore passes 0 and needs no
// second entry point for callers that have no Thread.
func (in *Instance) InvokeCMThread(name string, cmThread uint32, args ...Value) ([]Value, error) {
	if fault := in.world.takeFaultReport(); fault != nil {
		return nil, fault
	}
	idx, ok := in.exportedFunc(name)
	if !ok {
		return nil, fmt.Errorf("interp: no exported function %q", name)
	}
	return in.invokeIndex(idx, name, args, cmThread, false)
}

// InvokeMayNotLeave is Invoke on a stack marked may-not-leave (#990): the component package calls a
// lift's `cabi_realloc` through it, while lowering a lift's arguments, so that a canon built-in or lowered
// import the realloc calls traps as the reference's `may_leave = False` makes it (see
// `CanonCaller.MayLeave`). `CanonCaller.Realloc` marks its own stack the same way, for a lower's realloc.
func (in *Instance) InvokeMayNotLeave(name string, args ...Value) ([]Value, error) {
	if fault := in.world.takeFaultReport(); fault != nil {
		return nil, fault
	}
	idx, ok := in.exportedFunc(name)
	if !ok {
		return nil, fmt.Errorf("interp: no exported function %q", name)
	}
	return in.invokeIndex(idx, name, args, 0, true)
}

// Global reads an exported global's current value. `Invoke`'s sibling for the other action the
// script grammar has (#323): in wast an *action* is `invoke | get`, and this is `get`'s engine end.
//
// **No delegation for a re-exported import, where `invokeIndex` needs one, and the asymmetry is a
// property of what the two things *are*.** A function export resolves to an index whose body lives
// in the supplying instance, so the call has to travel there; a global export resolves to storage,
// and `link` assigns the supplier's own `*global` into `in.globals[slot]` (link.go's
// `ExternGlobal` arm), so the pointer this reaches through already *is* the supplier's object. A
// re-export chain therefore needs no hop — reading through it and reading at the definition are
// the same read of the same slot, which is also why `global.mod` sits on the allocation rather
// than on the Extern (#368).
//
// Results come back as one Value built by `global.value`, sharing `global.get`'s layout dispatch
// so that a fourth storage shape cannot be right for the interpreter and wrong here — grave #239
// was that split with `v128`, on the read-back half specifically.
func (in *Instance) Global(name string) (Value, error) {
	// **A closed instance answers no read of its state** ([ADR 0150][0150], ADR 0069's obligation): `invokeIndex`
	// refuses a call after `Close`, and this read refused nothing, so the public `Global` read the globals of an
	// instance that had been torn down while the public `Call` said it was closed. Checked before the crossing,
	// as `invokeIndex` checks, so there is no crossing to unwind. One `world.mu` acquisition per read, which is
	// the check `invokeIndex` already pays.
	//
	// NEUTER, run: delete this check, and the root package's `TestAnInstanceAnswersEveryMethodAfterClose` fails its
	// Global row, reading the value from a closed instance, as does `TestCloseEndsACallInFlightAndRefusesTheNext`'s
	// read after Close.
	//
	// [0150]: ../../docs/decisions/0150-the-core-instance-gains-close-fault-stop-and-resume-as-forwards-of-the-engines-own-each-error-crossing-as-an-exported-sentinel-and-errcloseincomplete-names-both-closes-that-reached-their-bound.md
	if in.world.isClosed() {
		return Value{}, fmt.Errorf("%w: the global %q was not read (contract §5 H-3)", ErrClosed, name)
	}
	// §4 B-MM-1, at the second of the two sites that run no guest code: this reads a global's
	// storage directly, and a stale read is exactly what the acquire edge forbids (`boundary.go`,
	// decision 0052, #516).
	enterGuest()
	defer leaveGuest()

	idx, ok := in.exportedGlobal(name)
	if !ok {
		return Value{}, fmt.Errorf("interp: no exported global %q", name)
	}
	// globalFor rather than an inline index, for its own comment's reason: its two failure modes
	// — an import nothing supplied (§3, ErrUnsupported) and a declared global whose initializer
	// deferred (ErrNotValidated) — are both reachable from here, and this is precisely the caller
	// that would half-remember them. `what` names the holder of the index the way the other
	// callers do: "the export" sends a reader to their export section rather than to a body.
	//
	// **`&in.host` is the thread whose view this answers, and naming it is the point** (contract §2
	// T-6, ADR 0089): a global's storage is per-thread, so "the value of this exported global" is
	// incomplete as a question and the public boundary has to answer for *some* thread. The host
	// thread is the answer with a meaning an embedder can state — the one whose slice *is* the
	// instance's, holding what instantiation initialized and what host invocations wrote. A spawned
	// agent's copy is not reachable from here **by construction rather than by omission**: there is no
	// tid parameter on this method, and adding one would be public API.
	g, err := in.globalFor(&in.host, fmt.Sprintf("the export %q", name), uint64(idx))
	if err != nil {
		return Value{}, err
	}
	return g.value(), nil
}

// invokeIndex is Invoke past the name lookup: the boundary call to a function *index*.
//
// **Split out because an exported import makes the name and the index belong to different
// instances.** The name is the importer's, the body is the supplier's, and every check below —
// arity, parameter types, the frame ceiling — is a property of the *body*. So the delegation has
// to happen after the name resolves and before anything is checked, which is precisely this seam.
// `name` travels along for the error messages only: a host that asked for `"call"` should be told
// about `"call"`, not about whatever index it turned out to be two instances away.
// cmThread is the component-model Thread index this invocation runs as, carried from the component
// package and stored on the stack for `CanonCaller.CMThreadIndex` to read. Zero means none, which the
// reference's reserved index 0 makes unambiguous.
func (in *Instance) invokeIndex(idx uint32, name string, args []Value, cmThread uint32, mayNotLeave bool) (results []Value, err error) {
	// **A closed instance runs no guest code, and after [ADR 0071] the refusal has to be here rather than
	// at the host-call boundary.** `beginHostCall` was the only site that knew, so a closed instance ran the
	// guest until it happened to reach a host import and refused there — correct for the module that has
	// one, silent for every module that does not. Row 4 makes the difference visible: `Close` marks
	// `in.host` terminal like any other thread, so without this the same call is ended at the frame loop's
	// poll (`runFrame`; `enterFrame`'s until ADR 0162's F3) and reported as `ErrTerminated` — a *termination* claimed for a call that never started.
	// `TestAClosedInstanceBeginsNoHostCallAndSpawnsNoThread` is what says which of the two an embedder is
	// owed, and it asks for `ErrClosed`.
	//
	// **Before `enterGuest`, so there is no crossing to unwind**, and at the top of `invokeIndex` rather
	// than in `Invoke` so the delegating hop is covered too: a re-export chain calls
	// `ext.owner.invokeIndex`, and both instances have to be open for the call to mean anything.
	//
	// A `Close` that lands after this check is the other right answer — see `world.isClosed`.
	if in.world.isClosed() {
		return nil, fmt.Errorf("%w: %q was not called (contract §5 H-3)", ErrClosed, name)
	}
	// §4 B-MM-1. Here rather than in `Invoke` because this is the enclosing function of the
	// `stack` literal below, so the structural control's parsed population covers it; the
	// delegation to a supplier's `invokeIndex` therefore crosses once per hop in a re-export
	// chain, which is granularity and not double-counting (`boundary.go`, decision 0052, #516).
	enterGuest()
	// **The unwinding path's caller uncount rides this `defer` rather than adding a second one**, which
	// is the whole shape of [ADR 0070][0070]: a second `defer` here is 0067's measured cliff, and the
	// straight-line pair below stays straight-line. `running` is non-nil across exactly `in.run`, so
	// none of the early returns between here and there can reach the repair — on every one of them no
	// caller has been counted, and an unconditional uncount would take `callers` to -1.
	//
	// `&in.host` is the thread `st.t` takes below, named directly because this `defer` has to be
	// established *before* the stack literal exists: the delegation return and the two error returns in
	// between all need `leaveGuest`. `TestEveryStackCreationSiteCarriesAThread` is what keeps the two
	// namings from drifting apart, since it pins the literal's `t:` field.
	//
	// **It now also carries #12's `recover`**, which is [ADR 0071]'s row 4 arriving on the embedder's own
	// thread: `Instance.Close` marks *every* live thread terminal, `in.host` included, so an `Invoke` in
	// flight when a `Close` lands is ended at its next safepoint like any other. Without the conversion the
	// sentinel would escape into the embedder's frame as a panic from a method that returns an error.
	//
	// The order inside is `runEntry`'s, for `runEntry`'s reason: the marks are repaired before anything is
	// decided about `r`, and anything that is not the sentinel is re-panicked — converting a foreign panic
	// here would make this boundary promise what [ADR 0070] declined to promise.
	//
	// [0070]: ../../docs/decisions/0070-an-embedder-panic-is-repaired-inside-the-defers-that-already-exist.md
	// [ADR 0071]: ../../docs/decisions/0071-t-5-is-live-only-membership-a-bounded-status-record-a-fault-in-two-channels-and-a-sentinel-panic-for-the-terminal-unwind.md
	//
	// **The flag is the running stack, not a bool** (ADR 0165 (f)): `leaveCall` takes the stack off the thread's
	// list, so the uncount needs it, and the one `defer` stays open-coded.
	var running *stack
	defer func() {
		r := recover()
		if running != nil {
			in.host.leaveCall(running)
		}
		leaveGuest()
		if r == nil {
			return
		}
		if _, ok := r.(threadTerminated); !ok {
			panic(r)
		}
		// **[ADR 0090][0090]: when the GUEST requested the teardown, this returns the recorded first cause
		// instead of the sentence below** — which would otherwise say *"ended at a safepoint after
		// `Close`"* about an instance nobody called `Close` on. That is false in its load-bearing word,
		// and it is the error **every embedder** sees, not just the WASI runner: putting the repair in
		// `runModule` would have bought one true message with a false one for everyone else.
		//
		// Returning `world.fault` here is also what lets the runner keep its existing
		// `errors.As(err, &ee)` and gain no special case at all — the cause carries the `exitError` or
		// the trap through `world.fault`'s two `%w` verbs.
		//
		// [0090]: ../../docs/decisions/0090-proc-exit-is-instance-scoped-and-its-teardown-is-a-request-routed-into-the-shutdown-mechanism-that-already-exists.md
		if cause := in.world.guestExitCause(); cause != nil {
			results, err = nil, cause
			return
		}
		results, err = nil, fmt.Errorf("%w: %s ended at a safepoint after `Close`, so %q did not "+
			"complete (contract §2 T-5.4)", ErrTerminated, &in.host, name)
	}()

	fn, ok := in.mod.DefinedFunc(idx)
	if !ok {
		// **An exported *import*, which is a name this module passes through** — `Mt` in
		// `linking.wast` exports `call` and re-exports imports beside it, and a script may
		// invoke either. Resolved by delegating to the supplier's own boundary rather than by
		// building a frame here: the callee's parameter checks, its frame ceiling, and its
		// result ordering are all the supplier instance's, and a second copy of that logic on
		// this path is a second place for it to be wrong.
		//
		// The recursion terminates for `resolveCall`'s reason: a supplier is instantiated
		// before its importer, so a re-export chain cannot cycle. (It cited `callImport`, which
		// 0026's resolution/entry split replaced — same argument, new home.)
		ext, ierr := in.importedFunc(idx)
		if ierr != nil {
			return nil, ierr
		}
		if ext.host != nil {
			// **An embedder invoking its own host function through the engine is refused, and this is
			// the one of [ADR 0069][0069]'s five resolved-callee sites where refusing is a choice
			// rather than a necessity.** The guest-side sites must dispatch (a `call` to a host import
			// is the whole feature) and two must refuse for want of an identity or a body; this one
			// *could* dispatch — the arguments are already `[]Value` and the results come back as
			// `[]Value`, so no conversion is even needed.
			//
			// It refuses because the round trip buys the caller nothing and costs the engine a
			// question it has no good answer to: `Caller.Thread` would name `in.host`, a thread that
			// is not the caller's, and the boundary counters would record a guest entry and exit for
			// a call that ran no guest code. An embedder that wants to call its own function calls
			// it. Named as a limit rather than silently dispatched, per `tableFor`'s rule — nothing
			// is wrong with the module, so the refusal names the engine.
			//
			// [0069]: ../../docs/decisions/0069-a-host-function-is-a-caller-and-a-value-slice-a-host-call-marks-its-thread-blocked-and-shutdown-is-its-own-terminal-method.md
			return nil, fmt.Errorf("%w: %q re-exports a host function, which this boundary does not "+
				"call back out to (decision 0069; call it directly)", ErrUnsupportedOp, name)
		}
		// The Thread index travels with the delegation: a re-exported import runs as the same
		// component-model Thread as the call that reached it.
		return ext.owner.invokeIndex(ext.fnIdx, name, args, cmThread, mayNotLeave)
	}
	ft, err := in.funcType(fn)
	if err != nil {
		return nil, err
	}
	if len(args) != len(ft.Params) {
		return nil, fmt.Errorf("interp: %q takes %d arguments, got %d", name, len(ft.Params), len(args))
	}
	// The frame's locals: parameters first, then the declared locals zeroed. `newFrame`
	// (value.go) allocates the parallel reference array lazily, per its own doc comment.
	//
	// **This is where the flat local vector is paid for, and where it is bounded** (#138). The
	// decoder retains the wire form — `(count, valtype)` runs — so `len(fn.Locals)` counts
	// *groups* and the flat total comes from `TotalLocals`. Getting that wrong is a live
	// hazard rather than a hypothetical: `len` compiles, is off by the compression ratio, and
	// would size the frame for three groups where a body declares a million locals.
	//
	// The bound is this engine's, not the spec's. A body declaring 0xFFFFFFFE locals is a
	// well-formed module the reference runs, and eight bytes a slot makes its frame 32 GiB —
	// so the refusal is ErrUnsupported (an engine limit this phase has), never
	// ErrNotValidated (which would blame the module) and never a trap (which would claim a
	// spec outcome the spec does not give). The ceiling is deliberately generous: it exists to
	// stop an allocation no host can serve, not to express a policy about reasonable
	// functions.
	total := fn.TotalLocals() + uint64(len(ft.Params))
	if total > maxFrameLocals {
		return nil, fmt.Errorf("%w: %q declares %d locals, and this engine's frame ceiling is %d",
			ErrUnsupported, name, total, maxFrameLocals)
	}
	locals := newFrame(total, ft.Params, fn)
	for i, p := range ft.Params {
		if p.IsRef() {
			// **A reference argument is checked by *subtyping*, not by type identity, and that is a
			// transcription rather than a leniency.** `eval.ml:1159-1169`'s `invoke` is
			//
			//	if not (List.for_all2 (fun v -> Match.match_valtype [] (type_of_value v)) vs ts1) then
			//	  Crash.error at "wrong types of arguments";
			//
			// so the reference compares the argument's **dynamic** type against the parameter's
			// declared one through the same `Match` relation `ref.test` evaluates — which this engine
			// has, in `typeOfRef`/`matchRefType`, and was not consulting here.
			//
			// Identity was wrong in two measured directions, both of them refusals of programs the
			// reference runs:
			//
			//   - **A null.** `type_of_value NullRef` is `(Null, BotHT)` (`value.ml:112`) and
			//     `matchHeapType`'s arm 11 makes bottom a subtype of everything, so one null value
			//     serves every nullable reference parameter — grave #266's law (there is exactly one
			//     heaptype-free null) reaching the host boundary. `extern.wast:43` is the vector:
			//     `(assert_return (invoke "externalize" (ref.null any)) (ref.null extern))` passes a
			//     null the harness spells at one type into a parameter declared at another, and the
			//     identity check reported *`"externalize" parameter 0 is (ref null any), got
			//     externref`* — an engine refusing a value on the strength of a distinction the
			//     reference does not have.
			//   - **A non-null reference under an abstract parameter.** A host reference's dynamic
			//     type is `(ref any)` (`script.ml:80`) and `extern.wast:42` hands one to an `anyref`
			//     parameter; `matchNull` admits the non-nullable under the nullable, so the reference
			//     accepts it and identity never could.
			//
			// It does not *loosen* anything the corpus relies on: an externref against a `funcref`
			// parameter still fails (`extern` and `func` are disjoint hierarchies, `matchHeapType`
			// arm 12), and a non-nullable parameter still refuses a null (`matchNull`, which is the
			// whole content of `ref.test (ref $t)` answering 0 on one).
			if !args[i].Type.IsRef() {
				return nil, fmt.Errorf("interp: %q parameter %d is %s, got %s", name, i, p, args[i].Type)
			}
			// **The conversion refuses what it cannot carry, keyed on the argument's own payload
			// kind** — [decision 0079][0079], and `Value.toRef` holds the kinds and the two
			// registers. What stood here was `if p == binary.FuncRef && !args[i].Null`, which read
			// the *parameter*: `binary.FuncRef` is the nullable abstract spelling alone, so a
			// `(ref func)` parameter let a fabricated funcref through to be resolved against this
			// instance's own index space, and an `externref` argument at a `funcref` parameter was
			// told it "is a non-null funcref" when it is not one. The externref case now reaches
			// `matchRefType` below, which had the right answer all along.
			//
			// [0079]: ../../docs/decisions/0079-the-boundary-refuses-a-reference-argument-by-its-own-payload-kind-rather-than-by-the-parameters-spelling-and-the-register-splits-on-whether-a-widening-could-lift-it.md
			r, rerr := args[i].toRef(fmt.Sprintf("parameter %d of %q", i, name))
			if rerr != nil {
				return nil, rerr
			}
			got, terr := typeOfRef(r, fmt.Sprintf("%q parameter %d", name, i))
			if terr != nil {
				return nil, terr
			}
			if !matchRefType(got, castTarget(p, in.mod)) {
				return nil, fmt.Errorf("interp: %q parameter %d is %s, got %s", name, i, p, got)
			}
			locals.refs[i] = r
			continue
		}
		if args[i].Type != p {
			return nil, fmt.Errorf("interp: %q parameter %d is %s, got %s", name, i, p, args[i].Type)
		}
		if p == binary.V128 {
			// decision 0024: a v128 parameter's high half crosses through Value.Hi, never
			// through Bits alone — Bits/Hi is this boundary's own hi/lo pair, mirroring
			// frame.num/numHi.
			locals.numHi[i] = args[i].Hi
		}
		locals.num[i] = args[i].Bits
	}

	st := &stack{
		// Sized from the body rather than grown from empty, so that the common case costs
		// exactly one allocation per call. Not a correctness property — append would be
		// correct — but 0002 chose this form on a measurement, and paying an amortized
		// regrow per call in the hot loop would spend what the measurement bought.
		//
		// **This used to claim the bound was *sufficient*, on the ground that "an
		// instruction pushes at most one numeric slot". Decision 0024 made that false and
		// nothing updated the sentence** — a v128 push occupies two slots, so a body dense
		// in v128 producers can exceed `len(fn.Body)` and regrow. Found sweeping for grave
		// #242's shape, which is the same false premise (one value, one slot) in prose
		// rather than in arithmetic; recorded rather than silently corrected because the
		// two are the same defect and one of them cost 23 vectors.
		//
		// Left at `len(fn.Body)` deliberately: it is still a good *estimate*, the regrow is
		// amortized and correct, and re-tightening it (to a scan for v128 producers, or a
		// flat factor) is a claim about allocation counts that belongs to `make bench` and
		// benchstat, not to a grave's sweep. Stated, not fixed, and not asserted as a
		// number nobody ran.
		//
		// The operands are the stack's fiber's since ADR 0162's F4 (#1524), and this is the fiber the stack starts
		// with (`TestEveryFiberIsMadeInsideItsOwner`).
		fiber: fiber{num: make([]uint64, 0, len(fn.Body))},

		// Propagation site 3 of 4 (decision 0050). A boundary `Invoke` runs on the host's thread, as
		// do the other two sites that hand over `&in.host`. The fourth is `runEntry`, T-1's spawn
		// ([ADR 0068][0068]), and it is the one site that does *not* pass `&in.host`, because a
		// spawned thread runs on its own — which is why `TestEveryStackCreationSiteCarriesAThread`
		// partitions the sites on that distinction and derives its domain rather than listing them.
		t: &in.host,

		// The component-model Thread index this invocation runs as, carried in rather than allocated
		// here: `interp` owns no Thread table. Zero for every caller that has no Thread, which the
		// reference's reserved index 0 makes an unambiguous "none".
		cmThreadIdx: cmThread,
	}
	// The root's label array, record and frame struct are one allocation, taken here rather than at the push, so
	// `run`'s push takes `nextRec`'s fast path and its `roomForLabels` finds room (`rootBlock`, ADR 0162). Until
	// F3 the fast path was `enterFrame`'s, and the slow one reached the root frame's `runFrame` through three Go
	// frames at a stack offset of its own (#1521).
	root := st.takeRoot()
	// And the frame's struct is moved into the block, so the root record's pointer to it is a pointer into the
	// heap with its stack rather than a reason for `locals` to escape.
	root.frame = *locals
	if mayNotLeave {
		st.mayNotLeave = 1 // a lift's realloc, entered through InvokeMayNotLeave (#990)
	}
	numResults, refResults := countByArray(ft.Results)
	// §3 SP-2's denominator, decision 0067 and the repair for #592: `Stop` asks whether *every* caller
	// on this thread is suspended, and this pair is what tells it how many there are.
	//
	// **Here and not at the top of the function, which is the load-bearing part of the placement.** The
	// delegation above returns `ext.owner.invokeIndex(...)`, so exactly one `in.run` executes per
	// re-export chain while every instance in the chain has its own `thread`. Counting on entry would
	// leave a delegating instance's thread with a caller counted and no guest code running on it — an
	// unsatisfiable `blocked == callers` for a thread that will never poll and never arrive, so every
	// `Stop` on that instance would wait out its whole deadline. Wrapping `in.run` counts exactly the
	// thread the guest code runs on.
	//
	// **A plain call rather than a `defer`, and the draft that used `defer` paid 25–29 ns/call for it** —
	// two independent measurements that do not quite agree, both in 0067's table. The
	// reasoning for `defer` was that every error return below is a caller that has stopped executing —
	// true, and it is exactly why the plain call covers them: all of them are *after* `in.run` returns, so
	// uncounting here is not merely equivalent but tighter, dropping `callers` when guest execution ends
	// instead of when result marshalling does. What `defer` additionally bought was uncounting after a
	// panic, which this function's existing `defer` now does — see it above, and note that the clause this
	// sentence used to carry (*"there is no `recover` on any non-test path in this package"*) became false
	// in the commit that added one: [ADR 0071]'s terminal safepoint is recovered in that `defer` and in
	// `runEntry`'s. It is stated here rather than only there because it was this paragraph's premise.
	//
	// That cost is a compiler cliff and not one defer's: `invokeIndex`'s `defer leaveGuest()` is
	// *open-coded*, a second defer took the function off that path, and `-gcflags=-S` shows four
	// `runtime.deferprocStack` calls where base has none — so the second defer converted the first one
	// too. Measured, attributed, and recorded here because the next person to add a `defer` to this
	// function will pay the same cliff and nothing else in the tree says so (decision 0067).
	//
	// **What `defer` additionally bought is now bought without one** (ADR 0070): the panic case is
	// repaired by the flag in this function's existing `defer` above. An *embedder* panic is not an engine
	// bug and is recoverable above `Invoke`, which is #650 — and a *terminal safepoint* is neither, which
	// is #12: [ADR 0071]'s sentinel is the one panic this boundary converts rather than re-throws.
	st.t.enterCall(st, false)
	running = st
	// The compiler tier's call arm (ADR 0203): a compiled module's call runs its machine code inside the
	// same caller marks and the same `defer`, so Close, Stop and a fault are this function's as before.
	// In a default build tierCall reports false and the arm is the interpreter's alone.
	if out, ok, terr := in.tierCall(idx, ft, args, st); ok {
		running = nil
		st.t.leaveCall(st)
		return out, terr
	}
	runErr := in.run(fn, &root.frame, st, numResults, refResults)
	running = nil
	st.t.leaveCall(st)
	if runErr != nil {
		return nil, runErr
	}
	if len(st.num) != numResults {
		// #9's arity check, arriving late. Stated as the layering debt it is rather than
		// dressed as `type mismatch`.
		return nil, fmt.Errorf("%w: %q declares %d numeric results and left %d values on the stack",
			ErrEngineInvariant, name, numResults, len(st.num))
	}
	if len(st.refs) != refResults {
		return nil, fmt.Errorf("%w: %q declares %d reference results and left %d references on the stack",
			ErrEngineInvariant, name, refResults, len(st.refs))
	}
	out := make([]Value, len(ft.Results))
	for i := len(out) - 1; i >= 0; i-- {
		t := ft.Results[i]
		if t.IsRef() {
			out[i] = fromRef(st.popRef(), t)
			continue
		}
		if t == binary.V128 {
			hi, lo := st.popV128()
			out[i] = Value{Type: t, Bits: lo, Hi: hi}
			continue
		}
		out[i] = Value{Type: t, Bits: st.popNum()}
	}
	return out, nil
}

// exportedFunc resolves an export name to a function index.
func (in *Instance) exportedFunc(name string) (uint32, bool) {
	return in.exportedIndex(binary.ExternFunc, name)
}

// exportedGlobal resolves an export name to a global index, for Global (#323).
func (in *Instance) exportedGlobal(name string) (uint32, bool) {
	return in.exportedIndex(binary.ExternGlobal, name)
}

// exportedIndex resolves an export name to an index within one extern kind's index space.
//
// Linear over the export section, and deliberately not indexed: a map built per instance would
// be paid by every module and read by the handful the harness invokes. If a Go guest's export
// table ever becomes the hot path, the index belongs in Instance and is built once — which is
// the shape this comment exists to record rather than the thing to build now.
//
// **Parameterized on the kind rather than written twice**, which is graves #78/#105/#106's rule
// (`globalFor`, `memoryFor`) applied one layer out: `exportedGlobal` arrived as a copy of
// `exportedFunc` differing in one constant, and two functions that know how to turn a name into
// an index is exactly the pair those graves are about. The `e.Kind` test is not incidental —
// a module may export a function and a global under the *same* name, so dropping it would make
// the caller's kind depend on declaration order.
func (in *Instance) exportedIndex(kind binary.ExternKind, name string) (uint32, bool) {
	for _, e := range in.mod.Exports {
		if e.Kind == kind && e.Name == name {
			return e.Index, true
		}
	}
	return 0, false
}

// funcType resolves a function's declared type.
//
// The two failures here are #9's — a type index past the end of the type section, and a type
// index naming a struct or an array rather than a functype — and both are reported as the
// layering debt rather than as spec verdicts. The second is reachable today in the all-gates-on
// lane specifically, because `Module.Types` keeps struct and array slots so that GC type indices
// do not shift; a function declaring one of those slots is a module the validator rejects and
// the decoder accepts.
func (in *Instance) funcType(fn *binary.Func) (*binary.FuncType, error) {
	if int(fn.TypeIndex) >= len(in.mod.Types) {
		return nil, fmt.Errorf("%w: function declares type %d of %d",
			ErrEngineInvariant, fn.TypeIndex, len(in.mod.Types))
	}
	ct := &in.mod.Types[fn.TypeIndex]
	if ct.Kind != binary.CompFunc {
		return nil, fmt.Errorf("%w: function declares type %d, which is a %s",
			ErrEngineInvariant, fn.TypeIndex, ct.Kind)
	}
	return &ct.Func, nil
}
