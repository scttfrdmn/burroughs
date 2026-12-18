// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import "fmt"

// External visibility (ADR 0177's V5), from Text.md's "External Visibility of Types" at fcdecfa3 and the
// external-visibility.wast rows that state it. A record, variant, enum or flags type, or a resource an `own` or a
// `borrow` names, that the type of an import or an export uses must have an externally visible name: an index an
// import or an export introduced, or an alias of one. An import may not use a name an export introduced. The rule
// is judged in definition order, so a type is exported before an export that uses it.
//
// # Identity
//
// A name belongs to an index, not to the type the index resolves to: an export introduces a new index, and only that
// index is named, never the one passed into the export. So a type's naming identity (nid) names the index that
// introduced it, in the validating component's terms, as wasmparser's type ids do:
//
//   - "def N" for a definition at ordinal N, and "import x" or "export x" for the index an import or export of x
//     introduced;
//   - "outer C:N" for an outer alias whose enclosing component this pass does not view, which this component's names
//     never include (external-visibility.wast: "outer-aliased types imported/exported only in the parent confer no
//     visibility in the child");
//   - for an alias of an instance's type export, the identity that export has. An inline instance's export has its
//     target's identity. An imported or ascribed instance's is the instance's key and the export's name. A component
//     instance's is the instantiated component's, read through a view.
//
// A view reads a component an instance instantiates. The component's imports are the instance's arguments, and every
// identity it makes itself is fresh to it, prefixed with its key. "" is an identity this pass does not know, which
// counts as named (ADR 0177 rule 6).

// visView reads one component's definitions in the validating component's terms.
type visView struct {
	c      *Component
	parent *visView    // nil for the validating component
	in     *Instance   // the instantiation, where parent is not nil
	key    string      // the instantiated component's identity, in parent's terms
	outers []enclosing // the validating component's enclosing scopes, where parent is nil
}

// visSets are the names the validating component has introduced so far: by its imports, which an import or an
// export may use, and by its exports, which only an export may.
type visSets struct{ imp, exp map[string]bool }

// The kinds of instance an instRef reads.
const (
	refUnknown      = iota
	refTyped        // an instance whose type is read: an import, or an export ascribed an instance type
	refInline       // an instance of inline exports
	refInstantiated // an instance of a component this component defines
)

// instRef is an instance as external visibility reads it.
type instRef struct {
	kind int
	key  string        // refTyped: the instance's identity
	it   *InstanceType // refTyped
	v    *visView      // refInline: the view its exports' indices are in; refInstantiated: the component's view
	in   *Instance     // refInline
}

// visDef is a type definition as external visibility reads it: the view its indices are in, its decoded value type
// where it is one, and opaque where its parts are not read.
type visDef struct {
	v      *visView
	td     TypeDef
	raw    *ValType
	opaque bool
}

// checkVisibility judges every import and export, in definition order, against the names introduced before it.
//
// NEUTER, run: return nil here, and the lane's external-visibility rows 19 to 497 and 587 fail, 35 rows, and row 432
// is declined by the walk again (#1669).
func (c *Component) checkVisibility(outers []enclosing) error {
	v := &visView{c: c, outers: outers}
	s := &visSets{imp: map[string]bool{}, exp: map[string]bool{}}
	var count spaceCounts
	for _, d := range c.Defs {
		ord := count[d.Space]
		count[d.Space]++
		switch d.Section {
		case SectionImport:
			if d.Item < len(c.Imports) {
				if err := s.importNamed(v, c.Imports[d.Item], ord); err != nil {
					return err
				}
			}
		case SectionExport:
			if d.Item < len(c.Exports) {
				if err := s.exportNamed(v, c.Exports[d.Item], ord); err != nil {
					return err
				}
			}
		default:
		}
	}
	return nil
}

