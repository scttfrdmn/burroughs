//go:build burroughs_compiler && burroughs_ablate_depth && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

// The burroughs_ablate_depth build is ADR 0209's tier-nodepth arm: the tier compiles with no call-depth count
// around a call, so the arm's delta from the tier arm is the count's cost. It is a measurement-only build. No lane
// runs under it, because a compiled recursion is then bounded only by the stack's 64 MiB ceiling, not at the
// interpreter's depth.
func init() { ablateDepth = true }
