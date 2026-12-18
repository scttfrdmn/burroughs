// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package burroughs_test

import (
	"errors"
	"os"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs"
)

// gatedCoreModuleComponent is a component whose only section is one core module, and the core module's
// only section declares one GC struct type with no fields (#1596).
var gatedCoreModuleComponent = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
	0x01, 0x0d, // core module section, 13 bytes
	0x00, 0x61, 0x73, 0x6d, 0x01, 0x00, 0x00, 0x00, // core module preamble
	0x01, 0x03, 0x01, 0x5f, 0x00, // type section: one struct type, no fields
}

// mapTypeComponent is a component whose only section is a type section declaring one map type, `(type (map u8
// u8))`, a form the reader does not model (#1636). It was a nested component type until the reader modeled
// that (#1667).
var mapTypeComponent = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
	0x07, 0x04, // type section, 4 bytes
	0x01, 0x63, 0x7d, 0x7d, // one type: a map of u8 to u8
}

// invalidNameComponent is a component whose only section imports a resource type named "aBc", which is not
// kebab case: `(import "aBc" (type (sub resource)))`. Well-formed, and invalid (ADR 0177).
var invalidNameComponent = []byte{
	0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00, // component preamble
	0x0a, 0x08, // import section, 8 bytes
	0x01,                         // one import
	0x00, 0x03, 0x61, 0x42, 0x63, // plain name "aBc"
	0x03, 0x01, // a type, bounded by `sub resource`
}

