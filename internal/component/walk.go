// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"strings"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/interp"
)

// The instantiation walk (ADR 0084's instantiation clause, PR B.2). It walks the definition stream in
// index order, growing the resolved index spaces, so each reference resolves against exactly the
// definitions that precede it. A real core module is instantiated through the core interpreter with a
// resolver that supplies its imports from earlier instances' exports (by reference) and canon-lowered
// funcs (a refusing stub host, typed from the importing module's own declaration). A synthetic
// inline-export instance is a projection over already-defined entries and does no interpreter work.

// ErrUnsupportedForm reports a component-model construct this engine does not model, refused by name at
// whichever stage meets it. All three public entry points — LoadComponent, ComponentConfig.LoadComponent
// and ComponentConfig.Run — map it to the public ErrUnsupported.
//
// # Stages that raise it
//
//   - Decode: the 🧵 shared-everything-threads built-ins (#957), through a threadBuiltinError whose
//     Unwrap returns this sentinel. And the type and name forms the reader does not model (#1636):
//     reader.name, reader.valueBound, reader.declCoreType and valTypeFromOpcode — a name with
//     attributes, an inline value bound, a component or instance type's core type of a form the reader
//     does not decode, and the fixed-length list, map and union valtypes. A nested component type, and
//     an instance type's core types and aliases, were in this list until #1667 modeled them. A byte
//     that is none of Binary.md's forms stays a plain malformedness at each of those sites.
//   - The instantiation walk: walker.step, coreInstanceStep, aliasExport, compExportRef, canonTypeOf —
//     a core instance naming a module that is not there, an alias kind the component space does not
//     carry, an unresolved value kind.
//   - Lift/lower binding and invocation: invokeWith, invokeWithPending, runLiftTask, enterAndInvoke,
//     enterInvokeLowering, bindCrossComponent, and ErrCrossComponentResult.
//   - Value calls: Call, CallValuesCtx, resolveValueExport, lowerFlatArgs, lowerOneArg, liftFlatResult,
//     liftFlatCoreResult, lowerPending, guestAlloc, checkLowerSize — an export that is not callable, a
//     kind the codec does not carry, a string past a lowering limit.
//
// The list was derived by parsing this package's non-test files for every ErrUnsupportedForm identifier
// and grouping by enclosing declaration. It is not machine-checked, so a new stage needs this comment
// amended. It names stages and not sites: the site count it carried until #1636 (49 in 23 declarations)
// had gone stale as sites were added within the stages, so it is no longer kept here.
//
// The Error() text says "unsupported instantiation form", which is narrower than the stages above. It is
// kept because a caller may match on it.
var ErrUnsupportedForm = errors.New("component: unsupported instantiation form")

// ErrCanonOptionInvalid is a canon option the component model's validation rules refuse: a canon lower's
// `realloc` whose core function is not `(i32 i32 i32 i32) -> i32` (#1134 class C). wasm-tools refuses the same
// component with *"canonical option `realloc` uses a core function with an incorrect signature"*. It is checked
// in the walk, where the core function index space is resolved, so it is refused at instantiation, before
// anything runs. The public doors report it as `ErrInvalid`, as they report an invalid core module.
//
// #1314 added more of the canonopt rules. Those that need no resolved space are refused at load: a repeated
// option in canonOpts, and the rest in checkCanonOpts, among them the `async` option on a lift whose function type
// is not async. Those that need the walk are here: the same rule for a lower (refuseAsyncLowerOfSyncType), and the
// type of a lift's `realloc` and `callback` (refuseMistypedLiftOption). Not refused at load, though wasm-tools
// 1.258.0 and wasmtime 49.0.3 refuse each at parse: a `post-return` whose type does not match the lift's flattened
// results; a lift's core function whose type is not `flatten_functype` of its component type; and a `memory` or
// `realloc` that a string or list in the signature requires, which is refused only when an argument needs it.
//
// A `realloc` that is a host function has a valid type and is not refused here. The spec allows it, and this
// engine cannot call one, so `CanonCaller.Realloc` reports it as unsupported when it is reached.
var ErrCanonOptionInvalid = errors.New("component: canon option is invalid")

// coreDef is a resolved core index-space entry: a real extern (a core instance's export, or an aliased
// core export — carried by reference), or a canon-lowered stub whose core type is deferred to the
// module that imports it (materialized in the resolver from that module's declaration, since B.2 does
// not model component function types).
type coreDef struct {
	extern interp.Extern
	stub   bool
	// inst and name let a canon lift invoke an aliased core func through its owning instance
	// (interp exposes invocation only by export name, so the alias's name is retained).
	inst *interp.Instance
	name string
	// lowerName is the wasi identity ("module::export") of a canon-lowered func — the host resolves it
	// to a real marshaling impl (PR C) or, absent one, the refusing stub.
	lowerName string
	// lowerSig is that lower's component signature, resolved through this component's own import that the
	// lowered func came from (lowerSignatureOf, #1257), so a nested component's lower has one too. nil when it
	// does not resolve.
	lowerSig *FuncType
	// lowerCallee is the component func a canon lower targets when that func is a REAL definition rather
	// than an unfilled import — which is the guest-to-guest case: a composed sibling's lift (#888).
	//
	// # Why this field had to exist for a cross-component call to be possible at all
	//
	// `lowerName` is a *host-impl lookup key*, and it is derived from `cf.stubName` — so it is populated
	// only when the callee is an import nobody filled. When the callee IS filled, by a sibling's export,
	// the lower used to fall through to a bare `coreDef{stub: true}` with **no record of its callee**, and
	// every impl lookup downstream then ran with an empty key and missed. That is why a composed parent's
	// call refused with `import ::run is not provided (stub host)`: not because the component-level import
	// was unresolved — it resolved fine, to the child's lift — but because the LOWER could only express a
	// host callee.
	//
	// The hole was **sort-agnostic**: the fall-through did not look at `cn.Opts.Async`, so a sync
	// guest-to-guest call was equally unreachable. Nothing exercised either, because the composed
	// artefacts in the tree asserted load and instantiate only.
	lowerCallee *compFunc
	// lowerMem is the memory named in the canon lower's `(memory $m)` option, if any — the memory the
	// marshaling lifts and lowers against, which is not the memory-less trampoline's (ADR 0084). Bound
	// into the canon-ABI adapter so CanonCaller.Read/Write reach the guest arguments.
	lowerMem *interp.Extern
	// lowerRealloc is the core `cabi_realloc` func named in the lower's `(realloc $f)` option, if any —
	// the guest allocator the adapter invokes as agent execution to lower a host-produced list/string
	// (ADR 0084 / §5 H-2 amended). Bound into the adapter so CanonCaller.Realloc can reach it.
	lowerRealloc *interp.Extern
	// lowerEnc is a cross-component lower's `string-encoding` canonopt (#1663), bound into its adapter so every string
	// it reads from or writes to the caller's memory is in that encoding (guestHeap.StringEncoding). "" for utf8.
	lowerEnc string
	// resourceDrop, resourceNew and resourceRep mark the three resource built-ins. resType is the resource type
	// their operand names: a host type (ADR 0117), whose drop is real, or a type a guest defines (ADR 0188), whose
	// three built-ins are. nil for a type the walk resolves to neither, whose drop traps on an index the table does
	// not hold (hostResources.dropUnnamedFunc, #1639) and whose new and rep bind the refusing stub.
	resourceDrop bool
	resourceNew  bool
	resourceRep  bool
	resType      *hostResource
	// async marks a canon lower carrying the `async` canonopt (gate:async 2a-i-A). Its flat ABI is the
	// sync lower's args plus a packed i32 return; it binds to the async-lower adapter (asyncLowerFunc),
	// which executes the sync-resolving arm (2a-i-A) or registers a subtask for the blocking arm (2a-i-B-1).
	async bool
	// asyncBuiltin marks a canon async built-in core func and carries its opcode (gate:async 2a-i-B-2).
	// The waitable-set family (new/join/wait/drop) binds to a Go impl (async_waitset.go); other opcodes
	// are refused at bind by gateAsync and never reach here.
	asyncBuiltin   bool
	asyncBuiltinOp byte
	// asyncBuiltinForm carries the built-in's `async?` operand (`Canon.AsyncForm`) — `subtask.cancel`'s
	// today. It is threaded because the two forms are **different functions**: the model's sync form
	// WAITS for the cancellation to resolve and the async form returns BLOCKED (def:canon_subtask_cancel). Until
	// grave #892 the operand was decoded and discarded, so one impl served both and took the async
	// branch — which a conforming guest's synchronous drop glue cannot handle.
	asyncBuiltinForm bool
	// asyncBuiltinSlot is the static slot index a context.get/set built-in names (its u32 operand,
	// captured at decode into Canon.TypeIdx), or the type index a stream or future built-in names (ADR 0124).
	// Unused by the other async built-ins.
	asyncBuiltinSlot uint32
	// threadBuiltin marks a MODELED 🧵 built-in core func and carries its opcode (ADR 0100 phase 1).
	// Its own pair of fields rather than a reuse of `asyncBuiltin`/`asyncBuiltinOp`, for `Canon.ThreadOp`'s
	// reason: the two families share no opcode space and no gate, and one field for both would let a
	// 🧵 opcode reach the async dispatch.
	threadBuiltin   bool
	threadBuiltinOp byte
	// threadTable is `thread.new-indirect`'s table of entry points, resolved from the canon's `tbl`
	// operand against the core table space at definition time.
	threadTable interp.Extern
	// asyncBuiltinResult is the value type a `task.return` declares (Canon.Result), resolved against the
	// component's type-index space. nil for the empty form, and for every other built-in.
	//
	// It is what lets `task.return` lift its argument **eagerly**, which the model does inside
	// `canon_task_return` (definitions.py:canon_task_return:"result = lift_flat_values(cx, MAX_FLAT_PARAMS,") rather than leaving the flat words for later. The
	// difference is invisible for a `u32` — the value *is* the word — and decisive for anything whose
	// payload lives in guest memory behind a pointer the guest may reuse on resumption.
	asyncBuiltinResult *ValType
	// spawnDoor marks a canon lower of the component spawn door (#1337, ADR 0131), which the resolver binds to the
	// importing core instance's `mstart` rather than to a host table's impl.
	spawnDoor bool
}

func (d coreDef) isStub() bool { return d.stub }

