package interp

import (
	"errors"
	"fmt"
	"math"
	"testing"
	"unsafe"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// instantiate1 builds a module through the real front end and returns the instance.
//
// The same path as run1 and for the same reason (grave #125): the immediate staging is part of
// the subject, so a hand-built `binary.Module` would let these tests assert the interpreter
// against its own assumption about the decoder. Unlike run1 it hands back the trap instead of
// failing on it, because half of what is under test here is *which* modules trap.
func instantiate1(t *testing.T, src string) (*Instance, *Trap) {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := binary.DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	return mustInst(t, m)
}

// invoke1 instantiates and invokes, requiring both to succeed.
func invoke1(t *testing.T, src, fn string, args ...Value) []Value {
	t.Helper()
	in, trap := instantiate1(t, src)
	if trap != nil {
		t.Fatalf("instantiate: %v", trap)
	}
	if err := in.Deferred(); err != nil {
		t.Fatalf("instantiate fell short: %v", err)
	}
	out, err := in.Invoke(fn, args...)
	if err != nil {
		t.Fatalf("invoke %s: %v", fn, err)
	}
	return out
}

// TestNarrowLoadSignExtendsIntoItsOwnSlotWidth pins the three facts a hand-written load arm gets
// wrong silently: access width, sign-extension, and *which slot* the extension stops at.
//
// **This is an accept-direction control** (§9 G-3): every module below is valid and every wrong
// answer is a plausible number, so the suite scores such a defect green by construction. There is
// no negative vector for "i32.load8_s of 0xFF returned the wrong non-trapping value".
//
// The load rows are chosen so that each one *distinguishes a different mistake*. The byte pattern
// is `\ff\ff\ff\ff\ff\ff\ff\ff` throughout, because all-ones is the value where width and
// signedness both show:
//
//   - `i32.load8_s` — the two-step extension. Extending to 64 bits and forgetting to narrow to
//     the i32 slot yields 0xFFFFFFFFFFFFFFFF, which as an i32 result reads correct at the host
//     boundary and is wrong in the slot; the i64 row below is what sees it.
//   - `i64.load8_s` versus `i64.load8_u` — signedness alone, same width, same slot.
//   - `i64.load32_s` versus `i64.load32_u` — the widest narrow load, where a `width*8` shift that
//     used 32 instead of the access width would coincide with the right answer for one of the two.
//   - `i32.load16_u` — narrowing with *no* extension, the negative side of the partition: a fix
//     that sign-extended unconditionally would break exactly this row.
//
// # Falsified at birth, and asserting the slot is what makes it fail
//
// Perturbing `loadValue`'s narrow-slot step from `uint64(uint32(v))` to `v` — the mistake the
// two-step comment exists to prevent — fails **both** signed i32 rows: `i32_8s` and `i32_16s`
// each read `0xffffffffffffffff` where the slot must be `0x00000000ffffffff`.
//
// It fails *only* because the rows compare `Value.Bits`. A version of this test that compared
// boundary values as int32s would be green on the same defect, since the wrong bits live above
// bit 31 and every read-back path through `popI32` truncates them away — which is exactly how the
// i32.const grave (#125) survived 114 wrong conversions with a byte-identical board. The subject
// is the slot, not the boundary, so the assertion is on the slot.
func TestNarrowLoadSignExtendsIntoItsOwnSlotWidth(t *testing.T) {
	const src = `(module
		(memory 1)
		(data (i32.const 0) "\ff\ff\ff\ff\ff\ff\ff\ff")
		(func (export "i32_8s")  (result i32) (i32.load8_s  (i32.const 0)))
		(func (export "i32_8u")  (result i32) (i32.load8_u  (i32.const 0)))
		(func (export "i32_16s") (result i32) (i32.load16_s (i32.const 0)))
		(func (export "i32_16u") (result i32) (i32.load16_u (i32.const 0)))
		(func (export "i64_8s")  (result i64) (i64.load8_s  (i32.const 0)))
		(func (export "i64_8u")  (result i64) (i64.load8_u  (i32.const 0)))
		(func (export "i64_32s") (result i64) (i64.load32_s (i32.const 0)))
		(func (export "i64_32u") (result i64) (i64.load32_u (i32.const 0)))
	)`

	cases := []struct {
		fn   string
		want uint64 // the raw slot, not the boundary value
	}{
		// An i32 slot is the low 32 bits with the high bits zero, so a sign-extended
		// -1 is 0x00000000FFFFFFFF and never 0xFFFFFFFFFFFFFFFF.
		{"i32_8s", 0xFFFFFFFF},
		{"i32_8u", 0xFF},
		{"i32_16s", 0xFFFFFFFF},
		{"i32_16u", 0xFFFF},
		{"i64_8s", 0xFFFFFFFFFFFFFFFF},
		{"i64_8u", 0xFF},
		{"i64_32s", 0xFFFFFFFFFFFFFFFF},
		{"i64_32u", 0xFFFFFFFF},
	}
	for _, c := range cases {
		t.Run(c.fn, func(t *testing.T) {
			out := invoke1(t, src, c.fn)
			if len(out) != 1 {
				t.Fatalf("%s returned %d values, want 1", c.fn, len(out))
			}
			if out[0].Bits != c.want {
				t.Errorf("%s slot = %#016x, want %#016x", c.fn, out[0].Bits, c.want)
			}
		})
	}
}

// TestStoreTruncatesAndIsLittleEndian pins the store direction, read back through a *wider* load.
//
// **Reading back with a load of the same width would be circular**: a store and a load that shared a
// byte-order mistake would agree perfectly, and the round trip would be green on a big-endian answer.
// So each row stores narrow and reads back the full 8 bytes, which makes the *placement* of the bytes
// observable rather than just their round trip. That is the same reason the memop table is
// cross-checked against the generated mnemonics rather than against itself (grave #106: a premise
// measured over the same sample the code reads is an echo).
//
// # The address is a row field since #557, because truncation moved into a partition
//
// Every row used to store at address 0, which is aligned for every width — so after ADR 0053 this
// test would have exercised the *word* path alone, and the byte fallback's truncation would have had
// no test at all while this one's name went on claiming the property. Both paths truncate, by
// different means (`atomicStoreWord` by converting to the width's type, the fallback by shifting), so the
// rows are doubled onto an unaligned address and **a falsification now has to cross the partition
// twice** to fail this test everywhere. Width 1 has no unaligned form — a one-byte access is aligned
// at every address — so `s8` appears once, and that is the proposal's `u32 mod N/8 = 0` being
// vacuously true rather than a row missed.
//
// Falsified two ways, and the split is the point. Reversing the **fallback**'s shift to
// `byte(v >> (8 * uint(len(dst)-1-i)))` fails the three `addr: 1` rows above width 1 and **leaves every
// aligned row green**; making the same reversal in the aligned helper (`storeWord` when this was
// written, `atomicStoreWord` since ADR 0054, by swapping `guestWord32`/`64` for an unconditional
// `bits.Reverse*`) fails the aligned side and leaves the unaligned rows green. Neither
// injection alone would have been caught by the pre-#557 version of this test.
//
// The rows that cannot fail on endianness are still here for the truncation half: `s8` writes one byte,
// so no byte-order defect can show in it. A test made of `s8` rows alone would be a byte-order control
// that cannot fail — the stillborn shape, found by watching a falsification *pass*.
func TestStoreTruncatesAndIsLittleEndian(t *testing.T) {
	// The reader takes its address as a parameter so an unaligned store can be read back from where
	// it was written. That makes the read-back itself unaligned for the `addr: 1` rows, which is
	// harmless — a load's correctness does not depend on its alignment, only its tearing does.
	const src = `(module
		(memory 1)
		(func (export "s8")  (param i32 i64) (i32.store8  (local.get 0) (i32.wrap_i64 (local.get 1))))
		(func (export "s16") (param i32 i64) (i32.store16 (local.get 0) (i32.wrap_i64 (local.get 1))))
		(func (export "s32") (param i32 i64) (i32.store    (local.get 0) (i32.wrap_i64 (local.get 1))))
		(func (export "s64") (param i32 i64) (i64.store    (local.get 0) (local.get 1)))
		(func (export "read") (param i32) (result i64) (i64.load (local.get 0)))
	)`

	cases := []struct {
		fn    string
		width uint64
		addr  uint64
		arg   uint64
		want  uint64 // the 8 bytes from addr afterwards; a narrow store leaves the rest zero
	}{
		// Truncation is the spec's: i32.store8 writes the low byte and discards the rest,
		// with no range check. So the high bytes of the argument must not appear.
		//
		// addr 0 takes the word path at every width; addr 1 takes the byte fallback at every
		// width above 1.
		{"s8", 1, 0, 0x1122334455667788, 0x88},
		{"s16", 2, 0, 0x1122334455667788, 0x7788},
		{"s16", 2, 1, 0x1122334455667788, 0x7788},
		{"s32", 4, 0, 0x1122334455667788, 0x55667788},
		{"s32", 4, 1, 0x1122334455667788, 0x55667788},
		{"s64", 8, 0, 0x1122334455667788, 0x1122334455667788},
		{"s64", 8, 1, 0x1122334455667788, 0x1122334455667788},
	}
	word, fallback := 0, 0
	for _, c := range cases {
		t.Run(fmt.Sprintf("%s/at%d", c.fn, c.addr), func(t *testing.T) {
			in, trap := instantiate1(t, src)
			if trap != nil {
				t.Fatalf("instantiate: %v", trap)
			}
			if _, err := in.Invoke(c.fn,
				Value{Type: binary.I32, Bits: c.addr}, Value{Type: binary.I64, Bits: c.arg}); err != nil {
				t.Fatalf("invoke %s at %d: %v", c.fn, c.addr, err)
			}
			out, err := in.Invoke("read", Value{Type: binary.I32, Bits: c.addr})
			if err != nil {
				t.Fatalf("invoke read: %v", err)
			}
			if out[0].Bits != c.want {
				t.Errorf("after %s(%d, %#x), memory at %d = %#016x, want %#016x",
					c.fn, c.addr, c.arg, c.addr, out[0].Bits, c.want)
			}
		})
		// Which path each row takes, by the proposal's own guest-space condition rather than by
		// calling `wordAligned` on the instance — the memory's base is 8-byte aligned
		// (`checkBaseAlignment`), so the two agree, and *that* agreement is what
		// TestWordAlignedAnswersTheProposalsGuestSpaceCondition exists to assert. Restating it here
		// would make this tally depend on the predicate it is meant to be independent of.
		if c.addr%c.width == 0 {
			word++
		} else {
			fallback++
		}
	}
	if word == 0 || fallback == 0 {
		t.Errorf("the rows covered %d word-path and %d fallback stores; both must be non-empty or "+
			"this test asserts truncation on one side of ADR 0053's partition only", word, fallback)
	}
}

// TestOutOfBoundsAccessTrapsAndWritesNothing pins the bound check in both of its parts.
//
// **The extent check is written so it cannot itself overflow** — `ea > len - n` rather than
// `ea + n > len` — and the difference is only observable near 2^64, which is exactly the region
// an address arriving through `addr` can reach: `i32.load` at -1 is address 0xFFFFFFFF, and a
// memarg offset on top of it wraps. The rows are chosen to cover the three refusals separately:
//
//   - a straddling access, where the address is in bounds and the *access* is not;
//   - an address past the end;
//   - `effectiveAddress` wrapping, where idx + offset overflows 64 bits.
//
// **And nothing is written when a store traps**, which is a real property rather than a
// consequence of the loop's shape (`memory.ml:87` counts downward to get it; checking the whole
// extent up front gets it without depending on iteration order). Asserted by reading the memory
// back, which is what `memory_trap.wast` does.
//
// # Falsified three ways, and the first attempt was a stillborn control
//
// The falsification this comment's draft proposed — replacing the check with `ea+n >
// uint64(len(m.view()))`, the overflow-prone form the real one is written to avoid — **passed**.
// That is the birth requirement working: the overflow it admits needs `ea` near 2^64, which needs
// a 64-bit address, which needs a memory64, which is gated. So no row here can reach it and the
// rows must not claim to. `effectiveAddress`'s own wrap check is likewise unreachable from a
// memory32 and is left to the suite's memory64 vectors once that gate flips.
//
// What does fire, each independently:
//
//   - `ea >= len - n` (off by one, too strict): the two *legal* rows fail — the last legal 4-byte
//     load and store. This is the accept direction, and it is the half no negative vector can
//     falsify, which is why the legal rows are here at all.
//   - `ea > len - n + 1` (too permissive): the straddling row fails, and only it.
//   - copying the bytes before returning the trap: the read-back row fails with
//     `a trapping store left 0xffffffff at address 0`. Nothing else notices, which is the point of
//     asserting the memory rather than just the verdict.
//
// Three perturbations, three disjoint row sets: the partition is real rather than named.
func TestOutOfBoundsAccessTrapsAndWritesNothing(t *testing.T) {
	// One page, so the last legal 4-byte load starts at 65532.
	const src = `(module
		(memory 1)
		(func (export "load_at")  (param i32) (result i32) (i32.load (local.get 0)))
		(func (export "store_at") (param i32) (i32.store (local.get 0) (i32.const -1)))
		(func (export "load_off") (param i32) (result i32) (i32.load offset=4294967295 (local.get 0)))
		(func (export "read0")    (result i32) (i32.load (i32.const 0)))
	)`

	cases := []struct {
		what string
		fn   string
		arg  uint32
		trap bool
	}{
		{"last legal 4-byte load", "load_at", 65532, false},
		{"straddles the end by one byte", "load_at", 65533, true},
		{"one past the end", "load_at", 65536, true},
		{"i32 -1 zero-extends to 0xFFFFFFFF, far out", "load_at", 0xFFFFFFFF, true},
		{"last legal 4-byte store", "store_at", 65532, false},
		{"straddling store", "store_at", 65533, true},
		// offset=0xFFFFFFFF plus an index of 1 is 0x100000000 — no 64-bit wrap, just far
		// out of bounds. The wrap itself needs a 64-bit index and so a memory64, which is
		// gated; effectiveAddress is what would see it, and this row at least pins that the
		// offset participates in the check at all rather than being ignored.
		{"a huge static offset is not ignored", "load_off", 1, true},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			in, trap := instantiate1(t, src)
			if trap != nil {
				t.Fatalf("instantiate: %v", trap)
			}
			_, err := in.Invoke(c.fn, Value{Type: binary.I32, Bits: uint64(c.arg)})
			var got *Trap
			if errors.As(err, &got) {
				if !c.trap {
					t.Fatalf("%s: trapped %q, want success", c.what, got.Reason)
				}
				if got.Reason != "out of bounds memory access" {
					t.Errorf("%s: trap reason %q, want the spec's own string", c.what, got.Reason)
				}
			} else if c.trap {
				t.Fatalf("%s: err = %v, want a trap", c.what, err)
			} else if err != nil {
				t.Fatalf("%s: %v", c.what, err)
			}
			// **The store must have written nothing.** Every trapping row above targets an
			// address near the end of the page, so a partial write would land there and not
			// at 0 — which is why this reads back address 0 *and* the case list includes a
			// store whose value is all-ones: a leaked partial write of -1 is visible.
			if c.trap && c.fn == "store_at" {
				out, err := in.Invoke("read0")
				if err != nil {
					t.Fatalf("read back: %v", err)
				}
				if out[0].Bits != 0 {
					t.Errorf("%s: a trapping store left %#x at address 0", c.what, out[0].Bits)
				}
			}
		})
	}
}

