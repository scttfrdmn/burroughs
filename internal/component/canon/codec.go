// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package canon

import (
	"fmt"
	"math"
	"strings"
	"unicode/utf8"
)

// ptrSize is the pointer width of an i32-memory component — the only memory kind this slice models.
const ptrSize = 4

// alignTo rounds ptr up to a multiple of a, matching the reference model's align_to.
func alignTo(ptr, a int) int { return (ptr + a - 1) / a * a }

// despecialize is the model's `despecialize` for the two kinds this codec keeps as kinds (ADR 0116): an
// enum becomes the variant of its labels with no payloads, and an option becomes `variant { none, some(T)
// }` (def:despecialize). Every other type is returned unchanged; `tuple` and `result` were despecialized by
// their constructors already.
//
// It is called where the model calls it, at the entry to each layout rule and each store and load, so an
// enum or an option never reaches a layout arm as itself and the variant arms are the only ones carrying
// them. That is what the variant and result fixtures verifying the framing buys here.
func despecialize(t Type) Type {
	switch t.Kind {
	case KindEnum:
		cases := make([]Case, len(t.Labels))
		for i, l := range t.Labels {
			cases[i] = Case{Name: l}
		}
		return VariantType(cases...)
	case KindOption:
		return VariantType(Case{Name: "none"}, Case{Name: "some", Type: t.Elem})
	default:
		return t
	}
}

// despecializeValue gives an enum or option value its despecialized variant type. The payload fields are
// already the variant's, case index in u and the `some` payload in payload, so only the type changes.
func despecializeValue(v Value) Value {
	if v.Type.Kind == KindEnum || v.Type.Kind == KindOption {
		return Value{Type: despecialize(v.Type), u: v.u, payload: v.payload}
	}
	return v
}

// respecialize is despecializeValue's inverse on the lifting side: a variant read back at an enum's or an
// option's despecialized type is given the declared type again, so a lifted value is the kind its caller
// asked for rather than an anonymous variant. A non-variant passes through, which is every other kind.
func respecialize(t Type, v Value) Value {
	if (t.Kind == KindEnum || t.Kind == KindOption) && v.Type.Kind == KindVariant {
		return Value{Type: t, u: v.u, payload: v.payload}
	}
	return v
}

// flagsSize is a flags type's width in bytes, which is also its alignment (definitions.py:elem_size_flags,
// def:alignment_flags): one byte up to 8 labels, two up to 16, and four up to the model's 32. It panics
// past that, for [sizeRecord]'s reason: the model asserts the bound and has no answer, and every layer
// that can return an error refuses first ([FlagsType], and [flagsLayout] in each store and load).
func flagsSize(n int) int {
	switch {
	case n <= 0 || n > MaxFlagsLabels:
		panic(fmt.Sprintf("canon: size: a flags type of %d labels has no layout in the Canonical ABI "+
			"(definitions.py asserts 0 < n <= 32); it must be refused before any layout is computed", n))
	case n <= 8:
		return 1
	case n <= 16:
		return 2
	default:
		return 4
	}
}

// flagsLayout is flagsSize behind an error, for the store and load paths, which can refuse a hand-built
// flags type rather than reach the panic.
func flagsLayout(t Type) (int, error) {
	if n := len(t.Labels); n == 0 || n > MaxFlagsLabels {
		return 0, fmt.Errorf("canon: a flags type of %d labels has no layout in the Canonical ABI (it "+
			"lays out 1 to %d)", n, MaxFlagsLabels)
	}
	return flagsSize(len(t.Labels)), nil
}

// alignment is the byte alignment of a type in linear memory (CanonicalABI.md `alignment`).
func alignment(t Type) int {
	t = despecialize(t)
	switch t.Kind {
	case KindBool, KindU8, KindS8:
		return 1
	case KindU16, KindS16:
		return 2
	case KindU32, KindS32, KindF32, KindChar, KindString, KindList, KindOwn, KindBorrow:
		return 4
	case KindU64, KindS64, KindF64:
		return 8
	case KindVariant:
		return alignmentVariant(t.Cases)
	case KindRecord:
		return alignmentRecord(t.Fields)
	case KindFlags:
		return flagsSize(len(t.Labels))
	default:
		panic(fmt.Sprintf("canon: alignment: unmodeled kind %s", t.Kind))
	}
}

// alignmentRecord is a record's alignment: the max of its fields', floor 1 (`alignment_record`,
// definitions.py:alignment_record).
//
// **An empty field set gives 1 here, and that matches the model** — the loop does not run and `a` stays
// 1, exactly as the model's does. Unlike `elem_size_record`, there is no assertion: the model is willing
// to say what an empty record's alignment is and unwilling to say what its size is. That asymmetry is
// the model's, recorded rather than smoothed over, and it is why only [sizeRecord] refuses.
func alignmentRecord(fields []Field) int {
	a := 1
	for i := range fields {
		if fa := alignment(fields[i].Type); fa > a {
			a = fa
		}
	}
	return a
}

// sizeTuple is a tuple's size: each field placed at its aligned offset, the whole aligned to the tuple's
// alignment (CanonicalABI.md `record`/`tuple` layout).
// sizeRecord is a record's in-memory size (`elem_size_record`, definitions.py:elem_size_record).
//
// # Padding happens TWICE, and only one of them is obvious
//
//   - **Per field**: each field starts at `align_to(s, alignment(f))`, so a `u8` followed by a `u32`
//     leaves three bytes between them (def:elem_size_record:"s = align_to(s, alignment(cx, f.t))").
//   - **Once at the end**: the total is rounded up to the record's own alignment (def:elem_size_record:"return align_to(s, alignment_record(cx, fields))"), so a `u32`
//     followed by a `u8` is five bytes of content and **eight** of size.
//
// A layout implementing only the first is correct for the first shape and wrong for the second, and the
// second is the one that matters inside a list: `size(elem)` is the stride, so a short record puts every
// element after the first at the wrong offset. Both orderings are differential cases
// (`record-pad-u8-then-u32`, `record-pad-u32-then-u8`) precisely so that asymmetry cannot be half-done.
//
// # An empty field set has NO SIZE, and is refused rather than answered
//
// The model ends this function with `assert(s > 0)` (def:elem_size_record:"assert(s > 0)"). An empty record reaches it with `s == 0`
// and **fails the assertion** — asked of the pinned model directly, `elem_size(RecordType([]))` raises
// `AssertionError`, and so does `elem_size(TupleType([]))`, since `elem_size` despecializes first
// (def:elem_size:"match despecialize(t):"). So the model does not define a layout for an empty record, and there is nothing here to
// match.
//
// This used to return **0** for an empty tuple, and that was worse than wrong in one specific way: a
// zero-size element makes `ListByteLength` return 0 for *any* count, so a list of a million empty
// records would be read as zero bytes with no error. A guard that cannot be reached is better than an
// answer the model never gave. (Chair's ruling: refuse, do not justify returning 0.)
//
// A panic rather than an error because `size` has no error return and its existing idiom for "this
// should never be asked" is exactly this — the unmodeled-kind panic three lines down. What makes the
// panic unreachable is the refusal at every layer that *can* return an error: `Record`, `StoreVia`,
// `LoadVia`, and the bridge in `internal/component`, which is the layer a component's declared type
// passes through. Nothing in the decoder or validator rejects an empty record or tuple — searched, and
// the finding is recorded at the bridge.
func sizeRecord(fields []Field) int {
	if len(fields) == 0 {
		panic("canon: size: a record with no fields has no size in the Canonical ABI " +
			"(definitions.py:elem_size_record asserts elem_size > 0); it must be refused before any layout is " +
			"computed, and reaching here means a caller skipped that refusal")
	}
	s := 0
	for i := range fields {
		s = alignTo(s, alignment(fields[i].Type))
		s += size(fields[i].Type)
	}
	return alignTo(s, alignmentRecord(fields))
}

// size is the in-memory element size of a type (CanonicalABI.md `elem_size`). A string and a
// non-length-tagged list are each a (ptr, length) pair.
func size(t Type) int {
	t = despecialize(t)
	switch t.Kind {
	case KindBool, KindU8, KindS8:
		return 1
	case KindU16, KindS16:
		return 2
	case KindU32, KindS32, KindF32, KindChar, KindOwn, KindBorrow:
		return 4
	case KindU64, KindS64, KindF64:
		return 8
	case KindString, KindList:
		return 2 * ptrSize
	case KindVariant:
		return sizeVariant(t.Cases)
	case KindRecord:
		return sizeRecord(t.Fields)
	case KindFlags:
		return flagsSize(len(t.Labels))
	default:
		panic(fmt.Sprintf("canon: size: unmodeled kind %s", t.Kind))
	}
}

// discriminantType is a variant's case-index integer type, sized to the case count (CanonicalABI.md
// discriminant_type): u8 for ≤256 cases, u16 for ≤65536, else u32.
func discriminantType(nCases int) Kind {
	switch {
	case nCases <= 1<<8:
		return KindU8
	case nCases <= 1<<16:
		return KindU16
	default:
		return KindU32
	}
}

func maxCaseAlignment(cases []Case) int {
	a := 1
	for _, c := range cases {
		if c.Type != nil {
			if ca := alignment(*c.Type); ca > a {
				a = ca
			}
		}
	}
	return a
}

func alignmentVariant(cases []Case) int {
	da := alignment(Type{Kind: discriminantType(len(cases))})
	if m := maxCaseAlignment(cases); m > da {
		return m
	}
	return da
}

func sizeVariant(cases []Case) int {
	s := size(Type{Kind: discriminantType(len(cases))})
	s = alignTo(s, maxCaseAlignment(cases))
	cs := 0
	for _, c := range cases {
		if c.Type != nil {
			if z := size(*c.Type); z > cs {
				cs = z
			}
		}
	}
	s += cs
	return alignTo(s, alignmentVariant(cases))
}

// flattenType is a type's core flat representation (CanonicalABI.md flatten_type).
func flattenType(t Type) []string {
	t = despecialize(t)
	switch t.Kind {
	case KindBool, KindU8, KindU16, KindU32, KindS8, KindS16, KindS32, KindChar:
		return []string{"i32"}
	case KindFlags:
		// One i32 for any label count the model lays out (def:flatten_type:"case FlagsType(labels) : return ['i32']"),
		// since the model caps flags at 32 labels. A rule of one i32 per 32 labels would agree up to the cap.
		return []string{"i32"}
	case KindU64, KindS64:
		return []string{"i64"}
	case KindF32:
		return []string{"f32"}
	case KindF64:
		return []string{"f64"}
	case KindString, KindList:
		return []string{"i32", "i32"}
	case KindOwn, KindBorrow:
		return []string{"i32"}
	case KindVariant:
		return flattenVariant(t.Cases)
	case KindRecord:
		// `flatten_record` is the concatenation of the fields' flat types (CanonicalABI.md
		// `flatten_record`): a record has no discriminant and no join, so unlike a variant it is a plain
		// append in field order. Field order is the layout here too, which is why the fields are walked
		// in declaration order rather than by name.
		var flat []string
		for i := range t.Fields {
			flat = append(flat, flattenType(t.Fields[i].Type)...)
		}
		return flat
	default:
		panic(fmt.Sprintf("canon: flattenType: unmodeled kind %s", t.Kind))
	}
}

// flattenVariant is the discriminant's flat type followed by the join of the cases' flat types
// (CanonicalABI.md flatten_variant / join).
func flattenVariant(cases []Case) []string {
	var flat []string
	for _, c := range cases {
		if c.Type == nil {
			continue
		}
		for i, ft := range flattenType(*c.Type) {
			if i < len(flat) {
				flat[i] = join(flat[i], ft)
			} else {
				flat = append(flat, ft)
			}
		}
	}
	return append([]string{"i32"}, flat...)
}

func join(a, b string) string {
	switch {
	case a == b:
		return a
	case a == "i32" && b == "f32", a == "f32" && b == "i32":
		return "i32"
	default:
		return "i64"
	}
}

// intBytes is the fixed width an integer/bool/char stores as; 0 for a non-scalar.
func intBytes(k Kind) int {
	switch k {
	case KindBool, KindU8, KindS8:
		return 1
	case KindU16, KindS16:
		return 2
	case KindU32, KindS32, KindChar:
		return 4
	case KindU64, KindS64:
		return 8
	default:
		return 0
	}
}

// reallocCall records one realloc — its four arguments and the returned pointer — so the differential
// can compare Burroughs' allocation sequence to the reference model's, byte-for-byte.
type reallocCall struct {
	Args [4]int `json:"args"`
	Ret  int    `json:"ret"`
}

// heap is the bump allocator the differential runs against, identical to the reference model's Heap: a
// byte slice and a rising watermark, with realloc handing out aligned regions from it. It is the test
// harness's memory, not the engine's — the engine's realloc will be the guest's `cabi_realloc` (PR C).
type heap struct {
	mem       []byte
	lastAlloc int
	calls     []reallocCall
	table     *HandleTable   // the instance's handle table (own/borrow), CanonicalABI.md's Table
	enc       StringEncoding // the context's string-encoding (#1663), utf8 unless a fixture names another
}

// StringEncoding is the model heap's encoding, so the differential drives the string arms an [EncodedHeap] chooses.
func (h *heap) StringEncoding() StringEncoding { return h.enc }

func newHeap(size int) *heap { return &heap{mem: make([]byte, size), table: NewHandleTable()} }

// Heap is the memory a value lowering allocates in and writes through: the model's `[]byte` bump heap in
// the differential, and guest linear memory in the host (ADR 0084 / #719). Extracting it lets one
// lowering — [StoreString] here, the list/record lowerings as #718 extends it — run against the
// definitions.py fixtures and against a live guest without a second implementation to drift from (ADR
// 0083's implement-once). All offsets are `int` byte positions into the heap.
type Heap interface {
	Realloc(origPtr, origSize, align, newSize int) (int, error)
	WriteBytes(ptr int, data []byte) error
	StoreInt(v uint64, ptr, nbytes int) error
}

