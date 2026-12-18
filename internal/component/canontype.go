// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/component/canon"
)

// The bridge from a decoded component value type to the codec's (#903).
//
// # Why this did not exist, and why it has to now
//
// Every `canon.Type` in the engine today is **hand-built by a WASI impl that knows its own signature
// statically** — `canon.TupleType(canon.Type{Kind: canon.KindString}, …)` in `host.go`, written out
// because that one function's type is a constant. That works for a fixed set of imports and not at all
// for an export call, which is driven by whatever signature the component *declared*. So a general
// value-carrying call needs the decoded `ValType` translated into `canon.Type`, which is this file.
//
// # The refusal is by name, and it is the engine's limit rather than the type's
//
// A kind the codec does not model refuses **naming the kind**, at the call, which is where the value
// would move (ADR 0084). It is not a malformedness: the component is well-formed and the type is
// well-formed WIT: what is missing is this engine's implementation of it. Grave #301 settled that
// distinction for the loader — reporting a well-formed-but-unimplemented thing as malformed
// re-manufactures at one boundary the malformedness the decoder declined to manufacture at another — and
// the same reading applies here.
//
// # Input must be RESOLVED
//
// `canonTypeOf` refuses `VRef` by name rather than following it, because following a type index requires
// the index space the reference belongs to and a `ValType` does not carry which one it is (see `typeAt`).
// Resolution is the caller's, done once at bind: `liftSignature` and `lowerSignature` both resolve now.
// A `VRef` arriving here is therefore a *bug in a caller*, and the refusal says so rather than quietly
// producing a type for whatever the index happened to name.

// canonTypeOf converts a resolved component value type to the codec's type.
//
// The returned error names the first kind the codec cannot carry. `canonUnmodeled` is the same walk
// without the construction, so the two cannot disagree about what is carryable.
func canonTypeOf(vt ValType) (canon.Type, error) { return canonTypeIn(vt, nil) }

// resourceRT answers a resource identity (ValType.Resource) with the RT the codec carries for it, or false
// when the identity names nothing it knows.
type resourceRT func(identity string) (int, bool)

// canonTypeIn is canonTypeOf with the resources resolved (ADR 0118): an own or borrow whose identity rt
// answers carries that RT, and every other keeps its local type index. A guest-defined resource is carried so: its
// walker resolves the index to the type (`hostResourceAt`, ADR 0188). A nil rt resolves none, which is canonTypeOf.
func canonTypeIn(vt ValType, rt resourceRT) (canon.Type, error) {
	t, k, ok := canonTypeWalk(vt, 0, rt)
	if !ok {
		return canon.Type{}, fmt.Errorf("%w: %s is not modeled by this engine's Canonical ABI",
			ErrUnsupportedForm, valKindName(k))
	}
	return t, nil
}

// canonUnmodeled reports the first value kind in vt that the codec cannot carry.
//
// **It is the same walk as [canonTypeOf] and deliberately not a second predicate.** `callvalues.go`
// already records why for the refusal it reuses: *"two refusals for one condition drift apart, and the
// one nobody reads becomes the one that is wrong."* A predicate that answers "can this be carried?"
// beside a converter that answers "carry it" is exactly that pair, so there is one walk and this is a
// projection of it.
func canonUnmodeled(vt ValType) (ValKind, bool) {
	_, k, ok := canonTypeWalk(vt, 0, nil)
	return k, !ok
}

// The structural renderer that used to live here is now `canon.Type.String()`.
//
// It was written here, one layer above the type it renders, because the #924 review needed it for the
// parameter refusal and this was where that refusal was built. That was the wrong home: the public
// boundary needs the same rendering for `ComponentType.String()`, and `canon.List`'s own element refusal
// needed it too and did not have it — it printed `.Kind` on both sides, so a mismatched element type was
// reported as "element 0 is list, want list". Two more consumers, each of which would otherwise grow its
// own version of a function whose entire purpose is that there be one of it.
//
// Moving it also makes `%s` on a `canon.Type` correct by default, which is the form of the repair that
// does not depend on the next author knowing the lesson.

// canonSigUnmodeled reports the first value kind anywhere in a function signature that the codec cannot
// carry — [canonUnmodeled] over the parameters and the result.
//
// It is the export-call path's refusal (`CallValuesCtx`), standing where `unmodeledInSig` stood. The
// difference between them is one kind and is recorded at the call site.
func canonSigUnmodeled(ft *FuncType) (ValKind, bool) {
	if ft == nil {
		return 0, false
	}
	for _, p := range ft.Params {
		if k, bad := canonUnmodeled(p.Type); bad {
			return k, true
		}
	}
	if ft.Result != nil {
		return canonUnmodeled(*ft.Result)
	}
	return 0, false
}