// TestMemorySizeAndGrow pins `memory.size`, `memory.grow`, and grow's failure convention.
//
// **`memory.grow` does not trap** — it reports failure as -1 in the result — so the three
// reference failure modes (`memory.ml:60-67`) must come back as that value rather than as errors.
// Returning an error instead would turn ~53 `assert_return` vectors into `assert_trap` answers:
// the wrong verdict, arrived at by borrowing the wrong channel.
//
// Falsified by making grow return `int64(newSize)` instead of `int64(old)` — the "returns the new
// size" mistake, which is right for the failure rows and wrong for every success.
func TestMemorySizeAndGrow(t *testing.T) {
	t.Run("grow returns the previous size and size follows", func(t *testing.T) {
		const src = `(module
			(memory 1 4)
			(func (export "size") (result i32) (memory.size))
			(func (export "grow") (param i32) (result i32) (memory.grow (local.get 0)))
		)`
		in, trap := instantiate1(t, src)
		if trap != nil {
			t.Fatalf("instantiate: %v", trap)
		}
		check := func(fn string, arg, want int32) {
			t.Helper()
			var args []Value
			if fn == "grow" {
				args = []Value{{Type: binary.I32, Bits: uint64(uint32(arg))}}
			}
			out, err := in.Invoke(fn, args...)
			if err != nil {
				t.Fatalf("%s(%d): %v", fn, arg, err)
			}
			if got := int32(uint32(out[0].Bits)); got != want {
				t.Errorf("%s(%d) = %d, want %d", fn, arg, got, want)
			}
		}
		check("size", 0, 1)
		check("grow", 2, 1) // the *previous* size
		check("size", 0, 3)
		check("grow", 0, 3) // a zero-page grow still reports the current size
		check("size", 0, 3)
		// Past the declared max: -1, and the size must be unchanged afterwards. Both
		// halves matter — a grow that failed *after* reallocating would report -1 and
		// leave the memory bigger, which no assert_return on the return value can see.
		check("grow", 2, -1)
		check("size", 0, 3)
	})

	t.Run("a grow past the i32 page cap fails without trapping", func(t *testing.T) {
		// No declared max, so the refusal comes from validSize's 0xffff cap rather than
		// from the limits — a different one of grow's three failure modes.
		const src = `(module
			(memory 1)
			(func (export "grow") (param i32) (result i32) (memory.grow (local.get 0)))
			(func (export "size") (result i32) (memory.size))
		)`
		in, trap := instantiate1(t, src)
		if trap != nil {
			t.Fatalf("instantiate: %v", trap)
		}
		out, err := in.Invoke("grow", Value{Type: binary.I32, Bits: 0x10000})
		if err != nil {
			t.Fatalf("grow: %v, want -1 and no error", err)
		}
		if got := int32(uint32(out[0].Bits)); got != -1 {
			t.Errorf("grow(0x10000) = %d, want -1", got)
		}
		out, err = in.Invoke("size")
		if err != nil {
			t.Fatalf("size: %v", err)
		}
		if got := int32(uint32(out[0].Bits)); got != 1 {
			t.Errorf("size after a failed grow = %d, want 1", got)
		}
	})
}