// The model `*heap` is a [Heap]: its writes never fail (in-bounds by construction), so the error arms
// are nil — a guest heap's are where an out-of-bounds guest pointer surfaces.
func (h *heap) Realloc(origPtr, origSize, align, newSize int) (int, error) {
	return h.realloc(origPtr, origSize, align, newSize)
}

func (h *heap) WriteBytes(ptr int, data []byte) error {
	copy(h.mem[ptr:ptr+len(data)], data)
	return nil
}

func (h *heap) StoreInt(v uint64, ptr, nbytes int) error {
	h.storeInt(v, ptr, nbytes)
	return nil
}

// The model `*heap` is also a [ReadHeap]. **Its bounds check is not decoration** even though the
// differential's fixtures are in range: the check is what the string lift delegates its def:load_string_from_range:"trap_if(ptr + byte_length > len(cx.opts.memory))" trap to,
// so a heap that panicked instead would make the trap untestable against this heap — and the traps are
// tested here, where a byte slice can be set up out of range, rather than only against a live guest.
func (h *heap) ReadBytes(ptr, n int) ([]byte, error) {
	if ptr < 0 || n < 0 || ptr+n > len(h.mem) || ptr+n < 0 {
		return nil, fmt.Errorf("canon: read of %d byte(s) at %d is outside a %d-byte heap", n, ptr, len(h.mem))
	}
	return h.mem[ptr : ptr+n], nil
}

// CheckRange is the model heap's bounds-only check. It shares `ReadBytes`'s condition by calling it and
// discarding the slice — which costs nothing **here**, because this heap's `ReadBytes` returns a
// sub-slice rather than a copy. The guest heap's cannot, which is the whole reason the interface carries
// both methods.
func (h *heap) CheckRange(ptr, n int) error {
	_, err := h.ReadBytes(ptr, n)
	return err
}

// ReadHeap is the memory a value **lifting** reads through — the mirror of [Heap], which only writes.
//
// # Why this did not exist until #903
//
// Every use of this codec so far lowered: the host answers a guest through `StoreString`/`StoreVia`
// against guest memory, and the differential lowers into the model heap. **Lifting had no abstraction at
// all** — `load` and `liftFlat` are methods on the unexported `*heap` and slice `h.mem` directly, so
// guest-to-host lifting of a compound value was not implementable outside this package. `streamWrite`
// reads a guest's `list<u8>` with a raw `CanonCaller.Read` for exactly that reason, while its own comment
// claimed it lifted "through canon load over u8".
//
// It is a separate interface from [Heap] rather than three more methods on it, because the two
// capabilities have different holders: a lowering needs a realloc and is performed by whoever owns the
// allocation, while a lifting needs only to read and is performed by whoever owns the pointer. A host
// lifting a `task.return` value has no business reallocating in the guest.
type ReadHeap interface {
	// ReadBytes returns n bytes at ptr, or an error if that range is not readable. **The error is the
	// bounds check**: the model traps when `ptr + byte_length > len(memory)` (definitions.py:load_string_from_range:"trap_if(ptr + byte_length > len(cx.opts.memory))"), and an
	// implementation over a Go slice must not be allowed to panic instead.
	ReadBytes(ptr, n int) ([]byte, error)

	// CheckRange reports whether `[ptr, ptr+n)` is readable **without copying it**.
	//
	// It exists because a *framing* check is not a read. `ReadBytes` over a guest heap allocates and
	// copies; using it to validate a span would copy — and discard — up to the whole addressable memory
	// before a single element was read, on a length the **guest** supplied. [LoadList] is that caller,
	// and the chair caught it on the #921 review.
	//
	// A reader that actually wants the bytes keeps using `ReadBytes`: the string lift copies what it
	// returns, so nothing is wasted there.
	CheckRange(ptr, n int) error
}

// MaxStringByteLength is the model's cap on a lifted string's byte length (definitions.py:MAX_STRING_BYTE_LENGTH), which it
// traps past (def:load_string_from_range:"trap_if(byte_length > MAX_STRING_BYTE_LENGTH)"). It bounds an allocation this process would otherwise make on a guest's word.
const MaxStringByteLength = (1 << 28) - 1

// LoadStringFromRange lifts a `string` from a (pointer, byte-length) range — the model's
// `load_string_from_range` for the `utf8` encoding (definitions.py:load_string_from_range).
//
// **It is the one string lift, and it implements all four of the model's traps**, none of which the
// codec performed before #903:
//
//  1. byte length past [MaxStringByteLength] (def:load_string_from_range:"trap_if(byte_length > MAX_STRING_BYTE_LENGTH)");
//  2. a misaligned pointer (def:load_string_from_range:"trap_if(ptr != align_to(ptr, alignment))") — vacuous at utf8's alignment of 1, and present because the arm
//     that makes it non-vacuous is utf16's, which this engine does not yet carry;
//  3. the range not within memory (def:load_string_from_range:"trap_if(ptr + byte_length > len(cx.opts.memory))") — delegated to [ReadHeap.ReadBytes], which is why that
//     method returns an error;
//  4. bytes that are not valid UTF-8 (def:load_string_from_range:"s = cx.opts.memory[ptr : ptr+byte_length].decode(encoding)", `except UnicodeError: trap()`).
//
// All four were unreachable while the only heap was the differential's, whose fixtures are well-formed
// by construction. Against guest memory every one is reachable from a guest's own word, and three are
// worse than a wrong answer: an out-of-range slice panics, and invalid bytes produce a Go string that
// silently is not UTF-8.
//
// **The range's length is the model's tagged code units**, which is the byte length for utf8. A heap whose canon
// names utf16 or latin1+utf16 ([EncodedHeap]) is read by those arms (loadEncodedString, #1663), with the same
// four traps at alignment 2.
func LoadStringFromRange(h ReadHeap, ptr, byteLength int) (Value, error) {
	if enc := encodingOf(h); enc != UTF8 {
		return loadEncodedString(h, enc, ptr, byteLength)
	}
	if byteLength < 0 || byteLength > MaxStringByteLength {
		return Value{}, fmt.Errorf("canon: string byte length %d is out of range (max %d)",
			byteLength, MaxStringByteLength)
	}
	if ptr < 0 {
		return Value{}, fmt.Errorf("canon: string pointer %d is negative", ptr)
	}
	// utf8's alignment is 1, so every pointer satisfies it. Written as the model writes it so the
	// utf16 arm has somewhere to land rather than being remembered.
	const alignment = 1
	if ptr != alignTo(ptr, alignment) {
		return Value{}, fmt.Errorf("canon: string pointer %d is not aligned to %d", ptr, alignment)
	}
	// **One chunk or less is the whole-value form**, which is the only form most strings ever take. The cost
	// A/B on #515 read the streamed form at +2.2% on ADR 0103's async round trip of an 82-byte string, which
	// pays an extra range check and a builder for nothing at that size.
	if byteLength <= StringChunk {
		data, err := h.ReadBytes(ptr, byteLength)
		if err != nil {
			return Value{}, fmt.Errorf("canon: reading a %d-byte string at %d: %w", byteLength, ptr, err)
		}
		if !utf8.Valid(data) {
			return Value{}, fmt.Errorf("canon: the %d bytes at %d are not valid UTF-8", byteLength, ptr)
		}
		return Str(string(data)), nil
	}
	// The model's range trap comes before its decode, so the whole range is checked before any byte is read:
	// an invalid first chunk of an out-of-range string reports the range, as one whole read did.
	if err := h.CheckRange(ptr, byteLength); err != nil {
		return Value{}, fmt.Errorf("canon: reading a %d-byte string at %d: %w", byteLength, ptr, err)
	}
	// **Streamed in chunks, not read, validated and converted whole** (contract §3 SP-1, ADR 0104). A guest
	// heap polls the calling agent's safepoint on each method call, and a whole-value `utf8.Valid` or
	// `string(data)` is a pass no poll can interrupt (#515's adapter-copy baseline). So each chunk is read,
	// validated and appended before the next read polls, and the builder's `String` is the one copy's result
	// rather than a second copy.
	var b strings.Builder
	b.Grow(byteLength)
	var join utf8Join
	for off := 0; off < byteLength; {
		n := min(StringChunk, byteLength-off)
		data, err := h.ReadBytes(ptr+off, n)
		if err != nil {
			return Value{}, fmt.Errorf("canon: reading a %d-byte string at %d: %w", byteLength, ptr, err)
		}
		b.Write(data)
		if !join.valid(data, off+n == byteLength) {
			return Value{}, fmt.Errorf("canon: the %d bytes at %d are not valid UTF-8", byteLength, ptr)
		}
		off += n
	}
	return Str(b.String()), nil
}

// utf8Join validates UTF-8 delivered in pieces, carrying a piece's incomplete trailing rune into the next.
//
// **A split at a rune start preserves validity in both directions**, because a valid encoding's runes begin
// exactly at its non-continuation bytes. So `valid` splits each piece at its last rune start within the final
// `UTFMax-1` bytes and holds the tail back. The next piece's leading continuation bytes complete it, and that
// join, at most six bytes, is validated on its own. The pieces are then all valid exactly when the whole is.
type utf8Join struct {
	tail  [utf8.UTFMax - 1]byte
	ntail int
}

// valid reports whether everything delivered so far, including `p`, is valid UTF-8 up to the held-back tail.
// When `last` is set nothing is held back, so the answer is about the whole.
func (j *utf8Join) valid(p []byte, last bool) bool {
	// The join: the held tail, plus the continuation bytes that begin p.
	lead := 0
	for lead < len(p) && lead < utf8.UTFMax-1 && !utf8.RuneStart(p[lead]) {
		lead++
	}
	if j.ntail > 0 || lead > 0 {
		var buf [2 * (utf8.UTFMax - 1)]byte
		k := copy(buf[:], j.tail[:j.ntail])
		k += copy(buf[k:], p[:lead])
		// A piece made only of the rune's continuation bytes may still leave it unfinished, so the join is
		// held back again rather than judged. A join that cannot be completed reads as a full (error) rune.
		if lead == len(p) && !last && !utf8.FullRune(buf[:k]) {
			j.ntail = copy(j.tail[:], buf[:k])
			return true
		}
		if !utf8.Valid(buf[:k]) {
			return false
		}
	}
	p = p[lead:]
	cut := len(p)
	if !last {
		for i := len(p) - 1; i >= max(0, len(p)-(utf8.UTFMax-1)); i-- {
			if utf8.RuneStart(p[i]) {
				cut = i
				break
			}
		}
	}
	j.ntail = copy(j.tail[:], p[cut:])
	return utf8.Valid(p[:cut])
}

// StringChunk is the most a string lift or lower moves in one heap call, so a guest heap's per-call
// safepoint poll is never more than one chunk away (contract §3 SP-1, ADR 0104). It is 64 KiB, the figure
// interp's bulk instructions poll at, chosen on the same reading (#515) and not derived from it.
const StringChunk = 64 << 10

// LiftFlatScalar lifts a scalar, `bool` or `char` value of type t from the single core word it occupies.
//
// # Why this is exported and why there is exactly one of it
//
// It is the codec's own flat-lift arms, extracted (#903) so that the component layer's `task.return` can
// lift its result **eagerly** without reimplementing them. It had reimplemented one of them: `u32` alone,
// which was a regression the moment it shipped, because a non-`u32` scalar from an async cross-component
// child used to resolve through a path with arms for `bool` and all eight integers. A partial switch over
// a closed enum is a defect waiting for its first caller.
//
// **So the differential is this function's oracle.** `TestCodecMatchesReferenceModel` drives `liftFlat`
// over every case in `gen/cases.json` against the flat types and values `definitions.py` emits, and
// `liftFlat` now reaches every scalar through here. The conversions are therefore verified against the
// model rather than against a table someone wrote out, which is the whole reason for extracting rather
// than copying.
//
// The conversions, with the model's rules:
//
//   - the unsigned integers are `lift_flat_unsigned` (definitions.py:lift_flat_unsigned): the word modulo the
//     target width, which a Go truncating conversion is;
//   - the signed integers are `lift_flat_signed` (def:lift_flat_signed): the same reduction, then the top bit
//     read as the sign, which a Go conversion through the sized signed type is;
//   - `bool` is `convert_int_to_bool` (def:convert_int_to_bool) — **nonzero is true**, `bool(i)` and not `i == 1`,
//     so a guest returning 2 for true is returning true;
//   - `char` is `convert_i32_to_char` (def:convert_i32_to_char), which **traps** past the last code point or inside
//     the surrogate range — delegated to [Char], which applies exactly those two conditions, so the
//     refusal is the constructor's and cannot drift from it;
//   - `f32`/`f64` canonicalize a NaN (def:canonicalize_nan32), because a guest may hand over any of the many NaN
//     bit patterns and the ABI admits one.
//
// A non-scalar kind is refused by name: it is not a one-word value and has no business here.
func LiftFlatScalar(t Type, word uint64) (Value, error) {
	switch t.Kind {
	case KindBool:
		return Bool(word != 0), nil
	case KindU8:
		return Value{Type: t, u: word & 0xff}, nil
	case KindU16:
		return Value{Type: t, u: word & 0xffff}, nil
	case KindU32:
		return Value{Type: t, u: word & 0xffffffff}, nil
	case KindU64:
		return Value{Type: t, u: word}, nil
	case KindS8:
		return Value{Type: t, u: uint64(int64(int8(word)))}, nil
	case KindS16:
		return Value{Type: t, u: uint64(int64(int16(word)))}, nil
	case KindS32:
		return Value{Type: t, u: uint64(int64(int32(word)))}, nil
	case KindS64:
		return Value{Type: t, u: word}, nil
	case KindF32:
		return Value{Type: t, u: uint64(canonicalizeNaN32(uint32(word)))}, nil
	case KindF64:
		return Value{Type: t, u: canonicalizeNaN64(word)}, nil
	case KindChar:
		// The word is read UNSIGNED. The model asserts `i >= 0` because its iterator yields the unsigned
		// word, so a word with the top bit set is a large code point to be trapped — not a negative rune
		// that would slip past an `i >= 0x110000` test.
		return Char(rune(uint32(word)))
	case KindFlags:
		// A flags value is one word too, whatever its width in memory (ADR 0116). Only as many bits as
		// there are labels are read — `unpack_flags_from_int` walks the labels and shifts
		// (def:unpack_flags_from_int) — so a guest's stray high bits are dropped rather than carried.
		if _, err := flagsLayout(t); err != nil {
			return Value{}, err
		}
		return Value{Type: t, u: word & (1<<uint(len(t.Labels)) - 1)}, nil
	default:
		return Value{}, fmt.Errorf("canon: %s is not a scalar and does not lift from a single core word", t.Kind)
	}
}

