// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"errors"
	"fmt"
	"time"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// The declared error set. Each is a *classification* a caller can branch on with errors.Is; the
// wrapped error underneath carries which rule, which instruction, or which reason.
//
// Five sentinels for five different questions about a module, because a single `error` at this
// boundary would make the outcomes decision 0029 separates indistinguishable to the one consumer
// that has to act on them. The fifth arrived by that argument being made the hard way: see ErrGated
// and grave #301.
var (
	// ErrMalformed is a module the decoder could not read: this is not a wasm binary, or not one
	// this version of the format describes. The wrapped error is the decoder's own, whose
	// messages are the spec's expected strings (decision 0003).
	ErrMalformed = errors.New("burroughs: malformed module")

	// ErrInvalid is a well-formed module that breaks a typing rule. The wrapped error names the
	// rule — the validator's sentinels are the spec's own texts, so a caller can match on
	// "type mismatch" or "unknown local" without this package restating them.
	ErrInvalid = errors.New("burroughs: invalid module")

	// ErrDeclined is the third outcome: the validator has **no rule yet** for a construct the
	// module uses, so the module is neither accepted nor refused — it is not fully asked.
	//
	// **Not a failure, and collapsing it into either neighbour is a mixture error.** Reported as
	// invalid, it refuses working modules for the length of #9's campaign; reported as valid, it
	// claims a check that did not run. It is returned from Instantiate only under Config.Strict;
	// otherwise the module runs and the decline is available from Instance.Decline. Decision 0029
	// records the ruling, including why running a partly-unvalidated module is defensible in a Go
	// host specifically and what would change that answer.
	ErrDeclined = errors.New("burroughs: validator declined a construct")

	// ErrUnsupported is the engine reaching a feature it does not implement in this phase — an
	// instruction with no arm — and the channel Instance.Deferred travels. Distinct from ErrDeclined,
	// which is the *validator's* gap: this one is the interpreter's, it fires at the point of use
	// rather than at load, and the two drain by different work.
	//
	// **The "an import nothing supplied" case left this sentinel** (decision 0082): an unsupplied
	// import is now refused at load as ErrUnlinkable rather than deferred into a call-time
	// ErrUnsupported. What Deferred still carries is a *defined* entity's allocation shortfall, which
	// is an engine limit and stays here.
	ErrUnsupported = errors.New("burroughs: feature not implemented in this phase")

	// ErrGated is a well-formed module using a proposal whose gate is off in this build. The
	// wrapped error names the proposal — `memory64: feature gate disabled`.
	//
	// **The fifth sentinel exists because the fourth verdict does** (grave #301). The board scores
	// a vector for a gated proposal `gated` and never `unsupported`, because the two drain by
	// different work — a stamped flip versus engine capability — and the identical argument holds
	// at this boundary, one channel over. Reporting a gated module as ErrMalformed is worse still
	// and is what this arm was built for: `binary.ErrFeatureDisabled`'s own doc comment says it is
	// deliberately not a malformed-string because *the module is well-formed and the spec would
	// accept it*, and the first version of this boundary wrapped it in ErrMalformed anyway,
	// re-manufacturing at the public surface the malformedness the decoder had refused to
	// manufacture. 429 module forms across the corpus were told they were broken when the truth was
	// that this build has GC and memory64 switched off.
	//
	// It has no phase-scheduled death, which is what separates it from ErrDeclined: gates drain one
	// stamped flip at a time and §9 keeps admitting new proposals, so this classification is
	// permanent furniture rather than a carve-out.
	ErrGated = errors.New("burroughs: proposal gate is off in this build")

	// ErrCancelled is a [Component.Call] whose context was cancelled: the engine delivered the
	// component model's cancelled event to the task, the guest ran its own cancellation path, and the
	// task resolved without a result.
	//
	// **It is one sentinel for two ABI statuses**, and that mapping is not this file's to make — it was
	// set from wasmtime's committed reading (#862's ruling 1, recorded in
	// `internal/component/testdata/asynclift/CANCELLATION.md`): `subtask.cancel` statuses 3
	// `CANCELLED_BEFORE_STARTED` and 4 `CANCELLED_BEFORE_RETURNED` both answer here, while status 2
	// `RETURNED` — the call finished before the cancellation took effect — returns its **result
	// normally**, because the work completed. Statuses with no Go equivalent: none, which is recorded as
	// a claim so a status added to the ABI later is visibly outside this mapping rather than silently
	// absorbed by it.
	//
	// **It means the task ended, not that the engine gave up waiting.** The distinction is load-bearing
	// for an embedder: a cancellation is *requested* of the guest, which runs its destructors and
	// resolves, so resources the guest held are released. An implementation that abandoned the wait
	// instead would return this same error with the guest still holding them — which is why the engine's
	// own witness asserts the guest's receipt and not merely this value.
	//
	// **Whether the call had started is deliberately not reported**, and it is an addition rather than a
	// gap. It decides whether a retry is safe, Burroughs can see it where a Rust guest cannot, and no
	// consumer has asked; it stays addable without a break as an error *type* wrapping this value, so
	// `errors.Is(err, ErrCancelled)` keeps answering either way.
	ErrCancelled = errors.New("burroughs: the component call was cancelled")

	// ErrComponentClosed is a [Component.Call] on a component that has been closed. The instance's
	// threads and host state are gone, so the call cannot be made — and saying so is better than a
	// refusal from deeper in the engine about an instance that no longer exists.
	//
	// **Separate from [ErrCancelled], which is one state over.** A cancelled call *ran* and was stopped;
	// this one never started. An embedder retrying on a cancellation would be right to retry and wrong to
	// retry here, so collapsing them would make the two indistinguishable at exactly the decision point
	// that matters.
	ErrComponentClosed = errors.New("burroughs: the component is closed")

	// ErrInstanceLocked is a [Component.Call] refused, or ended, because an earlier call trapped or declined. A trap
	// locks the whole component instance, as it does in the component model's reference and in wasmtime,
	// and every later call is refused, so no call runs on the state a trap left behind (#1040).
	//
	// **The trap that locked it is wrapped too, as the same [*Trap] the trapping call returned** (#1084):
	// errors.As(err, &trap) reaches it, and errors.Is(err, thatCallsErr) holds. The call that trapped returns
	// its *Trap itself, not this.
	//
	// A call already in flight on another goroutine when the trap happened ends with this error at its next
	// suspension point or canon built-in.
	//
	// **A decline locks it too** (ADR 0186). Where a call between two components inside the instance fails
	// with something other than a trap or one of its lawful ends, such as a construct this engine declines
	// by name, the instance is locked with that failure, rather than the caller being handed a return with
	// no value. The error then wraps the failure, and a decline's also wraps [ErrUnsupported].
	//
	// **It is not [ErrComponentClosed].** The component is still open, and Close is still owed. Its state
	// is just no longer callable. Core wasm modules are unaffected: under the core spec an instance stays
	// callable after a trap.
	ErrInstanceLocked = errors.New("burroughs: the component instance is locked by an earlier trap or decline")

	// ErrCloseIncomplete is a [Component.Close], an [Instance.Close] or a [WASIP1Process.Close] that reached
	// its bound with work still in flight: the cancellations were requested and did not finish, and the
	// instance was torn down anyway. An Instance's or a process's error names what was still running (ADR 0150,
	// ADR 0152).
	//
	// **It is an outcome, not a failure of Close.** Close has done everything it can — a guest is not
	// obliged to cooperate with a cancellation, and the alternative to the bound is a `Close` that hangs
	// on a guest that ignores it. Reported as its own value so that "closed cleanly" and "closed over a
	// guest that would not stop" stay distinguishable, which they must be: the second says something
	// about the module, and an operator who cannot tell them apart learns nothing from the difference.
	//
	// **One sentinel for both closes**, because they answer one question, *did Close finish*, the same
	// way. Instance.Close's bound is the engine's, a constant rather than a parameter (ADR 0150).
	ErrCloseIncomplete = errors.New("burroughs: Close tore down with calls still cancelling")

	// ErrClosed is an [Instance.Call], [Instance.Global] or [Instance.Stop] on an Instance that has been
	// closed, or a [WASIP1Process.Stop] on a closed process. It is the core module's counterpart of
	// [ErrComponentClosed], and they share an exit code. [WASIP1Process.Wait] returns it too, for a `_start`
	// that Close came before.
	//
	// **Not [ErrTerminated], which is one state over.** A call refused with this never started; a call
	// ended with ErrTerminated ran, and may have changed guest state before Close reached it.
	ErrClosed = errors.New("burroughs: the instance is closed")

	// ErrTerminated is an [Instance.Call] that [Instance.Close] ended while it ran: contract §2 T-5.4's
	// shutdown, reaching the call at its next safepoint. The module ran correctly and the invoker ended
	// it, as with [ErrCancelled], and they share an exit code. On a [WASIP1Process] it is a `_start`
	// ([WASIP1Process.Wait]) or a guest-started thread ([WASIP1Process.Join]) that [WASIP1Process.Close] ended.
	ErrTerminated = errors.New("burroughs: the call was ended by Close")

	// ErrThreadFault wraps a [*Trap] that ended a thread the guest started, rather than the call that
	// reports it: contract §2 T-5.3's retained trap, from [Instance.Fault] or from the next call, and on a
	// [WASIP1Process] from [WASIP1Process.Fault] and from that thread's [WASIP1Process.Join].
	//
	// **It exists so that a spawned thread's trap is not attributed to the host's own call.** A bare
	// *Trap from Call says *this call trapped*. errors.As still reaches the wrapped trap, so a caller
	// asking only whether something trapped gets the same answer either way. No core Instance has a
	// thread its guest started (ADR 0082), so on that type nothing returns it.
	ErrThreadFault = errors.New("burroughs: a thread of this instance ended in a trap")

	// ErrStopDeadline is an [Instance.Stop] or a [WASIP1Process.Stop] whose deadline expired before every
	// call reached a safepoint. The instance is stopped all the same, and Resume is owed.
	ErrStopDeadline = errors.New("burroughs: Stop's deadline expired before every call reached a safepoint")

	// ErrStopInProgress is a request refused because a stop is in effect: an [Instance.Stop] or a
	// [WASIP1Process.Stop] while an earlier Stop has not been resumed. The round in effect is left as it was.
	ErrStopInProgress = errors.New("burroughs: a stop is already in progress")

	// ErrUnknownThread is a request about a thread the instance has no answer for: never started here,
	// already joined, dropped at Close, or the instance's own thread, which does not end.
	//
	// [WASIP1Process.Join] returns it (ADR 0152). **Nothing on a core Instance does**, which has no thread
	// its guest started. It was declared with the rest of the lifecycle so its exit code was decided once
	// (ADR 0150).
	ErrUnknownThread = errors.New("burroughs: no terminal status for this thread")

	// ErrUnlinkable is a module this API cannot instantiate because an import is unsupplied — the
	// spec's `assert_unlinkable` category, at the public boundary. `Config.Instantiate` has no linking
	// surface (decision 0029), so an import-bearing module reaches it unresolved and is **refused at
	// load** rather than instantiated with nil slots and left to trap at first use (decision 0082,
	// #686). It wraps the engine's `interp.ErrLinkFailed`, so a caller matching on either answers.
	//
	// **Distinct from ErrUnsupported, which is one channel over.** That one is an *engine* gap reached
	// at the point of *use*; this is a *link* gap seen at *load*. The two were one smudge while an
	// unsupplied import degraded into a call-time failure; refuse-at-link is what lets them be two.
	ErrUnlinkable = errors.New("burroughs: module has unsupplied imports")
)

