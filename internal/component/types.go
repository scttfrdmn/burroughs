// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"strings"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// Component-type decoding (PR C / C.1, ADR 0084 §6). The loader framed the type section and B.1 read
// types only to canon's depth; the value-marshaling path (C.2) needs function types resolved to their
// parameter and result value types, so the type section now parses — to the guest-driven depth of the
// ten import signatures and the types they reach, per `Binary.md` @ fcdecfa3. A type form beyond that
// (async func, nested component type, map/stream/future, fixed-length list) refuses at parse by name,
// and the section is consumed exactly, as elsewhere.

// ValKind is a component value type's discriminant (the defvaltype grammar).
type ValKind uint8

const (
	VBool ValKind = iota
	VS8
	VU8
	VS16
	VU16
	VS32
	VU32
	VS64
	VU64
	VF32
	VF64
	VChar
	VString
	VErrorContext
	VList
	VRecord
	VVariant
	VTuple
	VFlags
	VEnum
	VOption
	VResult
	VOwn
	VBorrow
	VRef    // a typeidx reference to a defined type
	VStream // (stream t?) — async surface, recognized not modeled (gate:async, ADR 0086)
	VFuture // (future t?) — async surface, recognized not modeled
	// VUnresolvedAlias marks an alias inside an instance or component type that names no type this reader can
	// resolve (outerTypeAlias, exportAlias): a scope it was not given, or an ordinal naming an import or alias rather than
	// a parsed type. Since #756 a resolvable alias is inlined instead, so this marks only what is left. It
	// is DISTINCT from VRef so it cannot be mistaken for a legitimate type reference, and so a func signature
	// carrying it refuses by name rather than crashing (the old placeholder was a self-referential VRef{0}
	// that overflowed resolveVal, #753) or silently mis-lowering. resolveVal also returns it when it detects
	// a VRef cycle. It is refused where a value of it would be marshaled.
	VUnresolvedAlias
)

// ValType is a decoded component value type. Only the fields meaningful to its Kind are set; a
// compound holds its element/case/field types inline, own/borrow/ref hold a type index.
type ValType struct {
	Kind   ValKind
	Ref    uint32     // VRef / VOwn / VBorrow: the referenced type index
	Elem   *ValType   // VList / VOption / VFuture / VStream
	Fields []NamedVal // VRecord
	Cases  []VarCase  // VVariant
	Elems  []ValType  // VTuple
	Labels []string   // VFlags / VEnum
	Ok     *ValType   // VResult (nil if absent)
	Err    *ValType   // VResult (nil if absent)
	// Resource is a VOwn / VBorrow's resource identity, filled in by resolveVal when Ref reaches a named
	// resource type (ADR 0118): `interface@version::resource` once bound to an import, the form `typeStep`
	// builds and `lookupHost` reads. "" for a guest-defined resource, which keeps only its local index, the
	// walker's key for its type (`hostResourceAt`, ADR 0188). See selfResourceID for the unbound form.
	Resource string

	// size is the node count of the type as resolved, its effective size, counting a shared subtree at every
	// use; 0 means not resolved. A resolved type is never resolved again: a reference to it is answered with
	// it as it is, sharing its storage, and its size is charged to the resolve's budget (grave #1256).
	size int
	// selfRes reports that the resolved type carries an unbound resource identity (selfResourceID)
	// somewhere, so qualification must rebuild it; a resolved type without one is shared as it is.
	selfRes bool
}

// NamedVal is a labelled value type (a record field / a function parameter).
type NamedVal struct {
	Name string
	Type ValType
}

// VarCase is one variant case: a label and an optional payload.
type VarCase struct {
	Name string
	Type *ValType // nil for a payload-less case
}

// FuncType is a component function type: named params and an optional single result. Async marks a
// `0x43` async functype — recognized (decoded like a sync functype) so the type section survives, and
// treated as async surface the gate:async refusal names (ADR 0086).
type FuncType struct {
	Params []NamedVal
	Result *ValType // nil = no result
	Async  bool     // a 0x43 async functype
}

// TypeDefKind is which of the five top-level type-definition forms a TypeDef is.
type TypeDefKind uint8

const (
	TDVal TypeDefKind = iota
	TDFunc
	TDInstance
	TDResource
	// TDComponent is a component type (0x41), read since #1667. Its declarations are read and judged as an
	// instance type's are, with imports beside the exports.
	TDComponent
)

// CompType is a component type: its import and export declarations, each a name and the extern it names,
// resolved against the component type's own space as an instance type's exports are. Not `ComponentType`, which
// is the root package's WIT value type.
type CompType struct {
	Imports []InstExport
	Exports []InstExport
	// Types are its type exports, as InstanceType.Types are an instance type's, and ImportTypes its type imports: what
	// an instance of an imported component's resources are known by (instanceRID).
	Types, ImportTypes []InstTypeExport
}

// InstanceType is a component instance type: the export names it declares with the type each names, in
// its own nested type space (the declarations that build that space are decoded but only exports are
// retained — the marshaling reaches functions through an instance's export names, and a `use` reaches a
// type through its type export).
type InstanceType struct {
	Exports []InstExport
	// Types are the instance type's type exports, each resolved against its local space so it can be
	// copied out of it (ADR 0118). A top-level `alias export $inst "x" (type)` of an imported instance
	// resolves to the entry named x.
	Types []InstTypeExport
	// hidden marks an instance type an import or export may not use (ADR 0177's V5): one of its export declarations
	// names a record, variant, enum, flags or resource type without an externally visible name in the instance type,
	// one that no export declaration before it introduced. Defining such a type is valid; only using it is not
	// (external-visibility.wast: "an instance type containing an unexportable type export is definable").
	hidden bool
}

// InstExport is one export declaration of an instance type: a name and the func type it names (nil for
// exports that are not functions — resources, types — which the marshaling does not reach).
type InstExport struct {
	Name string
	// Sort is the export's sort, SortCore for a core module (the only core sort an exportdecl names). An alias that
	// projects the export is judged against it (ADR 0177's V3, checkExportAliases).
	Sort Sort
	Func *FuncType
	// Inst is an instance-typed export's instance type, whose resources an alias through it reaches (ADR 0177's V4,
	// instanceRID). Nil for any other export.
	Inst *InstanceType
}

// InstTypeExport is one type export of an instance type: `(export "x" (type (eq N)))`, whose Def is the
// definition N names, or `(export "x" (type (sub resource)))`, a TDResource whose identity is
// selfResourceID(x) until the instance type is bound to an import.
type InstTypeExport struct {
	Name string
	Def  TypeDef
}

// TypeDef is one entry in the component type index space.
type TypeDef struct {
	Kind TypeDefKind
	Val  ValType
	Func *FuncType
	Inst *InstanceType
	Comp *CompType // a TDComponent's declarations
	// Resource is a TDResource's identity, the form ValType.Resource carries (ADR 0118); "" for a resource
	// the component defines itself.
	Resource string
	// Dtor is a defined resource's destructor, a core function index, where HasDtor. ADR 0177's V4 judges it
	// (checkResourceDefs): in bounds, and of type [i32] -> [].
	Dtor    uint32
	HasDtor bool
}

// selfResourceID is the identity of a resource an instance type declares with `(export "x" (type (sub
// resource)))`, before the instance type is bound to an import: "::x". Which interface the resource belongs
// to is the import's name, which the instance type does not know, since one instance type can type several
// imports. qualifyResourceID completes it when the import is known.
//
// The empty interface cannot be confused with a bound identity: a component import's name is never empty.
func selfResourceID(name string) string { return "::" + name }

// qualifyResourceID completes an unbound identity with the interface it was imported as, and leaves a bound
// one (`wasi:io/error@0.2.3::error`, reached through an outer alias) as it is.
func qualifyResourceID(id, iface string) string {
	if strings.HasPrefix(id, "::") {
		return iface + id
	}
	return id
}

// parseTypes decodes the component type section into c.Types, appending in stream order. Each entry is
// dispatched on its opcode: a function type, an instance type, a resource type, or a value type.
func (c *Component) parseTypes(body []byte) error {
	// The component's own type space is the scope an instance type's `alias outer 1` names (#756). It is
	// read live, so an alias resolves against every type defined before it, which is all an outer alias
	// may name.
	r := &reader{
		b: body, outer: []typeAt{c.sectionTypeAt()}, outerCore: []coreTypeLookup{c.coreTypeAt},
		outerComp: []bool{false},
	}
	n, err := r.u32()
	if err != nil {
		return fmt.Errorf("component: type count: %w", err)
	}
	for range n {
		td, err := r.typeDef()
		if err != nil {
			return fmt.Errorf("component: type %d: %w", len(c.Types), err)
		}
		c.typeEscapes = append(c.typeEscapes, r.escapes...)
		r.escapes = r.escapes[:0]
		if err := checkTypeDefRefs(td, c.spaceLen(SpaceType), c.sectionTypeAt()); err != nil {
			return fmt.Errorf("component: type %d: %w", len(c.Types), err)
		}
		// Resolved as it is defined (grave #1256), so every later reference to it shares the resolved form. The
		// decoded form is kept too, for the indices it names (rawVals).
		c.rawVals = append(c.rawVals, td.Val)
		c.Types = append(c.Types, resolveDefined(td, c.sectionTypeAt(), c.spaceLen(SpaceType)))
		c.def(SpaceType, SectionType, len(c.Types)-1)
	}
	return endOf("type", r, len(body))
}

