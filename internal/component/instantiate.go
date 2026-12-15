// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "fmt"

// Space is a component index space. The ordering rule runs across sorts on the definition stream, so a
// reference names a (Space, index) whose defining stream position must precede the referrer's; the
// per-sort slices cannot express that, which is the B.1 finding (dated, on #694).
type Space uint8

const (
	SpaceCoreFunc Space = iota
	SpaceCoreTable
	SpaceCoreMemory
	SpaceCoreGlobal
	SpaceCoreType
	SpaceCoreModule
	SpaceCoreInstance
	SpaceFunc
	SpaceValue
	SpaceType
	SpaceComponent
	SpaceInstance
	// SpaceCoreTag is the core tag space (exception handling). It was missing, so coreSortSpace counted a tag into
	// the core instance space (#1258); it is last so that no other space's value moves.
	SpaceCoreTag
)

// Def is one definition in stream order: the index space it adds an entry to, the section that defined
// it, and the item's position within that section's parsed slice. The engine walks Defs in order,
// growing each space, so a reference resolves against exactly the definitions that precede it.
type Def struct {
	Space   Space
	Section SectionKind
	Item    int
}

// def records a definition in the stream as it is parsed.
func (c *Component) def(space Space, section SectionKind, item int) {
	c.Defs = append(c.Defs, Def{Space: space, Section: section, Item: item})
}

// coreSortSpace maps a core:sort to its index space (for alias core-export targets and inline exports).
func coreSortSpace(s CoreSort) Space {
	switch s {
	case CoreSortFunc:
		return SpaceCoreFunc
	case CoreSortTable:
		return SpaceCoreTable
	case CoreSortMemory:
		return SpaceCoreMemory
	case CoreSortGlobal:
		return SpaceCoreGlobal
	case CoreSortType:
		return SpaceCoreType
	case CoreSortModule:
		return SpaceCoreModule
	case CoreSortTag:
		// A tag is its own space (#1258). It fell to the default and counted as a core instance, so the load-time
		// forward-reference check admitted a core instance ordinal that only tag aliases made exist.
		//
		// NEUTER, run: drop this case, and TestATagIsNotCountedAsACoreInstance's tag-as-instance loads, to fail at
		// instantiate as an unknown import.
		return SpaceCoreTag
	default: // CoreSortInstance
		return SpaceCoreInstance
	}
}

// sortSpace maps a component sort to its index space (for alias export targets).
func sortSpace(s Sort) Space {
	switch s {
	case SortFunc:
		return SpaceFunc
	case SortValue:
		return SpaceValue
	case SortType:
		return SpaceType
	case SortComponent:
		return SpaceComponent
	default: // SortInstance, SortCore handled by the caller
		return SpaceInstance
	}
}

// The instantiation sections (Binary.md @ fcdecfa3), parsed structurally here so PR B's engine can wire
// them. Slice 1 framed these; this parses their contents. An unmodeled form refuses at parse with the
// discriminant named, and every parser requires its body consumed exactly — the loader's discipline
// extended to the instantiation grammar.

// CoreSort is a core:sort byte (Binary.md core:sort): the kind a core sortidx or inline export names.
type CoreSort uint8

const (
	CoreSortFunc     CoreSort = 0x00
	CoreSortTable    CoreSort = 0x01
	CoreSortMemory   CoreSort = 0x02
	CoreSortGlobal   CoreSort = 0x03
	CoreSortTag      CoreSort = 0x04
	CoreSortType     CoreSort = 0x10
	CoreSortModule   CoreSort = 0x11
	CoreSortInstance CoreSort = 0x12
)

// CoreInstance is a core:instance: either an instantiation of a core module with named args, or a set
// of inline exports gathered into an instance.
type CoreInstance struct {
	Instantiate   bool // true: an (instantiate m arg*); false: inline exports
	ModuleIdx     uint32
	Args          []CoreInstantiateArg
	InlineExports []CoreInlineExport
}

// CoreInstantiateArg names a prior core instance supplied to an instantiation (the arg is always an
// instance — the fixed 0x12 tag).
type CoreInstantiateArg struct {
	Name        string
	InstanceIdx uint32
}

// CoreInlineExport is one export of an inline-exports core instance.
type CoreInlineExport struct {
	Name string
	Sort CoreSort
	Idx  uint32
}

// AliasKind is which of the three alias forms an Alias is.
type AliasKind uint8

const (
	AliasExport     AliasKind = iota // (alias export i n (s))
	AliasCoreExport                  // (alias core export i n (s))
	AliasOuter                       // (alias outer ct idx (s))
)

// Alias is an alias definition: an export of an instance, a core export of a core instance, or an outer
// definition. Sort is what is aliased.
type Alias struct {
	Sort        Sort
	CoreSort    CoreSort // meaningful when Sort is SortCore (a core-export alias): which core space
	Kind        AliasKind
	InstanceIdx uint32 // export / core-export
	Name        string // export / core-export
	Count       uint32 // outer
	Index       uint32 // outer
}

// space is the index space an alias adds an entry to — the aliased sort, or its core sub-sort for a
// core-export.
func (a Alias) space() Space {
	if a.Sort == SortCore {
		return coreSortSpace(a.CoreSort)
	}
	return sortSpace(a.Sort)
}

