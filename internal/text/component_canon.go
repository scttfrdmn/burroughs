package text

import (
	"fmt"
	"strconv"
	"strings"
)

// funcDef reads a component function definition:
//   - `(func $id? (export "n")* <typeuse> (canon lift (core func …) <canonopt>*))`;
//   - `(func $id? (export "n")* (alias export $i "n"))`;
//   - `(func $id? (export "n")* (import "n") <typeuse>)`.
func (s *cscope) funcDef(f sx) error {
	id, rest := optID(f.list[1:])
	exports, rest := inlineExports(rest)
	if imp, ok, r := inlineImport(rest); ok {
		return s.inlineImportDef(imp, "func", id, exports, r)
	}
	if len(rest) == 0 {
		return fmt.Errorf("component text: (func) has no body")
	}
	last := rest[len(rest)-1]
	switch last.head() {
	case "alias":
		if len(rest) != 1 {
			return fmt.Errorf("component text: an alias function has no type")
		}
		i, err := s.alias(last.list[1:], "func", id)
		if err != nil {
			return err
		}
		return s.deferExports(exports, "func", i)
	case "canon":
		if len(last.list) < 2 || !last.list[1].isKeyword("lift") {
			return fmt.Errorf("component text: a component function's canon is lift")
		}
		// The type first, then the canon's operands: the witness's order.
		t, err := s.typeUse(rest[:len(rest)-1])
		if err != nil {
			return err
		}
		body, err := s.canonLift(last.list[2:], t)
		if err != nil {
			return err
		}
		i, err := s.define("func", id)
		if err != nil {
			return err
		}
		s.add(csecCanon, body)
		return s.deferExports(exports, "func", i)
	}
	return errNotRead("this (func …) form")
}

// typeUse reads a function's type: `(type $t)`, or an inline function type defined before its
// user.
func (s *cscope) typeUse(ops []sx) (uint32, error) {
	if len(ops) == 1 && ops[0].head() == "type" && len(ops[0].list) == 2 {
		return s.resolve("type", ops[0].list[1])
	}
	body, err := s.funcType(ops)
	if err != nil {
		return 0, err
	}
	i, err := s.define("type", "")
	if err != nil {
		return 0, err
	}
	s.add(csecType, body)
	return i, nil
}

// canonDef reads a standalone `(canon …)` definition, whose last operand binds the result.
func (s *cscope) canonDef(f sx) error {
	if len(f.list) < 2 {
		return fmt.Errorf("component text: (canon) is empty")
	}
	if f.list[1].isKeyword("lift") {
		ops := f.list[2:]
		if len(ops) == 0 || ops[len(ops)-1].head() != "func" {
			return fmt.Errorf("component text: a canon lift ends in (func $id? <typeuse>)")
		}
		fn := ops[len(ops)-1]
		id, tops := optID(fn.list[1:])
		t, err := s.typeUse(tops)
		if err != nil {
			return err
		}
		body, err := s.canonLift(ops[:len(ops)-1], t)
		if err != nil {
			return err
		}
		if _, err := s.define("func", id); err != nil {
			return err
		}
		s.add(csecCanon, body)
		return nil
	}
	return s.canonCore(f.list[1:], "")
}

// canonLift encodes `lift`'s operands, `(core func …) <canonopt>*`, for the function type t.
func (s *cscope) canonLift(ops []sx, t uint32) ([]byte, error) {
	if len(ops) == 0 {
		return nil, fmt.Errorf("component text: canon lift names no core function")
	}
	fn, err := s.coreFuncRef(ops[0])
	if err != nil {
		return nil, err
	}
	opts, err := s.canonOpts(ops[1:])
	if err != nil {
		return nil, err
	}
	w := &writer{b: []byte{0x00, 0x00}}
	w.u32(fn)
	w.bytes(opts)
	w.u32(t)
	return w.b, nil
}

// coreFuncRef reads `(core func …)`, `(func …)` in a core position, or a bare index.
func (s *cscope) coreFuncRef(n sx) (uint32, error) {
	return s.coreRef("core func", n)
}