// typeDef reads one type definition, dispatching on the leading opcode byte.
func (r *reader) typeDef() (TypeDef, error) {
	op, err := r.byte()
	if err != nil {
		return TypeDef{}, err
	}
	switch op {
	case 0x40: // functype
		ft, err := r.funcType()
		return TypeDef{Kind: TDFunc, Func: ft}, err
	case 0x42: // instancetype
		it, err := r.instanceType()
		return TypeDef{Kind: TDInstance, Inst: it}, err
	case 0x3f: // resourcetype: a core:valtype rep + optional core:funcidx dtor
		if _, err := r.byte(); err != nil { // rep (a core valtype, one byte for i32/i64/...)
			return TypeDef{}, err
		}
		present, err := r.byte()
		if err != nil {
			return TypeDef{}, err
		}
		td := TypeDef{Kind: TDResource}
		switch present {
		case 0x00:
		case 0x01:
			if td.Dtor, err = r.u32(); err != nil {
				return TypeDef{}, err
			}
			td.HasDtor = true
		default:
			return TypeDef{}, fmt.Errorf("resourcetype dtor flag %#x is not 0x00/0x01", present)
		}
		return td, nil
	case 0x41: // componenttype: an instance type's declarations, with imports (#1667)
		_, ct, err := r.typeDecls(true)
		return TypeDef{Kind: TDComponent, Comp: ct}, err
	case 0x43: // async functype — recognized (gate:async, ADR 0086): decoded like a functype, marked async
		ft, err := r.funcType()
		if err != nil {
			return TypeDef{}, err
		}
		ft.Async = true
		return TypeDef{Kind: TDFunc, Func: ft}, nil
	default:
		// a defvaltype opcode (a negative SLEB single byte): the value type forms.
		vt, err := valTypeFromOpcode(r, op)
		return TypeDef{Kind: TDVal, Val: vt}, err
	}
}

// resultList reads a `resultlist`: `0x00 valtype` for one result, or `0x01 0x00` for none. It returns nil
// for the empty form.
//
// # One decoder, because two was the defect (grave #885)
//
// This encoding appears in **two** places — a `functype`'s result and `canon task.return`'s operand — and
// until this slice each read it separately. `funcType` handled both arms; `canon task.return` handled only
// `0x00`, so **an async-lifted export returning nothing could not be loaded at all**: a guest declaring
// `export go: async func()` was refused at instantiate with *"resultlist discriminant 0x1 is not 0x00"*.
//
// The duplication is the defect and the missing case was its symptom, so the repair is this function and
// not a second copy of the switch. The search is stated on the grave: exactly two sites decode a result
// list, and there is no third — `grep -rn "resultlist\|result list"` over the package plus a pass over
// every `valType()` call site, to catch a site that decodes the shape without using the word.
//
// **The error messages name `resultlist` and not the caller**, deliberately: one decoder cannot honestly
// say which construct it is inside, and a message that guessed would be worse than one that does not. The
// caller's own context is what wraps it — `canon 0:` and `nested component 1:` were already in the
// refusal a reader saw.
func (r *reader) resultList() (*ValType, error) {
	disc, err := r.byte()
	if err != nil {
		return nil, err
	}
	switch disc {
	case 0x00:
		vt, err := r.valType()
		if err != nil {
			return nil, err
		}
		return &vt, nil
	case 0x01:
		if b, err := r.byte(); err != nil {
			return nil, err
		} else if b != 0x00 {
			return nil, fmt.Errorf("resultlist 0x01 not followed by 0x00 (got %#x)", b)
		}
		return nil, nil
	default:
		return nil, fmt.Errorf("resultlist discriminant %#x is not 0x00/0x01", disc)
	}
}

// funcType reads a `functype` body (after the 0x40): a param vec of labelled value types, then a
// result list — see resultList, which `canon task.return` reads through too.
func (r *reader) funcType() (*FuncType, error) {
	params, err := r.namedValVec()
	if err != nil {
		return nil, err
	}
	if lerr := checkLabels(roleParam, paramLabels(params)); lerr != nil {
		return nil, lerr
	}
	res, err := r.resultList()
	if err != nil {
		return nil, err
	}
	return &FuncType{Params: params, Result: res}, nil
}

// instanceType reads an `instancetype` body (after the 0x42): a vec of instancedecls (typeDecls).
func (r *reader) instanceType() (*InstanceType, error) {
	it, _, err := r.typeDecls(false)
	return it, err
}

// declSpace is one instance or component type's own index spaces, as its declarations build them: the spaces a
// declaration's index names (Binary.md: *"the instancedecl ... index spaces are local to the type"*).
type declSpace struct {
	local []TypeDef // the type space
	vis   localVis  // that space as external visibility reads it (ADR 0177's V5)
	// core is the core type space (#1667): a core:type declaration's entry, or an outer alias's. A zero entry is
	// one this reader did not read, which no rule judges.
	core []CoreTypeDef
	// insts is the instance space: each instance import's or export's type, nil where it was not read. An export
	// alias out of one reads its exports (declAlias).
	insts []*InstanceType
	// component marks a component type's declarations, whose boundary an outer alias crosses (declAlias).
	component bool
	// imports and exports are a component type's resource names, a namespace each, as a component's own are
	// (checkAnnotatedNames).
	imports, exports resourceNames
}

// annotation applies checkAnnotation's rules to a component type's import or export declaration (#1667), and records
// the resource a type declaration introduces under its name. The declaration's function type is resolved first, so
// its handles carry the identities the names are recorded by.
//
// **A component type's declarations only.** An instance type's are judged for grammar and uniqueness, as before: no
// lane row asks the rules there, and an instance type is the form every WASI interface is imported as.
//
// NEUTER, run: return nil here, and the lane's annotated-names row 170 fails.
func (sp *declSpace) annotation(what, name string, ie InstExport, isType bool) error {
	if sp.imports == nil {
		sp.imports, sp.exports = resourceNames{}, resourceNames{}
	}
	ns := sp.exports
	if what == "import" {
		ns = sp.imports
	}
	var ft *FuncType
	if ie.Func != nil {
		ft = resolveFunc(ie.Func, sliceTypeAt(sp.local))
	}
	resolved := func(vt ValType) (ValType, bool) { return vt, vt.Kind != VRef && vt.Kind != VUnresolvedAlias }
	if err := checkAnnotation(what, name, ie.Sort == SortFunc, ft, ft != nil, ns, resolved); err != nil {
		return err
	}
	// **Only a type declaration appended to the type space**, so the space is read only then: a component type whose
	// type space is empty at a core module's import or export reached index -1 here and panicked, through every
	// door (found by B3's neuter run; TestAComponentTypeWithNoTypesLoads).
	if !isType {
		return nil
	}
	if d := sp.local[len(sp.local)-1]; d.Kind == TDResource && d.Resource != "" {
		ns[d.Resource] = append(ns[d.Resource], name)
	}
	return nil
}

// typeDecls reads an `instancetype` or a `componenttype` body (after the 0x42 or 0x41): a vec of declarations,
// which build the type's own index spaces (declSpace). A component type's declarations are an instance type's
// with imports beside the exports (Binary.md's `componentdecl`), so one reader reads both, and `component`
// admits the import. The nested spaces are decoded so the declarations resolve; what is retained is the import
// and export declarations, since the marshaling reaches functions through an instance's exports.
//
// **Until #1667 a component type, and an instance type's core:type declaration or an alias other than an outer
// type alias, were declined by name**, so a component declaring an imported component's type could not load and
// the lane could not ask the validator about the rest of it.
func (r *reader) typeDecls(component bool) (*InstanceType, *CompType, error) {
	n, err := r.u32()
	if err != nil {
		return nil, nil, err
	}
	inst, ct := &InstanceType{}, &CompType{}
	sp := declSpace{component: component}
	// The import and export declarations' names, a scope each (Binary.md's strong-uniqueness bullet), as a
	// component's own imports and exports are.
	exports, imports := nameScope{}, nameScope{}
	for range n {
		disc, err := r.byte()
		if err != nil {
			return nil, nil, err
		}
		switch {
		case disc == 0x00: // core:type
			d, err := r.declCoreType()
			if err != nil {
				return nil, nil, err
			}
			sp.core = append(sp.core, d)
		case disc == 0x01: // type
			// A type declared inside this type sees its local spaces as its `outer 1`.
			r.outer = append(r.outer, sliceTypeAt(sp.local))
			r.outerCore = append(r.outerCore, sliceCoreTypeAt(sp.core))
			r.outerComp = append(r.outerComp, component)
			td, err := r.typeDef()
			r.outer = r.outer[:len(r.outer)-1]
			r.outerCore = r.outerCore[:len(r.outerCore)-1]
			r.outerComp = r.outerComp[:len(r.outerComp)-1]
			if err != nil {
				return nil, nil, err
			}
			// **A resource is defined only in a concrete component** (Binary.md: *"resourcetype ... only valid in
			// a concrete component"*; resources.wast's "resources can only be defined within a concrete
			// component"). An instance type declares one with `(export "x" (type (sub resource)))`, which is
			// exportDecl's, never with a definition. ADR 0177's V4.
			//
			// NEUTER, run: drop this check, and the lane's resources row 735 fails.
			if td.Kind == TDResource {
				return nil, nil, invalidf("resources can only be defined within a concrete component")
			}
			if err := checkTypeDefRefs(td, uint32(len(sp.local)), sliceTypeAt(sp.local)); err != nil {
				return nil, nil, err
			}
			// Resolved as it is defined (grave #1256): see resolveDefined.
			sp.local = append(sp.local, resolveDefined(td, sliceTypeAt(sp.local), uint32(len(sp.local))))
			sp.vis.add(td.Val, false, false)
		case disc == 0x02: // alias
			if err := r.declAlias(&sp); err != nil {
				return nil, nil, err
			}
		case disc == 0x03 && component, disc == 0x04: // importdecl, exportdecl: a name and an externtype
			what, scope, decls := "export", exports, &inst.Exports
			if component {
				decls = &ct.Exports
			}
			if disc == 0x03 {
				what, scope, decls = "import", imports, &ct.Imports
			}
			name, err := r.name()
			if err != nil {
				return nil, nil, err
			}
			ie, isType, ref, err := r.exportDecl(name, &sp)
			if err != nil {
				return nil, nil, err
			}
			if err := scope.add(what, name); err != nil {
				return nil, nil, err
			}
			if component {
				if err := sp.annotation(what, name, ie, isType); err != nil {
					return nil, nil, err
				}
			}
			// NEUTER, run: skip this check, and the lane's external-visibility rows 328, 337 and 368 fail.
			sp.vis.forImport = disc == 0x03
			named := sp.vis.declNamed(ie.Sort, ref, sp.local)
			sp.vis.forImport = false
			if !named {
				// **In a component type the declaration is the use** (#1667): its imports and exports are the
				// component's, so one naming a type with no visible name is invalid where it is declared
				// (external-visibility.wast's component type rows), where an instance type is only unusable.
				//
				// NEUTER, run: mark it hidden instead, and the lane's external-visibility rows 377, 384 and 394 fail.
				if component {
					return nil, nil, invalidf("%s not valid to be used as %s", ie.Sort, what)
				}
				inst.hidden = true
			}
			if isType {
				sp.vis.introduce(ref)
				sp.vis.byExport[len(sp.vis.byExport)-1] = disc == 0x04
				// The definition the declaration introduced is the one exportDecl just appended to local.
				te := InstTypeExport{Name: name, Def: sp.local[len(sp.local)-1]}
				switch {
				case !component:
					inst.Types = append(inst.Types, te)
				case disc == 0x04:
					ct.Types = append(ct.Types, te)
				default:
					ct.ImportTypes = append(ct.ImportTypes, te)
				}
			}
			*decls = append(*decls, ie)
		default:
			// Binary.md's declarations are these five forms, the import a component type's only, so any other byte
			// is malformed. The words are the reference's (binary.wast).
			return nil, nil, fmt.Errorf("invalid leading byte (%#x) for component or instance type declaration", disc)
		}
	}
	// Resolve each declared function's parameter and result types against the type's local space, so the retained
	// signature is concrete (the shape the marshaling needs) rather than a set of local type-index references.
	for _, decls := range [][]InstExport{inst.Exports, ct.Imports, ct.Exports} {
		for i := range decls {
			if decls[i].Func != nil {
				decls[i].Func = resolveFunc(decls[i].Func, sliceTypeAt(sp.local))
			}
		}
	}
	// The type exports likewise, since a top-level alias copies one out of this space, where its local
	// ordinals would name whatever sits at the same position (typeAt's wrong-type-that-exists).
	//
	// NEUTER THIS loop, and TestAUsedCompoundTypeIsResolvedInItsOwnScope reads the record's field against the
	// wrong scope.
	for i := range ct.Types {
		ct.Types[i].Def = inlineTypeDef(ct.Types[i].Def, sliceTypeAt(sp.local))
	}
	for i := range inst.Types {
		inst.Types[i].Def = inlineTypeDef(inst.Types[i].Def, sliceTypeAt(sp.local))
	}
	if component {
		return nil, ct, nil
	}
	return inst, nil, nil
}