// importNamed judges one import, at ord in its space, against the names imports introduced, and records the names it
// introduces in both sets.
func (s *visSets) importNamed(v *visView, imp Import, ord uint32) error {
	switch imp.Kind {
	case ExternType:
		if !imp.SubResource {
			// **An import may not name an export's name** (Text.md: *"imported types cannot transitively refer to
			// the external names of exported types"*), which an imported type, also in exp, is not.
			//
			// NEUTER, run: skip this check, and no lane row fails, but TestAnImportMayNotNameAnExportsName's first
			// case loads.
			if n := v.nid(imp.TypeIndex, 0); n != "" && s.exp[n] && !s.imp[n] {
				return invalidf("type not valid to be used as import: type %d is named by an export", imp.TypeIndex)
			}
			if !v.typeContentsNamed(imp.TypeIndex, s.check(true), 0) {
				return invalidf("type not valid to be used as import")
			}
		}
		s.register(v.nid(ord, 0), true)
	case ExternFunc:
		if ft, ok := v.c.localFuncType(imp.TypeIndex); ok && !v.funcNamed(ft, s.check(true), 0) {
			return invalidf("func not valid to be used as import")
		}
	case ExternInstance:
		if !s.instNamed(v.instAt(ord, 0), true, 0) {
			return invalidf("instance not valid to be used as import")
		}
	default:
	}
	return nil
}

// exportNamed judges one export, at ord in its space, against every name introduced so far, and records the names it
// introduces in exp. An ascribed export is judged by its ascription, which is its visible type.
func (s *visSets) exportNamed(v *visView, e Export, ord uint32) error {
	switch e.Kind {
	case SortFunc:
		if fv, ft := v.exportFunc(e, 0); ft != nil && !fv.funcNamed(ft, s.check(false), 0) {
			return invalidf("func not valid to be used as export")
		}
	case SortType:
		if !v.typeContentsNamed(e.Index, s.check(false), 0) {
			return invalidf("type not valid to be used as export")
		}
		s.register(v.nid(ord, 0), false)
	case SortInstance:
		if e.Ascribed && e.Index < ord {
			if err := v.ascriptionCompatible(e); err != nil {
				return err
			}
		}
		if !s.instNamed(v.exportedInst(e, ord, 0), false, 0) {
			return invalidf("instance not valid to be used as export")
		}
	default:
	}
	return nil
}

// ascriptionCompatible judges an instance export's ascribed type against the instance it exports: an ascription may
// forget exports, an up-cast, but not add one (external-visibility.wast: "export ascription is a one-directional
// subtype check"). Only the export names are judged, where both sides' are read (ADR 0177 rule 6).
//
// NEUTER, run: return nil here, and the lane's external-visibility row 587 fails.
func (v *visView) ascriptionCompatible(e Export) error {
	asc, ok := v.c.typeOrdinal(e.AscType, 0)
	if !ok || asc.Kind != TDInstance || asc.Inst == nil {
		return nil
	}
	have, known := v.instNames(v.instAt(e.Index, 0))
	if !known {
		return nil
	}
	for _, x := range asc.Inst.Exports {
		if _, ok := have[x.Name]; !ok {
			return invalidf("ascribed type of export is not compatible with item's type: missing expected export `%s`",
				x.Name)
		}
	}
	return nil
}

// register records a name an import (in both sets) or an export (in exp) introduced.
func (s *visSets) register(n string, imp bool) {
	if n == "" {
		return
	}
	s.exp[n] = true
	if imp {
		s.imp[n] = true
	}
}

// registerTyped records the names an instance whose type is read introduces: each type it exports, and each type an
// instance it exports does, recursively.
func (s *visSets) registerTyped(key string, it *InstanceType, imp bool, depth int) {
	if depth > maxTypeChase {
		return
	}
	for _, te := range it.Types {
		s.register(key+"/"+te.Name, imp)
	}
	for _, e := range it.Exports {
		if e.Inst != nil {
			s.registerTyped(key+"/"+e.Name, e.Inst, imp, depth+1)
		}
	}
}