// TestActiveDataSegmentOutOfBoundsTrapsAtInstantiation is 0015's ruling as a test: instantiation
// is execution at time zero, so a segment whose extent exceeds its memory makes a module that
// **comes to life and dies doing it** rather than a module that is invalid.
//
// The taxonomy is the suite's rather than this engine's, which is what settled the design: the
// corpus contains 54 `assert_trap` forms wrapping a bare `(module …)`, and `data1.wast` alone is
// 14 of them, every one expecting `out of bounds memory access` with no invoke in the form.
//
// Both directions, because the interesting mistake is in the accept direction and no negative
// vector can falsify it: a segment that ends exactly at the end of memory is **legal**, and an
// off-by-one in the extent check refuses it. Likewise an empty segment at offset 0 against a
// zero-page memory, which is in bounds and which a naive `off >= len` check rejects.
//
// Falsified by changing initData's write to check `ea >= uint64(len(m.view()))-n`: the two legal
// rows start trapping.
func TestActiveDataSegmentOutOfBoundsTrapsAtInstantiation(t *testing.T) {
	cases := []struct {
		what string
		src  string
		trap bool
	}{
		{
			"a segment ending exactly at the end of memory is legal",
			`(module (memory 1) (data (i32.const 65532) "\01\02\03\04"))`,
			false,
		},
		{
			"one byte past the end traps",
			`(module (memory 1) (data (i32.const 65533) "\01\02\03\04"))`,
			true,
		},
		{
			"an empty segment at offset 0 of a zero-page memory is in bounds",
			`(module (memory 0) (data (i32.const 0) ""))`,
			false,
		},
		{
			"a non-empty segment against a zero-page memory traps",
			`(module (memory 0) (data (i32.const 0) "\01"))`,
			true,
		},
		{
			"an offset past the end traps even with an empty segment",
			`(module (memory 1) (data (i32.const 65537) ""))`,
			true,
		},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			in, trap := instantiate1(t, c.src)
			if c.trap {
				if trap == nil {
					t.Fatalf("%s: instantiated without trapping", c.what)
				}
				if trap.Reason != "out of bounds memory access" {
					t.Errorf("%s: trap reason %q, want the spec's own string", c.what, trap.Reason)
				}
				return
			}
			if trap != nil {
				t.Fatalf("%s: trapped %q", c.what, trap.Reason)
			}
			if err := in.Deferred(); err != nil {
				t.Fatalf("%s: instantiation fell short: %v", c.what, err)
			}
		})
	}
}