// sliceCoreTypeAt is the lookup for a local core type space indexed directly.
func sliceCoreTypeAt(core []CoreTypeDef) coreTypeLookup {
	return func(i uint32) (CoreTypeDef, bool) {
		if int(i) >= len(core) {
			return CoreTypeDef{}, false
		}
		return core[i], true
	}
}

// declCoreType reads an instance or component type's core:type declaration (#1667): a module type, decoded and
// validated as a core:type section's is (coremodtype.go), or a function type of single-byte value types
// (coreFuncSig).
//
// **Any other form is declined by name rather than left opaque.** A core:type section can leave an entry opaque
// because the section's length bounds it. A declaration has no length of its own, so the reader cannot step past a
// form it does not decode, and every declaration after it would be misread.
func (r *reader) declCoreType() (CoreTypeDef, error) {
	if r.pos < len(r.b) && r.b[r.pos] == 0x50 {
		r.pos++
		mt, err := r.coreModuleType()
		if errors.Is(err, errOpaque) {
			return CoreTypeDef{}, fmt.Errorf("%w: a core module type in a component or instance type, with a form "+
				"this engine does not decode", ErrUnsupportedForm)
		}
		return CoreTypeDef{Module: mt}, err
	}
	if err := r.checkRecTypeLead(); err != nil {
		return CoreTypeDef{}, err
	}
	sig, ok, err := r.coreFuncSig()
	if err != nil {
		return CoreTypeDef{}, err
	}
	if !ok {
		return CoreTypeDef{}, fmt.Errorf("%w: a core type in a component or instance type that is neither a module "+
			"type nor a function type of single-byte value types", ErrUnsupportedForm)
	}
	return CoreTypeDef{Func: sig}, nil
}

// resolveFunc inlines a function type's parameter and result value types against a type space.
//
// **`Async` is carried through.** It was dropped while the only caller was the instance-export path,
// where no caller read it back off a resolved signature; the lift path added in #903 does, and a
// signature that forgot it was an async functype would be a different type than the one decoded.
//
// One resolve, so one size budget, covers the parameters and the result together (resolveState).
func resolveFunc(ft *FuncType, at typeAt) *FuncType {
	st := newResolveState()
	out := &FuncType{Params: make([]NamedVal, len(ft.Params)), Async: ft.Async}
	for i, p := range ft.Params {
		out.Params[i] = NamedVal{Name: p.Name, Type: resolveVal(p.Type, at, st)}
	}
	if ft.Result != nil {
		r := resolveVal(*ft.Result, at, st)
		out.Result = &r
	}
	return out
}

// maxResolvedTypeSize is the most nodes one resolve may build, wasmparser's `limits::MAX_WASM_TYPE_SIZE`
// (1_000_000 in wasmparser 0.258.3, which wasm-tools 1.258.0 uses, and in 0.262.0). wasmparser bounds a
// type's size by it; this engine inlines references, so the same bound is applied to the inlined form.
const maxResolvedTypeSize = 1_000_000

// resolveState is one resolve's state (grave #1256): the VRef indices on the current chain, for the cycle
// check, and the nodes the resolve may still build.
type resolveState struct {
	seen map[uint32]bool
	left int
}

func newResolveState() *resolveState {
	return &resolveState{seen: map[uint32]bool{}, left: maxResolvedTypeSize}
}

// typeAt resolves a type index to its definition, reporting whether the index names a parsed one.
//
// **It is a function and not a slice because the two index spaces this engine resolves against are not
// interchangeable, and indexing the wrong one is silently wrong rather than out of range.** An instance
// type's VRef is an ordinal into that instance's own local type space, which is a plain slice built in
// declaration order. A *top-level* VRef is an ordinal into the component's type-index **space**, of which
// `c.Types` is a compacted subset — aliases and instance-local sub-types also grow the space without
// appending to the section, so `c.Types[ref]` for any ordinal past the first interleaved alias names a
// *different type that exists*. That is the failure mode a slice parameter cannot prevent and a lookup
// can: each caller supplies the lookup for the space its indices belong to.
type typeAt func(uint32) (TypeDef, bool)

// sliceTypeAt is the lookup for a local type space indexed directly — an instance type's own.
func sliceTypeAt(local []TypeDef) typeAt {
	return func(i uint32) (TypeDef, bool) {
		if int(i) >= len(local) {
			return TypeDef{}, false
		}
		return local[i], true
	}
}

// sectionTypeAt is the lookup for a top-level VRef: a type-index-space ordinal, mapped through the
// definition that contributed it. A section type is mapped through [Component.typeSpaceToTypes] to the
// compacted section; the alias and import forms ADR 0118 resolves are in [Component.typeOrdinal]. An
// ordinal naming anything else does not resolve, which is the honest answer — the alternative is the
// wrong-type-that-exists above.
func (c *Component) sectionTypeAt() typeAt {
	return func(i uint32) (TypeDef, bool) { return c.typeOrdinal(i, 0) }
}

// maxTypeChase bounds typeOrdinal's recursion. Each step follows a reference to an earlier definition, so a
// well-formed component never nears it; it is reached only by a crafted chain that the forward-reference
// check (run once the whole stream is in) has not yet refused, since types resolve live during the decode.
const maxTypeChase = 64

// typeOrdinal resolves one type-index-space ordinal (#1248, ADR 0118):
//
//   - a type section entry is itself;
//   - `alias export $inst "x" (type)` of an **imported** instance is that instance type's type export x,
//     with its unbound resource identities completed by the import's name. This is how a `use`d type reaches
//     a guest: `use types.{error-code}` is an alias of `wasi:cli/types`' type export, which the next instance
//     type pulls in by `alias outer`. An alias out of an instance the component instantiates itself is not
//     resolved, since its exports' types are the nested component's (out of scope, ADR 0118);
//   - an imported type is its `eq` target, or for `sub resource` a fresh resource named by the import.
//
// **Until ADR 0118 only the first resolved**, so every `alias outer` that named a `use`d type became
// VUnresolvedAlias, and a signature carrying one is refused at instantiate. NEUTER THIS alias arm (leave it
// unresolved), and TestUsedTypesResolveInP3HelloAndEveryImportStillBinds finds `datetime` unresolved and
// p3hello refused.
func (c *Component) typeOrdinal(ord uint32, depth int) (TypeDef, bool) {
	if depth > maxTypeChase {
		return TypeDef{}, false
	}
	d, ord, ok := c.spaceDef(SpaceType, ord) // ord is now the definition's own, an exported type's (#1258)
	if !ok {
		return TypeDef{}, false
	}
	switch d.Section {
	case SectionType:
		if d.Item >= len(c.Types) {
			return TypeDef{}, false
		}
		return c.Types[d.Item], true
	case SectionAlias:
		if d.Item >= len(c.Aliases) {
			return TypeDef{}, false
		}
		a := c.Aliases[d.Item]
		if a.Kind != AliasExport || a.Sort != SortType {
			return TypeDef{}, false
		}
		it, iface, ok := c.importedInstanceType(a.InstanceIdx, depth+1)
		if !ok {
			return TypeDef{}, false
		}
		for _, te := range it.Types {
			if te.Name == a.Name {
				return qualifyTypeDef(te.Def, iface), true
			}
		}
		return TypeDef{}, false
	case SectionImport:
		if d.Item >= len(c.Imports) {
			return TypeDef{}, false
		}
		imp := c.Imports[d.Item]
		// NEUTER THIS arm (answer nothing), and TestAWorldLevelTypeImportResolvesThroughItsBound reads a
		// self with no identity and a result left as a reference.
		if imp.Kind != ExternType {
			return TypeDef{}, false
		}
		if imp.SubResource {
			return TypeDef{Kind: TDResource, Resource: imp.Name}, true
		}
		if imp.TypeIndex >= ord { // an eq names an earlier type; anything else is malformed
			return TypeDef{}, false
		}
		return c.typeOrdinal(imp.TypeIndex, depth+1)
	default:
		return TypeDef{}, false
	}
}