// coreInstance resolves a core instance's exports to core defs by name.
type coreInstance interface {
	export(name string) (coreDef, bool)
}

// realInst wraps an instantiated core module; its exports are carried by reference (Instance.Export).
type realInst struct{ in *interp.Instance }

func (r realInst) export(n string) (coreDef, bool) {
	e, ok := r.in.Export(n)
	if !ok {
		return coreDef{}, false
	}
	return coreDef{extern: e, inst: r.in, name: n}, true
}

// synthInst is an inline-export instance: a projection over already-defined core entries, no
// interpreter work.
type synthInst struct{ exports map[string]coreDef }

func (s synthInst) export(n string) (coreDef, bool) {
	d, ok := s.exports[n]
	return d, ok
}

// walker holds the resolved index spaces as the walk proceeds. Only the spaces the engine resolves this
// slice are kept; the type spaces are not modeled (a canon lift's type is not resolved).
type walker struct {
	c             *Component
	coreInstances []coreInstance
	// coreSpace holds the core index spaces the walk resolves — func (canon lowers/resources as stubs,
	// aliased core funcs), and memory/global/table (aliased core exports, by reference). Each grows in
	// stream order, so an inline export or module import resolves against earlier definitions.
	coreSpace map[Space][]coreDef
	// coreModules is the core-module index space in stream order (coreModuleStep, #1258); nil for an entry this
	// engine does not resolve. parent is the enclosing component's walker, which an outer alias names; nil at the
	// outermost component.
	coreModules []*bin.Module
	parent      *walker
	toClose     []*interp.Instance
	// children are the nested component instances this walker instantiated, whose core instances it adopted
	// into toClose, so `close` can end their parked Threads and schedulers too.
	children []*walker
	// Component-space resolutions (link_component.go): component funcs (canon lifts, func imports,
	// aliased exports), component instances (recursive instantiations, instance imports, aliased
	// exports), and the component index space (componentStep, #1258). host supplies this component's imports.
	compFuncs     []compDef
	compInstances []compDef
	nested        []nestedDef
	host          host
	// wasiHost maps a canon-lowered func's "module::export" identity to a real marshaling impl (PR C.2).
	// A lowered func with no entry here reaches the refusing stub — an unexercised import stays refused.
	// All three tables are keyed by name and compatibility class (`classKey`, an unversioned key being a
	// wildcard) and read through lookupHost (ADR 0115).
	wasiHost map[string]interp.CanonFunc
	// asyncWasiHost is the async-lower impl source (gate:async 2a-i-A), SEPARATE from wasiHost by type so
	// a wrong-source binding is a compile error. An async lower binds through it, not wasiHost, calling the
	// factory with this instance's async table (ADR 0121).
	asyncWasiHost map[string]asyncImplFor
	// streamConsumers maps a class-keyed import identity to a host import that consumes a guest stream
	// (write-via-stream). Threaded like asyncWasiHost; resolverFor binds it with this instance's async table.
	streamConsumers map[string]*streamConsumer
	// resourceSrc is the host's resource types and the imports over them (ADR 0117), threaded like
	// streamConsumers; resolverFor binds a resource method with this instance's hostRes.
	resourceSrc hostResourceSource
	// hostRes is this component instance's table of handles to host resources (ADR 0117). Per-instance, as
	// `async` is: a handle minted for one instance is an index no other instance holds (#1137's R-4).
	hostRes *hostResources
	// typeIdents is the host-resource identity of each entry of the component type index space, in
	// ordinal order ("" for none), which is how a `canon resource.drop` finds the host type it drops.
	typeIdents []string
	// typeRes is, beside it, the guest-defined resource type each entry names, or nil (ADR 0188, typeStep).
	typeRes []*hostResource
	// async is this component instance's async handle table (gate:async 2a-i-B): subtasks and waitable-sets
	// in one index space. The blocking arm of an async lower registers a subtask here; the waitable-set
	// built-ins allocate and consume from it. Per-instance (component-model handles are per-ComponentInstance).
	async *asyncHandles
	// threads is this component instance's component-model Thread table (ADR 0100 phase 1), on the
	// reference's `Table` policy: index 0 reserved, LIFO free list. **A separate table from `async`
	// above, deliberately** — `asyncHandles` nils a freed slot and does not reuse it, with a stated
	// reason and a stated trigger ("when something needs the compaction"); Threads are that trigger,
	// because the committed wasmtime reading measures index reuse as observable guest behaviour.
	threads *threadTable
	// lock is the store lockdown, shared by every walker of one `Instantiated` (lockdown.go, #1040). Set when the
	// walker is made, before any of its guest code runs (ADR 0192's point 8).
	lock *storeLock
	// The spawn door's walk state (spawndoor.go, #1337, ADR 0131). canonMems is every canonical memory option the
	// walk admitted, which an importer of the door must use one of. doorLowered is the first lowered door's
	// identity, "" when the component lowers none. pendingDoors are the doors bound while the core module being
	// linked was resolved, adopted by its instance once it exists; doors are the adopted ones, opened when the walk
	// ends. doorErr is a binding refusal the resolver could only decline, reported by coreInstanceStep.
	canonMems    []interp.Extern
	doorLowered  string
	pendingDoors []*spawnDoor
	doors        []*spawnDoor
	doorErr      error
}

func (w *walker) appendCore(s Space, d coreDef) { w.coreSpace[s] = append(w.coreSpace[s], d) }

// instantiate walks the definition stream and instantiates the component's real core modules. It
// returns the walker (holding the instantiated instances) or refuses by name at the first form it does
// not model. Canon lift, the component instance, and run-reachability are the next increment; this one
// brings p3hello's four core modules up with their imports resolved (by-reference exports; a refusing
// stub host for the canon-lowered wasi funcs).
func (c *Component) instantiate() (*walker, error) {
	w := &walker{c: c, coreSpace: map[Space][]coreDef{}}
	for _, d := range c.Defs {
		if err := w.step(d); err != nil {
			w.close()
			return nil, err
		}
	}
	return w, nil
}

// coreModuleStep grows the core-module index space (#1258): a module section entry is itself, an export the
// module it exports, and an outer alias the enclosing component's module it names. An import is the module its
// argument names, and an alias out of a component instance the module that instance exports (#1668). Any other
// import or alias records nil, which a core instance naming it refuses by name: the outermost component's host
// supplies no core module.
//
// NEUTER, run: drop the outer-alias arm, and TestACoreInstanceNamesItsModuleByIndexSpace's core-module-outer is
// refused as naming an alias this engine does not resolve.
func (w *walker) coreModuleStep(d Def) error {
	var m *bin.Module
	switch d.Section {
	case SectionCoreModule:
		m = w.c.CoreModules[d.Item]
	case SectionExport:
		em, err := exportedEntry(w.c.Exports[d.Item], w.coreModules)
		if err != nil {
			return err
		}
		m = em
	case SectionImport:
		// A core module import is the module its argument names (compArgRef, #1668). The stub host answers an
		// instance for every name, never a module, so at the outermost component it stays nil.
		if cd, ok := w.host(w.c.Imports[d.Item].Name); ok {
			m = cd.module
		}
	case SectionAlias:
		if a := w.c.Aliases[d.Item]; a.Kind == AliasOuter {
			scope := w
			for range a.Count {
				if scope = scope.parent; scope == nil {
					break
				}
			}
			if scope != nil && int(a.Index) < len(scope.coreModules) {
				m = scope.coreModules[a.Index]
			}
		} else if cd, ok := w.instanceExport(a); ok {
			// `(alias export $i "m" (core module $M))`: the module component instance $i exports (exportRef).
			//
			// NEUTER, run: drop this arm, and the lane's linking/unit row 1418 is declined again, naming "an import
			// or alias of a core module this engine does not resolve".
			m = cd.module
		}
	default:
	}
	w.coreModules = append(w.coreModules, m)
	return nil
}

