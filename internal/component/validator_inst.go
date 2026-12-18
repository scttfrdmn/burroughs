// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"
	"slices"
	"strings"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
)

// The instantiation rules (ADR 0177's V3): an instantiation's arguments are named once, and each argument that
// satisfies an import of the instantiated component is of the import's kind and type; a projection names an export of
// the sort it projects. instantiation.wast is the authority's statement of them, at fcdecfa3: *"type arguments must
// structurally match `eq`-bounded type imports"*, *"function arguments must match the imported function type exactly,
// including parameter names"*, and *"core module arguments are checked by core subtyping: imports contravariantly (the
// supplied module may import less) and exports covariantly (it may export more)"*.
//
// **Judged only where both sides are read** (ADR 0177 rule 6). An instantiated component is judged when it is one this
// component defines, whose imports the loader read. An imported component's type is read since #1667, and its exports
// answer an alias out of its instance (instanceExportSort) and its resources' identities (instanceRID). A type is
// judged where both are resolved value types, a function where both signatures are read, and a core module where both
// are read as module types. Anything else is accepted as it was before V3, and the walk judges what it reaches.
//
// The words are wasmparser's (crates/wasmparser/src/validator/component_types.rs), so the suite's expected text is a
// substring of the message. Each wrapping context reads outside-in, as wasmparser's error contexts do.

// checkInstantiations judges every instantiation's arguments, and every inline core instance's export names.
func (c *Component) checkInstantiations() error {
	for i, ci := range c.CoreInstances {
		seen := map[string]bool{}
		if ci.Instantiate {
			for _, a := range ci.Args {
				// NEUTER, run: skip this check, and the lane's instantiation row 500 fails.
				if seen[a.Name] {
					return invalidf("core instance %d: duplicate module instantiation argument named `%s`", i, a.Name)
				}
				seen[a.Name] = true
			}
			continue
		}
		for _, e := range ci.InlineExports {
			// NEUTER, run: skip this check, and the lane's instantiation row 529 fails.
			if seen[e.Name] {
				return invalidf("core instance %d: export name `%s` already defined", i, e.Name)
			}
			seen[e.Name] = true
		}
	}
	var count spaceCounts
	for _, d := range c.Defs {
		ord := count[d.Space] // the definition's ordinal in its space
		count[d.Space]++
		if d.Section != SectionInstance || d.Item >= len(c.Instances) || !c.Instances[d.Item].Instantiate {
			continue
		}
		i, in := d.Item, c.Instances[d.Item]
		seen := map[string]bool{}
		for _, a := range in.Args {
			// NEUTER, run: skip this check, and the lane's instantiation row 509 fails.
			if seen[a.Name] {
				return invalidf("instance %d: instantiation argument `%s` conflicts with previous argument `%s`", i, a.Name, a.Name)
			}
			seen[a.Name] = true
		}
		nc := c.definedComponent(in.ComponentIdx)
		if nc == nil {
			continue
		}
		for _, imp := range nc.Imports {
			// **Every import is supplied** (resources.wast's "missing import named `x`"; Explainer.md's instantiate).
			// The match is by strong name, the more accepting reading, so no argument wasmparser would pair is missed.
			// ADR 0177's V4.
			//
			// NEUTER, run: skip this check, and the lane's resources row 668 fails.
			if !slices.ContainsFunc(in.Args, func(a InstantiateArg) bool { return strongName(a.Name) == strongName(imp.Name) }) {
				return invalidf("instance %d: missing import named `%s`", i, imp.Name)
			}
		}
		for _, a := range in.Args {
			j := slices.IndexFunc(nc.Imports, func(imp Import) bool { return imp.Name == a.Name })
			if j < 0 {
				continue
			}
			if err := c.matchArg(ord, in, a, nc, nc.Imports[j]); err != nil {
				return invalidf("instance %d: type mismatch for component instantiation argument `%s`: %v", i, a.Name, err)
			}
		}
	}
	return nil
}