// instNamed judges an imported or exported instance: each of its exports in turn is judged as an import's or an
// export's would be, and each type it exports is named for the rest of it and after it (wasmparser's "if an instance
// is imported, then any type exported by the instance is then also exported").
func (s *visSets) instNamed(r instRef, imp bool, depth int) bool {
	if depth > maxTypeChase {
		return true
	}
	switch r.kind {
	case refTyped:
		// NEUTER, run: answer true here, and the lane's external-visibility row 368 fails.
		if r.it.hidden {
			return false
		}
		s.registerTyped(r.key, r.it, imp, depth+1)
	case refInline:
		for _, e := range r.in.InlineExports {
			switch e.Sort {
			case SortFunc:
				if fv, ft := r.v.funcAt(e.Idx, depth+1); ft != nil && !fv.funcNamed(ft, s.check(imp), depth+1) {
					return false
				}
			case SortType:
				if !r.v.typeContentsNamed(e.Idx, s.check(imp), depth+1) {
					return false
				}
				s.register(r.v.nid(e.Idx, depth+1), imp)
			case SortInstance:
				if !s.instNamed(r.v.instAt(e.Idx, depth+1), imp, depth+1) {
					return false
				}
			default:
			}
		}
	case refInstantiated:
		cv := r.v
		for _, e := range cv.c.Exports {
			switch e.Kind {
			case SortFunc:
				if fv, ft := cv.exportFunc(e, depth+1); ft != nil && !fv.funcNamed(ft, s.check(imp), depth+1) {
					return false
				}
			case SortType:
				if !cv.typeContentsNamed(e.Index, s.check(imp), depth+1) {
					return false
				}
				s.register(cv.fresh("export "+e.Name), imp)
			case SortInstance:
				if !s.instNamed(cv.exportedInst(e, ^uint32(0), depth+1), imp, depth+1) {
					return false
				}
			default:
			}
		}
	default:
	}
	return true
}

// fresh is an identity this view's component makes, in the validating component's terms.
func (v *visView) fresh(s string) string {
	if v.parent == nil || s == "" {
		return s
	}
	return v.parent.fresh(v.key + "/" + s)
}

// arg is the argument the instantiation supplies for import name.
func (v *visView) arg(name string) (InstantiateArg, bool) {
	for _, a := range v.in.Args {
		if a.Name == name {
			return a, true
		}
	}
	return InstantiateArg{}, false
}

// outer is the view count components out, where this pass views it: a component an instance instantiates is defined
// in its parent's component, which is its first enclosing scope.
func (v *visView) outer(count uint32) *visView {
	switch {
	case count == 0:
		return v
	case v.parent != nil:
		return v.parent.outer(count - 1)
	default:
		return nil
	}
}

// nid is the naming identity of the type at ord in this view's type space.
func (v *visView) nid(ord uint32, depth int) string {
	if depth > maxTypeChase {
		return ""
	}
	d, ok := v.c.spaceDefAt(SpaceType, ord)
	if !ok {
		return ""
	}
	switch d.Section {
	case SectionType:
		return v.fresh(fmt.Sprintf("def %d", ord))
	case SectionImport:
		if d.Item >= len(v.c.Imports) {
			return ""
		}
		name := v.c.Imports[d.Item].Name
		if v.parent == nil {
			return "import " + name
		}
		if a, ok := v.arg(name); ok && a.Sort == SortType {
			return v.parent.nid(a.Idx, depth+1)
		}
	case SectionExport:
		if d.Item < len(v.c.Exports) {
			return v.fresh("export " + v.c.Exports[d.Item].Name)
		}
	case SectionAlias:
		if d.Item >= len(v.c.Aliases) {
			return ""
		}
		a := v.c.Aliases[d.Item]
		switch a.Kind {
		case AliasOuter:
			if ov := v.outer(a.Count); ov != nil {
				return ov.nid(a.Index, depth+1)
			}
			return fmt.Sprintf("outer %d:%d", a.Count, a.Index)
		case AliasExport:
			return v.typeExportNID(v.instAt(a.InstanceIdx, depth+1), a.Name, depth+1)
		default:
		}
	default:
	}
	return ""
}