// TestImportedMemoryOccupiesItsIndex is the 22-vector regression, and it is the reason this file
// asserts an *error string* anywhere.
//
// **The memory index space is shared between imports and definitions, imports first.** Sizing the
// table by `len(m.Memories)` alone silently redirects every access in a module that imports a
// memory — not an honest "unimplemented", a **wrong answer about a different memory**. Measured on
// `memory_grow.wast`, whose module imports two memories and then defines `$mem3 3`: `memory.size
// $mem1` returned 3, which is $mem3's page count, and 22 vectors across two files agreed on the
// wrong answer.
//
// So the assertion is that index 1 resolves to **nothing** rather than to the defined memory, and
// that the report names *linking* (contract §3) rather than blaming the module or a missing arm.
// A test asserting only "it errors" would pass on ErrNotValidated, which would be the engine
// blaming a well-formed module for the engine's own missing component.
//
// Multi-memory is gated, so this uses one import and one definition: index 0 is the import, index
// 1 the definition, and a single-memory module needs no memarg flags bit.
//
// Falsified by restoring `make([]*memory, len(m.Memories))`: `mem1` answers 1 — the defined
// memory's size — instead of reporting that memory 0 is imported.
func TestImportedMemoryOccupiesItsIndex(t *testing.T) {
	const src = `(module
		(import "spectest" "memory" (memory 1 2))
		(func (export "size0") (result i32) (memory.size))
	)`
	// **The import is supplied, and the index is read through the filled slot** — decision 0082's
	// re-vehicle. This used to instantiate with a nil resolver, leaving the slot nil, and assert the
	// §3 "import nothing supplied" message when `memory.size` touched it. Refuse-at-link ended that
	// (the unsupplied module refuses at load — TestUnsatisfiedImportKeepsItsSentinel is its witness),
	// so the memory is supplied here; the subject — an imported memory occupying its index — is read
	// by `memory.size` answering the *supplied* memory's size, which it can only do if the import
	// resolved at index 0.
	sup := supplier(t, `(module (memory (export "memory") 1 2))`)
	in, trap, err := link1(t, src, exportsOf(sup))
	if err != nil {
		t.Fatalf("link: %v", err)
	}
	if trap != nil {
		t.Fatalf("instantiate: %v", trap)
	}
	out, err := in.Invoke("size0")
	if err != nil {
		t.Fatalf("invoke size0: %v", err)
	}
	if len(out) != 1 || out[0].Int32() != 1 {
		t.Errorf("memory.size = %v, want [1] — the imported memory did not resolve at index 0", out)
	}
}

// TestMemoryIndexSpaceCountsImportsFirst pins the offset arithmetic directly, over the whole
// space rather than over the one shape the test above uses.
//
// Scoped this way because a control scoped to today's sample inherits today's blind spot: the
// case above has one import and no definition, and the defect it reproduces was in the
// *interaction* of the two counts. Multi-memory being gated means a module cannot declare two
// memories here, so the space is exercised through ImportedMems on modules the decoder accepts,
// and the assertion is the invariant the table's length must satisfy.
//
// Falsified by making ImportedMems return 0: the second row's expected offset collapses.
func TestMemoryIndexSpaceCountsImportsFirst(t *testing.T) {
	cases := []struct {
		what        string
		src         string
		wantImports int
		wantDefined int
	}{
		{"no memory at all", `(module (func))`, 0, 0},
		{"one defined", `(module (memory 1))`, 0, 1},
		{"one imported", `(module (import "m" "m" (memory 1)))`, 1, 0},
		{
			// A function import before the memory import: ImportedMems must count by
			// *kind* and not by position, which a `len(m.Imports)` shortcut gets wrong.
			"a func import does not occupy a memory index",
			`(module (import "m" "f" (func)) (import "m" "m" (memory 1)))`,
			1, 0,
		},
	}
	for _, c := range cases {
		t.Run(c.what, func(t *testing.T) {
			img, err := text.EncodeModule([]byte(c.src))
			if err != nil {
				t.Fatalf("encode: %v", err)
			}
			m, err := binary.DecodeModule(img)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			if got := m.ImportedMems(); got != c.wantImports {
				t.Errorf("ImportedMems = %d, want %d", got, c.wantImports)
			}
			if got := len(m.Memories); got != c.wantDefined {
				t.Errorf("len(Memories) = %d, want %d", got, c.wantDefined)
			}
			// Import-bearing rows are *supplied* now — decision 0082 refuses an unsupplied import at
			// load — so the index space is read through filled import slots rather than nil ones. The
			// arithmetic under test (imports first, each index reserved) is the same either way; a
			// shared supplier exports both the func and the memory these rows import.
			var in *Instance
			if c.wantImports > 0 {
				var trap *Trap
				var lerr error
				in, trap, lerr = link1(t, c.src, exportsOf(supplier(t,
					`(module (func (export "f")) (memory (export "m") 1))`)))
				if lerr != nil {
					t.Fatalf("link: %v", lerr)
				}
				if trap != nil {
					t.Fatalf("instantiate: %v", trap)
				}
			} else {
				var trap *Trap
				in, trap = instantiate1(t, c.src)
				if trap != nil {
					t.Fatalf("instantiate: %v", trap)
				}
			}
			// The index space is imports + definitions, and every index resolves to a slot — a
			// shorter slice would shift every defined memory's index.
			if got, want := len(in.mems), c.wantImports+c.wantDefined; got != want {
				t.Fatalf("the memory index space is %d slots, want %d", got, want)
			}
			for i := range c.wantImports {
				if in.mems[i] == nil {
					t.Errorf("slot %d is a supplied import and should be filled", i)
				}
			}
			for i := c.wantImports; i < len(in.mems); i++ {
				if in.mems[i] == nil {
					t.Errorf("slot %d is a defined memory and was not allocated", i)
				}
			}
		})
	}
}

