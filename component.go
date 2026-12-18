// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"bytes"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/component"
	"github.com/scttfrdmn/burroughs/internal/component/canon"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// componentsGateEnv is the config gate for the component mechanism (`gate:components`, ADR 0084). It is
// **on by default** as of the 2026-09-11 flip (Scott's stamp on #720's pre-registered forecast, the
// stamp-tier event behaviour 4 requires): the value-type suite is verified against both oracles and every
// unmodeled kind is refused by name, so a default build runs a `wasi:cli/run` component. The gate remains
// present as a rollback: set to "0" to refuse — the same refuse-by-name path, only the default differs.
const componentsGateEnv = "BURROUGHS_COMPONENTS"

// componentsEnabled reports whether the `gate:components` config gate is on. **On is the default** (the
// 2026-09-11 flip); only an explicit "0" refuses. A component is recognized (IsComponent) and, unless
// explicitly gated off, run.
func componentsEnabled() bool { return os.Getenv(componentsGateEnv) != "0" }

// Feature names a WebAssembly proposal capability an embedder enables for a component's core
// modules ([ComponentConfig.Features]) or for a `wasip1` guest ([WASIP1Config.Features]); a capability
// one path does not accept is refused there by name. It is the engine's first caller-supplied capability surface
// (ADR 0088, ruled on #798): a **named set** rather than one field per capability, because a field
// per capability would grow the public surface every time a feature question arrives — the drift
// that decision exists to prevent. The container is extensible; its contents are guest-driven, so
// exactly the capabilities a real consumer needs are defined and **an unrecognized value is refused
// by name** rather than ignored.
type Feature string

// FeatureThreads enables the threads proposal's surface — the 0xFE atomics region and shared
// memories — for a component's core modules.
//
// An embedder supplies it to say what their artifact requires, which is not the same as flipping a
// gate. **Since v0.10.0 the default set already has it** (`gate:threads` flipped, ADR 0106), so
// supplying it changes the outcome only under the field rollback `BURROUGHS_THREADS=0`, where it
// admits this artifact's atomics while the default stays off. The consumer that forced this
// capability, before the flip, is a Go component: Go's compiler emits atomics unconditionally — a
// hello-world that starts no goroutines carries over a thousand of them — so no Go component could
// decode under the default set as it then was.
//
// Whether `gate:threads` off *should* admit atomics when nothing can spawn is a separate, open
// question (#799), deliberately not answered by supplying this capability.
const FeatureThreads Feature = "threads"

// FeatureStackSwitching enables the stack-switching proposal for a `wasip1` guest ([WASIP1Config.Features]),
// together with the two proposals a stack-switching module cannot be written without: **GC**, for the
// `(ref ht)` / `(ref null ht)` prefix every continuation's type is spelled in, and **exception handling**, for
// the tag section `suspend`, `switch` and every handler clause name (ADR 0166). GC is one gate, so a guest that
// supplies this capability gets all of GC's region, not only the prefix; #1138's stop latency for a large
// `array.new*` applies to it.
//
// **It is wasip1 only.** [ComponentConfig] refuses it by name, because an async lower's later realloc runs on
// its caller's stack after the adapter returns, and ADR 0164 (f) left that question for when the component
// path gets the gate. No `wasip1` guest has a lower, so the question does not arise there.
//
// Supplying it is an embedder saying what their artifact needs, not a gate flipping: `gate:stack-switching`,
// `gate:gc` and `gate:exception-handling` stay off by default. The consumer that forced it is the Phase 4 fork's
// goroutine switch (#1533, #1570), whose guests are `wasip1` commands that park a goroutine through `switch`.
const FeatureStackSwitching Feature = "stack-switching"

// featurePath names which public door is resolving a capability set, because one capability is accepted on
// one door only: [FeatureStackSwitching] is refused on the component path (ADR 0166).
type featurePath int

const (
	pathComponent featurePath = iota // ComponentConfig.Run and ComponentConfig.LoadComponent
	pathWASIP1                       // WASIP1Config.Run, Start and IsCommand
)

// recognizedFeatures is every capability name this build accepts on some path, in the order the unknown-name
// refusal lists them. NEUTER, run (2026-12-10, darwin/arm64): drop FeatureStackSwitching here, and cmd/burroughs'
// TestTheGatedHintNamesEveryCapability fails, the refusal 'does not name "stack-switching" among what this build
// recognizes'. This package's own unknown-name row reads this list, so it cannot see the neuter.
var recognizedFeatures = []Feature{FeatureThreads, FeatureStackSwitching}

// resolveFeatures maps the caller's named capabilities onto the decoder's feature set, starting from
// the default. An unrecognized name is **refused by name**: the set must not silently accept a
// capability this engine does not implement, which is the guard that lets the container be
// extensible without becoming a place where typos pass. A recognized name the caller's path does not
// accept is refused by name too, naming the path that does.
func resolveFeatures(fs []Feature, path featurePath) (bin.Features, error) {
	feats := bin.DefaultFeatures()
	for _, f := range fs {
		switch f {
		case FeatureThreads:
			feats.Threads = true
		case FeatureStackSwitching:
			if path != pathWASIP1 {
				// NEUTER: drop this refusal, and TestComponentConfigRefusesStackSwitchingByName's two rows fail.
				return bin.Features{}, fmt.Errorf("%w: feature %q is accepted on the wasip1 path only; the "+
					"component path refuses it until an async lower's later realloc is answered (ADR 0166, "+
					"ADR 0164 (f))", ErrUnsupported, string(f))
			}
			// NEUTER: drop any one of these three, and TestAWASIP1CommandSuspendsAndResumesWithStackSwitching's three
			// supplied rows are ErrGated naming the dropped gate.
			feats.StackSwitching = true
			feats.GC = true
			feats.ExceptionHandling = true
		default:
			// "feature", not "component feature": this resolver serves the wasip1 path too as of #813,
			// and a message naming one caller's path is wrong for the other. Found by running it there.
			return bin.Features{}, fmt.Errorf("%w: unknown feature %q; this build recognizes %s",
				ErrUnsupported, string(f), quotedFeatures())
		}
	}
	return feats, nil
}

// quotedFeatures lists [recognizedFeatures] as `"threads", "stack-switching"`, for a refusal to name.
func quotedFeatures() string {
	q := make([]string, len(recognizedFeatures))
	for i, f := range recognizedFeatures {
		q[i] = strconv.Quote(string(f))
	}
	return strings.Join(q, ", ")
}