// TestEveryEntryPointClassifiesARefusalTheSameWay is the boundary's own witness: one refusal must
// cross as one sentinel whichever door it came through.
//
// # The defect
//
// Three entry points load a component — [burroughs.LoadComponent],
// [burroughs.ComponentConfig.LoadComponent] and [burroughs.ComponentConfig.Run] — and each wrapped a
// different subset of the engine's refusals. Measured before the fix, with `gate:async` on and the
// committed `p3async-cancel` fixture:
//
//	bare LoadComponent            RAW — no public sentinel
//	ComponentConfig.LoadComponent ErrUnsupported
//	ComponentConfig.Run           ErrUnsupported
//
// So `errors.Is(err, ErrUnsupported)` was false through one door and true through the other two, and
// a CLI reading it fell to the catch-all exit code instead of the named one. **That is a bug rather
// than a missing convenience** — a sentinel exists so a caller can branch on it, and a boundary whose
// answer depends on which function you called is one a caller cannot branch on at all.
//
// # Why a grid and not three cells
//
// It was nine cells, three refusals by three doors, until #1596 added a fourth refusal that no door classified,
// and #1636 a fifth.
// Three methods that agree today agree by coincidence unless the agreement is asserted per refusal.
// The grid is every refusal against every entry point, so adding a fourth entry point or a fourth
// refusal shows up as a missing row rather than as silence.
//
// # Each cell asserts the refusal BEHIND the sentinel
//
// The chair's condition, and it is the difference between this table and a weaker one: `Run` accepts
// only components exporting `wasi:cli/run`, so a fixture built for one refusal can fail *earlier* at
// another entry point for an unrelated reason — a missing run export, a decode error — and produce
// the right sentinel for the wrong cause, or a different sentinel entirely. So every cell checks the
// message too, and a cell no fixture can reach is **declared unreachable with its reason** rather
// than passing on whatever error emerges.
func TestEveryEntryPointClassifiesARefusalTheSameWay(t *testing.T) {
	// The three doors. Each returns only an error, because that is the whole subject.
	type door struct {
		name string
		load func(wasm []byte) error
	}
	doors := []door{
		{"LoadComponent", func(w []byte) error {
			_, err := burroughs.LoadComponent(w)
			return err
		}},
		{"ComponentConfig.LoadComponent", func(w []byte) error {
			_, err := burroughs.ComponentConfig{}.LoadComponent(w)
			return err
		}},
		{"ComponentConfig.Run", func(w []byte) error {
			_, err := burroughs.ComponentConfig{}.Run(w)
			return err
		}},
	}

	for _, r := range []struct {
		refusal string
		fixture string
		// wasm, when non-nil, is the fixture's bytes in place of a committed file: for a component small
		// enough to read in the row itself.
		wasm  []byte
		async string
		// want is the public sentinel every reachable door must produce.
		want error
		// because is a phrase from the refusal's own message. It is what stops a cell passing on
		// the right sentinel for the wrong reason.
		because string
		// unreachable, when non-empty, says this refusal cannot be produced through any public
		// entry point and why. The arm then asserts that rather than asserting a classification.
		//
		// **No row sets it today**, and the mechanism is kept rather than deleted: the one row that
		// did (ErrUnsupportedForm) went live when #957 gave it a fixture, which is what the field is
		// for — a refusal with no fixture is written down and starts asserting when one arrives,
		// instead of being left out and forgotten.
		unreachable string
	}{
		{
			refusal: "gate:async off, a well-formed async component",
			fixture: "internal/component/testdata/p3async-hello.wasm",
			async:   "0",
			want:    burroughs.ErrGated,
			because: "gate:async is off in this build",
		},
		{
			refusal: "gate:async on, an async surface whose execution is not built",
			// backpressure.inc (0x24). This was p3async-cancel.wasm, the fixture the defect above was measured
			// on, until #1362 bound its future.cancel-read and future.drop-writable and it instantiated.
			fixture: "internal/component/testdata/asynclift/starting-wat-child/child.wasm",
			async:   "1",
			want:    burroughs.ErrUnsupported,
			because: "execution is not yet implemented",
		},
		// **This row was declared unreachable and is now live**, which is the outcome it was written
		// for: *"the row is written and will start asserting the moment a fixture reaches it."*
		// #957's by-name decode refusal reaches it. What it does NOT make reachable is the
		// *binding-stage* producer the old note described — `ErrUnsupportedForm` raised while walking,
		// which is still only exercised below the public path, by a walker stepped directly with a
		// host-filled lower (internal/component's TestBindingRefusesImplementedLowerCarryingUnmodeledKind),
		// and the public path still loads `p3hello` without error. (The real-guest witness here formerly
		// refused filesystem-error-code's `option` while walking; ADR 0116 modeled `option`, so that
		// binding now succeeds.) So the SENTINEL is reached, at decode, by
		// another route. That distinction is kept rather than smoothed over: a row that claimed to
		// cover the binding path would be asserting something no arm here measures.
		//
		// **The fixture moved from `thread-index-synth` to `cmthreads/switch`, because 0x26 is modeled
		// now.** ADR 0100's first build slice lowers `thread.index`, so that fixture is *gated* rather
		// than unsupported and this row failed on it through all three doors for exactly one run. The
		// row's subject is an UNMODELED production, and the decoder stops at `switch.wasm`'s first one:
		// `thread.resume-later` (0x28) after the first slice, `thread.suspend` (0x29) after the second.
		// The row's assertion is the generic *"shared-everything-threads built-in"*, so it follows the
		// subject without an edit.
		//
		// **It never runs out of subjects**, which an earlier version of this comment predicted it
		// would. ADR 0100's point 1 leaves the three 🧵② forms refused by name permanently, so once
		// phase 1 is complete a fixture using one of them keeps this row live — and phase 1 is now
		// complete: the switching slice modelled 0x29–0x2d, so the row reads `thread-ap-synth.wasm`'s
		// `thread.available-parallelism` (0x42).
		{
			refusal: "a canonical built-in this engine does not model",
			fixture: "internal/component/testdata/thread-ap-synth.wasm",
			async:   "1",
			want:    burroughs.ErrUnsupported,
			because: "shared-everything-threads built-in",
		},
		// #1596: a component whose core module uses a proposal whose gate is off. The core and wasip1 paths
		// refused it as ErrGated, and every component door let it cross with no public sentinel, so `burroughs
		// run` exited 1. The row's proposal is GC, which no component door can turn on (ADR 0166 refuses
		// FeatureStackSwitching there). **When `gate:gc` flips, this row fails as "accepted the fixture"**, and
		// its subject moves to a proposal still gated off, since the subject is the classification and not GC.
		{
			refusal: "a core module using a proposal whose gate is off",
			wasm:    gatedCoreModuleComponent,
			async:   "0",
			want:    burroughs.ErrGated,
			because: "gc: feature gate disabled",
		},
		// #1636: a type form in Binary.md that the reader does not model. It was refused with no sentinel, so
		// every door let it cross unclassified and a valid component read as a malformed one. The component
		// model suite's lane found 31 such rows. The row's form was the nested component type, the most common
		// of them there, until the reader modeled it (#1667) and this row failed as "accepted the fixture", as
		// this comment said it would. Its subject is the map valtype, 0x63, now. **When the reader models that,
		// this row fails the same way**, and moves to a form still unmodeled. **Neuter, run:** with the
		// sentinel's `%w` made `%v` at the 0x63 arm (valTypeFromOpcode, internal/component/types.go), all three
		// doors fail `errors.Is(err, ErrUnsupported)`.
		{
			refusal: "a type form the reader does not model",
			wasm:    mapTypeComponent,
			async:   "0",
			want:    burroughs.ErrUnsupported,
			because: "valtype opcode 0x63 not modeled",
		},
		// ADR 0177 choice 3: a component the specification rejects reads ErrInvalid at every door, as an invalid
		// core module does. Before the validator it loaded, since nothing judged an import's name.
		{
			refusal: "a component the validator rejects",
			wasm:    invalidNameComponent,
			async:   "0",
			want:    burroughs.ErrInvalid,
			because: "`aBc` is not in kebab case",
		},
	} {
		t.Run(r.refusal, func(t *testing.T) {
			wasm := r.wasm
			if wasm == nil {
				var err error
				if wasm, err = os.ReadFile(r.fixture); err != nil {
					t.Fatalf("the committed fixture is missing, so this row asserts nothing: %v", err)
				}
			}

			if r.unreachable != "" {
				// The arm still runs, and still asserts something falsifiable: that the fixture
				// really does NOT produce this refusal. If one ever does, this fails and the row
				// becomes a live three-cell check — which is the point of keeping it.
				t.Setenv("BURROUGHS_ASYNC", r.async)
				for _, d := range doors {
					gotErr := d.load(wasm)
					if gotErr != nil && strings.Contains(gotErr.Error(), r.because) {
						t.Errorf("%s now produces %q, so this refusal is REACHABLE and the row "+
							"must start asserting it: %v\nrecorded reason for unreachability: %s",
							d.name, r.because, gotErr, r.unreachable)
					}
				}
				t.Logf("row declared unreachable: %s", r.unreachable)
				return
			}

			for _, d := range doors {
				t.Run(d.name, func(t *testing.T) {
					t.Setenv("BURROUGHS_ASYNC", r.async)
					gotErr := d.load(wasm)
					if gotErr == nil {
						t.Fatalf("%s accepted the fixture, so this cell measures nothing", d.name)
					}
					// The sentinel: what a caller branches on.
					if !errors.Is(gotErr, r.want) {
						t.Errorf("%s: errors.Is(err, %v) is false, so a caller cannot branch on "+
							"this refusal through this door.\ngot: %v", d.name, r.want, gotErr)
					}
					// The refusal behind it: what stops the cell passing for the wrong reason.
					if !strings.Contains(gotErr.Error(), r.because) {
						t.Errorf("%s: the refusal does not mention %q, so this cell may be the "+
							"right sentinel from the wrong cause — Run in particular rejects a "+
							"component with no wasi:cli/run export, which is not this refusal.\n"+
							"got: %v", d.name, r.because, gotErr)
					}
				})
			}
		})
	}
}