// CanonOpts is a canonical function's options (Binary.md canonopt). StringEncoding defaults to "utf8"
// when no encoding option is present. Async/Callback are the async ABI markers (0x06/0x07): Async is the
// thing the async ABI turns on — the gate:async refusal keys on its presence in any lift or lower, read
// from the canon section (ADR 0086), not on a world name.
type CanonOpts struct {
	StringEncoding string
	Memory         *uint32
	Realloc        *uint32
	PostReturn     *uint32
	Async          bool    // the `async` canonopt (0x06): this lift/lower uses the async ABI
	Callback       *uint32 // the `callback` canonopt (0x07): a stackless-async lift's callback core func
}

// CanonKind is which canonical built-in a Canon is. lift, lower, and the resource built-ins are modeled;
// the async family (waitable-set / stream / future / task / subtask / context / backpressure /
// error-context, discriminants 0x05–0x25) is *recognized* — decoded into the graph as CanonAsyncBuiltin
// so the section survives to bind, where gate:async refuses it by name (ADR 0086; its semantics are
// slice 1's, not this shell's).
//
// The 🧵 thread family (0x26–0x2d, 0x40–0x42) is **split**, and the split is ADR 0100's point 4: a form
// is modeled only once it has a committed wasmtime reading under `testdata`. A modeled one decodes as
// CanonThreadBuiltin and is governed at bind by `gate:cm-threads`; the rest stay a decode refusal, by
// name and as unsupported since #957. `threadbuiltins.go` records why that refusal stays at decode, and
// `TestEveryThreadProductionIsModeledOrRefusedNeverBoth` is what keeps the two sets a partition of the
// eleven.
type CanonKind uint8

const (
	CanonLift CanonKind = iota
	CanonLower
	CanonResourceNew
	CanonResourceDrop
	CanonResourceRep
	CanonAsyncBuiltin
	// CanonThreadBuiltin is a MODELED 🧵 built-in; `ThreadOp` carries its discriminant.
	CanonThreadBuiltin
)

// Canon is a canonical function definition. FuncIdx/Opts apply to lift and lower; TypeIdx is the
// component function type (lift), the resource type (resource built-ins), or the stream type (stream.read,
// ADR 0122); AsyncOp is the discriminant of a CanonAsyncBuiltin.
type Canon struct {
	Kind    CanonKind
	FuncIdx uint32
	Opts    CanonOpts
	TypeIdx uint32
	AsyncOp byte
	// ThreadOp is the discriminant of a CanonThreadBuiltin. **Its own field rather than reusing
	// `AsyncOp`**, because the two families overlap in neither opcode space nor gate: `0x26` as an
	// `AsyncOp` would make `asyncSurface` report a 🧵 built-in as async surface and `gate:async` refuse
	// it, which is the wrong gate naming the wrong proposal — the defect #956 asks about for
	// error-context, reintroduced deliberately. Separate fields make that unreachable rather than
	// merely avoided.
	ThreadOp byte
	// TableIdx is `thread.new-indirect`'s `tbl` operand: an index into the component's CORE TABLE space,
	// which is where the table of thread entry points lives. Its own field because no other canon kind
	// names a core table, and reusing `FuncIdx` would make a table index readable as a function's.
	TableIdx uint32
	// AsyncForm is the `async?` OPERAND some async built-ins carry — currently `subtask.cancel` (0x06) — and
	// `stream.read`'s (0x0f) `async` canonopt, which selects its form the same way (ADR 0122).
	// It is **not** `Opts.Async`, and the separation is load-bearing twice over: `Opts.Async` is the
	// canonopt vec's `async` marker on a lift/lower, and `asyncSurface` keys the gate's refusal message
	// on it — so setting it here would make a `subtask.cancel async` report as *"an async canon lower"*,
	// naming a construct the component does not contain.
	//
	// **The byte was read and thrown away** until grave #892: the decoder's `readAsyncQ` was
	// `func() error { _, err := r.byte(); return err }`. The two forms are semantically different — the
	// model's `canon_subtask_cancel(async_, i)` **waits** for resolution on the sync form and returns
	// BLOCKED only on the async one (def:canon_subtask_cancel) — so discarding it collapsed a distinction the ABI
	// draws, and Burroughs took the async branch for both. A conforming guest's synchronous drop glue
	// then met a BLOCKED it cannot handle and panicked.
	AsyncForm bool
	// Result is the value type a `canon task.return` (0x09) declares it returns, or nil for the empty
	// form. It is NOT the lift's result type — the two must agree, and the model checks exactly that
	// (`trap_if(result_type != task.ft.result)`, definitions.py:canon_task_return:"trap_if(result_type != task.ft.result)").
	//
	// **It was decoded and thrown away** until #903: `if _, err := r.resultList(); err != nil`. Harmless
	// while every result was a `u32`, because a u32's whole value is its flat word and the loop could lift
	// it later from the flat args alone. It is not harmless for anything else — the model lifts *inside*
	// `canon_task_return` (def:canon_task_return:"result = lift_flat_values(cx, MAX_FLAT_PARAMS,") precisely because the payload of a non-scalar lives in guest memory
	// behind a pointer the guest may reuse the moment it resumes. Lifting eagerly needs the type, so the
	// type has to survive the decode.
	//
	// Same shape as grave #892, in this same function: a field read off the wire and dropped, where the
	// dropping is invisible until a case arrives that distinguishes it.
	Result *ValType
}

// space is the index space a canon adds to: lift yields a component func; lower, the resource built-ins,
// and the async built-ins yield core funcs.
func (cn Canon) space() Space {
	if cn.Kind == CanonLift {
		return SpaceFunc
	}
	return SpaceCoreFunc
}

// isAsync reports whether this canon is async surface — a lift or lower carrying the `async` canonopt
// (the gate:async key), or an async canon built-in. The stream/future value types are async surface too,
// but they are caught in the type section (unmodeledValKind); this reports the canon-section markers.
func (cn Canon) isAsync() bool {
	return cn.Kind == CanonAsyncBuiltin || cn.Opts.Async
}

