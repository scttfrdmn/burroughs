// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package interp

import (
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"unsafe"
)

// agentFields are the fields of `stack` that are the agent's whichever fiber it runs (`stack`, ADR 0162's F4,
// #1524). Every other field of `stack` is its embedded `fiber`.
var agentFields = map[string]bool{
	"t":            true,
	"ctxSlots":     true,
	"cmThreadIdx":  true,
	"mayNotLeave":  true,
	"canonCallers": true,
	"argRegion":    true,
}

// fieldOf is a settable view of a struct's field i, unexported or not.
func fieldOf(v reflect.Value, i int) reflect.Value {
	f := v.Field(i)
	return reflect.NewAt(f.Type(), unsafe.Pointer(f.UnsafeAddr())).Elem()
}

// fill gives v a value of its type that no other seed gives it: a fresh array for a slice, a fresh object for a
// pointer, the seed for a number, and the seed's parity for a bool.
func fill(t *testing.T, v reflect.Value, seed int) {
	t.Helper()
	switch v.Kind() {
	case reflect.Slice:
		v.Set(reflect.MakeSlice(v.Type(), 1, 1+seed))
	case reflect.Pointer:
		v.Set(reflect.New(v.Type().Elem()))
	case reflect.Array:
		fill(t, v.Index(0), seed)
	case reflect.Int, reflect.Int32, reflect.Int64:
		v.SetInt(int64(seed))
	case reflect.Uint8, reflect.Uint32, reflect.Uint64:
		v.SetUint(uint64(seed))
	case reflect.Bool:
		v.SetBool(seed%2 == 1)
	default:
		t.Fatalf("fill has no arm for a %s field; add one, or the field's swap goes unread", v.Type())
	}
}

// identity is what a field holds, read so that two fields are equal only if they are the same storage: a slice
// is its array, length and capacity, a pointer is its address, and anything else is its value.
func identity(v reflect.Value) string {
	switch v.Kind() {
	case reflect.Slice:
		return fmt.Sprintf("slice %#x len %d cap %d", v.Pointer(), v.Len(), v.Cap())
	case reflect.Pointer:
		return fmt.Sprintf("pointer %#x", v.Pointer())
	default:
		return fmt.Sprintf("%v", v.Interface())
	}
}

// TestSwapFiberMovesEveryFiberField is `swapFiber`'s witness: one exchange moves every field of the stack's fiber
// into the fiber it is given and every field of that fiber into the stack, it moves none of the agent's fields, and
// a second exchange puts both back. Each field is set by reflection to storage no other field holds, so a field the
// exchange misses is named, and a field added to `fiber` is read the day it is added, with no edit here.
//
// NEUTERS, each run (2026-12-07, darwin/arm64) and each failing only this test in the package:
//   - `swapFiber` as `s.fiber = *f`, a copy rather than an exchange: all 13 of the fiber's fields are named, the
//     given fiber's after the first exchange and the stack's after the second;
//   - `swapFiber` as an exchange that puts `recs` back: `recs` alone is named, on both sides, after the first.
func TestSwapFiberMovesEveryFiberField(t *testing.T) {
	var st stack
	var other fiber
	sv := reflect.ValueOf(&st).Elem()
	fv := sv.Field(0)
	ov := reflect.ValueOf(&other).Elem()
	ft := fv.Type()
	if ft != reflect.TypeFor[fiber]() {
		t.Fatalf("stack's first field is a %s, not the fiber; TestEveryStackFieldIsTheFibersOrTheAgents says why it "+
			"must be", ft)
	}
	if ft.NumField() == 0 {
		t.Fatalf("fiber has no fields, so every assertion below is vacuous")
	}
	for i := range ft.NumField() {
		fill(t, fieldOf(fv, i), 2*i+1)
		fill(t, fieldOf(ov, i), 2*i+2)
	}
	var agentNames []string
	for i := 1; i < sv.NumField(); i++ {
		fill(t, fieldOf(sv, i), 1000+i)
		agentNames = append(agentNames, sv.Type().Field(i).Name)
	}

	read := func(v reflect.Value) []string {
		out := make([]string, v.NumField())
		for i := range out {
			out[i] = identity(fieldOf(v, i))
		}
		return out
	}
	mine, theirs, agent := read(fv), read(ov), read(sv)[1:]
	for i := range ft.NumField() {
		if mine[i] == theirs[i] {
			t.Fatalf("fill gave the stack's and the other fiber's %s the same value (%s), so this test could not "+
				"tell whether the exchange moved it", ft.Field(i).Name, mine[i])
		}
	}

	check := func(when string, wantStack, wantOther []string) {
		t.Helper()
		gotStack, gotOther := read(fv), read(ov)
		for i := range ft.NumField() {
			name := ft.Field(i).Name
			if gotStack[i] != wantStack[i] {
				t.Errorf("%s: the stack's fiber's %s holds %s, want %s", when, name, gotStack[i], wantStack[i])
			}
			if gotOther[i] != wantOther[i] {
				t.Errorf("%s: the given fiber's %s holds %s, want %s", when, name, gotOther[i], wantOther[i])
			}
		}
		for i, got := range read(sv)[1:] {
			if got != agent[i] {
				t.Errorf("%s: the agent's %s moved: it holds %s, and held %s before any exchange",
					when, agentNames[i], got, agent[i])
			}
		}
	}

	st.swapFiber(&other)
	check("after one exchange", theirs, mine)
	st.swapFiber(&other)
	check("after a second exchange", mine, theirs)
}

