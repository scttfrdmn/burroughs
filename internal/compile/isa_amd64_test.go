//go:build burroughs_compiler && amd64 && linux

package compile

import (
	"bytes"
	"encoding/binary"
	"math/bits"
	"os"
	"strings"
	"testing"
	"unsafe"

	wbinary "github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/compile/backend/isa/amd64"
	"github.com/scttfrdmn/burroughs/internal/text"
	"github.com/scttfrdmn/burroughs/internal/validate"
)

// The CPUID read (backend/isa/amd64/cpuid_amd64.go) agrees with the kernel's reading of the same CPU,
// /proc/cpuinfo's flags, for each feature the backend asks about. The kernel names LZCNT `abm`, after
// the bit's AMD name.
//
// Neuter, run (2026-12-28, linux/amd64 on janus): with cpuid_amd64.s returning zero in every register,
// every feature janus has reads absent and the test fails on all four.
func TestTheCPUIDReadAgreesWithTheKernelsCPUFlags(t *testing.T) {
	info, err := os.ReadFile("/proc/cpuinfo")
	if err != nil {
		t.Fatalf("read the kernel's flags: %v", err)
	}
	var flags map[string]bool
	for line := range strings.Lines(string(info)) {
		if name, list, ok := strings.Cut(line, ":"); ok && strings.TrimSpace(name) == "flags" {
			flags = map[string]bool{}
			for _, f := range strings.Fields(list) {
				flags[f] = true
			}
			break
		}
	}
	if flags == nil {
		t.Fatal("/proc/cpuinfo has no flags line")
	}
	for _, f := range []struct {
		kernel string
		bit    amd64.CPUFeatures
	}{
		{"sse4_1", amd64.FeatureSSE41},
		{"popcnt", amd64.FeaturePOPCNT},
		{"bmi1", amd64.FeatureBMI1},
		{"abm", amd64.FeatureLZCNT},
	} {
		if got := amd64.Features.Has(f.bit); got != flags[f.kernel] {
			t.Errorf("CPUID reads %s as %v; the kernel's flags say %v", f.kernel, got, flags[f.kernel])
		}
	}
}

// decodeWat is compileWat's module before Compile.
func decodeWat(t *testing.T, src string) *wbinary.Module {
	t.Helper()
	img, err := text.EncodeModule([]byte(src))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	m, err := wbinary.DecodeModule(img)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if _, err := validate.Module(m); err != nil {
		t.Fatalf("validate: %v", err)
	}
	return m
}

// withFeatures runs fn with the backend reading f as the CPU's features, and restores the CPU's own.
// No test in this package runs in parallel, so nothing else compiles meanwhile.
func withFeatures(t *testing.T, f amd64.CPUFeatures, fn func()) {
	t.Helper()
	saved := amd64.Features
	defer func() { amd64.Features = saved }()
	amd64.Features = f
	fn()
}

// A CPU without SSE4.1 or POPCNT, each of which the backend emits with no fallback, declines every
// module `cpu`, naming the missing feature, so the module runs on the interpreter (ADR 0205). With the
// CPU's own features, the same module compiles.
//
// Neuter, run (2026-12-28, linux/amd64 on janus): with compileArch's cpuMissing check removed, both
// cleared rows compile.
func TestACPUWithoutSSE41OrPOPCNTDeclinesEveryModule(t *testing.T) {
	m := decodeWat(t, `(module (func (param i32) (result i32) local.get 0 i32.popcnt))`)
	if _, d := Compile(m); d != nil {
		t.Fatalf("with this CPU's features (%#x): declined %v", amd64.Features, d)
	}
	for _, row := range []struct {
		clear amd64.CPUFeatures
		name  string
	}{{amd64.FeatureSSE41, "SSE4.1"}, {amd64.FeaturePOPCNT, "POPCNT"}} {
		withFeatures(t, amd64.Features&^row.clear, func() {
			_, d := Compile(m)
			if d == nil || d.Reason != "cpu" || !strings.Contains(d.Detail, row.name) {
				t.Errorf("without %s: Compile declined %v, want reason cpu naming %s", row.name, d, row.name)
			}
		})
	}
}

// clzCtzSrc counts leading and trailing zeros at both widths.
const clzCtzSrc = `(module
  (func (param i32) (result i32) local.get 0 i32.clz)
  (func (param i32) (result i32) local.get 0 i32.ctz)
  (func (param i64) (result i64) local.get 0 i64.clz)
  (func (param i64) (result i64) local.get 0 i64.ctz))`