// Trap is a wasm trap: the module executed correctly and the program went wrong.
//
// **A component's trap is a Trap too** (#1084), from [Component.Call], [ComponentConfig.Run], and inside an
// [ErrInstanceLocked] refusal. Before #1084 a component's trap reached the host as the engine's own type,
// which no code outside this module could name.
//
// Converted from the engine's own trap rather than re-exported, for Value's reason. Reason is the
// spec's trap text verbatim — "integer divide by zero", "out of bounds memory access" — because
// that string is what the conformance suite matches, and a paraphrase here would make this
// package's testimony differ from the engine's about the same event.
type Trap struct {
	Reason string
}

// Error keeps Go's context-prefix idiom, and `interp.Trap.Error` deliberately does not (ADR 0045).
//
// The two renderings of one Reason differ on purpose. The conformance suite matches an expected trap
// text by **prefix**, so the engine's rendering has to put the spec's phrase at position 0 and says
// `integer divide by zero (trap)`; the reference's domain is the engine, because the harness builds
// its Engine over `internal/interp` and never sees this package. What this boundary owes is that the
// **Reason** is the engine's — the sentence above, and the reason a paraphrase would be a defect — and
// Reason is passed through unchanged. Text-identity with the engine's rendering was never the
// invariant, and buying it here would reposition a public error string for consistency rather than for
// a measurement.
func (t *Trap) Error() string { return "trap: " + t.Reason }