// TestEveryStackFieldIsTheFibersOrTheAgents makes each of `stack`'s fields one or the other (`stack`, ADR 0162's
// F4): its first field is the embedded `fiber`, and each field after it is one of `agentFields`. A field added to
// `stack` outside the fiber is named here, so whether a switch moves it is decided when it is added rather than
// found when a continuation runs on the wrong one. A field of the agent moved into the fiber is named too.
//
// **It also holds the layout F4 was built to keep** (`fiber`). On amd64 a field within 127 bytes of the stack's
// address is reached with a one-byte displacement and a field further out with a four-byte one, so which fields
// are in the first 128 bytes decides every instruction's length. The fields there are base's, `num` through
// `tracking`, and every field past them stays past them.
//
// NEUTERS, each run (2026-12-07, darwin/arm64):
//   - an `extra int` field added to `stack` after `argRegion`: named as neither the fiber's nor the agent's. The
//     stack is then 328 B, so `TestAnInvokeAllocatesInBasesSizeClasses` fails beside it, and nothing else does;
//   - `mayNotLeave` moved into `fiber`, after `tracking`: named twice, as missing from the stack's agent fields and
//     as an agent's field in the fiber, and it fails only this test. (`t` cannot be the specimen: moving it breaks
//     the build at every stack literal that sets it, which is the compiler asking first.) It lands at offset 128, so
//     the layout half holds;
//   - `ctrlTop` moved before `tracking`, which leaves the stack 320 B: the layout half alone names the first 128
//     bytes as holding `ctrlTop` where base held `tracking`, and it fails only this test.
func TestEveryStackFieldIsTheFibersOrTheAgents(t *testing.T) {
	st := reflect.TypeFor[stack]()
	ft := reflect.TypeFor[fiber]()
	if st.NumField() == 0 || st.Field(0).Type != ft || !st.Field(0).Anonymous || st.Field(0).Offset != 0 {
		t.Fatalf("stack's first field must be its fiber, embedded at offset 0, so that every fiber field keeps the "+
			"offset it had as stack's own and is read as `st.num` and so on; it is %+v", st.Field(0))
	}
	seen := map[string]bool{}
	for i := 1; i < st.NumField(); i++ {
		f := st.Field(i)
		seen[f.Name] = true
		if !agentFields[f.Name] {
			t.Errorf("stack's %s is neither the fiber's nor the agent's: put it in `fiber` if a switch to another "+
				"fiber should take it, or add it to agentFields with the reason it stays with the agent", f.Name)
		}
	}
	for name := range agentFields {
		if !seen[name] {
			t.Errorf("agentFields names %s, which is not a field of stack after its fiber", name)
		}
	}
	for i := range ft.NumField() {
		if name := ft.Field(i).Name; agentFields[name] {
			t.Errorf("fiber has the agent's %s: a switch would move it to the fiber it switched from", name)
		}
	}

	// The offsets are a 64-bit build's. No lane builds a 32-bit target, and one that did would fail here, which is
	// where the layout claim would have to be read again: not a skip, which would answer by not asking.
	const disp8 = 128
	base := []string{"num", "edgeBuf", "refs", "numSeq", "refSeq", "nextSeq", "tracking"}
	var near []string
	for _, f := range reflect.VisibleFields(st) {
		if len(f.Index) == 1 && f.Index[0] == 0 {
			continue // the fiber itself, at offset 0
		}
		off := f.Offset
		if len(f.Index) == 2 {
			off = st.Field(0).Offset + ft.Field(f.Index[1]).Offset
		}
		if off < disp8 {
			near = append(near, f.Name)
		}
	}
	if got, want := strings.Join(near, " "), strings.Join(base, " "); got != want {
		t.Errorf("the fields in stack's first %d bytes are %q, and base's were %q: an instruction reaching a field "+
			"that crossed the line changed length", disp8, got, want)
	}
}