// ComponentConfig runs a WebAssembly **component** whose world is `wasi:cli/run` — the p3 track's
// public entry (ADR 0084 / 0085, #694), the component analogue of [WASIP1Config].
//
// **The version is in neither the type nor the method, unlike `WASIP1Config`.** A component names its
// own WASI version in its imports (`wasi:cli/run@0.2.3`, `wasi:io/streams@0.2.3`, …), so the entry does
// not: `Run` reaches whatever `wasi:cli/run` the component exports. Preview 1's version is in its type
// name because the *host* chooses it; a component's is the guest's own declaration.
//
// This entry runs a `wasi:cli/run` world with the standard streams. Value-carrying component exports an
// embedder calls with typed arguments are ADR 0085's separate surface: [LoadComponent] returns a [Component],
// whose [Component.Call] takes and returns [ComponentValue]s, a tagged union over the WIT value types distinct
// from the core-wasm [Value], with cancellation as a distinct outcome (the ADR's amendment 1). Its
// [Component.Handler] serves `wasi:http/handler` (ADR 0137).
//
// Until v0.16.0 this paragraph said that surface "has not landed", in releases that already shipped it. That is
// the foreclosing-words shape on a public godoc. Before that, it named a `ComponentValue` type while ADR 0085
// contained no such identifier (#856, grave #850's sibling). The citation resolved, and the claim about what the
// ADR says did not, which is the half no citation sweep can check.
// # Where this differs from WASIP1Config, field by field
//
// The names are the same and two of the meanings are not, so an embedder who knows one does **not**
// know the other without this list. The difference is deliberate and is not being reconciled: a
// component is embedded in someone's program, and it should not write to that program's terminal
// unless the embedder hands it a writer. A `wasip1` module is the command-line shape, where inheriting
// the process's streams is what a caller expects.
//
//	Stdin    nil is an EMPTY STREAM here; nil is os.Stdin  for a WASIP1Config
//	Stdout   nil DISCARDS here;           nil is os.Stdout for a WASIP1Config
//	Stderr   nil DISCARDS here;           nil is os.Stderr for a WASIP1Config
//	Args     same meaning, no default program name is substituted
//	Env      the same KEY=VALUE entries, but each must contain "=": see below
//	Features same meaning, same [Feature] names, same refusal of an unrecognized one
//	Preopens the same [Preopen] values, granted through WASI 0.3's wasi:filesystem (ADR 0133); see below
//
// **Env** is the component's environment, which `wasi:cli/environment`'s `get-environment` returns at 0.2 and 0.3
// (ADR 0170). Each entry is split at its first "=": "B=x=y" is the name B with the value "x=y", and "C=" is C with
// an empty value. The pairs keep the slice's order, and duplicates are passed as given. The zero value grants no
// environment. **An entry with no "=" is refused** by Run and LoadComponent, naming the entry. A [WASIP1Config]
// hands its entries to preview 1's environ as bytes, but a component's environment is a list of (name, value)
// pairs, and an entry with no "=" has no value to give.
//
// **Preopens** are the directories `wasi:filesystem/preopens@0.3`'s `get-directories` gives the component,
// each under its Guest name, or under its Host path when Guest is empty. The zero value grants nothing: the
// list is empty, and there is no other way in. A grant is read-only unless [Preopen.Writable] is set, in
// which case the component may create, truncate and write beneath it. Either way every path is resolved
// through an `os.Root` opened for the grant, so a `..`, a symlink pointing out, or an absolute path cannot
// leave it. A Host that is not an existing directory fails the run (or the load) naming it. WASI 0.3 only:
// a `wasi:filesystem@0.2` component is granted nothing. Every `descriptor` method is served: the reads,
// writes and stats (ADR 0133), `read-directory` (ADR 0134), and the mutations, links, sizes, times, sync,
// advice, metadata hashes, `is-same-object` and `append-via-stream` (ADR 0138).
//
// Two fields this has and a [WASIP1Config] does not: InheritNetwork, the grant of WASI 0.3's TCP and UDP
// sockets (ADR 0123, ADR 0140), and AllowNameLookup, the grant of its name lookup (ADR 0126). Each zero value
// denies, so a configuration that names neither grants no network and no lookup.
//
// **AllowHTTP** grants `wasi:http/client@0.3`'s `send`, an outgoing HTTP request over Go's `net/http` (ADR 0135),
// as wasmtime's `-S http` does. Its zero value denies the call and not the link: a component that imports
// `wasi:http` instantiates and its `fields`, `request`, `request-options` and `response` resources work, and
// `send` answers `HTTP-request-denied`. wasmtime 49.0.3 instead refuses to link such a component without the
// flag, which is a named divergence. It is independent of InheritNetwork and AllowNameLookup, as `-S http` is.
type ComponentConfig struct {
	Args   []string  // the component's argv, lowered by wasi:cli/environment.get-arguments
	Env    []string  // "KEY=VALUE" entries, get-environment's pairs in order; defaults to none (see above)
	Stdin  io.Reader // the component's stdin; nil means an empty stream (NOT os.Stdin — see above)
	Stdout io.Writer // the component's stdout; nil discards (NOT os.Stdout — see above)
	Stderr io.Writer // the component's stderr; nil discards (NOT os.Stderr — see above)

	// Features are the proposal capabilities this component's core modules require (ADR 0088).
	// Empty — the zero value — is the engine's default set, so an existing embedder is unaffected
	// and a component needing a gated capability is still refused by name. An unrecognized value is
	// refused by name rather than ignored.
	Features []Feature

	InheritNetwork  bool // wasi:sockets TCP and UDP may reach any address; false, the default, denies the network
	AllowNameLookup bool // wasi:sockets/ip-name-lookup.resolve-addresses; false, the default, denies it
	AllowHTTP       bool // wasi:http/client.send; false, the default, answers HTTP-request-denied at the call

	// Preopens are the directories wasi:filesystem@0.3 grants the component (ADR 0133); empty, the default,
	// grants none. Read-only unless Writable. See the type's documentation above.
	Preopens []Preopen

	// MaxInstanceTasks is the most tasks one instance [Component.Handler] serves on holds at once, each counted from
	// the request's admission to its task's exit (ADR 0148). 0, the zero value, is the default of one: a request runs
	// on an instance no other request is in. A negative value is refused at load, naming this field.
	//
	// **Setting it above one asserts that the guest supports concurrent tasks in one instance**, and this engine cannot
	// check the assertion. Two families are known not to. A Rust guest built on wit-bindgen 0.61.1's no-std
	// `wasm32-wasip3` runtime keeps its task state in one word per instance, and panics on its
	// `assertion failed: task_state::get().is_null()` when a second task enters while the first is suspended, on any
	// engine. The fork's Go reactor before F15 (F12-in's slice 1) traps a second task by name, in
	// `runtime.wasip3ReactorSecondTask`. Those failures are loud. **An unknown guest's may be silent**: one that keeps a
	// task's state where another task can reach it may answer one request with another's body. See [Component.Handler]
	// for how a request is placed above one.
	MaxInstanceTasks int
}