// coreRef reads a reference to a core item of sort: `(core <sort> …)`, `(<sort> …)`, or a bare
// index or `$id`.
func (s *cscope) coreRef(sort string, n sx) (uint32, error) {
	if !n.isList() {
		return s.resolve(sort, n)
	}
	got, ops, ok := sortOf(n)
	if !ok || got != sort {
		got, ops, ok = coreSortOf(n)
	}
	if !ok || got != sort {
		return 0, fmt.Errorf("component text: expected a %s reference", sort)
	}
	return s.itemRef(sort, ops)
}

// canonOptByte is the atom options' encodings (Binary.md, `canonopt`).
var canonOptByte = map[string]byte{
	"string-encoding=utf8": 0x00, "string-encoding=utf16": 0x01, "string-encoding=latin1+utf16": 0x02,
	"async": 0x06,
}

// canonOpts encodes `<canonopt>*` as a vector, emitting each option's inline aliases in order.
func (s *cscope) canonOpts(ops []sx) ([]byte, error) {
	body := &writer{}
	n := 0
	for _, o := range ops {
		if !o.isList() {
			b, ok := canonOptByte[o.atom]
			if !ok {
				return nil, fmt.Errorf("component text: %q is not a canon option", o.atom)
			}
			body.byte1(b)
			n++
			continue
		}
		if len(o.list) < 2 {
			return nil, fmt.Errorf("component text: (%s) names nothing", o.head())
		}
		var tag byte
		var i uint32
		var err error
		switch o.head() {
		case "memory":
			tag = 0x03
			i, err = s.memoryOpt(o)
		case "realloc", "post-return", "callback":
			tag = map[string]byte{"realloc": 0x04, "post-return": 0x05, "callback": 0x07}[o.head()]
			if len(o.list) != 2 {
				return nil, fmt.Errorf("component text: (%s) names one core function", o.head())
			}
			i, err = s.coreFuncRef(o.list[1])
		default:
			return nil, fmt.Errorf("component text: (%s) is not a canon option", o.head())
		}
		if err != nil {
			return nil, err
		}
		body.byte1(tag)
		body.u32(i)
		n++
	}
	w := &writer{}
	w.u32(uint32(n))
	w.bytes(body.b)
	return w.b, nil
}

// memoryOpt reads `(memory $m "name")`, `(memory $mem)` or `(memory (core memory …))`.
func (s *cscope) memoryOpt(o sx) (uint32, error) {
	ops := o.list[1:]
	if len(ops) == 1 && ops[0].isList() {
		return s.coreRef("core memory", ops[0])
	}
	return s.itemRef("core memory", ops)
}

// canonCore reads a canon definition whose result is a core function: `lower` and the builtins.
// ops are the canon's operands after `canon`; id is the core function's `$id` when the
// definition was written `(core func $id (canon …))`.
func (s *cscope) canonCore(ops []sx, id string) error {
	if len(ops) == 0 || ops[0].isList() {
		return fmt.Errorf("component text: (canon) names no operation")
	}
	op := ops[0].atom
	ops = ops[1:]
	// A standalone definition binds its result in a trailing `(core func $id?)`.
	if len(ops) > 0 {
		if last := ops[len(ops)-1]; last.head() == "core" && len(last.list) >= 2 && last.list[1].isKeyword("func") &&
			(len(last.list) == 2 || (len(last.list) == 3 && last.list[2].isID())) {
			if id != "" {
				return fmt.Errorf("component text: a core func definition binds its id once")
			}
			if len(last.list) == 3 {
				id = last.list[2].atom
			}
			ops = ops[:len(ops)-1]
		}
	}
	w := &writer{}
	if err := s.canonOp(w, op, ops); err != nil {
		return err
	}
	if _, err := s.define("core func", id); err != nil {
		return err
	}
	s.add(csecCanon, w.b)
	return nil
}