// importedInstanceType resolves an instance-index-space ordinal that names an instance import to that
// import's instance type and its name, the interface its unbound resource identities belong to.
func (c *Component) importedInstanceType(ord uint32, depth int) (*InstanceType, string, bool) {
	d, _, ok := c.spaceDef(SpaceInstance, ord)
	if !ok || d.Section != SectionImport || d.Item >= len(c.Imports) {
		return nil, "", false
	}
	imp := c.Imports[d.Item]
	if imp.Kind != ExternInstance {
		return nil, "", false
	}
	td, ok := c.typeOrdinal(imp.TypeIndex, depth)
	if !ok || td.Kind != TDInstance || td.Inst == nil {
		return nil, "", false
	}
	return td.Inst, imp.Name, true
}

// spaceDef is the definition that contributed ordinal ord of one index space, and that definition's own
// ordinal.
//
// **An export's ordinal is followed to the definition it exports** (#1258), since the export's new index
// aliases it (Binary.md), so a caller is handed the definition and never the export. An export names an
// earlier ordinal of its sort, so the chase ends; one naming its own or a later ordinal is malformed and
// resolves to nothing.
func (c *Component) spaceDef(s Space, ord uint32) (Def, uint32, bool) {
	for {
		d, ok := c.spaceDefAt(s, ord)
		if !ok {
			return Def{}, 0, false
		}
		if d.Section != SectionExport {
			return d, ord, true
		}
		next := c.Exports[d.Item].Index
		if next >= ord {
			return Def{}, 0, false
		}
		ord = next
	}
}

// spaceDefAt is the definition at ordinal ord of one index space, an export included.
func (c *Component) spaceDefAt(s Space, ord uint32) (Def, bool) {
	var seen uint32
	for _, d := range c.Defs {
		if d.Space != s {
			continue
		}
		if seen == ord {
			return d, true
		}
		seen++
	}
	return Def{}, false
}

// resolveVal follows a VRef through `at` and inlines the referenced value type, recursing into compound
// elements. own/borrow keep their resource type index (a handle is an i32 regardless) and gain the
// resource's identity when the index names one (ADR 0118).
// `st` carries one resolve's state (resolveState): the VRef indices on the current chain, so a cyclic
// reference (a self-referential placeholder, or any fuzzer-crafted VRef cycle) is detected and returned as
// VUnresolvedAlias — a named, refusable outcome — rather than overflowing the stack (#753); and the size
// budget left, so a legal acyclic type cannot expand without bound. `st` is nil at the top level, which
// starts a fresh resolve.
//
// **The chain set does not bound the work, and this comment said it did.** It read *"It bounds nothing
// legal: a finite, acyclic type visits each index at most once."* True only while the set never shrank,
// which was grave #1256: a second sibling reference to the same type read as a cycle. Once an index leaves
// the set when its chain returns, a type shared by others is expanded at every use, and a chain of
// `tuple<t, t>` types doubles with each level. The budget is what bounds it now.
//
// **The record and tuple arms were absent until #903**, so a record field or tuple element that was
// itself a VRef stayed a reference while every other compound inlined. It was unreachable in the one
// direction that mattered — a record is unmodeled, so a signature carrying one refuses before anything
// reads its fields — but `tuple` is modeled for size and alignment, and the bridge to the codec's types
// reads both. A resolver that inlines four of six compound kinds is one whose output cannot be told from
// a fully resolved type by its own shape.
func resolveVal(vt ValType, at typeAt, st *resolveState) ValType {
	if st == nil {
		st = newResolveState()
	}
	// **A resolved type is shared, not rebuilt** (grave #1256). Every definition is resolved as it is
	// defined (resolveDefined), so a reference reaches a resolved type, which is answered as it is: its
	// slices are shared, and its effective size is charged to the budget. Construction is linear in the
	// distinct types, where rebuilding each use stored every level of a shared chain expanded. It also keeps
	// a resolved type copied into another scope from being resolved against that scope, where its Refs are
	// stale ordinals, which an own's identity once needed a rule of its own for. NEUTER THIS sharing, and
	// TestAResolvedTypeIsSharedNotRebuilt's 18-level chain allocates its expansion, and
	// TestAResolvedHandleKeepsItsIdentityInAnotherScope names the second scope's resource.
	if vt.size > 0 {
		if st.left < vt.size {
			st.left = 0
			return unresolvedLeaf()
		}
		st.left -= vt.size
		return vt
	}
	// **The size budget** (grave #1256): every node this resolve builds is counted, and past the budget the
	// node resolves to VUnresolvedAlias, which the instantiate-time refusal names. NEUTER THIS check, and
	// TestASharedTypeChainIsCutAtTheSizeBudget's 24-level chain resolves in full, with no alias in it.
	st.left--
	if st.left < 0 {
		st.left = 0
		return unresolvedLeaf()
	}
	switch vt.Kind {
	case VRef:
		if td, ok := at(vt.Ref); ok && td.Kind == TDVal {
			if st.seen[vt.Ref] {
				return unresolvedLeaf() // a cycle — unresolvable, refuse by name downstream
			}
			st.left++ // the reference is replaced by its target, which is charged in its place
			// **The set is the current chain, so an index leaves it on the way back out** (grave #1256, ADR
			// 0118). It was never removed, so the map recorded every index entered anywhere in the type, and a
			// second sibling reference to the same type read as a cycle: p3hello's `descriptor-stat` names
			// `option<datetime>` three times, and the second and third became VUnresolvedAlias. Nothing
			// reached it while a `use`d type decoded as a resource placeholder, which is not followed. NEUTER
			// THIS delete, and TestUsedTypesResolveInP3HelloAndEveryImportStillBinds finds the second
			// timestamp unresolved.
			st.seen[vt.Ref] = true
			out := resolveVal(td.Val, at, st)
			delete(st.seen, vt.Ref)
			return out
		}
		return finish(vt) // a ref to a resource/func/instance type — left as a reference
	case VOwn, VBorrow:
		// The handle keeps its index and gains the resource's identity when the index names one (ADR
		// 0118), which is what lets a guest's signature be checked against the host's resource types. Once
		// resolved it is never asked again (the sharing above), so a copy in another scope keeps it.
		//
		// NEUTER THIS fill, and TestAGuestHandleCarriesItsHostResourcesIdentity reads an empty identity on
		// output-stream.write's self.
		if td, ok := at(vt.Ref); ok && td.Kind == TDResource {
			vt.Resource = td.Resource
		}
		return finish(vt)
	case VFuture, VStream:
		// **Absent until ADR 0118**, so a future's payload stayed a reference while every other container's
		// element inlined. Nothing read the payload until #1248 gave `write-via-stream`'s one a definition.
		// NEUTER THIS, and TestAUsedTypeDecodesAsItsDefinition reads the payload as a reference.
		if vt.Elem != nil {
			e := resolveVal(*vt.Elem, at, st)
			vt.Elem = &e
		}
		return finish(vt)
	case VList, VOption:
		if vt.Elem != nil {
			e := resolveVal(*vt.Elem, at, st)
			vt.Elem = &e
		}
		return finish(vt)
	case VResult:
		if vt.Ok != nil {
			ok := resolveVal(*vt.Ok, at, st)
			vt.Ok = &ok
		}
		if vt.Err != nil {
			e := resolveVal(*vt.Err, at, st)
			vt.Err = &e
		}
		return finish(vt)
	case VVariant:
		cs := make([]VarCase, len(vt.Cases))
		for i, c := range vt.Cases {
			cs[i] = c
			if c.Type != nil {
				t := resolveVal(*c.Type, at, st)
				cs[i].Type = &t
			}
		}
		vt.Cases = cs
		return finish(vt)
	case VRecord:
		fs := make([]NamedVal, len(vt.Fields))
		for i, f := range vt.Fields {
			fs[i] = NamedVal{Name: f.Name, Type: resolveVal(f.Type, at, st)}
		}
		vt.Fields = fs
		return finish(vt)
	case VTuple:
		es := make([]ValType, len(vt.Elems))
		for i, e := range vt.Elems {
			es[i] = resolveVal(e, at, st)
		}
		vt.Elems = es
		return finish(vt)
	default:
		return finish(vt)
	}
}

// unresolvedLeaf is the VUnresolvedAlias a resolve gives for what it cannot or may not resolve, marked as
// resolved, a leaf of size 1.
func unresolvedLeaf() ValType { return ValType{Kind: VUnresolvedAlias, size: 1} }

// finish marks a node whose children are resolved: its effective size is its own node plus its children's,
// and it carries an unbound identity if it is one or any child does.
func finish(vt ValType) ValType {
	size, self := 1, (vt.Kind == VOwn || vt.Kind == VBorrow) && strings.HasPrefix(vt.Resource, "::")
	add := func(c ValType) {
		size += c.size
		self = self || c.selfRes
	}
	eachChild(vt, add)
	vt.size, vt.selfRes = size, self
	return vt
}

// eachChild calls f on each direct child of a value type, in declaration order.
func eachChild(vt ValType, f func(ValType)) {
	ptr := func(p *ValType) {
		if p != nil {
			f(*p)
		}
	}
	switch vt.Kind {
	case VList, VOption, VFuture, VStream:
		ptr(vt.Elem)
	case VResult:
		ptr(vt.Ok)
		ptr(vt.Err)
	case VVariant:
		for _, c := range vt.Cases {
			ptr(c.Type)
		}
	case VRecord:
		for _, fd := range vt.Fields {
			f(fd.Type)
		}
	case VTuple:
		for _, e := range vt.Elems {
			f(e)
		}
	default:
	}
}

