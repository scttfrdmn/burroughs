// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strconv"
	"strings"
	"sync/atomic"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The internal value-carrying export call (gate:async 2a-ii, #864).
//
// # What this adds, and what already existed
//
// `canon.Value` is already ADR 0085's tagged union, and values already cross the IMPORT boundary — an
// `asyncLowerImpl` answers a guest through `onResolve(canon.Value)`. What was missing is the other
// direction: no way to pass values INTO a guest export or read values back out. `Instantiated.Call` takes
// a name and nothing else, and said so: *"Value-carrying exports are a later slice (run moves none)."*
//
// # Scope: the kinds the committed guest drives
//
// `u32` in, `u32` out, which is what `single/component.wasm`'s `compute: async func(x: u32) -> u32`
// needs. A kind outside that set **refuses by name** rather than being marshalled approximately — ADR
// 0085's guest-driven scope rule, where a kind arrives when a guest needs it.
//
// This is deliberately NOT a general marshalling surface. The codec that does the general case
// (`internal/component/canon`) is reached through memory and a realloc for anything compound; a `u32` is a
// single flat scalar in the Canonical ABI and needs neither, so the narrow path is also the honest one —
// it does not pretend to a generality it has not been measured at.
//
// # Public exposure is out of scope
//
// ADR 0085's consumer-triggered landing governs the PUBLIC type, and its amendment 1 draws the line at
// exposure. #858 adds `LoadComponent`/`*Component` and the boundary conversion; it cannot replace the
// shape, because the shape is `canon.Value` and that already is the union.

// CallValues invokes a component export with component values and returns its results.
//
// It is the value-carrying counterpart of [Instantiated.Call], which moves none. The refusal for an
// export whose signature carries an unmodelled kind is `Call`'s — `unmodeledInSig`, reached at the call
// rather than at load, because *the boundary is where the value moves* (ADR 0084). Reusing it rather than
// adding a second refusal is deliberate: two refusals for one condition drift apart, and the one nobody
// reads becomes the one that is wrong.
// CallValues is [Instantiated.CallValuesCtx] with no cancellation, which is what every test that is not
// *about* cancellation wants.
//
// **Two entry points rather than one, deliberately.** The usual rule here is one entry point with the
// optional thing as a nil argument — `invokeWith(nil)` over a second name. It does not apply: a context
// is not an argument a reader can ignore, and threading `context.Background()` through seventeen call
// sites whose subject is the lift loop would put ceremony in front of what each one is actually asserting.
// Both names have live callers, so neither is the dead wrapper that rule exists to prevent.
func (in *Instantiated) CallValues(name string, args ...canon.Value) ([]canon.Value, error) {
	return in.CallValuesCtx(context.Background(), name, args...)
}

// CallValuesCtx is CallValues carrying the call's context (#880, #858): cancelling it **requests the
// task's cancellation** rather than abandoning the call, so the guest runs its own cancellation path and
// the call returns `ErrCancelled` from a task that actually ended. It reaches the two places a lift task
// waits — the park and the entry semaphore.
func (in *Instantiated) CallValuesCtx(ctx context.Context, name string, args ...canon.Value) ([]canon.Value, error) {
	// The store lockdown (#1040): a call after a trap is refused before anything is resolved or run.
	if err := in.w.lock.locked(); err != nil {
		return nil, err
	}
	startedLocked := in.w.lock.trap() != nil
	ctx, end := in.w.lock.beginCall(ctx) // counted for the deadlock judgement (ADR 0178)
	res, callErr := in.callValues(ctx, name, args...)
	if callErr != nil {
		if hook := afterFailedCallReturns.Load(); hook != nil {
			(*hook)()
		}
	}
	end()
	if err := in.w.lock.finish(startedLocked, callErr); err != nil {
		// An exit is reported as an exit, not as the host trap the interpreter carried it in (#1265). After
		// `finish`, so the lock is set from the call's own error.
		return nil, reportExit(err)
	}
	return res, nil
}

// afterFailedCallReturns is a test seam, nil outside tests. CallValuesCtx calls it once a failed call's lift has
// returned, and so has released its run slot, before `finish` maps the failure. Grave #1786's witness holds that window
// open until a Thread the call readied has run in it. Atomic, because a goroutine left from an earlier test may read
// it.
var afterFailedCallReturns atomic.Pointer[func()]

// ExportParamTypes returns the codec types of a callable export's parameters, in order, so a caller can
// build the arguments [Instantiated.CallValues] takes: a compound value is constructed against its type.
// The component-model suite's lane is its caller (ADR 0172), whose arguments are written without types.
// A parameter whose kind the codec does not model is refused, as the call itself would refuse it.
func (in *Instantiated) ExportParamTypes(name string) ([]canon.Type, error) {
	fn, err := in.resolveValueExport(name)
	if err != nil {
		return nil, err
	}
	if fn.sig == nil {
		return nil, fmt.Errorf("%w: export %q has no resolved component signature", ErrUnsupportedForm, name)
	}
	out := make([]canon.Type, len(fn.sig.Params))
	for i, p := range fn.sig.Params {
		t, terr := canonTypeOf(p.Type)
		if terr != nil {
			return nil, fmt.Errorf("%w: export %q parameter %q: %w", ErrUnsupportedForm, name, p.Name, terr)
		}
		out[i] = t
	}
	return out, nil
}

// callValues is CallValuesCtx's body, outside the lockdown check.
func (in *Instantiated) callValues(ctx context.Context, name string, args ...canon.Value) ([]canon.Value, error) {
	fn, err := in.resolveValueExport(name)
	if err != nil {
		return nil, err
	}
	if fn.sig == nil {
		return nil, fmt.Errorf("%w: export %q has no resolved component signature, so its values cannot "+
			"be checked against it", ErrUnsupportedForm, name)
	}
	// **The refusal is the bridge's, where it was `unmodeledInSig`'s until #903.**
	//
	// Both answer "can the codec carry this signature", and this file already records why two refusals for
	// one condition are wrong — *"they drift apart, and the one nobody reads becomes the one that is
	// wrong."* So the export-call path asks the thing that actually builds the codec types, rather than a
	// predicate that agrees with it by inspection.
	//
	// It is also strictly better here, on the one case where the two disagree. `unmodeledValKind`'s default
	// arm counts a `VRef` **modeled** — true of a handle, which is an i32 whatever it references — and it
	// does not follow the reference. So an export whose parameter was a reference to a record passed the
	// old check without anything looking at what the reference named, and was refused further down by the
	// `VU32` guard, which reported the wrong reason. Lift signatures are resolved now, so the bridge sees
	// through the reference and names the record.
	//
	// `unmodeledInSig` is deliberately NOT retired: it is consulted at **instantiate** for every
	// implemented lower, so changing its verdict changes which components load. That is its own slice with
	// its own witness, and `TestTheBridgeAndTheUnmodeledPredicateAgree` pins the two together until then.
	//
	// The facts are the compFunc's, resolved on its first call (sigTypes, ADR 0144).
	facts := fn.sigTypes()
	// **A sync lift whose result is a stream or future runs** (ADR 0193): its end is lifted in the callee's slot with
	// the reference's traps, and dropped, and the call is declined after it. Every other unmodeled signature is
	// refused before the call, as before.
	//
	// NEUTER, run: refuse it here as before, and TestAHostCallOfAStreamOrFutureResultLiftsItsEnd's trapping rows
	// read this refusal.
	var resultEnd *hostResultEnd
	if facts.unmodeled {
		resultEnd = hostResultEndOf(fn)
		if resultEnd == nil {
			return nil, fmt.Errorf("%w: export %q carries %s, which this engine's Canonical ABI does not model",
				ErrUnsupportedForm, name, valKindName(facts.unmodeledKind))
		}
		ctx = withHostResultEnd(ctx, resultEnd)
	}
	// **An own in an async export's result is refused before the call** (ADR 0136). Its `task.return` moves the
	// own out of the guest's table into its caller's, and this caller has none (a host call has one, through
	// callReturning). Before ADR 0136 the lift had no arm for an own, so such a call ran the guest and trapped it
	// at its `task.return` — blaming the guest for the host's limit, and locking the store — and the public
	// `Component.Call` documents a resource handle as refused by name.
	//
	// NEUTER, run: drop this, and TestAnOwnResultIsRefusedWithoutAHostTable's `make` runs and its task.return traps.
	if fn.async && fn.sig.Result != nil && carriesOwn(*fn.sig.Result) {
		return nil, fmt.Errorf("%w: export %q returns an own, which a task.return moves to its caller's table; "+
			"this call has none to move it into (ADR 0136)", ErrUnsupportedForm, name)
	}

	// `pend` is the arguments whose bytes must land in guest memory. They are **not** lowered here: the
	// model lowers a lift's parameters inside the callee's task, on the entry the callee runs on, and
	// nothing holds that entry at this point (lowerargs.go has the argument). Empty for every signature
	// that carries only scalars, which is every committed guest but one.
	flat, pend, err := lowerFlatArgs(name, fn.sig, args)
	if err != nil {
		return nil, err
	}
	// **The resolution comes back as a return value, not from a field on `fn`** (#869). `fn` is shared by
	// every concurrent caller of this export, so reading a resolution off it handed two callers one slot —
	// a data race `-race` reported on the concurrent acceptance arm, which passed without it.
	resolved, err := fn.invokeWithPending(ctx, flat, pend, nil) // an embedder's call: no caller agent waits
	if err != nil {
		return nil, err
	}
	if resultEnd != nil {
		if !resultEnd.dropped.Load() {
			return nil, fmt.Errorf("component: export %q returned without its result's %s end being lifted (ADR 0193)",
				name, valKindName(resultEnd.end.kind))
		}
		return nil, fmt.Errorf("%w: export %q returns a %s end, which a host call cannot hold: the end was lifted, "+
			"with the reference's traps, and dropped (ADR 0193)", ErrUnsupportedForm, name, valKindName(resultEnd.end.kind))
	}
	return liftFlatResultAs(name, fn.sig, facts.result, facts.resultErr, resolved, ownsRefused(fn.res, fn.resAt))
}

// hostResultEnd is a host call's plan for its result's stream or future end (ADR 0193). `invokeSync` lifts the end
// in the callee's slot, after the core function returns, with def:lift_async_value's traps (`takeEndLocked`), and
// drops it, since a host call has no table to hold it in. `dropped` says the lift ran and passed.
type hostResultEnd struct {
	fn      *compFunc
	end     crossEnd
	claimed atomic.Bool
	dropped atomic.Bool
}

type hostResultEndKey struct{}

// hostResultEndOf is the plan for a host call of fn, or nil when fn's signature is not one ADR 0193 runs: a sync lift
// whose result is a top-level stream or future of a number element or none, and whose parameters the codec carries.
// An async (callback) lift is not: its `task.return` cannot lift the end, so running it would trap the guest for the
// host's limit, which is ADR 0136's reason for an own.
func hostResultEndOf(fn *compFunc) *hostResultEnd {
	sig := fn.sig
	if fn.async || fn.h == nil || sig == nil || sig.Result == nil ||
		(sig.Result.Kind != VStream && sig.Result.Kind != VFuture) {
		return nil
	}
	for _, p := range sig.Params {
		if _, bad := canonUnmodeled(p.Type); bad {
			return nil
		}
	}
	e, err := crossEndOf("result", *sig.Result, 0)
	if err != nil {
		return nil
	}
	return &hostResultEnd{fn: fn, end: e}
}

func withHostResultEnd(ctx context.Context, r *hostResultEnd) context.Context {
	return context.WithValue(ctx, hostResultEndKey{}, r)
}

// hostResultEndFor is the plan ctx carries for a call of f, claimed by its first entry, or nil.
func hostResultEndFor(ctx context.Context, f *compFunc) *hostResultEnd {
	r, ok := ctx.Value(hostResultEndKey{}).(*hostResultEnd)
	if !ok || r.fn != f || !r.claimed.CompareAndSwap(false, true) {
		return nil
	}
	return r
}

// liftAndDrop is def:lift_async_value of the end the core function returned, from the callee's table, and then a
// readable end's drop (def:End.drop): its writer is told, and the two ends are unlinked. Both run under the store's one
// async lock, which the writer's table shares (ADR 0187). A failed lift is the call's own trap.
func (r *hostResultEnd) liftAndDrop(f *compFunc, flat []interp.Value) error {
	if len(flat) != 1 {
		return &interp.Trap{Reason: fmt.Sprintf("a host call's %s result arrived as %d flat value(s), want 1",
			valKindName(r.end.kind), len(flat))}
	}
	f.h.mu.Lock()
	defer f.h.mu.Unlock()
	end, err := f.h.takeEndLocked("a host call's result", r.end, uint32(flat[0].Int32()))
	if err != nil {
		return err
	}
	switch e := end.(type) {
	case *readableStreamEnd:
		dropReadableStreamLocked(e)
	case *readableFutureEnd:
		dropReadableFutureLocked(e)
	}
	r.dropped.Store(true)
	return nil
}

// liftedOrFlat is the rule `liftResult` exists to state: **an eagerly-lifted value wins.**
//
// It was read at the only moment it was readable — inside `task.return`, before the guest resumed — so
// preferring the flat words would reintroduce exactly the staleness the eager lift removes. The flat
// words remain the answer where there was nothing to lift eagerly: a sync lift, which has no
// `task.return` at all.
func liftFlatResult(name string, sig *FuncType, res liftResult) ([]canon.Value, error) {
	var want canon.Type
	var werr error
	if res.lifted != nil && sig != nil && sig.Result != nil {
		want, werr = canonTypeOf(*sig.Result)
	}
	return liftFlatResultAs(name, sig, want, werr, res, nil)
}

// liftFlatResultAs is liftFlatResult with the declared result's codec type, and the error converting it, resolved by
// the caller: an export call's are its compFunc's, resolved once (sigTypes, ADR 0144). They are read only for a lifted
// value. `owns` lifts an own among flat words (liftFlatCoreResult).
func liftFlatResultAs(name string, sig *FuncType, want canon.Type, werr error, res liftResult,
	owns ownLift,
) ([]canon.Value, error) {
	if res.lifted != nil {
		// The declared result still has to agree with what arrived — a lifted value of the wrong type
		// would be the mis-typing this whole path exists to refuse, just sourced from the guest.
		if sig == nil || sig.Result == nil {
			return nil, fmt.Errorf("%w: export %q declares no result but its task.return lifted a %s",
				ErrUnsupportedForm, name, res.lifted.Type)
		}
		if werr != nil {
			return nil, fmt.Errorf("%w: export %q's declared result cannot be carried: %w",
				ErrUnsupportedForm, name, werr)
		}
		// **Structural, like the parameter check** — this was `Kind != want.Kind` until the same defect
		// was noticed in the same file in the other direction. It was written while the eager lift refused
		// every compound result, as a repair made before a wrong value could cross. The lift now has list,
		// record and variant arms (the last with #1320), so the compound results it was written for reach it,
		// and TestTaskReturnLiftsAVariantAsWasmtimeDoes's rows pass through it.
		//
		// That is the whole argument for doing it now: when the lift arm lands, a `list<string>` lifted
		// against a declared `list<u32>` is a real engine bug, and a check that compared kinds would pass
		// it through to an embedder as data. The cost of being early is one line; the cost of being late
		// is a plausible wrong value in the direction nobody is watching.
		if !canon.TypeEqual(res.lifted.Type, want) {
			return nil, fmt.Errorf("%w: export %q declares a %s result but its task.return lifted a %s",
				ErrUnsupportedForm, name, want, res.lifted.Type)
		}
		return []canon.Value{*res.lifted}, nil
	}
	return liftFlatCoreResult(name, sig, res.flat, owns)
}

// resolveValueExport finds the callable function an export name denotes.
//
// # Why the path form, and only the path form
//
// A WIT world that exports an INTERFACE exports an instance, not a function: the committed `single` guest
// exports `test:probe/ops@0.1.0`, and `compute` lives inside it. So a name has to be able to say which.
// The form is `interface#function` — the component model's own spelling, and the one the lift's core func
// already carries (`[async-lift]test:probe/ops@0.1.0#compute`).
//
// **A bare name is not resolved by searching the instances**, even though wasmtime's CLI does exactly that
// and it would have made the witness shorter. A search picks silently when two interfaces export the same
// function name, and *a first-match pick declines to ask*. If a convenience resolver is ever wanted it is
// a layer over this, which is the A-then-D shape ADR 0085 uses for its value constructors — the explicit
// total form first, never instead of.
func (in *Instantiated) resolveValueExport(name string) (*compFunc, error) {
	iface, fname, isPath := strings.Cut(name, "#")
	if !isPath {
		cd, ok := in.export.exports[name]
		if !ok {
			return nil, fmt.Errorf("%w: %q", ErrNoRun, name)
		}
		if cd.fn == nil {
			return nil, fmt.Errorf("%w: export %q is an instance, not a function; name the function as "+
				"%q#<function>", ErrUnsupportedForm, name, name)
		}
		return cd.fn, nil
	}
	cd, ok := in.export.exports[iface]
	if !ok {
		return nil, fmt.Errorf("%w: no export %q (from %q)", ErrNoRun, iface, name)
	}
	if cd.inst == nil {
		return nil, fmt.Errorf("%w: export %q is not an instance, so %q names nothing inside it",
			ErrUnsupportedForm, iface, name)
	}
	rd, ok := cd.inst.export(fname)
	if !ok {
		return nil, fmt.Errorf("%w: instance %q has no export %q", ErrNoRun, iface, fname)
	}
	if rd.fn == nil {
		return nil, fmt.Errorf("%w: %q is not a callable function", ErrUnsupportedForm, name)
	}
	return rd.fn, nil
}

// ValueExportNames returns every name `resolveValueExport` accepts, sorted.
//
// **It lives beside the resolver on purpose**: the two are one fact — which strings name a callable
// export — and a producer that drifts from its consumer is the defect this project keeps paying for.
// Anything this returns must resolve, which `TestExportsNamesEveryCallableAndNothingElse` checks by
// calling every name rather than by comparing two lists.
//
// The forms are the resolver's own, and nothing else is emitted:
//
//   - a top-level callable export, by its bare name;
//   - a function inside an exported instance, as `interface#function`.
//
// **An exported instance's own name is deliberately absent.** Naming one is refused by the resolver —
// *"export %q is an instance, not a function"* — so including it would hand a caller a string that
// cannot be called, which is the one thing a name list must not do.
//
// Sorted because a map's order is not a fact about the component, and an embedder printing this for a
// human should not see it shuffle between runs. A fresh slice each call, so a caller cannot mutate the
// engine's view by writing to the result.
func (in *Instantiated) ValueExportNames() []string {
	if in == nil || in.export == nil {
		return nil
	}
	out := make([]string, 0, len(in.export.exports))
	for name, cd := range in.export.exports {
		if cd.fn != nil {
			out = append(out, name)
		}
		if cd.inst != nil {
			for fname, rd := range cd.inst.exports {
				if rd.fn != nil {
					out = append(out, name+"#"+fname)
				}
			}
		}
	}
	sort.Strings(out)
	return out
}

// lowerFlatArgs lowers component values to the flat core args an export's lifted callee takes.
//
// Arity is checked against the SIGNATURE, not against the arguments: a call with the wrong count is a
// caller error that must be named, and lowering whatever arrived would hand the guest a short frame.
// A `string` parameter yields **two placeholder slots and a `pendingLower`**, because its bytes cannot be
// placed here: the model lowers a lift's parameters inside the callee's task, on the entry the callee then
// runs on (definitions.py:canon_lift.thread_func), and nothing holds that entry at this point. See `lowerargs.go`.
func lowerFlatArgs(name string, sig *FuncType, args []canon.Value) ([]interp.Value, []pendingLower, error) {
	return lowerFlatArgsWith(name, sig, args, nil)
}

// ownArg plans one top-level `own<R>` parameter (ADR 0136): it checks the value and returns the pending lowering
// that moves the handle into the callee's table on its entry, for the one flat slot it occupies.
type ownArg func(p NamedVal, v canon.Value, slot int) (pendingLower, error)

// lowerFlatArgsWith is lowerFlatArgs with a plan for each top-level `own<R>` parameter, which a host call of an
// export makes (ADR 0136). With own nil an own parameter is refused, as lowerOneArg refuses one.
func lowerFlatArgsWith(name string, sig *FuncType, args []canon.Value, own ownArg) ([]interp.Value, []pendingLower, error) {
	// **A caller's argument mistake carries no engine sentinel** (#1129), as core `Instance.Call`'s arity and type
	// checks carry none. It is not a feature this engine lacks, so it is not `ErrUnsupportedForm`. That sentinel
	// made it read as one, *"feature not implemented in this phase … unsupported instantiation form"*, and mapped
	// it to `ErrUnsupported` (CLI exit 5), so a caller branching on that sentinel took its own mistake for a
	// missing feature.
	if len(args) != len(sig.Params) {
		return nil, nil, fmt.Errorf("component: export %q takes %d parameter(s), got %d",
			name, len(sig.Params), len(args))
	}
	flat := make([]interp.Value, 0, len(args))
	var pend []pendingLower
	for i, p := range sig.Params {
		// **A top-level own is the host's handle, moved on the callee's entry** (ADR 0136). Its type is checked by
		// the plan against the host resource the declared own names, not structurally below: a declared own's RT
		// is the callee's own type index (canonTypeOf), which the host has no way to spell.
		if p.Type.Kind == VOwn && own != nil {
			pl, err := own(p, args[i], len(flat))
			if err != nil {
				return nil, nil, err
			}
			flat = append(flat, interp.I32(0))
			pend = append(pend, pl)
			continue
		}
		// **The value's whole type must equal the declared type, structurally** — checked here, for every
		// parameter, before any arm looks at the kind.
		//
		// Comparing kinds was a correctness hole and not a shortcut: `Kind` says `list` for both
		// `list<u32>` and `list<string>`, so a `list<string>` passed where a `list<u32>` was declared got
		// through, and the lowering then wrote strings at the **value's** element stride into a buffer the
		// guest reads as 4-byte integers. A plausible wrong value, not an error. (Caught by the chair on
		// the #924 review; it is ADR 0097's first change, one layer below where that change was written.)
		//
		// `canon.TypeEqual` is the one structural comparison, shared with the public constructors'
		// element check, so the two cannot drift about what "the same type" means. `canon.Type.String`
		// is the matching structural **rendering**, and the pair belongs together: comparing kinds is
		// the defect, and reporting kinds is how the defect hides. Both now live beside the type they
		// are about, so the `%s` verbs below name `list<u32>` rather than `list` with no help from here.
		want, berr := canonTypeOf(p.Type)
		if berr != nil {
			return nil, nil, fmt.Errorf("%w: export %q parameter %q: %w",
				ErrUnsupportedForm, name, p.Name, berr)
		}
		if !canon.TypeEqual(args[i].Type, want) {
			return nil, nil, fmt.Errorf("component: export %q parameter %q is declared %s but the value given "+
				"is %s; the types must match structurally, so a list of the wrong element type is refused "+
				"here rather than written at the wrong stride (a caller error, as above; #1129)",
				name, p.Name, want, args[i].Type)
		}
		// The lowering is one recursive walk, because **a record's flat form is the concatenation of
		// its fields'** (CanonicalABI.md `lower_flat_record`). So a record of scalars is words, a
		// record with a string field is words plus a deferred allocation, and a nested record is
		// neither special nor a second arm — which is why the record parameter arrived here as a
		// refactor rather than as a fourth `if`.
		if err := lowerOneArg(name, p.Name, args[i], &flat, &pend); err != nil {
			return nil, nil, err
		}
	}
	// **Past MAX_FLAT_PARAMS flat values the list crosses as one pointer** (#1701): def:canon_lift lowers its
	// arguments with `lower_flat_values(…, MAX_FLAT_PARAMS, …)`, whose spilled arm stores the list as a tuple through
	// the callee's realloc and hands the callee the tuple's pointer, so its core function takes one i32. The walk
	// above has checked every value and counted the words, so the count is def:flatten_types' own. Its words are
	// discarded, and the tuple is stored on the callee's entry, as a string argument is. A moved own is refused by
	// name, since the store would write the host's index without moving the handle.
	//
	// NEUTER, run: never spill, and every callee of seventeen fails the core arity, *"takes 1 arguments, got 17"*:
	// async/cross-abi-calls.wast:489 and :493, values/alignment.wast:82, and four rows of
	// TestACrossComponentCallPastSixteenFlatParametersLowersThemIntoTheCallee, the host calls among them, and
	// values/post-return.wast:309 reads 0. An async callee's arity failure is no trap, and since ADR 0186 it locks the
	// store, so :495 and the witness's call-async17-a end with the lock. Before it, they passed and read 0 (#1717).
	if len(flat) > maxFlatParams {
		elems := make([]canon.Type, len(args))
		fields := make(map[string]canon.Value, len(args))
		for i := range args {
			elems[i] = args[i].Type
			fields[strconv.Itoa(i)] = args[i]
		}
		for _, p := range pend {
			if p.own != nil {
				return nil, nil, fmt.Errorf("%w: export %q: an own parameter in a list past MAX_FLAT_PARAMS "+
					"(%d flat values) is not carried: the spilled store would write the handle without moving it",
					ErrUnsupportedForm, name, len(flat))
			}
		}
		tuple, err := canon.Record(canon.TupleType(elems...), fields)
		if err != nil {
			return nil, nil, fmt.Errorf("%w: export %q: its %d parameters as a spilled tuple: %w",
				ErrUnsupportedForm, name, len(args), err)
		}
		return []interp.Value{interp.I32(0)}, []pendingLower{{param: "(spilled parameters)", val: tuple, spill: true}}, nil
	}
	return flat, pend, nil
}

// lowerOneArg appends one value's flat words to `flat`, and a `pendingLower` for each piece of it whose
// bytes must land in guest memory.
//
// # Why this recurses rather than switching per parameter
//
// It was a flat `if string || list { … } else if u32 { … }` over the parameter's own kind. A record
// broke that shape rather than extending it: a record's flat form is its fields' flat forms
// concatenated, so a `record { name: string, n: u32 }` is three words of which the first two are a
// deferred `(ptr, len)` pair and the third is a scalar. Handling that with a per-parameter switch means
// the record arm reimplements the string arm, which is how a codec grows two of itself.
//
// **Each memory-resident piece gets its own `pendingLower`**, with its own pair of slot indices into
// `flat`. The existing machinery already supported this — `pendingLower` carries slot *indices* rather
// than pointers precisely so `flat` can keep growing underneath it — so a record's string field needed
// no new mechanism, only the walk.
//
// The declared type is **not** passed down: the structural comparison in the caller already established
// that this value's type equals the declared one, which is strictly stronger than anything a per-field
// kind check could assert, so the value's own type is the authority from here on.
func lowerOneArg(export, param string, v canon.Value, flat *[]interp.Value, pend *[]pendingLower) error {
	switch v.Type.Kind {
	case canon.KindU32:
		// The accessor's boolean is **unreachable** given the caller's structural comparison. Checked
		// anyway: the accessor is the authority on whether the kind and the payload agree, and trusting
		// the type tag alone is the mis-read `U32`'s own doc comment exists to prevent.
		u, ok := v.U32()
		if !ok {
			return fmt.Errorf("%w: export %q parameter %q is declared u32 and its type says so, but the "+
				"value did not read as one", ErrUnsupportedForm, export, param)
		}
		// A u32 is one flat i32: the low 32 bits, carried as two's complement. No memory, no realloc.
		*flat = append(*flat, interp.I32(int32(u)))
		return nil

	case canon.KindString, canon.KindList:
		// **Both flatten to `(i32 ptr, i32 len)` and both need guest memory**, so they take one arm:
		// reserve two placeholder slots and defer the lowering to the entry where the codec can run
		// against the guest's realloc. The placeholders are a null pointer and a zero length on
		// purpose — a lowering that forgot to patch them traps in any guest that reads the value,
		// rather than silently passing an empty one.
		ptrSlot, lenSlot := len(*flat), len(*flat)+1
		*flat = append(*flat, interp.I32(0), interp.I32(0))
		*pend = append(*pend, pendingLower{param: param, val: v, ptrSlot: ptrSlot, lenSlot: lenSlot})
		return nil

	case canon.KindRecord:
		// `lower_flat_record` is the fields' flat lowerings concatenated, in **declared** order — no
		// discriminant and no join, unlike a variant. The field order is the layout, and it comes from
		// the type's own field list; `canon.Record` already matched the caller's values to it by label,
		// so from here the order is positional and no name is looked up.
		fields, ok := v.Record()
		if !ok {
			return fmt.Errorf("%w: export %q parameter %q is tagged record but does not read as one",
				ErrUnsupportedForm, export, param)
		}
		for i, fv := range fields {
			// The parameter name is qualified per field, so a refusal three levels into a nested record
			// says which field rather than just which parameter.
			if err := lowerOneArg(export, param+"."+v.Type.Fields[i].Name, fv, flat, pend); err != nil {
				return err
			}
		}
		return nil

	case canon.KindBool, canon.KindU8, canon.KindU16, canon.KindU64, canon.KindS8, canon.KindS16,
		canon.KindS32, canon.KindS64, canon.KindF32, canon.KindF64, canon.KindChar, canon.KindFlags:
		// **Every other one-word kind, through the codec's one scalar flat lower** (ADR 0174), which the model
		// heap's `lowerFlat` runs too, so the differential against `definitions.py` verifies these conversions.
		w, err := canon.LowerFlatScalar(v)
		if err != nil {
			return fmt.Errorf("%w: export %q parameter %q: %w", ErrUnsupportedForm, export, param, err)
		}
		*flat = append(*flat, coreWord(w))
		return nil

	case canon.KindVariant, canon.KindEnum, canon.KindOption:
		// **`lower_flat_variant`'s framing is the codec's** (ADR 0174); the payload is lowered by this walk. So a
		// payload's string or list is deferred to the callee's task as a top-level one is (ADR 0098), and its
		// pending slots are shifted past the case index to where the framing places the payload's words.
		base := len(*flat) + 1
		words, err := canon.LowerFlatVariant(v, func(pv canon.Value) ([]canon.FlatWord, error) {
			var sub []interp.Value
			var subPend []pendingLower
			if err := lowerOneArg(export, param, pv, &sub, &subPend); err != nil {
				return nil, err
			}
			for _, p := range subPend {
				p.ptrSlot += base
				p.lenSlot += base
				*pend = append(*pend, p)
			}
			ws := make([]canon.FlatWord, len(sub))
			for i, s := range sub {
				ws[i] = canon.FlatWord{Kind: coreKindName(s.Type), Bits: s.Bits}
			}
			return ws, nil
		})
		if err != nil {
			if errors.Is(err, ErrUnsupportedForm) {
				return err
			}
			return fmt.Errorf("%w: export %q parameter %q: %w", ErrUnsupportedForm, export, param, err)
		}
		for _, w := range words {
			*flat = append(*flat, coreWord(w))
		}
		return nil

	default:
		return fmt.Errorf("%w: export %q parameter %q is %s; this engine lowers the scalars, char, flags, "+
			"string, list, record, enum, option, result and variant arguments", ErrUnsupportedForm, export, param,
			v.Type)
	}
}

// coreWord is a codec flat word as the interpreter's core value, typed by its core type.
func coreWord(w canon.FlatWord) interp.Value {
	switch w.Kind {
	case "i64":
		return interp.Value{Type: bin.I64, Bits: w.Bits}
	case "f32":
		return interp.Value{Type: bin.F32, Bits: w.Bits}
	case "f64":
		return interp.Value{Type: bin.F64, Bits: w.Bits}
	default:
		return interp.Value{Type: bin.I32, Bits: w.Bits & 0xffffffff}
	}
}

// coreKindName is a core value type's name as the codec's flat words spell it.
func coreKindName(t bin.ValType) string {
	switch t {
	case bin.I64:
		return "i64"
	case bin.F32:
		return "f32"
	case bin.F64:
		return "f64"
	default:
		return "i32"
	}
}

// liftFlatCoreResult lifts an export's flat core result back to a component value.
//
// **This is the path for a result that was NOT lifted eagerly** — a sync lift's own returns. It was the
// only path until #903, and its doc comment said `res` "is what task.return lowered — the async lift
// captures it on the task, so the result is already in hand by the time the loop exits." That was true
// of a `u32`, whose value *is* its flat word, and it is the precise sentence that hid the defect: for
// anything whose payload lives in guest memory, "already in hand" was false. The words were in hand; the
// bytes they pointed at were the guest's to overwrite.
//
// `owns` is the own lift for a one-word own result: an embedder's call passes ownsRefused, which traps a handle the
// model's lift would trap and refuses the rest by name (#1763). nil refuses every own by name.
func liftFlatCoreResult(name string, sig *FuncType, res []interp.Value, owns ownLift) ([]canon.Value, error) {
	if sig.Result == nil {
		if len(res) != 0 {
			return nil, fmt.Errorf("%w: export %q declares no result but the guest returned %d flat value(s)",
				ErrUnsupportedForm, name, len(res))
		}
		return nil, nil
	}
	// **A sync lift's one-word result of any kind is lifted below, since ADR 0174.** Until then one other than `u32`
	// was refused by name, and that refusal was what remained of a longer one.
	//
	// This said *"A SYNC lift carries `u32` only, and the reason is `post-return` rather than the lift"*, and
	// named two missing things for a sync `string` result: it spills to a return pointer, and freeing the
	// guest's buffer needs the lift's `post-return`, which *"this engine neither captures … nor calls"*. **ADR
	// 0103 supplied both.** `invokeSync` lifts a result that spills past `def:MAX_FLAT_RESULTS` from the lift's
	// own memory, inside its run slot, and then runs `post-return` (#1058). Such a result arrives here as
	// `res.lifted` and is returned above. So this branch is reached only by a result that does NOT spill: one
	// flat word whose kind is not `u32` (a `bool`, a narrower or signed integer, a float, a `char`, an `enum`,
	// a handle). ADR 0174 gave this path that lift, through `liftFlatValue`.
	if sig.Result.Kind != VU32 {
		// **A result that spills and arrived unlifted is refused for the old reason, which still holds HERE.**
		// The public path cannot reach this, because `invokeSync` lifts a spilled result before returning. But
		// this helper is the flat-word path, and a spilled result's one flat word is a return POINTER.
		// Reading it as the value would be the plausible wrong answer this refusal has always existed to
		// prevent.
		if n, ok := flatWords(*sig.Result); !ok || n != 1 {
			return nil, fmt.Errorf("%w: export %q is a sync lift returning %s, which does not fit one flat "+
				"word: a result that spills returns a pointer, and this flat-word path would read the pointer "+
				"as the value. A spilled result is lifted from the lift's memory before post-return runs "+
				"(invokeSync, ADR 0103) and arrives lifted, not as flat words",
				ErrUnsupportedForm, name, valKindName(sig.Result.Kind))
		}
		// **Every other one-word result goes through `task.return`'s lift** (ADR 0174), `liftFlatValue`, which reaches
		// the codec's `LiftFlatScalar` and `LiftFlatVariant`. No heap is given, because one word has no memory to
		// read. A `char` outside the scalar range is a trap, as the model's is (def:convert_i32_to_char).
		if len(res) != 1 {
			return nil, fmt.Errorf("%w: export %q declares a one-word %s result but the guest returned %d flat "+
				"value(s)", ErrUnsupportedForm, name, valKindName(sig.Result.Kind), len(res))
		}
		ct, cerr := canonTypeOf(*sig.Result)
		if cerr != nil {
			return nil, fmt.Errorf("%w: export %q result: %w", ErrUnsupportedForm, name, cerr)
		}
		v, _, lerr := liftFlatValue(nil, fmt.Sprintf("export %q's result", name), ct, res, owns)
		if lerr != nil {
			return nil, lerr
		}
		return []canon.Value{v}, nil
	}
	// A declared result the guest never produced is a distinct failure from a wrong value, and is named as
	// one: the async lift leaves `result` empty when `task.return` was never reached.
	if len(res) != 1 {
		return nil, fmt.Errorf("%w: export %q declares a u32 result but the guest returned %d flat "+
			"value(s); one is expected", ErrUnsupportedForm, name, len(res))
	}
	return []canon.Value{canon.U32(uint32(res[0].Int32()))}, nil
}