// externKindSpace maps a component import's extern kind to its index space.
func externKindSpace(k ExternKind) Space {
	switch k {
	case ExternFunc:
		return SpaceFunc
	case ExternValue:
		return SpaceValue
	case ExternType:
		return SpaceType
	case ExternComponent:
		return SpaceComponent
	case ExternInstance:
		return SpaceInstance
	default: // ExternCoreModule
		return SpaceCoreModule
	}
}

// InstantiateArg names a definition (by sortidx) supplied to a component instantiation.
type InstantiateArg struct {
	Name     string
	Sort     Sort
	CoreSort CoreSort
	Idx      uint32
}

// InlineExport is one export of an inline-exports component instance: a name and the
// definition it projects (by sortidx).
type InlineExport struct {
	Name     string
	Sort     Sort
	CoreSort CoreSort
	Idx      uint32
}

// Instance is a component instance: an instantiation of a component with named args, or inline exports.
type Instance struct {
	Instantiate   bool
	ComponentIdx  uint32
	Args          []InstantiateArg
	InlineExports []InlineExport
}

func (c *Component) parseCoreInstances(body []byte) error {
	r := &reader{b: body}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: core:instance count: %w", err)
	}
	for i := range n {
		ci, err := r.coreInstance()
		if err != nil {
			return fmt.Errorf("component: core:instance %d: %w", i, err)
		}
		c.CoreInstances = append(c.CoreInstances, ci)
		c.def(SpaceCoreInstance, SectionCoreInstance, len(c.CoreInstances)-1)
	}
	return endOf("core:instance", r, len(body))
}

func (r *reader) coreInstance() (CoreInstance, error) {
	disc, err := r.byte()
	if err != nil {
		return CoreInstance{}, err
	}
	switch disc {
	case 0x00:
		m, err := r.u32()
		if err != nil {
			return CoreInstance{}, err
		}
		n, err := r.u32()
		if err != nil {
			return CoreInstance{}, err
		}
		args := make([]CoreInstantiateArg, n)
		for i := range n {
			name, err := r.coreName()
			if err != nil {
				return CoreInstance{}, err
			}
			tag, err := r.byte()
			if err != nil {
				return CoreInstance{}, err
			}
			if tag != byte(CoreSortInstance) {
				return CoreInstance{}, fmt.Errorf("core:instantiatearg tag %#x is not instance (0x12)", tag)
			}
			idx, err := r.u32()
			if err != nil {
				return CoreInstance{}, err
			}
			args[i] = CoreInstantiateArg{Name: name, InstanceIdx: idx}
		}
		return CoreInstance{Instantiate: true, ModuleIdx: m, Args: args}, nil
	case 0x01:
		n, err := r.u32()
		if err != nil {
			return CoreInstance{}, err
		}
		exps := make([]CoreInlineExport, n)
		for i := range n {
			name, err := r.coreName()
			if err != nil {
				return CoreInstance{}, err
			}
			cs, idx, err := r.coreSortIdx()
			if err != nil {
				return CoreInstance{}, err
			}
			exps[i] = CoreInlineExport{Name: name, Sort: cs, Idx: idx}
		}
		return CoreInstance{InlineExports: exps}, nil
	default:
		return CoreInstance{}, fmt.Errorf("core:instanceexpr discriminant %#x is not 0x00/0x01", disc)
	}
}

func (c *Component) parseAliases(body []byte) error {
	r := &reader{b: body}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: alias count: %w", err)
	}
	for i := range n {
		a, err := r.alias()
		if err != nil {
			return fmt.Errorf("component: alias %d: %w", i, err)
		}
		c.Aliases = append(c.Aliases, a)
		c.def(a.space(), SectionAlias, len(c.Aliases)-1)
	}
	return endOf("alias", r, len(body))
}

func (r *reader) alias() (Alias, error) {
	sort, cs, err := r.sort()
	if err != nil {
		return Alias{}, err
	}
	disc, err := r.byte()
	if err != nil {
		return Alias{}, err
	}
	switch disc {
	case 0x00, 0x01:
		idx, err := r.u32()
		if err != nil {
			return Alias{}, err
		}
		name, err := r.coreName()
		if err != nil {
			return Alias{}, err
		}
		kind := AliasExport
		if disc == 0x01 {
			kind = AliasCoreExport
		}
		return Alias{Sort: sort, CoreSort: cs, Kind: kind, InstanceIdx: idx, Name: name}, nil
	case 0x02:
		ct, err := r.u32()
		if err != nil {
			return Alias{}, err
		}
		idx, err := r.u32()
		if err != nil {
			return Alias{}, err
		}
		// **Only an `outeraliassort` may be aliased from outside** (Binary.md: *"(if s in outeraliassort)"*): a
		// type, a component, a core type or a core module (Explainer.md's outer alias). Any other sort is a
		// malformedness, worded as the reference words it. Until ADR 0177's V2 judged outer aliases' indices, a
		// func's outer alias loaded; then the index rule rejected binary.wast 442, 451 and 473 as invalid, where the
		// suite has them malformed.
		//
		// NEUTER, run: drop this check, and TestAnOuterAliasOfAFuncIsMalformed reads a validation rejection, and the
		// lane's binary row 461 fails.
		if sort != SortType && sort != SortComponent && (sort != SortCore || cs != CoreSortType && cs != CoreSortModule) {
			b := byte(sort)
			if sort == SortCore {
				b = byte(cs)
			}
			return Alias{}, fmt.Errorf("invalid leading byte (%#x) for component outer alias kind", b)
		}
		return Alias{Sort: sort, CoreSort: cs, Kind: AliasOuter, Count: ct, Index: idx}, nil
	default:
		return Alias{}, fmt.Errorf("alias discriminant %#x is not 0x00/0x01/0x02", disc)
	}
}

