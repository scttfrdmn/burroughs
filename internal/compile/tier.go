//go:build burroughs_compiler

package compile

import (
	"maps"
	"sync"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// Compile compiles m whole, or declines it with the reason the lane counts. m must be validated.
// Every outcome is counted (Counts).
//
// A panic in the ported pipeline is a shape the subset check let through and the pipeline does not
// handle. It is declined as "compile panic", counted by that name, rather than taking the process down
// with it, so the lane's printed declines are where it is seen.
func Compile(m *binary.Module) (cm *Module, d *Decline) {
	defer func() {
		if r := recover(); r != nil {
			cm, d = nil, decline("compile panic", "%v", r)
		}
		record(d)
	}()
	return compileArch(m)
}

// Trap is a trap compiled code reported, by kind. The interpreter maps each to its own *Trap value,
// so an assert_trap row reads the same on both tiers.
type Trap uint8

// The traps the first slice can report.
const (
	TrapNone Trap = iota
	TrapUnreachable
	TrapIntegerDivideByZero
	TrapIntegerOverflow
	TrapInvalidConversion
	TrapCallStackExhausted
)

// stats is what the lane reads as the tier's reach: how many modules it compiled, and how many it
// declined, by reason (ADR 0203). A lane whose tier compiled nothing would pass every row on the
// interpreter, so the count is held above a floor rather than assumed.
var stats struct {
	mu       sync.Mutex
	compiled int
	declined map[string]int
}

func record(d *Decline) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	if d == nil {
		stats.compiled++
		return
	}
	if stats.declined == nil {
		stats.declined = map[string]int{}
	}
	stats.declined[d.Reason]++
}

// RecordInstanceDecline counts a module that compiled but could not be instantiated on the tier, and
// so ran on the interpreter. It moves the module from the compiled count to the declined one.
func RecordInstanceDecline(err error) {
	stats.mu.Lock()
	stats.compiled--
	stats.mu.Unlock()
	record(&Decline{Reason: "instance", Detail: err.Error()})
}

// Counts reports the tier's reach in this process so far.
func Counts() (compiled int, declined map[string]int) {
	stats.mu.Lock()
	defer stats.mu.Unlock()
	return stats.compiled, maps.Clone(stats.declined)
}