func (w *walker) step(d Def) error {
	if d.Space == SpaceCoreModule {
		return w.coreModuleStep(d)
	}
	switch d.Section {
	case SectionCoreInstance:
		return w.coreInstanceStep(w.c.CoreInstances[d.Item])
	case SectionCanon:
		if d.Space == SpaceCoreFunc {
			// A lower adds a core func the host fills; its wasi identity comes from the component func it
			// lowers (an alias export of an imported instance carries the "module::export" name). The real
			// marshaling impl, or the refusing stub, is chosen in the resolver by that name. Resource
			// built-ins keep the stub (their discipline is Phase 3).
			cn := w.c.Canons[d.Item]
			if err := w.refuse64BitCanonMemory(cn); err != nil {
				return err
			}
			if err := w.refuseSharedCanonMemory(cn); err != nil {
				return err
			}
			if cn.Kind == CanonLower && int(cn.FuncIdx) < len(w.compFuncs) {
				// **A callee that is a real component func is the guest-to-guest case** (#888): a composed
				// sibling's lift, reachable right here and discarded until now. The `stubName != ""` arm
				// below is the host case, and the two are mutually exclusive by construction — a compFunc
				// either names an unfilled import or has a definition.
				//
				// Recorded rather than resolved here, for the same reason the host case records a key
				// rather than an impl: the binding happens in `resolverFor`, where the module's own import
				// type is in hand. What changes is only that the lower no longer forgets its callee.
				if cf := w.compFuncs[cn.FuncIdx].fn; cf != nil && cf.stubName == "" && cf.core.inst != nil {
					if err := refuseAsyncLowerOfSyncType(cn, cf.sig, fmt.Sprintf("func %d", cn.FuncIdx)); err != nil {
						return err
					}
					// The lower's string-encoding is bound into its adapter (#1663), where #1638 refused any but utf8.
					//
					// NEUTER, run: bind "" in its place, and values/transcode.wast:113 and :319 trap reading a utf16 and a
					// latin1+utf16 caller's bytes as utf8, :432 traps on a byte length with utf16's tag bit set, :534 traps
					// `unreachable`, and values/alignment.wast:139 and :171 return where a utf16 and a latin1+utf16 caller's
					// misaligned string must trap.
					realloc, err := w.lowerRealloc(cn)
					if err != nil {
						return err
					}
					w.appendCore(SpaceCoreFunc, coreDef{
						lowerCallee:  cf,
						lowerMem:     w.lowerMemory(cn),
						lowerRealloc: realloc,
						lowerEnc:     cn.Opts.StringEncoding,
						async:        cn.Opts.Async,
					})
					return nil
				}
				if cf := w.compFuncs[cn.FuncIdx].fn; cf != nil && cf.stubName != "" {
					// **The signature is resolved through the func this lower names, in this component** (#1257).
					// Every check below read `w.lowerSignature(cf.stubName)`, which finds the import by the stub's
					// name, and a nested component's stub carries its parent's import name
					// (`test:res/things@0.1.0::make`) while its own import is `things`. So it found nothing,
					// returned nil, and every refusal below skipped silently for a nested lower.
					//
					// NEUTER, run: resolve it by `w.lowerSignature(cf.stubName)` again, and
					// TestANestedLowerIsCheckedAsATopLevelOneIs's nested guest, whose error-code has other labels
					// than the host's, instantiates.
					sig := w.lowerSignatureOf(cn.FuncIdx, cf.stubName)
					if err := refuseAsyncLowerOfSyncType(cn, sig, cf.stubName); err != nil {
						return err
					}
					if err := refuseStringEncoding(cn, sig, cf.stubName); err != nil {
						return err
					}
					// The component spawn door is the engine's, bound to the importer's `mstart` (#1337, ADR 0131),
					// so it is recognised before any host table is asked.
					if isSpawnDoor(cf.stubName) {
						return w.spawnDoorStep(cf.stubName, sig)
					}
					// An unresolved outer type alias (#753) in the lowered signature can never be marshaled —
					// refuse by name at instantiate, for any lower (sync or async), rather than binding a core
					// func over a type the engine did not resolve. Distinct from the unmodeled-kind refusal
					// below (keyed on the sync impl source): this fires regardless of which impl fills it.
					if sigHasUnresolvedAlias(sig) {
						return fmt.Errorf("%w: canon lower of %s carries %s, which this engine does not resolve "+
							"(#753) — refused at instantiate rather than bound over an unresolved type",
							ErrUnsupportedForm, cf.stubName, valKindName(VUnresolvedAlias))
					}
					// The binding refusal (ADR 0084 / #720): an **implemented** lower whose bound
					// signature carries a value kind the codec cannot marshal (record/flags/enum/option/
					// error-context) refuses **by name at instantiate** — the earliest point the impl
					// would marshal one. An *unimplemented* lower is untouched: it refuses at call through
					// the stub (`filesystem-error-code`, result `option`, stays exactly as it is, so the
					// guests keep instantiating). `tuple`/`f32`/`f64` are modeled and refuse at marshal, not
					// here (so `get-environment`'s `list<tuple>` is not refused).
					// Through lookupHost, so a cross-track import (ADR 0115) counts as unimplemented here: it
					// binds a refusal at call, and would never marshal the signature this checks.
					_, implemented, _ := lookupHost(w.wasiHost, cf.stubName)
					if !implemented {
						// A resource method marshals its signature too (ADR 0117), so it is checked alike.
						_, implemented, _ = lookupHost(w.resourceSrc.methods, cf.stubName)
					}
					if implemented {
						if sig != nil {
							if k, bad := unmodeledInSig(sig); bad {
								return fmt.Errorf("%w: canon lower of %s carries %s, which this engine's "+
									"Canonical ABI does not model — refused at instantiate rather than mis-lowered",
									ErrUnsupportedForm, cf.stubName, valKindName(k))
							}
						}
					}
					r := w.resolveHost(cf.stubName, cn.Opts.Async)
					// **A sync lower of an import the host serves only as async is bound, not refused** (ADR 0126,
					// #1268). ADR 0121's choice 5 refused it here by name, and the pin admits it: the caller waits
					// until the callee resolves (def:canon_lower:"thread.wait_until(subtask.resolved)"). wasi-libc's
					// getaddrinfo lowers `resolve-addresses` this way, so the refusal refused every std guest that
					// resolves a name. resolverFor binds it to the blocking sync lower (syncLowerOfAsync).
					//
					// NEUTER: restore the refusal here (r.blocking != nil returning ErrUnsupportedForm), and
					// TestASyncLowerOfAnAsyncImportBlocksOrTrapsByType and TestP3LookupMatchesWasmtime are refused at
					// instantiate.
					//
					// The guest's declaration against the host's (ADR 0118), for every import a host table
					// serves: its handles must be the host's resources, a method's self its own type, and a
					// stream consumer's future payload the type the host lowers the completion at.
					if r.async != nil || r.blocking != nil || r.consumer != nil || r.method != nil || r.sync != nil {
						if err := w.checkHostResources(cf.stubName, sig); err != nil {
							return err
						}
						if r.consumer != nil {
							if err := w.checkConsumerPayload(cf.stubName, sig, r.consumer); err != nil {
								return err
							}
						}
						// An import whose whole type the host declares, wasi:http's (ADR 0135), is checked whole.
						if err := w.checkDeclaredSignature(cf.stubName, sig); err != nil {
							return err
						}
					}
					realloc, err := w.lowerRealloc(cn)
					if err != nil {
						return err
					}
					w.appendCore(SpaceCoreFunc, coreDef{
						lowerName:    cf.stubName,
						lowerSig:     sig,
						lowerMem:     w.lowerMemory(cn),
						lowerRealloc: realloc,
						async:        cn.Opts.Async,
					})
					return nil
				}
			}
			if cn.Kind == CanonResourceDrop {
				// The drop's type operand is a type-space ordinal, resolved here to the host type it names
				// (ADR 0117), so the binding drops a host resource for real, or to the guest type it names (ADR
				// 0188). nil for any other type.
				w.appendCore(SpaceCoreFunc, coreDef{resourceDrop: true, resType: w.hostResourceAt(cn.TypeIdx)})
				return nil
			}
			if cn.Kind == CanonResourceNew || cn.Kind == CanonResourceRep {
				// resource.new and resource.rep are real for a type a guest defines (ADR 0188). The validator admits
				// them only for a type this component defines (validator_res.go), so the type resolves to one here.
				w.appendCore(SpaceCoreFunc, coreDef{
					resourceNew: cn.Kind == CanonResourceNew, resourceRep: cn.Kind == CanonResourceRep,
					resType: w.hostResourceAt(cn.TypeIdx),
				})
				return nil
			}
			if cn.Kind == CanonThreadBuiltin {
				// A MODELED 🧵 built-in binds to a Go impl (ADR 0100 phase 1). `gate:cm-threads` has
				// already had its say in `walkComponent`, so reaching here means both gates admit it.
				// `thread.new-indirect` also names a core table, the table of entry points; it is
				// resolved HERE, at definition time, because the walk defines index spaces in order and
				// the table must already exist for this canon to name it.
				d := coreDef{threadBuiltin: true, threadBuiltinOp: cn.ThreadOp}
				if cn.ThreadOp == 0x27 {
					tabs := w.coreSpace[SpaceCoreTable]
					if int(cn.TableIdx) >= len(tabs) {
						return fmt.Errorf("component: thread.new-indirect names core table %d of %d",
							cn.TableIdx, len(tabs))
					}
					d.threadTable = tabs[cn.TableIdx].extern
				}
				w.appendCore(SpaceCoreFunc, d)
				return nil
			}
			if cn.Kind == CanonAsyncBuiltin {
				// A waitable-set built-in (gate:async 2a-i-B-2) binds to a Go impl; waitable-set.wait
				// carries the memory it stores its event in (the memidx operand, captured into Opts.Memory
				// at decode). Other async built-ins are refused at bind by gateAsync and never reach here.
				// `lowerMem` was already carried for every async built-in, so capturing task.return's
				// canonopts at decode (#903) is what makes the memory reach it — no new plumbing, only a
				// field that had been thrown away. The result type is new, and is resolved here for
				// `liftSignature`'s reason: a top-level VRef is an index-space ordinal.
				//
				// A stream or future built-in's type index rides in asyncBuiltinSlot (ADR 0124): asyncBuiltinFunc
				// resolves it to the element the built-in names, which its end's type is checked against and a copy
				// strides by. Only stream.read's survived the decode, and it bound a refusal of any element but a
				// byte (ADR 0123), which ADR 0124 retires.
				var resultT *ValType
				if cn.Result != nil {
					rt := resolveVal(*cn.Result, w.c.sectionTypeAt(), nil)
					resultT = &rt
				}
				// stream.read's realloc, the only one the decoder keeps for a built-in (ADR 0134), is resolved and
				// type-checked as a lower's is, so a mistyped one is refused here.
				//
				// NEUTER, run: ignore the error, and TestAComponentsMistypedReallocIsRefusedAsInvalid's
				// stream-read-realloc-mistyped row loads at both LoadComponent doors, and Run refuses it for having no run
				// export rather than as invalid.
				realloc, err := w.lowerRealloc(cn)
				if err != nil {
					return err
				}
				w.appendCore(SpaceCoreFunc, coreDef{
					asyncBuiltin:       true,
					asyncBuiltinOp:     cn.AsyncOp,
					asyncBuiltinSlot:   cn.TypeIdx, // context.get/set's static slot, or a stream or future's type (captured at decode)
					asyncBuiltinForm:   cn.AsyncForm,
					asyncBuiltinResult: resultT,
					lowerMem:           w.lowerMemory(cn),
					lowerRealloc:       realloc,
				})
				return nil
			}
			w.appendCore(SpaceCoreFunc, coreDef{stub: true})
		}
		return nil
	case SectionAlias:
		return w.aliasStep(w.c.Aliases[d.Item])
	default:
		// core:module, import, and the SpaceFunc canon lifts / component instance are not resolved by
		// this increment's walk (they are the next one's); they add no core instance to bring up.
		return nil
	}
}