// definedComponent is the loaded form of the component at ord in the component space, where it is one this component
// defines and that loaded; nil otherwise.
func (c *Component) definedComponent(ord uint32) *Component {
	d, _, ok := c.spaceDef(SpaceComponent, ord)
	if !ok || d.Section != SectionComponent || d.Item >= len(c.nestedForms) {
		return nil
	}
	return c.nestedForms[d.Item].c
}

// argKind is the extern kind an instantiation argument supplies, and false for a core sort other than a module.
func argKind(a InstantiateArg) (ExternKind, bool) {
	switch a.Sort {
	case SortCore:
		return ExternCoreModule, a.CoreSort == CoreSortModule
	case SortFunc:
		return ExternFunc, true
	case SortValue:
		return ExternValue, true
	case SortType:
		return ExternType, true
	case SortComponent:
		return ExternComponent, true
	case SortInstance:
		return ExternInstance, true
	default:
		return 0, false
	}
}

// externWord is an extern kind as wasmparser's messages name it.
func externWord(k ExternKind) string {
	if k == ExternCoreModule {
		return "module"
	}
	return k.String()
}

// matchArg judges argument a, of this component, against nc's import imp of the same name, for the instance at ord
// that in makes.
func (c *Component) matchArg(ord uint32, in Instance, a InstantiateArg, nc *Component, imp Import) error {
	got, ok := argKind(a)
	if !ok {
		return nil
	}
	// NEUTER, run: skip this check, and the lane's instantiation row 483 is declined by the walk again (#1670). Row
	// 490 the walk rejects either way.
	if got != imp.Kind {
		return fmt.Errorf("expected %s, found %s", externWord(imp.Kind), externWord(got))
	}
	// The expected side is nc's, with its imports read as the arguments this instance supplies (V4).
	want := side{c: nc, rid: func(vt ValType) string { return c.lift(ord, in, nc.rid(vt.Ref, 0), 0) }}
	m := matcher{e: want, a: c.ownSide()}
	switch imp.Kind {
	case ExternType:
		return m.typeArg(c, a.Idx, nc, imp, func(r string) string { return c.lift(ord, in, r, 0) })
	case ExternFunc:
		wantFt, ok1 := nc.importFuncType(imp)
		haveFt, haveSide, ok2 := c.funcSide(a.Idx)
		if !ok1 || !ok2 {
			return nil
		}
		m.a = haveSide
		return m.function(wantFt, haveFt)
	case ExternCoreModule:
		want, have := nc.coreModuleTypeAt(imp.TypeIndex), c.coreModuleAt(a.Idx)
		if want == nil || have == nil {
			return nil
		}
		return matchCoreModule(want, have)
	case ExternInstance:
		// **An instance supplies every export its import's type declares** (Explainer.md's instantiate; wasmparser's
		// "missing expected export"), by its visible type: an ascribed export's ascription, not the instance behind
		// it (external-visibility.wast: "ascription replaces the visible type"). Names are judged, and each export's
		// sort, where both sides' are read (ADR 0177 rule 6). V5.
		//
		// NEUTER, run: skip this check, and the lane's external-visibility row 595 fails.
		want, ok := nc.typeOrdinal(imp.TypeIndex, 0)
		if !ok || want.Kind != TDInstance || want.Inst == nil {
			return nil
		}
		v := &visView{c: c}
		have, known := v.instNames(v.instAt(a.Idx, 0))
		if !known {
			return nil
		}
		for _, x := range want.Inst.Exports {
			s, ok := have[x.Name]
			if !ok {
				return fmt.Errorf("missing expected export `%s`", x.Name)
			}
			// **The export is of the sort the import declares** (wasmparser's "type mismatch in instance export"). Its
			// type is not judged here: only a sort both sides read. Until #1667 no row reached it, since an instance
			// type exporting a component was declined with its component type.
			//
			// NEUTER, run: skip this check, and the lane's instantiation row 269 fails.
			if s != x.Sort {
				return fmt.Errorf("type mismatch in instance export `%s`: expected %s, found %s", x.Name, x.Sort, s)
			}
		}
		return nil
	default:
		return nil
	}
}

// matcher judges a supplied type (side a) against an expected one (side e).
type matcher struct{ e, a side }

