//go:build burroughs_compiler && ((arm64 && (linux || darwin)) || (amd64 && linux))

package interp

import (
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
)

// exitSrc's two exports run the same compiled loop n times. "import" calls an import that does nothing, so each
// iteration leaves compiled code for Go and comes back. "local" calls a local function that does nothing, which
// is the same loop with no exit.
const exitSrc = `(module
	(import "h" "nop" (func $nop))
	(func $local)
	(func (export "import") (param i32)
		(loop $l (call $nop) (br_if $l (local.tee 0 (i32.sub (local.get 0) (i32.const 1))))))
	(func (export "local") (param i32)
		(loop $l (call $local) (br_if $l (local.tee 0 (i32.sub (local.get 0) (i32.const 1)))))))`

// BenchmarkTierExit prices one exit from compiled code to Go, for ADR 0209's reading of trigger 2: the "import"
// row's ns/op less the "local" row's is one import call's round trip through the interpreter's call path
// (CallImport, then runHost). The reading multiplies it by the exit-count build's counts. It is run beside the
// ablation arms, in the same measured task (scripts/xbench.sh run --ablate).
func BenchmarkTierExit(b *testing.B) {
	b.Setenv("BURROUGHS_COMPILER", "1")
	in := hostLink(b, exitSrc, binary.Features{}, hostImports(map[string]Extern{
		"nop": HostExtern(ft(nil, nil), func(*Caller, []Value) ([]Value, error) { return nil, nil }),
	}))
	if in.tier.ci == nil {
		b.Fatal("the module was not compiled, so this would price the interpreter's call")
	}
	for _, entry := range []string{"import", "local"} {
		b.Run(entry, func(b *testing.B) {
			// The loop's count is an i32, so a b.N past it runs in chunks, each one more call into the tier.
			for n := b.N; n > 0; n -= 1 << 24 {
				if _, err := in.Invoke(entry, I32(int32(min(n, 1<<24)))); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}