// canonTypeOp is the builtins whose one immediate is a type index, with their opcode.
var canonTypeOp = map[string]byte{
	"resource.new": 0x02, "resource.drop": 0x03, "resource.rep": 0x04,
	"stream.new": 0x0e, "stream.drop-readable": 0x13, "stream.drop-writable": 0x14,
	"future.new": 0x15, "future.drop-readable": 0x1a, "future.drop-writable": 0x1b,
}

// canonBareOp is the builtins with no immediate.
var canonBareOp = map[string]byte{
	"backpressure.inc": 0x24, "backpressure.dec": 0x25, "task.cancel": 0x05, "subtask.drop": 0x0d,
	"error-context.drop": 0x1e, "waitable-set.new": 0x1f, "waitable-set.drop": 0x22,
	"waitable.join": 0x23, "thread.index": 0x26, "thread.resume-later": 0x28,
}

// canonZeroOp is the builtins written with no immediate and encoded with a trailing 0x00
// (Binary.md: `thread.yield` is `0x0c 0x00`).
var canonZeroOp = map[string]byte{
	"thread.suspend": 0x29, "thread.yield": 0x0c, "thread.suspend-then-resume": 0x2a,
	"thread.yield-then-resume": 0x2b, "thread.suspend-then-promote": 0x2c, "thread.yield-then-promote": 0x2d,
}

// canonTypeOptsOp is the builtins with a type index and options.
var canonTypeOptsOp = map[string]byte{
	"stream.read": 0x0f, "stream.write": 0x10, "future.read": 0x16, "future.write": 0x17,
}

// canonTypeAsyncOp is the builtins with a type index and an optional `async`.
var canonTypeAsyncOp = map[string]byte{
	"stream.cancel-read": 0x11, "stream.cancel-write": 0x12,
	"future.cancel-read": 0x18, "future.cancel-write": 0x19,
}