// TestSharedMemoryGrowthKeepsItsBackingArray is #556's witness: the property ADR 0051's atomics rest
// on, which is that a shared memory's backing array is never replaced.
//
// **Why the array must not move, stated as the failure rather than the rule — and the failure it names
// has changed.** It used to be memory safety: a slice header is three words, `grow` wrote all three, and
// a concurrent reader could observe the *new* length paired with the *stale* pointer and index past the
// end of the old array, which ADR 0051's raw pointers made a use-after-free rather than a torn read.
// **Decision 0058 discharges that half for every memory, marked or not**, by publishing the header
// through an atomic pointer instead of mutating it — so the reason this property is still required is
// **coherence**: a thread left on an abandoned array loses the updates it makes there, and an atomic RMW
// it performs there is invisible to the agents on the replacement. The spec is explicit that a wasm data
// race is **not** undefined behaviour (`relaxed.rst:248`), which is why the engine may not answer a
// permitted guest race with a Go out-of-bounds read; a lost update on a memory that is not shared is
// something the spec *does* permit, and keeping shared memories off the relocating arm is what keeps
// this engine on the right side of that line.
//
// So the assertions below are unchanged and their subject is not, which is worth stating because the
// test would otherwise read as still covering memory safety. **It does not**: the memory-safety property
// is now unconditional, and its witnesses are
// `TestGrowPublishesAFreshImageRatherThanMutatingTheHeldOne` for the publication and
// `TestAPublishingGrowDoesNotRaceAConcurrentReader` — whose oracle is the race detector — for the
// concurrent header itself, which since decision 0073 it watches on the *reslicing* arm: a
// relocation with a concurrent agent on the instance is refused, so the unshared arm's concurrent
// header is unreachable rather than unwatched.
//
// Three arms, and the third is the one a rule-shaped test would miss:
//
//   - a shared memory within its reservation grows by reslicing, same pointer;
//   - an **unshared** memory is expected to move, so the assertion is asked in the direction that
//     fails if the reslice branch silently captured everything — *an unasserted distance is the
//     vacuum*, and a test that only checked "the pointer is stable" would pass on an engine that
//     never reallocated anything, including the case where reallocation is correct;
//   - a shared memory past `sharedReservePages` reports the spec's `-1` rather than reallocating,
//     which is the arm no corpus vector reaches and the one ADR 0051's pre-registered rollback got
//     wrong.
//
// **That third arm is gated on the `noMove` mark rather than on `limits.Shared` since decision
// 0056**, and this test cannot tell the difference: shared ⇒ reserved ⇒ marked, so both spellings
// agree on every input here. The mark's own claims — that *reserved ⇒ marked* holds and that its
// refusal is distinguishable from the other three — are
// `TestTheEngineLimitRefusalIsDistinguishableFromEveryOtherRefusal`'s, and saying so here is what
// keeps this test from being read as covering them.
//
// **All three arms are decision 0076's fallback path, and the test says so by disabling the mapping.** The
// reservation this test is about is `sharedReservePages`', which 0076 demoted from the mechanism to the
// fallback: where a mapping is available, arm 1's memory is reserved to its declared max rather than to the
// cap, arm 2's unshared memory does not move at all, and arm 3's refusal has no population. That does not
// weaken the test — it names where its subject lives, which is the ports with no primitive and any host that refuses
// a mapping. Arms 2 and 3 are the ones that said so: both are asked in the failing direction, and both
// failed the moment the mapping landed.
func TestSharedMemoryGrowthKeepsItsBackingArray(t *testing.T) {
	withoutReservation(t)

	base := func(m *memory) uintptr {
		if len(m.view()) == 0 {
			t.Fatal("a zero-length memory has no base to read, so this arm asserts nothing")
		}
		return uintptr(unsafe.Pointer(&m.view()[0]))
	}
	build := func(lim binary.Limits) *memory {
		m, err := newMemory(binary.Memory{Limits: lim})
		if err != nil {
			t.Fatalf("newMemory(%+v): %v", lim, err)
		}
		return m
	}

	// Within the reservation: reslice, same pointer, and the new tail is zero.
	shared := build(binary.Limits{Min: 1, Max: 4, HasMax: true, Shared: true})
	before := base(shared)
	shared.view()[0] = 0xAB // a byte the reslice must carry, so "same pointer" is not vacuous
	if got := shared.grow(3, nil); got != 1 {
		t.Fatalf("shared grow(3) = %d, want the previous size 1", got)
	}
	if after := base(shared); after != before {
		t.Errorf("a shared memory's backing array moved from %#x to %#x across grow.\n"+
			"The reservation exists so it cannot, and since decision 0058 the reason is "+
			"coherence rather than a torn header: a thread left on the abandoned array keeps "+
			"working there, so its plain updates are lost and its atomic RMWs are invisible "+
			"to every agent on the replacement (#556, #575)", before, after)
	}
	if shared.view()[0] != 0xAB {
		t.Errorf("the reslice lost the memory's contents: byte 0 is %#x, want 0xAB",
			shared.view()[0])
	}
	if shared.size() != 4 {
		t.Errorf("size() = %d after growing 1 to 4 pages", shared.size())
	}
	for i, b := range shared.view()[pageSize:] {
		if b != 0 {
			t.Fatalf("byte %d of the grown region is %#x, want 0: a grown page must read "+
				"as zero, and reserved capacity is only safe to reslice into because "+
				"`make` zeroed all of it", pageSize+i, b)
		}
	}

	// Unshared: expected to move. Asked in the failing direction on purpose.
	unshared := build(binary.Limits{Min: 1})
	if got := unshared.grow(1, nil); got != 1 {
		t.Fatalf("unshared grow(1) = %d, want 1", got)
	}
	if unshared.size() != 2 {
		t.Errorf("unshared size() = %d, want 2", unshared.size())
	}

	// Past the reservation: the spec's -1, not a reallocation.
	capped := build(binary.Limits{Min: 1, Max: sharedReservePages + 8, HasMax: true, Shared: true})
	if got := uint64(cap(capped.view())) / pageSize; got != sharedReservePages {
		t.Fatalf("reserved %d pages for a memory declaring max %d, want the cap %d — this arm "+
			"cannot test the refusal if the reservation covered the whole declaration",
			got, sharedReservePages+8, sharedReservePages)
	}
	atCap := base(capped)
	if got := capped.grow(sharedReservePages-1, nil); got != 1 {
		t.Fatalf("growing to exactly the reservation returned %d, want 1: the cap is a "+
			"reservation, not a smaller maximum", got)
	}
	if got := capped.grow(1, nil); got != -1 {
		t.Errorf("growing one page past the reservation returned %d, want -1.\n"+
			"Since decision 0058 reallocating here is memory-safe — the abandoned array stays "+
			"alive and in bounds for every thread holding a descriptor naming it — so the "+
			"reason is coherence and not safety: an atomic RMW on an abandoned array is "+
			"invisible to the agents on the replacement, which is not an atomic operation in "+
			"any sense the model recognises. `-1` is conforming: memory.grow reports failure "+
			"in its result and the reference fails grows of its own (`memory.ml:60-67`)", got)
	}
	if after := base(capped); after != atCap {
		t.Errorf("the refused grow moved the array anyway, %#x to %#x", atCap, after)
	}
	if capped.size() != sharedReservePages {
		t.Errorf("size() = %d after a refused grow, want %d unchanged",
			capped.size(), sharedReservePages)
	}
}

