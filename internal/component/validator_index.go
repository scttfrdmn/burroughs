// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "fmt"

// The index and kind rules (ADR 0177's V2): a type index is in bounds, and names the kind of type its position
// requires. Each is checked where the reader holds the index, against the space as it stands at that point,
// which is what "an earlier definition" means (Binary.md: a definition may reference only preceding ones).

// resolvedKind is the kind of a resolved type definition, and false where it did not resolve: an index the
// resolution cannot follow (an alias out of an instance the component instantiates itself, an outer alias), or
// an unresolved alias in an instance type's space. A rule judges only a kind it can read (ADR 0177 rule 6).
func resolvedKind(td TypeDef, ok bool) (TypeDefKind, bool) {
	if !ok || td.Kind == TDVal && td.Val.Kind == VUnresolvedAlias {
		return 0, false
	}
	return td.Kind, true
}

// checkValRefs judges every type index a value type holds: in bounds of the bound-long space `at` reads, and,
// where a value type is required, naming a defined (value) type, not a function, instance, component or resource
// type (defined-types.wast: "type index 0 is not a defined type"). A handle's index is judged for bounds; which
// kind it names is the resources slice's rule (V4).
//
// NEUTER, run: return nil here, and the lane's defined-types rows 121, 126 and 139 to 154, binary row 724 and
// resources rows 677 and 682 fail.
func checkValRefs(vt ValType, bound uint32, at typeAt) error {
	switch vt.Kind {
	case VRef:
		if vt.Ref >= bound {
			return invalidf("type index out of bounds: %d", vt.Ref)
		}
		if k, ok := resolvedKind(at(vt.Ref)); ok && k != TDVal {
			return invalidf("type index %d is not a defined type", vt.Ref)
		}
	case VOwn, VBorrow:
		if vt.Ref >= bound {
			return invalidf("type index out of bounds: %d", vt.Ref)
		}
		// A handle names a resource (Binary.md's `own`/`borrow`: *"i must refer to a resource type"*). ADR 0177's
		// V4.
		//
		// NEUTER, run: drop this check, and the lane's resources rows 687 and 693 and binary row 733 fail.
		if k, ok := resolvedKind(at(vt.Ref)); ok && k != TDResource {
			return invalidf("type index %d is not a resource type", vt.Ref)
		}
	case VStream:
		// **A stream of `char` is invalid, for now**: validate-no-stream-char.wast calls it *"a temporary
		// limitation"* and cites component-model#607, and CanonicalABI.md does not state it at the suite's pin.
		// The element is read through a type index too, since `(type $c char)` names the same type. ADR 0177's V6.
		//
		// NEUTER, run: drop this check, and the lane's validate-no-stream-char row 3 and binary row 743 fail.
		if vt.Elem != nil && isChar(*vt.Elem, at) {
			return invalidf("`stream<char>` is not valid")
		}
	default:
	}
	for _, e := range []*ValType{vt.Elem, vt.Ok, vt.Err} {
		if e != nil {
			if err := checkValRefs(*e, bound, at); err != nil {
				return err
			}
		}
	}
	for _, f := range vt.Fields {
		if err := checkValRefs(f.Type, bound, at); err != nil {
			return err
		}
	}
	for _, cs := range vt.Cases {
		if cs.Type != nil {
			if err := checkValRefs(*cs.Type, bound, at); err != nil {
				return err
			}
		}
	}
	for _, e := range vt.Elems {
		if err := checkValRefs(e, bound, at); err != nil {
			return err
		}
	}
	return nil
}

// checkTypeDefRefs judges a type definition's type indices as it is read, before it is resolved (resolveDefined
// turns an index out of bounds into an unresolved leaf, which no later rule could tell from a cycle). An instance
// type's references are into its own space, and are judged as its declarations are read (instanceType).
func checkTypeDefRefs(td TypeDef, bound uint32, at typeAt) error {
	switch td.Kind {
	case TDVal:
		return checkValRefs(td.Val, bound, at)
	case TDFunc:
		if td.Func == nil {
			return nil
		}
		for _, p := range td.Func.Params {
			if err := checkValRefs(p.Type, bound, at); err != nil {
				return err
			}
		}
		if td.Func.Result != nil {
			if err := checkValRefs(*td.Func.Result, bound, at); err != nil {
				return err
			}
			// A function's result holds no `borrow`, at any depth (Binary.md: *"the result of a functype
			// must not contain a borrow"*; resources.wast's "function result cannot contain a `borrow`
			// type"). A borrow is the caller's to lend, and a result outlives the call. ADR 0177's V4.
			//
			// NEUTER, run: drop this check, and the lane's resources rows 701 to 719 fail.
			if containsBorrow(*td.Func.Result, at, 0) {
				return invalidf("function result cannot contain a `borrow` type")
			}
		}
	case TDInstance, TDComponent, TDResource:
	}
	return nil
}

// containsBorrow reports whether a value type holds a `borrow`, following a type index to the value type it names.
// A reference the lookup does not resolve is not followed, so it reports none (ADR 0177 rule 6).
func containsBorrow(vt ValType, at typeAt, depth int) bool {
	if depth > maxTypeChase {
		return false
	}
	switch vt.Kind {
	case VBorrow:
		return true
	case VRef:
		td, ok := at(vt.Ref)
		return ok && td.Kind == TDVal && containsBorrow(td.Val, at, depth+1)
	default:
	}
	for _, e := range []*ValType{vt.Elem, vt.Ok, vt.Err} {
		if e != nil && containsBorrow(*e, at, depth+1) {
			return true
		}
	}
	for _, f := range vt.Fields {
		if containsBorrow(f.Type, at, depth+1) {
			return true
		}
	}
	for _, cs := range vt.Cases {
		if cs.Type != nil && containsBorrow(*cs.Type, at, depth+1) {
			return true
		}
	}
	for _, e := range vt.Elems {
		if containsBorrow(e, at, depth+1) {
			return true
		}
	}
	return false
}