// ListByteLength is `count × elem_size` for a list, computed so it cannot overflow and bounded the way
// the model bounds it.
//
// # Why an overflow check where the model needs none
//
// `store_list_into_range` computes `len(v) * elem_size(...)` and asserts the product is at most
// `REALLOC_I32_MAX` (definitions.py:store_list_into_range). Python integers do not overflow, so the model's `assert`
// is the whole of its guard. **Go's do**, and the count on the lifting side is a word the **guest**
// supplies — so the multiplication is attacker-controlled arithmetic and the product must be checked
// before it is used as a length.
//
// The check is the division form rather than "multiply and see if it got smaller": the latter is
// undefined-adjacent reasoning about wraparound, and on a 64-bit `int` a product can wrap past zero and
// land on a *plausible small positive*, which is the value a bounds check would then wave through.
//
// `ReallocI32Max` is the model's own bound (def:REALLOC_I32_MAX), so a list whose bytes cannot be addressed by the
// ABI's 32-bit pointer space is refused here rather than at a realloc that would be asked for a quantity
// it cannot express.
func ListByteLength(count, elemSize int) (int, error) {
	if count < 0 {
		return 0, fmt.Errorf("canon: list count %d is negative", count)
	}
	if elemSize < 0 {
		return 0, fmt.Errorf("canon: list element size %d is negative", elemSize)
	}
	if elemSize == 0 {
		// **Unreachable for a valid element type, and kept only for divide-by-zero safety.**
		//
		// This said the zero-size case was "a legitimate shape (an empty tuple's)", which became false
		// when the empty forms were refused: the model gives an empty record — and so an empty tuple,
		// which despecializes to one — **no size at all** rather than zero (definitions.py:elem_size_record:"assert(s > 0)"
		// asserts `elem_size > 0`), so `sizeRecord` refuses it and no valid type reaches here with 0.
		//
		// The guard stays because the hazard it answers is real and is *not* about empty records: the
		// division below is the overflow guard, and dividing by a zero that arrived some other way
		// would panic inside a function whose whole purpose is to refuse bad arithmetic safely.
		//
		// What it must NOT be read as is a licence for a zero-size element. A zero stride makes the
		// byte length 0 for **any** count, so a list of a million such elements would be framed as
		// zero bytes with no error — which is why the refusal belongs upstream, where the type is
		// known, and not here, where only the number is.
		return 0, nil
	}
	// **The comparison is in `uint64`, so the ABI's bound does not constrain the host's word size.**
	// Written as `uint64(count) > ReallocI32Max/uint64(elemSize)` rather than multiplying: see the doc
	// comment for why the division form is the guard. Both operands are already known non-negative.
	if uint64(count) > ReallocI32Max/uint64(elemSize) {
		return 0, fmt.Errorf("canon: a list of %d elements of %d bytes needs %d×%d bytes, past the %d-byte "+
			"maximum the Canonical ABI's 32-bit pointer space can address",
			count, elemSize, count, elemSize, ReallocI32Max)
	}
	return count * elemSize, nil
}

// ReallocI32Max is the model's `REALLOC_I32_MAX` (definitions.py:REALLOC_I32_MAX): the largest byte count the ABI's
// 32-bit pointer space can address.
//
// # Typed `uint64`, and why that is not incidental
//
// As an untyped constant this does **not compile on a 32-bit host**: `1<<32 - 1` overflows a 32-bit
// `int`, so `count > ReallocI32Max/elemSize` with `int` operands is a compile error. Measured rather than
// reasoned — `GOOS=linux GOARCH=386 go build ./internal/component/canon/` reported
// *"ReallocI32Max (untyped int constant 4294967295) overflows int"* before this was typed.
//
// **No 32-bit `GOARCH` is supported or built**, and the search for that is: CI's matrix is
// `ubuntu-24.04` and `ubuntu-24.04-arm`, the Makefile's one cross-build is `GOOS=windows GOARCH=amd64`,
// and no `GOARCH=` appears anywhere else in the tree. So the chair's #921 review offered the choice of
// documenting the assumption instead of fixing it.
//
// It is typed anyway, because the fix costs one conversion and **removes the hazard rather than
// explaining it**: a future port then meets working arithmetic rather than a stated assumption it has to
// act on. The assumption is still recorded here, because a reader who sees `uint64` should know it is
// load-bearing and not decoration.
const ReallocI32Max uint64 = 1<<32 - 1

// LoadList lifts a `list<T>` given its (pointer, count), with the per-element load **injected** — the
// mirror of [StoreList]'s injected element store.
//
// # Why injected rather than switched on the element kind
//
// `StoreList` takes its element store for a stated reason: the model heap can lower any element kind
// through its own `store`, while a guest heap lowers only the composable ones, and the **framing** —
// stride, the backing allocation, the header offsets — is shared regardless. The lifting side has the
// same split and the same framing, so it takes the same shape. That is what lets `list<string>` and
// later `list<record>` reuse one framing instead of each growing a loop of its own.
//
// What is shared and verified here: the byte length and its overflow guard, the stride, and the refusal
// of a count the pointer space cannot address. What the caller supplies is how to read one element at an
// offset.
//
// **The element's stride is `size(elem)`, derived rather than passed**, so a caller cannot disagree with
// the codec about layout — which is the mistake [LoadListU8]'s own guard exists to catch for its one
// reduced case.
func LoadList(h ReadHeap, ptr, count int, elem Type, loadElem func(int) (Value, error)) (Value, error) {
	es := size(elem)
	byteLen, err := ListByteLength(count, es)
	if err != nil {
		return Value{}, err
	}
	if ptr < 0 {
		return Value{}, fmt.Errorf("canon: list pointer %d is negative", ptr)
	}
	if a := alignment(elem); a > 0 && ptr%a != 0 {
		// The trap in definitions.py:load_list_from_range:"trap_if(ptr != align_to(ptr, alignment(cx, elem_type)))",
		// on the lifting side: a list's data must sit at its element's alignment. Non-vacuous as soon as the element is wider than a byte, unlike a string's.
		return Value{}, fmt.Errorf("canon: list pointer %d is not aligned to %d", ptr, a)
	}
	// **Bounds-checked once over the whole span, and WITHOUT copying it**, before any element is read.
	//
	// Two properties, and the second was a defect until the #921 review. Checking once means a count
	// that runs off the end is refused rather than discovered partway through a loop that has already
	// handed back partial data. Checking without copying means a guest-supplied count cannot make the
	// framing check itself copy the whole addressable span — `ReadBytes` on a guest heap allocates and
	// copies, so the first draft did exactly that, discarded the result, and then read every element
	// again.
	if rerr := h.CheckRange(ptr, byteLen); rerr != nil {
		return Value{}, fmt.Errorf("canon: a %d-element list at %d spans %d bytes: %w",
			count, ptr, byteLen, rerr)
	}
	// **Never one allocation proportional to the count** (contract §3 SP-1, ADR 0104; the chair's third ruling
	// of 2026-10-18). A guest heap polls the calling agent on each call, so the work between two heap calls is
	// what bounds a `Stop`'s arrival. The `make([]Value, count)` this replaces was one zeroed allocation, with
	// no heap call inside it, and it reached 9ms at 512 Ki elements.
	if packable(elem.Kind) {
		return loadPackedList(h, ptr, byteLen, elem)
	}
	if count <= listSegment {
		vals := make([]Value, count)
		for i := range count {
			v, lerr := loadElem(ptr + i*es)
			if lerr != nil {
				return Value{}, fmt.Errorf("canon: list element %d at %d: %w", i, ptr+i*es, lerr)
			}
			vals[i] = v
		}
		return List(elem, vals...)
	}
	// NEUTER: build this as one `make([]Value, count)`, and `TestALongListLiftsInBoundedPieces` fails. The
	// arrival witness's `list<string>` case does not reliably catch it: run, it failed 4 of 5 at 512 Ki elements
	// and 0 of 10 at 1 Mi, because one large allocation's cost varies from run to run.
	segs := make([]Value, 0, (count+listSegment-1)/listSegment)
	for start := 0; start < count; start += listSegment {
		seg := make([]Value, min(listSegment, count-start))
		for j := range seg {
			i := start + j
			v, lerr := loadElem(ptr + i*es)
			if lerr != nil {
				return Value{}, fmt.Errorf("canon: list element %d at %d: %w", i, ptr+i*es, lerr)
			}
			if !typeEqual(v.Type, elem) {
				return Value{}, fmt.Errorf("canon: list element %d is %s, want %s", i, v.Type, elem)
			}
			seg[j] = v
		}
		segs = append(segs, Value{list: seg})
	}
	return Value{Type: Type{Kind: KindList, Elem: &elem}, u: listSegmented, list: segs}, nil
}

// loadPackedList lifts a list of a `packable` scalar kind as its canonical bytes, `StringChunk` at a time,
// with no `[]Value` (see [Value]). Each element is the value `LoadVia` would lift: bool is normalised to 0 or
// 1 (nonzero is true), and char goes through `LiftFlatScalar`'s two traps. The integers are their bytes. So
// a packed list materialises (`elems`) to exactly the plain lift's elements.
//
// NEUTER: read the whole span in one `ReadBytes` (one chunk), and
// `TestAPackedListCrossesTheHeapInChunks` fails its read bound.
func loadPackedList(h ReadHeap, ptr, byteLen int, elem Type) (Value, error) {
	es := intBytes(elem.Kind)
	step := max(es, StringChunk/es*es) // whole elements per chunk
	var b strings.Builder
	b.Grow(byteLen)
	var scratch []byte
	for off := 0; off < byteLen; off += step {
		n := min(step, byteLen-off)
		data, err := h.ReadBytes(ptr+off, n)
		if err != nil {
			return Value{}, fmt.Errorf("canon: reading list elements at %d: %w", ptr+off, err)
		}
		switch elem.Kind {
		case KindBool:
			scratch = append(scratch[:0], data...)
			for i, c := range scratch {
				if c != 0 {
					scratch[i] = 1
				}
			}
			data = scratch
		case KindChar:
			for i := 0; i < n; i += 4 {
				word := uint64(data[i]) | uint64(data[i+1])<<8 | uint64(data[i+2])<<16 | uint64(data[i+3])<<24
				if _, err := LiftFlatScalar(elem, word); err != nil {
					at := ptr + off + i
					return Value{}, fmt.Errorf("canon: list element %d at %d: %w", (off+i)/es, at, err)
				}
			}
		default:
			// The integers: their canonical bytes are their values.
		}
		b.Write(data)
	}
	return Value{Type: Type{Kind: KindList, Elem: &elem}, u: listPacked, s: b.String()}, nil
}

// LoadListAt lifts a `list<T>` whose **(pointer, count) header** sits at ptr — `load_list`'s framing, and
// the mirror of [StoreList].
//
// Separate from [LoadList], which takes the pair directly, for the reason
// [StoreStringIntoRange]/[StoreString] are separate: a `task.return` carries the pair in **flat words**
// and never writes a header, while a list nested inside another compound has its header in memory. One
// framing, reached two ways, rather than two framings.
func LoadListAt(h ReadHeap, t Type, ptr int, loadElem func(int) (Value, error)) (Value, error) {
	if t.Elem == nil {
		return Value{}, fmt.Errorf("canon: a list type with no element type cannot be lifted")
	}
	hdr, err := h.ReadBytes(ptr, 2*ptrSize)
	if err != nil {
		return Value{}, fmt.Errorf("canon: reading a list header at %d: %w", ptr, err)
	}
	var begin, count uint64
	for i := range ptrSize {
		begin |= uint64(hdr[i]) << (8 * i)
		count |= uint64(hdr[ptrSize+i]) << (8 * i)
	}
	// **Both header words are guest-supplied**, so each is bounded before it becomes an `int`. A count
	// past the pointer space is `ListByteLength`'s refusal inside `LoadList`; this is the narrower
	// question of whether the word even fits the host's `int`, which on a 32-bit host it need not.
	if begin > uint64(math.MaxInt) || count > uint64(math.MaxInt) {
		return Value{}, fmt.Errorf("canon: a list header at %d names pointer %d and count %d, which this "+
			"host's int cannot hold", ptr, begin, count)
	}
	return LoadList(h, int(begin), int(count), *t.Elem, loadElem)
}

