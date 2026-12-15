// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"slices"
	"strings"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
)

// The canonical-definition rules (ADR 0177's V6), from CanonicalABI.md's canonopt, `canon lift` and `canon lower`
// validation at fcdecfa3 and the abi.wast and validate-task-return.wast rows that state them. A `memory` option names
// a core memory in bounds. A lift's type is a function type, and its core function has the type flatten_functype
// gives it, as a `post-return` takes its flattened results. A list or string crossing the boundary, or more flat
// values than the core signature carries, requires the `memory` and `realloc` it is copied with. `task.return`'s
// result holds no `borrow`.
//
// The option rules that need no index space stay checkCanonOpts', which the loader runs over the decoded canons.
// These need the definitions before each canon, so they are judged here, in definition order. A function whose type the reader does not resolve is not judged
// (ADR 0177 rule 6): a lower of an aliased function, and a type reached through an alias or an import bound `eq`.

// checkCanons judges every canonical definition against the definitions before it.
//
// NEUTER, run: return nil here, and the lane's abi rows 4 to 267 and validate-task-return rows 3 and 8 fail.
func (c *Component) checkCanons() error {
	var count spaceCounts
	for _, d := range c.Defs {
		if d.Section == SectionCanon && d.Item < len(c.Canons) {
			if err := c.checkCanon(c.Canons[d.Item], count); err != nil {
				return err
			}
		}
		count[d.Space]++
	}
	return nil
}

func (c *Component) checkCanon(cn Canon, count spaceCounts) error {
	// NEUTER, run: skip this check, and the lane's abi row 38 fails.
	if m := cn.Opts.Memory; m != nil && *m >= count[SpaceCoreMemory] {
		return invalidf("memory index out of bounds: canonical option `memory` names %d, where %d core memories are defined",
			*m, count[SpaceCoreMemory])
	}
	switch cn.Kind {
	case CanonLift:
		return c.checkLift(cn)
	case CanonLower:
		return c.checkLower(cn)
	case CanonAsyncBuiltin:
		// **`task.return`'s result holds no `borrow`**: CanonicalABI.md's `canon task.return` validation, *"`$t`
		// must not transitively contain `borrow`"*, as a function type's result may not.
		//
		// NEUTER, run: skip this check, and the lane's validate-task-return rows 3 and 8 fail.
		if cn.AsyncOp == 0x09 && cn.Result != nil && containsBorrow(*cn.Result, c.sectionTypeAt(), 0) {
			return invalidf("`task.return` result cannot contain a `borrow` type")
		}
	default:
	}
	return nil
}

// checkLift judges a `canon lift`: its type, the options its parameters and result require, and, for a sync lift,
// its core function's and its `post-return`'s types against flatten_functype.
func (c *Component) checkLift(cn Canon) error {
	// NEUTER, run: skip this check, and the lane's abi row 267 fails.
	k, ok := resolvedKind(c.typeOrdinal(cn.TypeIdx, 0))
	if !ok {
		return nil
	}
	if k != TDFunc {
		return invalidf("type index %d is not a function type", cn.TypeIdx)
	}
	ft, ok := c.localFuncType(cn.TypeIdx)
	if !ok {
		return nil
	}
	// A count of flat values does not depend on the pointer's type, so the options are judged where it is not read.
	ptr, known := c.ptrType(cn.Opts)
	params, results, ok := c.flatFunc(ft, ptr)
	if !ok {
		return nil
	}
	o := cn.Opts
	// lift(param) for each parameter requires `realloc`, and lower(result) requires `memory`, where the type holds a
	// list or a string; more flat parameters than the core signature carries are lowered into memory realloc
	// allocates, and more flat results than it returns are stored in memory.
	var mem, realloc bool
	for _, p := range ft.Params {
		if c.holdsListOrString(p.Type, 0) {
			mem, realloc = true, true
		}
	}
	if ft.Result != nil && c.holdsListOrString(*ft.Result, 0) {
		mem = true
	}
	maxResults := maxFlatResults
	if o.Async {
		maxResults = maxFlatParams
	}
	if len(params) > maxFlatParams {
		mem, realloc = true, true
	}
	if len(results) > maxResults {
		mem = true
	}
	if err := requireOpts(o, mem, realloc); err != nil {
		return err
	}
	if o.Async || !known {
		// An async lift's core signature is flatten_functype's async form, which this pass does not judge.
		return nil
	}
	wantParams, wantResults := spilled(params, maxFlatParams, ptr), spilled(results, maxFlatResults, ptr)
	if core := c.coreFuncSigAt(cn.FuncIdx, 0); core != nil {
		// NEUTER, run: skip both checks, and the lane's abi rows 250 and 257 fail.
		if !sameFlat(wantParams, core.Params) {
			return invalidf("lowered parameter types `%s` do not match parameter types `%s`", flatNames(wantParams),
				coreNames(core.Params))
		}
		if !sameFlat(wantResults, core.Results) {
			return invalidf("lowered result types `%s` do not match result types `%s`", flatNames(wantResults),
				coreNames(core.Results))
		}
	}
	// NEUTER, run: skip this check, and the lane's abi row 214 fails.
	if pr := o.PostReturn; pr != nil {
		if sig := c.coreFuncSigAt(*pr, 0); sig != nil && (!sameFlat(wantResults, sig.Params) || len(sig.Results) != 0) {
			return invalidf("canonical option `post-return` uses a core function with an incorrect signature")
		}
	}
	return nil
}