// typeExportNID is the naming identity of the type an instance exports as name.
func (v *visView) typeExportNID(r instRef, name string, depth int) string {
	switch r.kind {
	case refTyped:
		return r.key + "/" + name
	case refInline:
		for _, e := range r.in.InlineExports {
			if e.Name == name && e.Sort == SortType {
				return r.v.nid(e.Idx, depth+1)
			}
		}
	case refInstantiated:
		return r.v.fresh("export " + name)
	default:
	}
	return ""
}

// instAt is the instance at ord in this view's instance space.
func (v *visView) instAt(ord uint32, depth int) instRef {
	if depth > maxTypeChase {
		return instRef{}
	}
	d, ok := v.c.spaceDefAt(SpaceInstance, ord)
	if !ok {
		return instRef{}
	}
	switch d.Section {
	case SectionImport:
		if d.Item >= len(v.c.Imports) {
			return instRef{}
		}
		imp := v.c.Imports[d.Item]
		if v.parent != nil {
			if a, ok := v.arg(imp.Name); ok && a.Sort == SortInstance {
				return v.parent.instAt(a.Idx, depth+1)
			}
			return instRef{}
		}
		if td, ok := v.c.typeOrdinal(imp.TypeIndex, 0); ok && td.Kind == TDInstance && td.Inst != nil {
			return instRef{kind: refTyped, key: "import " + imp.Name, it: td.Inst}
		}
	case SectionExport:
		if d.Item < len(v.c.Exports) {
			return v.exportedInst(v.c.Exports[d.Item], ord, depth+1)
		}
	case SectionInstance:
		if d.Item >= len(v.c.Instances) {
			return instRef{}
		}
		in := &v.c.Instances[d.Item]
		if !in.Instantiate {
			return instRef{kind: refInline, v: v, in: in}
		}
		if nc := v.c.definedComponent(in.ComponentIdx); nc != nil {
			cv := &visView{c: nc, parent: v, in: in, key: fmt.Sprintf("comp %d", in.ComponentIdx)}
			return instRef{kind: refInstantiated, v: cv}
		}
	case SectionAlias:
		if d.Item < len(v.c.Aliases) {
			if a := v.c.Aliases[d.Item]; a.Kind == AliasExport && a.Sort == SortInstance {
				return v.instExport(v.instAt(a.InstanceIdx, depth+1), a.Name, depth+1)
			}
		}
	default:
	}
	return instRef{}
}

// exportedInst is the instance an instance export at ord names: its ascription where it has one, which is then its
// visible type, and otherwise the instance it exports.
func (v *visView) exportedInst(e Export, ord uint32, depth int) instRef {
	if e.Ascribed && e.AscKind == ExternInstance {
		if td, ok := v.c.typeOrdinal(e.AscType, 0); ok && td.Kind == TDInstance && td.Inst != nil {
			return instRef{kind: refTyped, key: v.fresh("export " + e.Name), it: td.Inst}
		}
		return instRef{}
	}
	if e.Index >= ord {
		return instRef{}
	}
	return v.instAt(e.Index, depth+1)
}

// instExport is the instance an instance exports as name.
func (v *visView) instExport(r instRef, name string, depth int) instRef {
	switch r.kind {
	case refTyped:
		for _, e := range r.it.Exports {
			if e.Name == name && e.Inst != nil {
				return instRef{kind: refTyped, key: r.key + "/" + name, it: e.Inst}
			}
		}
	case refInline:
		for _, e := range r.in.InlineExports {
			if e.Name == name && e.Sort == SortInstance {
				return r.v.instAt(e.Idx, depth+1)
			}
		}
	case refInstantiated:
		for _, e := range r.v.c.Exports {
			if e.Name == name && e.Kind == SortInstance {
				return r.v.exportedInst(e, ^uint32(0), depth+1)
			}
		}
	default:
	}
	return instRef{}
}

