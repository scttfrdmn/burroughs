// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package canon

import (
	"fmt"
	"strings"
	"unicode/utf16"
	"unicode/utf8"
)

// The Canonical ABI's three string encodings (#1663). A canon lift or lower names one in its `string-encoding`
// canonopt, and a string crossing it is read and written in that encoding: def:load_string_from_range dispatches
// on it, and def:store_string_into_range on it and on the source string's hint.
//
// **The encoding is the heap's**, as it is the context's in the reference (`cx.opts.string_encoding`): a heap
// whose canon names one implements [EncodedHeap], and any other heap reads and writes utf8. So every lowering and
// lifting that already takes a heap transcodes, with no second path beside it.

// StringEncoding is a canon's `string-encoding` (Binary.md canonopt: 0x00 utf8, 0x01 utf16, 0x02 latin1+utf16).
type StringEncoding uint8

// The three encodings, utf8 first, so the zero value is the canonopt's default.
const (
	UTF8 StringEncoding = iota
	UTF16
	Latin1UTF16
)

func (e StringEncoding) String() string {
	switch e {
	case UTF8:
		return "utf8"
	case UTF16:
		return "utf16"
	case Latin1UTF16:
		return "latin1+utf16"
	default:
		return fmt.Sprintf("string-encoding(%d)", uint8(e))
	}
}

// ParseStringEncoding reads a canonopt's encoding by its text name. "" is the canonopt's default, utf8.
func ParseStringEncoding(s string) (StringEncoding, error) {
	switch s {
	case "", "utf8":
		return UTF8, nil
	case "utf16":
		return UTF16, nil
	case "latin1+utf16":
		return Latin1UTF16, nil
	default:
		return UTF8, fmt.Errorf("canon: string-encoding %q is none of utf8, utf16 and latin1+utf16", s)
	}
}

// EncodedHeap is a [Heap] or [ReadHeap] whose canon names a string encoding. A heap that does not implement it
// reads and writes utf8, the canonopt's default.
type EncodedHeap interface {
	StringEncoding() StringEncoding
}

// encodingOf is h's string encoding: its own, if it names one, and utf8 otherwise.
func encodingOf(h any) StringEncoding {
	if e, ok := h.(EncodedHeap); ok {
		return e.StringEncoding()
	}
	return UTF8
}

// StringHint is the model's hint on a lifted string (def:StringHint): the encoding it was read in, which a store
// reads to choose its arm and its allocation sizes. A string a host makes is utf8.
type StringHint uint8

// The model's four hints.
const (
	HintUTF8 StringHint = iota
	HintUTF16
	HintDynamicLatin1
	HintDynamicUTF16
)

// utf16Tag is def:utf16_tag for a 32-bit memory: the code-unit word's top bit, which marks a latin1+utf16 string
// as utf16.
const utf16Tag = 1 << (ptrSize*8 - 1)

// strHinted is a string value carrying the model's (hint, code units). A utf8 hint is [Str]'s value, whose code
// units are its bytes. Any other is kept in the value's otherwise unused integer word: the units above two bits
// of hint, so a string read in utf16 is written by the arm its hint names, with the allocations the model makes.
func strHinted(s string, hint StringHint, units int) Value {
	if hint == HintUTF8 {
		return Str(s)
	}
	return Value{Type: Type{Kind: KindString}, s: s, u: uint64(units)<<2 | uint64(hint)}
}

// stringSource is a string value's hint and code units: (utf8, its byte length) for [Str]'s value.
func (v Value) stringSource() (hint StringHint, units int) {
	if v.u == 0 {
		return HintUTF8, len(v.s)
	}
	return StringHint(v.u & 3), int(v.u >> 2)
}

// StringHint is a string value's hint and code units, as the model's String carries them (def:String).
func (v Value) StringHint() (StringHint, int, bool) {
	if v.Type.Kind != KindString {
		return 0, 0, false
	}
	h, n := v.stringSource()
	return h, n, true
}