// typeArg judges a type argument, the type at idx in c, against nc's type import imp. An import bound `sub resource`
// takes a resource, and one bound `eq` takes its bound: the same resource, as lift maps nc's identities into c's, or a
// value type that matches it structurally.
func (m matcher) typeArg(c *Component, idx uint32, nc *Component, imp Import, lift func(string) string) error {
	have, haveOK := c.typeOrdinal(idx, 0)
	haveRID := c.rid(idx, 0)
	haveRes := haveRID != "" || haveOK && have.Kind == TDResource
	// NEUTER, run: answer false here, and the lane's resources row 651 fails.
	notResource := func() bool { return haveOK && have.Kind != TDResource && haveRID == "" }
	if imp.SubResource {
		if notResource() {
			return fmt.Errorf("expected resource, found %s", typeDefWord(have.Kind))
		}
		return nil
	}
	want, wantOK := nc.typeOrdinal(imp.TypeIndex, 0)
	wantRID := lift(nc.rid(imp.TypeIndex, 0))
	switch {
	case wantRID != "" || wantOK && want.Kind == TDResource:
		if notResource() {
			return fmt.Errorf("expected resource, found %s", typeDefWord(have.Kind))
		}
		// NEUTER, run: skip this check, and the lane's resources rows 6, 28, 387, 417, 434, 479, 494, 508 and 577
		// fail.
		if wantRID != "" && haveRID != "" && wantRID != haveRID {
			return fmt.Errorf("resource types are not the same")
		}
		return nil
	case wantOK && want.Kind == TDVal:
		// NEUTER, run: skip this check, and the lane's resources row 659 fails.
		if haveRes {
			return fmt.Errorf("expected defined type, found resource")
		}
		if !haveOK || have.Kind != TDVal {
			return nil
		}
		return m.defined(want.Val, have.Val)
	default:
		return nil
	}
}

// typeDefWord is a type definition's kind as wasmparser's messages name it.
func typeDefWord(k TypeDefKind) string {
	switch k {
	case TDVal:
		return "defined type"
	case TDFunc:
		return "func type"
	case TDInstance:
		return "instance type"
	default:
		return "resource"
	}
}

// ownSide is this component's own types as a matcher reads them: their references are into its type section, and a
// handle's resource is its own identity.
func (c *Component) ownSide() side {
	return side{c: c, rid: func(vt ValType) string { return c.rid(vt.Ref, 0) }}
}

// funcSide is the type of the function at ord in this component's function space, and the side its references are
// read from: its own for an import or a lift, nc's through the instance for an export of an instance of a component it
// defines, and the instance type's for an export of an imported instance, whose types were resolved where they were
// declared.
func (c *Component) funcSide(ord uint32) (*FuncType, side, bool) {
	if ft, ok := c.funcTypeAt(ord); ok {
		return ft, c.ownSide(), true
	}
	d, _, ok := c.spaceDef(SpaceFunc, ord)
	if !ok || d.Section != SectionAlias || d.Item >= len(c.Aliases) {
		return nil, side{}, false
	}
	al := c.Aliases[d.Item]
	if al.Kind != AliasExport || al.Sort != SortFunc {
		return nil, side{}, false
	}
	if path, it := c.instancePath(al.InstanceIdx, 0); it != nil {
		for _, e := range it.Exports {
			if e.Name == al.Name && e.Func != nil {
				return e.Func, side{rid: func(vt ValType) string { return typedRID(path, vt.Resource) }}, true
			}
		}
		return nil, side{}, false
	}
	id, iord, ok := c.spaceDef(SpaceInstance, al.InstanceIdx)
	if !ok || id.Section != SectionInstance || id.Item >= len(c.Instances) || !c.Instances[id.Item].Instantiate {
		return nil, side{}, false
	}
	in := c.Instances[id.Item]
	nc := c.definedComponent(in.ComponentIdx)
	if nc == nil {
		return nil, side{}, false
	}
	for _, e := range nc.Exports {
		if e.Name == al.Name && e.Kind == SortFunc {
			ft, ok := nc.exportFuncType(e)
			if !ok {
				return nil, side{}, false
			}
			return ft, side{c: nc, rid: func(vt ValType) string { return c.lift(iord, in, nc.rid(vt.Ref, 0), 0) }}, true
		}
	}
	return nil, side{}, false
}