// instNames is the export names an instance has, each with its sort, and false where it is not read.
func (v *visView) instNames(r instRef) (map[string]Sort, bool) {
	names := map[string]Sort{}
	switch r.kind {
	case refTyped:
		for _, e := range r.it.Exports {
			names[e.Name] = e.Sort
		}
	case refInline:
		for _, e := range r.in.InlineExports {
			names[e.Name] = e.Sort
		}
	case refInstantiated:
		for _, e := range r.v.c.Exports {
			names[e.Name] = e.Kind
		}
	default:
		return nil, false
	}
	return names, true
}

// typeDefAt is the definition the type at ord in this view's space names, read in the view its indices are in.
func (v *visView) typeDefAt(ord uint32, depth int) (visDef, bool) {
	if depth > maxTypeChase {
		return visDef{}, false
	}
	d, ok := v.c.spaceDefAt(SpaceType, ord)
	if !ok {
		return visDef{}, false
	}
	switch d.Section {
	case SectionType:
		if d.Item >= len(v.c.Types) {
			return visDef{}, false
		}
		vd := visDef{v: v, td: v.c.Types[d.Item]}
		if d.Item < len(v.c.rawVals) {
			vd.raw = &v.c.rawVals[d.Item]
		}
		return vd, true
	case SectionExport:
		if d.Item < len(v.c.Exports) && v.c.Exports[d.Item].Index < ord {
			return v.typeDefAt(v.c.Exports[d.Item].Index, depth+1)
		}
	case SectionImport:
		if d.Item >= len(v.c.Imports) || v.c.Imports[d.Item].Kind != ExternType {
			return visDef{}, false
		}
		imp := v.c.Imports[d.Item]
		if v.parent != nil {
			if a, ok := v.arg(imp.Name); ok && a.Sort == SortType {
				return v.parent.typeDefAt(a.Idx, depth+1)
			}
			return visDef{}, false
		}
		if imp.SubResource {
			return visDef{v: v, td: TypeDef{Kind: TDResource}}, true
		}
		if imp.TypeIndex < ord {
			return v.typeDefAt(imp.TypeIndex, depth+1)
		}
	case SectionAlias:
		if d.Item < len(v.c.Aliases) {
			return v.aliasDef(v.c.Aliases[d.Item], depth+1)
		}
	default:
	}
	return visDef{}, false
}

// aliasDef is the definition a type alias names. An outer alias of a scope this pass does not view, and a type an
// imported instance exports, are read for their kind only: their parts are another scope's, resolved inline.
func (v *visView) aliasDef(a Alias, depth int) (visDef, bool) {
	switch a.Kind {
	case AliasOuter:
		if ov := v.outer(a.Count); ov != nil {
			return ov.typeDefAt(a.Index, depth+1)
		}
		if a.Count == 0 || int(a.Count) > len(v.outers) {
			return visDef{}, false
		}
		td, ok := v.outers[len(v.outers)-int(a.Count)].c.typeOrdinal(a.Index, 0)
		return visDef{v: v, td: td, opaque: true}, ok
	case AliasExport:
		if a.Sort != SortType {
			return visDef{}, false
		}
		r := v.instAt(a.InstanceIdx, depth+1)
		switch r.kind {
		case refTyped:
			for _, te := range r.it.Types {
				if te.Name == a.Name {
					return visDef{v: v, td: te.Def, opaque: true}, true
				}
			}
		case refInline:
			for _, e := range r.in.InlineExports {
				if e.Name == a.Name && e.Sort == SortType {
					return r.v.typeDefAt(e.Idx, depth+1)
				}
			}
		case refInstantiated:
			for _, e := range r.v.c.Exports {
				if e.Name == a.Name && e.Kind == SortType {
					return r.v.typeDefAt(e.Index, depth+1)
				}
			}
		default:
		}
	default:
	}
	return visDef{}, false
}