// loadEncodedString is def:load_string_from_range's utf16 and latin1+utf16 arms. The utf8 arm is
// [LoadStringFromRange]'s own, which calls this for the other two.
func loadEncodedString(h ReadHeap, enc StringEncoding, ptr, tagged int) (Value, error) {
	const alignment = 2 // both arms, the latin-1 one included
	var (
		units, byteLength int
		hint              StringHint
		wide              bool
	)
	switch {
	case enc == UTF16:
		units, byteLength, hint, wide = tagged, 2*tagged, HintUTF16, true
	case tagged&utf16Tag != 0:
		units = tagged ^ utf16Tag
		byteLength, hint, wide = 2*units, HintDynamicUTF16, true
	default:
		units, byteLength, hint = tagged, tagged, HintDynamicLatin1
	}
	if tagged < 0 || byteLength > MaxStringByteLength {
		return Value{}, fmt.Errorf("canon: %s string byte length %d is out of range (max %d)",
			enc, byteLength, MaxStringByteLength)
	}
	if ptr < 0 {
		return Value{}, fmt.Errorf("canon: string pointer %d is negative", ptr)
	}
	if ptr != alignTo(ptr, alignment) {
		return Value{}, fmt.Errorf("canon: %s string pointer %d is not aligned to %d", enc, ptr, alignment)
	}
	// The range before the decode, as the model orders its traps.
	if err := h.CheckRange(ptr, byteLength); err != nil {
		return Value{}, fmt.Errorf("canon: reading a %d-byte string at %d: %w", byteLength, ptr, err)
	}
	var b strings.Builder
	if wide {
		b.Grow(byteLength + byteLength/2)
	} else {
		b.Grow(byteLength)
	}
	// Chunked, as the utf8 arm is (ADR 0104): a chunk is even, so a code unit never straddles two, and a
	// surrogate pair that straddles two is carried in `high`.
	var high rune
	for off := 0; off < byteLength; {
		n := min(StringChunk, byteLength-off)
		data, err := h.ReadBytes(ptr+off, n)
		if err != nil {
			return Value{}, fmt.Errorf("canon: reading a %d-byte string at %d: %w", byteLength, ptr, err)
		}
		if !wide {
			for _, c := range data {
				b.WriteRune(rune(c)) // latin-1 is the first 256 code points
			}
			off += n
			continue
		}
		for i := 0; i+1 < len(data); i += 2 {
			u := rune(data[i]) | rune(data[i+1])<<8
			switch {
			case high != 0:
				if !utf16.IsSurrogate(u) || u < 0xDC00 {
					return Value{}, fmt.Errorf("canon: the utf16 string at %d has an unpaired high surrogate %#04x",
						ptr, high)
				}
				b.WriteRune(utf16.DecodeRune(high, u))
				high = 0
			case u >= 0xD800 && u < 0xDC00:
				high = u
			case u >= 0xDC00 && u < 0xE000:
				return Value{}, fmt.Errorf("canon: the utf16 string at %d has an unpaired low surrogate %#04x", ptr, u)
			default:
				b.WriteRune(u)
			}
		}
		off += n
	}
	if high != 0 {
		return Value{}, fmt.Errorf("canon: the utf16 string at %d ends in an unpaired high surrogate %#04x", ptr, high)
	}
	return strHinted(b.String(), hint, units), nil
}