// side is one side of a match: the component whose type section a reference names (nil where the types were
// resolved where they were declared, an instance type's), and a handle's resource identity in the validating
// component's terms ("" where it is not known).
type side struct {
	c   *Component
	rid func(ValType) string
}

// deref is a value type with a type reference followed on this side, and false where it does not resolve.
func (s side) deref(vt ValType) (ValType, bool) {
	if s.c == nil {
		return vt, vt.Kind != VUnresolvedAlias && vt.Kind != VRef
	}
	return s.c.derefVal(vt)
}

// isPrimitive reports a primitive value type's kind, error-context among them, as wasmparser's PrimitiveValType has it.
func isPrimitive(k ValKind) bool { return k <= VErrorContext }

// valWord is a value type kind as wasmparser's messages name it: a primitive by its name, a compound by its form.
func valWord(k ValKind) string {
	words := [...]string{
		VBool: "bool", VS8: "s8", VU8: "u8", VS16: "s16", VU16: "u16", VS32: "s32", VU32: "u32", VS64: "s64",
		VU64: "u64", VF32: "f32", VF64: "f64", VChar: "char", VString: "string", VErrorContext: "error-context",
		VList: "list", VRecord: "record", VVariant: "variant", VTuple: "tuple", VFlags: "flags", VEnum: "enum",
		VOption: "option", VResult: "result", VOwn: "own", VBorrow: "borrow", VStream: "stream", VFuture: "future",
	}
	if int(k) < len(words) && words[k] != "" {
		return words[k]
	}
	return fmt.Sprintf("valtype(%d)", k)
}

// primitive judges two primitive types.
func primitive(e, a ValKind) error {
	// NEUTER, run: return nil here, and the lane's instantiation rows 14, 115, 133, 160, 169, 244 and 251 fail.
	if e != a {
		return fmt.Errorf("expected primitive `%s` found primitive `%s`", valWord(e), valWord(a))
	}
	return nil
}

// defined judges an `eq`-bounded type import's type against the type supplied for it: wasmparser's defined-type
// comparison, whose words differ from a value type's when one side is primitive.
//
// NEUTER, run: return nil here, and the lane's instantiation rows 14 to 205 fail.
func (m matcher) defined(e, a ValType) error {
	e, ok1 := m.e.deref(e)
	a, ok2 := m.a.deref(a)
	if !ok1 || !ok2 || e.Kind == VRef || a.Kind == VRef {
		return nil
	}
	if isPrimitive(e.Kind) {
		if !isPrimitive(a.Kind) {
			return fmt.Errorf("expected primitive, found %s", valWord(a.Kind))
		}
		return primitive(e.Kind, a.Kind)
	}
	if e.Kind != a.Kind {
		return fmt.Errorf("expected %s, found %s", valWord(e.Kind), valWord(a.Kind))
	}
	return m.compound(e, a)
}

// val judges a value type in a compound's or a function's position.
func (m matcher) val(e, a ValType) error {
	e, ok1 := m.e.deref(e)
	a, ok2 := m.a.deref(a)
	if !ok1 || !ok2 || e.Kind == VRef || a.Kind == VRef {
		return nil
	}
	ep, ap := isPrimitive(e.Kind), isPrimitive(a.Kind)
	switch {
	case ep && ap:
		return primitive(e.Kind, a.Kind)
	case ep != ap || e.Kind != a.Kind:
		return fmt.Errorf("expected %s, found %s", valWord(e.Kind), valWord(a.Kind))
	}
	return m.compound(e, a)
}

// sameLabel is wasmparser's label equality, which is ASCII case-insensitive (KebabStr's PartialEq).
func sameLabel(a, b string) bool { return strings.EqualFold(a, b) }