// resolveDefined resolves a type definition as it joins a type space at ordinal ord (grave #1256), so the
// space holds resolved types and a reference to one shares it (resolveVal). A reference at or past ord
// names no earlier definition, which a well-formed component never has: it resolves to VUnresolvedAlias,
// as the lazy resolve's cycle check gave for a self-reference. Only a value type is resolved here; a
// function type is resolved where its signature is read, against resolved definitions.
func resolveDefined(td TypeDef, at typeAt, ord uint32) TypeDef {
	if td.Kind != TDVal {
		return td
	}
	guarded := func(i uint32) (TypeDef, bool) {
		if i >= ord {
			return TypeDef{Kind: TDVal, Val: unresolvedLeaf()}, true
		}
		return at(i)
	}
	td.Val = resolveVal(td.Val, guarded, nil)
	return td
}

// spaceLen is how many entries one index space has so far: the ordinal the next definition takes.
func (c *Component) spaceLen(s Space) uint32 {
	var n uint32
	for _, d := range c.Defs {
		if d.Space == s {
			n++
		}
	}
	return n
}

// declAlias reads an `alias` declaration of an instance or component type. The alias is read as a component's is
// (reader.alias), so a malformedness is worded as there. **The reference admits four of its forms here**
// (wasmparser 0.258.3's `add_alias`), and every other is invalid, in its words: an outer alias of a type or a core
// type, and an export alias of a type or an instance out of an instance the type declares. Until #1667 only the
// first was read, and the rest were declined.
//
//   - An outer type alias, `alias outer ct idx (type)`, pulls type `idx` of the scope `ct` levels out into this
//     type's local space (outerTypeAlias).
//   - An outer core type alias does the same for the core type space, read through r.outerCore.
//   - An export alias reads the named export of an instance in the local instance space. A type export's
//     definition joins the type space, and an instance export's type the instance space.
//
// NEUTER, run: admit every form, and the lane's outer-alias rows 171, 180, 187 and 194 fail.
func (r *reader) declAlias(sp *declSpace) error {
	a, err := r.alias()
	if err != nil {
		return err
	}
	switch {
	case a.Kind == AliasOuter && a.Sort == SortType:
		td := r.outerTypeAlias(a.Count, a.Index, sp.local)
		if err := r.judgeOuterTypeAlias(a, td, sp.component); err != nil {
			return err
		}
		sp.local = append(sp.local, td)
		// An outer alias's target is the enclosing scope's, which this reader does not judge (ADR 0177 rule 6).
		sp.vis.add(ValType{}, true, true)
	case a.Kind == AliasOuter && a.Sort == SortCore && a.CoreSort == CoreSortType:
		var at coreTypeLookup
		switch {
		case a.Count == 0:
			at = sliceCoreTypeAt(sp.core)
		case int(a.Count) <= len(r.outerCore):
			at = r.outerCore[len(r.outerCore)-int(a.Count)]
		}
		var d CoreTypeDef
		if at != nil {
			d, _ = at(a.Index)
		}
		sp.core = append(sp.core, d)
	case a.Kind == AliasExport && (a.Sort == SortType || a.Sort == SortInstance):
		return sp.exportAlias(a)
	default:
		return invalidf("aliases in a component or instance type may only refer to types or instances")
	}
	return nil
}

// judgeOuterTypeAlias applies the outer-alias resource rule to an outer type alias inside a type definition (#1667):
// **a component type is a boundary as a component definition is, and an instance type is transparent**
// (outer-alias.wast; outer-alias-component-type.wast: *"like a `component` definition, a `component` type may not
// alias a type that transitively refers to a resource type, whereas `instance` type boundaries are transparent"*).
// So an alias that leaves a component type, its own (`component`) or one it is nested in, may not name a type that
// refers to a resource (resolvedRefersToResources). One that leaves the component itself is recorded as an escape,
// for checkOuterAliases, which holds the enclosing components and applies checkOuterAliases' rule to it.
//
// NEUTER, run: return nil here, and the lane's outer-alias row 69 fails.
func (r *reader) judgeOuterTypeAlias(a Alias, td TypeDef, component bool) error {
	if a.Count == 0 {
		return nil
	}
	if int(a.Count) > len(r.outer) {
		r.escapes = append(r.escapes, outerEscape{count: a.Count - uint32(len(r.outer)), index: a.Index})
		return nil
	}
	crosses := component
	for k := 1; k < int(a.Count); k++ {
		crosses = crosses || r.outerComp[len(r.outerComp)-k]
	}
	if crosses && resolvedRefersToResources(td, 0) {
		return invalidf("type index %d, aliased from %d scope(s) out of a component type, transitively refers to resources",
			a.Index, a.Count)
	}
	return nil
}

// resolvedRefersToResources is typeRefersToResources for a definition already resolved (inlineTypeDef), whose handles
// carry their identities: it refers to a resource where it is one, or holds a handle to one other than a resource the
// definition declares itself ("::r").
func resolvedRefersToResources(td TypeDef, depth int) bool {
	if depth > maxTypeChase {
		return false
	}
	fn := func(ft *FuncType) bool {
		if ft == nil {
			return false
		}
		for _, p := range ft.Params {
			if resolvedValRefersToResources(p.Type, depth+1) {
				return true
			}
		}
		return ft.Result != nil && resolvedValRefersToResources(*ft.Result, depth+1)
	}
	decls := func(es []InstExport) bool {
		for _, e := range es {
			if fn(e.Func) || e.Inst != nil && resolvedRefersToResources(TypeDef{Kind: TDInstance, Inst: e.Inst}, depth+1) {
				return true
			}
		}
		return false
	}
	switch td.Kind {
	case TDResource:
		return !strings.HasPrefix(td.Resource, "::")
	case TDVal:
		return resolvedValRefersToResources(td.Val, depth+1)
	case TDFunc:
		return fn(td.Func)
	case TDInstance:
		if td.Inst == nil {
			return false
		}
		for _, te := range td.Inst.Types {
			if resolvedRefersToResources(te.Def, depth+1) {
				return true
			}
		}
		return decls(td.Inst.Exports)
	case TDComponent:
		return td.Comp != nil && (decls(td.Comp.Imports) || decls(td.Comp.Exports))
	}
	return false
}

// resolvedValRefersToResources reports whether a resolved value type holds a handle to a resource other than one an
// instance or component type declares itself.
func resolvedValRefersToResources(vt ValType, depth int) bool {
	if depth > maxTypeChase {
		return false
	}
	if vt.Kind == VOwn || vt.Kind == VBorrow {
		return !strings.HasPrefix(vt.Resource, "::")
	}
	return !everyPart(vt, func(p ValType) bool { return !resolvedValRefersToResources(p, depth+1) })
}

// exportAlias reads an export alias of a type or an instance out of an instance the declaring type holds: the
// instance in bounds, and its export present with the sort the alias names. An instance whose type this reader
// did not read answers with the placeholder, as an unresolved outer alias does.
func (sp *declSpace) exportAlias(a Alias) error {
	if int(a.InstanceIdx) >= len(sp.insts) {
		return invalidf("unknown instance %d: instance index out of bounds", a.InstanceIdx)
	}
	it := sp.insts[a.InstanceIdx]
	if a.Sort == SortInstance {
		var found *InstanceType
		if it != nil {
			ie, ok := it.export(a.Name)
			if !ok {
				return invalidf("instance %d has no export named `%s`", a.InstanceIdx, a.Name)
			}
			if ie.Sort != SortInstance {
				return invalidf("export `%s` for instance %d is not an instance", a.Name, a.InstanceIdx)
			}
			found = ie.Inst
		}
		sp.insts = append(sp.insts, found)
		return nil
	}
	td := TypeDef{Kind: TDVal, Val: ValType{Kind: VUnresolvedAlias}}
	if it != nil {
		ie, ok := it.export(a.Name)
		if !ok {
			return invalidf("instance %d has no export named `%s`", a.InstanceIdx, a.Name)
		}
		if ie.Sort != SortType {
			return invalidf("export `%s` for instance %d is not a type", a.Name, a.InstanceIdx)
		}
		for _, te := range it.Types {
			if te.Name == a.Name {
				td = te.Def
			}
		}
	}
	sp.local = append(sp.local, td)
	sp.vis.add(ValType{}, true, true)
	return nil
}

// export is the instance type's export declaration of the given name.
func (it *InstanceType) export(name string) (InstExport, bool) {
	for _, ie := range it.Exports {
		if ie.Name == name {
			return ie, true
		}
	}
	return InstExport{}, false
}

// outerTypeAlias resolves `alias outer ct idx (type)` inside an instance or component type: type `idx` of the
// scope `ct` levels out, inlined so it can join this one.
//
// # It resolves the alias, where it used to record a placeholder (#756)
//
// Since ADR 0118 the component scope it reads answers for a `use`d type too (Component.typeOrdinal), so an
// alias of one inlines the type's definition rather than becoming the placeholder.
//
// It read the count and index and appended a placeholder, so a func whose TYPE was the alias got a nil
// signature in `exportDecl`, and an async lower of it never lowered its result. Measured before the fix:
// with `async-lower-synth.wasm`'s shape, an impl's result was not stored at the retptr. wasmtime 49.0.3
// reads the aliased and the inline-typed forms alike (`outer-alias-oracle.reading`).
//
// **The aliased type is inlined against the scope it came from before it enters this one.** A type's
// `VRef`s are ordinals into its own scope, so copying one across unresolved would make it name whatever
// sits at the same ordinal here. That is the wrong-type-that-exists failure `typeAt`'s comment describes.
//
// An alias that names no resolvable type keeps the placeholder: a scope this reader was not given, or an
// ordinal naming an import or alias rather than a parsed type. It is still refused by name where a value
// of it would be marshaled. **A placeholder rather than a decode error**, because a component that never
// marshals the type is still well formed.
func (r *reader) outerTypeAlias(ct, idx uint32, local []TypeDef) TypeDef {
	// ct 0 is this type's own space; ct n is n scopes out. r.outer holds the enclosing scopes, innermost last.
	var at typeAt
	switch {
	case ct == 0:
		at = sliceTypeAt(local)
	case int(ct) <= len(r.outer):
		at = r.outer[len(r.outer)-int(ct)]
	}
	if at != nil {
		if td, ok := at(idx); ok {
			return inlineTypeDef(td, at)
		}
	}
	// A DISTINCT unresolved-alias marker, not a VRef{0}: the old VRef{0} placeholder pointed at local[0]
	// (often itself), and resolveVal recursed on it forever (#753). VUnresolvedAlias resolves to itself and
	// is refused by name where a value of it would be marshaled.
	return TypeDef{Kind: TDVal, Val: ValType{Kind: VUnresolvedAlias}} // keeps indices aligned
}