// canonOp encodes one canon operation and its operands.
func (s *cscope) canonOp(w *writer, op string, ops []sx) error {
	if b, ok := canonBareOp[op]; ok {
		if len(ops) != 0 {
			return fmt.Errorf("component text: canon %s takes no operands", op)
		}
		w.byte1(b)
		return nil
	}
	if b, ok := canonZeroOp[op]; ok {
		if len(ops) != 0 {
			return fmt.Errorf("component text: canon %s takes no operands", op)
		}
		w.byte1(b)
		w.byte1(0x00)
		return nil
	}
	if b, ok := canonTypeOp[op]; ok {
		if len(ops) != 1 {
			return fmt.Errorf("component text: canon %s names one type", op)
		}
		t, err := s.typeRef(ops[0])
		if err != nil {
			return err
		}
		w.byte1(b)
		w.u32(t)
		return nil
	}
	if b, ok := canonTypeOptsOp[op]; ok {
		if len(ops) == 0 {
			return fmt.Errorf("component text: canon %s names a type", op)
		}
		t, err := s.typeRef(ops[0])
		if err != nil {
			return err
		}
		opts, err := s.canonOpts(ops[1:])
		if err != nil {
			return err
		}
		w.byte1(b)
		w.u32(t)
		w.bytes(opts)
		return nil
	}
	if b, ok := canonTypeAsyncOp[op]; ok {
		if len(ops) == 0 || len(ops) > 2 {
			return fmt.Errorf("component text: canon %s names a type and an optional async", op)
		}
		t, err := s.typeRef(ops[0])
		if err != nil {
			return err
		}
		w.byte1(b)
		w.u32(t)
		return asyncFlag(w, op, ops[1:])
	}
	switch op {
	case "lower":
		if len(ops) == 0 {
			return fmt.Errorf("component text: canon lower names no function")
		}
		sort, fops, ok := sortOf(ops[0])
		if !ok || sort != "func" {
			return fmt.Errorf("component text: canon lower names a (func …)")
		}
		fn, err := s.itemRef("func", fops)
		if err != nil {
			return err
		}
		opts, err := s.canonOpts(ops[1:])
		if err != nil {
			return err
		}
		w.byte1(0x01)
		w.byte1(0x00)
		w.u32(fn)
		w.bytes(opts)
		return nil
	case "task.return":
		w.byte1(0x09)
		if len(ops) > 0 && ops[0].head() == "result" {
			if len(ops[0].list) != 2 {
				return fmt.Errorf("component text: task.return has one unnamed result")
			}
			body := &writer{b: []byte{0x00}}
			if err := s.valType(body, ops[0].list[1]); err != nil {
				return err
			}
			w.bytes(body.b)
			ops = ops[1:]
		} else {
			w.byte1(0x01)
			w.byte1(0x00)
		}
		opts, err := s.canonOpts(ops)
		if err != nil {
			return err
		}
		w.bytes(opts)
		return nil
	case "context.get", "context.set":
		if len(ops) != 2 || ops[0].atom != "i32" {
			return fmt.Errorf("component text: canon %s is <core:valtype> <u32>", op)
		}
		k, err := u32Atom(ops[1])
		if err != nil {
			return err
		}
		if op == "context.get" {
			w.byte1(0x0a)
		} else {
			w.byte1(0x0b)
		}
		w.byte1(0x7f)
		w.u32(k)
		return nil
	case "subtask.cancel":
		w.byte1(0x06)
		return asyncFlag(w, op, ops)
	case "error-context.new", "error-context.debug-message":
		opts, err := s.canonOpts(ops)
		if err != nil {
			return err
		}
		if op == "error-context.new" {
			w.byte1(0x1c)
		} else {
			w.byte1(0x1d)
		}
		w.bytes(opts)
		return nil
	case "waitable-set.wait", "waitable-set.poll":
		if len(ops) != 1 || ops[0].head() != "memory" {
			return fmt.Errorf("component text: canon %s names a (memory …)", op)
		}
		m, err := s.memoryOpt(ops[0])
		if err != nil {
			return err
		}
		if op == "waitable-set.wait" {
			w.byte1(0x20)
		} else {
			w.byte1(0x21)
		}
		w.byte1(0x00)
		w.u32(m)
		return nil
	case "thread.new-indirect":
		if len(ops) != 2 {
			return fmt.Errorf("component text: canon thread.new-indirect names a core type and a table")
		}
		ft, err := s.coreRef("core type", ops[0])
		if err != nil {
			return err
		}
		tb, err := s.coreRef("core table", ops[1])
		if err != nil {
			return err
		}
		w.byte1(0x27)
		w.u32(ft)
		w.u32(tb)
		return nil
	case "stream.forward", "future.forward":
		return errNoWitness("canon " + op)
	case "thread.spawn-ref", "thread.spawn-indirect", "thread.available-parallelism":
		return errNotRead("canon " + op)
	}
	return fmt.Errorf("component text: canon %s is not an operation", op)
}

// asyncFlag writes `async?` as 0x00 or 0x01.
func asyncFlag(w *writer, op string, ops []sx) error {
	switch {
	case len(ops) == 0:
		w.byte1(0x00)
	case len(ops) == 1 && ops[0].isKeyword("async"):
		w.byte1(0x01)
	default:
		return fmt.Errorf("component text: canon %s takes an optional async", op)
	}
	return nil
}

// typeRef reads a type index written bare or as `(type $t)`.
func (s *cscope) typeRef(n sx) (uint32, error) {
	return s.refOrIndex("type", "type", n)
}

// refOrIndex reads an index written bare, or as `(kw …)`: `(kw $t)`, or an inline alias
// `(kw $i "name")`, resolved in sort's space.
func (s *cscope) refOrIndex(kw, sort string, n sx) (uint32, error) {
	if n.head() == kw && len(n.list) >= 2 {
		return s.itemRef(sort, n.list[1:])
	}
	return s.resolve(sort, n)
}

// coreTypeDef reads `(core type $id? <core deftype>)` in a component or a component type.
func (s *cscope) coreTypeDef(f sx) error {
	id, rest := optID(f.list[2:])
	if len(rest) != 1 || !rest[0].isList() {
		return fmt.Errorf("component text: (core type) holds one type")
	}
	var body []byte
	var err error
	if rest[0].head() == "module" {
		body, err = s.moduleType(rest[0].list[1:])
	} else {
		body, err = s.coreRecType(rest[0], true)
	}
	if err != nil {
		return err
	}
	if _, err := s.define("core type", id); err != nil {
		return err
	}
	s.add(csecCoreType, body)
	return nil
}

