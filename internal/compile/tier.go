//go:build burroughs_compiler

package compile

import (
	"errors"
	"maps"
	"runtime"
	"sync"
	"sync/atomic"
	"weak"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// ErrInvariant marks an error that is the tier's own, an engine invariant broken. Every other error
// Call returns is one a Host method returned from an import call, and it is returned unchanged, so a
// host function's error, proc_exit's unwind among them, reaches the embedder as the interpreter
// would have delivered it (ADR 0204).
var ErrInvariant = errors.New("compile: engine invariant broken")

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

// shared holds each decoded module's one compile, keyed weakly, so an entry lives only while its
// module does: a cleanup on the module deletes it.
var shared sync.Map // weak.Pointer[binary.Module] -> *sharedCompile

// sharedCompile is one module's compile, run once and read by every instantiation after it.
type sharedCompile struct {
	once sync.Once
	cm   *Module
	d    *Decline
}

// CompileShared is Compile run once per decoded module. A module instantiated again, as a serve pool's
// instances instantiate one component's core modules, shares the first instantiation's compiled module:
// its code is not written once mapped and NewInstance only reads it, as an agent's context already
// shares it (Instance.Agent). Every call counts its outcome, as Compile does, so Counts stays a count
// of instantiations, which is what the lanes' floors read (ADR 0208, Amendment 1, item 6).
//
// Compile itself is not memoised, because its outcome is also a function of the CPU features it reads,
// which a test of a feature's decline changes between two compiles of one module.
func CompileShared(m *binary.Module) (*Module, *Decline) {
	k := weak.Make(m)
	v, loaded := shared.LoadOrStore(k, new(sharedCompile))
	e := v.(*sharedCompile)
	if !loaded {
		runtime.AddCleanup(m, func(k weak.Pointer[binary.Module]) { shared.Delete(k) }, k)
	}
	ran := false
	e.once.Do(func() {
		ran = true
		e.cm, e.d = Compile(m)
	})
	if !ran {
		record(e.d)
	}
	return e.cm, e.d
}

// Trap is a trap compiled code reported, by kind. The interpreter maps each to its own *Trap value,
// so an assert_trap row reads the same on both tiers.
type Trap uint8

// The traps compiled code can report.
const (
	TrapNone Trap = iota
	TrapUnreachable
	TrapIntegerDivideByZero
	TrapIntegerOverflow
	TrapInvalidConversion
	TrapCallStackExhausted
	TrapMemoryOutOfBounds
	TrapUnalignedAtomic
)

// Host is how a compiled instance reaches the interpreter's instance it belongs to (ADR 0204). It is
// bound once, at NewInstance, and each exit to Go calls it with the agent Call was given: the
// interpreter's state for that one call, which the tier passes through and never reads.
type Host interface {
	// Poll parks the calling agent while a stop is requested.
	Poll(agent any)
	// Memory is the instance's memory's current image, where that memory is unshared. The tier reads
	// its base and length at each entry and after every exit that can change them, and never retains
	// the slice past the call. A shared memory is read through its binding instead (MemoryBinding).
	Memory() []byte
	// GrowMemory grows the instance's memory by delta pages on the agent's thread, through the
	// interpreter's own grow, and returns its old size in pages, or -1 where the grow fails.
	GrowMemory(agent any, delta uint64) int64
	// MemoryCopy and MemoryFill run the interpreter's own memory.copy and memory.fill over the
	// instance's memory on the agent's thread, polling between chunks (§3 SP-1, ADR 0104). The
	// tier calls them only for a length longer than one chunk, and only once it has checked the
	// bounds, so an error is an engine invariant broken.
	MemoryCopy(agent any, dst, src, n uint64) error
	MemoryFill(agent any, dst uint64, val byte, n uint64) error
	// CallImport runs the module's imported function idx through the interpreter's own call path, on
	// the agent's thread. depth is the call depth compiled code reached, counting this call, so a
	// recursion that crosses tiers is bounded where the interpreter bounds it. vals holds the
	// arguments' bits on entry and receives the results' bits. An error is the callee's, and Call
	// returns it unchanged.
	CallImport(agent any, idx int, depth uint64, vals []uint64) error
	// IndirectCallTrap is the trap the interpreter's own call_indirect raises for element elem of
	// table tableIdx, called with type typeIdx, where compiled code found the element out of
	// bounds, null or of another type (ADR 0204, the tables slice). An error that is not a trap
	// the interpreter would have raised is an engine invariant broken.
	IndirectCallTrap(agent any, typeIdx, tableIdx uint32, elem uint64) error
	// AtomicWait and AtomicNotify run the interpreter's own memory.atomic.wait32 (width 4),
	// memory.atomic.wait64 (width 8) and memory.atomic.notify on the agent's thread, over the
	// instance's memory, with the operands compiled code popped and the memarg's offset (ADR 0207).
	// Compiled code checks nothing first, so every trap, and its order, is the interpreter's, and the
	// error is the trap. The result is the instruction's.
	AtomicWait(agent any, width int, addr, expected uint64, timeout int64, offset uint64) (uint32, error)
	AtomicNotify(agent any, addr uint64, count uint32, offset uint64) (uint32, error)
}

// MemoryBinding is a shared memory's one binding (ADR 0207): its base and its length in bytes, in the
// layout compiled code reads an imported memory by, with no Go pointer in it. Every compiled instance
// that reaches the memory names the same binding in its module context. The memory writes the length
// with an atomic store after each grow has published its image, and compiled code reads it with an
// atomic load before each access. The base is written once, before any instance can see the binding:
// a shared memory never moves (decisions 0056 and 0076).
type MemoryBinding [2]atomic.Uint64

// Binding is what an instance's interpreter state gives its compiled instance at NewInstance.
type Binding struct {
	// Globals holds each global's value as the interpreter evaluated it (lo and hi halves; hi is
	// zero for every type the tier compiles).
	Globals []uint64
	// Tables holds each table's contents once instantiation has filled it, a slot as the function
	// index it names in the instance's own index space, or -1 for null. A table the tier compiles
	// is not written after instantiation (adapt), so the contents are read once.
	Tables [][]int32
	// HostImports says, for each imported function, whether a host function fills it, which the
	// interpreter's call_indirect runs without checking the call depth.
	HostImports []bool
	// SharedMemory is the instance's memory's binding when that memory is shared, and nil otherwise.
	SharedMemory *MemoryBinding
}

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