// inlineTypeDef resolves a type definition's references against the scope it was defined in, so it can be
// copied into another scope without its ordinals changing meaning. An instance or component type is already
// resolved when it is read, and a resource carries no references.
func inlineTypeDef(td TypeDef, at typeAt) TypeDef {
	switch td.Kind {
	case TDFunc:
		if td.Func != nil {
			td.Func = resolveFunc(td.Func, at)
		}
	case TDVal:
		td.Val = resolveVal(td.Val, at, nil)
	case TDInstance, TDComponent, TDResource:
		// Already resolved when read, and carrying no references, respectively.
	}
	return td
}

// qualifyTypeDef completes a definition's unbound resource identities with the interface its instance type
// was imported as (qualifyResourceID), so a type copied out of an imported instance names that instance's
// resources. A nested instance or component type is left alone: its resources are its own import's, not this one's.
func qualifyTypeDef(td TypeDef, iface string) TypeDef {
	switch td.Kind {
	case TDResource:
		td.Resource = qualifyResourceID(td.Resource, iface)
	case TDVal:
		td.Val = newQualifier(iface).val(td.Val)
	case TDFunc:
		if td.Func != nil {
			td.Func = qualifyFunc(td.Func, iface)
		}
	case TDInstance, TDComponent:
	}
	return td
}

// qualifyFunc is qualifyTypeDef over a function type's parameters and result. The input is not mutated.
func qualifyFunc(ft *FuncType, iface string) *FuncType { return newQualifier(iface).fn(ft) }

// rebindFunc renames a function type's resource identities whose interface is a key of `to` to that key's value,
// so a nested component's identities name the instances its imports are bound to (#1257). The input is not
// mutated.
func rebindFunc(ft *FuncType, to map[string]string) *FuncType {
	return (&qualifier{rename: to, done: map[*ValType]*ValType{}}).fn(ft)
}

// qualifier is one qualification of resolved value types (qualifyTypeDef). It rebuilds only what carries an
// unbound identity, sharing every resolved subtree that does not (ValType.selfRes), and it rebuilds each
// shared subtree once, keyed by where the subtree is stored, so a subtree reached by many paths is
// qualified once and shared again (grave #1256). Without both, qualifying a chain of shared types would
// rebuild it at every use, which is the expansion resolveVal's sharing exists to avoid. A qualification
// changes no shape, so the sizes stay as they were.
//
// With `rename` set it is rebindFunc's instead (#1257): a bound identity is renamed rather than an unbound one
// completed, so no resolved subtree can be shared unvisited, and the memo alone keeps the work linear.
type qualifier struct {
	iface  string
	rename map[string]string
	done   map[*ValType]*ValType
}

func newQualifier(iface string) *qualifier {
	return &qualifier{iface: iface, done: map[*ValType]*ValType{}}
}

// fn applies the qualifier to a function type's parameters and result.
func (q *qualifier) fn(ft *FuncType) *FuncType {
	out := &FuncType{Params: make([]NamedVal, len(ft.Params)), Async: ft.Async}
	for i, p := range ft.Params {
		out.Params[i] = NamedVal{Name: p.Name, Type: q.val(p.Type)}
	}
	if ft.Result != nil {
		r := q.val(*ft.Result)
		out.Result = &r
	}
	return out
}

// shares reports that vt is shared as it is: resolved, with nothing this qualification rewrites.
func (q *qualifier) shares(vt *ValType) bool {
	return q.rename == nil && vt.size > 0 && !vt.selfRes
}

// resource is one own's or borrow's identity, qualified or renamed. A rename maps an identity's interface
// (`things::thing`), or a whole identity with none, which is a type import's bare name (`os`).
func (q *qualifier) resource(id string) string {
	if q.rename == nil {
		return qualifyResourceID(id, q.iface)
	}
	iface, res, ok := strings.Cut(id, "::")
	if !ok {
		if to, bound := q.rename[id]; bound {
			return to
		}
		return id
	}
	if to, bound := q.rename[iface]; bound {
		return to + "::" + res
	}
	return id
}

// child qualifies the subtree stored at p.
func (q *qualifier) child(p *ValType) *ValType {
	if p == nil || q.shares(p) {
		return p
	}
	if r, ok := q.done[p]; ok {
		return r
	}
	v := q.val(*p)
	q.done[p] = &v
	return &v
}

// val qualifies one value type. The input is not mutated: the decoded slices are shared by every reader.
func (q *qualifier) val(vt ValType) ValType {
	if q.shares(&vt) {
		return vt
	}
	switch vt.Kind {
	case VOwn, VBorrow:
		vt.Resource = q.resource(vt.Resource)
	case VList, VOption, VFuture, VStream:
		vt.Elem = q.child(vt.Elem)
	case VResult:
		vt.Ok, vt.Err = q.child(vt.Ok), q.child(vt.Err)
	case VVariant:
		cs := make([]VarCase, len(vt.Cases))
		for i, c := range vt.Cases {
			cs[i] = VarCase{Name: c.Name, Type: q.child(c.Type)}
		}
		vt.Cases = cs
	case VRecord:
		fs := make([]NamedVal, len(vt.Fields))
		for i := range vt.Fields {
			fs[i] = NamedVal{Name: vt.Fields[i].Name, Type: *q.child(&vt.Fields[i].Type)}
		}
		vt.Fields = fs
	case VTuple:
		es := make([]ValType, len(vt.Elems))
		for i := range vt.Elems {
			es[i] = *q.child(&vt.Elems[i])
		}
		vt.Elems = es
	default:
	}
	if q.rename == nil { // a rename completes nothing, so an unbound identity stays one
		vt.selfRes = false
	}
	return vt
}

// exportDecl reads an import or export declaration's externtype and, for a function, resolves its type from the
// declaring type's local type space. A type-exporting decl (a resource subtype or a type eq) introduces a
// type into that space, so it appends to local — keeping later func references' indices aligned — and
// reports isType, so the caller records the export. An instance's joins the instance space, which an export
// alias reads (declAlias). ref is the local type index the declaration names (a function's or an instance's
// type, or an `eq` bound's target), or -1, which external visibility reads (localVis).
func (r *reader) exportDecl(name string, sp *declSpace) (ie InstExport, isType bool, ref int, err error) {
	local := &sp.local
	disc, err := r.byte()
	if err != nil {
		return InstExport{}, false, -1, err
	}
	switch disc {
	case 0x01: // func (type i)
		i, err := r.u32()
		if err != nil {
			return InstExport{}, false, -1, err
		}
		if err := checkLocalExtern(*local, i, TDFunc); err != nil {
			return InstExport{}, false, -1, err
		}
		if int(i) < len(*local) && (*local)[i].Kind == TDFunc {
			return InstExport{Name: name, Sort: SortFunc, Func: (*local)[i].Func}, false, int(i), nil
		}
		return InstExport{Name: name, Sort: SortFunc}, false, int(i), nil
	case 0x03: // type b — exports (and introduces) a type: a resource subtype or a type eq
		eq, idx, err := r.typeBound()
		if err != nil {
			return InstExport{}, false, -1, err
		}
		*local = append(*local, exportedTypeDef(name, eq, idx, *local)) // the exported type joins the local space
		return InstExport{Name: name, Sort: SortType}, true, typeRef(eq, idx), nil
	case 0x05: // instance (type i)
		i, err := r.u32()
		if err != nil {
			return InstExport{}, false, -1, err
		}
		if err := checkLocalExtern(*local, i, TDInstance); err != nil {
			return InstExport{}, false, -1, err
		}
		ie := InstExport{Name: name, Sort: SortInstance}
		if int(i) < len(*local) && (*local)[i].Kind == TDInstance {
			ie.Inst = (*local)[i].Inst
		}
		sp.insts = append(sp.insts, ie.Inst)
		return ie, false, int(i), nil
	case 0x00: // core module
		if b, err := r.byte(); err != nil || b != 0x11 {
			return InstExport{}, false, -1, fmt.Errorf("exportdecl core sort not module")
		}
		i, err := r.u32()
		if err != nil {
			return InstExport{}, false, -1, err
		}
		// The core type space is the declaring type's (#1667), judged as a component's own import is
		// (checkExternDesc): in bounds, and not a function type.
		//
		// NEUTER, run: skip this check, and the lane's defined-types rows 239 and 245 fail.
		if int(i) >= len(sp.core) {
			return InstExport{}, false, -1, invalidf("core type index out of bounds: %d", i)
		}
		if sp.core[i].Func != nil {
			return InstExport{}, false, -1, invalidf("core type index %d is not a module type", i)
		}
		return InstExport{Name: name, Sort: SortCore}, false, -1, nil
	case 0x02: // value
		return InstExport{Name: name, Sort: SortValue}, false, -1, r.valueBound()
	case 0x04: // component
		i, err := r.u32()
		if err != nil {
			return InstExport{}, false, -1, err
		}
		if err := checkLocalExtern(*local, i, TDComponent); err != nil {
			return InstExport{}, false, -1, err
		}
		return InstExport{Name: name, Sort: SortComponent}, false, int(i), nil
	default:
		return InstExport{}, false, -1, fmt.Errorf("exportdecl externtype %#x undefined", disc)
	}
}

// typeRef is the local index a type bound names: an `eq` bound's target, or -1 for `sub resource`.
func typeRef(eq bool, idx uint32) int {
	if !eq {
		return -1
	}
	return int(idx)
}