// LoadVia lifts a value of type t from a read-only heap — **the mirror of [StoreVia]**, and composable in
// the same way and over the same kinds.
//
// # Why the pair matters more than either half
//
// `StoreVia` is the composable store the host's WASI lowerings use and the differential verifies;
// everything compound reaches it through an injected element store so there is one framing rather than
// one per call site. The lifting side had no such function: `LoadList`'s element load had to be supplied
// by every caller, which means the first caller writes a per-kind load loop and the second copies it.
// That is how a codec ends up with two of itself, and the whole reason `StoreList` takes its store
// injected rather than switching internally.
//
// # The coverage is NOT identical to StoreVia's, and the one exception is structural
//
// This comment claimed the sets were identical. They are not, and the control that checks the claim —
// `TestLoadViaIsStoreViasMirrorOverTheSameKinds` — found it false on its first run. `StoreVia` has an arm
// for `own` that this has no mirror for:
//
//   - **`own` cannot be symmetric at this layer, as a matter of mechanism.** The store side writes an
//     already-minted handle index, which the *component* layer minted; reading one back means resolving
//     an index against that instance's handle table, and the codec cannot reach it. So the asymmetry is
//     structural rather than unfinished, and widening `LoadVia` would require handing it a capability
//     the package is defined not to have.
//
// `variant` was the second exception, declined on spec until it had a consumer. Enum and option are that
// consumer (ADR 0116), so [LoadVariant] landed with them and the allowance went.
//
// `f32` and `f64` were composable in **neither** direction, a gap and not an asymmetry, until #1676 gave
// them an arm on both sides at once: the upstream suite's `async/cross-abi-calls` carries an f64 result
// across two components into a retptr.
//
// The pair still matters, and the control enforces the part that is enforceable: the asymmetric set must
// be **exactly** `own`, so a new one-directional kind fails, and so does an allowance that has become
// stale. The reason to care is that a kind this engine can hand a guest and cannot read back
// makes a round trip untestable — and untestability is the property nobody notices.
func LoadVia(h ReadHeap, t Type, ptr int) (Value, error) {
	n := intBytes(t.Kind)
	// A float is read as its bits (def:decode_i32_as_float), and `LiftFlatScalar` canonicalizes a NaN, as
	// the model's load does. Composable since #1676, in both directions at once: StoreVia writes it.
	switch t.Kind {
	case KindF32:
		n = 4
	case KindF64:
		n = 8
	default:
	}
	if n > 0 {
		b, err := h.ReadBytes(ptr, n)
		if err != nil {
			return Value{}, fmt.Errorf("canon: reading a %s at %d: %w", t.Kind, ptr, err)
		}
		// Little-endian, assembled the same way `LoadString`'s header read does and `StoreInt` writes.
		var word uint64
		for i := range n {
			word |= uint64(b[i]) << (8 * i)
		}
		// Through `LiftFlatScalar`, so sign extension, `bool`'s nonzero-is-true and `char`'s two traps
		// come from the one place the differential verifies them rather than from a second narrowing here.
		return LiftFlatScalar(t, word)
	}
	switch t.Kind {
	case KindString:
		return LoadString(h, ptr)
	case KindList:
		return LoadListAt(h, t, ptr, func(at int) (Value, error) {
			if t.Elem == nil {
				// Unreachable: LoadListAt refuses a nil Elem before calling this. Checked rather than
				// dereferenced because a nil here is a panic inside a guest-driven load.
				return Value{}, fmt.Errorf("canon: LoadVia: a list element type went missing")
			}
			return LoadVia(h, *t.Elem, at)
		})
	case KindRecord:
		// The mirror of `StoreVia`'s record arm, landed in the same slice for the reason recorded
		// there: a kind composable in one direction only has to be in the symmetry control's allow-set,
		// and this one has no business being there.
		return LoadRecord(h, t, ptr, func(ft Type, at int) (Value, error) {
			return LoadVia(h, ft, at)
		})
	case KindVariant:
		// The mirror that was declined on spec until it had a consumer. Enum and option are the
		// consumer (ADR 0116): both despecialize to a variant, so lifting either needs this arm.
		return LoadVariant(h, t, ptr, func(ct Type, at int) (Value, error) { return LoadVia(h, ct, at) })
	case KindEnum, KindOption:
		v, err := LoadVia(h, despecialize(t), ptr)
		if err != nil {
			return Value{}, err
		}
		return respecialize(t, v), nil
	case KindFlags:
		n, err := flagsLayout(t)
		if err != nil {
			return Value{}, err
		}
		b, err := h.ReadBytes(ptr, n)
		if err != nil {
			return Value{}, fmt.Errorf("canon: reading a %s at %d: %w", t, ptr, err)
		}
		var word uint64
		for i := range n {
			word |= uint64(b[i]) << (8 * i)
		}
		return LiftFlatScalar(t, word)
	default:
		return Value{}, fmt.Errorf("canon: LoadVia: kind %s is not heap-composable (the mirror of "+
			"StoreVia's own limit — a kind becomes composable in both directions at once)", t.Kind)
	}
}

// LoadFlat reads a value of type t from memory at ptr and returns it as the flat core words it would have
// crossed as, each with its core type ("i32", "i64", "f32" or "f64"): the composition of def:load and
// def:lower_flat without the value between them (ADR 0123). It is a spilled parameter list's load
// (def:lift_flat_values), for a host import that reads its parameters as flat words whether or not they
// spilled, so the words come in def:flatten_type's order, a variant's payload coerced to the joined types
// and padded with zeros. Since #1701 it is also `task.return`'s spilled result and a cross-component call's
// spilled parameters, each then lifted from the words as an unspilled one is.
//
// **The two traps def:lift_flat_values raises on the tuple come first**: ptr must be aligned to t, and the
// whole of t must lie in memory (def:lift_flat_values:"trap_if(ptr != align_to(ptr, alignment(cx, tuple_type)))").
//
// A `string` or `list` leaf yields its `(ptr, len)` pair as it lies in memory, and its bytes are not read: a
// host that lifts it later reads them, and raises their traps, then. An `own` or `borrow` yields its index,
// which the component layer lifts against its handle table. A leaf the codec cannot lay out is refused by
// name.
func LoadFlat(h ReadHeap, t Type, ptr int) (bits []uint64, types []string, err error) {
	if k, bad := unflattenable(t, 0); bad {
		return nil, nil, fmt.Errorf("canon: LoadFlat: kind %s has no flat load here", k)
	}
	if ptr < 0 || ptr != alignTo(ptr, alignment(t)) {
		return nil, nil, fmt.Errorf("canon: LoadFlat: unaligned pointer: %d is not aligned to %d (def:lift_flat_values)", ptr, alignment(t))
	}
	if rerr := h.CheckRange(ptr, size(t)); rerr != nil {
		return nil, nil, fmt.Errorf("canon: LoadFlat: a %d-byte spilled tuple at %d: %w", size(t), ptr, rerr)
	}
	fv, err := loadFlatAt(h, t, ptr)
	if err != nil {
		return nil, nil, err
	}
	bits, types = make([]uint64, len(fv)), make([]string, len(fv))
	for i, f := range fv {
		bits[i], types[i] = f.bits, f.kind
	}
	return bits, types, nil
}

// unflattenable reports the first kind in t that LoadFlat cannot lay out.
func unflattenable(t Type, depth int) (Kind, bool) {
	if depth > 32 {
		return t.Kind, true
	}
	t = despecialize(t)
	switch t.Kind {
	case KindBool, KindU8, KindU16, KindU32, KindU64, KindS8, KindS16, KindS32, KindS64, KindF32, KindF64,
		KindChar, KindString, KindList, KindOwn, KindBorrow, KindFlags:
		return 0, false
	case KindVariant:
		if len(t.Cases) == 0 {
			return t.Kind, true
		}
		for _, c := range t.Cases {
			if c.Type != nil {
				if k, bad := unflattenable(*c.Type, depth+1); bad {
					return k, true
				}
			}
		}
		return 0, false
	case KindRecord:
		if len(t.Fields) == 0 {
			return t.Kind, true
		}
		for _, f := range t.Fields {
			if k, bad := unflattenable(f.Type, depth+1); bad {
				return k, true
			}
		}
		return 0, false
	default:
		return t.Kind, true
	}
}

// loadFlatAt is LoadFlat's walk over a type unflattenable has admitted.
func loadFlatAt(h ReadHeap, t Type, ptr int) ([]flatVal, error) {
	t = despecialize(t)
	word := func(n int) (uint64, error) {
		b, err := h.ReadBytes(ptr, n)
		if err != nil {
			return 0, fmt.Errorf("canon: LoadFlat: reading %d byte(s) at %d: %w", n, ptr, err)
		}
		var w uint64
		for i := range n {
			w |= uint64(b[i]) << (8 * i)
		}
		return w, nil
	}
	switch t.Kind {
	case KindBool, KindU8, KindU16, KindU32, KindU64, KindS8, KindS16, KindS32, KindS64, KindF32, KindF64,
		KindChar, KindFlags:
		n := intBytes(t.Kind)
		switch t.Kind {
		case KindF32:
			n = 4
		case KindF64:
			n = 8
		case KindFlags:
			n = flagsSize(len(t.Labels))
		default:
		}
		w, err := word(n)
		if err != nil {
			return nil, err
		}
		// Through the lift, so bool's nonzero-is-true, char's traps and a float's NaN come from the one
		// place that verifies them, then through the flat lowering's own encoding of the value.
		v, err := LiftFlatScalar(t, w)
		if err != nil {
			return nil, err
		}
		kind := flattenType(t)[0]
		switch t.Kind {
		case KindS8, KindS16, KindS32:
			return []flatVal{{kind, uint64(uint32(v.u))}}, nil
		default:
			return []flatVal{{kind, v.u}}, nil
		}
	case KindOwn, KindBorrow:
		w, err := word(4)
		if err != nil {
			return nil, err
		}
		return []flatVal{{"i32", w}}, nil
	case KindString, KindList:
		p, err := word(4)
		if err != nil {
			return nil, err
		}
		ptr += 4
		n, err := word(4)
		if err != nil {
			return nil, err
		}
		return []flatVal{{"i32", p}, {"i32", n}}, nil
	case KindRecord:
		var out []flatVal
		at := ptr
		for i := range t.Fields {
			at = alignTo(at, alignment(t.Fields[i].Type))
			fv, err := loadFlatAt(h, t.Fields[i].Type, at)
			if err != nil {
				return nil, fmt.Errorf("canon: LoadFlat: record field %q: %w", t.Fields[i].Name, err)
			}
			out = append(out, fv...)
			at += size(t.Fields[i].Type)
		}
		return out, nil
	case KindVariant:
		discSize := size(Type{Kind: discriminantType(len(t.Cases))})
		ci, err := word(discSize)
		if err != nil {
			return nil, err
		}
		if ci >= uint64(len(t.Cases)) {
			return nil, fmt.Errorf("canon: LoadFlat: variant case index %d out of range", ci)
		}
		rest := flattenVariant(t.Cases)[1:]
		out := []flatVal{{"i32", ci}}
		if c := t.Cases[ci]; c.Type != nil {
			payload, err := loadFlatAt(h, *c.Type, alignTo(ptr+discSize, maxCaseAlignment(t.Cases)))
			if err != nil {
				return nil, err
			}
			for i, fv := range payload {
				cv, err := coerceFlat(fv.kind, rest[i], fv)
				if err != nil {
					return nil, err
				}
				out = append(out, cv)
			}
			rest = rest[len(payload):]
		}
		for _, want := range rest {
			out = append(out, flatVal{want, 0})
		}
		return out, nil
	default:
		return nil, fmt.Errorf("canon: LoadFlat: kind %s has no flat load here", t.Kind)
	}
}

// LoadListU8 lifts the elements of a `list<u8>` given its (pointer, count) — the one case where the
// model's per-element load loop reduces to a contiguous read, because a `u8` is one byte at a one-byte
// stride. It is the lifting counterpart of the framing [StoreList] owns.
//
// **Separate from a general list lift, deliberately.** A general one needs a per-element load the way
// `StoreList` takes a per-element store, and no caller needs that yet; `list<u8>` has a caller today
// (a guest's stream write) and reduces exactly. A wider list lift arrives with the consumer that needs
// it, and when it does, this stays as the fast path or goes — it is not a shape to generalise on spec.
func LoadListU8(h ReadHeap, ptr, count int) ([]byte, error) {
	if ptr < 0 || count < 0 {
		return nil, fmt.Errorf("canon: list<u8> at %d with count %d is out of range", ptr, count)
	}
	// A u8's size and alignment are both 1, derived rather than written as literals so a change to the
	// codec's own tables reaches here. `alignTo` is then the identity, which is the honest reason there is
	// no alignment trap on this path.
	elem := Type{Kind: KindU8}
	if s, a := size(elem), alignment(elem); s != 1 || a != 1 {
		return nil, fmt.Errorf("canon: list<u8> fast path assumes a 1-byte element at 1-byte alignment, "+
			"but u8 now sizes %d and aligns %d — the contiguous read is no longer the element loop", s, a)
	}
	return h.ReadBytes(ptr, count)
}

// StoreListU8 lowers a `list<u8>` of count bytes produced by fill, writing its (pointer, count) pair at ptr:
// [StoreList]'s framing for the one element type whose element loop is a contiguous write, and the store
// side of [LoadListU8] (ADR 0119). The backing is allocated through the heap's realloc at the element's
// alignment, as `store_list` allocates (definitions.py:store_list_into_range), and then filled
// [StringChunk] bytes at a time through one buffer, which fill writes in place.
//
// **The producer is a function, not a slice**, because a host that produces its bytes (`get-random-bytes`)
// would otherwise hold the whole list in host memory before writing any of it. Here the host holds one
// chunk, whatever count is, and a guest's request costs the guest's memory rather than the host's.
func StoreListU8(h Heap, count int, fill func([]byte) error, ptr int) error {
	elem := Type{Kind: KindU8}
	if s, a := size(elem), alignment(elem); s != 1 || a != 1 {
		return fmt.Errorf("canon: list<u8> fast path assumes a 1-byte element at 1-byte alignment, "+
			"but u8 now sizes %d and aligns %d — the contiguous write is no longer the element loop", s, a)
	}
	byteLen, err := ListByteLength(count, 1)
	if err != nil {
		return err
	}
	p, err := h.Realloc(0, 0, 1, byteLen)
	if err != nil {
		return err
	}
	var buf []byte
	for off := 0; off < byteLen; {
		n := min(StringChunk, byteLen-off)
		if buf == nil {
			buf = make([]byte, n)
		}
		if err := fill(buf[:n]); err != nil {
			return err
		}
		// NEUTER THIS (write every chunk at p), and TestStoreListU8IsStoreListsFraming's 2-chunks-plus-3 count
		// leaves a heap that differs from StoreVia's.
		if err := h.WriteBytes(p+off, buf[:n]); err != nil {
			return err
		}
		off += n
	}
	if err := h.StoreInt(uint64(p), ptr, ptrSize); err != nil {
		return err
	}
	return h.StoreInt(uint64(byteLen), ptr+ptrSize, ptrSize)
}