// storeStringValueIntoRange is def:store_string_into_range: the destination's encoding (the heap's) and the
// source's hint choose the arm, as the model's two matches do.
func storeStringValueIntoRange(h Heap, v Value) (ptr, tagged int, err error) {
	s := v.s
	hint, units := v.stringSource()
	switch encodingOf(h) {
	case UTF16:
		if hint == HintUTF8 {
			return storeUTF8ToUTF16(h, s, units)
		}
		return storeStringCopy(h, s, units, 2, 2, 2)
	case Latin1UTF16:
		switch hint {
		case HintDynamicLatin1:
			return storeStringCopy(h, s, units, 1, 2, 1)
		case HintDynamicUTF16:
			return storeProbablyUTF16ToLatin1OrUTF16(h, s, units)
		default: // utf8 and utf16
			return storeStringToLatin1OrUTF16(h, s, units)
		}
	default: // utf8
		switch hint {
		case HintUTF16, HintDynamicUTF16:
			return storeStringToUTF8(h, s, units, 3*units)
		case HintDynamicLatin1:
			return storeStringToUTF8(h, s, units, 2*units)
		default:
			return storeUTF8Copy(h, s)
		}
	}
}

// storeStringCopy is def:store_string_copy for the utf16 and latin-1 destinations (the utf8 one is
// [StoreStringIntoRange]): one allocation of the source's code units at the destination's size, and the copy.
func storeStringCopy(h Heap, s string, units, unitSize, align, write int) (ptr, tagged int, err error) {
	n := unitSize * units
	if ptr, err = h.Realloc(0, 0, align, n); err != nil {
		return 0, 0, err
	}
	wrote, _, err := writeEncoded(h, ptr, s, write, -1)
	if err != nil {
		return 0, 0, err
	}
	if wrote != n {
		// The model's `assert(dst_byte_length == len(encoded))`: a hint whose units do not match its string.
		return 0, 0, fmt.Errorf("canon: a %d-code-unit string encoded to %d bytes, not %d", units, wrote, n)
	}
	return ptr, units, nil
}

// storeStringToUTF8 is def:store_string_to_utf8 (and its two callers, def:store_utf16_to_utf8 and
// def:store_latin1_to_utf8, which name `worst`): an allocation of the source's code units, the ASCII prefix
// written into it, and at the first other code point a reallocation to the worst case, the rest written, and a
// shrink to the encoded length.
func storeStringToUTF8(h Heap, s string, units, worst int) (ptr, tagged int, err error) {
	if ptr, err = h.Realloc(0, 0, 1, units); err != nil {
		return 0, 0, err
	}
	i := 0
	for i < len(s) && s[i] < utf8.RuneSelf {
		i++
	}
	if werr := writeChunks(h, ptr, s[:i]); werr != nil {
		return 0, 0, werr
	}
	if i == len(s) {
		return ptr, units, nil
	}
	if ptr, err = h.Realloc(ptr, units, 1, worst); err != nil {
		return 0, 0, err
	}
	if werr := writeChunks(h, ptr+i, s[i:]); werr != nil {
		return 0, 0, werr
	}
	if worst > len(s) {
		if ptr, err = h.Realloc(ptr, worst, 1, len(s)); err != nil {
			return 0, 0, err
		}
	}
	return ptr, len(s), nil
}

// storeUTF8ToUTF16 is def:store_utf8_to_utf16: an allocation of twice the source's bytes, the string written
// as utf16, and a shrink to its length.
func storeUTF8ToUTF16(h Heap, s string, units int) (ptr, tagged int, err error) {
	worst := 2 * units
	if ptr, err = h.Realloc(0, 0, 2, worst); err != nil {
		return 0, 0, err
	}
	n, _, err := writeEncoded(h, ptr, s, 2, -1)
	if err != nil {
		return 0, 0, err
	}
	if n < worst {
		if ptr, err = h.Realloc(ptr, worst, 2, n); err != nil {
			return 0, 0, err
		}
	}
	return ptr, n / 2, nil
}