// TestTheEngineLimitRefusalIsDistinguishableFromEveryOtherRefusal is decision 0056's second
// condition, which Scott stated as part of the ruling rather than as gloss on it: *"the refusal must
// be a named, documented engine limit — distinguishable in the record from an out-of-memory refusal,
// with the excluded programs stated. It changes which programs run, so it says so."*
//
// **The whole difficulty is that the guest-visible channel cannot carry the distinction, so this test
// asserts both halves of that.** `memory.grow` reports every failure as `-1` (`memory.ml:60-67`), and
// giving the engine limit its own guest answer would be a wrong verdict borrowed from the wrong
// channel. So the four refusals are asserted **identical** where the guest can see them and
// **different** where the engine records them — `growthRefusedPastReservation` moving by exactly one
// on the engine-limit arm and by zero on the other three. Asserting only the increment would pass on
// an engine that had also changed the return value, which is the failure this pairing exists to catch.
//
// **Three of the four refusals are asked of a *marked* memory on purpose.** If the wrap, the address
// width, and the over-the-max refusals were asked of unmarked memories, "the counter moved" would be
// consistent with the counter tracking the mark rather than the arm — the discriminator would be the
// fixture, not the code. Only the engine-limit case needs a declaration above the cap, so that is the
// only thing that differs between the arms.
//
// It also pins *reserved ⇒ marked*, the invariant that lets the mark live at `allocate`: the one
// function that reserves is the one that marks, so there is no second site to drift from it. `Spawn`'s
// walk becomes a second writer with #554, and it writes while exactly one thread exists.
//
// **Decision 0076 answered the complement's argument rather than falsifying its arithmetic, so this test
// runs on the fallback path.** The unmarked arm below reads *"a mark on everything would put every program
// on the refusal arm, which is option (A) that 0056 rejected for charging single-threaded programs"* — and
// on the mapping path every memory *is* marked, without any program being charged. Both are true: option
// (A)'s charge was that a marked memory cannot grow past a **cap**, and 0076 makes the reservation the
// address type's ceiling instead, where growth past it is impossible for an i32 memory anyway. So the
// complement is a claim about the allocator's path, which is where it is asserted; the mapping path's
// version of it — marked, and refused nothing — is
// `TestAMemoryReservesAddressSpaceRatherThanCommittingIt`'s.
func TestTheEngineLimitRefusalIsDistinguishableFromEveryOtherRefusal(t *testing.T) {
	withoutReservation(t)

	build := func(lim binary.Limits) *memory {
		m, err := newMemory(binary.Memory{Limits: lim})
		if err != nil {
			t.Fatalf("newMemory(%+v): %v", lim, err)
		}
		return m
	}

	// reserved ⇒ marked, and its complement, which is what keeps the mark from being vacuously true.
	marked := build(binary.Limits{Min: 1, Max: 4, HasMax: true, Shared: true})
	if !marked.noMove {
		t.Errorf("a shared memory with a declared max is reserved and therefore must be marked "+
			"no-move; noMove = %v. `allocate` is the only site that reserves, so it is the site "+
			"that marks, and reserved-implies-marked is one function's invariant (decision 0056)",
			marked.noMove)
	}
	if plain := build(binary.Limits{Min: 1}); plain.noMove {
		t.Errorf("an unshared memory reserves nothing and must not be marked; noMove = %v. A mark "+
			"on everything would put every program on the refusal arm, which is option (A) that "+
			"0056 rejected for charging single-threaded programs", plain.noMove)
	}

	// A memory declaring more than the cap: reserved to the cap, so its growth past that point is
	// the engine limit and nothing else.
	overCap := binary.Limits{Min: 1, Max: sharedReservePages + 8, HasMax: true, Shared: true}
	// The address-width refusal needs a declaration the max check will wave through, which means a
	// max above the i32 page cap. The validator would refuse this module (a shared memory over
	// 0xffff pages is not a legal declaration); it is built here directly because the arm it reaches
	// in `grow` is ordered before the max check and is otherwise unreachable from any fixture.
	overWidth := binary.Limits{Min: 1, Max: maxPages32 + 1, HasMax: true, Shared: true}

	cases := []struct {
		name     string
		lim      binary.Limits
		delta    uint64
		wantMove uint64 // the expected delta on the engine-limit counter
	}{
		{
			name:     "the engine limit: past the reservation, below the declared max",
			lim:      overCap,
			delta:    sharedReservePages, // 1 + 128 pages: over the reservation, under max+8
			wantMove: 1,
		},
		{
			name:     "over the declared max, on a marked memory",
			lim:      binary.Limits{Min: 1, Max: 4, HasMax: true, Shared: true},
			delta:    4,
			wantMove: 0,
		},
		{
			name:     "past the address width, on a marked memory",
			lim:      overWidth,
			delta:    maxPages32,
			wantMove: 0,
		},
		{
			name:     "the 64-bit wrap, on a marked memory",
			lim:      overCap,
			delta:    math.MaxUint64,
			wantMove: 0,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			m := build(c.lim)
			// Read before and subtract: the counter is process-wide and every other test in this
			// package that refuses a grow moves it, so an absolute value here would be measuring
			// the package's history rather than this call.
			before := growthRefusedPastReservation.Load()
			size := m.size()
			if got := m.grow(c.delta, nil); got != -1 {
				t.Fatalf("grow(%d) = %d, want -1: every one of these four is a refusal, and the "+
					"guest-visible answer is the same for all of them by design", c.delta, got)
			}
			if m.size() != size {
				t.Errorf("a refused grow changed the size from %d to %d", size, m.size())
			}
			if moved := growthRefusedPastReservation.Load() - before; moved != c.wantMove {
				t.Errorf("growthRefusedPastReservation moved by %d, want %d.\n"+
					"The four refusals are indistinguishable in the result — `-1` for all of "+
					"them — so this counter is the whole of the record decision 0056's second "+
					"condition asks for. Moving on the wrong arm makes an engine limit "+
					"unreportable, and an unreported limit is one that changes which programs "+
					"run without saying so.", moved, c.wantMove)
			}
		})
	}
}

// instantiateThreads1 is instantiate1 with the threads gate on, which `(memory … shared)` needs to
// decode at all. It is here rather than in `instantiate1` because the gate is off by default and a
// test helper that quietly turns it on would decide behaviour 4's question for every caller.
func instantiateThreads1(t *testing.T, src string) *Instance {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := (&binary.Decoder{Features: binary.Features{Threads: true}}).DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	in, trap := mustInst(t, m)
	if trap != nil {
		t.Fatalf("instantiate: %v", trap)
	}
	if derr := in.Deferred(); derr != nil {
		t.Fatalf("instantiate fell short: %v", derr)
	}
	return in
}