// coreInstanceStep brings up one core instance: a real module instantiation, or a synthetic
// inline-export projection.
func (w *walker) coreInstanceStep(ci CoreInstance) error {
	if !ci.Instantiate {
		exports := make(map[string]coreDef, len(ci.InlineExports))
		for _, e := range ci.InlineExports {
			d, err := w.coreExportRef(e.Sort, e.Idx)
			if err != nil {
				return err
			}
			exports[e.Name] = d
		}
		w.coreInstances = append(w.coreInstances, synthInst{exports: exports})
		return nil
	}
	// **The module is an ordinal of the core-module index space** (#1258), which this read as a position in
	// c.CoreModules, the section's modules alone. An export, import or alias of a core module adds an index
	// too, so `instantiate 2` after an exported module named past the end, or the wrong module.
	//
	// NEUTER, run: index w.c.CoreModules again, and TestACoreInstanceNamesItsModuleByIndexSpace's `instantiate 2`
	// after an exported module is refused as naming module 2 of 2.
	if int(ci.ModuleIdx) >= len(w.coreModules) {
		return fmt.Errorf("%w: core instance names module %d of %d", ErrUnsupportedForm, ci.ModuleIdx, len(w.coreModules))
	}
	m := w.coreModules[ci.ModuleIdx]
	if m == nil {
		return fmt.Errorf("%w: core instance names core module %d, an import or alias of a core module this engine "+
			"does not resolve", ErrUnsupportedForm, ci.ModuleIdx)
	}
	// **A core instance is the walk's, never the loaded form's** (ADR 0141): m is shared by every instance of the
	// component, and the memories, tables and globals made here are this one's.
	//
	// NEUTER, run: keep the first instance made for m on the loaded form and hand it to the next walk, and
	// TestInstancesOfOneLoadedFormShareItAndOwnTheirState and TestAComponentsInstancesShareItsLoadedFormAndNotItsState
	// read one instance's write in another.
	if w.async != nil {
		w.async.starting.Store(true)
	}
	in, trap, err := interp.InstantiateLinked(m, w.resolverFor(m, ci.Args))
	if w.async != nil {
		w.async.starting.Store(false)
	}
	if derr := w.doorErr; derr != nil && err != nil {
		w.doorErr, w.pendingDoors = nil, nil
		return derr // the resolver declined the spawn door's import, and this is why (#1337)
	}
	if err != nil {
		w.pendingDoors = nil
		return fmt.Errorf("component: instantiate core module %d: %w", ci.ModuleIdx, err)
	}
	if trap != nil {
		w.pendingDoors = nil
		return fmt.Errorf("component: instantiate core module %d trapped: %w", ci.ModuleIdx, trap)
	}
	w.toClose = append(w.toClose, in)
	// **A failure instantiation recorded rather than trapped fails it too.** `interp` puts one on `Deferred`,
	// and this read neither it nor anything else: a lowered import's refusal in a start function
	// (ErrUnsupportedForm, then for a sync lower of an async lift) left the component instantiated, with nothing
	// reporting that its start never ran (dont-block-start.wast:24, where wasmtime 49.0.3 traps). Appended to
	// toClose first, so the walk's close on this error closes it.
	//
	// NEUTER, run: drop this check, and TestAStartFunctionsRefusalFailsInstantiation instantiates. Since ADR 0192
	// dont-block-start:24 passes either way: its start's call runs, and the sync tail's trap ends it.
	if derr := in.Deferred(); derr != nil {
		w.pendingDoors = nil
		return fmt.Errorf("component: instantiate core module %d did not complete: %w", ci.ModuleIdx, derr)
	}
	w.coreInstances = append(w.coreInstances, realInst{in: in})
	// The spawn door's importer must export its `mstart` (#1337, ADR 0131), refused here, at link.
	return w.adoptSpawnDoors(in, len(w.coreInstances)-1)
}

// coreExportRef resolves an inline export's core:sortidx to a core def against the matching core space
// (func/memory/global/table), which earlier aliases and canons populated in stream order.
func (w *walker) coreExportRef(s CoreSort, idx uint32) (coreDef, error) {
	space := coreSortSpace(s)
	entries := w.coreSpace[space]
	if int(idx) >= len(entries) {
		return coreDef{}, fmt.Errorf("component: inline export names %s %d of %d", spaceName(space), idx, len(entries))
	}
	return entries[idx], nil
}

// aliasStep resolves a core-export alias (of any core sort) into the matching core space, by reference.
// Component-space aliases feed spaces this walk does not build yet (the next increment's).
func (w *walker) aliasStep(a Alias) error {
	if a.Kind != AliasCoreExport {
		return nil // component-space aliases are the next increment's
	}
	if int(a.InstanceIdx) >= len(w.coreInstances) {
		return fmt.Errorf("component: alias core-export names instance %d of %d", a.InstanceIdx, len(w.coreInstances))
	}
	d, ok := w.coreInstances[a.InstanceIdx].export(a.Name)
	if !ok {
		return fmt.Errorf("%w: alias core-export %q not found in instance %d", ErrLinkRefused, a.Name, a.InstanceIdx)
	}
	w.appendCore(coreSortSpace(a.CoreSort), d)
	return nil
}

// ErrLinkRefused reports an import or alias that names nothing the engine can supply.
var ErrLinkRefused = errors.New("component: link refused")

// builtinWrap, when set, wraps each async canon built-in a walk binds: a test seam for #1486, whose place report
// prints a guest's last built-in calls. It is nil on every production path. It is read once per binding at walk time,
// so a call pays nothing for it. A test sets it around one instantiation only, and resets it before any other walk.
var builtinWrap func(op byte, fn interp.CanonFunc) interp.CanonFunc

// resolverFor builds the interp resolver for a real core module: it maps the module's import
// module-string through the instantiation args to the supplying core instance, and returns that
// instance's export by reference. A canon-lowered func import is materialized as a HostExtern whose
// type is the module's own import declaration — refusing by name if called (the stub host).
func (w *walker) resolverFor(m *bin.Module, args []CoreInstantiateArg) interp.Imports {
	argMap := make(map[string]uint32, len(args))
	for _, a := range args {
		argMap[a.Name] = a.InstanceIdx
	}
	return func(mod, name string) (interp.Extern, bool) {
		ci, ok := argMap[mod]
		if !ok || int(ci) >= len(w.coreInstances) {
			return interp.Extern{}, false
		}
		d, ok := w.coreInstances[ci].export(name)
		if !ok {
			return interp.Extern{}, false
		}
		// `lowerCallee` joins this guard's exclusion list because a cross-component lower (#888) has an
		// empty `lowerName` and is not a stub, so it matched "a real export" and was handed back as
		// `d.extern` — **the zero Extern**, which `InstantiateLinked` reports as *"a supplier with no
		// defining module"*. That message is accurate and unhelpful: the supplier was a struct nobody
		// filled, not a host function with a bad type.
		//
		// The guard is a list of "not a real export" markers, so every new kind of lower has to be added
		// to it. That is the shape worth noting rather than the one-line fix: a predicate written as "none
		// of the known special cases" silently admits the next special case, and admits it into the
		// *default* arm, where the failure surfaces as far as possible from the cause.
		if d.lowerName == "" && d.lowerCallee == nil && !d.isStub() && !d.resourceDrop && !d.resourceNew &&
			!d.resourceRep && !d.asyncBuiltin && !d.threadBuiltin {
			return d.extern, true // a real export, by reference (memory/global/func sharing)
		}
		ft, ok := funcImportType(m, mod, name)
		if !ok {
			return interp.Extern{}, false
		}
		// Every arm below that binds a canon built-in or a lowered import wraps it in `mayLeaveGuard`
		// (#990), the reference's `trap_if(not may_leave)`, except the three unchecked built-ins:
		// `context.get`, `context.set` and `resource.rep`.
		if d.resourceDrop || d.resourceNew || d.resourceRep {
			return w.resourceBuiltinExtern(d, ft), true
		}
		// A modeled 🧵 built-in binds to its Go impl, typed from the guest's import signature. Before the
		// async arm because the two dispatch on different fields and a 🧵 opcode must never reach
		// `asyncBuiltinFunc`: `0x26` is `stream.read`'s neighbour in no table, but a single shared opcode
		// field would have made that collision expressible, which is why `Canon.ThreadOp` is its own.
		if d.threadBuiltin {
			if fn, ok := w.threadBuiltinFunc(d.threadBuiltinOp, d.threadTable); ok {
				return w.lowerExtern(ft, mayLeaveGuard(name, fn), interp.CanonOptions{}), true
			}
			return interp.Extern{}, false
		}
		// A waitable-set canon built-in (gate:async 2a-i-B-2) binds to its Go impl, typed from the guest's
		// import signature; waitable-set.wait stores its event in the memory it carried (d.lowerMem).
		if d.asyncBuiltin {
			if fn, ok := w.asyncBuiltinFunc(d.asyncBuiltinOp, d.asyncBuiltinSlot, d.asyncBuiltinForm,
				d.asyncBuiltinResult); ok {
				if builtinWrap != nil {
					fn = builtinWrap(d.asyncBuiltinOp, fn)
				}
				if !asyncBuiltinMayLeaveExempt(d.asyncBuiltinOp) {
					fn = mayLeaveGuard(name, fn)
				}
				// The realloc is stream.read's, nil for every other built-in (ADR 0134).
				//
				// NEUTER, run: bind no realloc, and TestFSReadDirectoryMatchesBothOracles' fifteen rows that lower an entry
				// trap at their first name, "this canon lower declared no realloc option", as under the decoder's neuter.
				//
				// ScopedArgs is set for the built-ins whose impls keep no part of their arguments (asyncBuiltinArgsScoped),
				// so the engine lends them from the calling stack (ADR 0144).
				return w.lowerExtern(ft, fn, interp.CanonOptions{
					Memory: d.lowerMem, Realloc: d.lowerRealloc,
					ScopedArgs: asyncBuiltinArgsScoped(d.asyncBuiltinOp),
				}), true
			}
			return interp.Extern{}, false
		}
		// **A cross-component call** (#888): the lower's callee is a composed sibling's definition rather
		// than an unfilled import, so it binds to that func instead of to a host impl. Checked before the
		// host arms because `lowerName` is empty on this path — a lower that reached them would look up
		// the empty key, miss, and refuse as `::run`, which reads as an unwired import and is not one.
		if d.lowerCallee != nil {
			if ext, ok := w.bindCrossComponent(d, m, mod, name); ok {
				return ext, true
			}
			return interp.Extern{}, false
		}
		// The component spawn door (#1337, ADR 0131), bound to the instance being linked, whose `mstart` it starts.
		if d.spawnDoor {
			return w.bindSpawnDoor(ft, d.lowerName)
		}
		// The host tables are asked once, keyed by name and compatibility class (resolveHost, ADR 0115). An
		// async lower with an async impl binds to the async-lower adapter: its flat ABI is this sync
		// signature plus a packed i32 return.
		r := w.resolveHost(d.lowerName, d.async)
		if r.async != nil {
			sig := d.lowerSig // the step's resolution, which a nested lower has too (#1257)
			hasResult := sig != nil && sig.Result != nil
			aft := bin.FuncType{Params: ft.Params, Results: []bin.ValType{bin.I32}}
			// **Parameters past MAX_FLAT_ASYNC_PARAMS cross as one pointer to their tuple** (ADR 0123,
			// def:flatten_functype), and the lower loads them flat before the impl starts. A signature the walk
			// cannot type keeps the flat passthrough, as before.
			//
			// NEUTER: bind with no spill, and TestP3TcpMatchesWasmtime's connect is handed the tuple's pointer, one
			// word, and refuses it: "got 1 flat parameters, want 13".
			spill, serr := w.paramSpillTuple(sig, maxFlatAsyncParams)
			if serr != nil {
				return interp.HostExtern(ft, func(_ *interp.Caller, _ []interp.Value) ([]interp.Value, error) {
					return nil, serr
				}), true
			}
			impl := r.async(w.async, w.hostRes)
			lower := asyncLowerFuncSpilled(impl, hasResult, spill, w.async)
			// A clock wait's subtask is marked before it is shared, so a delivered event can say it is a
			// timer's (§3 SP-3's witness, #1815).
			if _, ok, _ := lookupHost(clockWaits, d.lowerName); ok {
				lower = asyncLowerFuncWith(func(st *subtask) asyncLowerImpl {
					st.clockWait = true
					return impl
				}, hasResult, spill, w.async)
			}
			return w.lowerExtern(aft, mayLeaveGuard(d.lowerName, lower), interp.CanonOptions{
				Memory:  d.lowerMem,
				Realloc: d.lowerRealloc,
			}), true
		}
		// **A sync lower of an async-only import blocks until the callee resolves** (ADR 0126, #1268): the pin's
		// def:canon_lower sync arm. Its core signature is the guest's, the sync lower's: parameters past
		// MAX_FLAT_PARAMS cross as one pointer to their tuple, and a result past MAX_FLAT_RESULTS is stored at a
		// return pointer, the last core argument, which is the case when the guest's core type returns nothing.
		if r.blocking != nil {
			sig := d.lowerSig // as the async arm's (#1257)
			hasResult := sig != nil && sig.Result != nil
			spill, serr := w.paramSpillTuple(sig, maxFlatParams)
			if serr != nil {
				return interp.HostExtern(ft, func(_ *interp.Caller, _ []interp.Value) ([]interp.Value, error) {
					return nil, serr
				}), true
			}
			// The result's width decides the return pointer (def:flatten_functype); one the walk cannot count is read
			// from the guest's core type, which returns nothing exactly when the result is stored.
			retptr := false
			if hasResult {
				if n, ok := flatWords(*sig.Result); ok {
					retptr = n > maxFlatResults
				} else {
					retptr = len(ft.Results) == 0
				}
			}
			form := syncLowerForm{name: d.lowerName, hasResult: hasResult, retptr: retptr, spill: spill}
			return w.lowerExtern(ft, mayLeaveGuard(d.lowerName, syncLowerOfAsync(r.blocking(w.async, w.hostRes), form, w.async)), interp.CanonOptions{
				Memory:  d.lowerMem,
				Realloc: d.lowerRealloc,
			}), true
		}
		// A stream-consuming host import (write-via-stream) binds through the SEPARATE stream-consumer source,
		// which needs this instance's async handle table (to reach the readable end the guest hands it). The
		// factory is called with w.async to produce the marshaling impl, bound to the lower's memory/realloc.
		// A stream method of a host resource (ADR 0123) is handed the resource table too.
		if r.consumer != nil {
			bound := r.consumer.bind
			if r.consumer.bindRes != nil {
				res := w.hostRes
				bound = func(async *asyncHandles) interp.CanonFunc { return r.consumer.bindRes(async, res) }
			}
			return w.lowerExtern(ft, mayLeaveGuard(d.lowerName, bound(w.async)), interp.CanonOptions{
				Memory:  d.lowerMem,
				Realloc: d.lowerRealloc,
			}), true
		}
		// An import over host resources (ADR 0117) binds through its own source with this instance's table,
		// so the handles it lends, takes and mints are this instance's and no other's.
		if r.method != nil {
			return w.lowerExtern(ft, mayLeaveGuard(d.lowerName, r.method(w.hostRes)), interp.CanonOptions{
				Memory:  d.lowerMem,
				Realloc: d.lowerRealloc,
			}), true
		}
		// A canon-lowered func with a real marshaling impl runs it; absent one — or a resource-built-in
		// stub — it refuses by name, typed from the importing module's own declaration.
		if r.sync != nil {
			// A canon lower with a real impl becomes a canonical-ABI adapter (ADR 0084 / §5 H-2
			// amended), bound to the memory and realloc its options name — so the marshaling reaches
			// the guest arguments through the memory-less trampoline and can lower a host-produced list
			// through the guest's allocator. A lower with no memory/realloc option (the stdio getters,
			// exit) binds neither.
			return w.lowerExtern(ft, mayLeaveGuard(d.lowerName, r.sync), interp.CanonOptions{
				Memory:  d.lowerMem,
				Realloc: d.lowerRealloc,
			}), true
		}
		return interp.HostExtern(ft, r.refusal(mod, name, d.lowerName)), true
	}
}