// Config is how a module is loaded. The zero value is the default policy.
type Config struct {
	// Strict makes a decline fatal: Instantiate returns ErrDeclined instead of running a module
	// the validator could not fully check.
	//
	// **A carve-out with a scheduled death.** It exists because #9's validator lands in slices,
	// and it stops meaning anything when the last slice does — at which point the *default*
	// flips to refusing declines and this field becomes a no-op, the same self-retiring shape as
	// ADR 0025's G-1 carve-out. Off by default today because a strict default would refuse
	// modules this engine executes correctly, for a reason that is about the validator's
	// schedule rather than about the module.
	Strict bool
}

// There is deliberately **no gate selection here**, and it is a scope statement rather than an
// omission. A public consumer gets `binary.DefaultFeatures` — the gates contract §9 has flipped
// on, each by its own stamped decision — because that is what "nothing defaults on without its
// suite green" means when the caller is a host rather than the harness. An all-gates-on lane is a
// measurement instrument (`internal/spec`'s own second lane) and exposing it here would publish a
// configuration whose defining property is that its suites are not green.

// Instance is an instantiated module.
//
// # Its lifecycle, and what is safe from another goroutine
//
// An Instance is open until [Instance.Close], which is terminal. [Instance.Stop] and [Instance.Resume] pause and
// release it in between (ADR 0150, on Scott's ruling on #657). After Close, every method still answers, and says
// what it does: Call, Global and Stop return [ErrClosed], Resume does nothing, Fault, Exports, Decline and Deferred
// answer as before, and a second Close returns nil.
//
// **Close, Fault, Stop and Resume are safe to call from any goroutine, concurrently with a Call.** That is what
// they are for: a Call that runs for ever is ended or paused from somewhere else.
//
// **Whether two Calls may run at once on one Instance is not decided**, and nothing here promises it either way.
// Deciding it is public API, which ADR 0150 leaves open.
type Instance struct {
	in      *interp.Instance
	decline error
}