// compound judges two compound value types of the same kind. A handle's resource, and a stream's or future's
// payload, are not judged here (resources are V4's).
func (m matcher) compound(e, a ValType) error {
	switch e.Kind {
	case VRecord:
		if len(e.Fields) != len(a.Fields) {
			return fmt.Errorf("expected %d fields, found %d", len(e.Fields), len(a.Fields))
		}
		for i, f := range e.Fields {
			if !sameLabel(f.Name, a.Fields[i].Name) {
				return fmt.Errorf("expected field name `%s`, found `%s`", f.Name, a.Fields[i].Name)
			}
			if err := m.val(f.Type, a.Fields[i].Type); err != nil {
				return fmt.Errorf("type mismatch in record field `%s`: %w", f.Name, err)
			}
		}
	case VVariant:
		if len(e.Cases) != len(a.Cases) {
			return fmt.Errorf("expected %d cases, found %d", len(e.Cases), len(a.Cases))
		}
		for i, k := range e.Cases {
			ak := a.Cases[i]
			switch {
			case !sameLabel(k.Name, ak.Name):
				return fmt.Errorf("expected case named `%s`, found `%s`", k.Name, ak.Name)
			case k.Type != nil && ak.Type == nil:
				return fmt.Errorf("expected case `%s` to have a type, found none", k.Name)
			case k.Type == nil && ak.Type != nil:
				return fmt.Errorf("expected case `%s` to have no type", k.Name)
			case k.Type != nil:
				if err := m.val(*k.Type, *ak.Type); err != nil {
					return fmt.Errorf("type mismatch in variant case `%s`: %w", k.Name, err)
				}
			}
		}
	case VTuple:
		if len(e.Elems) != len(a.Elems) {
			return fmt.Errorf("expected %d types, found %d", len(e.Elems), len(a.Elems))
		}
		for i := range e.Elems {
			if err := m.val(e.Elems[i], a.Elems[i]); err != nil {
				return fmt.Errorf("type mismatch in tuple field %d: %w", i, err)
			}
		}
	case VFlags, VEnum:
		if !slices.EqualFunc(e.Labels, a.Labels, sameLabel) {
			return fmt.Errorf("mismatch in %s elements", valWord(e.Kind))
		}
	case VList, VOption:
		if e.Elem != nil && a.Elem != nil {
			if err := m.val(*e.Elem, *a.Elem); err != nil {
				return fmt.Errorf("type mismatch in %s: %w", valWord(e.Kind), err)
			}
		}
	case VResult:
		if err := m.resultArm("ok", e.Ok, a.Ok); err != nil {
			return err
		}
		return m.resultArm("err", e.Err, a.Err)
	case VOwn, VBorrow:
		// **Resource types are generative** (V4): a handle matches one of the same resource, each side's identity
		// read in the validating component's terms.
		//
		// NEUTER, run: skip this check, and the lane's resources rows 72, 91, 167, 200, 211, 222, 241, 260, 280,
		// 301, 371 and 545 fail.
		if m.e.rid != nil && m.a.rid != nil {
			if re, ra := m.e.rid(e), m.a.rid(a); re != "" && ra != "" && re != ra {
				return fmt.Errorf("resource types are not the same")
			}
		}
	default:
	}
	return nil
}

// resultArm judges one arm of two result types.
func (m matcher) resultArm(arm string, e, a *ValType) error {
	switch {
	case e == nil && a != nil:
		return fmt.Errorf("expected %s type to not be present", arm)
	case e != nil && a == nil:
		return fmt.Errorf("expected %s type, but found none", arm)
	case e != nil:
		if err := m.val(*e, *a); err != nil {
			return fmt.Errorf("type mismatch in %s variant: %w", arm, err)
		}
	}
	return nil
}

