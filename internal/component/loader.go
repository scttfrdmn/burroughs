// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

// Package component is the WebAssembly component-model binary loader (contract §6, the p3 track).
//
// This slice is **structural, not behavioural** (ADR 0084, Phase 2 slice 1): it parses the component
// binary format — the preamble, the top-level section sequence, the embedded core modules, and the
// import/export names and their kinds — so a loaded component can be enumerated and its core modules
// reached. It does **not** lift or lower values across the Canonical ABI; that is slice 2.
//
// The grammar is read at the pinned spec commit `WebAssembly/component-model @ fcdecfa3` (ADR 0084; moved from
// 2bed77e on 2026-10-17 and from 2e7895c on 2026-12-14, #1689, and every claim below re-checked against that
// Binary.md. Its grammar moved at the second move only by the 💍 `union` type, which `valTypeFromOpcode` refuses by
// name).
// The internal contents of the type, canon, instance, alias, core-instance/core-type, and value
// sections are walked at the framing level and recorded, not interpreted — their semantics belong to
// later slices. An undefined section id refuses at load with the id named, the unknown-opcode
// discipline (contract §9).
package component

import (
	"encoding/binary"
	"errors"
	"fmt"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// ErrCoreModuleInvalid and ErrCoreModuleDeclined are a component core module's validation verdicts, the same
// two the core path reaches through `validate.Module` (#1162).
//
// **Until #1162 no core module inside a component met the validator.** Core `Instantiate` and
// `WASIP1Config.Run` validate before they instantiate; the component loader decoded each core module and
// handed it on, so a module the spec rejects loaded, and its exports ran. Measured on v0.12.0: a core
// function declaring an `i32` result and pushing an `i64` returned `u32(1)` through `Component.Call`, with no
// error, and a `local.get 5` with no locals reached the interpreter's `ErrNotValidated` check from a public
// path, which is #1134's census finding. The validator runs here, right after each core module is decoded, so
// every core module is validated whether or not anything instantiates it, as component validation requires.
//
// **A declined core module is refused, not run.** The core path runs a declined module unless `Strict` (ADR
// 0029) and reports the decline through `Instance.Decline`. A component has neither a `Strict` nor a
// `Decline`, so a decline that ran would have nowhere to be reported. Refusing is the reversible direction,
// and no default-lane construct declines today (#1134's census).
var (
	ErrCoreModuleInvalid  = errors.New("component: core module is invalid")
	ErrCoreModuleDeclined = errors.New("component: core module uses a construct the validator has no rule for")
)

// ErrNotComponent is returned when the bytes are not a component: bad magic, or the preamble's layer
// is not 1 (a core module is layer 0). It is a distinct sentinel so a caller can tell "not a component"
// from a malformed one.
var ErrNotComponent = errors.New("component: not a component binary")

// SectionKind is a top-level component section id (Binary.md @ fcdecfa3).
type SectionKind uint8

// The thirteen top-level section kinds the pin defines. An id past [SectionValue] is undefined and
// refused at load.
const (
	SectionCustom       SectionKind = 0
	SectionCoreModule   SectionKind = 1
	SectionCoreInstance SectionKind = 2
	SectionCoreType     SectionKind = 3
	SectionComponent    SectionKind = 4
	SectionInstance     SectionKind = 5
	SectionAlias        SectionKind = 6
	SectionType         SectionKind = 7
	SectionCanon        SectionKind = 8
	SectionStart        SectionKind = 9
	SectionImport       SectionKind = 10
	SectionExport       SectionKind = 11
	SectionValue        SectionKind = 12
)

func (k SectionKind) String() string {
	switch k {
	case SectionCustom:
		return "custom"
	case SectionCoreModule:
		return "core:module"
	case SectionCoreInstance:
		return "core:instance"
	case SectionCoreType:
		return "core:type"
	case SectionComponent:
		return "component"
	case SectionInstance:
		return "instance"
	case SectionAlias:
		return "alias"
	case SectionType:
		return "type"
	case SectionCanon:
		return "canon"
	case SectionStart:
		return "start"
	case SectionImport:
		return "import"
	case SectionExport:
		return "export"
	case SectionValue:
		return "value"
	default:
		return fmt.Sprintf("unknown(%d)", uint8(k))
	}
}

// Sort is a component sort — the kind an export names and a sortidx carries (Binary.md `sort`).
type Sort uint8

// The component-level sorts, plus [SortCore] for a core:sortidx (its sub-sort byte is not modelled at
// this slice; an export naming a core sort records [SortCore]).
const (
	SortCore      Sort = iota // 0x00 <core:sort>
	SortFunc                  // 0x01
	SortValue                 // 0x02
	SortType                  // 0x03
	SortComponent             // 0x04
	SortInstance              // 0x05
)

func (s Sort) String() string {
	switch s {
	case SortCore:
		return "core"
	case SortFunc:
		return "func"
	case SortValue:
		return "value"
	case SortType:
		return "type"
	case SortComponent:
		return "component"
	case SortInstance:
		return "instance"
	default:
		return fmt.Sprintf("sort(%d)", uint8(s))
	}
}

// ExternKind is the kind an import's externtype declares (Binary.md `externtype`).
type ExternKind uint8

// The externtype cases. The leading discriminant selects the kind; [ExternCoreModule] is the two-byte
// `0x00 0x11` case (a core module).
const (
	ExternCoreModule ExternKind = iota
	ExternFunc
	ExternValue
	ExternType
	ExternComponent
	ExternInstance
)

func (k ExternKind) String() string {
	switch k {
	case ExternCoreModule:
		return "core:module"
	case ExternFunc:
		return "func"
	case ExternValue:
		return "value"
	case ExternType:
		return "type"
	case ExternComponent:
		return "component"
	case ExternInstance:
		return "instance"
	default:
		return fmt.Sprintf("extern(%d)", uint8(k))
	}
}

// Import is one component-level import: its name and the kind of thing it imports.
type Import struct {
	Name string
	Kind ExternKind
	// TypeIndex is the component type index the import's externtype names — the instance/func/component
	// type. Meaningful for ExternInstance (the imported instance's type, whose export signatures a
	// binding refusal resolves), ExternFunc, and ExternComponent, and for an ExternType bound `eq`, whose
	// target it is (ADR 0118); 0 otherwise.
	TypeIndex uint32
	// SubResource marks an ExternType import bound `sub resource`: a fresh resource type, whose identity is
	// the import's name (ADR 0118).
	SubResource bool
}

// Export is one component-level export: its name and the sort it names.
type Export struct {
	Name string
	Kind Sort
	// Index is the sortidx's index — which func, instance, or other definition of that sort this export
	// names.
	//
	// **It was read and discarded** until #903: `parseExports` called `sortIdx`, which reads the index and
	// drops it, and `exportRef` then returned the **last** definition of the matching sort for every
	// export name. With one exported func that is right by luck; with two it hands every name the same
	// function, and the second lift's signature silently answers for the first. Found by the first fixture
	// in the tree to export two lifts — nothing else ever had.
	//
	// `sortIdxFull` already existed and already returned the index, for instantiation args that must
	// resolve a space. So this is the third field in this slice that was on the wire the whole time.
	Index uint32
	// FreshResource marks a type export ascribed `(type (sub resource))`, which exports a resource distinct from the
	// one it names (resources.wast: "multiple exports of one resource with export ascription"). ADR 0177's V4
	// reads it (instanceRID).
	FreshResource bool
	// Ascribed marks an export with an ascribed externtype, of kind AscKind naming type AscType (a function or
	// instance type's index; 0 for a type bound). The ascription is the export's visible type, which ADR 0177's V5
	// judges for external visibility in place of the definition's (checkVisibility).
	Ascribed bool
	AscKind  ExternKind
	AscType  uint32
}

// Section records one top-level section's kind and byte size, in file order — the structural spine an
// enumeration reports.
type Section struct {
	Kind SectionKind
	Size uint32
}

// Component is a loaded component's structure: the section sequence, the decoded embedded core modules,
// and the component-level imports and exports. It holds no lift/lower state: that is the walk's, per
// instance.
//
// **It is the loaded form every instance of a component is walked from, and nothing writes it after
// [LoadWithFeatures] returns** (ADR 0141). The root package's `Component` and its serving pool make every
// instance from one of these ([Component.Instantiate]), so its core modules, ADR 0002's internal form inside
// them, its type information and its nested components' loaded forms are shared by all of them at once, from
// several goroutines. Everything an instance writes, the walk creates for it. A field or a cache that is
// written after load belongs on the walker, not here.
type Component struct {
	Version          uint16
	Sections         []Section
	CoreModules      []*bin.Module
	Imports          []Import
	Exports          []Export
	CoreInstances    []CoreInstance
	CoreTypes        []CoreTypeDef // core:type entries (id 3), decoded only as far as #969 needs
	Aliases          []Alias
	Canons           []Canon
	Instances        []Instance
	Types            []TypeDef // component type definitions (id 7), decoded to the guest-driven depth
	NestedComponents [][]byte  // raw bytes of each nested component (id 4), for recursive instantiation

	// Defs is every definition in stream order, each tagged with the index space it adds to — the
	// structure the cross-sort ordering rule needs (the B.1 finding). The engine walks it in order.
	Defs []Def

	// nestedForms is each nested component's loaded form, or the error its load gave, in NestedComponents'
	// order (ADR 0141). They are loaded once, at load, so every walk of this component shares them and none
	// of them is written after load. A decline is kept rather than returned, so the walk reports it where it
	// always has: at that component's step (walker.componentStep). Any other load error fails this component's
	// load (ADR 0177 choice 4, checkNested); this said every error was kept until that choice.
	nestedForms []nestedForm

	// rawVals is each type definition's value type as decoded, in Types' order, before resolveDefined inlined the
	// indices it names (the zero ValType for a definition of another kind). ADR 0177's V5 reads a definition's parts
	// by those indices, since whether a part has an externally visible name is a property of the index, not of the
	// type it resolves to (checkVisibility).
	rawVals []ValType

	// typeEscapes are the outer type aliases inside this component's type definitions that name an enclosing
	// component's type (#1667). The reader cannot resolve them, so checkOuterAliases judges them with the enclosing
	// components.
	typeEscapes []outerEscape
}

// nestedForm is one nested component's load: its loaded form, or the error loading it gave.
type nestedForm struct {
	c   *Component
	err error
}

// loadNested loads every nested component once (ADR 0141), with the default feature set, which is what the walk's
// `Load` of each used, so nothing a walk reaches changes.
//
// Each is loaded with its enclosing scopes (outers, innermost last), so its outer aliases are judged against the
// definitions that precede it in each (ADR 0177's V2 and V4, checkOuterAliases): this component, counted to the
// nested component's position, after the scopes enclosing this one.
func (c *Component) loadNested(outers []enclosing) {
	c.nestedForms = make([]nestedForm, len(c.NestedComponents))
	var count spaceCounts
	for _, d := range c.Defs {
		if d.Section == SectionComponent && d.Item < len(c.NestedComponents) {
			within := append(append([]enclosing(nil), outers...), enclosing{counts: count, c: c})
			nc, err := loadComponent(c.NestedComponents[d.Item], bin.DefaultFeatures(), within)
			c.nestedForms[d.Item] = nestedForm{c: nc, err: err}
		}
		count[d.Space]++
	}
}

// spaceCounts is one component's index-space sizes at a point in its definition stream, indexed by Space.
type spaceCounts [SpaceCoreTag + 1]uint32

// enclosing is one scope enclosing a nested component: the enclosing component, and its index-space sizes at the
// nested component's position. An outer alias may name only a definition those sizes count (V2), and a type it
// names may not refer to a resource (V4), which is read from the component.
type enclosing struct {
	counts spaceCounts
	c      *Component
}

// nestedComponent is the i'th nested component's loaded form, or the error its load gave. A Component that
// LoadWithFeatures did not make (a test's literal) has no forms, so its nested component is loaded here.
func (c *Component) nestedComponent(i int) (*Component, error) {
	if i < len(c.nestedForms) {
		return c.nestedForms[i].c, c.nestedForms[i].err
	}
	return Load(c.NestedComponents[i])
}

// componentVersion is the format version at the pin (Binary.md @ fcdecfa3: version 0x000d, layer
// 0x0001). A different version is a different format and refuses at load, named — the same discipline
// as an unknown opcode, because the loader was written against exactly one spec state.
const (
	componentVersion = 0x000d
	componentLayer   = 0x0001
)

// Load parses a component binary into its structure. It validates the preamble, walks every top-level
// section, decodes the embedded core modules through the existing core decoder, and extracts the
// import and export names and kinds. An undefined section id, an unexpected version, or a section whose
// structured body does not consume exactly its declared size is refused, named.
// Load decodes a component, decoding its core modules with bin.DefaultFeatures(). It is
// LoadWithFeatures at the default set — kept so every existing caller is unchanged by ADR 0088's
// capability surface.
func Load(b []byte) (*Component, error) { return LoadWithFeatures(b, bin.DefaultFeatures()) }

// LoadWithFeatures decodes a component, decoding its core modules with the caller's feature set
// (ADR 0088). The set is what an embedder says their artifact requires: a Go component, for
// instance, carries atomics whether or not the program has threads, so it cannot decode under the
// default. A capability the caller did NOT supply is still refused by name at decode — the refusal
// becomes conditional on the set rather than disappearing.
func LoadWithFeatures(b []byte, feats bin.Features) (*Component, error) {
	return loadComponent(b, feats, nil)
}

// loadComponent is LoadWithFeatures for a component enclosed by the scopes outers sizes, innermost last: none for a
// top-level component, and its parent's chain for a nested one (loadNested).
func loadComponent(b []byte, feats bin.Features, outers []enclosing) (*Component, error) {
	if len(b) < 8 || string(b[0:4]) != "\x00asm" {
		return nil, fmt.Errorf("%w: bad magic", ErrNotComponent)
	}
	version := binary.LittleEndian.Uint16(b[4:6])
	layer := binary.LittleEndian.Uint16(b[6:8])
	if layer != componentLayer {
		return nil, fmt.Errorf("%w: layer %d (a core module is layer 0)", ErrNotComponent, layer)
	}
	if version != componentVersion {
		return nil, fmt.Errorf("component: version %#x, loader is pinned to %#x", version, componentVersion)
	}

	c := &Component{Version: version}
	r := &reader{b: b, pos: 8}
	for r.pos < len(b) {
		id, err := r.byte()
		if err != nil {
			return nil, fmt.Errorf("component: section id: %w", err)
		}
		size, err := r.u32()
		if err != nil {
			return nil, fmt.Errorf("component: section %d size: %w", id, err)
		}
		kind := SectionKind(id)
		if kind > SectionValue {
			return nil, fmt.Errorf("component: undefined section id %d (size %d)", id, size)
		}
		body, err := r.take(int(size))
		if err != nil {
			return nil, fmt.Errorf("component: %s section body: %w", kind, err)
		}
		c.Sections = append(c.Sections, Section{Kind: kind, Size: size})

		switch kind {
		case SectionCoreModule:
			m, derr := (&bin.Decoder{Features: feats}).DecodeModule(body)
			if derr != nil {
				return nil, fmt.Errorf("component: core module %d: %w", len(c.CoreModules), derr)
			}
			// #1162: validated here, as core `Instantiate` validates, before anything can instantiate it.
			if _, verr := validate.Module(m); verr != nil {
				if errors.Is(verr, validate.ErrUnsupported) {
					return nil, fmt.Errorf("%w: core module %d: %w", ErrCoreModuleDeclined, len(c.CoreModules), verr)
				}
				return nil, fmt.Errorf("%w: core module %d: %w", ErrCoreModuleInvalid, len(c.CoreModules), verr)
			}
			if verr := checkCoreImportNames(m); verr != nil {
				return nil, fmt.Errorf("component: core module %d: %w", len(c.CoreModules), verr)
			}
			c.CoreModules = append(c.CoreModules, m)
			c.def(SpaceCoreModule, SectionCoreModule, len(c.CoreModules)-1)
		case SectionImport:
			if perr := c.parseImports(body); perr != nil {
				return nil, perr
			}
		case SectionExport:
			if perr := c.parseExports(body); perr != nil {
				return nil, perr
			}
		case SectionCoreInstance:
			if perr := c.parseCoreInstances(body); perr != nil {
				return nil, perr
			}
		case SectionCoreType:
			// Decoded as far as `thread.new-indirect`'s `ft` needs (#969), and every entry counted into
			// the core type space so later indices stay right. See coretype.go.
			if perr := c.parseCoreTypes(body); perr != nil {
				return nil, perr
			}
		case SectionAlias:
			if perr := c.parseAliases(body); perr != nil {
				return nil, perr
			}
		case SectionCanon:
			if perr := c.parseCanons(body); perr != nil {
				return nil, perr
			}
		case SectionInstance:
			if perr := c.parseInstances(body); perr != nil {
				return nil, perr
			}
		case SectionType:
			if perr := c.parseTypes(body); perr != nil {
				return nil, perr
			}
		case SectionComponent:
			// A nested component is one component (not a vec). Its bytes are kept for recursive
			// instantiation, and it adds one entry to the component index space.
			c.NestedComponents = append(c.NestedComponents, append([]byte(nil), body...))
			c.def(SpaceComponent, SectionComponent, len(c.NestedComponents)-1)
		case SectionCustom:
			// **A custom section's name is read** (Binary.md reuses `core:custom`, which is `name byte*`): in
			// bounds of the section and UTF-8, as the core spec's grammar requires of it. Its contents are not
			// read. Until B1 the whole section was skipped, so a name past its section's end, or not UTF-8,
			// loaded (binary.wast's *"unexpected end-of-file"* and *"malformed UTF-8 encoding"*).
			//
			// NEUTER, run: skip the read, and the lane's binary rows 44 and 52 fail.
			if _, perr := (&reader{b: body}).coreName(); perr != nil {
				return nil, fmt.Errorf("component: custom section name: %w", perr)
			}
		default:
			// Framed and recorded; the type sections (parsed to canon's depth) and the start/value sections are not
			// this increment's subject.
		}
	}
	// The ordering rule runs across sorts on the definition stream (the B.1 finding): a reference must
	// name an index defined earlier. Checked here, over the whole stream, once every definition is in.
	if err := c.checkForwardRefs(); err != nil {
		return nil, err
	}
	// The canonopt rules that need no resolved space (#1314), after the ordering rule so every type index a
	// lift names is one that precedes it.
	if err := c.checkCanonOpts(); err != nil {
		return nil, err
	}
	// After the decode-time rules, so a component refused above loads none of its nested ones, and before the pass,
	// since a nested component's invalidity is its parent's (ADR 0177 choice 4). This read "Last, once this component
	// is accepted" until that choice, when the nested forms became something the parent's load judges.
	c.loadNested(outers)
	if err := c.checkNested(); err != nil {
		return nil, err
	}
	// The rules that span definitions (ADR 0177 choice 1), once every definition and every nested form is in.
	if err := c.validate(outers); err != nil {
		return nil, err
	}
	return c, nil
}

// parseImports reads an import section body: a vec of (nameattributes, externtype). It requires the
// body to be consumed exactly, so a mis-parse is a loud error rather than a silent desync.
func (c *Component) parseImports(body []byte) error {
	r := &reader{b: body}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: import count: %w", err)
	}
	scope := c.importScope()
	for i := range n {
		name, err := r.name()
		if err != nil {
			return fmt.Errorf("component: import %d name: %w", i, err)
		}
		kind, typeIdx, sub, err := r.externType()
		if err != nil {
			return fmt.Errorf("component: import %d (%q) externtype: %w", i, name, err)
		}
		if err := scope.add("import", name); err != nil {
			return fmt.Errorf("component: import %d: %w", i, err)
		}
		if err := c.checkExternDesc(kind, typeIdx, sub); err != nil {
			return fmt.Errorf("component: import %d (%q): %w", i, name, err)
		}
		c.Imports = append(c.Imports, Import{Name: name, Kind: kind, TypeIndex: typeIdx, SubResource: sub})
		c.def(externKindSpace(kind), SectionImport, len(c.Imports)-1)
	}
	if r.pos != len(body) {
		return fmt.Errorf("component: import section: consumed %d of %d bytes", r.pos, len(body))
	}
	return nil
}