// checkExternDesc judges an import's or an export ascription's externtype at the component's scope: its type
// index in bounds, and of the kind its sort requires (defined-types.wast: "type index 0 is not a function type",
// "is not an instance type", "core type index 0 is not a module type"). A component-typed one is judged as the
// others since the reader reads a component type (#1667); until then it was judged for bounds only.
//
// NEUTER, run: return nil here, and the lane's defined-types rows 161, 179, 184, 214 and 234 fail.
func (c *Component) checkExternDesc(kind ExternKind, idx uint32, sub bool) error {
	switch kind {
	case ExternFunc, ExternInstance, ExternComponent:
		if idx >= c.spaceLen(SpaceType) {
			return invalidf("type index out of bounds: %d", idx)
		}
		k, ok := resolvedKind(c.typeOrdinal(idx, 0))
		switch {
		case !ok:
		case kind == ExternFunc && k != TDFunc:
			return invalidf("type index %d is not a function type", idx)
		case kind == ExternInstance && k != TDInstance:
			return invalidf("type index %d is not an instance type", idx)
		case kind == ExternComponent && k != TDComponent:
			return invalidf("type index %d is not a component type", idx)
		}
	case ExternType:
		if !sub && idx >= c.spaceLen(SpaceType) {
			return invalidf("type index out of bounds: %d", idx)
		}
	case ExternCoreModule:
		if idx >= c.spaceLen(SpaceCoreType) {
			return invalidf("core type index out of bounds: %d", idx)
		}
		if d, _, ok := c.spaceDef(SpaceCoreType, idx); ok && d.Section == SectionCoreType && d.Item < len(c.CoreTypes) &&
			c.CoreTypes[d.Item].Func != nil {
			return invalidf("core type index %d is not a module type", idx)
		}
	case ExternValue:
	}
	return nil
}

// coreSortWord is a core sort's name in the reference's messages.
func coreSortWord(s CoreSort) string {
	switch s {
	case CoreSortFunc:
		return "func"
	case CoreSortTable:
		return "table"
	case CoreSortMemory:
		return "memory"
	case CoreSortGlobal:
		return "global"
	case CoreSortTag:
		return "tag"
	case CoreSortType:
		return "type"
	case CoreSortModule:
		return "module"
	case CoreSortInstance:
		return "instance"
	default:
		return fmt.Sprintf("core sort %#x", uint8(s))
	}
}

// checkCoreExportAliases judges every `alias core export $i "x" (core sort)` whose core instance's exports this
// component knows: an instantiation of one of its own core modules, or an instance of inline exports. The export
// must exist, and be of the sort the alias names (tags.wast: "export `f` for core instance 0 is not a tag"). An
// instance whose module is imported or aliased is not judged: its exports are a module type's, which is not decoded.
//
// NEUTER, run: return nil here, and the lane's tags row 137, binary row 520 and instantiation row 637 fail.
func (c *Component) checkCoreExportAliases() error {
	for _, a := range c.Aliases {
		if a.Kind != AliasCoreExport {
			continue
		}
		sort, known, found := c.coreInstanceExport(a.InstanceIdx, a.Name)
		switch {
		case !known:
		case !found:
			return invalidf("core instance %d has no export named `%s`", a.InstanceIdx, a.Name)
		case sort != a.CoreSort:
			return invalidf("export `%s` for core instance %d is not a %s", a.Name, a.InstanceIdx, coreSortWord(a.CoreSort))
		}
	}
	return nil
}

// coreInstanceExport is the sort of core instance ord's export name: known reports whether the instance's exports
// are known here, and found whether it has that export.
func (c *Component) coreInstanceExport(ord uint32, name string) (sort CoreSort, known, found bool) {
	d, _, ok := c.spaceDef(SpaceCoreInstance, ord)
	if !ok || d.Section != SectionCoreInstance || d.Item >= len(c.CoreInstances) {
		return 0, false, false
	}
	ci := c.CoreInstances[d.Item]
	if !ci.Instantiate {
		for _, e := range ci.InlineExports {
			if e.Name == name {
				return e.Sort, true, true
			}
		}
		return 0, true, false
	}
	md, _, ok := c.spaceDef(SpaceCoreModule, ci.ModuleIdx)
	if !ok || md.Section != SectionCoreModule || md.Item >= len(c.CoreModules) {
		return 0, false, false
	}
	for _, e := range c.CoreModules[md.Item].Exports {
		if e.Name == name {
			// A core module's export kind byte is the core:sort byte for the five sorts a module exports.
			return CoreSort(e.Kind), true, true
		}
	}
	return 0, true, false
}

// checkLocalExtern judges an instance type's export declaration's type index against the instance's own space:
// in bounds, and a function or instance type where its sort requires one.
//
// NEUTER, run: return nil here, and the lane's defined-types rows 198, 204 and 225 fail.
func checkLocalExtern(local []TypeDef, idx uint32, want TypeDefKind) error {
	if int(idx) >= len(local) {
		return invalidf("type index out of bounds: %d", idx)
	}
	k, ok := resolvedKind(local[idx], true)
	switch {
	case !ok || k == want:
		return nil
	case want == TDFunc:
		return invalidf("type index %d is not a function type", idx)
	case want == TDComponent:
		return invalidf("type index %d is not a component type", idx)
	default:
		return invalidf("type index %d is not an instance type", idx)
	}
}