// funcAt is the type of the function at ord in this view's function space, with the view its indices are in.
func (v *visView) funcAt(ord uint32, depth int) (*visView, *FuncType) {
	if depth > maxTypeChase {
		return nil, nil
	}
	d, ok := v.c.spaceDefAt(SpaceFunc, ord)
	if !ok {
		return nil, nil
	}
	switch d.Section {
	case SectionImport:
		if d.Item < len(v.c.Imports) {
			if ft, ok := v.c.importFuncType(v.c.Imports[d.Item]); ok {
				return v, ft
			}
		}
	case SectionCanon:
		if d.Item < len(v.c.Canons) && v.c.Canons[d.Item].Kind == CanonLift {
			if ft, ok := v.c.localFuncType(v.c.Canons[d.Item].TypeIdx); ok {
				return v, ft
			}
		}
	case SectionExport:
		if d.Item < len(v.c.Exports) && v.c.Exports[d.Item].Index < ord {
			return v.exportFunc(v.c.Exports[d.Item], depth+1)
		}
	case SectionAlias:
		if d.Item < len(v.c.Aliases) {
			if a := v.c.Aliases[d.Item]; a.Kind == AliasExport && a.Sort == SortFunc {
				return v.instFunc(v.instAt(a.InstanceIdx, depth+1), a.Name, depth+1)
			}
		}
	default:
	}
	return nil, nil
}

// instFunc is the type of the function an instance exports as name. An imported instance's is resolved inline, so
// it is not read.
func (v *visView) instFunc(r instRef, name string, depth int) (*visView, *FuncType) {
	switch r.kind {
	case refInline:
		for _, e := range r.in.InlineExports {
			if e.Name == name && e.Sort == SortFunc {
				return r.v.funcAt(e.Idx, depth+1)
			}
		}
	case refInstantiated:
		for _, e := range r.v.c.Exports {
			if e.Name == name && e.Kind == SortFunc {
				return r.v.exportFunc(e, depth+1)
			}
		}
	default:
	}
	return nil, nil
}

// exportFunc is the visible type of a function export: its ascription, or the function's own type.
func (v *visView) exportFunc(e Export, depth int) (*visView, *FuncType) {
	if e.Ascribed && e.AscKind == ExternFunc {
		if ft, ok := v.c.localFuncType(e.AscType); ok {
			return v, ft
		}
		return nil, nil
	}
	return v.funcAt(e.Index, depth)
}

// visCheck is one judgement against one state of a name set: the set, and what each type index read in a view
// was found to be. The memo keeps a type a DAG shares from being read once per path to it, which is exponential in a
// chain whose every link names the one before it twice (TestATypeChainPastTheBudgetIsCutAndStoredShared's).
//
// NEUTER, run: V5's first draft had no memo, and that test's load ran until the package's 10-minute timeout.
type visCheck struct {
	set  map[string]bool
	memo map[visKey]bool
}

type visKey struct {
	v   *visView
	ord uint32
}

// check is a judgement against the names an import (imp) or an export may use, as they stand.
func (s *visSets) check(imp bool) *visCheck {
	set := s.exp
	if imp {
		set = s.imp
	}
	return &visCheck{set: set, memo: map[visKey]bool{}}
}

// isNamed reports whether a naming identity is in the check's set, an unknown one counting as named.
func (ck *visCheck) isNamed(n string) bool { return n == "" || ck.set[n] }

// nameableKind reports whether a value type of kind k must be named where an import or export uses it (Text.md:
// `record`, `variant`, `enum` and `flags`; a resource is named through the handle that names it).
func nameableKind(k ValKind) bool {
	return k == VRecord || k == VVariant || k == VEnum || k == VFlags
}