// LoadString lifts a `string` from the (pointer, length) PAIR stored at ptr — the model's `load_string`
// (definitions.py:load_string), which reads the two words and defers to [LoadStringFromRange]. Separate
// from that function because the flat lifting gets its two words from the core value iterator rather
// than from memory, and only the range is common to both.
func LoadString(h ReadHeap, ptr int) (Value, error) {
	hdr, err := h.ReadBytes(ptr, 2*ptrSize)
	if err != nil {
		return Value{}, fmt.Errorf("canon: reading a string header at %d: %w", ptr, err)
	}
	var begin, n uint64
	for i := range ptrSize {
		begin |= uint64(hdr[i]) << (8 * i)
		n |= uint64(hdr[ptrSize+i]) << (8 * i)
	}
	return LoadStringFromRange(h, int(begin), int(n))
}

// StoreString lowers s as a `string` (CanonicalABI.md `store_string`, utf-8): its bytes are allocated
// through the heap's realloc (align 1) and its (ptr, length) pair is written at ptr. This is the one
// string lowering — the codec's `store` calls it for `KindString`, so the definitions.py string fixtures
// (`string-hello`/`-empty`/`-utf8`) verify it, and the host's canon adapter calls it against guest memory
// (#719), so the bytes the guest reads are lowered by the same verified code, not a hand path.
//
// s is a host's string, so its hint is utf8, and it is written in the heap's encoding ([EncodedHeap], #1663).
func StoreString(h Heap, s string, ptr int) error {
	return StoreStringValue(h, Str(s), ptr)
}

// StoreStringValue is [StoreString] for a string value, whose hint and code units choose the store's arm as the
// model's String does (def:store_string_into_range): a string lifted from utf16 is written by the arm for a utf16
// source.
func StoreStringValue(h Heap, v Value, ptr int) error {
	p, n, err := storeStringValueIntoRange(h, v)
	if err != nil {
		return err
	}
	if err := h.StoreInt(uint64(p), ptr, ptrSize); err != nil {
		return err
	}
	return h.StoreInt(uint64(n), ptr+ptrSize, ptrSize)
}

// StoreStringValueIntoRange is [StoreStringIntoRange] for a string value (StoreStringValue's reason).
func StoreStringValueIntoRange(h Heap, v Value) (ptr, taggedCodeUnits int, err error) {
	return storeStringValueIntoRange(h, v)
}

// StoreStringIntoRange allocates a string's bytes and writes them, returning the `(pointer, byte-length)`
// pair **without storing it anywhere** — the model's `store_string_into_range` (definitions.py:store_string_into_range).
//
// # Why this half exists separately
//
// `lower_flat_values` and `store_string` want different things from the same work. Storing a string
// *into memory* writes the pair at a pointer, which is [StoreString]. Lowering one as a **flat
// argument** puts the pair in two core words instead, so there is no pointer to write it at — the
// caller takes the numbers. #902's argument lowering is that caller.
//
// Extracted rather than copied, so there is **one** string lowering: `StoreString` is now this plus two
// `StoreInt`s, and the differential's `string-hello`/`-empty`/`-utf8` fixtures verify both through it.
//
// s is a host's string, whose hint is utf8, and a heap whose canon names another encoding writes it in that one
// (#1663), so the second word is the model's tagged code units rather than a byte length.
func StoreStringIntoRange(h Heap, s string) (ptr, byteLen int, err error) {
	if encodingOf(h) != UTF8 {
		return storeStringValueIntoRange(h, Str(s))
	}
	return storeUTF8Copy(h, s)
}

// storeUTF8Copy is def:store_string_copy for a utf8 source and destination, [StoreStringIntoRange]'s arm. The
// allocation is at **alignment 1**, which is the model's for utf-8 string data.
func storeUTF8Copy(h Heap, s string) (ptr, byteLen int, err error) {
	p, err := h.Realloc(0, 0, 1, len(s))
	if err != nil {
		return 0, 0, err
	}
	// A zero-length string still calls realloc — the model's `allocate` is unconditional — and writes
	// nothing. Skipping the write rather than calling `WriteBytes` with an empty slice keeps a heap
	// implementation from having to special-case it.
	//
	// **Written in chunks through one buffer, not converted whole**, for [LoadStringFromRange]'s reason:
	// a `[]byte(s)` of the whole string is a copy no poll can interrupt. `WriteBytes` copies what it is
	// given, so the buffer is reused. One chunk or less keeps the whole-value form, as the lift does.
	if len(s) <= StringChunk {
		if s != "" {
			if werr := h.WriteBytes(p, []byte(s)); werr != nil {
				return 0, 0, werr
			}
		}
		return p, len(s), nil
	}
	var buf []byte
	for off := 0; off < len(s); {
		n := min(StringChunk, len(s)-off)
		if buf == nil {
			buf = make([]byte, n)
		}
		copy(buf, s[off:off+n])
		if werr := h.WriteBytes(p+off, buf[:n]); werr != nil {
			return 0, 0, werr
		}
		off += n
	}
	return p, len(s), nil
}

// StoreListIntoRange allocates a list's backing and stores its elements through `storeElem`, returning
// the `(pointer, count)` pair **without storing it anywhere** — the model's `store_list_into_range`
// (definitions.py:store_list_into_range).
//
// It is [StoreStringIntoRange]'s counterpart for the same reason, and it is the **store** side of the
// injected-element framing whose load side is [LoadList]: the allocation, its alignment, the stride and
// the element loop are shared, while `storeElem` is what differs between the model heap and a guest one.
// That is what lets `list<string>` and later `list<record>` reuse one framing.
func StoreListIntoRange(h Heap, v Value, storeElem func(Value, int) error) (ptr, count int, err error) {
	p, err := storeListData(h, v, storeElem)
	if err != nil {
		return 0, 0, err
	}
	return p, v.listLen(), nil
}

// StoreList lowers a `list<T>` (CanonicalABI.md `store_list`): the element backing is allocated through
// the heap's realloc (element size × count, element alignment), each element is lowered into it by
// `storeElem`, and the (ptr, count) pair is written at ptr. This is the one list **framing** — the
// codec's `store` calls it for `KindList` with the full element store, and the host's canon adapter
// calls it against guest memory (#718) with a heap-composable one; the framing (stride, per-element
// realloc, header offsets) — the part a hand lowering gets subtly wrong — is thus verified by the
// definitions.py list fixtures rather than reimplemented. `storeElem` is injected because the model heap
// can lower any element kind (through `*heap.store`) while a guest heap lowers only the composable ones
// ([StoreVia]); the framing is shared regardless.
func StoreList(h Heap, v Value, ptr int, storeElem func(Value, int) error) error {
	p, err := storeListData(h, v, storeElem)
	if err != nil {
		return err
	}
	if err := h.StoreInt(uint64(p), ptr, ptrSize); err != nil {
		return err
	}
	return h.StoreInt(uint64(v.listLen()), ptr+ptrSize, ptrSize)
}

// StoreVia lowers a value through a [Heap] for the kinds a guest lowering composes — integers, floats,
// `char`, `flags`, `string`, and `list`, `record` and `variant` of those (recursively). It is the host's
// element store: `get-arguments`'s `list<string>` lowers through it against guest memory, the same
// [StoreList]/[StoreString] the model heap runs. A kind it does not compose refuses by name — guest-driven,
// a later guest that lowers one extends this rather than replaces it, as #1676's f64 did.
func StoreVia(h Heap, v Value, ptr int) error {
	if n := intBytes(v.Type.Kind); n > 0 {
		return h.StoreInt(v.u, ptr, n)
	}
	v = despecializeValue(v) // an enum or option is stored as its variant (ADR 0116)
	switch v.Type.Kind {
	case KindFlags:
		n, err := flagsLayout(v.Type)
		if err != nil {
			return err
		}
		return h.StoreInt(v.u, ptr, n)
	case KindF32:
		// def:encode_float_as_i32, with a NaN canonicalized (the deterministic profile), as the model heap's
		// own store arm writes it. Composable since #1676, in both directions at once: LoadVia reads it back.
		return h.StoreInt(uint64(canonicalizeNaN32(uint32(v.u))), ptr, 4)
	case KindF64:
		// NEUTER, run: drop this arm, and the symmetry control finds f64 one-directional, both f64 round
		// trips fail, and `async/cross-abi-calls`' seven f64-carrying rows fail at the retptr store.
		return h.StoreInt(canonicalizeNaN64(v.u), ptr, 8)
	case KindString:
		return StoreStringValue(h, v, ptr) // the value's hint chooses the arm (#1663)
	case KindList:
		return StoreList(h, v, ptr, func(e Value, p int) error { return StoreVia(h, e, p) })
	case KindRecord:
		// Added in the same slice as LoadVia's record arm, deliberately: the symmetry control
		// (TestLoadViaIsStoreViasMirrorOverTheSameKinds) allows exactly two one-directional kinds, so a
		// kind landing on one side alone has to either grow that allow-set or fail. Landing both is the
		// cheaper half of that choice and the one the chair ordered.
		return StoreRecord(h, v, ptr, func(e Value, p int) error { return StoreVia(h, e, p) })
	case KindVariant:
		return StoreVariant(h, v, ptr, func(e Value, p int) error { return StoreVia(h, e, p) })
	case KindOwn:
		// The guest heap writes an already-minted handle (the host mints it before building the value,
		// so `v.u` is the handle index, not a rep). The model heap's KindOwn assigns the index via its
		// table instead; both write the i32 at `ptr`.
		return h.StoreInt(v.u, ptr, 4)
	default:
		return fmt.Errorf("canon: StoreVia: kind %s is not heap-composable (guest-driven; the concrete heap lowers it)", v.Type.Kind)
	}
}

// StoreVariant lowers a `variant`/`result` (CanonicalABI.md `store_variant`): the discriminant, then the
// selected case's payload — via `storeElem` — at the case offset (aligned to the cases' max alignment).
// `store`'s `KindVariant` calls it with the full element store (so the definitions.py variant/result
// fixtures verify the framing), and `StoreVia` calls it against guest memory with the guest element
// store; the framing is shared regardless (ADR 0083, #724).
func StoreVariant(h Heap, v Value, ptr int, storeElem func(Value, int) error) error {
	cases := v.Type.Cases
	discSize := size(Type{Kind: discriminantType(len(cases))})
	if err := h.StoreInt(v.u, ptr, discSize); err != nil {
		return err
	}
	if v.payload != nil {
		off := alignTo(ptr+discSize, maxCaseAlignment(cases))
		return storeElem(*v.payload, off)
	}
	return nil
}

// LoadVariant lifts a `variant` (`load_variant`, def:load_variant) — [StoreVariant]'s mirror, with the
// payload load injected the same way. The model heap's `load` reaches it with its full element load, so
// the variant and result fixtures verify the framing that [LoadVia] runs against guest memory.
//
// The case index is the guest's word, so an out-of-range one traps (def:load_variant:"trap_if(case_index >= len(cases))")
// rather than indexing past the cases.
func LoadVariant(h ReadHeap, t Type, ptr int, loadElem func(Type, int) (Value, error)) (Value, error) {
	cases := t.Cases
	if len(cases) == 0 {
		// A variant with no cases has no discriminant type (def:discriminant_type:"assert(0 < n < (1 << 32))").
		return Value{}, fmt.Errorf("canon: load_variant: a variant with no cases has no layout")
	}
	discSize := size(Type{Kind: discriminantType(len(cases))})
	b, err := h.ReadBytes(ptr, discSize)
	if err != nil {
		return Value{}, fmt.Errorf("canon: reading a variant discriminant at %d: %w", ptr, err)
	}
	var ci uint64
	for i := range discSize {
		ci |= uint64(b[i]) << (8 * i)
	}
	if ci >= uint64(len(cases)) {
		return Value{}, fmt.Errorf("canon: load_variant: case index %d out of range", ci)
	}
	c := cases[ci]
	var payload *Value
	if c.Type != nil {
		off := alignTo(ptr+discSize, maxCaseAlignment(cases))
		pv, err := loadElem(*c.Type, off)
		if err != nil {
			return Value{}, err
		}
		payload = &pv
	}
	return Variant(t, c.Name, payload)
}