func (c *Component) parseCanons(body []byte) error {
	r := &reader{b: body}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: canon count: %w", err)
	}
	for i := range n {
		cn, err := r.canon()
		if err != nil {
			return fmt.Errorf("component: canon %d: %w", i, err)
		}
		// `thread.new-indirect`'s `ft` is checked HERE, at load, because the definition stream is in
		// index order: every core type this canon can name was defined by an earlier section (#969).
		// NEUTER THIS to bring back the defect: an i64 `ft` over an i32 table entry then loads and runs.
		if cn.Kind == CanonThreadBuiltin && cn.ThreadOp == 0x27 {
			if ferr := c.checkNewIndirectFT(cn.TypeIdx); ferr != nil {
				return fmt.Errorf("component: canon %d: %w", i, ferr)
			}
		}
		c.Canons = append(c.Canons, cn)
		c.def(cn.space(), SectionCanon, len(c.Canons)-1)
	}
	return endOf("canon", r, len(body))
}

func (r *reader) canon() (Canon, error) {
	kind, err := r.byte()
	if err != nil {
		return Canon{}, err
	}
	switch kind {
	case 0x00: // canon lift: 0x00 func-sort, core func idx, opts, type idx
		return r.canonLiftLower(CanonLift, true)
	case 0x01: // canon lower: 0x00 func-sort, func idx, opts
		return r.canonLiftLower(CanonLower, false)
	case 0x02, 0x03, 0x04: // resource.new / resource.drop / resource.rep: a resource type index
		ti, err := r.u32()
		if err != nil {
			return Canon{}, err
		}
		return Canon{Kind: CanonResourceNew + CanonKind(kind-0x02), TypeIdx: ti}, nil
	case 0x05, 0x06, 0x09, 0x0a, 0x0b, 0x0c, 0x0d, 0x0e, 0x0f, 0x10, 0x11, 0x12, 0x13, 0x14,
		0x15, 0x16, 0x17, 0x18, 0x19, 0x1a, 0x1b, 0x1c, 0x1d, 0x1e, 0x1f, 0x20, 0x21, 0x22, 0x23,
		0x24, 0x25:
		// The async family (Binary.md @ fcdecfa3, 🔀 + 📝): recognized, not modeled. The operands are read
		// so the section advances exactly; the built-in refuses by name at bind under gate:async (ADR 0086).
		return r.canonAsyncBuiltin(kind)
	case 0x26:
		// **The MODELED 🧵 arm, and it is one opcode because one has an oracle** (ADR 0100 point 4:
		// *"Each form is built only once it has a wasmtime reading committed under `testdata`"*).
		// `thread.index` carries no immediates — `Binary.md`'s production is bare `0x26` — so there is
		// no operand reader here and the section advances by the discriminant alone.
		//
		// NEUTER THIS ARM to make `thread.index` unmodeled again: move `0x26` back to the refusal arm
		// below and `TestThreadIndexIsLoweredAndReturnsTheEntryThreadsIndex` fails on the refusal
		// rather than on a value.
		return Canon{Kind: CanonThreadBuiltin, ThreadOp: kind}, nil
	case 0x27:
		// `thread.new-indirect` (ADR 0100's second build slice). `Binary.md`:
		// `0x27 ft:<core:typeidx> tbl:<core:tableidx>`, so two u32 operands — the section must advance
		// past both or every canon after this one is misread.
		//
		// `ft` is read and kept, and checked against the `core:type` section after this canon is read
		// (`checkNewIndirectFT`, #969): any `ft` other than `(i32) -> ()` refuses at load, as the
		// toolchains do. The callee is checked against it at call time (`interp.ResolveTableFunc`).
		ft, err := r.u32()
		if err != nil {
			return Canon{}, fmt.Errorf("thread.new-indirect: ft: %w", err)
		}
		tbl, err := r.u32()
		if err != nil {
			return Canon{}, fmt.Errorf("thread.new-indirect: tbl: %w", err)
		}
		return Canon{Kind: CanonThreadBuiltin, ThreadOp: kind, TypeIdx: ft, TableIdx: tbl}, nil
	case 0x28:
		// `thread.resume-later` — bare `0x28`, no immediates.
		return Canon{Kind: CanonThreadBuiltin, ThreadOp: kind}, nil
	case 0x29, 0x2a, 0x2b, 0x2c, 0x2d:
		// `thread.suspend` and the four switching forms (ADR 0100's switching slice). `Binary.md` at the pin
		// gives each a fixed `0x00` after the discriminant; wasm-tools 1.258.0 reads that byte as
		// `cancellable` and would emit `0x01` for the cancellable variant. `0x01` is refused by name rather
		// than run as though it were `0x00`, and any other byte is malformed.
		//
		// **The reason was measured on the chair's step 3** (`TestTheCancellableSuspendIsRefusedByName`). The
		// pin defines no cancellable form: `canon_thread_suspend` takes no flag. wasmtime 49.0.2 accepts
		// one, but in `cmthreads/cancel-suspended-cancellable.wasm` it does not wake the suspended Thread on
		// cancellation either. That leaves no oracle with a behaviour to model. A non-cancellable suspended
		// Thread's cancel is delivered at its callback loop, as both oracles do
		// (`TestACancelRequestedWhileSuspendedIsDeliveredAtTheLoop`).
		b, err := r.byte()
		if err != nil {
			return Canon{}, fmt.Errorf("%s: %w", threadBuiltinNames[kind], err)
		}
		switch b {
		case 0x00:
			return Canon{Kind: CanonThreadBuiltin, ThreadOp: kind}, nil
		case 0x01:
			return Canon{}, &threadBuiltinError{msg: fmt.Sprintf("canon %s (%#x) cancellable is a "+
				"shared-everything-threads form this engine does not support: cancellation delivered to a "+
				"suspended Thread is not modelled (ADR 0100)", threadBuiltinNames[kind], kind)}
		default:
			return Canon{}, fmt.Errorf("%s: byte %#x after the discriminant is not 0x00", threadBuiltinNames[kind], b)
		}
	case 0x2e, 0x2f:
		// `stream.forward` and `future.forward`, the ➡️ productions upstream #717 added. They are in the pin
		// from 2e7895c. Refused BY NAME: no toolchain emits them yet (wasm-tools 1.258.0 rejects the opcode as
		// an invalid leading byte), so there is no oracle reading to model them against, and ADR 0102 follows
		// the toolchains' stricter refusal until Burroughs implements and witnesses what the pin admits.
		// Before this arm, they fell to `default` with no name and no sentinel.
		//
		// NEUTER THIS ARM, and `TestTheForwardBuiltinsAreRefusedByName` fails on the missing sentinel.
		name := map[byte]string{0x2e: "stream.forward", 0x2f: "future.forward"}[kind]
		return Canon{}, fmt.Errorf("%w: canon %s (%#x) is the ➡️ forwarding proposal (upstream #717), which this "+
			"engine does not model: no toolchain emits it yet, so there is no oracle reading", ErrUnsupportedForm,
			name, kind)
	case 0x40, 0x41, 0x42:
		// NEUTER THIS ARM to reproduce #957: delete it and the family falls through to `default`
		// again, returning `canon built-in 0x29 is not modeled (this slice: …)` with no sentinel and
		// exit 1. Named here because this is the line a reader would reach for.
		//
		// The 🧵 shared-everything-threads family: refused BY NAME, as unsupported, right here (#957).
		// **This case arm is the set** — `threadBuiltinNames` only spells it, and a test holds the two
		// equal in both directions so neither can gain a member alone. The operands are deliberately
		// not read: see threadbuiltins.go for why reading them would be worse than refusing here.
		return Canon{}, threadBuiltinRefusal(kind)
	default:
		return Canon{}, fmt.Errorf("canon built-in %#x is not modeled (this slice: lift, lower, resource.new/drop/rep, the async family)", kind)
	}
}