// everyPart reports whether f holds for every value type vt directly contains.
func everyPart(vt ValType, f func(ValType) bool) bool {
	for _, e := range []*ValType{vt.Elem, vt.Ok, vt.Err} {
		if e != nil && !f(*e) {
			return false
		}
	}
	for _, fl := range vt.Fields {
		if !f(fl.Type) {
			return false
		}
	}
	for _, cs := range vt.Cases {
		if cs.Type != nil && !f(*cs.Type) {
			return false
		}
	}
	for _, e := range vt.Elems {
		if !f(e) {
			return false
		}
	}
	return true
}

// funcNamed reports whether every parameter and the result of a function type, read in this view, is named in set.
func (v *visView) funcNamed(ft *FuncType, ck *visCheck, depth int) bool {
	for _, p := range ft.Params {
		if !v.valNamed(p.Type, ck, depth+1) {
			return false
		}
	}
	return ft.Result == nil || v.valNamed(*ft.Result, ck, depth+1)
}

// valNamed reports whether a value type, read in this view, uses only named types: a nameable type by a named index,
// a handle of a named resource, and any other type by its parts.
func (v *visView) valNamed(vt ValType, ck *visCheck, depth int) bool {
	if depth > maxTypeChase {
		return true
	}
	switch vt.Kind {
	case VRef:
		key := visKey{v: v, ord: vt.Ref}
		if r, ok := ck.memo[key]; ok {
			return r
		}
		r := v.refNamed(vt.Ref, ck, depth)
		ck.memo[key] = r
		return r
	case VOwn, VBorrow:
		return ck.isNamed(v.nid(vt.Ref, depth+1))
	default:
		return v.partsNamed(vt, ck, depth+1)
	}
}

// refNamed reports whether the type at ord, read in this view, is named where it must be, or has named parts where
// it need not be.
func (v *visView) refNamed(ord uint32, ck *visCheck, depth int) bool {
	vd, ok := v.typeDefAt(ord, depth+1)
	if !ok {
		return true
	}
	if vd.td.Kind == TDVal && nameableKind(vd.td.Val.Kind) {
		return ck.isNamed(v.nid(ord, depth+1))
	}
	if vd.td.Kind != TDVal || vd.opaque || vd.raw == nil {
		return true
	}
	return vd.v.partsNamed(*vd.raw, ck, depth+1)
}

// partsNamed reports whether a value type's parts, read in this view, are named: a handle's resource, or each type
// it contains.
func (v *visView) partsNamed(vt ValType, ck *visCheck, depth int) bool {
	if vt.Kind == VOwn || vt.Kind == VBorrow {
		return v.valNamed(vt, ck, depth)
	}
	return everyPart(vt, func(p ValType) bool { return v.valNamed(p, ck, depth+1) })
}

// typeContentsNamed reports whether the type at ord can be imported or exported: what it contains is named, though
// the type itself need not be, since the import or export names it.
func (v *visView) typeContentsNamed(ord uint32, ck *visCheck, depth int) bool {
	vd, ok := v.typeDefAt(ord, depth+1)
	if !ok {
		return true
	}
	switch vd.td.Kind {
	case TDInstance:
		return vd.td.Inst == nil || !vd.td.Inst.hidden
	case TDVal:
		return vd.opaque || vd.raw == nil || vd.v.partsNamed(*vd.raw, ck, depth+1)
	case TDFunc:
		return vd.opaque || vd.td.Func == nil || vd.v.funcNamed(vd.td.Func, ck, depth+1)
	default:
		return true
	}
}