// hostResolution is what the host tables answer for one lowered import's identity: at most one of the
// four implementation sources, or none and the classes some table serves the name under instead.
type hostResolution struct {
	async     asyncImplFor
	consumer  *streamConsumer
	method    resourceMethod
	sync      interp.CanonFunc
	servedFor []string
	// blocking is the async impl a SYNC lower reaches when the host serves its name only as an async import, for
	// this class: every sync table missed, and the async one answers (ADR 0126). It is bound to the blocking sync
	// lower. ADR 0121 refused it at instantiate, where it had reached the stub's false *"not provided"*.
	blocking asyncImplFor
}

// resolveHost consults the host tables in binding order — the async-impl source for an async lower, then
// the stream consumers, then the resource methods (ADR 0117), then the sync impls — each through
// lookupHost (ADR 0115), so the version's compatibility class decides whether an entry serves the import.
//
// The cross-track classes are gathered across all four, because the tables are disjoint by kind and an
// earlier table's track can be the only one the name has: `write-via-stream@0.2.6` misses the 0.3-only
// stream consumer and then plainly misses the sync table, and reporting only the last table's answer
// would call it *"not provided"* when the host does provide it, for 0.3.
func (w *walker) resolveHost(lowerName string, async bool) hostResolution {
	var r hostResolution
	// The spawn door's classes, so `burroughs:threads/spawn@0.2.0` hears that 0.1 is served (#1337). A door of the
	// served class never reaches here: the lower step binds it (spawnDoorStep).
	_, _, doorServed := lookupHost(spawnDoors, lowerName)
	r.servedFor = append(r.servedFor, doorServed...)
	// A canon lower carrying the `async` canonopt (gate:async 2a-i-A) binds to the async-lower adapter:
	// its flat ABI is this sync signature plus a packed i32 return, and the callee resolves inline or leaves
	// its subtask pending for the guest to wait on. Bound through the SEPARATE async-impl source
	// (asyncWasiHost), so a wrong-source binding is a compile error, not a runtime surprise.
	if async {
		aimpl, ok, served := lookupHost(w.asyncWasiHost, lowerName)
		if ok {
			r.async = aimpl
			return r
		}
		r.servedFor = append(r.servedFor, served...)
		// An async lower with no async impl falls through to the other tables, and one none of them serves
		// reaches the stub. This said the guest's async lowers were refused at bind by gateAsync and the path
		// was a synthesized-guest test's alone, which stopped being true when gate:async defaulted on.
	}
	f, ok, served := lookupHost(w.streamConsumers, lowerName)
	if ok {
		r.consumer = f
		return r
	}
	// NEUTER THIS append, and `TestCrossTrackImportRefusesNamingBothTracks`' write-via-stream@0.2.6 row reads
	// *"is not provided"*: the sync table's plain miss is all the refusal hears.
	r.servedFor = append(r.servedFor, served...)
	m, ok, served := lookupHost(w.resourceSrc.methods, lowerName)
	if ok {
		r.method = m
		return r
	}
	r.servedFor = append(r.servedFor, served...)
	impl, ok, served := lookupHost(w.wasiHost, lowerName)
	if ok {
		r.sync = impl
		return r
	}
	r.servedFor = append(r.servedFor, served...)
	// **A sync lower of an async-only import** (ADR 0121, ADR 0126). The async table was consulted only for an
	// async lower, so a sync lower of `wait-for` missed every table and bound the stub, whose *"not provided"* is
	// false: the host provides it, as an async import. Asked last, so a name a sync table serves keeps its sync
	// impl, and bound to the blocking sync lower. Its cross-track classes are not gathered, as before ADR 0126:
	// what a sync lower of an unserved class hears is unchanged.
	if !async {
		if aimpl, ok, _ := lookupHost(w.asyncWasiHost, lowerName); ok {
			r.blocking = aimpl
			r.servedFor = nil
		}
	}
	return r
}

// refusal is the stub an unserved import binds: the cross-track refusal when some table serves its name
// under another class, and the plain "not provided" stub when none does.
func (r hostResolution) refusal(mod, name, lowerName string) interp.HostFunc {
	if len(r.servedFor) > 0 {
		return refuseTrack(mod, name, lowerName, r.servedFor)
	}
	return refuse(mod, name, lowerName)
}

// lowerMemory resolves a canon lower's `(memory $m)` option to the core memory extern it names, or nil
// when the lower carries no memory option (a getter that returns only a handle, or exit). The option is
// a core memory index, defined earlier in the stream (the forward-reference rule), so the core memory
// space already holds it when the lower is stepped.
func (w *walker) lowerMemory(cn Canon) *interp.Extern {
	if cn.Opts.Memory == nil {
		return nil
	}
	mems := w.coreSpace[SpaceCoreMemory]
	if int(*cn.Opts.Memory) >= len(mems) {
		return nil // an out-of-range option is caught by the forward-reference check; nil here declines to bind
	}
	ext := mems[*cn.Opts.Memory].extern
	return &ext
}