// canonAsyncBuiltin reads one async canon built-in's operands (advancing the reader exactly per Binary.md)
// and records it as CanonAsyncBuiltin. The semantics are slice 1's; this shell recognizes the shape so
// the canon section decodes to bind, where gate:async refuses it. The 🧵 thread family is not here — it
// stays a decode refusal (`canon`'s default), being out of the async tier's scope.
func (r *reader) canonAsyncBuiltin(op byte) (Canon, error) {
	c := Canon{Kind: CanonAsyncBuiltin, AsyncOp: op}
	// async? is a single byte (0x00 absent / 0x01 async); typeidx and memidx are u32; opts is a canonopt
	// vec; context.get/set carry a core:valtype byte + u32; task.return a resultlist + opts; the
	// waitable-set.wait/poll and thread.yield forms carry a fixed 0x00 before their operand.
	// `async?` is 0x00 (absent) or 0x01 (async). **Captured, not discarded** — this was
	// `func() error { _, err := r.byte(); return err }`, which read the byte and dropped it, collapsing
	// the two forms the model distinguishes (grave #892). A value other than 0x00/0x01 is refused rather
	// than coerced: the old form accepted anything a byte could hold, so a malformed component decoded
	// as one of the two valid forms by accident of which branch `!= 0` happened to pick.
	readAsyncQ := func() error {
		b, err := r.byte()
		if err != nil {
			return err
		}
		switch b {
		case 0x00:
			c.AsyncForm = false
		case 0x01:
			c.AsyncForm = true
		default:
			return fmt.Errorf("async built-in %#x: async? is %#x, not 0x00/0x01", op, b)
		}
		return nil
	}
	// **A stream or future built-in's type index is KEPT** (#1271, ADR 0124), in TypeIdx, which the walk carries to
	// the binding: the element the built-in names is what its end's type is checked against (def:copy:"trap_if(end.t
	// != stream_or_future_t.t)"), what a copy strides by, and what decides whether a copy within one instance traps
	// (def:End.copy). It was read and dropped for every one of them but stream.read, so future.write classified its
	// element as type 0's.
	//
	// NEUTER: drop it again (read the u32, leave TypeIdx 0), and TestAFutureCopyWithinAnInstanceFollowsThePinsElementRule's
	// bool-type1 copies type 0's u8 rather than trapping.
	keepIdx := func() error {
		ti, err := r.u32()
		c.TypeIdx = ti
		return err
	}
	readOpts := func() error { _, err := r.canonOpts(); return err }
	switch op {
	case 0x05, 0x0d, 0x1e, 0x1f, 0x22, 0x23, 0x24, 0x25:
		// task.cancel, subtask.drop, error-context.drop, waitable-set.new/.drop, waitable.join,
		// backpressure.inc/.dec — no operands.
	case 0x06: // subtask.cancel: async?
		return c, readAsyncQ()
	case 0x09: // task.return: resultlist + opts
		// Through `resultList`, the one decoder (grave #885). This case read the discriminant itself and
		// accepted only `0x00`, so an async-lifted export returning **nothing** — whose `task.return`
		// encodes the empty form `0x01 0x00` — was unloadable. `funcType` had decoded both arms correctly
		// 200 lines away the whole time: two decoders for one encoding, only one of them total.
		//
		// **Both the result type and the opts are now CAPTURED** (#903), where this read each and dropped
		// it. The eager lift needs the type to lift against and the memory to lift from, and both were
		// already on the wire — see `Canon.Result` for why dropping them was invisible while every result
		// was a `u32`.
		rl, err := r.resultList()
		if err != nil {
			return Canon{}, err
		}
		c.Result = rl
		opts, err := r.canonOpts()
		if err != nil {
			return Canon{}, err
		}
		c.Opts = opts
		return c, nil
	case 0x0a, 0x0b: // context.get / context.set: core:valtype (one byte) + u32 slot index
		if _, err := r.byte(); err != nil { // the core:valtype (i32/i64) — i32 in slice-1 scope
			return Canon{}, err
		}
		// The slot index is a STATIC operand (which context slot this get/set names), captured into
		// TypeIdx (unused by non-lift canons) so the walk can bind the built-in to it (gate:async inc 4).
		slot, err := r.u32()
		if err != nil {
			return Canon{}, err
		}
		c.TypeIdx = slot
		return c, nil
	case 0x0c: // thread.yield: a fixed 0x00 (the 🔀 form)
		b, err := r.byte()
		if err != nil {
			return Canon{}, err
		}
		if b != 0x00 {
			return Canon{}, fmt.Errorf("canon thread.yield not followed by 0x00 (got %#x)", b)
		}
	case 0x0e, 0x13, 0x14, 0x15, 0x1a, 0x1b: // stream/future .new/.drop-*: typeidx, KEPT
		return c, keepIdx()
	case 0x0f: // stream.read: typeidx + opts, both KEPT (ADR 0122)
		// **The read writes guest memory, so its `(memory $m)` must survive the decode**: the binding's caller
		// is bound to it, and the copy into the reader writes through that caller. The type index is kept as
		// every stream built-in's is (keepIdx above). The `async` canonopt is the read's FORM — the
		// pin's `copy` returns BLOCKED only for an async read (def:copy:"return [BLOCKED]") — so it lands in
		// AsyncForm, `subtask.cancel`'s selector, and not in Opts.Async, which asyncSurface would report as an
		// async canon lower this component may not contain.
		ti, err := r.u32()
		if err != nil {
			return Canon{}, err
		}
		c.TypeIdx = ti
		opts, err := r.canonOpts()
		if err != nil {
			return Canon{}, err
		}
		c.Opts.Memory = opts.Memory
		c.AsyncForm = opts.Async
		// **Its `(realloc $f)` is kept too** (ADR 0134): a host stream whose element carries a string, read-directory's
		// `stream<directory-entry>`, lowers each name through the reader's `cabi_realloc`, on the reader's own call. It
		// was read and dropped, so the read's caller had no realloc to call.
		//
		// NEUTER, run: drop it again, and TestFSReadDirectoryMatchesBothOracles' fifteen rows that lower an entry trap at
		// their first name, in both gate states, "this canon lower declared no realloc option"; only empty and file-fd,
		// which lower none, pass.
		c.Opts.Realloc = opts.Realloc
		return c, nil
	case 0x10, 0x16, 0x17: // stream.write, future .read/.write: typeidx (KEPT) + opts
		if err := keepIdx(); err != nil {
			return Canon{}, err
		}
		// **The `(memory $m)` is kept for these too** (grave #1270, ADR 0122). It was read and dropped, so each one's caller
		// fell back to its declaring core instance's memory 0. A wit-component guest declares these built-ins in
		// its shim's fixup instance, which has no memory, so the first future.read of a host future that resolves
		// with a payload — read-via-stream's, at the end of stdin — failed its completion with "the instance
		// that declared this host function has no memory 0". No guest had read a host future's payload before:
		// std never drops stdout, so write-via-stream's future never resolves under it.
		//
		// NEUTER: drop the memory again, and TestP3CatMatchesWasmtime's future read at the end of input traps.
		opts, err := r.canonOpts()
		if err != nil {
			return Canon{}, err
		}
		c.Opts.Memory = opts.Memory
		// **A future copy's `async` canonopt is its FORM, and is kept** (#1352), as stream.read's is: the pin's copy
		// returns BLOCKED only for an async copy and waits for its own event otherwise (def:copy). It was dropped, so a
		// sync future.read or future.write was bound as the async form and returned BLOCKED to a caller that cannot
		// take it. stream.write's (0x10) is still dropped: its sync form is bound as the async one, which is not this
		// issue's.
		//
		// NEUTER, run: drop it again, and every future copy is bound as the SYNC form, since the binding now reads it:
		// TestASyncFutureCopyBlocksAsThePinDoes' sync-write-to-parked-read and sync-read-of-parked-write rows (both gate
		// states) fail at their 10 s bound, the async copy each parks first now a sync wait nothing wakes. The package
		// run under it was stopped, as every guest that parks a future copy hangs.
		if op != 0x10 {
			c.AsyncForm = opts.Async
		}
		return c, nil
	case 0x11, 0x12, 0x18, 0x19: // stream/future .cancel-read/.cancel-write: typeidx (KEPT) + async?
		if err := keepIdx(); err != nil {
			return Canon{}, err
		}
		return c, readAsyncQ()
	case 0x1c, 0x1d: // error-context.new / .debug-message: opts
		return c, readOpts()
	case 0x20, 0x21: // waitable-set.wait / .poll: a fixed 0x00 then a core:memoryidx
		b, err := r.byte()
		if err != nil {
			return Canon{}, err
		}
		if b != 0x00 {
			return Canon{}, fmt.Errorf("canon waitable-set.wait/poll not followed by 0x00 (got %#x)", b)
		}
		// The memoryidx is where waitable-set.wait stores its event (definitions.py unpack_event). Capture
		// it into Opts.Memory so the walk resolves it with the same lowerMemory path a canon lower uses
		// (gate:async 2a-i-B-2).
		mi, err := r.u32()
		if err != nil {
			return Canon{}, err
		}
		c.Opts.Memory = &mi
		return c, nil
	}
	return c, nil
}