// LiftFlatVariant lifts a `variant` from the head of a flat core-value sequence (def:lift_flat_variant), and an
// `enum`, an `option` or a `result` too, since each despecializes to one (def:despecialize). It returns the
// value and the count of words it consumed, which is the variant's whole flat width (def:flatten_variant)
// whichever case was chosen. The payload lift is injected, as [LoadVariant]'s payload load is, so the framing
// is the codec's and a caller lifts the payload over its own memory. Each word is a core value's bits in its
// own slot's type, a float as its bit pattern.
//
// # The rule, as the pin states it
//
// The case index is the first word, and an index past the cases traps
// (def:lift_flat_variant:"trap_if(case_index >= len(cases))"). The payload is lifted from the slots after it,
// and **each slot has the joined type of every case's flat type at that position** (def:join), not the chosen
// case's own. So a slot is coerced back to the type the payload wants before the payload sees it, the four
// coercions of def:lift_flat_variant's `CoerceValueIter`: an i32 slot read as an f32 is its bits reinterpreted
// (def:lift_flat_variant:"case ('i32', 'f32') : return decode_i32_as_float(x)"), an i64 slot read as an i32 or
// an f32 is wrapped to its low 32 bits (def:lift_flat_variant:"case ('i64', 'i32') : return wrap_i64_to_i32(x)"),
// and an i64 slot read as an f64 is its bits reinterpreted
// (def:lift_flat_variant:"case ('i64', 'f64') : return decode_i64_as_float(x)"). Here a word already is its
// bits, so a reinterpretation keeps them and a wrap masks them: that is `coerce`, which the model heap's own
// flat lift reached through its iterator before this was extracted. The slots the chosen case does not fill
// are drained unread (def:lift_flat_variant:"_ = vi.next(have)"), which is why the count is the variant's.
//
// # Why exported, and why the model heap goes through it (#1320)
//
// The component layer's `task.return` lifts its flat parameters over guest memory, and had no variant arm, so
// a `result` from an async-lifted export trapped where wasmtime 49.0.3 runs it. The model heap's `liftFlat`
// had the arm, as a method over its own iterator and memory. The join and the coercions are the part a second
// copy would get wrong, so they are extracted here and `liftFlat`'s variant arm calls this: the differential
// against definitions.py over gen/cases.json (`variant-mixed-flat`'s u32/f64 join among them) then verifies
// the framing the component layer runs.
//
// **Neuters, run.** `coerce`'s i64→f64 arm converting the integer rather than reinterpreting its bits
// (`math.Float64bits(float64(int64(bits)))`): the differential's `variant-mixed-flat` fails, and the component
// layer's mixed-b row (task-return-variant.reading) lifts b(4.614256656552046e+18) where wasmtime 49.0.3 reads
// b(3.141592653589793). Skipping the coercion outright (`coerced[i] = words[1+i]`) fails nothing, and that is
// a property of this representation rather than a gap: a word is already its bits, so a reinterpretation is
// the identity, and every consumer of a 32-bit slot masks to its low 32 bits, so the wrap is too. The
// case-index check removed: bad-case indexes past the cases and panics.
func LiftFlatVariant(t Type, words []uint64, liftPayload func(payload Type, words []uint64) (Value, int, error)) (Value, int, error) {
	vt := despecialize(t)
	if vt.Kind != KindVariant {
		return Value{}, 0, fmt.Errorf("canon: LiftFlatVariant on non-variant type %s", t.Kind)
	}
	// The flat form is computed by `flattenType`, which panics on a kind it has no flat type for, so a type
	// LoadFlat would refuse is refused here by the same predicate and named. A variant with no cases is one.
	if k, bad := unflattenable(vt, 0); bad {
		return Value{}, 0, fmt.Errorf("canon: lift_flat_variant: kind %s has no flat form here", k)
	}
	flat := flattenVariant(vt.Cases)
	if len(words) < len(flat) {
		return Value{}, 0, fmt.Errorf("canon: lift_flat_variant: a %s has %d flat value(s) left, want %d",
			t, len(words), len(flat))
	}
	// An i32 slot's word is the unsigned 32-bit value (the model's iterator yields one), so the index is read
	// from the low 32 bits and compared unsigned.
	ci := uint64(uint32(words[0]))
	if ci >= uint64(len(vt.Cases)) {
		return Value{}, 0, fmt.Errorf("canon: lift_flat_variant: case index %d out of range [0, %d)",
			ci, len(vt.Cases))
	}
	c := vt.Cases[ci]
	var payload *Value
	if c.Type != nil {
		want := flattenType(*c.Type)
		coerced := make([]uint64, len(want))
		for i, w := range want {
			coerced[i] = coerce(flat[1+i], w, words[1+i])
		}
		pv, n, err := liftPayload(*c.Type, coerced)
		if err != nil {
			return Value{}, 0, err
		}
		if n != len(want) {
			return Value{}, 0, fmt.Errorf("canon: lift_flat_variant: case %q's %s payload consumed %d flat "+
				"value(s) of its %d", c.Name, *c.Type, n, len(want))
		}
		payload = &pv
	}
	v, err := Variant(vt, c.Name, payload)
	if err != nil {
		return Value{}, 0, err
	}
	return respecialize(t, v), len(flat), nil
}

// ResourceHandle is one entry in a component instance's handle table (def:ResourceHandle): the resource
// type it names, the representation the type's implementation chose, whether the entry owns it, and how
// many borrows of it are lent out. A borrow handle carries its `borrow_scope`, the count of the borrows its
// task holds (AddBorrow, ADR 0188). It was not carried while nothing minted a borrow handle (ADR 0117).
type ResourceHandle struct {
	rt       int
	rep      uint32
	own      bool
	numLends int          // raised by LiftBorrow, def:Subtask.add_lender:"lending_handle.num_lends += 1"; lowered by EndLend
	scope    *BorrowScope // a borrow handle's task's count (def:add_borrow); nil for an own
}

// BorrowScope is a task's count of the borrow handles it holds (def:Task.num_borrows): raised by def:add_borrow,
// lowered by a borrow handle's drop (def:canon_resource_drop:"h.borrow_scope.num_borrows -= 1"), and required to be
// zero when the task returns (def:Task.return_:"trap_if(self.num_borrows > 0)"). The table's user guards it with the
// table's own lock.
type BorrowScope struct{ n int }

// Live is how many borrow handles of the scope's task are still held.
func (s *BorrowScope) Live() int { return s.n }

// EndBorrow is a borrow handle's drop's half of its scope's count. It does nothing for an own.
func (h *ResourceHandle) EndBorrow() {
	if h.scope != nil {
		h.scope.n--
	}
}

// RT is the resource type the handle names. Its meaning belongs to the table's user: a type-space
// ordinal in the model heap, a host resource's identity in the engine (ADR 0117).
func (h *ResourceHandle) RT() int { return h.rt }

// Rep is the representation the resource's implementation chose for this value.
func (h *ResourceHandle) Rep() uint32 { return h.rep }

// Own reports whether the entry owns the resource, rather than borrowing it.
func (h *ResourceHandle) Own() bool { return h.own }

// Lends is how many borrows of this handle are lent to calls still in progress.
func (h *ResourceHandle) Lends() int { return h.numLends }

// EndLend ends one lend LiftBorrow began — def:Subtask.deliver_resolve:"h.num_lends -= 1", run when the
// call the borrow was lent to returns. An EndLend with no lend outstanding is an engine bug rather than a
// guest's, so it panics instead of letting the count go negative and admit a later drop.
func (h *ResourceHandle) EndLend() {
	if h.numLends <= 0 {
		panic("canon: EndLend on a handle with no lend outstanding")
	}
	h.numLends--
}

// HandleTable is a component instance's handle table (def:Table): a slot array whose index 0 is a
// reserved sentinel, plus a free list. Add/Get/Remove mirror the reference model, so a lowered handle's
// index and the table's shape match byte-for-byte.
//
// **Exported so that production uses the table the reference fixtures test** (ADR 0117). It was the model
// heap's alone, while the host kept its stream and error handles in two private maps that shared no
// numbering with it and freed nothing.
type HandleTable struct {
	array []*ResourceHandle // array[0] is the reserved nil sentinel
	free  []int
}

// NewHandleTable returns an empty table, its slot 0 reserved.
func NewHandleTable() *HandleTable { return &HandleTable{array: []*ResourceHandle{nil}} }

// MaxHandleTableLength is the reference's bound on a table's index, def:Table.MAX_LENGTH.
const MaxHandleTableLength = 1<<28 - 1

// AddBorrow places a new borrow handle in the table, counted in scope (def:add_borrow), and returns its index.
func (tb *HandleTable) AddBorrow(rt int, rep uint32, scope *BorrowScope) int {
	i := tb.Add(rt, rep, false)
	tb.array[i].scope = scope
	scope.n++
	return i
}

// Full reports whether an Add would pass the reference's bound: no slot is free to reuse, and the next index would
// exceed MaxHandleTableLength (def:Table.add:"trap_if(i > Table.MAX_LENGTH)"). A caller that must trap there asks
// first, since Add itself does not refuse.
func (tb *HandleTable) Full() bool { return len(tb.free) == 0 && len(tb.array) > MaxHandleTableLength }

// Add places a new handle in the table and returns its index (def:Table.add), reusing the most recently
// freed slot first.
func (tb *HandleTable) Add(rt int, rep uint32, own bool) int {
	h := &ResourceHandle{rt: rt, rep: rep, own: own}
	if n := len(tb.free); n > 0 {
		i := tb.free[n-1]
		tb.free = tb.free[:n-1]
		tb.array[i] = h
		return i
	}
	i := len(tb.array)
	tb.array = append(tb.array, h)
	return i
}

// Get returns the handle at index i, refusing an index the table does not hold (def:Table.get). That
// refusal is what makes an index minted in one instance's table meaningless in another's.
func (tb *HandleTable) Get(i int) (*ResourceHandle, error) {
	if i < 0 || i >= len(tb.array) || tb.array[i] == nil {
		return nil, fmt.Errorf("canon: handle index %d is not live", i)
	}
	return tb.array[i], nil
}

// Remove takes the handle at index i out of the table and frees its slot (def:Table.remove).
func (tb *HandleTable) Remove(i int) (*ResourceHandle, error) {
	h, err := tb.Get(i)
	if err != nil {
		return nil, err
	}
	tb.array[i] = nil
	tb.free = append(tb.free, i)
	return h, nil
}

// Each calls f on every live handle, in index order — def:Table.__iter__, which yields every slot that is
// not None. It is how an instance's teardown finds the owns it still holds (ADR 0118). f must not add to or
// remove from the table.
func (tb *HandleTable) Each(f func(i int, h *ResourceHandle)) {
	for i, h := range tb.array {
		if h != nil {
			f(i, h)
		}
	}
}

// LiftOwn consumes an owned handle at index i, of resource type rt, and returns its rep (def:lift_own). A
// missing slot, a wrong type, a lent handle, or a borrow in an own position is refused. The order is the
// reference's, removal first, so a refused lift has freed the slot just as the trap it stands for would.
func (tb *HandleTable) LiftOwn(i, rt int) (uint32, error) {
	hnd, err := tb.Remove(i)
	if err != nil {
		return 0, err
	}
	if hnd.rt != rt {
		return 0, fmt.Errorf("canon: lift_own: handle rt %d != expected %d", hnd.rt, rt)
	}
	if hnd.numLends != 0 {
		return 0, fmt.Errorf("canon: lift_own: handle has %d active lends", hnd.numLends)
	}
	if !hnd.own {
		return 0, fmt.Errorf("canon: lift_own: handle is a borrow, not an own")
	}
	return hnd.rep, nil
}

// LiftBorrow lends the handle at index i, of resource type rt, to a call (def:lift_borrow). A missing slot
// or a wrong type is refused; otherwise the handle's lend count rises until the caller's EndLend. The
// handle stays in the table, because the guest still holds it while the callee borrows it.
func (tb *HandleTable) LiftBorrow(i, rt int) (*ResourceHandle, error) {
	hnd, err := tb.Get(i)
	if err != nil {
		return nil, err
	}
	if hnd.rt != rt {
		return nil, fmt.Errorf("canon: lift_borrow: handle rt %d != expected %d", hnd.rt, rt)
	}
	hnd.numLends++
	return hnd, nil
}

// Drop is `canon resource.drop`'s table half (def:canon_resource_drop). It removes the handle at index i,
// refusing a missing slot, a wrong type, and — the rule the drop exists to enforce — a handle with a lend
// outstanding (def:canon_resource_drop:"trap_if(h.num_lends != 0)"). The caller runs the destructor for an
// own, and lowers a borrow handle's scope (ResourceHandle.EndBorrow).
func (tb *HandleTable) Drop(i, rt int) (*ResourceHandle, error) {
	hnd, err := tb.Remove(i)
	if err != nil {
		return nil, err
	}
	if hnd.rt != rt {
		return nil, fmt.Errorf("canon: resource.drop: handle rt %d != expected %d", hnd.rt, rt)
	}
	// NEUTER THIS check, and TestHandleTableLifecycleFollowsTheReference's lent-own row drops a handle a
	// call is still borrowing.
	if hnd.numLends != 0 {
		return nil, fmt.Errorf("canon: resource.drop: handle has %d active lends", hnd.numLends)
	}
	return hnd, nil
}

// realloc is the four-argument cabi_realloc contract (origPtr, origSize, align, newSize). Current
// callers all allocate fresh (origPtr 0); the grow path (utf16/latin1 string re-encode, list realloc)
// arrives with a non-zero origPtr in a later increment, so the parameters are the ABI's, not dead.
// (Reached now through the `Heap.Realloc` wrapper too, whose interface signature keeps every parameter.)
func (h *heap) realloc(origPtr, origSize, align, newSize int) (int, error) {
	if origPtr != 0 && newSize < origSize {
		ret := alignTo(origPtr, align)
		h.calls = append(h.calls, reallocCall{Args: [4]int{origPtr, origSize, align, newSize}, Ret: ret})
		return ret, nil
	}
	ret := alignTo(h.lastAlloc, align)
	h.lastAlloc = ret + newSize
	if h.lastAlloc > len(h.mem) {
		return 0, fmt.Errorf("canon: heap exhausted (need %d, have %d)", h.lastAlloc, len(h.mem))
	}
	copy(h.mem[ret:ret+origSize], h.mem[origPtr:origPtr+origSize])
	h.calls = append(h.calls, reallocCall{Args: [4]int{origPtr, origSize, align, newSize}, Ret: ret})
	return ret, nil
}

// Canonical NaN bit patterns (CanonicalABI.md; DETERMINISTIC_PROFILE in the reference model). A NaN is
// canonicalized on lower and lift; a non-NaN (including negative zero) is passed through unchanged.
const (
	canonicalNaN32 = 0x7fc00000
	canonicalNaN64 = 0x7ff8000000000000
)

// canonicalizeNaN32 returns bits unchanged unless they are a NaN, in which case the canonical NaN. A
// negative zero is not a NaN and is preserved.
func canonicalizeNaN32(bits uint32) uint32 {
	if bits&0x7f800000 == 0x7f800000 && bits&0x007fffff != 0 {
		return canonicalNaN32
	}
	return bits
}