// checkMaxInstanceTasks refuses a negative MaxInstanceTasks, naming the field (ADR 0148). Both of a configuration's
// loads ask it, Run's too, which serves nothing, so one configuration is refused or accepted by both alike.
//
// NEUTER, run (2026-11-30, darwin/arm64): return nil always, and TestANegativeMaxInstanceTasksIsRefusedAtLoad's
// LoadComponent row loads the component, and its Run row is refused only later, "no wasi:cli/run export", where each
// wants the refusal naming the field.
func (c ComponentConfig) checkMaxInstanceTasks() error {
	if c.MaxInstanceTasks < 0 {
		return fmt.Errorf("burroughs: ComponentConfig.MaxInstanceTasks is %d: it is the most tasks one served "+
			"instance holds at once, so it is at least 1, or 0 for the default of one", c.MaxInstanceTasks)
	}
	return nil
}

// hostEnv splits the configuration's Env into the component host's pairs, each at its first "=" (ADR 0170), and
// refuses an entry with no "=", naming it. The value is copied, so an embedder's later change to its slice does not
// reach a running component. Both of a configuration's loads ask it, so one configuration is refused or accepted by
// both alike.
//
// NEUTER, run: split with no refusal, taking an entry with no "=" as its name with an empty value, and
// TestAComponentEnvEntryWithNoEqualsIsRefused's Run and LoadComponent rows both succeed.
func (c ComponentConfig) hostEnv() ([]component.EnvVar, error) {
	if len(c.Env) == 0 {
		return nil, nil
	}
	out := make([]component.EnvVar, len(c.Env))
	for i, e := range c.Env {
		name, value, ok := strings.Cut(e, "=")
		if !ok {
			return nil, fmt.Errorf("burroughs: ComponentConfig.Env[%d] is %q: an entry is KEY=VALUE, and a "+
				"component's environment is (name, value) pairs, so an entry with no \"=\" has no value to give",
				i, e)
		}
		out[i] = component.EnvVar{Name: name, Value: value}
	}
	return out, nil
}

// hostPreopens maps the configuration's grants onto the component host's. The value is copied, so an
// embedder's later change to its slice does not reach a running component.
func (c ComponentConfig) hostPreopens() []component.Preopen {
	if len(c.Preopens) == 0 {
		return nil
	}
	out := make([]component.Preopen, len(c.Preopens))
	for i, p := range c.Preopens {
		out[i] = component.Preopen{Host: p.Host, Guest: p.Guest, Writable: p.Writable}
	}
	return out
}