// function judges a supplied function's type against an imported one's: the same parameters, by name and type, and
// the same result. An async signature on either side is not judged (gate:async's surface, ADR 0086).
//
// NEUTER, run: return nil here, and the lane's instantiation rows 223 to 251 and resources rows 102 and 180 (an own
// where a borrow is supplied) fail.
func (m matcher) function(e, a *FuncType) error {
	if e.Async || a.Async {
		return nil
	}
	if len(e.Params) != len(a.Params) {
		return fmt.Errorf("expected %d parameters, found %d", len(e.Params), len(a.Params))
	}
	for i, p := range e.Params {
		if !sameLabel(p.Name, a.Params[i].Name) {
			return fmt.Errorf("expected parameter named `%s`, found `%s`", p.Name, a.Params[i].Name)
		}
		if err := m.val(p.Type, a.Params[i].Type); err != nil {
			return fmt.Errorf("type mismatch in function parameter `%s`: %w", p.Name, err)
		}
	}
	// wasmparser's words, which read from the supplied function's side: a result where none is expected is "expected
	// a result, found none".
	switch {
	case a.Result != nil && e.Result == nil:
		return fmt.Errorf("expected a result, found none")
	case a.Result == nil && e.Result != nil:
		return fmt.Errorf("expected no result, found one")
	case a.Result != nil:
		if err := m.val(*e.Result, *a.Result); err != nil {
			return fmt.Errorf("type mismatch with result type: %w", err)
		}
	}
	return nil
}

// coreModuleTypeAt is the module type at ord in this component's core type space, where it is one the decoder read;
// nil otherwise.
func (c *Component) coreModuleTypeAt(ord uint32) *CoreModuleType {
	d, _, ok := c.spaceDef(SpaceCoreType, ord)
	if !ok || d.Section != SectionCoreType || d.Item >= len(c.CoreTypes) {
		return nil
	}
	return c.CoreTypes[d.Item].Module
}

// coreModuleAt is the core module at ord in this component's core module space, read as a module type: a module it
// defines, or one it imports typed by a module type the decoder read. Nil otherwise.
func (c *Component) coreModuleAt(ord uint32) *CoreModuleType {
	d, _, ok := c.spaceDef(SpaceCoreModule, ord)
	if !ok {
		return nil
	}
	switch d.Section {
	case SectionCoreModule:
		if d.Item < len(c.CoreModules) {
			return coreModuleTypeOf(c.CoreModules[d.Item])
		}
	case SectionImport:
		if d.Item < len(c.Imports) && c.Imports[d.Item].Kind == ExternCoreModule {
			return c.coreModuleTypeAt(c.Imports[d.Item].TypeIndex)
		}
	default:
	}
	return nil
}

// coreModuleTypeOf reads a decoded core module's imports and exports as a module type's.
func coreModuleTypeOf(m *bin.Module) *CoreModuleType {
	mt := &CoreModuleType{}
	var byKind [5][]bin.Import // each kind's imports, which precede its definitions in its index space
	for _, imp := range m.Imports {
		mt.Imports = append(mt.Imports, CoreModuleImport{Module: imp.Module, Name: imp.Name, Desc: importExtern(m, imp)})
		if int(imp.Kind) < len(byKind) {
			byKind[imp.Kind] = append(byKind[imp.Kind], imp)
		}
	}
	for _, e := range m.Exports {
		d := CoreExtern{Kind: e.Kind}
		n := uint32(0)
		if int(e.Kind) < len(byKind) {
			n = uint32(len(byKind[e.Kind]))
		}
		if e.Index < n {
			d = importExtern(m, byKind[e.Kind][e.Index])
		} else {
			i := int(e.Index - n)
			switch e.Kind {
			case bin.ExternFunc:
				if i < len(m.Funcs) {
					d.Sig = coreSigOf(m, m.Funcs[i].TypeIndex)
				}
			case bin.ExternTable:
				if i < len(m.Tables) {
					d.Elem, d.Lim = coreValByte(m.Tables[i].ElemType), coreLimOf(m.Tables[i].Limits)
				}
			case bin.ExternMemory:
				if i < len(m.Memories) {
					d.Lim = coreLimOf(m.Memories[i].Limits)
				}
			case bin.ExternGlobal:
				if i < len(m.Globals) {
					d.Val, d.Mut = coreValByte(m.Globals[i].Type), m.Globals[i].Mutable
				}
			case bin.ExternTag:
				if i < len(m.Tags) {
					d.Sig = coreSigOf(m, m.Tags[i].TypeIndex)
				}
			}
		}
		mt.Exports = append(mt.Exports, CoreModuleExport{Name: e.Name, Desc: d})
	}
	return mt
}