// checkLower judges the options a `canon lower` requires: lower(param) requires `memory` and lift(result) requires
// `realloc` where the type holds a list or a string, and more flat values than the core signature carries pass
// through memory.
func (c *Component) checkLower(cn Canon) error {
	ft, ok := c.funcTypeAt(cn.FuncIdx)
	if !ok {
		return nil
	}
	// The pointer's type does not change a count of flat values, which is all a lower's rules read.
	params, results, ok := c.flatFunc(ft, "i32")
	if !ok {
		return nil
	}
	var mem, realloc bool
	for _, p := range ft.Params {
		if c.holdsListOrString(p.Type, 0) {
			mem = true
		}
	}
	if ft.Result != nil && c.holdsListOrString(*ft.Result, 0) {
		mem, realloc = true, true
	}
	maxParams, maxResults := maxFlatParams, maxFlatResults
	if cn.Opts.Async {
		maxParams, maxResults = maxFlatAsyncParams, 0
	}
	if len(params) > maxParams || len(results) > maxResults {
		mem = true
	}
	return requireOpts(cn.Opts, mem, realloc)
}

// requireOpts reports the first option required and absent, `memory` before `realloc`, since `realloc` requires
// `memory` too.
//
// NEUTER, run: return nil here, and the lane's abi rows 4, 48, 55, 62, 72, 83 and 98 fail.
func requireOpts(o CanonOpts, mem, realloc bool) error {
	if mem && o.Memory == nil {
		return invalidf("canonical option `memory` is required")
	}
	if realloc && o.Realloc == nil {
		return invalidf("canonical option `realloc` is required")
	}
	return nil
}

// spilled is a flat list as flatten_functype passes it: a pointer in its place where it has more than limit.
func spilled(flat []string, limit int, ptr string) []string {
	if len(flat) > limit {
		return []string{ptr}
	}
	return flat
}

// ptrType is the core type of a pointer into a canonical definition's `memory` (def:MemInst.ptr_type): `i64` for a 64-bit
// memory. It reports false, with `i32`, where the memory's type is not read, a memory imported or out of an instance
// the component does not define the module of, so the signature is not judged (ADR 0177 rule 6). With no `memory`,
// a pointer is never passed, since a type that would pass one requires the option.
//
// NEUTER, run: return `i32` for a 64-bit memory, and both cases of TestALiftOverA64BitMemoryTakesI64Pointers fail.
// The lane's transcode-memory64.wast:121 is rejected then too, which its board shows only as a refused row moving
// to nyi-fail, since upstream's nyi.txt excludes the file.
func (c *Component) ptrType(o CanonOpts) (string, bool) {
	if o.Memory == nil {
		return "i32", true
	}
	m := c.coreExportAt(SpaceCoreMemory, CoreSortMemory, *o.Memory, 0)
	switch {
	case m == nil || m.Kind != bin.ExternMemory:
		return "i32", false
	case m.Lim.Is64:
		return "i64", true
	default:
		return "i32", true
	}
}

// flatFunc is a function type's flattened parameters and result, pointers typed ptr, and false where a type in it
// is not read.
func (c *Component) flatFunc(ft *FuncType, ptr string) (params, results []string, ok bool) {
	for _, p := range ft.Params {
		f, ok := c.flatten(p.Type, ptr, 0)
		if !ok {
			return nil, nil, false
		}
		params = append(params, f...)
	}
	if ft.Result != nil {
		f, ok := c.flatten(*ft.Result, ptr, 0)
		if !ok {
			return nil, nil, false
		}
		results = f
	}
	return params, results, true
}