// coreRecType encodes a core type definition through the core encoder, as the one entry of a
// one-type module's type section. At component level a non-final `sub` is prefixed 0x00
// (Binary.md's note on the `0x50` ambiguity); inside a module type it is not.
func (s *cscope) coreRecType(def sx, componentLevel bool) ([]byte, error) {
	img, err := EncodeModule([]byte("(module (type " + string(s.src[def.start:def.end]) + "))"))
	if err != nil {
		return nil, fmt.Errorf("component text: core type: %w", err)
	}
	entry, err := soleEntry(img, 1)
	if err != nil {
		return nil, err
	}
	if componentLevel && len(entry) > 0 && entry[0] == 0x50 {
		entry = append([]byte{0x00}, entry...)
	}
	return entry, nil
}

// soleEntry returns the bytes after the count of a one-module image's section id, which must hold
// exactly one entry and be the image's only non-custom section other than ones the caller drops.
func soleEntry(img []byte, id byte) ([]byte, error) {
	r := img[8:]
	for len(r) > 0 {
		sid := r[0]
		size, n := uleb32(r[1:])
		if n == 0 || 1+n+int(size) > len(r) {
			return nil, fmt.Errorf("component text: the core encoder emitted a malformed section")
		}
		body := r[1+n : 1+n+int(size)]
		r = r[1+n+int(size):]
		if sid != id {
			continue
		}
		count, m := uleb32(body)
		if m == 0 || count != 1 {
			return nil, fmt.Errorf("component text: expected one entry in section %d, have %d", id, count)
		}
		return body[m:], nil
	}
	return nil, fmt.Errorf("component text: the core encoder emitted no section %d", id)
}