// fiberOwners are the types a fiber is made inside, each with the field it is made in: a stack's is its embedded
// fiber, and a continuation's will be its own (E1, #1526; the field name is the v0.19.0 plan's, #1517).
var fiberOwners = map[string]string{
	"stack":   "fiber",
	"contObj": "fib",
}

// TestEveryFiberIsMadeInsideItsOwner is `swapFiber`'s structural control, and the sibling of
// `TestEveryStackCreationSiteCrossesTheBoundary` and `TestEveryStackCreationSiteCarriesAThread`: it reads the same
// population, the package's non-test sources, for where a fiber can come from and where one can go.
//
// **A fiber's slices are its storage**, so a fiber copied while its source lives on gives two owners one operand,
// label and record array (`swapFiber`). The copy has no runtime signal: a push through either owner writes the
// other's frames. So this asks the source, and allows the name `fiber` in exactly these places:
//   - its declaration, and the field it is in each owner's declaration (`fiberOwners`);
//   - a `fiber` literal that is the value of that field in its owner's literal, as each stack creation site writes;
//   - `swapFiber`, its parameter and its two reads of the stack's fiber, the one place a whole fiber moves.
//
// Anything else is named: a `fiber` literal on its own, a `.fiber` read or write outside `swapFiber`, a
// `new(fiber)`, a variable, parameter or result of the type, and a method on it. The domain is derived, not
// listed, for the siblings' reason: *the failure this exists to catch is a site added later.* E1's continuations
// are the first such sites, and they arrive covered if a continuation's fiber is made in its literal.
//
// NEUTERS, each run (2026-12-07, darwin/arm64) with a scratch non-test file in the package, the injection method
// grave #561 paid for, and each failing only this test:
//   - `var spare = fiber{}`: names the literal as made outside its owner;
//   - `func leak(s *stack) fiber { return s.fiber }`: names the result type and the `.fiber` read;
//   - `func grab() *fiber { return new(fiber) }`: names the result type and the `new`.
//
// And blinding the name match fails the floor at 0 literals.
func TestEveryFiberIsMadeInsideItsOwner(t *testing.T) {
	// Three sites: `runConst`, `invokeIndex` and `runEntry`. The start function's stack sets no operands, so its
	// fiber is the literal's zero value and no `fiber` literal is written. A floor, for the siblings' reason.
	const literalsWhenWritten = 3

	ents, err := os.ReadDir(".")
	if err != nil {
		t.Fatalf("reading internal/interp: %v", err)
	}
	fset := token.NewFileSet()
	var made, bad []string
	files, decls, moves := 0, 0, 0
	for _, ent := range ents {
		name := ent.Name()
		if ent.IsDir() || !strings.HasSuffix(name, ".go") || strings.HasSuffix(name, "_test.go") {
			continue
		}
		file, perr := parser.ParseFile(fset, name, nil, parser.SkipObjectResolution)
		if perr != nil {
			t.Fatalf("parsing %s: %v", name, perr)
		}
		files++
		var path []ast.Node
		ast.Inspect(file, func(n ast.Node) bool {
			if n == nil {
				path = path[:len(path)-1]
				return false
			}
			path = append(path, n)
			id, ok := n.(*ast.Ident)
			if !ok || id.Name != "fiber" {
				return true
			}
			site := fset.Position(id.Pos()).String()
			why, allowed := judgeFiberName(path)
			switch {
			case !allowed:
				bad = append(bad, site+": "+why)
			case why == "literal":
				made = append(made, site)
			case why == "declaration":
				decls++
			case why == "swap":
				moves++
			}
			return true
		})
	}
	sort.Strings(made)
	sort.Strings(bad)

	if files == 0 {
		t.Fatalf("parsed 0 non-test .go files in internal/interp, so every assertion below is vacuous: %d directory "+
			"entries were considered", len(ents))
	}
	if decls != 1 || moves == 0 || len(made) < literalsWhenWritten {
		t.Fatalf("found %d declaration(s) of fiber, %d use(s) in swapFiber and %d fiber literal(s) inside their "+
			"owners (%v), and there were 1, 3 and %d when this control was written. Below that, this parser has "+
			"stopped seeing the name, so the assertion below would pass by asking nothing", decls, moves, len(made),
			made, literalsWhenWritten)
	}
	if len(bad) != 0 {
		t.Errorf("a fiber is made, held or moved outside its owner and swapFiber:\n  %s\n"+
			"A fiber's slices are its storage, so a fiber copied while its source lives on gives two owners one "+
			"operand, label and record array (swapFiber). Make a fiber in its owner's literal and move one with "+
			"swapFiber. Fibers made inside their owners: %v", strings.Join(bad, "\n  "), made)
	}
}