// flatten is a value type's core flat types (def:flatten_type), pointers typed ptr and a type index followed through
// this component's type section, and false where a type is not read.
func (c *Component) flatten(vt ValType, ptr string, depth int) ([]string, bool) {
	if depth > maxTypeChase {
		return nil, false
	}
	switch vt.Kind {
	case VRef:
		r, ok := c.derefVal(vt)
		if !ok {
			return nil, false
		}
		return c.flatten(r, ptr, depth+1)
	case VBool, VU8, VS8, VU16, VS16, VU32, VS32, VChar, VFlags, VEnum, VOwn, VBorrow, VErrorContext, VStream,
		VFuture:
		return []string{"i32"}, true
	case VU64, VS64:
		return []string{"i64"}, true
	case VF32:
		return []string{"f32"}, true
	case VF64:
		return []string{"f64"}, true
	case VString, VList:
		return []string{ptr, ptr}, true
	case VRecord:
		var flat []string
		for _, f := range vt.Fields {
			ff, ok := c.flatten(f.Type, ptr, depth+1)
			if !ok {
				return nil, false
			}
			flat = append(flat, ff...)
		}
		return flat, true
	case VTuple:
		var flat []string
		for _, e := range vt.Elems {
			ff, ok := c.flatten(e, ptr, depth+1)
			if !ok {
				return nil, false
			}
			flat = append(flat, ff...)
		}
		return flat, true
	case VVariant:
		cases := make([]*ValType, len(vt.Cases))
		for i := range vt.Cases {
			cases[i] = vt.Cases[i].Type
		}
		return c.flattenCases(cases, ptr, depth)
	case VOption:
		return c.flattenCases([]*ValType{nil, vt.Elem}, ptr, depth)
	case VResult:
		return c.flattenCases([]*ValType{vt.Ok, vt.Err}, ptr, depth)
	default:
		return nil, false
	}
}

// flattenCases is a variant's flat types: its discriminant, then each position's join over the cases' payloads
// (def:flatten_variant).
func (c *Component) flattenCases(cases []*ValType, ptr string, depth int) ([]string, bool) {
	var flat []string
	for _, t := range cases {
		if t == nil {
			continue
		}
		ff, ok := c.flatten(*t, ptr, depth+1)
		if !ok {
			return nil, false
		}
		for i, f := range ff {
			if i < len(flat) {
				flat[i] = joinFlat(flat[i], f)
			} else {
				flat = append(flat, f)
			}
		}
	}
	return append([]string{"i32"}, flat...), true
}

// joinFlat is two flat types' join (def:join).
func joinFlat(a, b string) string {
	switch {
	case a == b:
		return a
	case a == "i32" && b == "f32", a == "f32" && b == "i32":
		return "i32"
	default:
		return "i64"
	}
}

// holdsListOrString reports whether a value type holds a list or a string, which copying needs memory for.
func (c *Component) holdsListOrString(vt ValType, depth int) bool {
	if depth > maxTypeChase {
		return false
	}
	switch vt.Kind {
	case VString, VList:
		return true
	case VRef:
		r, ok := c.derefVal(vt)
		return ok && c.holdsListOrString(r, depth+1)
	default:
		return !everyPart(vt, func(p ValType) bool { return !c.holdsListOrString(p, depth+1) })
	}
}

// isChar reports whether a value type is `char`, directly or through a type index.
func isChar(vt ValType, at typeAt) bool {
	if vt.Kind == VRef && at != nil {
		td, ok := at(vt.Ref)
		return ok && td.Kind == TDVal && td.Val.Kind == VChar
	}
	return vt.Kind == VChar
}

// coreValWord is a core value type's flat type name, as flatten_type spells it.
func coreValWord(b byte) string {
	switch b {
	case 0x7F:
		return "i32"
	case 0x7E:
		return "i64"
	case 0x7D:
		return "f32"
	case 0x7C:
		return "f64"
	default:
		return ""
	}
}

// sameFlat reports whether a core signature's value types are the flat types want.
func sameFlat(want []string, core []byte) bool {
	got := make([]string, len(core))
	for i, b := range core {
		got[i] = coreValWord(b)
	}
	return slices.Equal(want, got)
}

// flatNames and coreNames print a flat list as wasmparser does, `[I32, I64]`.
func flatNames(flat []string) string {
	return "[" + strings.ToUpper(strings.Join(flat, ", ")) + "]"
}

func coreNames(core []byte) string {
	words := make([]string, len(core))
	for i, b := range core {
		words[i] = coreValWord(b)
	}
	return flatNames(words)
}