// refuseSharedCanonMemory refuses a canon whose `(memory …)` option names a SHARED memory, unless
// `gate:cm-shared-memory` admits it as a Burroughs-only extension (ADR 0129, #1335). Both call sites, the core
// func step (lowers and built-ins) and the lift step, reach it at every depth of the walk.
//
// **The refusal is the pin's own rule.** CanonicalABI.md's "`canonopt` Validation", at the pin, says *"`memory`
// - this is a subtype of `(memory 0)`"*, which is unshared, and a shared memory type matches only a shared one
// (`internal/interp/link.go:matchMemoryType`). wasm-tools 1.258.0 refuses the component for that rule
// (*"mismatch in the shared flag for memories"*). This comment said until #1335 that *"the pinned reference
// sets no shared/unshared rule for the option"*, and that ADR 0102 made this a toolchain refusal followed
// pending a witness. Both were wrong: `definitions.py` does not model the rule, and the validation prose
// states it, so this is not a case of a toolchain stricter than the pin.
//
// **With the gate on, the canon is admitted as a named departure from the pin** (Scott's revised ruling 4 on
// #1332). A component that relies on it is valid to no other engine and no validator. With the gate off,
// nothing changed when the gate was added: the refusal, its sentinel and its #1141 name are as before. A
// shared memory a component uses in any OTHER way is untouched in both states.
//
// **Still `ErrUnsupportedForm`, not `ErrCanonOptionInvalid`,** though the pin calls the component invalid. The
// gate-off path is today's exactly, and this build can run the component when the extension is turned on, so
// "not admitted in this configuration" is what the refusal says (ADR 0129).
//
// **Every canonical memory it admits is noted** (`walker.noteCanonMemory`, #1336), shared or not, because whether
// the instance's spawned agents run outside the run slot is derived from them (ADR 0130's §1).
func (w *walker) refuseSharedCanonMemory(cn Canon) error {
	ext := w.lowerMemory(cn)
	if ext == nil {
		return nil
	}
	w.canonMems = append(w.canonMems, *ext) // which memories a spawn door's importer may use (#1337, ADR 0131)
	if !ext.SharedMemory() {
		w.noteCanonMemory(false)
		return nil
	}
	if cmSharedMemoryEnabled() {
		w.noteCanonMemory(true)
		return nil // the Burroughs-only extension, ADR 0129 (#1335)
	}
	return fmt.Errorf("%w: a canon's (memory %d) option names a shared memory, which this engine refuses: "+
		"the Canonical ABI requires an unshared canonical memory (canonopt validation: memory is a subtype of "+
		"(memory 0); #1141). Set %s=1 to admit it as a Burroughs-only extension that no other engine or validator "+
		"accepts (gate:cm-shared-memory, ADR 0129)", ErrUnsupportedForm, *cn.Opts.Memory, cmSharedMemoryGateEnv)
}

// refuse64BitCanonMemory declines, by name, a canon whose `(memory …)` option names a 64-bit memory (#1887). Both
// call sites, the core func step (lowers and built-ins) and the lift step, call it before refuseSharedCanonMemory,
// so a declined canon's memory is never noted.
//
// **The pin's pointers into such a memory are `i64`** (def:MemInst.ptr_type), and its realloc is
// `(i64 i64 i64 i64) -> i64` (def:LiftLowerContext.reallocate). The validator reads that (`ptrType`, ADR 0177's V6),
// so the component loads. The runtime past it does not: `lowerRealloc`'s and the lift's type checks want the 32-bit
// realloc, and every lift and lower reads and writes pointers and lengths as 32-bit. Without this, the suite's valid
// values/transcode-memory64.wast:6 and :121 failed `ErrCanonOptionInvalid` at the realloc check, and a canon with no
// realloc would have run with the wrong pointer width.
//
// **`ErrUnsupportedForm`, not `ErrCanonOptionInvalid`,** because the component is valid and this engine does not
// build what it needs. Building it is #1888, whose trigger is a consumer, or a suite row outside upstream's `nyi.txt`
// files.
//
// NEUTER, run: return nil here, and TestACanonOverA64BitMemoryIsDeclinedByName fails on both of its cases, the lower's
// with `ErrCanonOptionInvalid` and the lift's by instantiating. The lane's two rows move back to nyi-fail.
func (w *walker) refuse64BitCanonMemory(cn Canon) error {
	ext := w.lowerMemory(cn)
	if ext == nil || !ext.Memory64() {
		return nil
	}
	return fmt.Errorf("%w: a canon's (memory %d) option names a 64-bit memory, whose Canonical ABI pointers are i64: "+
		"this engine carries only 32-bit pointers into a canonical memory, so the canon is declined rather than run "+
		"with the wrong pointer width (#1887; building 64-bit pointers is #1888)", ErrUnsupportedForm, *cn.Opts.Memory)
}

// refuseStringEncoding refuses, by name, a canon lower **of a host import** whose `string-encoding` is not utf8
// when a string crosses its signature (#1638). A canon lift, and a lower of a sibling component's lift, carry
// their encoding into the codec since #1663 (def:load_string_from_range, def:store_string), and this refused
// both until then. A host import's implementations are the engine's WASI and resource tables. Their string reads
// go through the codec's `LoadStringFromRange` over `guestHeap`, which carries the lower's encoding, but no witness
// has run one under utf16, and no suite row lowers a host import in anything but utf8. So the canon is declined
// there until a witness can say its strings arrive whole. A signature with no string in it reads no encoding, and
// keeps binding.
//
// `sig` nil, or a signature whose strings cannot be seen behind an unresolved reference, is not refused: that
// is the binding it had.
//
// It has no lane row: every component-model suite row that lowers utf16 or latin1+utf16 lowers a sibling's lift.
func refuseStringEncoding(cn Canon, sig *FuncType, what string) error {
	enc := cn.Opts.StringEncoding
	if enc == "" || enc == "utf8" || sig == nil {
		return nil
	}
	in := func(vt ValType) bool { return stringIn(vt, 0) }
	crosses := false
	for _, p := range sig.Params {
		crosses = crosses || in(p.Type)
	}
	if sig.Result != nil {
		crosses = crosses || in(*sig.Result)
	}
	if !crosses {
		return nil
	}
	kind := "lower"
	if cn.Kind == CanonLift {
		kind = "lift"
	}
	return fmt.Errorf("%w: canon %s of %s is string-encoding=%s, and a string crosses it: this engine encodes "+
		"strings as utf8 only, so the canon is declined rather than its strings mis-encoded (#1638)",
		ErrUnsupportedForm, kind, what, enc)
}

// stringIn reports whether a string is anywhere inside a value of this type, element types included.
func stringIn(vt ValType, depth int) bool {
	if depth > 32 {
		return false // unmodeledValKind's bound, for a hand-built cyclic type
	}
	sub := func(p *ValType) bool { return p != nil && stringIn(*p, depth+1) }
	switch vt.Kind {
	case VString:
		return true
	case VList, VOption, VStream, VFuture:
		return sub(vt.Elem)
	case VResult:
		return sub(vt.Ok) || sub(vt.Err)
	case VVariant:
		for _, c := range vt.Cases {
			if sub(c.Type) {
				return true
			}
		}
	case VRecord:
		for _, f := range vt.Fields {
			if stringIn(f.Type, depth+1) {
				return true
			}
		}
	case VTuple:
		for _, e := range vt.Elems {
			if stringIn(e, depth+1) {
				return true
			}
		}
	default:
	}
	return false
}

// lowerRealloc resolves a canon lower's `(realloc $f)` option to the core `cabi_realloc` func extern it
// names, or nil when the lower carries no realloc option (a getter that returns only a handle, or exit,
// or a method whose result the guest's return pointer already holds). The option is a core func index,
// defined earlier in the stream, and a real aliased core func (not a lower stub), so its extern is set.
func (w *walker) lowerRealloc(cn Canon) (*interp.Extern, error) {
	if cn.Opts.Realloc == nil {
		return nil, nil
	}
	funcs := w.coreSpace[SpaceCoreFunc]
	if int(*cn.Opts.Realloc) >= len(funcs) {
		return nil, nil // out-of-range is caught by the forward-reference check; nil here declines to bind
	}
	ext := funcs[*cn.Opts.Realloc].extern
	// The type rule (#1134 class C). An entry whose extern is not yet bound, such as a lowered function the
	// resolver binds later, answers !ok and is not judged here. Its type is derived from a component
	// function type, and if it is reached, `CanonCaller.Realloc` reports it as a host function.
	if ft, _, ok := ext.FuncSignature(); ok && !isReallocType(ft) {
		return nil, fmt.Errorf("%w: a canon lower's realloc is core function %d, with %d params and %d results; "+
			"the component model wants (i32 i32 i32 i32) -> i32", ErrCanonOptionInvalid, *cn.Opts.Realloc,
			len(ft.Params), len(ft.Results))
	}
	return &ext, nil
}

// isReallocType reports whether ft is `cabi_realloc`'s type over a 32-bit memory, `(i32 i32 i32 i32) -> i32`. A
// canon over a 64-bit memory, whose realloc the pin types with `i64`, is declined before any caller asks this (#1887).
func isReallocType(ft bin.FuncType) bool {
	return isI32Type(ft, 4)
}

// isCallbackType reports whether ft is an async lift's callback type, `(i32 i32 i32) -> i32` (#1314).
func isCallbackType(ft bin.FuncType) bool {
	return isI32Type(ft, 3)
}

// isI32Type reports whether ft takes n i32 params and returns one i32.
func isI32Type(ft bin.FuncType, n int) bool {
	if len(ft.Params) != n || len(ft.Results) != 1 || ft.Results[0] != bin.I32 {
		return false
	}
	for _, p := range ft.Params {
		if p != bin.I32 {
			return false
		}
	}
	return true
}

// refuseAsyncLowerOfSyncType is the lower's half of the `async` option's type rule (#1314): CanonicalABI.md's
// canonopt validation allows `async` *"only ... when used with an `async` function type in canon lift or canon
// lower"*, and the type a lower answers to is its callee's, which only the walk has. wasm-tools 1.258.0 and
// wasmtime 49.0.3 refuse it at parse: *"the `async` canonical option requires an async function type"*. The
// lift's half is checkCanonOpts, at load. A callee whose signature did not resolve (nil) is not judged.
//
// NEUTER, run: return nil here, and TestACanonOptionTheModelRefusesIsInvalid's async-lower-of-a-sync-import
// row loads.
func refuseAsyncLowerOfSyncType(cn Canon, sig *FuncType, callee string) error {
	if !cn.Opts.Async || sig == nil || sig.Async {
		return nil
	}
	return fmt.Errorf("%w: the canon lower of %s: the `async` option requires an async function type, and its "+
		"type is not async (CanonicalABI.md, canonopt validation)", ErrCanonOptionInvalid, callee)
}

