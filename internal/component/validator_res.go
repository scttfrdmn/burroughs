// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"
	"slices"
	"strings"
)

// The resource rules (ADR 0177's V4), from Explainer.md's and Binary.md's resource prose at fcdecfa3 and the
// resources.wast and outer-alias.wast rows that state them: a resource is defined only in a concrete component, a
// destructor is a core function of type [i32] -> [], `resource.new` and `resource.rep` take a resource the component
// defines itself, a type crossing a component boundary refers to no resource, and **resource types are generative**:
// two definitions, two imports bound `sub resource`, or one definition in two instances of a component are distinct
// types, which an instantiation argument must respect.
//
// # Identity
//
// A resource's identity (rid) is a string naming where it was made, in the validating component's terms: "local N"
// for its own type definition at ordinal N, "import x" for its own import of x bound `sub resource`, "import x::r"
// for the resource r an imported instance x's type declares (ADR 0118's form, so an `eq` reached through an outer
// alias agrees), and "instance N/..." for one made inside the component its instance N instantiates, which is fresh
// per instance. An `eq` bound is its target's identity. "" is an identity this pass does not know (an outer alias, an
// instance of an imported component), and a rule judges only identities it knows (ADR 0177 rule 6).

// rid is the identity of the resource the type at ord names, or "".
func (c *Component) rid(ord uint32, depth int) string {
	if depth > maxTypeChase {
		return ""
	}
	d, own, ok := c.spaceDef(SpaceType, ord)
	if !ok {
		return ""
	}
	switch d.Section {
	case SectionType:
		if d.Item < len(c.Types) && c.Types[d.Item].Kind == TDResource {
			return fmt.Sprintf("local %d", own)
		}
	case SectionImport:
		if d.Item < len(c.Imports) && c.Imports[d.Item].Kind == ExternType {
			imp := c.Imports[d.Item]
			if imp.SubResource {
				return "import " + imp.Name
			}
			if imp.TypeIndex < own {
				return c.rid(imp.TypeIndex, depth+1)
			}
		}
	case SectionAlias:
		if d.Item < len(c.Aliases) {
			if a := c.Aliases[d.Item]; a.Kind == AliasExport && a.Sort == SortType {
				return c.instanceRID(a.InstanceIdx, a.Name, depth+1)
			}
		}
	default:
	}
	return ""
}

// typedRID is the identity of a resource an instance type reached at path declares, from its ADR 0118 identity: a
// resource it declares itself ("::r") is the path's, and one it names from outside keeps the name it was bound to.
func typedRID(path, resource string) string {
	switch {
	case path == "" || resource == "":
		return ""
	case strings.HasPrefix(resource, "::"):
		return path + resource
	default:
		return "import " + resource
	}
}

// instancePath is the path and type of an instance whose type is read: an imported instance, or an instance-typed
// export of one reached by alias. It reports "" and nil for any other instance.
func (c *Component) instancePath(ord uint32, depth int) (string, *InstanceType) {
	if depth > maxTypeChase {
		return "", nil
	}
	d, _, ok := c.spaceDef(SpaceInstance, ord)
	if !ok {
		return "", nil
	}
	switch d.Section {
	case SectionImport:
		if d.Item < len(c.Imports) && c.Imports[d.Item].Kind == ExternInstance {
			imp := c.Imports[d.Item]
			if td, ok := c.typeOrdinal(imp.TypeIndex, 0); ok && td.Kind == TDInstance && td.Inst != nil {
				return "import " + imp.Name, td.Inst
			}
		}
	case SectionAlias:
		if d.Item < len(c.Aliases) {
			a := c.Aliases[d.Item]
			if a.Kind != AliasExport || a.Sort != SortInstance {
				return "", nil
			}
			path, it := c.instancePath(a.InstanceIdx, depth+1)
			if it == nil {
				return "", nil
			}
			for _, e := range it.Exports {
				if e.Name == a.Name && e.Inst != nil {
					return path + "::" + a.Name, e.Inst
				}
			}
		}
	default:
	}
	return "", nil
}

