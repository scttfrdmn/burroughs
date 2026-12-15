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
// component defines, whose imports the loader read (an imported component's type is declined, #1636). A type is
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
	for i, in := range c.Instances {
		if !in.Instantiate {
			continue
		}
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
		for _, a := range in.Args {
			j := slices.IndexFunc(nc.Imports, func(imp Import) bool { return imp.Name == a.Name })
			if j < 0 {
				continue
			}
			if err := c.matchArg(a, nc, nc.Imports[j]); err != nil {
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

// matchArg judges argument a, of this component, against nc's import imp of the same name.
func (c *Component) matchArg(a InstantiateArg, nc *Component, imp Import) error {
	got, ok := argKind(a)
	if !ok {
		return nil
	}
	// NEUTER, run: skip this check, and the lane's instantiation row 483 is declined by the walk again (#1670). Row
	// 490 the walk rejects either way.
	if got != imp.Kind {
		return fmt.Errorf("expected %s, found %s", externWord(imp.Kind), externWord(got))
	}
	m := matcher{e: nc, a: c}
	switch imp.Kind {
	case ExternType:
		if imp.SubResource {
			return nil // a resource's identity is V4's
		}
		want, ok1 := nc.typeOrdinal(imp.TypeIndex, 0)
		have, ok2 := c.typeOrdinal(a.Idx, 0)
		if !ok1 || !ok2 || want.Kind != TDVal || have.Kind != TDVal {
			return nil
		}
		return m.defined(want.Val, have.Val)
	case ExternFunc:
		want, ok1 := nc.importFuncType(imp)
		have, ok2 := c.funcTypeAt(a.Idx)
		if !ok1 || !ok2 {
			return nil
		}
		return m.function(want, have)
	case ExternCoreModule:
		want, have := nc.coreModuleTypeAt(imp.TypeIndex), c.coreModuleAt(a.Idx)
		if want == nil || have == nil {
			return nil
		}
		return matchCoreModule(want, have)
	default:
		return nil
	}
}

// matcher judges a supplied type (in a's type space) against an expected one (in e's).
type matcher struct{ e, a *Component }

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
	e, ok1 := m.e.derefVal(e)
	a, ok2 := m.a.derefVal(a)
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
	e, ok1 := m.e.derefVal(e)
	a, ok2 := m.a.derefVal(a)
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
// exports. An export of the name must be of the aliased sort (instantiation.wast: "is not a module"). Whether the
// export exists at all is the walk's, as it was before V3.
//
// NEUTER, run: return nil here, and the lane's instantiation rows 653 and 659 fail.
func (c *Component) checkExportAliases() error {
	for _, a := range c.Aliases {
		if a.Kind != AliasExport {
			continue
		}
		sort, found := c.instanceExportSort(a.InstanceIdx, a.Name)
		if !found || sort == a.Sort {
			continue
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

// instanceExportSort is the sort of instance ord's export name, where the instance's exports are known here and it has
// that export.
func (c *Component) instanceExportSort(ord uint32, name string) (Sort, bool) {
	d, _, ok := c.spaceDef(SpaceInstance, ord)
	if !ok {
		return 0, false
	}
	switch d.Section {
	case SectionImport:
		if d.Item >= len(c.Imports) || c.Imports[d.Item].Kind != ExternInstance {
			return 0, false
		}
		td, ok := c.typeOrdinal(c.Imports[d.Item].TypeIndex, 0)
		if !ok || td.Kind != TDInstance || td.Inst == nil {
			return 0, false
		}
		for _, e := range td.Inst.Exports {
			if e.Name == name {
				return e.Sort, true
			}
		}
	case SectionInstance:
		if d.Item >= len(c.Instances) {
			return 0, false
		}
		in := c.Instances[d.Item]
		if !in.Instantiate {
			for _, e := range in.InlineExports {
				if e.Name == name {
					return e.Sort, true
				}
			}
			return 0, false
		}
		nc := c.definedComponent(in.ComponentIdx)
		if nc == nil {
			return 0, false
		}
		for _, e := range nc.Exports {
			if e.Name == name {
				return e.Kind, true
			}
		}
	default:
	}
	return 0, false
}
