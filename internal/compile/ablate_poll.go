//go:build burroughs_compiler && burroughs_ablate_poll && ((arm64 && (linux || darwin)) || (amd64 && linux))

package compile

// The burroughs_ablate_poll build is ADR 0209's tier-nopoll arm: the tier compiles with no poll at a function's
// entry or a loop's header, so the arm's delta from the tier arm is the poll's cost (ADR 0206). It is a
// measurement-only build. No lane runs under it, because without the poll a §3 stop cannot reach a call-free
// compiled loop, and a collection waits for it.
func init() { ablatePoll = true }