// instanceRID is the identity of the resource instance ord exports as name, or "".
func (c *Component) instanceRID(ord uint32, name string, depth int) string {
	if depth > maxTypeChase {
		return ""
	}
	d, own, ok := c.spaceDef(SpaceInstance, ord)
	if !ok {
		return ""
	}
	if d.Section != SectionInstance {
		path, it := c.instancePath(ord, depth)
		if it == nil {
			return ""
		}
		for _, te := range it.Types {
			if te.Name == name && te.Def.Kind == TDResource {
				return typedRID(path, te.Def.Resource)
			}
		}
		return ""
	}
	if d.Item >= len(c.Instances) {
		return ""
	}
	in := c.Instances[d.Item]
	if !in.Instantiate {
		for _, e := range in.InlineExports {
			if e.Name == name && e.Sort == SortType {
				return c.rid(e.Idx, depth+1)
			}
		}
		return ""
	}
	nc := c.definedComponent(in.ComponentIdx)
	if nc == nil {
		return c.importedComponentRID(own, in.ComponentIdx, name)
	}
	for _, e := range nc.Exports {
		if e.Name != name || e.Kind != SortType {
			continue
		}
		if e.FreshResource {
			return fmt.Sprintf("instance %d/export %s", own, name)
		}
		return c.lift(own, in, nc.rid(e.Index, 0), depth+1)
	}
	return ""
}

// importedComponentRID is instanceRID for instance own of an imported component, at compOrd in the component space
// (#1667): **a resource its type exports under a `sub resource` bound is fresh to each instance**, and an export bound
// `eq` to one is that one (resources.wast's "aliasing exported types"). An identity the type's imports could also have
// made, the same name declared by an import, is not judged (ADR 0177 rule 6), since the reader gives both "::name".
//
// NEUTER, run: return "" here, and the lane's resources row 461 fails.
func (c *Component) importedComponentRID(own, compOrd uint32, name string) string {
	ct := c.importedComponentType(compOrd)
	if ct == nil {
		return ""
	}
	fresh := map[string]bool{}
	for _, te := range ct.Types {
		if te.Def.Kind == TDResource && te.Def.Resource == selfResourceID(te.Name) {
			fresh[te.Name] = true
		}
	}
	for _, te := range ct.ImportTypes {
		delete(fresh, te.Name)
	}
	for _, te := range ct.Types {
		if te.Name != name || te.Def.Kind != TDResource {
			continue
		}
		if r, ok := strings.CutPrefix(te.Def.Resource, "::"); ok && fresh[r] {
			return fmt.Sprintf("instance %d/export %s", own, r)
		}
	}
	return ""
}

// importedComponentType is the type of the component at ord in the component space, where it is an import whose type
// the reader read; nil otherwise.
func (c *Component) importedComponentType(ord uint32) *CompType {
	d, _, ok := c.spaceDef(SpaceComponent, ord)
	if !ok || d.Section != SectionImport || d.Item >= len(c.Imports) || c.Imports[d.Item].Kind != ExternComponent {
		return nil
	}
	td, ok := c.typeOrdinal(c.Imports[d.Item].TypeIndex, 0)
	if !ok || td.Kind != TDComponent {
		return nil
	}
	return td.Comp
}

// lift is an identity r of the component instance ord instantiates, as this component sees it through that instance,
// made with in's arguments: one of the component's imports is the identity of the argument supplied for it, and one it
// makes itself is fresh to the instance.
func (c *Component) lift(ord uint32, in Instance, r string, depth int) string {
	if r == "" || depth > maxTypeChase {
		return ""
	}
	name, imported := strings.CutPrefix(r, "import ")
	if !imported {
		return fmt.Sprintf("instance %d/%s", ord, r)
	}
	base, rest, nested := strings.Cut(name, "::")
	j := slices.IndexFunc(in.Args, func(a InstantiateArg) bool { return a.Name == base })
	if j < 0 {
		return ""
	}
	a := in.Args[j]
	switch {
	case !nested && a.Sort == SortType:
		return c.rid(a.Idx, depth+1)
	case nested && a.Sort == SortInstance && !strings.Contains(rest, "::"):
		return c.instanceRID(a.Idx, rest, depth+1)
	default:
		return ""
	}
}