// exportedTypeDef is the definition a type export introduces into its instance type's local space (#1248,
// ADR 0118).
//
//   - `(eq N)` introduces the type N already names, so it is a copy of local[N]. `wasi:cli/types`' `error-code`
//     is `(export "error-code" (type (eq 0)))` over an enum, and a signature reaching it now reaches the enum.
//   - `(sub resource)` introduces a fresh resource type, whose identity is the export's name in an instance
//     not yet known (selfResourceID).
//
// **This was a resource placeholder for both**, whatever the bound was, so a `use`d record, enum or variant
// decoded as a reference to a resource, and `write-via-stream`'s `future<result<_, error-code>>` as
// `future<ref>`. NEUTER THIS eq arm (return the sub-resource placeholder for both), and
// TestAUsedTypeDecodesAsItsDefinition reads a VRef where the enum should be.
//
// An eq naming no earlier type is malformed; it keeps the unresolved-alias marker rather than failing the
// decode, for outerTypeAlias's reason: a component that never marshals the type is still well formed here.
func exportedTypeDef(name string, eq bool, idx uint32, local []TypeDef) TypeDef {
	if !eq {
		return TypeDef{Kind: TDResource, Resource: selfResourceID(name)}
	}
	if int(idx) < len(local) {
		return local[idx]
	}
	return TypeDef{Kind: TDVal, Val: ValType{Kind: VUnresolvedAlias}}
}

// labelName reads a label (a plain length-prefixed UTF-8 name, as in a record field or a param).
func (r *reader) labelName() (string, error) { return r.coreName() }

// valType reads a `valtype`: a signed LEB — non-negative is a type index (VRef), negative is a
// primitive/compound opcode.
func (r *reader) valType() (ValType, error) {
	v, err := r.sleb()
	if err != nil {
		return ValType{}, err
	}
	if v >= 0 {
		return ValType{Kind: VRef, Ref: uint32(v)}, nil
	}
	return valTypeFromOpcode(r, byte(0x80+v))
}

// valTypeFromOpcode decodes a value type given its already-read opcode byte (a defvaltype).
func valTypeFromOpcode(r *reader, op byte) (ValType, error) {
	switch op {
	case 0x7f:
		return ValType{Kind: VBool}, nil
	case 0x7e:
		return ValType{Kind: VS8}, nil
	case 0x7d:
		return ValType{Kind: VU8}, nil
	case 0x7c:
		return ValType{Kind: VS16}, nil
	case 0x7b:
		return ValType{Kind: VU16}, nil
	case 0x7a:
		return ValType{Kind: VS32}, nil
	case 0x79:
		return ValType{Kind: VU32}, nil
	case 0x78:
		return ValType{Kind: VS64}, nil
	case 0x77:
		return ValType{Kind: VU64}, nil
	case 0x76:
		return ValType{Kind: VF32}, nil
	case 0x75:
		return ValType{Kind: VF64}, nil
	case 0x74:
		return ValType{Kind: VChar}, nil
	case 0x73:
		return ValType{Kind: VString}, nil
	case 0x64:
		return ValType{Kind: VErrorContext}, nil
	case 0x66: // stream t? — async surface, recognized not modeled (gate:async, ADR 0086)
		elem, err := r.optValType()
		return ValType{Kind: VStream, Elem: elem}, err
	case 0x65: // future t? — async surface, recognized not modeled
		elem, err := r.optValType()
		return ValType{Kind: VFuture, Elem: elem}, err
	case 0x70: // list
		elem, err := r.valType()
		return ValType{Kind: VList, Elem: &elem}, err
	case 0x6b: // option
		elem, err := r.valType()
		return ValType{Kind: VOption, Elem: &elem}, err
	case 0x69: // own
		i, err := r.u32()
		return ValType{Kind: VOwn, Ref: i}, err
	case 0x68: // borrow
		i, err := r.u32()
		return ValType{Kind: VBorrow, Ref: i}, err
	case 0x6a: // result: optional ok, optional err
		ok, err := r.optValType()
		if err != nil {
			return ValType{}, err
		}
		e, err := r.optValType()
		if err != nil {
			return ValType{}, err
		}
		return ValType{Kind: VResult, Ok: ok, Err: e}, nil
	case 0x72: // record
		fields, err := r.namedValVec()
		if err != nil {
			return ValType{}, err
		}
		if err := checkLabels(roleField, paramLabels(fields)); err != nil {
			return ValType{}, err
		}
		// **An empty record is refused, matching the reference validator.** Measured rather than
		// assumed: a component declaring `(record)` encodes fine — `wasm-tools parse` accepts it — and
		// `wasm-tools validate` refuses with *"record type must have at least one field (at offset
		// 0xb)"*. So this is a conformance fix and not this engine inventing a restriction.
		//
		// The Canonical ABI is the reason the reference draws the line there: `elem_size_record` ends
		// with `assert(s > 0)` (definitions.py:elem_size_record:"assert(s > 0)"), so an empty record has no layout at all — asked of
		// the pinned model directly, `elem_size(RecordType([]))` raises `AssertionError`. A type with no
		// layout cannot carry a value, so refusing it at load is strictly better than accepting a type
		// nothing can do anything with.
		//
		// **Refused at decode, which is where this engine can refuse it.** When this was written the component
		// path had no validation pass and its decode errors surfaced without the malformed/invalid split the
		// core-module boundary draws, so the honest thing was to name the rule in the message. ADR 0177 gave it
		// both, and this rule moved onto ErrComponentInvalid in its family's slice (V2, #1692), as that
		// record's choice 2 has it. Reported as the *rule* being
		// broken rather than as a short read, because the bytes are well-formed; this is grave #301's
		// distinction, applied in the direction that engine has to be careful about.
		if len(fields) == 0 {
			return ValType{}, invalidf("record type must have at least one field")
		}
		return ValType{Kind: VRecord, Fields: fields}, nil
	case 0x6f: // tuple
		n, err := r.u32()
		if err != nil {
			return ValType{}, err
		}
		// The same rule, the same source: `wasm-tools validate` refuses `(tuple)` with *"tuple type must
		// have at least one type (at offset 0xb)"*. A tuple despecializes to a record
		// (definitions.py:despecialize:"case TupleType(ts) : return RecordType([ FieldType(str(i),"), so an empty one is an empty record and has no layout either — which is
		// why these two arms refuse together rather than one of them being the general case.
		if n == 0 {
			return ValType{}, invalidf("tuple type must have at least one type")
		}
		elems := make([]ValType, n)
		for i := range n {
			if elems[i], err = r.valType(); err != nil {
				return ValType{}, err
			}
		}
		return ValType{Kind: VTuple, Elems: elems}, nil
	case 0x71: // variant
		cases, err := r.variantCases()
		if err != nil {
			return ValType{}, err
		}
		if err := checkLabels(roleCase, caseLabels(cases)); err != nil {
			return ValType{}, err
		}
		// **The empty record's rule, for a variant** (ADR 0177's V2): the pin gives a variant no discriminant without a
		// case (definitions.py:discriminant_type:"assert(0 < n < (1 << 32))"), and the suite rejects one with these
		// words. NEUTER, run: drop this check, and the lane's defined-types row 85 and binary row 646 fail.
		if len(cases) == 0 {
			return ValType{}, invalidf("variant type must have at least one case")
		}
		return ValType{Kind: VVariant, Cases: cases}, nil
	case 0x6e: // flags
		labels, err := r.labelVec()
		if err != nil {
			return ValType{}, err
		}
		if err := checkLabels(roleFlag, labels); err != nil {
			return ValType{}, err
		}
		// **The record arm's rule, for flags' bound** (#1247): the pin gives flags a layout only for 1 to 32
		// labels (definitions.py:alignment_flags:"assert(0 < n <= 32)"), and `wasm-tools validate` refuses
		// either side with these words: "flags must have at least one entry" and "cannot have more than 32
		// flags". The codec's FlagsType already refused both, one layer late; this refuses them where the
		// type is read, as #928 does for an empty record.
		//
		// NEUTER: drop both checks, and TestTheReferencesEmptyFormRejectionIsMatched's two flags rows load.
		if len(labels) == 0 {
			return ValType{}, invalidf("flags must have at least one entry")
		}
		if len(labels) > 32 {
			return ValType{}, invalidf("cannot have more than 32 flags")
		}
		return ValType{Kind: VFlags, Labels: labels}, nil
	case 0x6d: // enum
		labels, err := r.labelVec()
		if err != nil {
			return ValType{}, err
		}
		if err := checkLabels(roleTag, labels); err != nil {
			return ValType{}, err
		}
		// An enum despecializes to a variant (definitions.py:despecialize), so the variant's rule is its rule.
		// NEUTER, run: drop this check, and the lane's defined-types row 88 and binary row 673 fail.
		if len(labels) == 0 {
			return ValType{}, invalidf("enum type must have at least one variant")
		}
		return ValType{Kind: VEnum, Labels: labels}, nil
	case 0x67, 0x63, 0x62: // 🔧 fixed-length list, 🗺️ map, 💍 union: in Binary.md, not modeled here (#1636)
		return ValType{}, fmt.Errorf("%w: valtype opcode %#x not modeled this slice", ErrUnsupportedForm, op)
	default:
		// Not an opcode Binary.md defines, so a malformedness and not a decline: a decline here would turn the
		// suite's assert_malformed rows into unsupported ones. **Neuter, run (#1636):** wrapping this arm with
		// the sentinel moved two of the component-model lane's assert_malformed passes to unsupported, and its
		// pass floor and unsupported ceiling both fired.
		return ValType{}, fmt.Errorf("valtype opcode %#x is not a valtype", op)
	}
}

// optValType reads a `valtype?`: 0x00 absent, 0x01 valtype present.
func (r *reader) optValType() (*ValType, error) {
	present, err := r.byte()
	if err != nil {
		return nil, err
	}
	switch present {
	case 0x00:
		return nil, nil
	case 0x01:
		vt, err := r.valType()
		return &vt, err
	default:
		return nil, fmt.Errorf("optional valtype flag %#x is not 0x00/0x01", present)
	}
}

