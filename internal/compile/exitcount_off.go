//go:build burroughs_compiler && !burroughs_exitcount

package compile

import "github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"

// countExit counts nothing outside the burroughs_exitcount build (exitcount.go, ADR 0209), and is inlined away.
func countExit(wazevoapi.ExitCode) {}

// ExitCounts returns nil outside the burroughs_exitcount build, which is the only one that counts.
func ExitCounts() map[string]uint64 { return nil }