// importExtern is a core import's extern type. A tag import's type is not read.
func importExtern(m *bin.Module, imp bin.Import) CoreExtern {
	d := CoreExtern{Kind: imp.Kind}
	switch imp.Kind {
	case bin.ExternFunc:
		d.Sig = coreSigOf(m, imp.Index)
	case bin.ExternTable:
		d.Elem, d.Lim = coreValByte(imp.Table.ElemType), coreLimOf(imp.Table.Limits)
	case bin.ExternMemory:
		d.Lim = coreLimOf(imp.Memory.Limits)
	case bin.ExternGlobal:
		d.Val, d.Mut = coreValByte(imp.GlobalType), imp.GlobalMutable
	case bin.ExternTag:
	}
	return d
}

// coreSigOf is a core module's function type at idx as single-byte value types, and nil where it is not one: a GC
// composite type, or a parameter or result that is not a single-byte type.
func coreSigOf(m *bin.Module, idx uint32) *CoreFuncSig {
	if int(idx) >= len(m.Types) || m.Types[idx].Kind != bin.CompFunc {
		return nil
	}
	ft := m.Types[idx].Func
	sig := &CoreFuncSig{}
	for _, t := range ft.Params {
		b := coreValByte(t)
		if b == 0 {
			return nil
		}
		sig.Params = append(sig.Params, b)
	}
	for _, t := range ft.Results {
		b := coreValByte(t)
		if b == 0 {
			return nil
		}
		sig.Results = append(sig.Results, b)
	}
	return sig
}

// coreValByte is a core value type's single-byte encoding, the form a module type's decode holds, and 0 for a type
// with none: an indexed or non-nullable reference.
func coreValByte(t bin.ValType) byte {
	k, ok := t.Kind()
	if !ok || t.IsRef() && !t.Null() {
		return 0
	}
	return k
}

// coreLimOf is a decoded core module's limits in coreLim's form.
func coreLimOf(l bin.Limits) coreLim {
	lim := coreLim{Min: l.Min, HasMax: l.HasMax, Shared: l.Shared, Is64: l.Addr64}
	if l.HasMax {
		lim.Max = l.Max
	}
	return lim
}

// matchCoreModule judges a supplied core module against an expected module type, by core subtyping: each import of the
// supplied module is one the expected type declares, with a type that is a subtype of the supplied one's
// (contravariant), and each export the expected type declares is one the supplied module has, with a type that is a
// subtype of the expected one's (covariant).
//
// NEUTER, run: return nil here, and the lane's instantiation rows 297 to 321 fail.
func matchCoreModule(e, a *CoreModuleType) error {
	for _, ai := range a.Imports {
		j := slices.IndexFunc(e.Imports, func(ei CoreModuleImport) bool { return ei.Module == ai.Module && ei.Name == ai.Name })
		if j < 0 {
			return fmt.Errorf("missing expected import `%s::%s`", ai.Module, ai.Name)
		}
		if !coreSubtype(e.Imports[j].Desc, ai.Desc) {
			return fmt.Errorf("type mismatch in import `%s::%s`", ai.Module, ai.Name)
		}
	}
	for _, ee := range e.Exports {
		j := slices.IndexFunc(a.Exports, func(ae CoreModuleExport) bool { return ae.Name == ee.Name })
		if j < 0 {
			return fmt.Errorf("missing expected export `%s`", ee.Name)
		}
		if !coreSubtype(a.Exports[j].Desc, ee.Desc) {
			return fmt.Errorf("type mismatch in export `%s`", ee.Name)
		}
	}
	return nil
}