// Instantiate decodes, validates, and instantiates a wasm module under the default policy.
func Instantiate(wasm []byte) (*Instance, error) { return Config{}.Instantiate(wasm) }

// Instantiate decodes, validates, and instantiates a wasm module under c.
//
// The three outcomes, in the order they are decided:
//
//   - The decoder refuses a construct from a gated proposal: ErrGated, naming the proposal. Ahead
//     of ErrMalformed because a gated module is well-formed — see ErrGated and grave #301.
//   - The decoder refuses anything else: ErrMalformed, wrapping the spec's own text for what was
//     wrong.
//   - The validator refuses: ErrInvalid, wrapping the rule.
//   - The validator declines — no rule yet for a construct (#9) — and the module runs anyway,
//     with the decline available from Instance.Decline. Under Config.Strict this returns
//     ErrDeclined instead.
//
// **This is the first path in the engine that validates before running.** The conformance harness
// calls the validator only for `assert_invalid` vectors; its run path instantiates a decoded
// module directly, which is the condition ADR 0025's carve-out names. So the ordering here is not
// a restatement of what the suite already does — it is new behaviour, and it is the behaviour a
// host wants, since an unvalidated module reaching the interpreter is how a type confusion becomes
// a wrong answer instead of a refusal.
func (c Config) Instantiate(wasm []byte) (*Instance, error) {
	m, err := (&binary.Decoder{Features: binary.DefaultFeatures()}).DecodeModule(wasm)
	if err != nil {
		// The gate arm runs first, and the order is the whole of grave #301: a construct from a
		// gated proposal is *well-formed*, so the specific test has to precede the general one or
		// the general one absorbs it and tells the caller their module is broken. Same shape as the
		// decline arm below — narrow sentinel first, catch-all second, and the catch-all is the one
		// that must not be able to claim the narrow case.
		if errors.Is(err, binary.ErrFeatureDisabled) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// A proposal with no gate, refused by name (#1120): well-formed, and nothing to turn on.
		if errors.Is(err, binary.ErrUnimplementedProposal) {
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		return nil, fmt.Errorf("%w: %w", ErrMalformed, err)
	}

	var decline error
	if _, verr := validate.Module(m); verr != nil {
		// The order of these two arms is the whole decision. `errors.Is` first, because the
		// decline sentinel is the *narrow* case and treating it as invalid is the failure that
		// refuses working modules — so the specific test runs before the general one, and a new
		// validator sentinel added later lands in ErrInvalid, which is the safe direction.
		if !errors.Is(verr, validate.ErrUnsupported) {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, verr)
		}
		decline = fmt.Errorf("%w: %w", ErrDeclined, verr)
		if c.Strict {
			return nil, decline
		}
	}

	in, trap, lerr := interp.Instantiate(m)
	if lerr != nil {
		// Refuse-at-link (decision 0082): a nil resolver supplies nothing, so an import-bearing
		// module is unlinkable through this surface. Reported at load, ahead of the trap channel,
		// because a link failure is not a trap (`assert_unlinkable` ≠ `assert_trap`). The engine's
		// `ErrLinkFailed` is wrapped so `errors.Is` answers on either identity.
		return nil, fmt.Errorf("%w: %w", ErrUnlinkable, lerr)
	}
	if trap != nil {
		return nil, &Trap{Reason: trap.Reason}
	}
	return &Instance{in: in, decline: decline}, nil
}

