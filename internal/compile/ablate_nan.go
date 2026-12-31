//go:build burroughs_compiler && burroughs_ablate_nan && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

// The burroughs_ablate_nan build is ADR 0209's tier-nonan arm: the tier compiles with no NaN canonicalisation,
// so the arm's delta from the tier arm is canonNaN's cost. It is a measurement-only build. No lane runs under it,
// because on amd64 a NaN's bits can then differ from the interpreter's. arm64 canonicalises nothing in the
// frontend (its entry sets the FPCR's DN bit, ADR 0203), so there the arm removes nothing.
func init() { ablateNaN = true }