// Without BMI1 and LZCNT the backend counts zeros by BSF and BSR, which leave a zero operand's result
// undefined, so its fallback tests for zero (backend/isa/amd64 lowerClz, lowerCtz). Both paths give
// math/bits' answers, zero included, and the features reach the backend: on a CPU that has both, the
// two compilations differ.
//
// Neuter, run (2026-12-28, linux/amd64 on janus): with NewBackend's cpuFeatures set to every feature
// rather than read from Features, the two compilations are the same bytes.
func TestTheClzAndCtzFallbacksGiveTheInterpretersAnswers(t *testing.T) {
	inputs := []uint64{0, 1, 0xf0000, 0x00f00000, 1 << 31, 1 << 63, ^uint64(0)}
	check := func(label string) *Module {
		cm := compileWat(t, clzCtzSrc)
		ci, err := cm.NewInstance(Binding{}, &testHost{})
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range inputs {
			x32 := uint32(x)
			for fn, want := range []uint64{
				uint64(bits.LeadingZeros32(x32)), uint64(bits.TrailingZeros32(x32)),
				uint64(bits.LeadingZeros64(x)), uint64(bits.TrailingZeros64(x)),
			} {
				arg := x
				if fn < 2 {
					arg = uint64(x32)
				}
				r, tr := run(t, ci, fn, arg)
				got := r[0]
				if fn < 2 {
					got = uint64(uint32(got))
				}
				if tr != TrapNone || got != want {
					t.Errorf("%s: function %d of %#x = %d (%v), want %d", label, fn, arg, got, tr, want)
				}
			}
		}
		return cm
	}
	own := check("this CPU's features")
	var fallback *Module
	withFeatures(t, amd64.Features&^(amd64.FeatureBMI1|amd64.FeatureLZCNT), func() {
		fallback = check("without BMI1 and LZCNT")
	})
	if amd64.Features.Has(amd64.FeatureBMI1) && amd64.Features.Has(amd64.FeatureLZCNT) &&
		bytes.Equal(own.code, fallback.code) {
		t.Errorf("clearing BMI1 and LZCNT did not change the compiled code, so the backend did not read them")
	}
}

// After grow copies a stack, every saved frame pointer in the copy names a frame in the copy, at the
// distance from the top it had in the original, and the chain still ends at the zero the entry
// preamble starts it with. amd64's epilogue restores the stack pointer from the frame pointer, so a
// link left naming the old stack would return its caller onto memory the collector may reuse
// (adjustClonedStack, ADR 0205).
//
// Neuter, run (2026-12-28, linux/amd64 on janus): with isa_amd64.go's adjustClonedStack a no-op, the
// first link names the old stack.
func TestAGrownStacksFramePointerChainLiesInTheNewStack(t *testing.T) {
	c := newCall()
	base := uintptr(unsafe.Pointer(&c.stack[0]))
	put := func(at, v uintptr) { binary.LittleEndian.PutUint64(c.stack[at-base:], uint64(v)) }
	// Three frames below the top, the outermost's saved frame pointer the chain's end.
	depths := []uintptr{512, 256, 64}
	for i, d := range depths {
		var next uintptr
		if i+1 < len(depths) {
			next = c.top - depths[i+1]
		}
		put(c.top-d, next)
	}
	c.execCtx.stackPointerBeforeGoCall = c.top - 1024
	c.execCtx.framePointerBeforeGoCall = c.top - depths[0]
	oldBase, oldLen := base, uintptr(len(c.stack))

	_, fp, ok := c.grow()
	if !ok {
		t.Fatal("grow refused an initial stack")
	}
	newBase := uintptr(unsafe.Pointer(&c.stack[0]))
	if newBase == oldBase {
		t.Fatal("grow did not move the stack, so the chain's rewrite is not exercised")
	}
	at := fp
	for i, d := range depths {
		if c.top-at != d {
			t.Fatalf("frame %d is %d below the top, want %d", i, c.top-at, d)
		}
		link := uintptr(binary.LittleEndian.Uint64(c.stack[at-newBase:]))
		if i+1 == len(depths) {
			if link != 0 {
				t.Errorf("the outermost frame's saved frame pointer is %#x, want the chain's end, 0", link)
			}
			break
		}
		if link >= oldBase && link < oldBase+oldLen {
			t.Fatalf("frame %d's saved frame pointer %#x names the old stack", i, link)
		}
		if link < newBase || link > c.top {
			t.Fatalf("frame %d's saved frame pointer %#x is outside the new stack [%#x, %#x]", i, link, newBase, c.top)
		}
		at = link
	}
}