// judgeFiberName says where an identifier `fiber` stands, with path the nodes from the file down to it, and
// whether `TestEveryFiberIsMadeInsideItsOwner` allows it there. An allowed place is "declaration", "field",
// "literal", "key" or "swap"; a refused one is described.
func judgeFiberName(path []ast.Node) (string, bool) {
	id := path[len(path)-1]
	up := func(k int) ast.Node {
		if len(path)-1-k < 0 {
			return nil
		}
		return path[len(path)-1-k]
	}
	var fn *ast.FuncDecl
	for _, n := range path {
		if d, ok := n.(*ast.FuncDecl); ok {
			fn = d
		}
	}
	inSwap := fn != nil && fn.Name.Name == "swapFiber" && fn.Recv != nil
	literalType := func(n ast.Node) string {
		if cl, ok := n.(*ast.CompositeLit); ok {
			if t, ok := cl.Type.(*ast.Ident); ok {
				return t.Name
			}
		}
		return ""
	}

	switch p := up(1).(type) {
	case *ast.TypeSpec:
		if p.Name == id {
			return "declaration", true
		}
	case *ast.SelectorExpr:
		if p.Sel == id {
			if inSwap {
				return "swap", true
			}
			return "a `.fiber` read or write outside swapFiber", false
		}
	case *ast.KeyValueExpr:
		if p.Key == id {
			if fiberOwners[literalType(up(2))] == "fiber" {
				return "key", true
			}
			return "a `fiber:` key outside an owner's literal", false
		}
	case *ast.CompositeLit:
		if p.Type == id {
			kv, ok := up(2).(*ast.KeyValueExpr)
			if ok && kv.Value == p {
				if key, ok := kv.Key.(*ast.Ident); ok && fiberOwners[literalType(up(3))] == key.Name {
					return "literal", true
				}
			}
			return "a fiber literal outside its owner's literal", false
		}
	case *ast.Field:
		if p.Type == id {
			if ts, ok := up(4).(*ast.TypeSpec); ok {
				if _, ok := up(3).(*ast.StructType); ok {
					want, owner := fiberOwners[ts.Name.Name]
					embedded := len(p.Names) == 0 && want == "fiber"
					named := len(p.Names) == 1 && p.Names[0].Name == want
					if owner && (embedded || named) {
						return "field", true
					}
				}
			}
			return "a field, parameter or result of type fiber", false
		}
	case *ast.StarExpr:
		if f, ok := up(2).(*ast.Field); ok && fn != nil {
			within := func(l *ast.FieldList) bool { return l != nil && f.Pos() >= l.Pos() && f.End() <= l.End() }
			if inSwap && within(fn.Type.Params) {
				return "swap", true
			}
			if within(fn.Recv) {
				return "a method on fiber", false
			}
		}
		return "a *fiber outside swapFiber's parameter", false
	case *ast.CallExpr:
		if c, ok := p.Fun.(*ast.Ident); ok && c.Name == "new" {
			return "a new(fiber)", false
		}
	}
	return fmt.Sprintf("the name fiber in a %T", up(1)), false
}