// canonLiftLower reads the shared tail of lift and lower: a 0x00 func-sort byte, the func index, the
// options, and (lift only) the component function type index.
func (r *reader) canonLiftLower(kind CanonKind, lift bool) (Canon, error) {
	sortByte, err := r.byte()
	if err != nil {
		return Canon{}, err
	}
	if sortByte != 0x00 {
		return Canon{}, fmt.Errorf("canon lift/lower: sort byte %#x is not func (0x00)", sortByte)
	}
	f, err := r.u32()
	if err != nil {
		return Canon{}, err
	}
	opts, err := r.canonOpts()
	if err != nil {
		return Canon{}, err
	}
	c := Canon{Kind: kind, FuncIdx: f, Opts: opts}
	if lift {
		ti, err := r.u32()
		if err != nil {
			return Canon{}, err
		}
		c.TypeIdx = ti
	}
	return c, nil
}

func (r *reader) canonOpts() (CanonOpts, error) {
	n, err := r.u32()
	if err != nil {
		return CanonOpts{}, err
	}
	opts := CanonOpts{StringEncoding: "utf8"}
	seen := map[string]bool{}
	for range n {
		disc, err := r.byte()
		if err != nil {
			return CanonOpts{}, err
		}
		// **Each option at most once** (#1314; CanonicalABI.md's canonopt validation: *"can be specified at most
		// once in any particular list of options"*, and string-encoding *"at most once, regardless of N"*). The
		// list was folded into the struct, so a second `memory` silently replaced the first and two encodings
		// kept the last. wasm-tools 1.258.0 and wasmtime 49.0.3 refuse both at parse. Refused here, at decode,
		// because it is a property of the list alone and the struct cannot express it afterwards.
		//
		// NEUTER, run: drop this refusal, and TestACanonOptionTheModelRefusesIsInvalid's repeated-option rows load.
		if name := canonOptName(disc); name != "" {
			if seen[name] {
				return CanonOpts{}, fmt.Errorf("%w: canonical option `%s` is specified more than once",
					ErrCanonOptionInvalid, name)
			}
			seen[name] = true
		}
		switch disc {
		case 0x00:
			opts.StringEncoding = "utf8"
		case 0x01:
			opts.StringEncoding = "utf16"
		case 0x02:
			opts.StringEncoding = "latin1+utf16"
		case 0x03, 0x04, 0x05, 0x07:
			v, err := r.u32()
			if err != nil {
				return CanonOpts{}, err
			}
			switch disc {
			case 0x03:
				opts.Memory = &v
			case 0x04:
				opts.Realloc = &v
			case 0x05:
				opts.PostReturn = &v
			case 0x07: // callback (core func idx): a stackless-async lift's callback
				opts.Callback = &v
			}
		case 0x06: // async: this lift/lower uses the async ABI — gate:async's key (ADR 0086)
			opts.Async = true
		default:
			return CanonOpts{}, fmt.Errorf("canonopt discriminant %#x is undefined", disc)
		}
	}
	return opts, nil
}