// storeStringToLatin1OrUTF16 is def:store_string_to_latin1_or_utf16: latin-1 into an allocation of the source's
// code units while every code point fits, and at the first that does not, a reallocation to twice that, the
// string written as utf16 and tagged.
//
// **The latin-1 prefix is re-encoded from the string, not read back.** The model inflates it in place from memory
// after the reallocation, which reads what the realloc preserved. A realloc that grows must preserve, so the bytes
// are the same.
func storeStringToLatin1OrUTF16(h Heap, s string, units int) (ptr, tagged int, err error) {
	if ptr, err = h.Realloc(0, 0, 2, units); err != nil {
		return 0, 0, err
	}
	n, wide, err := writeEncoded(h, ptr, s, 1, 0x100)
	if err != nil {
		return 0, 0, err
	}
	if !wide {
		if n < units {
			if ptr, err = h.Realloc(ptr, units, 2, n); err != nil {
				return 0, 0, err
			}
		}
		return ptr, n, nil
	}
	worst := 2 * units
	if ptr, err = h.Realloc(ptr, units, 2, worst); err != nil {
		return 0, 0, err
	}
	m, _, err := writeEncoded(h, ptr, s, 2, -1)
	if err != nil {
		return 0, 0, err
	}
	if worst > m {
		if ptr, err = h.Realloc(ptr, worst, 2, m); err != nil {
			return 0, 0, err
		}
	}
	return ptr, m/2 | utf16Tag, nil
}

// storeProbablyUTF16ToLatin1OrUTF16 is def:store_probably_utf16_to_latin1_or_utf16: the string written as utf16,
// kept and tagged if any code point is past latin-1, and otherwise compacted to latin-1 and shrunk.
func storeProbablyUTF16ToLatin1OrUTF16(h Heap, s string, units int) (ptr, tagged int, err error) {
	srcLen := 2 * units
	if ptr, err = h.Realloc(0, 0, 2, srcLen); err != nil {
		return 0, 0, err
	}
	n, wide, err := writeEncoded(h, ptr, s, 2, -1)
	if err != nil {
		return 0, 0, err
	}
	if wide {
		return ptr, n/2 | utf16Tag, nil
	}
	latin1 := n / 2
	if _, _, err = writeEncoded(h, ptr, s, 1, -1); err != nil {
		return 0, 0, err
	}
	if ptr, err = h.Realloc(ptr, srcLen, 2, latin1); err != nil {
		return 0, 0, err
	}
	return ptr, latin1, nil
}

// writeChunks writes s at ptr, StringChunk bytes per heap call.
func writeChunks(h Heap, ptr int, s string) error {
	var buf []byte
	for off := 0; off < len(s); {
		n := min(StringChunk, len(s)-off)
		if buf == nil {
			buf = make([]byte, n)
		}
		copy(buf, s[off:off+n])
		if err := h.WriteBytes(ptr+off, buf[:n]); err != nil {
			return err
		}
		off += n
	}
	return nil
}

// writeEncoded writes s at ptr in code units of `unit` bytes, little-endian utf16 for 2 and latin-1 for 1, and
// StringChunk bytes or so per heap call. It reports the bytes written, and whether a code point is at or past
// latin-1's end. `stop` at 0x100 ends the write at the first such code point, which a latin-1 write must;
// -1 writes the whole string.
func writeEncoded(h Heap, ptr int, s string, unit int, stop rune) (n int, wide bool, err error) {
	buf := make([]byte, 0, min(StringChunk, unit*len(s))+4)
	flush := func() error {
		if len(buf) == 0 {
			return nil
		}
		if werr := h.WriteBytes(ptr+n, buf); werr != nil {
			return werr
		}
		n += len(buf)
		buf = buf[:0]
		return nil
	}
	for _, r := range s {
		if r >= 0x100 {
			wide = true
			if stop >= 0 {
				break
			}
		}
		switch {
		case unit == 1:
			buf = append(buf, byte(r))
		case r >= 0x10000:
			r1, r2 := utf16.EncodeRune(r)
			buf = append(buf, byte(r1), byte(r1>>8), byte(r2), byte(r2>>8))
		default:
			buf = append(buf, byte(r), byte(r>>8))
		}
		if len(buf) >= StringChunk {
			if err := flush(); err != nil {
				return n, wide, err
			}
		}
	}
	return n, wide, flush()
}