// parseExports reads an export section body: a vec of (nameattributes, sortidx, externtype?). The
// optional externtype is an option-encoded field (0x00 none, 0x01 present). The body must be consumed
// exactly.
func (c *Component) parseExports(body []byte) error {
	r := &reader{b: body}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: export count: %w", err)
	}
	scope := c.exportScope()
	for i := range n {
		name, err := r.name()
		if err != nil {
			return fmt.Errorf("component: export %d name: %w", i, err)
		}
		// `sortIdxFull`, not `sortIdx`: the latter discards the index, which is what made every export
		// name resolve to the last definition of its sort (#903, see Export.Index).
		sort, cs, idx, err := r.sortIdxFull()
		if err != nil {
			return fmt.Errorf("component: export %d (%q) sortidx: %w", i, name, err)
		}
		// A core sort other than `core module` has no externtype, and Binary.md's validation requires an
		// exported sortidx to have one (*"which disallows core sorts other than `core module`"*), so it is
		// refused here. It would otherwise add an index to a core space the walk does not grow for an export
		// (#1258). wasm-tools 1.258.0's text parser cannot spell one; no wasmtime reading has been taken.
		//
		// NEUTER, run: drop this refusal, and TestAnExportOfACoreFuncIsRefused loads the patched component.
		if sort == SortCore && cs != CoreSortModule {
			return fmt.Errorf("component: export %d (%q) names core sort %#x; only a core module may be exported",
				i, name, uint8(cs))
		}
		present, err := r.byte()
		if err != nil {
			return fmt.Errorf("component: export %d (%q) type-ascription flag: %w", i, name, err)
		}
		ex := Export{Name: name, Kind: sort, Index: idx}
		switch present {
		case 0x00:
			// no ascribed externtype
		case 0x01:
			kind, typeIdx, sub, terr := r.externType()
			if terr != nil {
				return fmt.Errorf("component: export %d (%q) ascribed externtype: %w", i, name, terr)
			}
			if terr := c.checkExternDesc(kind, typeIdx, sub); terr != nil {
				return fmt.Errorf("component: export %d (%q) ascribed externtype: %w", i, name, terr)
			}
			ex.FreshResource = kind == ExternType && sub
			ex.Ascribed, ex.AscKind, ex.AscType = true, kind, typeIdx
		default:
			return fmt.Errorf("component: export %d (%q): type-ascription flag %#x is not 0x00/0x01", i, name, present)
		}
		if err := scope.add("export", name); err != nil {
			return fmt.Errorf("component: export %d: %w", i, err)
		}
		c.Exports = append(c.Exports, ex)
		// **An export introduces a new index in its sort** (#1258; Binary.md: *"All exports (of all `sort`s)
		// introduce a new index that aliases the exported definition and can be used by all subsequent
		// definitions just like an alias"*). It recorded none, so every ordinal of the sort after an export was
		// one short: a type exported and then used resolved the next definition, the wrong-type-that-exists
		// `typeAt` names. The consumers follow the new index to the definition it aliases (spaceDef, and the
		// walk's export arms).
		//
		// NEUTER, run: record no Def here, and TestAnExportAddsAnIndexToItsSort's `inc 5` is refused as taking no
		// parameters, since its lift's type 2 resolves to the `func() -> u32` defined after it.
		space := sortSpace(sort)
		if sort == SortCore {
			space = coreSortSpace(cs)
		}
		c.def(space, SectionExport, len(c.Exports)-1)
	}
	if r.pos != len(body) {
		return fmt.Errorf("component: export section: consumed %d of %d bytes", r.pos, len(body))
	}
	return nil
}
