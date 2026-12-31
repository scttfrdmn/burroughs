//go:build burroughs_compiler && burroughs_exitcount

package compile

import (
	"fmt"
	"sync/atomic"

	"github.com/scttfrdmn/burroughs/internal/compile/wazevoapi"
)

// exitCounts holds, in the burroughs_exitcount build, how many times compiled code has left to Go with each exit
// code in this process. ADR 0209 reads the tier's runtime half through it rather than ablating it: an arm
// without the runtime half would have no tier. It is an unmeasured build, so its atomic adds cost nothing a
// figure sees.
var exitCounts [wazevoapi.ExitCodeMask + 1]atomic.Uint64

// countExit counts one return from compiled code to Call's loop. ExitCodeOK is the return that ends a call
// normally, so its count is the number of calls into the tier that returned. A call a host function's error
// unwinds, as a Go program's proc_exit does, ends with no ExitCodeOK.
func countExit(code wazevoapi.ExitCode) { exitCounts[code&wazevoapi.ExitCodeMask].Add(1) }

// ExitCounts returns each exit code's count in this process, by the code's name, leaving out the codes that
// never occurred. Only the burroughs_exitcount build counts. Every other build returns nil.
func ExitCounts() map[string]uint64 {
	m := map[string]uint64{}
	for i := range exitCounts {
		if n := exitCounts[i].Load(); n > 0 {
			m[exitName(wazevoapi.ExitCode(i))] = n
		}
	}
	return m
}

// exitName is code's name, or its number where wazevo's String has no name for it and panics. A code Call's
// loop does not know is reported as an invariant there, and is still counted here.
func exitName(code wazevoapi.ExitCode) (name string) {
	defer func() {
		if recover() != nil {
			name = fmt.Sprintf("exit_code_%d", code)
		}
	}()
	return code.String()
}