func canonicalizeNaN64(bits uint64) uint64 {
	if bits&0x7ff0000000000000 == 0x7ff0000000000000 && bits&0x000fffffffffffff != 0 {
		return canonicalNaN64
	}
	return bits
}

// CanonicalizeNaN32 and CanonicalizeNaN64 are the codec's own NaN rule for a caller that moves float bits
// without a Value: the intra-instance future copy (#1006), which is a lift then a lower in the pin.
func CanonicalizeNaN32(bits uint32) uint32 { return canonicalizeNaN32(bits) }

// CanonicalizeNaN64 is CanonicalizeNaN32 for f64.
func CanonicalizeNaN64(bits uint64) uint64 { return canonicalizeNaN64(bits) }

// ElemSize is the codec's own layout of a type, `size`, for a caller that moves elements without a Value: a stream
// copy strides by its element's size (def:ReadableGuestBuffer.read, ADR 0124). One layout, so the stride a copy takes
// is the one a list's lift takes. It panics on a type the codec does not model, as `size` does, so the caller builds
// t through the codec's type bridge, which refuses one.
func ElemSize(t Type) int { return size(t) }

// Alignment is ElemSize's alignment, `alignment`: a stream buffer's pointer is checked against it (def:GuestBuffer).
func Alignment(t Type) int { return alignment(t) }

// storeInt writes the low nbytes of v little-endian at ptr. A signed value is held in Value.u as its
// two's-complement bits, so the same low-byte copy serves signed and unsigned.
func (h *heap) storeInt(v uint64, ptr, nbytes int) {
	for i := range nbytes {
		h.mem[ptr+i] = byte(v >> (8 * i))
	}
}

// store writes v into h.mem at ptr (CanonicalABI.md `store`). ptr must be aligned and have room for
// size(v.Type); a string's or list's payload is allocated through realloc and its (ptr, length) pair is
// written at ptr.
func (h *heap) store(v Value, ptr int) error {
	if n := intBytes(v.Type.Kind); n > 0 {
		h.storeInt(v.u, ptr, n)
		return nil
	}
	v = despecializeValue(v) // the model's `match despecialize(t)` (def:store), ADR 0116
	switch v.Type.Kind {
	case KindFlags:
		// `store_flags`: the packed integer at the flags' own width (def:store_flags).
		n, err := flagsLayout(v.Type)
		if err != nil {
			return err
		}
		h.storeInt(v.u, ptr, n)
		return nil
	case KindF32:
		h.storeInt(uint64(canonicalizeNaN32(uint32(v.u))), ptr, 4)
		return nil
	case KindF64:
		h.storeInt(canonicalizeNaN64(v.u), ptr, 8)
		return nil
	case KindString:
		// The one string lowering, shared with the host's canon adapter (#719): `*heap` is a Heap, so
		// this is the same code the guest-memory heap runs, verified by the string fixtures.
		return StoreStringValue(h, v, ptr)
	case KindList:
		// The one list framing, shared with the host's canon adapter (#718): `*heap` is a Heap and
		// `h.store` is the full element store, so this is the same StoreList the guest-memory heap runs,
		// verified by the definitions.py list fixtures.
		return StoreList(h, v, ptr, h.store)
	case KindVariant:
		// The one variant framing, shared with the host's canon adapter (#724): `h.store` is the full
		// payload store, so this is the same StoreVariant the guest-memory heap runs, verified by the
		// definitions.py variant/result fixtures.
		return StoreVariant(h, v, ptr, h.store)
	case KindRecord:
		// The one record framing, shared with the host's canon adapter: `h.store` is the full field
		// store, so this is the same StoreRecord the guest-memory heap runs, verified by the
		// definitions.py record fixtures — including both padding shapes.
		return StoreRecord(h, v, ptr, h.store)
	case KindOwn:
		// The model heap assigns the handle index through its own table (add_own); the guest heap
		// receives an already-minted handle (StoreVia's KindOwn). Both write an i32 — the same encoding.
		h.storeInt(uint64(h.lowerOwn(v)), ptr, 4)
		return nil
	default:
		return fmt.Errorf("canon: store: unmodeled kind %s", v.Type.Kind)
	}
}

// StoreRecord lowers a `record` (CanonicalABI.md `store_record`, definitions.py:store_record): each field
// is stored at `align_to(ptr, alignment(field))` via `storeElem`, advancing by the field's `elem_size`.
//
// `storeElem` is injected for [StoreList]'s reason — the model heap can lower any field kind through
// `*heap.store` while a guest heap lowers only the composable ones ([StoreVia]) — and the framing, which
// is where padding lives, is shared regardless.
//
// **The fields are walked in the TYPE's declared order, and the value supplies them by position.** A
// record value stores its fields in descriptor order (see [Record]), so field *i* of the value is field
// *i* of the type; the label is what matched them at construction, and after that the order is the
// layout. Nothing here looks a name up, which is what keeps Go's map iteration order away from the ABI.
func StoreRecord(h Heap, v Value, ptr int, storeElem func(Value, int) error) error {
	fields := v.Type.Fields
	if len(fields) == 0 {
		// Refused before any layout is computed, because the model has no size for it
		// (definitions.py:elem_size_record:"assert(s > 0)") — see sizeRecord. This is one of the error-returning layers that keeps
		// that panic unreachable.
		return fmt.Errorf("canon: store: a record with no fields has no layout in the Canonical ABI")
	}
	if len(v.list) != len(fields) {
		// A value whose field count disagrees with its type is a value nobody built through `Record`.
		// Named rather than indexed into: the alternative is reading past the end of the payload.
		return fmt.Errorf("canon: store: a record of %d field(s) carries %d value(s)",
			len(fields), len(v.list))
	}
	at := ptr
	for i := range fields {
		at = alignTo(at, alignment(fields[i].Type))
		if err := storeElem(v.list[i], at); err != nil {
			return fmt.Errorf("canon: store: record field %q: %w", fields[i].Name, err)
		}
		at += size(fields[i].Type)
	}
	return nil
}

// LoadRecord lifts a `record` (`load_record`, definitions.py:load_record) — [StoreRecord]'s mirror, with
// the per-field load injected the same way.
func LoadRecord(h ReadHeap, t Type, ptr int, loadElem func(Type, int) (Value, error)) (Value, error) {
	if len(t.Fields) == 0 {
		return Value{}, fmt.Errorf("canon: load: a record with no fields has no layout in the Canonical ABI")
	}
	vals := make([]Value, len(t.Fields))
	at := ptr
	for i := range t.Fields {
		at = alignTo(at, alignment(t.Fields[i].Type))
		v, err := loadElem(t.Fields[i].Type, at)
		if err != nil {
			return Value{}, fmt.Errorf("canon: load: record field %q: %w", t.Fields[i].Name, err)
		}
		vals[i] = v
		at += size(t.Fields[i].Type)
	}
	// Built positionally rather than through `Record`'s map, because the fields are already in
	// descriptor order and going via a map would add an order-losing round trip for nothing.
	return Value{Type: t, list: vals}, nil
}

// storeListData allocates the element region through the heap's realloc, stores each element into it via
// storeElem, and returns its pointer — the shared core of a list store ([StoreList], which adds the
// (ptr, count) header) and a list flat-lower (which returns the pointer and count as flat values). One
// element loop over a [Heap], not one per operation.
func storeListData(h Heap, v Value, storeElem func(Value, int) error) (int, error) {
	elem := *v.Type.Elem
	es := size(elem)
	// **Through `ListByteLength`, not a bare `len(v.list)*es`.** It was the bare multiplication until the
	// #924 review asked whether the "one place the product is computed" claim was true in the code — it
	// was not. On the store side the count comes from a host-built value rather than a guest word, so the
	// overflow is far-fetched here; routing it through the one guard anyway is what makes the claim
	// checkable instead of merely intended, and it bounds the store side by `REALLOC_I32_MAX` the way
	// definitions.py:store_list_into_range:"assert(byte_length <= REALLOC_I32_MAX)" does.
	byteLen, err := ListByteLength(v.listLen(), es)
	if err != nil {
		return 0, err
	}
	p, err := h.Realloc(0, 0, alignment(elem), byteLen)
	if err != nil {
		return 0, err
	}
	switch v.u {
	case listPacked:
		// The packed bytes are already each element's canonical store, so they are written `StringChunk` at
		// a time through one buffer, as a string is (contract §3 SP-1).
		var buf []byte
		for off := 0; off < len(v.s); {
			n := min(StringChunk, len(v.s)-off)
			if buf == nil {
				buf = make([]byte, n)
			}
			copy(buf, v.s[off:off+n])
			if err := h.WriteBytes(p+off, buf[:n]); err != nil {
				return 0, err
			}
			off += n
		}
	case listSegmented:
		i := 0
		for _, seg := range v.list {
			for _, e := range seg.list {
				if err := storeElem(e, p+i*es); err != nil {
					return 0, err
				}
				i++
			}
		}
	default:
		for i, e := range v.list {
			if err := storeElem(e, p+i*es); err != nil {
				return 0, err
			}
		}
	}
	return p, nil
}

// flatVal is one lowered core value: its core type ("i32"/"i64"/"f32"/"f64") and its bits.
type flatVal struct {
	kind string
	bits uint64
}

// lowerFlat lowers v to the flat core-value sequence (CanonicalABI.md `lower_flat`). A string or list is
// stored to memory through realloc and lowered as its (pointer, length) pair.
func (h *heap) lowerFlat(v Value) ([]flatVal, error) {
	v = despecializeValue(v) // the model's `match despecialize(t)` (def:lower_flat), ADR 0116
	switch v.Type.Kind {
	case KindBool, KindU8, KindU16, KindU32, KindChar, KindFlags, KindS8, KindS16, KindS32,
		KindU64, KindS64, KindF32, KindF64:
		// Through the one scalar flat lower (ADR 0174), which the engine's host call of an export runs too.
		w, err := LowerFlatScalar(v)
		if err != nil {
			return nil, err
		}
		return []flatVal{{w.Kind, w.Bits}}, nil
	case KindString:
		data := []byte(v.s)
		p, err := h.realloc(0, 0, 1, len(data))
		if err != nil {
			return nil, err
		}
		copy(h.mem[p:p+len(data)], data)
		return []flatVal{{"i32", uint64(p)}, {"i32", uint64(len(data))}}, nil
	case KindList:
		p, err := storeListData(h, v, h.store)
		if err != nil {
			return nil, err
		}
		return []flatVal{{"i32", uint64(p)}, {"i32", uint64(v.listLen())}}, nil
	case KindVariant:
		return h.lowerFlatVariant(v)
	case KindRecord:
		// `lower_flat_record` is the concatenation of the fields' flat lowerings, in declared order —
		// no discriminant and no join, unlike a variant, which is why this is an append rather than a
		// call into the variant's padding logic.
		//
		// **Padding does not appear here at all**, and that is worth stating because it is the one place
		// a record's layout rules do not apply: flat lowering is to a *value sequence*, not to memory,
		// so the alignment that `sizeRecord` computes has no analogue. A reader coming from `store` will
		// look for it.
		if len(v.Type.Fields) == 0 {
			return nil, fmt.Errorf("canon: lowerFlat: a record with no fields has no lowering in the " +
				"Canonical ABI")
		}
		if len(v.list) != len(v.Type.Fields) {
			return nil, fmt.Errorf("canon: lowerFlat: a record of %d field(s) carries %d value(s)",
				len(v.Type.Fields), len(v.list))
		}
		var flat []flatVal
		for i := range v.Type.Fields {
			fv, err := h.lowerFlat(v.list[i])
			if err != nil {
				return nil, fmt.Errorf("canon: lowerFlat: record field %q: %w", v.Type.Fields[i].Name, err)
			}
			flat = append(flat, fv...)
		}
		return flat, nil
	case KindOwn:
		return []flatVal{{"i32", uint64(h.lowerOwn(v))}}, nil
	default:
		return nil, fmt.Errorf("canon: lowerFlat: unmodeled kind %s", v.Type.Kind)
	}
}

// lowerOwn adds an owned handle to the instance table and returns its index (CanonicalABI.md
// add_own, which the pin named lower_own until fcdecfa3). num_lends starts at 0; LiftBorrow and EndLend
// account for it.
func (h *heap) lowerOwn(v Value) int {
	return h.table.Add(v.Type.RT, uint32(v.u), true)
}