// typeRefersToResources reports whether the type at ord is a resource or refers to one, transitively: a handle, or a
// function or instance type that names one from outside itself. An instance type's own `(sub resource)` declarations
// are bound by it, so they are not a reference. A type the lookup does not read reports none (ADR 0177 rule 6).
func (c *Component) typeRefersToResources(ord uint32, depth int) bool {
	if depth > maxTypeChase {
		return false
	}
	td, ok := c.typeOrdinal(ord, 0)
	if !ok {
		return false
	}
	switch td.Kind {
	case TDResource:
		return true
	case TDVal:
		return c.valRefersToResources(td.Val, depth+1)
	case TDFunc:
		return td.Func != nil && c.funcRefersToResources(td.Func, depth+1)
	case TDComponent:
		// Its declarations are resolved where they are read (#1667), so their handles carry their identities.
		return resolvedRefersToResources(td, depth+1)
	case TDInstance:
		if td.Inst == nil {
			return false
		}
		for _, te := range td.Inst.Types {
			if te.Def.Kind == TDResource && !strings.HasPrefix(te.Def.Resource, "::") {
				return true
			}
			if te.Def.Kind == TDVal && c.valRefersToResources(te.Def.Val, depth+1) {
				return true
			}
		}
		for _, e := range td.Inst.Exports {
			if e.Func != nil && c.funcRefersToResources(e.Func, depth+1) {
				return true
			}
		}
	}
	return false
}

func (c *Component) funcRefersToResources(ft *FuncType, depth int) bool {
	for _, p := range ft.Params {
		if c.valRefersToResources(p.Type, depth) {
			return true
		}
	}
	return ft.Result != nil && c.valRefersToResources(*ft.Result, depth)
}

// valRefersToResources reports whether a value type holds a handle, other than one of a resource an instance type
// declares itself ("::r"), following a type index through this component's space.
func (c *Component) valRefersToResources(vt ValType, depth int) bool {
	if depth > maxTypeChase {
		return false
	}
	switch vt.Kind {
	case VOwn, VBorrow:
		return !strings.HasPrefix(vt.Resource, "::")
	case VRef:
		return c.typeRefersToResources(vt.Ref, depth+1)
	default:
	}
	for _, e := range []*ValType{vt.Elem, vt.Ok, vt.Err} {
		if e != nil && c.valRefersToResources(*e, depth+1) {
			return true
		}
	}
	for _, f := range vt.Fields {
		if c.valRefersToResources(f.Type, depth+1) {
			return true
		}
	}
	for _, cs := range vt.Cases {
		if cs.Type != nil && c.valRefersToResources(*cs.Type, depth+1) {
			return true
		}
	}
	for _, e := range vt.Elems {
		if c.valRefersToResources(e, depth+1) {
			return true
		}
	}
	return false
}