// coreSubtype reports whether core extern type x matches y (x <: y), judging only what both hold: a function's or
// tag's signature, a table's element type, a global's value type, and the limits and shared flag, which are always
// read.
func coreSubtype(x, y CoreExtern) bool {
	if x.Kind != y.Kind {
		return false
	}
	switch x.Kind {
	case bin.ExternFunc, bin.ExternTag:
		return x.Sig == nil || y.Sig == nil ||
			slices.Equal(x.Sig.Params, y.Sig.Params) && slices.Equal(x.Sig.Results, y.Sig.Results)
	case bin.ExternTable:
		return (x.Elem == 0 || y.Elem == 0 || x.Elem == y.Elem) && limitsMatch(x.Lim, y.Lim)
	case bin.ExternMemory:
		return x.Lim.Shared == y.Lim.Shared && limitsMatch(x.Lim, y.Lim)
	case bin.ExternGlobal:
		return (x.Val == 0 || y.Val == 0 || x.Val == y.Val) && x.Mut == y.Mut
	default:
		return true
	}
}

// limitsMatch is the core spec's limits subtyping: x's range is inside y's.
func limitsMatch(x, y coreLim) bool {
	return x.Is64 == y.Is64 && x.Min >= y.Min && (!y.HasMax || x.HasMax && x.Max <= y.Max)
}

// checkExportAliases judges every `alias export $i "x" (sort)` whose instance's exports this component knows: an
// imported instance whose type the loader read, an instantiation of a component it defines, or a bag of inline
// exports. The export must exist (binary.wast: "instance 0 has no export named `t`"), and be of the aliased sort
// (instantiation.wast: "is not a module"). Until B1 whether it existed was left to the walk, and three rows that
// alias a missing export loaded.
//
// NEUTER, run: return nil here, and the lane's instantiation rows 619, 631, 653 and 659 and binary row 507 fail.
// Skip only the existence arm, and instantiation rows 619 and 631 and binary row 507 are the ones that fail.
func (c *Component) checkExportAliases() error {
	for _, a := range c.Aliases {
		if a.Kind != AliasExport {
			continue
		}
		sort, known, found := c.instanceExportSort(a.InstanceIdx, a.Name)
		switch {
		case !known || found && sort == a.Sort:
			continue
		case !found:
			return invalidf("instance %d has no export named `%s`", a.InstanceIdx, a.Name)
		default:
		}
		word := a.Sort.String()
		if a.Sort == SortCore {
			word = coreSortWord(a.CoreSort)
		}
		article := "a"
		if strings.ContainsRune("aeiou", rune(word[0])) {
			article = "an"
		}
		return invalidf("export `%s` for instance %d is not %s %s", a.Name, a.InstanceIdx, article, word)
	}
	return nil
}

// instanceExportSort is the sort of instance ord's export name: known reports whether the instance's exports are
// known here, and found whether it has that export.
func (c *Component) instanceExportSort(ord uint32, name string) (sort Sort, known, found bool) {
	d, _, ok := c.spaceDef(SpaceInstance, ord)
	if !ok {
		return 0, false, false
	}
	switch d.Section {
	case SectionImport:
		if d.Item >= len(c.Imports) || c.Imports[d.Item].Kind != ExternInstance {
			return 0, false, false
		}
		td, ok := c.typeOrdinal(c.Imports[d.Item].TypeIndex, 0)
		if !ok || td.Kind != TDInstance || td.Inst == nil {
			return 0, false, false
		}
		for _, e := range td.Inst.Exports {
			if e.Name == name {
				return e.Sort, true, true
			}
		}
		return 0, true, false
	case SectionInstance:
		if d.Item >= len(c.Instances) {
			return 0, false, false
		}
		in := c.Instances[d.Item]
		if !in.Instantiate {
			for _, e := range in.InlineExports {
				if e.Name == name {
					return e.Sort, true, true
				}
			}
			return 0, true, false
		}
		nc := c.definedComponent(in.ComponentIdx)
		if nc == nil {
			// An instance of an imported component exports what its component type declares (#1667).
			//
			// NEUTER, run: return unknown here, and the lane's instantiation row 644 is declined by the walk again.
			if ct := c.importedComponentType(in.ComponentIdx); ct != nil {
				for _, e := range ct.Exports {
					if e.Name == name {
						return e.Sort, true, true
					}
				}
				return 0, true, false
			}
			return 0, false, false
		}
		for _, e := range nc.Exports {
			if e.Name == name {
				return e.Kind, true, true
			}
		}
		return 0, true, false
	default:
	}
	return 0, false, false
}