// canonOptName is the option a canonopt discriminant spells, the three encodings being one option, or "" for an
// undefined discriminant (which canonOpts refuses as such).
func canonOptName(disc byte) string {
	switch disc {
	case 0x00, 0x01, 0x02:
		return "string-encoding"
	case 0x03:
		return "memory"
	case 0x04:
		return "realloc"
	case 0x05:
		return "post-return"
	case 0x06:
		return "async"
	case 0x07:
		return "callback"
	default:
		return ""
	}
}

// checkCanonOpts applies the canonopt validation rules that need no resolved index space to every lift and
// lower, once the whole definition stream is in (#1314). Each is CanonicalABI.md's `canonopt` validation at
// CANON_PIN, and wasm-tools 1.258.0 and wasmtime 49.0.3 refuse each at parse, with the message quoted:
//
//   - `async` *"is only allowed when used with an `async` function type in canon lift or canon lower"*
//     ("the `async` canonical option requires an async function type"). The lift's half is here, where its
//     type index resolves; the lower's needs its callee's type and is in the walk (walk.go).
//   - `async` *"cannot be present with `post-return`"* ("cannot specify post-return function in async").
//   - `callback` *"cannot be present without `async` and is only allowed with canon lift"* ("cannot specify
//     callback without async"; "canonical option `callback` cannot be specified for lowerings").
//   - `post-return` *"only allowed on canon lift"* ("canonical option `post-return` cannot be specified for
//     lowerings").
//   - *"if `realloc` is present then `memory` must be present"* ("canonical option `realloc` requires `memory`
//     to also be specified").
//
// The pinned reference has none of these as a `trap_if`: def:canon_lift reads `opts.async_` and never compares
// it with `ft.async_`, so a sync-typed async lift ran there and here. That it ran is the defect, and the rule
// is validation's, so it is refused at load as ErrCanonOptionInvalid, which the public doors report as
// ErrInvalid. A lift whose type index does not resolve to a function type here is not judged by the first
// rule, which is the one case it skips.
//
// NEUTER, run: return nil at the top, and the six rows of TestACanonOptionTheModelRefusesIsInvalid these rules
// refuse load, the specimen among them. Drop only the type arm, and the specimen is the one row that loads.
func (c *Component) checkCanonOpts() error {
	for i, cn := range c.Canons {
		if cn.Kind != CanonLift && cn.Kind != CanonLower {
			continue
		}
		o := cn.Opts
		var rule string
		switch {
		case cn.Kind == CanonLower && o.PostReturn != nil:
			rule = "`post-return` is only allowed on canon lift"
		case cn.Kind == CanonLower && o.Callback != nil:
			rule = "`callback` is only allowed on canon lift"
		case o.Callback != nil && !o.Async:
			rule = "`callback` cannot be present without `async`"
		case o.Async && o.PostReturn != nil:
			rule = "`async` cannot be present with `post-return`"
		case o.Realloc != nil && o.Memory == nil:
			rule = "`realloc` requires `memory` to also be present"
		case cn.Kind == CanonLift && o.Async && !c.liftTypeIsAsync(cn):
			// The specimen: wasi:cli/run@0.2.x's `run`, `func() -> result`, lifted async with a callback.
			rule = "the `async` option requires an async function type, and its type is not async"
		default:
			continue
		}
		return fmt.Errorf("%w: %s: %s (CanonicalABI.md, canonopt validation)", ErrCanonOptionInvalid,
			c.canonSite(i), rule)
	}
	return nil
}