// Decline reports the construct the validator had no rule for, or nil when the module was fully
// validated.
//
// **The message is the campaign's public work plan**, which is Scott's reason for it existing as
// a readable string rather than as a bare boolean: a caller who reads "instruction not in this
// slice: ref.func (0xd2)" is reading #9's own queue, and that is worth more than a load path that
// looks complete. Decision 0029 records it.
func (in *Instance) Decline() error { return in.decline }

// Deferred reports a shortfall instantiation met that could not travel the trap channel — a *defined*
// entity's allocation failure whose nil slot a later initializer reads.
//
// **Its population shrank with decision 0082.** It used to include the unsupplied-import shortfalls
// (an active data segment whose target memory is imported and unsupplied; a global initializer reading
// an unsupplied imported global) — but an unsupplied import is now refused at load as ErrUnlinkable,
// before `build` runs, so those never reach this channel. What remains is the import-free shortfall: a
// defined memory or table that fails to allocate.
//
// Exposed for the engine's own reason for exposing it: a nil trap says "this module did not die
// coming to life", which is not the same claim as "this module came to life completely", and a
// caller deciding what a successful load means needs the difference.
func (in *Instance) Deferred() error {
	if err := in.in.Deferred(); err != nil {
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	return nil
}

// Exports names the module's exported functions, in declaration order.
//
// Functions only, and that is a scope statement rather than an oversight: this surface calls
// exports, so the list is the set of names `Call` will accept. It is what makes `run` able to
// tell a user which names exist instead of demanding they already know.
//
// **The reason used to be wider than that and is no longer true.** It read "a memory or a global
// export has no operation here yet to be worth naming", and `Global` (#323) is an operation on a
// global export — so the sentence would now assert the absence of the method below it, which is
// *the defect stated as the rule* in the direction that reads as deliberate. What survives the
// narrowing is a real gap, stated rather than papered over: **a caller can read an exported global
// only by knowing its name**, because nothing here enumerates the global exports the way this
// enumerates the functions. Left that way on the same test the old sentence was passing under —
// `run` has no operation that takes a global name, so a discovery list would have no consumer —
// and it becomes wrong to leave the moment one does.
func (in *Instance) Exports() []string {
	var out []string
	for _, e := range in.in.Module().Exports {
		if e.Kind == binary.ExternFunc {
			out = append(out, e.Name)
		}
	}
	return out
}

// Call invokes an exported function.
//
// Arguments are checked by arity and by type against the declared signature before any frame is
// built, and results come back in declaration order. A trap during execution returns a *Trap; a
// feature the engine does not implement returns ErrUnsupported, at the point it is reached rather
// than at load.
//
// A Call that [Instance.Close] ends while it runs returns [ErrTerminated], and a Call after Close
// returns [ErrClosed]. A Call made while a [Instance.Stop] is in effect waits at its first safepoint
// until [Instance.Resume].
func (in *Instance) Call(name string, args ...Value) ([]Value, error) {
	iargs := make([]interp.Value, len(args))
	for i, a := range args {
		iv, err := valueToInternal(a)
		if err != nil {
			return nil, fmt.Errorf("argument %d: %w", i, err)
		}
		iargs[i] = iv
	}

	res, err := in.in.Invoke(name, iargs...)
	if err != nil {
		return nil, publicError(err)
	}

	out := make([]Value, len(res))
	for i, r := range res {
		v, cerr := valueFromInternal(r)
		if cerr != nil {
			return nil, fmt.Errorf("result %d: %w", i, cerr)
		}
		out[i] = v
	}
	return out, nil
}

// Global reads an exported global's current value.
//
// `Call`'s counterpart for the script grammar's other action (#323): `invoke` runs a function,
// `get` reads a global. A name that no *global* export carries is an error even when a function
// of that name exists, which is the kind check in `exportedIndex` surfacing here — reading
// `"add"` as a global is a caller's mistake and not an empty answer.
//
// No mutability question in either direction: this reads, and there is no public write. An
// immutable global is as readable as a mutable one.
//
// After [Instance.Close] it returns [ErrClosed], as Call does, rather than reading the state of an
// instance that has been torn down (ADR 0069's obligation, ADR 0150).
func (in *Instance) Global(name string) (Value, error) {
	iv, err := in.in.Global(name)
	if err != nil {
		return Value{}, publicError(err)
	}
	v, cerr := valueFromInternal(iv)
	if cerr != nil {
		return Value{}, cerr
	}
	return v, nil
}

// Close ends this instance: contract §5 H-3's shutdown and §2 T-5.4's. It is terminal.
//
// A [Instance.Call] in flight is ended at its next safepoint and returns [ErrTerminated]. Close then waits for
// the instance to fall quiet, under a bound that is the engine's rather than a parameter, and returns
// [ErrCloseIncomplete], naming what was still running, if it does not. A stop in progress is absorbed: the
// calls it held are released so that they can end. A second Close returns nil.
//
// After Close, Call, Global and Stop return [ErrClosed], and Resume does nothing (ADR 0150's table). An
// Instance that is never closed loses nothing it did before Close existed; Close is how a Call in flight is
// ended, not a release a core Instance needs.
//
// Safe from any goroutine, concurrently with a Call.
//
// NEUTER, run: return nil without forwarding, and TestCloseEndsACallInFlightAndRefusesTheNext's hang guard fails
// with "Close did not end the Call in flight (T-5.4)".
func (in *Instance) Close() error {
	if err := in.in.Close(); err != nil {
		return publicError(err)
	}
	return nil
}

// Fault reports the first trap that ended a thread the guest started, as [ErrThreadFault] wrapping a
// [*Trap], or nil: contract §2 T-5.3's channel that needs no call into the instance.
//
// **On an Instance from [Config.Instantiate] it is always nil**, because no such Instance has a thread its
// guest started: Instantiate links no import, so a module importing a spawn door is [ErrUnlinkable]
// (ADR 0029 decision 3, ADR 0082). It asks the engine all the same, so this sentence and the behaviour
// cannot come apart. It still answers after [Instance.Close]. Safe from any goroutine.
func (in *Instance) Fault() error {
	if err := in.in.Fault(); err != nil {
		return publicError(err)
	}
	return nil
}

// Stop brings every call in flight on this instance to a safepoint, within deadline, and holds it there:
// contract §3 SP-1's host request.
//
// It returns nil once no call is executing guest code, and [ErrStopDeadline] if deadline passed first.
// **On either outcome the instance is stopped and [Instance.Resume] is owed**: the calls that did arrive are
// held. A Call made while stopped waits at its first safepoint. A Stop while an earlier one is in effect
// returns [ErrStopInProgress] and leaves that one as it was, and a Stop after [Instance.Close] returns
// [ErrClosed]. Safe from any goroutine, concurrently with a Call.
//
// NEUTER, run: return nil without forwarding, and TestStopHoldsACallAndResumeReleasesIt's second Stop returns nil
// where it wants ErrStopInProgress.
func (in *Instance) Stop(deadline time.Duration) error {
	if err := in.in.Stop(deadline); err != nil {
		return publicError(err)
	}
	return nil
}

// Resume releases the calls a [Instance.Stop] holds. With no stop in effect, and after [Instance.Close], it
// does nothing, so it is the right call after either of Stop's outcomes without first asking which. Safe from
// any goroutine.
//
// NEUTER, run: an empty body, and TestStopHoldsACallAndResumeReleasesIt's hang guard fails with "Resume did not
// release the Call".
func (in *Instance) Resume() { in.in.Resume() }

// publicError re-channels an engine error onto this package's sentinels.
//
// **A translation, not a rewrap-everything.** A trap becomes a *Trap so a caller matching on the
// public type sees it; the engine's unsupported-feature sentinels become ErrUnsupported; anything
// else — a bad argument type, an unknown export — travels unchanged, because those messages are
// already about the caller's own request and adding a classification would say nothing the text
// does not. The two engine sentinels are matched with errors.Is rather than by text, for
// `isTrap`'s reason in the harness: the taxonomy is the engine's.
//
// **A spawned thread's trap is matched ahead of the bare trap** (grave
// [#1475](https://github.com/scttfrdmn/burroughs/issues/1475)'s second half). The engine's ErrThreadFault wraps
// the trap, so the trap arm alone found it and returned a bare *Trap, which reads as the call's own: the
// misattribution ErrThreadFault exists to prevent. Then the lifecycle errors, each onto its public twin
// (ADR 0150): the engine's ErrCloseDeadline is ErrCloseIncomplete, and its ErrNotSpawned joins ErrUnknownThread,
// because for an embedder the instance's own thread is one more thread there is no terminal status for.
//
// NEUTER, run: skip the ErrThreadFault arm, and TestACoreInstanceReportsASpawnedThreadsTrapAsAThreadFault reads a
// bare *Trap from both the next Call and Fault.
func publicError(err error) error {
	var t *interp.Trap
	if errors.Is(err, interp.ErrThreadFault) {
		if errors.As(err, &t) {
			return fmt.Errorf("%w: %w", ErrThreadFault, &Trap{Reason: t.Reason})
		}
		return fmt.Errorf("%w: %w", ErrThreadFault, err)
	}
	if errors.As(err, &t) {
		return &Trap{Reason: t.Reason}
	}
	if errors.Is(err, interp.ErrUnsupported) || errors.Is(err, interp.ErrUnsupportedOp) {
		return fmt.Errorf("%w: %w", ErrUnsupported, err)
	}
	for _, m := range lifecycleErrors {
		if errors.Is(err, m.engine) {
			return fmt.Errorf("%w: %w", m.public, err)
		}
	}
	return err
}

// lifecycleErrors maps the engine's lifecycle sentinels onto this package's, in publicError's order.
var lifecycleErrors = []struct{ engine, public error }{
	{interp.ErrClosed, ErrClosed},
	{interp.ErrTerminated, ErrTerminated},
	{interp.ErrStopDeadline, ErrStopDeadline},
	{interp.ErrStopInProgress, ErrStopInProgress},
	{interp.ErrCloseDeadline, ErrCloseIncomplete},
	{interp.ErrUnknownThread, ErrUnknownThread},
	{interp.ErrNotSpawned, ErrUnknownThread},
}