func (r *reader) namedValVec() ([]NamedVal, error) {
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	out := make([]NamedVal, n)
	for i := range n {
		name, err := r.labelName()
		if err != nil {
			return nil, err
		}
		vt, err := r.valType()
		if err != nil {
			return nil, err
		}
		out[i] = NamedVal{Name: name, Type: vt}
	}
	return out, nil
}

func (r *reader) variantCases() ([]VarCase, error) {
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	out := make([]VarCase, n)
	for i := range n {
		name, err := r.labelName()
		if err != nil {
			return nil, err
		}
		payload, err := r.optValType()
		if err != nil {
			return nil, err
		}
		// **The trailing byte is 0x00** (Binary.md's `case ::= l:<label'> t?:<valtype>? 0x00`), the slot a case's
		// refinement once held. Any other byte is a malformedness (binary.wast's *"zero byte required"*), and until
		// B1 it was skipped.
		//
		// NEUTER, run: skip the check, and the lane's binary row 624 fails.
		b, err := r.byte()
		if err != nil {
			return nil, err
		}
		if b != 0x00 {
			return nil, fmt.Errorf("invalid leading byte (%#x) for zero byte required", b)
		}
		out[i] = VarCase{Name: name, Type: payload}
	}
	return out, nil
}

func (r *reader) labelVec() ([]string, error) {
	n, err := r.u32()
	if err != nil {
		return nil, err
	}
	out := make([]string, n)
	for i := range n {
		if out[i], err = r.labelName(); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// unmodeledValKind reports the first component value kind in vt that the canon codec has no value
// representation for — `error-context` (no `canon.Kind` and no `store`/`StoreVia` arm lowers it; a value
// can never be constructed), and the wrapper-minted `stream`/`future`. It recurses through the containers
// the codec *does* model (`list`, `option`, `result`, `variant`, `tuple`, `record`) so a modeled container
// of an unmodeled element is caught — `list<tuple<string,string>>` is clean, `option<error-context>` is
// not — while the containers themselves, `flags`, `enum`, and every scalar/string/handle, are modeled and
// pass. Derived from the codec's kinds (ADR 0084 / #720's binding refusal), not a hardcoded list.
//
// `record`, `flags`, `enum` and `option` left the refused list with ADR 0116, which gave the codec their
// arms. Widening this predicate changes which components instantiate — an implemented lower carrying one
// now binds — which is why it moved in the slice that gave the codec the kinds, and not before.
func unmodeledValKind(vt ValType, depth int) (ValKind, bool) {
	if depth > 32 {
		return 0, false // a cyclic/pathological type; the decoder's own depth guards apply first
	}
	switch vt.Kind {
	case VErrorContext, VStream, VFuture, VUnresolvedAlias:
		// A future or stream is refused as itself, so its payload, resolvable since ADR 0118, is never
		// reached here: no element could make the verdict cleaner, and the kind already names the obstacle.
		return vt.Kind, true
	case VFlags:
		// Modeled, but only for a label set the codec can lay out: the bridge refuses the rest through
		// `canon.FlagsType`, and asking the same constructor here is what keeps the two walks agreeing.
		if _, err := canon.FlagsType(vt.Labels...); err != nil {
			return VFlags, true
		}
	case VEnum:
		if _, err := canon.EnumType(vt.Labels...); err != nil {
			return VEnum, true
		}
	case VRecord:
		// An empty record is unmodeled for `VTuple`'s reason below: the model gives it no size. The
		// decoder refuses one, so this answers for a hand-built `ValType`.
		if len(vt.Fields) == 0 {
			return VRecord, true
		}
		for _, f := range vt.Fields {
			if k, ok := unmodeledValKind(f.Type, depth+1); ok {
				return k, true
			}
		}
	case VList, VOption: // each recurses into its element
		if vt.Elem != nil {
			return unmodeledValKind(*vt.Elem, depth+1)
		}
	case VResult:
		if vt.Ok != nil {
			if k, ok := unmodeledValKind(*vt.Ok, depth+1); ok {
				return k, true
			}
		}
		if vt.Err != nil {
			return unmodeledValKind(*vt.Err, depth+1)
		}
	case VVariant:
		for _, c := range vt.Cases {
			if c.Type != nil {
				if k, ok := unmodeledValKind(*c.Type, depth+1); ok {
					return k, true
				}
			}
		}
	case VTuple:
		// **An empty tuple is unmodeled, and saying so is what retires a declared divergence.**
		//
		// The loop below finds nothing to refuse in zero elements, so `tuple<>` used to pass here while
		// the bridge refused it — the ABI gives an empty tuple no size, since it despecializes to an
		// empty record and `elem_size_record` asserts `s > 0` (definitions.py:elem_size_record:"assert(s > 0)"). That disagreement
		// was declared in `TestTheBridgeAndTheUnmodeledPredicateAgree` rather than hidden, and it is
		// closed here rather than left declared, because a divergence nobody needs is a divergence that
		// will be read as intentional.
		//
		// Unreachable from a decoded component as of the same slice — `valType` refuses the type
		// outright, matching `wasm-tools validate` — so this arm answers for a hand-built `ValType`
		// only. Added anyway: the predicate's contract is "which kinds can the codec not marshal", and
		// an answer that depends on who built the type is not an answer to that question.
		if len(vt.Elems) == 0 {
			return VTuple, true
		}
		for _, e := range vt.Elems {
			if k, ok := unmodeledValKind(e, depth+1); ok {
				return k, true
			}
		}
	default:
		// every scalar, string, own/borrow handle, and VRef — modeled, so clean.
	}
	return 0, false
}

// unmodeledInSig reports the first unmodeled value kind anywhere in a function type's parameters or
// result — the check a binding (implemented import) and an export `Call` make before a value of the kind
// would be marshaled.
func unmodeledInSig(ft *FuncType) (ValKind, bool) {
	if ft == nil {
		return 0, false
	}
	for _, p := range ft.Params {
		if k, ok := unmodeledValKind(p.Type, 0); ok {
			return k, true
		}
	}
	if ft.Result != nil {
		return unmodeledValKind(*ft.Result, 0)
	}
	return 0, false
}

// sigHasUnresolvedAlias reports whether a function signature carries a VUnresolvedAlias anywhere — an outer
// type alias this engine does not resolve (#753). Distinct from unmodeledInSig because it must fire even in
// a signature that also carries a modeled-elsewhere async kind (a future is handled by the async wrapper,
// but an unresolved alias beside it is still unmarshalable), so it cannot rely on unmodeledInSig's
// first-kind-wins result.
func sigHasUnresolvedAlias(ft *FuncType) bool {
	if ft == nil {
		return false
	}
	for _, p := range ft.Params {
		if valHasUnresolvedAlias(p.Type, 0) {
			return true
		}
	}
	return ft.Result != nil && valHasUnresolvedAlias(*ft.Result, 0)
}

func valHasUnresolvedAlias(vt ValType, depth int) bool {
	if depth > 32 {
		return false
	}
	switch vt.Kind {
	case VUnresolvedAlias:
		return true
	case VList, VOption, VFuture, VStream:
		// The future and stream arms are ADR 0118's: a future's payload is a type like any other, and since
		// #1248 it can carry a `use`d type, which is where an unresolved alias would sit. NEUTER THESE and the
		// record arm, and TestAnUnresolvedAliasIsSeenInsideAFutureAndARecord reads all three specimens clean.
		return vt.Elem != nil && valHasUnresolvedAlias(*vt.Elem, depth+1)
	case VRecord:
		// Absent until ADR 0118, so an unresolved field of a record was not seen. p3hello's
		// `descriptor-stat` is a record whose timestamps are `option<datetime>`, a `use`d type.
		for _, f := range vt.Fields {
			if valHasUnresolvedAlias(f.Type, depth+1) {
				return true
			}
		}
	case VResult:
		return (vt.Ok != nil && valHasUnresolvedAlias(*vt.Ok, depth+1)) || (vt.Err != nil && valHasUnresolvedAlias(*vt.Err, depth+1))
	case VVariant:
		for _, c := range vt.Cases {
			if c.Type != nil && valHasUnresolvedAlias(*c.Type, depth+1) {
				return true
			}
		}
	case VTuple:
		for _, e := range vt.Elems {
			if valHasUnresolvedAlias(e, depth+1) {
				return true
			}
		}
	default:
	}
	return false
}

// valKindName is the WIT name of a value kind, for a refuse-by-name message.
func valKindName(k ValKind) string {
	switch k {
	// The scalars and the other shapes were missing until #888, and the gap is the shape grave #885
	// records one level up: **a function that is total for its first consumer and partial for the next.**
	// This existed for the unmodeled-kind binding refusal, which only ever names the kinds it refuses, so
	// `string` and the numerics fell to the default. #888's cross-component result refusal names whatever
	// kind it could not carry — and its own witness caught the message reading `valkind(12)`, which is
	// exactly the "a bare unsupported leaves the next author guessing" failure that assertion exists for.
	//
	// Completed here rather than given a second namer beside it, on #885's lesson: the duplication is the
	// defect and the missing case is its symptom.
	case VBool:
		return "bool"
	case VS8:
		return "s8"
	case VU8:
		return "u8"
	case VS16:
		return "s16"
	case VU16:
		return "u16"
	case VS32:
		return "s32"
	case VU32:
		return "u32"
	case VS64:
		return "s64"
	case VU64:
		return "u64"
	case VF32:
		return "f32"
	case VF64:
		return "f64"
	case VChar:
		return "char"
	case VString:
		return "string"
	case VList:
		return "list"
	case VVariant:
		return "variant"
	case VTuple:
		return "tuple"
	case VResult:
		return "result"
	case VOwn:
		return "own"
	case VBorrow:
		return "borrow"
	case VRef:
		return "a typeidx reference"
	case VRecord:
		return "record"
	case VFlags:
		return "flags"
	case VEnum:
		return "enum"
	case VOption:
		return "option"
	case VErrorContext:
		return "error-context"
	case VStream:
		return "stream"
	case VFuture:
		return "future"
	case VUnresolvedAlias:
		return "an unresolved outer type alias"
	default:
		return fmt.Sprintf("valkind(%d)", int(k))
	}
}