// load lifts a value from linear memory (CanonicalABI.md `load`), the inverse of store. A float's NaN
// is canonicalized on lift as on lower; an own handle is consumed from the table (lift_own).
func (h *heap) load(ptr int, t Type) (Value, error) {
	switch t.Kind {
	case KindBool:
		return Bool(h.loadInt(ptr, 1) != 0), nil
	case KindU8:
		return Value{Type: t, u: h.loadInt(ptr, 1)}, nil
	case KindU16:
		return Value{Type: t, u: h.loadInt(ptr, 2)}, nil
	case KindU32:
		return Value{Type: t, u: h.loadInt(ptr, 4)}, nil
	case KindU64:
		return Value{Type: t, u: h.loadInt(ptr, 8)}, nil
	case KindS8:
		return Value{Type: t, u: uint64(int64(int8(h.loadInt(ptr, 1))))}, nil
	case KindS16:
		return Value{Type: t, u: uint64(int64(int16(h.loadInt(ptr, 2))))}, nil
	case KindS32:
		return Value{Type: t, u: uint64(int64(int32(h.loadInt(ptr, 4))))}, nil
	case KindS64:
		return Value{Type: t, u: h.loadInt(ptr, 8)}, nil
	case KindF32:
		return Value{Type: t, u: uint64(canonicalizeNaN32(uint32(h.loadInt(ptr, 4))))}, nil
	case KindF64:
		return Value{Type: t, u: canonicalizeNaN64(h.loadInt(ptr, 8))}, nil
	case KindChar:
		return Char(rune(h.loadInt(ptr, 4)))
	case KindFlags:
		// `load_flags` (def:load_flags), through the one flags word lift so the label-count mask is
		// shared with the flat lift and with LoadVia.
		n, err := flagsLayout(t)
		if err != nil {
			return Value{}, err
		}
		return LiftFlatScalar(t, h.loadInt(ptr, n))
	case KindEnum, KindOption:
		// Read at the despecialized variant type, then given the declared type back (ADR 0116).
		v, err := h.load(ptr, despecialize(t))
		if err != nil {
			return Value{}, err
		}
		return respecialize(t, v), nil
	case KindString:
		// Through the one string lift (#903), where this sliced `h.mem` directly. The differential's
		// fixtures are well-formed so the traps never fired here, which is exactly why they were missing
		// when a guest heap arrived.
		return LoadString(h, ptr)
	case KindList:
		begin := int(h.loadInt(ptr, ptrSize))
		n := int(h.loadInt(ptr+ptrSize, ptrSize))
		es := size(*t.Elem)
		vals := make([]Value, n)
		for i := range n {
			ev, err := h.load(begin+i*es, *t.Elem)
			if err != nil {
				return Value{}, err
			}
			vals[i] = ev
		}
		return List(*t.Elem, vals...)
	case KindVariant:
		return h.loadVariant(ptr, t)
	case KindRecord:
		// The one record framing, as the store side uses: `h.load` is the full field load, so the
		// definitions.py record fixtures verify this path and the guest-memory one through the same
		// function.
		// Wrapped rather than reordering either signature: `*heap.load` takes `(ptr, type)` and the
		// composable loads take `(type, ptr)`, an inconsistency that predates this arm. Adapting here
		// is two lines; renaming a parameter order across the package would be a diff whose subject is
		// not records.
		return LoadRecord(h, t, ptr, func(ft Type, at int) (Value, error) { return h.load(at, ft) })
	case KindOwn:
		return h.liftOwn(int(h.loadInt(ptr, 4)), t)
	default:
		return Value{}, fmt.Errorf("canon: load: unmodeled kind %s", t.Kind)
	}
}

// loadVariant reads a variant's discriminant, aligns to the cases' max alignment, and loads the
// selected case's payload (CanonicalABI.md load_variant) — through [LoadVariant], the one variant lift
// framing, so the definitions.py variant fixtures verify the function LoadVia runs against guest memory.
func (h *heap) loadVariant(ptr int, t Type) (Value, error) {
	return LoadVariant(h, t, ptr, func(ct Type, at int) (Value, error) { return h.load(at, ct) })
}

// liftOwn consumes an owned handle at table index i (CanonicalABI.md lift_own), trapping a missing
// slot, a wrong resource type, a lent handle, or a borrow in an own position — through the table's own
// LiftOwn, the one the engine's host resources use (ADR 0117).
func (h *heap) liftOwn(i int, t Type) (Value, error) {
	rep, err := h.table.LiftOwn(i, t.RT)
	if err != nil {
		return Value{}, err
	}
	return Own(t.RT, rep), nil
}

// coreValueIter is a cursor over a flat core-value sequence (CanonicalABI.md CoreValueIter). next
// coerces the slot's declared type to the wanted type — the inverse of the variant flat widening.
type coreValueIter struct {
	types []string
	vals  []uint64
	i     int
}

func (it *coreValueIter) next(want string) uint64 {
	have := it.types[it.i]
	v := it.vals[it.i]
	it.i++
	return coerce(have, want, v)
}

// coerce narrows a joined variant slot back to a payload's own flat type. Bits are preserved (a float
// already lives as its bit pattern); a wider integer slot is truncated to its low word.
func coerce(have, want string, bits uint64) uint64 {
	switch {
	case have == want, have == "i32" && want == "f32":
		return bits
	case have == "i64" && (want == "i32" || want == "f32"):
		return bits & 0xffffffff
	case have == "i64" && want == "f64":
		return bits
	default:
		panic(fmt.Sprintf("canon: coerce %s->%s is not a variant widening inverse", have, want))
	}
}

// liftFlat reconstructs a value from a flat core-value sequence (CanonicalABI.md lift_flat), the inverse
// of lowerFlat. A string or list reads its (pointer, length) from the flat values and its elements from
// memory; a variant reads the discriminant, lifts the selected case's payload with slot coercion, and
// drains the unused joined slots.
func (h *heap) liftFlat(it *coreValueIter, t Type) (Value, error) {
	switch t.Kind {
	case KindBool, KindU8, KindU16, KindU32, KindU64, KindS8, KindS16, KindS32, KindS64,
		KindF32, KindF64, KindChar, KindFlags:
		// **One scalar flat lift** (#903), where these were thirteen arms here and a second set of the
		// same conversions in the component layer's `task.return`. The core type to pull is the kind's own
		// flat type rather than a literal per arm — `flattenType` is the authority on which word a scalar
		// occupies, so an arm cannot disagree with it. Flags is one word too (`lift_flat_flags`, ADR 0116).
		return LiftFlatScalar(t, it.next(flattenType(t)[0]))
	case KindEnum, KindOption:
		v, err := h.liftFlat(it, despecialize(t))
		if err != nil {
			return Value{}, err
		}
		return respecialize(t, v), nil
	case KindString:
		// Through the one string lift (#903). The flat form supplies the two words from the core value
		// iterator rather than from memory, which is why it calls the range function and `load` calls the
		// header one.
		begin := int(it.next("i32"))
		n := int(it.next("i32"))
		return LoadStringFromRange(h, begin, n)
	case KindList:
		begin := int(it.next("i32"))
		n := int(it.next("i32"))
		es := size(*t.Elem)
		vals := make([]Value, n)
		for i := range n {
			ev, err := h.load(begin+i*es, *t.Elem)
			if err != nil {
				return Value{}, err
			}
			vals[i] = ev
		}
		return List(*t.Elem, vals...)
	case KindVariant:
		// Through [LiftFlatVariant] (#1320), which owns the case index, the join's coercions and the drain, so
		// this differential verifies the framing the component layer's `task.return` runs. The payload is
		// lifted from a sub-iterator over the coerced words, typed with the payload's own flat types, so its
		// `next` coerces nothing further: the coercion happened once, in the framing.
		v, n, err := LiftFlatVariant(t, it.vals[it.i:], func(pt Type, ws []uint64) (Value, int, error) {
			sub := &coreValueIter{types: flattenType(pt), vals: ws}
			pv, perr := h.liftFlat(sub, pt)
			return pv, sub.i, perr
		})
		if err != nil {
			return Value{}, err
		}
		it.i += n
		return v, nil
	case KindRecord:
		// `lift_flat_record`: each field lifted in declared order from the same iterator, so the fields
		// consume consecutive slots. **No draining**, unlike the variant arm above — a record has no
		// join, so every slot belongs to exactly one field and none is unused.
		if len(t.Fields) == 0 {
			return Value{}, fmt.Errorf("canon: liftFlat: a record with no fields has no lowering in the " +
				"Canonical ABI")
		}
		fields := make(map[string]Value, len(t.Fields))
		for i := range t.Fields {
			fv, err := h.liftFlat(it, t.Fields[i].Type)
			if err != nil {
				return Value{}, fmt.Errorf("canon: liftFlat: record field %q: %w", t.Fields[i].Name, err)
			}
			fields[t.Fields[i].Name] = fv
		}
		// Through `Record` rather than built positionally, so the constructor's exact-key and
		// structural-type checks run on the lift path too. The fields were produced in descriptor order
		// and are immediately re-keyed by label, which looks redundant and is not: it is the one place a
		// lift's own output is checked against the declared type rather than assumed to match it.
		return Record(t, fields)
	case KindOwn:
		return h.liftOwn(int(it.next("i32")), t)
	default:
		return Value{}, fmt.Errorf("canon: liftFlat: unmodeled kind %s", t.Kind)
	}
}

// loadInt reads the low nbytes little-endian at ptr.
func (h *heap) loadInt(ptr, nbytes int) uint64 {
	var v uint64
	for i := range nbytes {
		v |= uint64(h.mem[ptr+i]) << (8 * i)
	}
	return v
}

// lowerFlatVariant lowers a variant through [LowerFlatVariant], the one framing, with the payload lowered by
// this heap. So the differential's variant, enum, option and result fixtures verify the framing the engine's
// host call of an export runs (ADR 0174).
func (h *heap) lowerFlatVariant(v Value) ([]flatVal, error) {
	words, err := LowerFlatVariant(v, func(p Value) ([]FlatWord, error) {
		fv, perr := h.lowerFlat(p)
		if perr != nil {
			return nil, perr
		}
		ws := make([]FlatWord, len(fv))
		for i, f := range fv {
			ws[i] = FlatWord{Kind: f.kind, Bits: f.bits}
		}
		return ws, nil
	})
	if err != nil {
		return nil, err
	}
	out := make([]flatVal, len(words))
	for i, w := range words {
		out[i] = flatVal{w.Kind, w.Bits}
	}
	return out, nil
}

// FlatWord is one lowered core value, as [LowerFlatScalar] and [LowerFlatVariant] produce it: its core type
// ("i32", "i64", "f32" or "f64") and its bits. A float's bits are its bit pattern.
type FlatWord struct {
	Kind string
	Bits uint64
}

// LowerFlatScalar is `lower_flat` for the one-word kinds (def:lower_flat): `bool`, the eight integers, the two
// floats, `char` and `flags`. It is the codec's own flat-lower arms, exported for the engine's host call of an
// export (ADR 0174) as [LiftFlatScalar] was for `task.return` (#903), so the model heap's `lowerFlat` and the
// engine run one set of conversions and the differential over `gen/cases.json` verifies both.
//
//   - `bool`, `u8`, `u16`, `u32` and `char` are their word as one `i32`;
//   - the signed kinds up to 32 bits are two's complement in one `i32` (def:lower_flat_signed);
//   - `u64` and `s64` are one `i64`;
//   - `f32` and `f64` keep their own core type, with a NaN canonicalized, as the model heap always did;
//   - `flags` is the packed word as one `i32` (def:lower_flat_flags), after its label count is checked.
//
// Any other kind is refused by name: it is not one word.
func LowerFlatScalar(v Value) (FlatWord, error) {
	switch v.Type.Kind {
	case KindBool, KindU8, KindU16, KindU32, KindChar:
		return FlatWord{"i32", v.u}, nil
	case KindFlags:
		if _, err := flagsLayout(v.Type); err != nil {
			return FlatWord{}, err
		}
		return FlatWord{"i32", v.u}, nil
	case KindS8, KindS16, KindS32:
		return FlatWord{"i32", uint64(uint32(v.u))}, nil
	case KindU64, KindS64:
		return FlatWord{"i64", v.u}, nil
	case KindF32:
		return FlatWord{"f32", uint64(canonicalizeNaN32(uint32(v.u)))}, nil
	case KindF64:
		return FlatWord{"f64", canonicalizeNaN64(v.u)}, nil
	default:
		return FlatWord{}, fmt.Errorf("canon: LowerFlatScalar: %s is not a one-word kind", v.Type.Kind)
	}
}

// LowerFlatVariant is `lower_flat_variant`'s framing (def:lower_flat_variant): the case index, then the payload's
// words widened to the joined slot types (def:flatten_variant), then zero padding for the slots a shorter case
// does not fill. An enum or option is despecialized to its variant first (def:despecialize).
//
// **The payload's own words come from `lowerPayload`**, so the caller decides how a payload is lowered. The model
// heap lowers it in place. The engine's host call defers a payload's string or list to the callee's task, and
// gives placeholder words here (ADR 0174, ADR 0098). The widening is the model's: the bits are kept and the slot
// takes the wider type, so a placeholder `i32` pointer in an `i64` slot comes back as an `i64`.
//
// NEUTER, run: drop the zero padding, and nine of TestCodecMatchesReferenceModel's variant and result cases fail
// through the model heap, which lowers through this framing.
func LowerFlatVariant(v Value, lowerPayload func(payload Value) ([]FlatWord, error)) ([]FlatWord, error) {
	v = despecializeValue(v)
	if v.Type.Kind != KindVariant {
		return nil, fmt.Errorf("canon: LowerFlatVariant: %s is not a variant, enum or option", v.Type.Kind)
	}
	flatTypes := flattenVariant(v.Type.Cases)
	out := []FlatWord{{"i32", v.u}} // flatTypes[0] is the "i32" discriminant
	rest := flatTypes[1:]
	if v.payload != nil {
		payload, err := lowerPayload(*v.payload)
		if err != nil {
			return nil, err
		}
		have := flattenType(v.payload.Type)
		if len(payload) != len(have) || len(payload) > len(rest) {
			return nil, fmt.Errorf("canon: LowerFlatVariant: a %s payload lowered to %d word(s), want %d",
				v.payload.Type, len(payload), len(have))
		}
		for i, w := range payload {
			c, err := coerceFlat(have[i], rest[i], flatVal{w.Kind, w.Bits})
			if err != nil {
				return nil, err
			}
			out = append(out, FlatWord{c.kind, c.bits})
		}
		rest = rest[len(payload):]
	}
	for _, want := range rest {
		out = append(out, FlatWord{want, 0})
	}
	return out, nil
}

// coerceFlat widens one payload flat value to the variant's joined slot type. Only the widenings the
// spec allows are legal (equal, or f32→i32, i32→i64, f32→i64, f64→i64); the bits are unchanged because
// flatVal already holds a float's bit pattern.
func coerceFlat(have, want string, fv flatVal) (flatVal, error) {
	if have == want ||
		(have == "f32" && want == "i32") ||
		(have == "i32" && want == "i64") ||
		(have == "f32" && want == "i64") ||
		(have == "f64" && want == "i64") {
		return flatVal{want, fv.bits}, nil
	}
	return flatVal{}, fmt.Errorf("canon: variant flat coercion %s->%s is not allowed", have, want)
}