// liftTypeIsAsync reports whether a lift's function type is async, and true when its type index does not
// resolve to a function type here, which checkCanonOpts does not judge.
func (c *Component) liftTypeIsAsync(cn Canon) bool {
	td, ok := c.sectionTypeAt()(cn.TypeIdx)
	if !ok || td.Kind != TDFunc || td.Func == nil {
		return true
	}
	return td.Func.Async
}

// canonSite names the canon at c.Canons[i] for a refusal: a lift by the export that exports the function it
// defines, or the instance export that does (wasi:cli/run's `run` is one), and otherwise by its index.
func (c *Component) canonSite(i int) string {
	if c.Canons[i].Kind != CanonLift {
		return fmt.Sprintf("canon %d, a lower", i)
	}
	var ord uint32
	for _, d := range c.Defs {
		if d.Section == SectionCanon && d.Item == i {
			break
		}
		if d.Space == SpaceFunc {
			ord++
		}
	}
	for _, e := range c.Exports {
		if e.Kind == SortFunc && e.Index == ord {
			return fmt.Sprintf("the canon lift exported as %q", e.Name)
		}
	}
	for _, in := range c.Instances {
		for _, e := range in.InlineExports {
			if e.Sort == SortFunc && e.Idx == ord {
				return fmt.Sprintf("the canon lift an instance exports as %q", e.Name)
			}
		}
	}
	return fmt.Sprintf("canon %d, a lift defining func %d", i, ord)
}

func (c *Component) parseInstances(body []byte) error {
	r := &reader{b: body}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: instance count: %w", err)
	}
	for i := range n {
		in, err := r.instance()
		if err != nil {
			return fmt.Errorf("component: instance %d: %w", i, err)
		}
		c.Instances = append(c.Instances, in)
		c.def(SpaceInstance, SectionInstance, len(c.Instances)-1)
	}
	return endOf("instance", r, len(body))
}

func (r *reader) instance() (Instance, error) {
	disc, err := r.byte()
	if err != nil {
		return Instance{}, err
	}
	switch disc {
	case 0x00:
		ci, err := r.u32()
		if err != nil {
			return Instance{}, err
		}
		n, err := r.u32()
		if err != nil {
			return Instance{}, err
		}
		args := make([]InstantiateArg, n)
		for i := range n {
			name, err := r.coreName()
			if err != nil {
				return Instance{}, err
			}
			sort, cs, idx, err := r.sortIdxFull()
			if err != nil {
				return Instance{}, err
			}
			args[i] = InstantiateArg{Name: name, Sort: sort, CoreSort: cs, Idx: idx}
		}
		return Instance{Instantiate: true, ComponentIdx: ci, Args: args}, nil
	case 0x01:
		n, err := r.u32()
		if err != nil {
			return Instance{}, err
		}
		exps := make([]InlineExport, n)
		names := nameScope{} // an instance's exports are one scope (Binary.md's strong-uniqueness bullet)
		for i := range n {
			name, err := r.name()
			if err != nil {
				return Instance{}, err
			}
			sort, cs, idx, err := r.sortIdxFull()
			if err != nil {
				return Instance{}, err
			}
			if err := names.add("export", name); err != nil {
				return Instance{}, err
			}
			exps[i] = InlineExport{Name: name, Sort: sort, CoreSort: cs, Idx: idx}
		}
		return Instance{InlineExports: exps}, nil
	default:
		return Instance{}, fmt.Errorf("instanceexpr discriminant %#x is not 0x00/0x01", disc)
	}
}

// endOf requires a section's structured body to have been consumed exactly, turning a vec desync into a
// loud error rather than a silent mis-parse.
func endOf(what string, r *reader, n int) error {
	if r.pos != n {
		return fmt.Errorf("component: %s section: consumed %d of %d bytes", what, r.pos, n)
	}
	return nil
}