// localVis is an instance type's local type space as external visibility reads it, beside the resolved space the
// decoder builds: each index's decoded value type, whether it is named (an export declaration's, or an alias's, whose
// target this reader does not judge), and whether its parts are unread (an alias's). The instance type is hidden
// where an export declaration uses an unnamed type (InstanceType.hidden).
type localVis struct {
	raw    []ValType
	named  []bool
	opaque []bool
	// parts is each index's parts read once, 1 named and 2 not, so a shared type is not read per path to it (visCheck's
	// reason). An index's answer never changes, since an index's parts name only indices before it.
	parts []int8
	// byExport marks an index a component type's export declaration introduced, and forImport that the declaration
	// being judged is an import (#1667). **An export's name is visible to the exports after it, never to an import**
	// (external-visibility.wast: "within a component type, an import may not reference a preceding export's
	// resource"), so an import reads such an index as unnamed. The parts cache is the exports' reading, and an
	// import's reading does not use it.
	byExport  []bool
	forImport bool
}

func (lv *localVis) add(raw ValType, named, opaque bool) {
	lv.raw = append(lv.raw, raw)
	lv.named = append(lv.named, named)
	lv.opaque = append(lv.opaque, opaque)
	lv.parts = append(lv.parts, 0)
	lv.byExport = append(lv.byExport, false)
}

// isNamed reports whether index i is named for the declaration being judged.
func (lv *localVis) isNamed(i int) bool {
	return lv.named[i] && (!lv.forImport || !lv.byExport[i])
}

// introduce records the index a type export declaration added: named, with the parts of the index it is bound
// `eq` to, or none for `sub resource` (ref -1).
func (lv *localVis) introduce(ref int) {
	if ref < 0 || ref >= len(lv.raw) {
		lv.add(ValType{}, true, ref >= 0)
		return
	}
	lv.add(lv.raw[ref], true, lv.opaque[ref])
}

// declNamed reports whether an export declaration of the given sort, naming local type ref, uses only named types.
func (lv *localVis) declNamed(sort Sort, ref int, local []TypeDef) bool {
	if ref < 0 || ref >= len(lv.raw) || ref >= len(local) || lv.opaque[ref] {
		return true
	}
	td := local[ref]
	switch sort {
	case SortFunc:
		return td.Kind != TDFunc || td.Func == nil || lv.funcNamed(td.Func, local)
	case SortType:
		switch td.Kind {
		case TDVal:
			return lv.partsNamed(lv.raw[ref], local, 0)
		case TDFunc:
			return td.Func == nil || lv.funcNamed(td.Func, local)
		case TDInstance:
			return td.Inst == nil || !td.Inst.hidden
		default:
			return true
		}
	case SortInstance:
		return td.Kind != TDInstance || td.Inst == nil || !td.Inst.hidden
	default:
		return true
	}
}

func (lv *localVis) funcNamed(ft *FuncType, local []TypeDef) bool {
	for _, p := range ft.Params {
		if !lv.valNamed(p.Type, local, 0) {
			return false
		}
	}
	return ft.Result == nil || lv.valNamed(*ft.Result, local, 0)
}

func (lv *localVis) valNamed(vt ValType, local []TypeDef, depth int) bool {
	if depth > maxTypeChase {
		return true
	}
	switch vt.Kind {
	case VRef, VOwn, VBorrow:
		i := int(vt.Ref)
		if i >= len(lv.raw) || i >= len(local) || lv.isNamed(i) || lv.opaque[i] {
			return true
		}
		if vt.Kind != VRef || local[i].Kind == TDVal && nameableKind(local[i].Val.Kind) {
			return false
		}
		if local[i].Kind != TDVal {
			return true
		}
		if lv.forImport {
			return lv.partsNamed(lv.raw[i], local, depth+1)
		}
		if lv.parts[i] == 0 {
			lv.parts[i] = 2
			if lv.partsNamed(lv.raw[i], local, depth+1) {
				lv.parts[i] = 1
			}
		}
		return lv.parts[i] == 1
	default:
		return lv.partsNamed(vt, local, depth+1)
	}
}

func (lv *localVis) partsNamed(vt ValType, local []TypeDef, depth int) bool {
	if vt.Kind == VOwn || vt.Kind == VBorrow {
		return lv.valNamed(vt, local, depth)
	}
	return everyPart(vt, func(p ValType) bool { return lv.valNamed(p, local, depth+1) })
}