// refuseMistypedLiftOption is the type rule for a lift's `realloc` and `callback` (#1314), which CanonicalABI.md's
// canonopt validation types as `(i32 i32 i32 i32) -> i32` and `(i32 i32 i32) -> i32`. wasm-tools 1.258.0 and
// wasmtime 49.0.3 refuse either at parse: *"canonical option `callback` uses a core function with an incorrect
// signature"*, and the same for `realloc`. An entry whose extern is not yet bound answers !ok and is not judged,
// as in lowerRealloc.
//
// NEUTER, run: return nil here, and TestACanonOptionTheModelRefusesIsInvalid's two mistyped-lift-option rows
// load.
func refuseMistypedLiftOption(d coreDef, option, want string, ok func(bin.FuncType) bool) error {
	ft, _, bound := d.extern.FuncSignature()
	if !bound || ok(ft) {
		return nil
	}
	return fmt.Errorf("%w: a canon lift's %s is a core function with %d params and %d results; the component "+
		"model wants %s", ErrCanonOptionInvalid, option, len(ft.Params), len(ft.Results), want)
}

// funcImportType finds a module's declared type for a function import.
func funcImportType(m *bin.Module, mod, name string) (bin.FuncType, bool) {
	for i := range m.Imports {
		imp := &m.Imports[i]
		if imp.Module == mod && imp.Name == name && imp.Kind == bin.ExternFunc {
			if int(imp.Index) < len(m.Types) {
				return m.Types[imp.Index].Func, true
			}
		}
	}
	return bin.FuncType{}, false
}

// refuse is the stub host function: called, it refuses by name — the "imports reach a stub host that
// refuses" boundary (PR B). The real host is PR C.
//
// # Which name, and why the core one is not it (#870)
//
// `mod`/`name` are the CORE module's import strings, and for a canon-lowered func those are an
// implementation detail of whatever produced the component: wit-component inserts a `shim` module and an
// `actual` core instance whose exports are the lowered imports **by index**, so the bare world-level
// import `tick` reached this refusal as `actual::0`. That told a reader nothing — not which import was
// missing, and not that the missing thing was nameable at the component level at all.
//
// So the COMPONENT-level identity is named when there is one (`lowerName`, the key the host would have
// had to supply), and the core coordinates follow in parentheses for anyone reading the link itself. A
// lower with no component identity — a resource built-in stub — keeps the core form, which is all it has.
//
// **Measured, not assumed.** `TestHostCanSupplyABareWorldLevelImport`'s refusal arm asserted `tick` and
// got `actual::0`, which falsified a claim already written into #870's record; the record is appended to
// rather than corrected in place, because what it measured was true when measured.
func refuse(mod, name, lowerName string) interp.HostFunc {
	return func(_ *interp.Caller, _ []interp.Value) ([]interp.Value, error) {
		if lowerName != "" {
			return nil, fmt.Errorf("%w: import %s is not provided (stub host; lowered at core %s::%s)",
				ErrLinkRefused, lowerName, mod, name)
		}
		// **Quoted, and said to be a CORE import** (#888). This read `import %s::%s is not provided`,
		// which renders a module-less import as `import ::run` — a string a reader takes for a name, and
		// then hunts for. That is how #888's registration read it: it diagnosed a naming defect in
		// #870's component-level identity derivation, and **there was none**. The identity was *absent*,
		// because the canon definition behind the lower recorded no callee at all, and this branch was
		// correctly reporting the only coordinates it had.
		//
		// So the carried repair is **dissolved rather than done**: fixing the real defect (`lowerCallee`)
		// removes the message from the composed path entirely. What is kept is its intent — this is the
		// message someone debugging a link reads — re-aimed at the wording that misled.
		return nil, fmt.Errorf("%w: core import %q::%q is not provided (stub host) — the canon definition "+
			"behind it records no component-level identity", ErrLinkRefused, mod, name)
	}
}

// close tears down every instantiated core instance.
func (w *walker) close() {
	// **Parked Threads first, and waited for.** A Thread created by `thread.new-indirect` and never run is
	// a goroutine blocked in a Go `select`, which neither reclamation path reaches: `interp.ErrClosed`
	// needs it to re-enter through `invokeIndex` and `interp.ErrTerminated` needs it at a safepoint, and
	// it is at neither. Killed before the core instances close, so no parked Thread can be started into
	// an instance that is already torn down; waited for, so `Close` returning means the goroutines are
	// gone rather than going. `threads` is nil for a walker built without a component table.
	//
	// Both parked shapes are reached — never started, and parked inside a handoff (ADR 0100's amendment) —
	// and only a created Thread has a goroutine to wait for: a killed implicit Thread's lift returns the
	// error on the lift's own goroutine.
	//
	// **Across the whole tree of nested instances**, not this walker's table alone. `toClose` holds the
	// children's core instances too, so a child's Thread still parked in a handoff would hold its instance's
	// `Close` forever. That is how `cancel-suspended-control` first hung `Close` (grave #1010).
	w.killAllParked()
	if hook := afterCloseSweep.Load(); hook != nil {
		(*hook)()
	}
	// **Pending host work is stopped next** (#1233, ADR 0121), across the tree of nested instances: every
	// `wait-for` and `wait-until` timer, so none fires after Close and resolves a subtask of a torn-down
	// instance, which is ADR 0071 fact 4's hazard. A callback that claimed its wait first is waited out at the
	// end, once the core instances have closed, since its store may be waiting for the run slot a guest
	// still executing holds.
	//
	// NEUTER THIS call, and TestCloseStopsAPendingWait finds the timer still pending after Close, and its
	// forced fire resolves the subtask.
	w.stopAllHostWaits()
	// **So are the host stream producers** (#1234, ADR 0122), across the tree: no Read starts and no delivery
	// stores after this, and a delivery waiting for the run slot gives up. **A goroutine blocked in Read is
	// abandoned, never waited on**: a Read cannot be interrupted, and the reader is the process's, so it is not
	// closed. What it reads after this is discarded. Nothing is waited out at the end for the same reason: a
	// delivery that passed its check stored everything under the lock this stop takes.
	//
	// NEUTER THIS call, and TestCloseAbandonsAProducerBlockedInRead's late bytes are stored into the closed
	// instance.
	w.stopAllProducers()
	// **And the sockets** (ADR 0123), across the tree, after the producers so a socket's receive delivers
	// nothing more: no socket goroutine starts after this, every pending dial is cancelled with its lend
	// released, and every connection is closed, which ends each Read in flight. A connection with a live send writer
	// is closed by that writer once it has written the bytes the guest was told were complete, under a deadline
	// (ADR 0127, grave #1308); the producers' stop above is what the writer reads as its signal to flush. Unlike
	// stdin's Read, a socket goroutine is **waited out**, at the end, once the core instances have closed.
	//
	// NEUTER THIS call, and TestCloseEndsASocketsGoroutines' Close hangs, its receive reader blocked in Read.
	w.stopAllSockets()
	// **And the files** (ADR 0133), across the tree, for the sockets' reasons: no file goroutine starts after this,
	// and every open file is closed but one a write-via-stream writer holds, which that writer closes once it has
	// written what its buffer holds. Waited out at the end, as the sockets are.
	w.stopAllFiles()
	// **And the sends** (ADR 0135), across the tree: no send starts after this, every round trip and response body is
	// cancelled, and the idle connections are closed. Waited out at the end, as the sockets are.
	//
	// NEUTER, run: skip this call, and TestCloseEndsASendInFlightAndItsGoroutine's Close does not return within the hang
	// guard, waiting for the round trip stalled at the peer.
	w.stopAllHTTP()
	for _, in := range w.toClose {
		_ = in.Close()
	}
	// **The owns the guest still holds are destroyed next** (#1252, ADR 0118), across the tree of nested
	// instances, each of which has its own table. After the core instances close, because their Close waits
	// for the host calls in flight, so no handler is still using an object when its destructor runs. A
	// destructor's error is dropped for the instances' reason: Close has no error to return. NEUTER THIS call, and
	// TestCloseDestroysTheOwnsTheGuestStillHolds counts only the guest's own drop, 1 run of 3.
	w.closeAllHostResources()
	// **The scheduler goroutines end LAST**, after every Thread they could be waiting on has been woken and
	// the instances closed — a Thread still running guest code is ended by its instance's `Close` and
	// reports back to a scheduler that is still there to receive it.
	w.stopAllSchedulers()
	w.waitAllHostWaits()
	w.waitAllSockets()
	w.waitAllFiles()
	w.waitAllHTTP()
}

// stopAllHTTP stops the sends of this walker's table and every nested one's (ADR 0135).
func (w *walker) stopAllHTTP() {
	if w.hostRes != nil {
		w.hostRes.http.stop()
	}
	for _, c := range w.children {
		c.stopAllHTTP()
	}
}

// waitAllHTTP waits out every send goroutine and response body Read of this walker's table and every nested one's.
func (w *walker) waitAllHTTP() {
	if w.hostRes != nil {
		w.hostRes.http.wait()
	}
	for _, c := range w.children {
		c.waitAllHTTP()
	}
}

// stopAllFiles stops the files of this walker's table and every nested one's (ADR 0133).
func (w *walker) stopAllFiles() {
	if w.hostRes != nil {
		w.hostRes.fs.stop()
	}
	for _, c := range w.children {
		c.stopAllFiles()
	}
}

// waitAllFiles waits out every file goroutine of this walker's table and every nested one's.
func (w *walker) waitAllFiles() {
	if w.hostRes != nil {
		w.hostRes.fs.wait()
	}
	for _, c := range w.children {
		c.waitAllFiles()
	}
}

// stopAllSockets stops the sockets of this walker's table and every nested one's. hostRes is nil for a walker
// built without the component walk.
func (w *walker) stopAllSockets() {
	if w.hostRes != nil {
		w.hostRes.net.stop()
	}
	for _, c := range w.children {
		c.stopAllSockets()
	}
}

// waitAllSockets waits out every socket goroutine of this walker's table and every nested one's.
func (w *walker) waitAllSockets() {
	if w.hostRes != nil {
		w.hostRes.net.wait()
	}
	for _, c := range w.children {
		c.waitAllSockets()
	}
}

