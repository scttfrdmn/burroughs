// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestWASIP1ConfigRunClassifiesEveryRefusalAndTrap is grave #1475's witness: `WASIP1Config.Run` returns each
// refusal and each trap as the class [burroughs.Config.Instantiate] returns for it, and as no other.
//
// # The defect
//
// Run returned `internal/wasi`'s error as it came. A trap in `_start` was `wasi: _start: %w` over the engine's
// own trap type, which no caller outside this module can name, and a decode, validate or link failure was none
// of ErrGated, ErrMalformed, ErrInvalid or ErrUnlinkable. So `burroughs run` exited a preview-1 trap with 1,
// "this invocation's own failure", where a core module's trap exits 4. The spawn door's four link refusals
// said `wasi: link:` in their text and carried no link identity at all.
//
// # Each row asserts its class, the refusal behind it, and that no other class answers
//
// The refusal behind the sentinel is `componenterrclass_test.go`'s condition, for its reason: a fixture built for
// one refusal can fail earlier for another, and produce a sentinel for the wrong cause. The exclusivity check is
// grave #301's: a gated module that also answered ErrMalformed would tell a caller their module is broken.
//
// A row no input can reach is **declared unreachable with its reason**, as that file does, and its arm still
// asserts something falsifiable: that the candidate fixture does not produce the refusal. If one ever does, the
// row fails and must start asserting.
//
// NEUTER, run: `WASIP1Config.Run` returns `wasi.Run`'s error unclassified. Every live row fails by its class's
// name, `Run's error is not ErrGated` and so on, and the two trap rows with `is not a *Trap`.
func TestWASIP1ConfigRunClassifiesEveryRefusalAndTrap(t *testing.T) {
	encode := func(t *testing.T, src string) []byte {
		t.Helper()
		w, err := text.EncodeModule([]byte(src))
		if err != nil {
			t.Fatalf("assembling the fixture failed, so this row's subject was never reached: %v", err)
		}
		return w
	}

	// The classes, in Config.Instantiate's order. A row names one; the others must not answer.
	classes := []struct {
		name string
		is   func(error) bool
	}{
		{"ErrGated", func(e error) bool { return errors.Is(e, burroughs.ErrGated) }},
		{"ErrUnsupported", func(e error) bool { return errors.Is(e, burroughs.ErrUnsupported) }},
		{"ErrMalformed", func(e error) bool { return errors.Is(e, burroughs.ErrMalformed) }},
		{"ErrDeclined", func(e error) bool { return errors.Is(e, burroughs.ErrDeclined) }},
		{"ErrInvalid", func(e error) bool { return errors.Is(e, burroughs.ErrInvalid) }},
		{"ErrUnlinkable", func(e error) bool { return errors.Is(e, burroughs.ErrUnlinkable) }},
		{"*Trap", func(e error) bool {
			var tr *burroughs.Trap
			return errors.As(e, &tr)
		}},
	}

	// A preview-1 import, so each fixture is a wasip1 command as `IsCommand` reads one, where it gets that far.
	const procExit = `(import "wasi_snapshot_preview1" "proc_exit" (func (param i32)))`

	// shared-everything-threads' 0x65 heap-type prefix, as a parameter type: well-formed under a proposal no gate
	// admits (#1120). Hand-built, because the text encoder has no spelling for it.
	unimplemented := []byte{
		0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, // "\0asm", version 1
		0x01, 0x05, 0x01, 0x60, 0x01, 0x65, 0x00, // type section: one func type, one 0x65 param, no results
	}

	for _, r := range []struct {
		name string
		// src is the fixture's text, or raw its bytes where the text encoder has no spelling for it.
		src     string
		raw     []byte
		class   string
		because string
		// unreachable, when non-empty, says no input reaches this row's refusal through Run, and why.
		unreachable string
	}{
		{
			name:    "a gated proposal",
			src:     `(module (type $s (struct (field i32))) ` + procExit + ` (func (export "_start")))`,
			class:   "ErrGated",
			because: "feature gate disabled",
		},
		{
			name:    "a proposal no gate admits",
			raw:     unimplemented,
			class:   "ErrUnsupported",
			because: "not implemented by this engine",
		},
		{
			name:    "bytes that are not a module",
			raw:     []byte("not a wasm module"),
			class:   "ErrMalformed",
			because: "magic header not detected",
		},
		{
			name: "a construct the validator declines",
			// The last decliner, before #427 typed `fd 0x100..0x12f`.
			src: `(module ` + procExit + ` (func (export "_start")
				(drop (i8x16.relaxed_swizzle (v128.const i64x2 0 0) (v128.const i64x2 0 0)))))`,
			class:   "ErrDeclined",
			because: "instruction not in this slice",
			unreachable: "the validator types every instruction the decoder admits under the default features " +
				"since #427, so nothing declines (burroughs_test.go's retired decliningWAT); the arm is kept for " +
				"Config.Instantiate's symmetry",
		},
		{
			name:    "a module that breaks a typing rule",
			src:     `(module ` + procExit + ` (func (export "_start") i64.const 42 i32.eqz drop))`,
			class:   "ErrInvalid",
			because: "type mismatch",
		},
		{
			name:    "an import the preview-1 host does not supply",
			src:     `(module (import "wasi_snapshot_preview1" "no_such_function" (func)) (func (export "_start")))`,
			class:   "ErrUnlinkable",
			because: "unknown import",
		},
		{
			name: "the spawn door with the wrong type",
			src: `(module (import "burroughs" "spawn" (func (param i64))) ` + procExit + `
				(memory (export "memory") 1 1 shared) (func (export "mstart") (param i32)) (func (export "_start")))`,
			class:   "ErrUnlinkable",
			because: "must have type (i32) -> () or (i32) -> (i32)",
		},
		{
			name: "the spawn door with an mstart of the wrong type",
			src: `(module (import "burroughs" "spawn" (func (param i32))) ` + procExit + `
				(memory (export "memory") 1 1 shared) (func (export "mstart")) (func (export "_start")))`,
			class:   "ErrUnlinkable",
			because: `"mstart" export must have type (i32) -> ()`,
		},
		{
			name: "the spawn door with no mstart",
			src: `(module (import "burroughs" "spawn" (func (param i32))) ` + procExit + `
				(memory (export "memory") 1 1 shared) (func (export "_start")))`,
			class:   "ErrUnlinkable",
			because: `exports no function "mstart"`,
		},
		{
			// #1482: refused at the first spawn, as a *Trap, until the door's link check named it. NEUTER, run
			// (2026-12-04, darwin/arm64): the check removed, and this row fails with "Run's error is not
			// ErrUnlinkable …: trap: host function trapped: burroughs: thread entry must take one i32 and return
			// nothing: function 0 is a host function, which runs no guest body …".
			name: "the spawn door with an imported mstart",
			src: `(module (import "wasi_snapshot_preview1" "proc_exit" (func $exit (param i32)))
				(import "burroughs" "spawn" (func $spawn (param i32))) (memory (export "memory") 1 1 shared)
				(export "mstart" (func $exit)) (func (export "_start") (call $spawn (i32.const 1))))`,
			class:   "ErrUnlinkable",
			because: `"mstart" export is an imported function`,
		},
		{
			name: "the spawn door imported with a type that is not a function type",
			src: `(module (type $s (struct (field i32))) (import "burroughs" "spawn" (func (param i32)))
				` + procExit + ` (memory (export "memory") 1 1 shared) (func (export "_start")))`,
			class:   "ErrUnlinkable",
			because: "not a function type",
			unreachable: "a function import's type index can name a non-function type only in a module with GC's " +
				"composite types, which the decoder refuses as gated first, and validation refuses such an import " +
				"before the door is read",
		},
		{
			name:    "a trap in a start function, at instantiation",
			src:     `(module ` + procExit + ` (func $boom unreachable) (start $boom) (func (export "_start")))`,
			class:   "*Trap",
			because: "unreachable",
		},
		{
			name:    "a trap in _start",
			src:     `(module ` + procExit + ` (func (export "_start") unreachable))`,
			class:   "*Trap",
			because: "unreachable",
		},
	} {
		t.Run(r.name, func(t *testing.T) {
			wasm := r.raw
			if r.src != "" {
				wasm = encode(t, r.src)
			}
			var stdout, stderr bytes.Buffer
			cfg := burroughs.WASIP1Config{Stdin: strings.NewReader(""), Stdout: &stdout, Stderr: &stderr}
			code, err := cfg.Run(wasm)

			if r.unreachable != "" {
				if err != nil && strings.Contains(err.Error(), r.because) {
					t.Errorf("Run now produces %q, so this refusal is REACHABLE and the row must start asserting "+
						"%s: %v\nrecorded reason for unreachability: %s", r.because, r.class, err, r.unreachable)
				}
				t.Logf("row declared unreachable: %s", r.unreachable)
				return
			}

			if err == nil {
				t.Fatalf("Run = (%d, nil): the fixture ran, so this row measures nothing", code)
			}
			if code != 0 {
				t.Errorf("Run = (%d, %v): a refusal or a trap is (0, err)", code, err)
			}
			for _, c := range classes {
				switch got := c.is(err); {
				case c.name == r.class && !got:
					t.Errorf("Run's error is not %s, so a caller cannot branch on this refusal: %v", c.name, err)
				case c.name != r.class && got:
					t.Errorf("Run's error is %s as well as %s, so a caller branching on %s misreads it: %v",
						c.name, r.class, c.name, err)
				}
			}
			if !strings.Contains(err.Error(), r.because) {
				t.Errorf("the error does not mention %q, so the row may be the right class for the wrong cause: %v",
					r.because, err)
			}
			// A trap's Reason is the engine's spec text, unparaphrased (Trap's own doc).
			var tr *burroughs.Trap
			if r.class == "*Trap" && errors.As(err, &tr) && tr.Reason != r.because {
				t.Errorf("the *Trap's Reason is %q, want the spec's %q", tr.Reason, r.because)
			}
		})
	}
}