// canonTypeWalk is the one walk. It returns the codec type, and on failure the kind that defeated it.
//
// The depth bound is belt-and-braces behind `resolveVal`'s cycle guard: a resolved type is acyclic by
// construction (a cycle resolves to VUnresolvedAlias, refused below), so this bound is reached only by a
// type built directly in a test or by a resolver bug, and 32 is `unmodeledValKind`'s existing figure
// rather than a new one to justify.
//
// rt resolves an own's or borrow's identity to its RT (canonTypeIn); nil keeps the local index.
func canonTypeWalk(vt ValType, depth int, rt resourceRT) (canon.Type, ValKind, bool) {
	if depth > 32 {
		return canon.Type{}, vt.Kind, false
	}
	switch vt.Kind {
	case VBool:
		return canon.Type{Kind: canon.KindBool}, 0, true
	case VU8:
		return canon.Type{Kind: canon.KindU8}, 0, true
	case VU16:
		return canon.Type{Kind: canon.KindU16}, 0, true
	case VU32:
		return canon.Type{Kind: canon.KindU32}, 0, true
	case VU64:
		return canon.Type{Kind: canon.KindU64}, 0, true
	case VS8:
		return canon.Type{Kind: canon.KindS8}, 0, true
	case VS16:
		return canon.Type{Kind: canon.KindS16}, 0, true
	case VS32:
		return canon.Type{Kind: canon.KindS32}, 0, true
	case VS64:
		return canon.Type{Kind: canon.KindS64}, 0, true
	case VF32:
		return canon.Type{Kind: canon.KindF32}, 0, true
	case VF64:
		return canon.Type{Kind: canon.KindF64}, 0, true
	case VChar:
		return canon.Type{Kind: canon.KindChar}, 0, true
	case VString:
		return canon.Type{Kind: canon.KindString}, 0, true

	case VList:
		// A list with no element type is malformed rather than unmodeled, and is refused as its own kind
		// rather than dereferenced — the decoder should never produce one, which is why this is a guard and
		// not a case the error text explains.
		if vt.Elem == nil {
			return canon.Type{}, VList, false
		}
		e, k, ok := canonTypeWalk(*vt.Elem, depth+1, rt)
		if !ok {
			return canon.Type{}, k, false
		}
		return canon.Type{Kind: canon.KindList, Elem: &e}, 0, true

	case VTuple:
		// **An empty tuple is refused here, and this is the layer that has to do it.**
		//
		// The model gives an empty tuple no size: `elem_size` despecializes (definitions.py:elem_size:"match despecialize(t):") so
		// `tuple<>` becomes `RecordType([])`, which fails `assert(s > 0)` at def:elem_size_record:"assert(s > 0)". Asked of the
		// pinned model directly rather than inferred — `elem_size(TupleType([]))` raises
		// `AssertionError`. So there is no layout for this engine to match, and the codec panics rather
		// than inventing one.
		//
		// **Nothing upstream rejects it.** Searched: the tuple decoder reads a count and loops with no
		// `n > 0` check (`types.go`'s `valType`, the 0x6f arm), the record decoder goes through
		// `namedValVec` which does the same, and no emptiness check exists anywhere in
		// `internal/component` or `internal/validate`. So a component declaring `tuple<>` decodes fine
		// and this is the first place that can decline it with an error rather than a panic.
		//
		// It costs nothing real: no in-tree caller builds a zero-field tuple (`canon.TupleType()` with
		// no arguments appears nowhere), and `get-environment`'s `list<tuple<string, string>>` has a
		// **two**-field element, so the empty `list<tuple>` that this arm was written to support is
		// untouched — what was empty there is the list, not the tuple.
		if len(vt.Elems) == 0 {
			return canon.Type{}, VTuple, false
		}
		fields := make([]canon.Type, len(vt.Elems))
		for i, e := range vt.Elems {
			ft, k, ok := canonTypeWalk(e, depth+1, rt)
			if !ok {
				return canon.Type{}, k, false
			}
			fields[i] = ft
		}
		// `canon.TupleType` **despecializes** to a record with fields labelled "0", "1", … exactly as
		// definitions.py:despecialize:"case TupleType(ts) : return RecordType([ FieldType(str(i)," does, so the codec has one field-carrying arm rather than two. The
		// `VTuple`/`VRecord` distinction survives here, in the decoded type, which is where WIT's view
		// belongs; the ABI's view does not have it.
		return canon.TupleType(fields...), 0, true

	case VRecord:
		// Modeled as of #904 — `record` is the codec's base field-carrying form and `tuple`
		// despecializes to it, so this arm and the one above build the same thing.
		//
		// An empty field set is refused for `VTuple`'s reason, which is the model's: no size exists for
		// it. The labels come through unchanged, because they are part of the type — `record{x: u32}`
		// and `record{y: u32}` have an identical layout and are different types, since a value's fields
		// are matched to the declaration by name (def:store_record:"store(cx, v[f.label], f.t, ptr)").
		if len(vt.Fields) == 0 {
			return canon.Type{}, VRecord, false
		}
		fields := make([]canon.Field, len(vt.Fields))
		for i, f := range vt.Fields {
			ft, k, ok := canonTypeWalk(f.Type, depth+1, rt)
			if !ok {
				return canon.Type{}, k, false
			}
			fields[i] = canon.Field{Name: f.Name, Type: ft}
		}
		return canon.RecordType(fields...), 0, true

	case VVariant:
		cases := make([]canon.Case, len(vt.Cases))
		for i, c := range vt.Cases {
			cases[i] = canon.Case{Name: c.Name}
			if c.Type == nil {
				continue
			}
			ct, k, ok := canonTypeWalk(*c.Type, depth+1, rt)
			if !ok {
				return canon.Type{}, k, false
			}
			cases[i].Type = &ct
		}
		return canon.VariantType(cases...), 0, true

	case VResult:
		// The model despecializes `result` to a two-case variant named "ok"/"error" (definitions.py:despecialize),
		// and `canon.ResultType` is that despecialization. Built through it rather than by hand so the case
		// names come from one place.
		var okT, errT *canon.Type
		if vt.Ok != nil {
			t, k, ok := canonTypeWalk(*vt.Ok, depth+1, rt)
			if !ok {
				return canon.Type{}, k, false
			}
			okT = &t
		}
		if vt.Err != nil {
			t, k, ok := canonTypeWalk(*vt.Err, depth+1, rt)
			if !ok {
				return canon.Type{}, k, false
			}
			errT = &t
		}
		return canon.ResultType(okT, errT), 0, true

	case VOwn, VBorrow:
		// **The RT is the resource's when its identity resolves** (#1252, ADR 0118), so a guest signature's
		// `borrow<output-stream>` carries the host's output-stream RT, the number its table entries hold.
		// It was the local type index for every handle, which named nothing a table holds. A guest-defined
		// resource has no identity and keeps the index, which its walker resolves (ADR 0188). NEUTER THIS resolution, and
		// TestAGuestHandleCarriesItsHostResourcesIdentity reads the local index 0 for the RT.
		id := int(vt.Ref)
		if rt != nil && vt.Resource != "" {
			if n, ok := rt(vt.Resource); ok {
				id = n
			}
		}
		if vt.Kind == VOwn {
			return canon.OwnType(id), 0, true
		}
		return canon.BorrowType(id), 0, true

	case VFlags:
		// Modeled as of ADR 0116. Through the codec's constructor, so a label set the model has no layout
		// for — empty, past 32, or duplicated — is refused here by name, by the same rule that would
		// refuse it in the codec, rather than reaching `size` with no answer.
		ft, err := canon.FlagsType(vt.Labels...)
		if err != nil {
			return canon.Type{}, VFlags, false
		}
		return ft, 0, true
	case VEnum:
		// Modeled as of ADR 0116; the codec despecializes it to a variant of payload-free cases.
		et, err := canon.EnumType(vt.Labels...)
		if err != nil {
			return canon.Type{}, VEnum, false
		}
		return et, 0, true
	case VOption:
		// Modeled as of ADR 0116; the codec despecializes it to `variant { none, some(T) }`. A nil
		// element is malformed, refused as the list arm refuses one.
		if vt.Elem == nil {
			return canon.Type{}, VOption, false
		}
		e, k, ok := canonTypeWalk(*vt.Elem, depth+1, rt)
		if !ok {
			return canon.Type{}, k, false
		}
		return canon.OptionType(e), 0, true

	default:
		// VErrorContext, VUnresolvedAlias — not modeled by the codec. (VRecord moved out of this list
		// when #904 gave the codec its base field-carrying arm; VFlags, VEnum and VOption with ADR 0116.)
		//
		// **VStream and VFuture are refused here even though `canon.KindStream`/`KindFuture` exist**, and
		// that is not an inconsistency: those two are minted by the async lower/lift wrapper into the
		// per-instance handle table, which the codec cannot reach, and `canon`'s own doc says they must
		// never reach the codec's Kind switches. A type the codec would panic on is not a type this bridge
		// may hand it.
		//
		// **VRef is refused for a different reason than the rest** — see the file header. It is unmodeled
		// here not because the codec lacks the kind but because this function cannot know which index space
		// the reference belongs to, and resolving against the wrong one yields a different type that exists.
		return canon.Type{}, vt.Kind, false
	}
}
