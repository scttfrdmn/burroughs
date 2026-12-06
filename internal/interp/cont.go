// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"errors"
	"fmt"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// The stack-switching proposal's seven single-byte opcodes (the third pin's decode.ml, 0xe0-0xe6),
// which decode and validate behind Features.StackSwitching since D1 (#1525) and which this package
// does not execute until E1 (#1526).
const (
	opContNew        = 0xe0
	opContBind       = 0xe1
	opSuspend        = 0xe2
	opResume         = 0xe3
	opResumeThrow    = 0xe4
	opResumeThrowRef = 0xe5
	opSwitch         = 0xe6
)

// ErrContinuationUnimplemented is a stack-switching instruction reached by the interpreter, which has
// no continuations yet (ADR 0163 (i)).
//
// **Refused by name, on #1120's precedent, and never as ErrUnsupportedOp's "no arm".** The arm
// exists: it is this decline. Reporting "no arm for opcode e3" would file a proposal whose decoding
// and validation are done in the same bucket as an opcode nobody has looked at, and the board's
// buckets are a work plan only while each key names the thing actually missing.
//
// The error a site returns wraps three sentinels, each for a different reader:
//   - this one, so a caller can ask about continuations specifically;
//   - binary.ErrUnimplementedProposal, the decoder's name for a proposal this engine only partly
//     implements, whose doc records this as its second shape;
//   - ErrUnsupported, which is what the public doors' publicError classifies as the public
//     ErrUnsupported. No public door decodes a continuation instruction today, because the gate is
//     internal (Scott's ruling 2 on #1517), so that classification is the path a public gate would
//     take, not one a caller can reach.
//
// It is never a trap. A trap is the module's own failure, and this is the engine's.
//
// It retires with E1–E3 (#1526, #1527, #1528), when the seven instructions execute and the arm in
// exec.go is deleted.
var ErrContinuationUnimplemented = errors.New("continuations are not implemented by this engine")

// continuationUnimplemented is the error the dispatch returns for one of the seven, with the
// instruction named by the reference's own constructor (binary.OpMnemonic), so the name comes from
// the generated table rather than from a list kept here.
type continuationUnimplemented struct{ op uint32 }

func (e continuationUnimplemented) Error() string {
	name, ok := binary.OpMnemonic(e.op)
	if !ok {
		name = "unknown"
	}
	return fmt.Sprintf("interp: stack switching: %s (%#02x): %s", name, e.op, ErrContinuationUnimplemented)
}

// Unwrap is the multi-error form, so errors.Is answers yes for each of the three sentinels the
// type's doc names and the message carries only the one sentence.
func (e continuationUnimplemented) Unwrap() []error {
	return []error{ErrContinuationUnimplemented, binary.ErrUnimplementedProposal, ErrUnsupported}
}