// stopAllProducers stops the host stream producers of this walker's table and every nested one's.
func (w *walker) stopAllProducers() {
	if w.async != nil {
		w.async.stopProducers()
	}
	for _, c := range w.children {
		c.stopAllProducers()
	}
}

// stopAllHostWaits stops the pending host waits of this walker's table and every nested one's.
func (w *walker) stopAllHostWaits() {
	if w.async != nil {
		w.async.stopHostWaits()
	}
	for _, c := range w.children {
		c.stopAllHostWaits()
	}
}

// waitAllHostWaits waits out every timer callback, in this walker's table and every nested one's, that
// claimed its wait before stopAllHostWaits ran.
func (w *walker) waitAllHostWaits() {
	if w.async != nil {
		w.async.waitHostWaits()
	}
	for _, c := range w.children {
		c.waitAllHostWaits()
	}
}

// killAllParked ends the parked Threads of this walker and every nested one, waiting for each created
// Thread's goroutine to exit.
//
// Through `closeParked`, which marks each table closed before its sweep, so a Thread that parks, waits or is created
// after it is killed at its mark (grave #1734).
func (w *walker) killAllParked() {
	if w.threads != nil {
		for _, t := range w.threads.closeParked() {
			if t.done != nil {
				<-t.done
			}
		}
	}
	for _, c := range w.children {
		c.killAllParked()
	}
}

// closeAllHostResources destroys the held owns of this walker's table and every nested one's. hostRes is
// nil for a walker built without the component walk (instantiate's core-only path).
func (w *walker) closeAllHostResources() {
	if w.hostRes != nil {
		w.hostRes.closeAll()
	}
	// NEUTER THIS recursion, and TestCloseReachesTheOwnsANestedInstanceHolds counts no destructor run for the
	// own a nested instance held.
	for _, c := range w.children {
		c.closeAllHostResources()
	}
}

// stopAllSchedulers ends this walker's scheduler and every nested one's.
func (w *walker) stopAllSchedulers() {
	if w.threads != nil {
		w.threads.stopScheduler()
	}
	for _, c := range w.children {
		c.stopAllSchedulers()
	}
}

// lowerSignature resolves a canon lower's "module::export" identity to the component function type it
// lowers, so the binding refusal can scan it: the module is the import's name, whose recorded instance
// type index (loader) names the InstanceType in the type space, whose export of that name carries the
// FuncType (C.1-resolved). Returns nil when the resolution has no answer — an unresolved outer VRef in a
// checked signature would be a gap, but the guests' implemented lowers resolve fully (a stub host's
// export names never reach here, only real imports do).
//
// It finds the import **by name**, which is right only in the component whose imports the name is of: the
// outermost one. The walk resolves a lower through lowerSignatureOf, which a nested component's lower
// needs (#1257); both read the import through importSignature.
func (w *walker) lowerSignature(lowerName string) *FuncType {
	mod, export, found := strings.Cut(lowerName, "::")
	for i := range w.c.Imports {
		imp := &w.c.Imports[i]
		if !found && imp.Name == lowerName && imp.Kind == ExternFunc {
			return w.importSignature(imp, "", "")
		}
		if found && imp.Name == mod && imp.Kind == ExternInstance {
			return w.importSignature(imp, export, mod)
		}
	}
	return nil
}

// lowerSignatureOf resolves a canon lower's signature through the func-space ordinal it lowers, in this
// component: a func import is its own functype, and an alias export of an instance import is that import's
// instance type's export. stubName is the identity the host serves the import under.
//
// **It is the name lowerSignature looks the import up by that a nested component does not have** (#1257). A
// nested component's import is its own (`things`), bound to its parent's instance, whose stub carries the
// parent's name (`test:res/things@0.1.0::make`). So the import is found by following the lowered func back to
// the import it came from.
//
// **Its resource identities are then renamed to the instances the imports are bound to** (boundAs). The child's
// types name its resources by its own imports (`things::thing`, or `streams::output-stream` for a type `use`d
// from another import), and the host knows them by the parent's. Without the rename, the checks this resolution
// lets run refused a nested guest wasmtime 49.0.3 runs. At the outermost component every import is bound to a
// stub of its own name, so nothing is renamed.
//
// A func that does not lead back to an import of this component (one aliased out of an instance it
// instantiated, re-exporting its child's import) falls back to the name, which answers at the outermost
// component as it did before.
func (w *walker) lowerSignatureOf(funcIdx uint32, stubName string) *FuncType {
	if sig := w.importedFuncSignature(funcIdx, stubName); sig != nil {
		return sig
	}
	return w.lowerSignature(stubName)
}

// importedFuncSignature is lowerSignatureOf's resolution through the import the func came from, or nil.
func (w *walker) importedFuncSignature(funcIdx uint32, stubName string) *FuncType {
	d, _, ok := w.c.spaceDef(SpaceFunc, funcIdx)
	if !ok {
		return nil
	}
	var sig *FuncType
	lowered := ""
	switch d.Section {
	case SectionImport:
		imp := &w.c.Imports[d.Item]
		if imp.Kind != ExternFunc {
			return nil
		}
		sig = w.importSignature(imp, "", "")
	case SectionAlias:
		a := w.c.Aliases[d.Item]
		if a.Kind != AliasExport || a.Sort != SortFunc {
			return nil
		}
		id, _, ok := w.c.spaceDef(SpaceInstance, a.InstanceIdx)
		if !ok || id.Section != SectionImport {
			return nil
		}
		imp := &w.c.Imports[id.Item]
		if imp.Kind != ExternInstance {
			return nil
		}
		sig, lowered = w.importSignature(imp, a.Name, imp.Name), imp.Name
	default:
		return nil
	}
	if sig == nil {
		return nil
	}
	// NEUTER, run: return sig unrenamed here, and TestANestedLowerOfAUsedResourceRuns' child, whose types name the
	// output-stream by its own import `streams`, is refused as returning a resource the host does not implement. So
	// is host-resource-nested's, as `own<things::thing>`, which fails TestCloseReachesTheOwnsANestedInstanceHolds.
	if to := w.boundAs(lowered, stubName); len(to) > 0 {
		return rebindFunc(sig, to)
	}
	return sig
}

// boundAs maps each of this component's instance imports to the name of the instance it is bound to, where the
// two differ: a nested component's `things`, bound to its parent's `test:res/things@0.1.0` (#1257). A host stub
// carries its import's name, and an import bound to anything else is named by the stub the lower calls, when the
// import is the lowered func's own (`lowered`). A type import bound to a parent's host resource maps its whole
// identity, which is its bare name (`os`), to that resource's (`wasi:io/streams@0.2.3::output-stream`). Empty at
// the outermost component.
func (w *walker) boundAs(lowered, stubName string) map[string]string {
	to := map[string]string{}
	var inst, typ int
	for _, d := range w.c.Defs {
		switch d.Space {
		case SpaceInstance:
			if d.Section == SectionImport && inst < len(w.compInstances) {
				name := w.c.Imports[d.Item].Name
				if ci := w.compInstances[inst].inst; ci != nil && ci.stub && ci.name != "" && ci.name != name {
					to[name] = ci.name
				}
			}
			inst++
		case SpaceType:
			if d.Section == SectionImport && typ < len(w.typeIdents) {
				if name, id := w.c.Imports[d.Item].Name, w.typeIdents[typ]; id != "" && id != name {
					to[name] = id
				}
			}
			typ++
		default:
		}
	}
	if iface, _, qualified := strings.Cut(stubName, "::"); qualified && lowered != "" && iface != lowered {
		to[lowered] = iface
	}
	return to
}

// importSignature is the component signature of one import: a func import's functype, or for an instance
// import its instance type's func export named export, its unbound resource identities completed by iface.
func (w *walker) importSignature(imp *Import, export, iface string) *FuncType {
	if imp.Kind == ExternFunc {
		// **A BARE name is a world-level function import** (#870), not a malformed key. Returning nil here
		// meant the lowering had no signature to marshal against — and the signature is needed on both
		// sides of the call, so the type has to come through for a bare import exactly as it does for an
		// interface export.
		//
		// The import's own `TypeIndex` carries it. Mapped through `typeSpaceToTypes` for the same reason
		// the instance branch below does: `TypeIndex` is a type index-SPACE ordinal while `c.Types` is the
		// compacted section.
		ct := w.c.typeSpaceToTypes(imp.TypeIndex)
		if ct < 0 || ct >= len(w.c.Types) {
			return nil
		}
		// Resolved for `liftSignature`'s reason (#903), and through the section lookup for the same
		// reason: this is a *top-level* import's functype, so its VRefs are index-space ordinals. The
		// instance branch below needs no resolution — those signatures were already inlined against the
		// instance's own local space when the instance type was decoded.
		if td := w.c.Types[ct]; td.Kind == TDFunc && td.Func != nil {
			return resolveFunc(td.Func, w.c.sectionTypeAt())
		}
		return nil
	}
	// The import's TypeIndex is a component type-index-*space* ordinal; c.Types is the compacted type
	// *section*, a subset (aliases and instance-local sub-types also grow the space, so a guest-driven
	// import like filesystem/types sits at a space ordinal well past its c.Types position). Map through.
	td, ok := w.c.sectionTypeAt()(imp.TypeIndex)
	if !ok || td.Kind != TDInstance || td.Inst == nil {
		return nil
	}
	for _, e := range td.Inst.Exports {
		if e.Name == export && e.Func != nil {
			// The resources the instance type declares itself are this import's (ADR 0118):
			// `[method]output-stream.write`'s self is `borrow<wasi:io/streams@0.2.3::output-stream>`.
			return qualifyFunc(e.Func, iface)
		}
	}
	return nil
}

// typeSpaceToTypes maps a component type-index-space ordinal to its c.Types index, or -1 when the ordinal
// names an alias or import rather than a parsed section type. The type section is a compacted subset of
// the full index space (the loader records every space contribution as a SpaceType def; only the section
// entries append to c.Types), so a raw index into c.Types is wrong for any ordinal past the first
// interleaved alias — which is why a guest-driven import resolved to nil before this map.
//
// Through spaceDef, so an exported type's ordinal maps to the section type it exports (#1258).
func (c *Component) typeSpaceToTypes(ord uint32) int {
	d, _, ok := c.spaceDef(SpaceType, ord)
	if !ok || d.Section != SectionType {
		return -1
	}
	return d.Item
}