// Run instantiates the component against a preview-2 host over the configured streams, calls its
// `wasi:cli/run` export, and returns the guest's exit code. A guest `exit(err)` is the code with a nil
// error; a load/link failure or a trap is `(0, err)` — the one-channel discipline [WASIP1Config.Run]
// keeps, so an exit does not read as a silent success nor a trap as exit 0.
//
// **Stdout binds at the writer, not by a second stdio implementation** (ADR 0083's implement-once /
// bind-twice, the shared reading): the same `io.Writer` a `WASIP1Config` would receive is handed to the
// component host, which writes the guest's `list<u8>` to it — the preview-1 and preview-2 sides marshal
// different ABIs (iovecs vs a canon list) onto one sink, rather than reimplementing stdio twice.
func (c ComponentConfig) Run(wasm []byte) (exitCode int, err error) {
	// `gate:components` is on by default as of the 2026-09-11 flip (ADR 0084, #720; behaviour 4's
	// stamp-tier event). The gate remains present as a rollback: an explicit `BURROUGHS_COMPONENTS=0`
	// refuses to run a component, by name — the same refuse-by-name path, only the default differs.
	if !componentsEnabled() {
		return 0, fmt.Errorf("%w: gate:components is off in this build (%s=0); unset it to run a component "+
			"(the gate is on by default as of the 2026-09-11 flip)",
			ErrGated, componentsGateEnv)
	}
	if cerr := c.checkMaxInstanceTasks(); cerr != nil {
		return 0, cerr
	}
	env, eerr := c.hostEnv()
	if eerr != nil {
		return 0, eerr
	}
	stdout, stderr := c.Stdout, c.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	h := component.NewHost(stdout, stderr, c.Stdin)
	h.Args = c.Args
	// NEUTER, run: drop this line, and TestComponentEnvReachesBothConfiguredPaths' Run granted row exits 1, granted
	// nothing, where env-pairs.reading has 0.
	h.Env = env
	h.InheritNetwork = c.InheritNetwork
	// NEUTER: drop this line, and TestAllowNameLookupReachesBothConfiguredPaths' Run row is denied.
	h.AllowNameLookup = c.AllowNameLookup
	// NEUTER, run: drop this line, and TestAllowHTTPReachesBothConfiguredPaths' Run granted row (and only it) prints
	// HttpRequestDenied, as does cmd/burroughs' TestRunAComponentWithAllowHTTPSends' granted row, whose flag reaches Run.
	h.AllowHTTP = c.AllowHTTP
	// NEUTER, run: drop this line, and TestPreopensReachBothConfiguredPaths' Run rows exit 3, granted nothing, and
	// TestAPreopenThatIsNotADirectoryFailsTheRun's Run succeeds.
	h.Preopens = c.hostPreopens()
	feats, ferr := resolveFeatures(c.Features, pathComponent)
	if ferr != nil {
		return 0, ferr
	}
	in, err := component.InstantiateWithHostFeatures(wasm, h, feats)
	if err != nil {
		// A core module using a proposal whose gate is off: the verdict core `Instantiate` and the wasip1 path
		// report, and first for their reason (grave #301), since the module is well-formed. The loader wraps the
		// decoder's error unclassified, and until #1596 no component door tested it: the error crossed with no
		// public sentinel, and the CLI exited 1.
		//
		// NEUTER, run (2026-12-11, darwin/arm64): falsify this arm's predicate and its twins' at the two LoadComponent
		// doors, and TestEveryEntryPointClassifiesARefusalTheSameWay's gated-core-module row fails at all three doors on
		// errors.Is, and cmd/burroughs' TestRunRefusesAComponentWhoseCoreModuleIsGated exits 1. Each door's arm is its
		// own code, so each door's cell fails on its own arm.
		if errors.Is(err, bin.ErrFeatureDisabled) {
			return 0, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// A core module the validator refuses or declines (#1162): the same two verdicts core `Instantiate`
		// reports, classified the same way at all three component doors.
		// A canon option the component model refuses, a mistyped `realloc` (#1134 class C) or a sync-typed function
		// lifted `async` (#1314), is the same verdict. So is a component the validator rejects (ADR 0177 choice 3).
		//
		// NEUTER, run (2026-12-15, darwin/arm64): falsify the ErrComponentInvalid clause here and at the two LoadComponent
		// doors, and TestEveryEntryPointClassifiesARefusalTheSameWay's validator row fails at all three on errors.Is.
		if errors.Is(err, component.ErrCoreModuleInvalid) || errors.Is(err, component.ErrCanonOptionInvalid) ||
			errors.Is(err, component.ErrComponentInvalid) {
			return 0, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if errors.Is(err, component.ErrCoreModuleDeclined) {
			return 0, fmt.Errorf("%w: %w", ErrDeclined, err)
		}
		// `gate:async` (ADR 0086) refuses an async component at bind, by name; it is a distinct gate from
		// `gate:components`, off by default. Wrap its sentinel as ErrGated so the boundary classifies it
		// exit 6 (well-formed, gate off — grave #301), the same outcome `gate:components` off produces.
		if errors.Is(err, component.ErrAsyncGated) {
			return 0, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// `gate:cm-threads` off, or on without `gate:async` (ADR 0100). Both are gate declines over a
		// well-formed component, so both are exit 6 — the dependency case included, because what the
		// operator chose is a *gate combination* this build will not run, not a defect in the artefact.
		if errors.Is(err, component.ErrCMThreadsGated) || errors.Is(err, component.ErrCMThreadsNeedsAsync) {
			return 0, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// `gate:async` on but the async tier's execution not yet built (#739 slice 1): the engine reached
		// something it does not implement in this phase — exit 5 (exitUnsupported), not a gate decline (the
		// gate is on) and not the invocation's own failure. It refuses by name, never a silent no-op.
		if errors.Is(err, component.ErrAsyncNotImplemented) {
			return 0, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		// **Added for symmetry, and UNREACHABLE from outside today** — said plainly rather than
		// presented as covered. `ErrUnsupportedForm` is raised while binding a component, and no
		// committed fixture reaches it through a public entry point: the test that exercises it
		// calls `walkComponent` directly with a stub host. The table in `componenterrclass_test.go` reaches the
		// sentinel by two other routes, both at decode, #957's by-name refusal and #1636's unmodeled type
		// form, and says why that does not cover this
		// binding-stage producer. Until #1596 this sentence said the table marked the row unreachable, which
		// stopped being true when #957 made it live.
		//
		// It is still written, because the alternative is three entry points that agree only by
		// coincidence of which refusals happen to be reachable this month. When a fixture does
		// reach it, the row stops being unreachable and the assertion costs nothing to add.
		if errors.Is(err, component.ErrUnsupportedForm) {
			return 0, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		// A core module using a proposal with no gate, refused by name at decode (#1120). It crossed this door
		// unclassified, as "malformed reference type: 0x65".
		if errors.Is(err, bin.ErrUnimplementedProposal) {
			return 0, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		return 0, err
	}
	defer in.Close()
	// The code is the guest's exit, or 1 for a run returning err, or 0 (ADR 0120). An exit unwinds the guest
	// and arrives here as a code, never as a trap, so `process::exit(7)` is exit 7 with no diagnostic.
	//
	// NEUTER: return 0 for the code, and cmd/burroughs's TestRunAComponentsExitIsTheProcesssExit exits 0 for
	// both of its guests.
	code, err := in.CallRun()
	if err != nil {
		return 0, publicRunTrap(err) // a trap is this package's *Trap, so the CLI exits 4 (#1084)
	}
	return code, nil
}

// LoadComponent loads a component against this configuration and returns it for [Component.Call],
// the capability-carrying twin of the bare [LoadComponent].
//
// # What it is for
//
// The bare [LoadComponent] hard-codes discarded output and no argv, so a component that prints
// through [Component.Call] writes **nowhere** and cannot be given arguments. [ComponentConfig.Run]
// threads those capabilities but only for `wasi:cli/run`, and it moves no values. This is the gap
// between them: configured streams *and* value calls.
//
// # The defaults are Run's, exactly
//
// `nil` Stdout and Stderr **discard**; a `nil` Stdin is an empty stream; `Args`, `Features`,
// `InheritNetwork`, `AllowNameLookup`, `AllowHTTP` and `Preopens` are passed as given. That is not a choice made here — it is the same handling
// [ComponentConfig.Run] performs, because two methods on one configuration must mean the same thing
// by that configuration. `TestAZeroConfigComponentWritesNowhereThroughBothPaths` holds them equal by
// driving both.
//
// **A zero-value configuration still sends output nowhere**, and that is deliberate rather than an
// oversight inherited from the bare form: a component embedded in someone's program should not write
// to that program's terminal unless the embedder hands it a writer. [ComponentConfig]'s own
// documentation records where these defaults differ from [WASIP1Config]'s.
//
// # Refusals
//
// Three classifications, which is **one more than either existing path performs** and the reason is
// that this method is the only one that can meet all three: it loads (so a form this engine does not
// model is reachable, as in the bare [LoadComponent]) *and* it resolves features (so the async tier's
// unimplemented execution is reachable, as in [ComponentConfig.Run]).
//
//	gate off, well-formed component  -> ErrGated
//	form this engine does not model  -> ErrUnsupported
//	async on, execution not built    -> ErrUnsupported
//
// Each is refused **at load**, which is the earliest point any of them can be known. So is a negative
// MaxInstanceTasks, by an error that names the field and wraps none of these, since it is the
// configuration's and not the component's.
func (c ComponentConfig) LoadComponent(wasm []byte) (*Component, error) {
	if !componentsEnabled() {
		return nil, fmt.Errorf("%w: gate:components is off in this build (%s=0); unset it to load a "+
			"component (the gate is on by default as of the 2026-09-11 flip)",
			ErrGated, componentsGateEnv)
	}
	if err := c.checkMaxInstanceTasks(); err != nil {
		return nil, err
	}
	env, err := c.hostEnv()
	if err != nil {
		return nil, err
	}
	stdout, stderr := c.Stdout, c.Stderr
	if stdout == nil {
		stdout = io.Discard
	}
	if stderr == nil {
		stderr = io.Discard
	}
	// **The writers are shared by every instance of this Component** (ADR 0137): its own, and each [Component.Handler]
	// serves a request on. One lock serialises their writes, so an embedder's writer is never written by two at once.
	// The lock is the host's own type since ADR 0159, so the host can tell whether a write of the pair can block, and
	// make one that can off the agent, where Close ends it (`component.SerialWriters`).
	sout, serr := component.SerialWriters(stdout, stderr)
	stdout, stderr = sout, serr
	host := func(stdin io.Reader) *component.Host {
		h := component.NewHost(stdout, stderr, stdin)
		h.Args = c.Args
		// NEUTER, run: drop this line, and TestComponentEnvReachesBothConfiguredPaths' LoadComponent granted row reads
		// env-check 1, granted nothing, where env-pairs.reading has 0.
		h.Env = env
		h.InheritNetwork = c.InheritNetwork
		// NEUTER: drop this line, and TestAllowNameLookupReachesBothConfiguredPaths' LoadComponent row is denied.
		h.AllowNameLookup = c.AllowNameLookup
		// NEUTER, run: drop this line, and TestAllowHTTPReachesBothConfiguredPaths' LoadComponent granted row (and only
		// it) prints HttpRequestDenied.
		h.AllowHTTP = c.AllowHTTP
		// NEUTER, run: drop this line, and TestPreopensReachBothConfiguredPaths' LoadComponent granted row reads 0,
		// granted nothing, and TestAPreopenThatIsNotADirectoryFailsTheRun's LoadComponent succeeds.
		h.Preopens = c.hostPreopens()
		return h
	}
	feats, ferr := resolveFeatures(c.Features, pathComponent)
	if ferr != nil {
		return nil, ferr
	}
	// **Loaded once, from bytes this Component owns, and every instance is walked from that loaded form** (ADR 0141):
	// its own, and each one Handler's pool serves a request on. Its core modules alias the clone and not the caller's
	// slice, so an embedder writing to wasm afterwards reaches no instance.
	//
	// NEUTER, run: load from wasm in place of own, here and in LoadComponent, and
	// TestAComponentsInstancesShareItsLoadedFormAndNotItsState's instance made after the caller's slice is cleared reads
	// its memory word as 0.
	own := bytes.Clone(wasm)
	loaded, err := component.LoadWithFeatures(own, feats)
	var in *component.Instantiated
	if err == nil {
		in, err = loaded.Instantiate(host(c.Stdin))
	}
	if err != nil {
		// A gated core module (#1596), first — see ComponentConfig.Run.
		if errors.Is(err, bin.ErrFeatureDisabled) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// #1162's two verdicts, #1134's canon option, and ADR 0177's validator — see ComponentConfig.Run.
		if errors.Is(err, component.ErrCoreModuleInvalid) || errors.Is(err, component.ErrCanonOptionInvalid) ||
			errors.Is(err, component.ErrComponentInvalid) {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if errors.Is(err, component.ErrCoreModuleDeclined) {
			return nil, fmt.Errorf("%w: %w", ErrDeclined, err)
		}
		if errors.Is(err, component.ErrAsyncGated) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// `gate:cm-threads`, both arms — see ComponentConfig.Run for why the dependency case is also a
		// gate decline rather than an unsupported form.
		if errors.Is(err, component.ErrCMThreadsGated) || errors.Is(err, component.ErrCMThreadsNeedsAsync) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		if errors.Is(err, component.ErrUnsupportedForm) {
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		if errors.Is(err, bin.ErrUnimplementedProposal) { // #1120, as ComponentConfig.Run
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		if errors.Is(err, component.ErrAsyncNotImplemented) {
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		return nil, err
	}
	// Each instance a request is served on is this configuration's, with an empty stdin: two instances reading one
	// reader would split it between them (ADR 0137). It is walked from the loaded form, so it decodes and validates
	// nothing (ADR 0141).
	//
	// NEUTER, run: make them on a bare host instead, and TestHandlerInstancesTakeTheComponentsConfiguration's granted
	// row reads "send: err ErrorCode::HttpRequestDenied".
	// NEUTER, run: make them with `component.InstantiateWithHostFeatures(own, host(nil), feats)` again, a load per
	// spawn, here and in LoadComponent, and both of TestAComponentsInstancesShareItsLoadedFormAndNotItsState's rows fail
	// at the shared loaded form.
	return &Component{in: in, ceiling: c.MaxInstanceTasks, spawn: func() (*component.Instantiated, error) {
		return loaded.Instantiate(host(nil))
	}}, nil
}

// IsComponent reports whether wasm is a WebAssembly component rather than a core module: it reads the
// 8-byte preamble's layer field (a component is layer 1, a core module layer 0), mirroring
// [IsWASIP1Command]'s fact-based detection without instantiating. Bad magic or a short header is
// `(false, err)`; the caller decides whether that is "not a component" or a failure to surface —
// `burroughs run` takes the former and lets a real load classify the bytes.
func IsComponent(wasm []byte) (bool, error) {
	if len(wasm) < 8 || string(wasm[0:4]) != "\x00asm" {
		return false, fmt.Errorf("burroughs: not a wasm binary (bad magic)")
	}
	layer := binary.LittleEndian.Uint16(wasm[6:8])
	return layer == 1, nil
}

// Component is a loaded, instantiated WebAssembly component whose exports an embedder can call with
// values — [ADR 0085]'s surface, landing with the `Call(ctx, …)` signature its amendment 1 approved.
//
// It mirrors [Instance] for core modules, and the asymmetry between them is deliberate and stated in that
// amendment: `Instance.Call(name, args...)` takes **no** context and is not changing, because it is
// released surface and adding a parameter would break every embedder to serve a path it does not have.
// So the component call carries a context and the core call does not. That is a real inconsistency in the
// public surface, accepted knowingly, and it was cheap only because `Component.Call` had not shipped.
//
// # Concurrent calls
//
// A Component may be called from several goroutines at once, and the calls are all in flight together,
// but **they execute one at a time**: a call runs guest code until it suspends — waits on a subtask, for
// instance — and only then can another call into the same Component run. That is the component model's
// own rule; its reference runs one thread at a time. An embedder that wants guest code executing in
// parallel uses separate Components, one per goroutine that needs it.
//
// This changed with [ADR 0101]: before it, two concurrent calls to a sync-lifted export executed in
// parallel over one unshared memory, which the model never permits and which raced on guest memory
// (#975). A call waiting for the instance to finish another one is cancellable through its context
// until it starts.
//
// [ADR 0085]: https://github.com/scttfrdmn/burroughs/blob/main/docs/decisions/0085-the-public-component-api-surface-a-new-component-value-type-resource-handles-first-class-and-wit-typed-constructors.md
// [ADR 0101]: https://github.com/scttfrdmn/burroughs/blob/main/docs/decisions/0101-a-component-instance-executes-one-task-at-a-time-through-a-run-slot-released-only-where-the-reference-suspends.md
type Component struct {
	in *component.Instantiated

	// spawn makes another instance of this component, with its configuration and an empty stdin, for
	// [Component.Handler] to serve a request on (ADR 0137). srv is that handler's pool, made at the first call of
	// Handler and closed by Close; guarded by mu. ceiling is its configuration's MaxInstanceTasks, 0 for the bare
	// [LoadComponent], which the pool reads as the default of one (ADR 0148).
	spawn   func() (*component.Instantiated, error)
	srv     *component.HTTPServer
	ceiling int

	// mu guards `closed` and the `active` increment, which must be atomic *together*: a Call that read
	// "not closed" and then incremented after Close had started counting would be a call Close does not
	// wait for.
	mu     sync.Mutex
	closed bool

	// active counts Calls in flight. A plain counter rather than a `sync.WaitGroup`, because `Wait` is
	// unbounded and Close's wait is bounded — see Close for why that bound exists.
	active int

	// traps converts the engine's traps to this package's, once each (#1084). Once, so the trap a call
	// returns and the trap a later call's ErrInstanceLocked wraps are the same *Trap: errors.Is(err2, err1)
	// holds. Guarded by mu.
	traps map[*interp.Trap]*Trap
}

// publicTrap converts the engine trap inside err to this package's *Trap, at the public boundary, as the core
// path's publicError does (#1084). A lockdown refusal keeps its sentinel and wraps the converted trap. It returns
// nil for an error with no engine trap in its chain.
func (c *Component) publicTrap(err error) error {
	var t *interp.Trap
	if !errors.As(err, &t) {
		return nil
	}
	c.mu.Lock()
	p, ok := c.traps[t]
	if !ok {
		if c.traps == nil {
			c.traps = map[*interp.Trap]*Trap{}
		}
		p = &Trap{Reason: t.Reason}
		c.traps[t] = p
	}
	c.mu.Unlock()
	if errors.Is(err, component.ErrInstanceLocked) {
		return fmt.Errorf("%w: %w", ErrInstanceLocked, p)
	}
	return p
}

// publicRunTrap is publicTrap for a one-shot run, which has no Component to remember the conversion on. A lockdown
// refusal whose cause is no engine trap is mapped as [Component.Call] maps it (publicLocked).
func publicRunTrap(err error) error {
	var t *interp.Trap
	if !errors.As(err, &t) {
		if errors.Is(err, component.ErrInstanceLocked) {
			return publicLocked(err)
		}
		return err
	}
	p := &Trap{Reason: t.Reason}
	if errors.Is(err, component.ErrInstanceLocked) {
		return fmt.Errorf("%w: %w", ErrInstanceLocked, p)
	}
	return p
}

// publicLocked maps a lockdown refusal whose cause is no engine trap: a host function's failure, or a cross-component
// callee's decline or engine error (ADR 0186). It keeps the sentinel and wraps the cause. A decline's cause is
// [ErrUnsupported] too, so a reader of the CLI's code acts on the cause, as its lockdown arm says.
//
// NEUTER, run: wrap ErrInstanceLocked alone, as before, and TestADeclineLockIsUnsupportedAtTheBoundary's two decline
// rows find no ErrUnsupported.
func publicLocked(err error) error {
	if errors.Is(err, component.ErrUnsupportedForm) {
		return fmt.Errorf("%w: %w: %w", ErrInstanceLocked, ErrUnsupported, err)
	}
	return fmt.Errorf("%w: %w", ErrInstanceLocked, err)
}

// componentCloseBound is how long [Component.Close] waits for in-flight calls to finish cancelling
// before tearing down anyway.
//
// A guest is not obliged to cooperate: it can ignore `TASK_CANCELLED` and keep yielding, or sit in a host
// import that never returns. So the wait is bounded for `liftParkBound`'s reason one level out — *a wait
// that cannot be satisfied must end in a verdict* — and reaching the bound is reported as a **named
// outcome** rather than silently tearing down or hanging. A `var` so a witness can shorten it; a test
// that waited the real bound to see the bound is a test nobody runs.
var componentCloseBound = 5 * time.Second

// LoadComponent loads and instantiates a component, returning a handle whose exports can be called.
//
// It mirrors [Instantiate]/[Instance], which is what ADR 0085 commits to in those words. Streams and
// arguments are the zero configuration — stdout and stderr discarded, stdin empty.
//
// **For configured streams or argv, use [ComponentConfig.LoadComponent]**, the capability-carrying
// twin. It takes the same defaults this method does, so moving to it changes nothing until a field is
// set. (This paragraph said the twin was "a further exported name and this release ships only what
// was stamped" until that twin landed.) [ComponentConfig.Run] remains the path for running
// `wasi:cli/run` rather than calling exports.
//
// A component using a proposal whose gate is off is refused as [ErrGated]; one whose form this engine
// does not model, as [ErrUnsupported]. Both are refused **at load**, which is the earliest point either
// can be known.
func LoadComponent(wasm []byte) (*Component, error) {
	if !componentsEnabled() {
		return nil, fmt.Errorf("%w: gate:components is off in this build (%s=0); unset it to load a "+
			"component (the gate is on by default as of the 2026-09-11 flip)",
			ErrGated, componentsGateEnv)
	}
	// Loaded once from this Component's own bytes, as ComponentConfig.LoadComponent loads (ADR 0141). The decode's
	// feature set is the default one read here, for its own instance and every one Handler's pool makes: until ADR 0141
	// each pool instance read the default again when it decoded.
	own := bytes.Clone(wasm)
	loaded, err := component.Load(own)
	var in *component.Instantiated
	if err == nil {
		in, err = loaded.Instantiate(component.NewHost(io.Discard, io.Discard, nil))
	}
	if err != nil {
		// A gated core module (#1596), first — see ComponentConfig.Run.
		if errors.Is(err, bin.ErrFeatureDisabled) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// #1162's two verdicts, #1134's canon option, and ADR 0177's validator — see ComponentConfig.Run.
		if errors.Is(err, component.ErrCoreModuleInvalid) || errors.Is(err, component.ErrCanonOptionInvalid) ||
			errors.Is(err, component.ErrComponentInvalid) {
			return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
		}
		if errors.Is(err, component.ErrCoreModuleDeclined) {
			return nil, fmt.Errorf("%w: %w", ErrDeclined, err)
		}
		// The same classification [ComponentConfig.Run] performs, for the same reason: `gate:async` is a
		// distinct gate from `gate:components` and a component refused by it is **well-formed**, so it
		// crosses as ErrGated rather than as a malformedness this boundary would be manufacturing
		// (grave #301).
		if errors.Is(err, component.ErrAsyncGated) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		// `gate:cm-threads`, both arms — see ComponentConfig.Run.
		if errors.Is(err, component.ErrCMThreadsGated) || errors.Is(err, component.ErrCMThreadsNeedsAsync) {
			return nil, fmt.Errorf("%w: %w", ErrGated, err)
		}
		if errors.Is(err, component.ErrUnsupportedForm) {
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		if errors.Is(err, bin.ErrUnimplementedProposal) { // #1120, as ComponentConfig.Run
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		// **This classification was missing, and the error crossed unwrapped.** Measured through
		// this entry point with the committed `p3async-cancel` fixture and `gate:async` on: the
		// refusal arrived with no public sentinel, so `errors.Is(err, ErrUnsupported)` was false
		// and a CLI reading it fell to the catch-all exit code instead of the named one. The other
		// two entry points classified it; this one did not, which is the whole defect — a boundary
		// whose answer depends on which of three doors you came through.
		if errors.Is(err, component.ErrAsyncNotImplemented) {
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		return nil, err
	}
	return &Component{in: in, spawn: func() (*component.Instantiated, error) {
		return loaded.Instantiate(component.NewHost(io.Discard, io.Discard, nil))
	}}, nil
}

// Exports returns the names of this component's callable exports, sorted, in exactly the form
// [Component.Call] accepts.
//
// # Why this exists
//
// Without it an embedder has to know the names in advance, and the export grammar makes that worse
// rather than better: a name is either bare or `interface#function`, and nothing in the artifact tells
// a caller which form a given component wants. [Instance] has had this since it shipped; a component
// is the surface where guessing is harder.
//
// # What is in the list, and what is not
//
//	Call(ctx, name, …)   // every name returned here resolves
//
// A top-level exported function appears by its bare name; a function inside an exported interface
// appears as `interface#function`. **An exported interface's own name does not appear**, because
// naming one is refused — it is an instance, not a function — and a list of names must not contain a
// string that cannot be called. `TestExportsNamesEveryCallableAndNothingElse` holds that by **calling
// every name this returns** rather than by comparing two lists, which is the only way the list and
// the resolver cannot drift apart.
//
// Sorted, because a map's iteration order is not a fact about the component and an embedder printing
// these for a human should not see them shuffle. A fresh slice each call, so writing to the result
// cannot reach the engine's own view.
//
// # Scope
//
// Names only. An export's **type** is a further method when something needs it, and adding one does
// not change this signature — the A-then-D shape ADR 0085 uses for the value constructors: the total
// form first, never instead of.
func (c *Component) Exports() []string {
	return c.in.ValueExportNames()
}

// Call invokes an exported function with component values and returns its results.
//
// # Naming
//
// A **bare** name addresses a top-level exported function: `Call(ctx, "run", …)`. A function inside an
// exported interface is addressed `interface#function`: `Call(ctx, "wasi:cli/run@0.3.0#run", …)`. Naming
// an interface without a function refuses and says which form to use.
//
// **A bare name is never resolved by searching the interfaces**, and that is a decision rather than an
// omission: a search picks one silently when two interfaces export the same function name, and an
// embedder cannot tell which it got. The grammar is the same one the import side uses, where a
// world-level function import is registered under its own name.
//
// # Cancellation
//
// Cancelling ctx cancels the running task: the engine delivers the component model's cancelled event, the
// guest runs its own cancellation path, and the call returns [ErrCancelled] — from a task that **ended**,
// not from an abandoned wait. A call that completes before the cancellation takes effect returns its
// result normally.
//
// # Value scope
//
// `u32`, `string`, `list` and `record` cross the boundary, constructed with [ComponentU32],
// [ComponentString], [ComponentList] and [ComponentRecord]. A `tuple` arrives as a record, because
// that is what the Canonical ABI despecializes it to.
//
// An argument or result of any **other** kind is refused **by name** as [ErrUnsupported], naming the
// kind. `variant`, `flags` and resource handles do not cross, and `option`, `enum` and `result`
// despecialize to `variant`, so they do not either — each arrives when a guest needs one (ADR 0085's
// guest-driven rule). Those are listed in `CHANGELOG.md`'s known limits for the release that shipped
// this surface.
//
// (This paragraph read *"This release carries `u32` only"* until the slice that added the two methods
// above. It was true when ADR 0096 stamped it — point 5, *"first merge carries `u32` only"* — and ADR
// 0097 superseded that point without this godoc being revisited. A doc comment on a public method is
// where a stranger reads what the method accepts, so a stale one there is worse than a stale note in
// a changelog.)
func (c *Component) Call(ctx context.Context, name string, args ...ComponentValue) ([]ComponentValue, error) {
	if ctx == nil {
		// A nil context is a programming error, and saying so beats substituting Background: an embedder
		// who passed nil believes they can cancel this call, and silently giving them a call that cannot
		// be cancelled is the quietly-wrong outcome.
		return nil, fmt.Errorf("%w: Call needs a non-nil context; use context.Background() for a call "+
			"that is not cancellable", ErrUnsupported)
	}
	// The closed check and the in-flight increment happen under one acquisition (ADR 0096's ruling):
	// separately, a call that read "not closed" and incremented after Close had taken its count would be
	// a call Close never waits for — torn down mid-flight with its caller told nothing useful.
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil, fmt.Errorf("%w: %q was not called", ErrComponentClosed, name)
	}
	c.active++
	c.mu.Unlock()
	defer func() {
		c.mu.Lock()
		c.active--
		c.mu.Unlock()
	}()

	in := make([]canon.Value, 0, len(args))
	for i, a := range args {
		cv, err := a.toCanon()
		if err != nil {
			return nil, fmt.Errorf("argument %d: %w", i, err)
		}
		in = append(in, cv)
	}

	res, err := c.in.CallValuesCtx(ctx, name, in...)
	if err != nil {
		// A trap reaches the host as this package's *Trap (#1084), including the trap a lockdown refusal wraps
		// (#1040), so errors.As(err, &trap) works for a component call as it does for a core one.
		if pe := c.publicTrap(err); pe != nil {
			return nil, pe
		}
		// A lockdown refusal whose cause is no engine trap (a host function's failure, or a callee's decline or
		// engine error, ADR 0186) keeps its sentinel.
		if errors.Is(err, component.ErrInstanceLocked) {
			return nil, publicLocked(err)
		}
		// The engine's cancellation sentinel becomes the public one. Wrapped rather than replaced so the
		// engine's own message — which names the park or the entry wait it ended at — survives for a
		// reader, while `errors.Is(err, ErrCancelled)` is what an embedder matches on.
		if errors.Is(err, component.ErrCancelled) {
			return nil, fmt.Errorf("%w: %w", ErrCancelled, err)
		}
		if errors.Is(err, component.ErrUnsupportedForm) {
			return nil, fmt.Errorf("%w: %w", ErrUnsupported, err)
		}
		return nil, err
	}

	out := make([]ComponentValue, 0, len(res))
	for i, r := range res {
		pv, cerr := fromCanon(r)
		if cerr != nil {
			return nil, fmt.Errorf("result %d: %w", i, cerr)
		}
		out = append(out, pv)
	}
	return out, nil
}

// Close cancels every call still running, waits a bounded time for them to finish cancelling, and
// releases the component's engine threads and host state.
//
// Approved on the #858 review (ADR 0096's ruling), with that behaviour stated rather than left to the
// implementation:
//
//   - **Cancel, then tear down.** In-flight callers get [ErrCancelled] from tasks that *actually ended* —
//     the guest runs its own cancellation path, so its destructors fire. Tearing down first would end the
//     same tasks without that, which is how a cancellation and an abandonment become indistinguishable.
//   - **The wait is bounded**, and reaching the bound returns [ErrCloseIncomplete] rather than hanging or
//     tearing down silently. A guest can ignore a cancellation; `Close` cannot be made to wait on one
//     that does.
//   - **Calls after Close return [ErrComponentClosed]**, not a refusal from deeper in the engine about an
//     instance that no longer exists.
//
// Close is **idempotent**: a second call returns nil without re-tearing down. An embedder who defers it
// and also calls it on an error path should not have to track which ran.
//
// **It closes the [Component.Handler] too** (ADR 0137), after its own calls and within the same bound: every request
// still being served has its task cancelled, its bodies let go and its instance closed, and a request after Close is
// answered with the handler's 500 page. Reaching the bound there is [ErrCloseIncomplete] as well.
//
// **A call parked in a host wait is ended at the wait** (contract §5 H-3, ADR 0158 and ADR 0159). These waits watch
// the call's cancellation as well as the host object: a stdio write to a writer that can block, a WASI 0.2 stdin read,
// a WASI 0.3 `open-at` of a FIFO, and a sync `subtask.cancel`. The object's own Write, Read or open is left running
// until it returns. **One case is named rather than ended** (contract §2 T-5.4). A path that `Stat`s as a regular file
// or a directory, and is swapped for a FIFO before its `open-at`, is opened on the agent's thread. If Close comes while
// that open waits, Close waits out its bound and returns [ErrCloseIncomplete]. That is ADR 0158's swap window.
func (c *Component) Close() error {
	c.mu.Lock()
	if c.closed {
		c.mu.Unlock()
		return nil
	}
	// Set **before** cancelling, so no new call can join the set Close is about to wait for. The order is
	// the whole of the guard: cancelling first would leave a window in which a fresh Call starts against
	// an instance that is already being torn down.
	c.closed = true
	srv := c.srv
	c.mu.Unlock()

	c.in.CancelAll()

	// A bounded wait on a real condition, polled rather than signalled.
	//
	// **No goroutine**, deliberately: the obvious shape is `go func() { wg.Wait(); close(done) }()` with
	// a `select` on a timer, and that would be a new goroutine site — which the goroutine census
	// (`TestEveryEngineGoroutineIsAtASiteADecisionAuthorises`) admits only behind its own decision doc,
	// and which *leaks* on the bound path, because the waiter stays blocked on calls that never finish.
	// A poll on a teardown path costs a millisecond of granularity and nothing else.
	deadline := time.Now().Add(componentCloseBound)
	incomplete := false
	for {
		c.mu.Lock()
		remaining := c.active
		c.mu.Unlock()
		if remaining == 0 {
			break
		}
		if time.Now().After(deadline) {
			incomplete = true
			break
		}
		time.Sleep(time.Millisecond)
	}

	// Teardown runs on **both** paths. A bound reached is not a reason to leak the instance — it is a
	// reason to say so, which the returned error does.
	c.in.Close()
	// NEUTER, run: skip this, and TestComponentCloseClosesItsHandler's held response is still open after Close, its read
	// ended by the guard's deadline.
	if srv != nil && !srv.Close(deadline) {
		incomplete = true
	}
	if incomplete {
		return fmt.Errorf("%w: gave up after %s; the guest did not finish its cancellation",
			ErrCloseIncomplete, componentCloseBound)
	}
	return nil
}

// Handler serves this component's `wasi:http/handler@0.3` export as an [http.Handler] (ADR 0137): each request is a
// call of its `handle`, given the request and answered with the response the guest returns. The embedder owns the
// listener, TLS and timeouts, through whatever [http.Server] it serves the handler with.
//
// # What a request is
//
// A request crosses as an own `request`: its method; its target's path and query; its scheme and authority only
// for an absolute-form target, as `wasmtime serve` hands them; its headers, lowercased, sorted, immutable and without
// the names `wasi:http` forbids (`host`, `connection`, `keep-alive`, `transfer-encoding` and the rest); and its body,
// a stream the guest reads as the client sends it, with its trailers at the end.
//
// # What the response is
//
// The guest's status and headers are written, and flushed, when `handle` returns: before its body, which it may go
// on writing after it has returned, and which is copied to the client as it arrives, flushed after every read. Its
// trailers are sent when the request's `TE` header names `trailers`, as hyper sends them.
//
//   - **An `error-code`, a trap before the answer, or a component that cannot be instantiated** is answered with a
//     fixed 500 page, `text/html`, that names no error: wasmtime's, with `burroughs` in it.
//   - **A trap after the answer** ends the body with what was written and no trailers, as `wasmtime serve` does; the
//     truncation is not marked.
//   - **Trailers the guest resolves as an error** cut the connection before the body ends.
//   - **A client that goes away** does not cancel the guest: a handler still running runs on and its answer is
//     dropped, and one writing its body is told its reader has gone.
//
// # Instances, and concurrency
//
// **At the default, each request runs on an instance of its own**, walked from this component's one loaded form with
// its configuration (ADR 0141), never on the instance [Component.Call] reaches. An instance is reused for a later
// request only once its earlier request's task has exited cleanly, so a request never enters an instance whose last
// task has returned and not exited, and a trap ends only the instance it happened on. Requests therefore run in
// parallel, one per instance, as many as the embedder's server admits; a request may see state an earlier one on the
// same instance left, as under wasmtime's default reuse. Up to 16 idle instances are kept for the next requests. Every
// instance writes to the configured Stdout and Stderr, one write at a time, and reads an empty stdin.
//
// **With [ComponentConfig.MaxInstanceTasks] above one**, an instance takes up to that many requests at once, each
// counted until its task exits (ADR 0148). A request joins an instance already serving only when every task in that
// instance is parked, waiting on an event rather than running or about to run, as `wasmtime serve` admits one; it
// otherwise takes an idle instance or a new one. Tasks of one instance never run in parallel, so a burst of requests
// that compute is still spread across instances, while requests that wait, such as long polls, share one. A task that
// fails, by a trap, a cancellation or a client gone mid-body, retires its instance: it takes no new request, and is
// closed once the requests already in it have ended. A trap fails every task sharing the instance. Above one, a task
// parked in an instance that can take another request does not reach its park's bound before Close, since the next
// request may be what it waits for. **Setting the ceiling above one asserts the guest supports it**: see
// [ComponentConfig.MaxInstanceTasks] for the guests known not to, and why an unknown guest's failure may be silent.
//
// # What it does not do
//
//   - **`wasi:cli/run` is never called**, as `wasmtime serve` never calls it. A component that exports no
//     `wasi:http/handler@0.3.x#handle` is not refused here, since Handler has no error to return: every request is
//     answered with the 500 page. [Component.Exports] answers the question first, as `burroughs serve` asks it.
//   - A response whose body is a stream the host produces, such as a request's body handed straight back, needs a
//     host-to-host copy that is not built, and is answered with the page.
//
// Handler returns the same handler each time. [Component.Close] closes it; a request after Close is answered with
// the page.
func (c *Component) Handler() http.Handler {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.srv == nil {
		// NEUTER, run (2026-11-30, darwin/arm64): pass 1 for the ceiling, and TestAHandlerAtTwoPairsTwoTasksInOneInstance
		// fails at its hang guard, "no request joined the first's instance within 1m0s: 883440 refused at the door".
		// (cmd/burroughs' TestServeSharesAnInstanceUpToItsCeiling was this neuter's witness, through a timed sample.)
		c.srv = component.NewHTTPServer(c.spawn, c.in.HTTPHandlerExport(), c.ceiling)
		if c.closed {
			c.srv.Close(time.Now())
		}
	}
	return c.srv
}