// checkResourceDefs judges every resource definition's destructor and every resource built-in, each against the
// definitions before it: a destructor is a core function in bounds, of type [i32] -> [] where its type is read; a
// built-in names a type in bounds that is a resource, and `resource.new` and `resource.rep` one the component defines
// itself (Binary.md's canon resource built-ins; resources.wast's "not a local resource"). Locality is identity, not
// position: a child instance's export of this component's own resource, threaded back through `with`, is still local
// (resources.wast row 824), and an identity this pass does not know is not judged.
func (c *Component) checkResourceDefs() error {
	var count spaceCounts
	for _, d := range c.Defs {
		switch d.Section {
		case SectionType:
			if d.Item >= len(c.Types) || c.Types[d.Item].Kind != TDResource || !c.Types[d.Item].HasDtor {
				break
			}
			dtor := c.Types[d.Item].Dtor
			// NEUTER, run: skip this check, and the lane's resources row 758 fails.
			if dtor >= count[SpaceCoreFunc] {
				return invalidf("function index out of bounds: destructor %d, where %d core functions are defined", dtor,
					count[SpaceCoreFunc])
			}
			// NEUTER, run: skip this check, and the lane's resources row 750 fails.
			if sig := c.coreFuncSigAt(dtor, 0); sig != nil && (!slices.Equal(sig.Params, []byte{0x7F}) || len(sig.Results) != 0) {
				return invalidf("wrong signature for a destructor: core function %d", dtor)
			}
		case SectionCanon:
			if d.Item >= len(c.Canons) {
				break
			}
			cn := c.Canons[d.Item]
			if cn.Kind != CanonResourceNew && cn.Kind != CanonResourceDrop && cn.Kind != CanonResourceRep {
				break
			}
			// NEUTER, run: skip this check, and the lane's resources row 783 fails.
			if cn.TypeIdx >= count[SpaceType] {
				return invalidf("type index out of bounds: %d, where %d types are defined", cn.TypeIdx, count[SpaceType])
			}
			// NEUTER, run: skip this check, and the lane's resources row 765 fails. Rows 771 and 777 (a component
			// type) are then still refused at instantiation, which the lane counts as a rejection.
			if k, ok := resolvedKind(c.typeOrdinal(cn.TypeIdx, 0)); ok && k != TDResource {
				return invalidf("type index %d is not a resource type", cn.TypeIdx)
			}
			// NEUTER, run: skip this check, and the lane's resources rows 790, 796 and 803 fail.
			if r := c.rid(cn.TypeIdx, 0); cn.Kind != CanonResourceDrop && r != "" && !strings.HasPrefix(r, "local ") {
				return invalidf("type index %d is not a local resource", cn.TypeIdx)
			}
		default:
		}
		count[d.Space]++
	}
	return nil
}

// coreFuncSigAt is the type of the core function at ord, where it is an export of a core instance whose module this
// component defines (or of a bag of inline exports naming one), and nil otherwise: a lowered function's type is the
// lowering's, which this pass does not compute.
func (c *Component) coreFuncSigAt(ord uint32, depth int) *CoreFuncSig {
	if e := c.coreExportAt(SpaceCoreFunc, CoreSortFunc, ord, depth); e != nil {
		return e.Sig
	}
	return nil
}

// coreExportAt is the type of the core definition of sort at ord in space, where it is an export of a core instance
// whose module this component defines (or of a bag of inline exports naming one), and nil otherwise.
func (c *Component) coreExportAt(space Space, sort CoreSort, ord uint32, depth int) *CoreExtern {
	if depth > maxTypeChase {
		return nil
	}
	d, _, ok := c.spaceDef(space, ord)
	if !ok || d.Section != SectionAlias || d.Item >= len(c.Aliases) {
		return nil
	}
	a := c.Aliases[d.Item]
	if a.Kind != AliasCoreExport || a.CoreSort != sort {
		return nil
	}
	id, _, ok := c.spaceDef(SpaceCoreInstance, a.InstanceIdx)
	if !ok || id.Section != SectionCoreInstance || id.Item >= len(c.CoreInstances) {
		return nil
	}
	ci := c.CoreInstances[id.Item]
	if !ci.Instantiate {
		for _, e := range ci.InlineExports {
			if e.Name == a.Name && e.Sort == sort {
				return c.coreExportAt(space, sort, e.Idx, depth+1)
			}
		}
		return nil
	}
	md, _, ok := c.spaceDef(SpaceCoreModule, ci.ModuleIdx)
	if !ok || md.Section != SectionCoreModule || md.Item >= len(c.CoreModules) {
		return nil
	}
	for _, e := range coreModuleTypeOf(c.CoreModules[md.Item]).Exports {
		if e.Name == a.Name {
			return &e.Desc
		}
	}
	return nil
}