// uleb32 reads an unsigned LEB128 u32 from b, returning it and its width (0 if malformed).
func uleb32(b []byte) (v uint32, width int) {
	for i := 0; i < len(b) && i < 5; i++ {
		v |= uint32(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

// moduleType encodes `(module <moduledecl>*)`'s declarators (0x50 vec(moduledecl)). The module
// type is a scope of its own, with its own core type space.
func (s *cscope) moduleType(decls []sx) ([]byte, error) {
	types := &cspace{ids: map[string]uint32{}}
	var items [][]byte
	defType := func(id string) error {
		if id != "" {
			if _, dup := types.ids[id]; dup {
				return fmt.Errorf("component text: duplicate core type identifier %s", id)
			}
			types.ids[id] = types.n
		}
		types.n++
		return nil
	}
	resolveType := func(n sx) (uint32, error) {
		if n.isID() {
			i, ok := types.ids[n.atom]
			if !ok {
				return 0, fmt.Errorf("component text: unknown type: failed to find name `%s`", n.atom)
			}
			return i, nil
		}
		return u32Atom(n)
	}
	// desc encodes a core import or export description, hoisting an inline signature.
	desc := func(d sx) ([]byte, error) {
		switch d.head() {
		case "func", "tag":
			_, ops := optID(d.list[1:])
			var t uint32
			var err error
			if len(ops) == 1 && ops[0].head() == "type" && len(ops[0].list) == 2 {
				t, err = resolveType(ops[0].list[1])
			} else {
				sig := sx{list: append([]sx{{atom: "func"}}, ops...), start: d.start, end: d.end}
				var entry []byte
				entry, err = s.coreSig(d, sig)
				if err == nil {
					t = types.n
					items = append(items, append([]byte{0x01}, entry...))
					err = defType("")
				}
			}
			if err != nil {
				return nil, err
			}
			w := &writer{}
			if d.head() == "func" {
				w.byte1(0x00)
			} else {
				w.byte1(0x04)
				w.byte1(0x00)
			}
			w.u32(t)
			return w.b, nil
		case "memory", "table", "global":
			img, err := EncodeModule([]byte(`(module (import "" "" ` + string(s.src[d.start:d.end]) + "))"))
			if err != nil {
				return nil, fmt.Errorf("component text: module type: %w", err)
			}
			entry, err := soleEntry(img, 2)
			if err != nil {
				return nil, err
			}
			// Two empty names, then the description.
			if len(entry) < 2 || entry[0] != 0 || entry[1] != 0 {
				return nil, fmt.Errorf("component text: module type: an unexpected import encoding")
			}
			return entry[2:], nil
		}
		return nil, fmt.Errorf("component text: (%s) is not a core extern type", d.head())
	}
	for _, d := range decls {
		switch d.head() {
		case "type":
			id, rest := optID(d.list[1:])
			if len(rest) != 1 {
				return nil, fmt.Errorf("component text: (type) holds one type")
			}
			entry, err := s.coreRecType(rest[0], false)
			if err != nil {
				return nil, err
			}
			items = append(items, append([]byte{0x01}, entry...))
			if err := defType(id); err != nil {
				return nil, err
			}
		case "import":
			if len(d.list) != 4 || !d.list[1].isStr || !d.list[2].isStr {
				return nil, fmt.Errorf("component text: a module type's import is (import \"m\" \"n\" desc)")
			}
			b, err := desc(d.list[3])
			if err != nil {
				return nil, err
			}
			w := &writer{b: []byte{0x00}}
			w.name(string(d.list[1].str))
			w.name(string(d.list[2].str))
			w.bytes(b)
			items = append(items, w.b)
		case "export":
			if len(d.list) != 3 || !d.list[1].isStr {
				return nil, fmt.Errorf("component text: a module type's export is (export \"n\" desc)")
			}
			b, err := desc(d.list[2])
			if err != nil {
				return nil, err
			}
			w := &writer{b: []byte{0x03}}
			w.name(string(d.list[1].str))
			w.bytes(b)
			items = append(items, w.b)
		case "alias":
			// (alias outer $c $t (type $id?)): the module type is scope 0, its component scope 1.
			ops := d.list[1:]
			if len(ops) != 4 || !ops[0].isKeyword("outer") || ops[3].head() != "type" {
				return nil, errNotRead("this alias in a module type")
			}
			var ct uint32
			var outer *cscope
			if ops[1].isID() {
				c, sc, err := s.outerScope(ops[1])
				if err != nil {
					return nil, err
				}
				ct, outer = c+1, sc
			} else {
				c, err := u32Atom(ops[1])
				if err != nil {
					return nil, err
				}
				if c == 0 {
					return nil, errNotRead("an outer alias of a module type's own scope")
				}
				_, sc, err := s.outerScope(sx{atom: strconv.FormatUint(uint64(c-1), 10)})
				if err != nil {
					return nil, err
				}
				ct, outer = c, sc
			}
			idx, err := outer.lookup("core type", ops[2])
			if err != nil {
				return nil, err
			}
			w := &writer{b: []byte{0x02, 0x10, 0x01}}
			w.u32(ct)
			w.u32(idx)
			items = append(items, w.b)
			id, _ := optID(ops[3].list[1:])
			if err := defType(id); err != nil {
				return nil, err
			}
		default:
			return nil, errNotRead("the module declarator (" + d.head() + " …)")
		}
	}
	w := &writer{b: []byte{0x50}}
	w.u32(uint32(len(items)))
	for _, it := range items {
		w.bytes(it)
	}
	return w.b, nil
}

// coreSig encodes an inline core signature, `(func (param …) (result …))` written in an import or
// export description d, through the core encoder.
func (s *cscope) coreSig(d, sig sx) ([]byte, error) {
	_, ops := optID(d.list[1:])
	var b strings.Builder
	b.WriteString("(module (type (func")
	for _, o := range ops {
		b.WriteByte(' ')
		b.Write(s.src[o.start:o.end])
	}
	b.WriteString(")))")
	_ = sig
	img, err := EncodeModule([]byte(b.String()))
	if err != nil {
		return nil, fmt.Errorf("component text: module type: %w", err)
	}
	return soleEntry(img, 1)
}