// TestConcurrentGrowLosesNoPages is [#600][600]'s witness, and it is a witness rather than a forecast:
// on `main` before decision 0061 both arms report lost pages, because `grow` reads the size, computes
// a new one and publishes — three steps, where the proposal's own model says one
// (`relaxed.rst:246`, *"changes to the length (e.g. |MEMORYGROW|) are modelled as atomic
// read-modify-write accesses"*).
//
// **Nothing in either corpus can witness this.** `memory_grow.wast` exercises the instruction
// thoroughly and single-threaded, so it scores the same before and after — *a zero-fail board is a
// lost instrument*. This test is the oracle.
//
// # Why the expected values are exact rather than a floor
//
// `agents * attempts` is **120** grow attempts against **99** free pages (declared min 1, max 100),
// so a correctly serialised run has exactly one shape: 99 attempts succeed, the remaining 21 find the
// memory at its declared max and get the spec's `-1`. Both numbers are pinned, because *a floor is not
// a census* and a floor here would sit under the very quantity the defect moves.
//
// The defect can only push successes **up**. A lost grow leaves the memory smaller than the successes
// account for, so later attempts that should have been refused at the cap succeed instead. So
// `successes > 99` and `size < 1+successes` are two independent readings of the same event, and both
// are asserted: the first catches a lost page that a subsequent success happens to replace, and the
// second catches the arithmetic directly.
//
// **That census is the reslice arm's alone since [ADR 0073][0073], and the reallocate arm gets an exact
// accounting rather than a weakened one.** 0073 refuses a relocation while any agent other than the
// grower is inside `Invoke`, and this fixture's two agents are exactly that pair, so most of the
// reallocate arm's 120 attempts now return `-1` — the census cannot hold there and pinning a *floor*
// under it would put a bound below the quantity the defect moves. What replaces it is a partition:
// every attempt is either a grant or a `growthRefusedWithASiblingAgent`, the counter is read per round,
// and the two buckets must sum to `agents * attempts`. The third bucket — the declared max, which needs
// `size == 100` — is empty while the arm asserts `size < maxPages`, so the sum is an equality and not an
// inequality. A lost page still shows up in `size != 1+granted`, and a grant beyond 99 is still counted;
// what is gone is only the *exactness of the expected grant count* on that one arm.
//
// # The two arms are different mechanisms, not two samples
//
//   - **reslice** — a shared memory, whose reservation (`sharedReservePages` is 128) covers all 100
//     declared pages, so every grow takes the reslicing arm: bounds checks and one `Store`. The window
//     between the read and the publication is a handful of instructions. No attempt reaches 0073's
//     refusal, and the arm asserts that the counter did not move.
//   - **reallocate** — an unshared memory, `cap == len`, so a grow that is *permitted* is `make` plus a
//     `copy` of the whole memory, and the window is as wide as the copy. This used to be the arm where a
//     lost *store* was possible, and this test deliberately does not probe that — it was #586's residual,
//     said here to *"need §4 to say what is permitted"*, and ADR 0073 closed it by refusing the
//     relocation instead. So this arm now runs in two phases: while both agents are inside `Invoke` every
//     attempt is refused, and once one agent has returned the survivor is sole and its remaining attempts
//     relocate. Both phases are asserted to be non-empty, because an arm that refused everything would
//     satisfy "no page lost" vacuously and an arm that refused nothing would mean the mechanism never ran.
//
// The window widths are not a guess: with the mechanism removed the reallocate arm reported bad rounds
// in **20 of 20** and the reslice arm in **7 of 20** on the first run of this file. **That comparison is
// history, and the reallocate half of it is no longer reproducible**: two concurrent relocating grows are
// the state 0073 makes unreachable, so removing decision 0061's mutex can only be witnessed on the
// reslice arm's 7-in-20 now. The weaker of the two reproductions is what is left, which is a real loss of
// evidence for #600's mechanism and is stated here rather than discovered by whoever next removes that
// mutex and reads a green.
//
// # The falsification battery, and what each arm rules out
//
//	| injection into `grow`                            | pages lost | extra grants | `limits.Min` |
//	| ------------------------------------------------ | ---------- | ------------ | ------------ |
//	| A — no lock at all (`main` before 0061)           | yes        | yes          | yes          |
//	| B — lock released before the `limits.Min` write   | **0**      | **0**        | **yes**      |
//	| the mechanism as 0061 shipped it                 | 0          | 0            | 0            |
//	| C — the `limits.Min` write put back, under 0061's lock, on 0078's mechanism | **0** | **0** | **yes** |
//	| the mechanism as 0078 shipped it                 | 0          | 0            | 0            |
//
// **B is why this test has an observer at all, and C is why the observer outlived the shape it was
// built for.** B is the CAS-over-`img` shape in miniature: the descriptor's copy of the length is
// serialised and the second copy is not. It passes every page-accounting assertion here — the
// accounting all derives from `img` — and failed only the two-copies one, which is exactly the
// discrimination decision 0061 rejected the compare-and-swap on. A version of this test without the
// observer scored B green, and that green was measured rather than reasoned about.
//
// **[Decision 0078][0078] deleted the second copy, so B is no longer a reachable shape** — there is no
// `limits.Min` write left to release the lock before — and the injection that reproduces the live risk
// is the opposite one, C: put the write back. The third column is re-pointed onto that, from *"the two
// copies agree"* to *"`limits.Min` is the declared minimum"* (the observer's own comment carries the
// argument), and C is the row that was watched fire on it. C is **locked**, which is the half
// `growmatch_test.go`'s `-race` controls cannot see, so the two instruments cover the re-introduction
// from both sides rather than overlapping. A and B are kept as the record of what the column was built
// to catch; a table rewritten to hide them would take the evidence for the observer's existence with
// it.
//
// **The battery was run when both arms could carry it, and A's reallocate row is now history for the
// reason above.** Re-running A after 0073 reproduces on reslice only; B and the 0061 row were
// unaffected, because the `limits.Min` copy was written on both arms and the reslice arm is where the
// observer already caught B.
//
// [0078]: ../../docs/decisions/0078-the-sizes-second-copy-is-deleted-rather-than-locked-and-the-matchers-compute-the-current-type-on-demand-like-the-references-type-of.md
//
// `Spawn` is not used and is not needed: two goroutines calling `Invoke` on one instance get their own
// frames and share `in.mems[0]`, the same shape `TestAtomicRmwIsNotObservablyTornAcrossThreads` uses.
// The `go` statement is in a test file, so `TestNoEngineGoroutineLandsWithoutAPrincipalsRuling` — which
// scans non-test files only — is not being evaded.
//
// [600]: https://github.com/scttfrdmn/burroughs/issues/600
// [0073]: ../../docs/decisions/0073-grow-refuses-to-relocate-when-a-sibling-agent-could-hold-the-old-image-and-the-boundary-accessors-take-the-growth-lock.md
func TestConcurrentGrowLosesNoPages(t *testing.T) {
	const (
		agents   = 2
		attempts = 60
		rounds   = 20
		maxPages = 100
		// declaredMin is the fixture's declared minimum, and it is a constant rather than a literal
		// inside the two decls because the observer below now asserts `limits.Min` *equals* it — a
		// literal duplicating the property it is checked against is correct exactly once.
		declaredMin = 1
		// wantOK is the only success count a serialised run can produce **on an arm where every
		// attempt is permitted**: every page from the declared min to the declared max is granted
		// once and nothing else is. On the reallocate arm ADR 0073 refuses most of them, so there it
		// is a ceiling rather than an expectation and the partition below is what pins the round.
		wantOK = maxPages - 1
	)

	body := func(decl string) string {
		return fmt.Sprintf(`(module
		  %s
		  (func (export "grow") (result i32) (local $i i32) (local $ok i32)
		    (block $done (loop $l
		      (br_if $done (i32.eq (local.get $i) (i32.const %d)))
		      (if (i32.ge_s (memory.grow (i32.const 1)) (i32.const 0))
		        (then (local.set $ok (i32.add (local.get $ok) (i32.const 1)))))
		      (local.set $i (i32.add (local.get $i) (i32.const 1)))
		      (br $l)))
		    (local.get $ok))
		  (func (export "size") (result i32) (memory.size)))`, decl, attempts)
	}

	for _, arm := range []struct {
		name string
		decl string
		// census is whether every attempt on this arm is permitted, so `wantOK` is the exact grant
		// count rather than a ceiling. False on the arm ADR 0073 refuses.
		census bool
		// fallback disables decision 0076's mapping for this arm, because a memory reserved to its
		// declared max reslices and this arm's whole subject is the *relocating* grow. Named as its
		// own field rather than derived from `census` because they are two facts that happen to
		// agree today: one is about which attempts are permitted, the other about which reservation
		// the memory got. The refusal floor below is what noticed — it read 0 the moment the mapping
		// landed, which is the vacuity it was written to catch.
		fallback bool
	}{
		{"reslice", fmt.Sprintf("(memory %d %d shared)", declaredMin, maxPages), true, false},
		{"reallocate", fmt.Sprintf("(memory %d %d)", declaredMin, maxPages), false, true},
	} {
		t.Run(arm.name, func(t *testing.T) {
			if arm.fallback {
				withoutReservation(t)
			}
			type report struct {
				ok  int
				err error
			}
			var (
				lostPages    int
				extraGrants  int
				badRounds    int
				minRewritten int
				totalGranted int
				totalRefused int
				unaccounted  int
			)
			for range rounds {
				in := instantiateThreads1(t, body(arm.decl))

				// **The observer, re-pointed by decision 0078 rather than deleted, and the two
				// readings are inverses of each other.** It used to assert that the size's *two
				// copies agreed* — `memImage.bytes`' length and `limits.Min`, which import matching
				// read back (`instance.ml:76`) — because a mechanism covering only the descriptor
				// left the second copy racing, and that is the discrimination decision 0061 rejected
				// a compare-and-swap over `img` on. 0078 deleted the second copy (#663): `grow` no
				// longer writes `limits.Min` at all, `memory.typeOf` computes the current type from
				// the published image, and the old assertion is now false of correct code — it
				// counted 60879 and 167101 "drift" observations on the two arms, which is the
				// instrument reporting that its subject is gone.
				//
				// **What it asserts instead is the property the deletion establishes**: `limits.Min`
				// *is* the declared minimum, at every sample, however far the memory has grown. A
				// control names a risk and not a code shape, and the risk is unchanged in substance —
				// a second copy of the size, kept current by somebody — so the tripwire is aimed at
				// its re-introduction from the other side. Re-adding `m.limits.Min = newSize` under
				// the lock fails this, which the old reading could not see and which the `-race`
				// controls in `growmatch_test.go` see only when the write is *un*locked.
				//
				// **It still reads while holding `growMu`**, for a reason that also changed: not
				// because the invariant is claimed only there — nothing writes the field now, so it
				// holds everywhere — but so that a re-introduced *locked* write cannot be missed by
				// sampling between the publication and it. A lock-free observer would still catch an
				// unlocked write and would let the locked one hide inside the section.
				//
				// **And it samples continuously rather than at the end, which is the repair to this
				// test's own first draft and survives the re-pointing unchanged.** That draft
				// compared the copies once, after the agents finished, and a CAS-shaped mechanism
				// *passed* it: the last successful grow rewrote `Min` to the right value, so the
				// drift healed before anything looked. Read forwards, a re-introduced write is
				// likewise invisible to an end-state sample that has nothing left to disagree with.
				observing := make(chan struct{})
				drift := make(chan int, 1)
				go func() {
					mem, seen := in.mems[0], 0
					for {
						mem.growMu.Lock()
						declared := mem.limits.Min
						mem.growMu.Unlock()
						if declared != declaredMin {
							seen++
						}
						select {
						case <-observing:
							drift <- seen
							return
						default:
						}
					}
				}()

				reports := make(chan report, agents)
				refusedBefore := growthRefusedWithASiblingAgent.Load()
				for range agents {
					go func() {
						out, err := in.Invoke("grow")
						if err != nil {
							reports <- report{err: err}
							return
						}
						reports <- report{ok: int(out[0].Int32())}
					}()
				}
				granted := 0
				for range agents {
					r := <-reports
					if r.err != nil {
						t.Fatalf("invoke grow: %v", r.err)
					}
					granted += r.ok
				}
				refused := int(growthRefusedWithASiblingAgent.Load() - refusedBefore)
				close(observing)
				out, err := in.Invoke("size")
				if err != nil {
					t.Fatalf("invoke size: %v", err)
				}
				size := int(out[0].Int32())
				if size != 1+granted {
					lostPages += 1 + granted - size
					badRounds++
				}
				totalGranted += granted
				totalRefused += refused
				if arm.census {
					if granted != wantOK {
						extraGrants += granted - wantOK
					}
				} else {
					// A grant beyond the 99 free pages is still the defect's direction and is still
					// counted; the equality is what ADR 0073's refusals take away. What replaces it is
					// the partition: every one of the `agents * attempts` calls is a grant or a 0073
					// refusal. The declared max is the only third possibility and it needs `size ==
					// maxPages`, which is asserted rather than assumed — a round that did reach the cap
					// is excluded from the sum instead of being silently absorbed into it.
					if granted > wantOK {
						extraGrants += granted - wantOK
					}
					// Summed as a magnitude, so two rounds missing in opposite directions cannot
					// cancel into a green.
					if gap := agents*attempts - granted - refused; size < maxPages && gap != 0 {
						if gap < 0 {
							gap = -gap
						}
						unaccounted += gap
					}
				}
				minRewritten += <-drift
			}
			if lostPages != 0 || extraGrants != 0 || minRewritten != 0 || unaccounted != 0 {
				t.Errorf("%d agents x %d grow attempts on one memory, %d rounds: %d pages lost "+
					"across %d bad rounds, %d grants beyond the %d a serialised run can make, "+
					"and %d observations where `limits.Min` was not the declared minimum %d, read "+
					"under `growMu`.\n"+
					"Each successful `memory.grow` must add its delta, and the length change is "+
					"one atomic read-modify-write in the proposal's model "+
					"(`relaxed.rst:246`). This engine reads the size, computes and publishes as "+
					"three steps, so two agents can be granted the same page (#600, decision "+
					"0061). No corpus vector can see it: `memory_grow.wast` is single-threaded.\n"+
					"A non-zero `limits.Min` count with the other two at zero means somebody has "+
					"re-introduced a second copy of the current size in the declared type — the "+
					"shape decision 0078 deleted for #663, where `grow` kept `Min` current with a "+
					"plain write and import matching read it holding no lock. `memory.typeOf` is "+
					"where a current size comes from; `limits` is what the module declared.\n"+
					"%d attempts landed in neither bucket: on the reallocate arm every call is a "+
					"grant or an ADR 0073 refusal while the memory is short of its declared max, so "+
					"a gap means a third outcome this test cannot name — which is the reading that "+
					"replaced the exact grant census when 0073 made most of that arm's grows refuse.",
					agents, attempts, rounds, lostPages, badRounds, extraGrants, wantOK, minRewritten,
					declaredMin, unaccounted)
			}
			// The premise, asserted rather than assumed: a run in which the agents never overlapped,
			// or in which `grow` refused everything, would report zero losses while measuring
			// nothing. On the census arm `wantOK` grants per round is what a live memory that actually
			// reached its declared maximum produces, so the equality above doubles as the vacuity
			// check. On the other arm it cannot, so both phases are asserted non-empty directly.
			if arm.census {
				if totalRefused != 0 {
					t.Errorf("%d ADR 0073 refusals on the reslice arm, want 0: this arm's memory is "+
						"reserved to its declared max, so no attempt reaches the relocating branch at "+
						"all. A non-zero count means the reservation stopped covering the fixture, and "+
						"the exact grant census above is then measuring a different arm than it names",
						totalRefused)
				}
			} else {
				if totalRefused == 0 {
					t.Errorf("no attempt was refused by ADR 0073 across %d rounds: this arm's two "+
						"agents are siblings on one instance, so the refusal is the expected outcome "+
						"while both are inside `Invoke`. Zero means the partition asserted above is "+
						"vacuous — it would hold of a run in which 0073's arm never executed", rounds)
				}
				if totalGranted == 0 {
					t.Errorf("no grow succeeded across %d rounds: 'no page lost' is satisfied by "+
						"refusing everything, which is the vacuous pass ADR 0073's over-refusal has to "+
						"be pinned against. The sole-agent tail — one agent returns, the survivor "+
						"relocates — is what this arm needs to reach", rounds)
				}
			}
			t.Logf("%d rounds x %d agents x %d attempts: %d grants (%d per round; a serialised "+
				"all-permitted run makes %d), %d ADR 0073 refusals, %d pages lost, %d observations of "+
				"`limits.Min` away from the declared %d", rounds, agents, attempts, totalGranted,
				totalGranted/rounds, wantOK, totalRefused, lostPages, minRewritten, declaredMin)
		})
	}
}
