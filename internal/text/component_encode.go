package text

import (
	"fmt"
	"strings"
)

// EncodeComponent reads one `(component …)` form and emits the component binary it denotes
// (ADR 0171).
//
// The return is bytes and an error, never a component value, for 0011's reason one level up: the
// component decoder stays the codebase's only route to a component, so these bytes are checked by
// being decoded. A nested `(core module …)` is encoded by EncodeModule, so core text has one reader.
//
// **The reader encodes what the text denotes, not what the engine serves.** A construct the decoder
// refuses is still encoded, from Binary.md at the component-model suite's pin; the decoder refuses
// it by name. The reader declines, by name, a construct it has not read yet
// (`component text: … is not read yet`) and a construct the pinned witness, wasm-tools 1.258.0,
// cannot encode (`… has no witness at wasm-tools 1.258.0`).
//
// # The desugaring is the witness's
//
// No reference text reader exists: `definitions.py` has no text format, and the Explainer's text
// grammar leaves the desugaring open. So the order this reader hoists in is the one the witness's
// images show, read from probes and held by `TestTheComponentEncoderEmitsTheComponentTheTextDenotes`:
//   - an inline export `(func (export "a") …)` is an export definition appended at the **end** of
//     its component, after every explicit field, in the order written;
//   - an inline alias `(core func $m "f")` is an alias definition placed immediately before the
//     definition that uses it, once per use (no sharing);
//   - an inline type (a compound value type, a function type, an instance or component type in an
//     import) is a type definition placed immediately before its user, its own inline types first;
//   - names resolve in order: a `$id` used before its definition is refused, as the witness refuses
//     it (`unknown func: failed to find name`).
func EncodeComponent(src []byte) ([]byte, error) {
	nodes, err := readSX(src)
	if err != nil {
		return nil, err
	}
	if len(nodes) != 1 || nodes[0].head() != "component" {
		return nil, fmt.Errorf("component text: want one (component …) form, have %d top-level nodes", len(nodes))
	}
	s := newScope(src, nil, scopeComponent)
	return s.componentForm(nodes[0])
}

// scopeKind is which of the three index-space scopes a scope is (Binary.md, alias notes: a
// `component` definition, a `component` type, an `instance` type).
type scopeKind int

const (
	scopeComponent scopeKind = iota
	scopeComponentType
	scopeInstanceType
)

// cspace is one index space: its length and the `$id`s defined in it.
type cspace struct {
	n   uint32
	ids map[string]uint32
}

// citem is one definition (component scope: one item of section sec) or one declarator (type
// scope: body already carries its declarator byte).
type citem struct {
	sec  byte
	body []byte
}

// cscope is one scope being encoded.
type cscope struct {
	src    []byte
	parent *cscope
	id     string
	kind   scopeKind
	spaces map[string]*cspace
	items  []citem
	// tail is a component's inline exports, emitted after every field (the witness's order).
	tail []tailExport
}

// tailExport is one inline export deferred to the end of its component.
type tailExport struct {
	name  sx
	sort  string
	index uint32
}

func newScope(src []byte, parent *cscope, kind scopeKind) *cscope {
	return &cscope{src: src, parent: parent, kind: kind, spaces: map[string]*cspace{}}
}

// Component section ids (Binary.md, `section`).
const (
	csecCoreModule   byte = 1
	csecCoreInstance byte = 2
	csecCoreType     byte = 3
	csecComponent    byte = 4
	csecInstance     byte = 5
	csecAlias        byte = 6
	csecType         byte = 7
	csecCanon        byte = 8
	csecStart        byte = 9
	csecImport       byte = 10
	csecExport       byte = 11
)

// errNotRead is the reader's frontier, declined by name.
func errNotRead(what string) error {
	return fmt.Errorf("component text: %s is not read yet", what)
}

// errNoWitness declines a construct the pinned witness cannot encode (ADR 0171).
func errNoWitness(what string) error {
	return fmt.Errorf("component text: %s has no witness at wasm-tools 1.258.0", what)
}

func (s *cscope) space(sort string) *cspace {
	sp := s.spaces[sort]
	if sp == nil {
		sp = &cspace{ids: map[string]uint32{}}
		s.spaces[sort] = sp
	}
	return sp
}

// define adds one index to sort's space, binding id when it is not "".
func (s *cscope) define(sort, id string) (uint32, error) {
	sp := s.space(sort)
	if id != "" {
		if _, dup := sp.ids[id]; dup {
			return 0, fmt.Errorf("component text: duplicate %s identifier %s", sort, id)
		}
		sp.ids[id] = sp.n
	}
	sp.n++
	return sp.n - 1, nil
}

// resolve reads an index written as a number or a `$id` in sort's space.
func (s *cscope) resolve(sort string, n sx) (uint32, error) {
	if n.isList() || n.isStr {
		return 0, fmt.Errorf("component text: expected a %s index", sort)
	}
	if n.isID() {
		if i, ok := s.space(sort).ids[n.atom]; ok {
			return i, nil
		}
		// A name an enclosing scope defines is an outer alias the witness inserts here, before its
		// user, and binds in this scope so a second use shares it.
		if outerAliasSort[sort] {
			ct := uint32(1)
			for sc := s.parent; sc != nil; sc = sc.parent {
				if idx, ok := sc.space(sort).ids[n.atom]; ok {
					w := &writer{}
					writeSort(w, sort)
					w.byte1(0x02)
					w.u32(ct)
					w.u32(idx)
					i, err := s.define(sort, n.atom)
					if err != nil {
						return 0, err
					}
					s.add(csecAlias, w.b)
					return i, nil
				}
				ct++
			}
		}
		return 0, fmt.Errorf("component text: unknown %s: failed to find name `%s`", sort, n.atom)
	}
	v, err := parseU32(n.atom)
	if err != nil {
		return 0, fmt.Errorf("component text: expected a %s index, have %q", sort, n.atom)
	}
	return v, nil
}

// lookup resolves an index in this scope alone, inserting nothing: an outer alias's target is
// read in its own scope, which this scope cannot add a definition to.
func (s *cscope) lookup(sort string, n sx) (uint32, error) {
	if n.isID() {
		if i, ok := s.space(sort).ids[n.atom]; ok {
			return i, nil
		}
		return 0, fmt.Errorf("component text: unknown %s: failed to find name `%s`", sort, n.atom)
	}
	return u32Atom(n)
}

// outerAliasSort is the sorts an outer alias may name (Binary.md, `outeraliassort`'s notes:
// `type`, `core type`, `core module` and `component`).
var outerAliasSort = map[string]bool{"type": true, "core type": true, "core module": true, "component": true}

// parseU32 reads a u32 in wat's number syntax (underscores, hex).
func parseU32(s string) (uint32, error) {
	v, ok := parseNat(s, 32)
	if !ok {
		return 0, fmt.Errorf("not a u32: %q", s)
	}
	return uint32(v), nil
}

// add emits one item of section sec (component scope) or one declarator (type scope, where sec
// selects the declarator byte).
func (s *cscope) add(sec byte, body []byte) {
	if s.kind == scopeComponent {
		s.items = append(s.items, citem{sec: sec, body: body})
		return
	}
	var d byte
	switch sec {
	case csecCoreType:
		d = 0x00
	case csecType:
		d = 0x01
	case csecAlias:
		d = 0x02
	case csecImport:
		d = 0x03
	case csecExport:
		d = 0x04
	default:
		panic(fmt.Sprintf("text: section %d has no declarator form", sec))
	}
	s.items = append(s.items, citem{body: append([]byte{d}, body...)})
}

// componentForm reads `(component $id? field*)` in s and returns the component's binary.
func (s *cscope) componentForm(n sx) ([]byte, error) {
	rest := n.list[1:]
	if len(rest) > 0 && rest[0].isID() {
		s.id = rest[0].atom
		rest = rest[1:]
	}
	if len(rest) > 0 && (rest[0].isKeyword("binary") || rest[0].isKeyword("quote")) {
		kw := rest[0].atom
		var b []byte
		for _, x := range rest[1:] {
			if !x.isStr {
				return nil, fmt.Errorf("component text: (component %s …) holds strings only", kw)
			}
			b = append(b, x.str...)
		}
		if kw == "quote" {
			return EncodeComponent([]byte("(component " + string(b) + ")"))
		}
		return b, nil
	}
	for _, f := range rest {
		if err := s.field(f); err != nil {
			return nil, err
		}
	}
	for _, t := range s.tail {
		w := &writer{}
		if err := s.exportName(w, t.name); err != nil {
			return nil, err
		}
		writeSortIdx(w, t.sort, t.index)
		w.byte1(0x00) // no ascribed type
		if _, err := s.define(t.sort, ""); err != nil {
			return nil, err
		}
		s.add(csecExport, w.b)
	}
	return s.assemble(), nil
}

// assemble writes the preamble and the items, merging consecutive items of one vector section
// into one section as the witness does. A core module, a component and a start are one per
// section.
func (s *cscope) assemble() []byte {
	w := &writer{b: []byte{0x00, 0x61, 0x73, 0x6d, 0x0d, 0x00, 0x01, 0x00}}
	for i := 0; i < len(s.items); {
		it := s.items[i]
		switch it.sec {
		case csecCoreModule, csecComponent, csecStart:
			w.byte1(it.sec)
			w.byteVec(it.body)
			i++
			continue
		}
		j := i
		for j < len(s.items) && s.items[j].sec == it.sec {
			j++
		}
		body := &writer{}
		body.u32(uint32(j - i))
		for _, x := range s.items[i:j] {
			body.bytes(x.body)
		}
		w.byte1(it.sec)
		w.byteVec(body.b)
		i = j
	}
	return w.b
}

// field reads one component field.
func (s *cscope) field(f sx) error {
	if !f.isList() {
		return fmt.Errorf("component text: unexpected %q in a component", f.atom)
	}
	switch f.head() {
	case "core":
		if len(f.list) < 2 {
			return fmt.Errorf("component text: (core) names no sort")
		}
		switch f.list[1].atom {
		case "module":
			return s.coreModule(f)
		case "instance":
			return s.coreInstance(f)
		case "type":
			return s.coreTypeDef(f)
		case "func", "table", "memory", "global", "tag":
			return s.coreItemDef(f)
		}
		return errNotRead("(core " + f.list[1].atom + " …)")
	case "component":
		return s.nestedComponent(f)
	case "instance":
		return s.instanceDef(f)
	case "alias":
		return s.aliasDef(f)
	case "type":
		return s.typeDef(f)
	case "canon":
		return s.canonDef(f)
	case "func":
		return s.funcDef(f)
	case "start":
		return s.startDef(f)
	case "import":
		return s.importDecl(f)
	case "export":
		return s.exportDef(f)
	case "value":
		return errNotRead("(value …)")
	}
	return errNotRead("(" + f.head() + " …) in a component")
}

// optID reads a leading `$id` from rest.
func optID(rest []sx) (string, []sx) {
	if len(rest) > 0 && rest[0].isID() {
		return rest[0].atom, rest[1:]
	}
	return "", rest
}

// inlineExports reads leading `(export "name")` forms, returning their name nodes.
func inlineExports(rest []sx) (names, after []sx) {
	for len(rest) > 0 && rest[0].head() == "export" && len(rest[0].list) == 2 && rest[0].list[1].isStr {
		names = append(names, rest[0].list[1])
		rest = rest[1:]
	}
	return names, rest
}

// inlineImport reads a leading `(import "name")`.
func inlineImport(rest []sx) (name sx, ok bool, after []sx) {
	if len(rest) > 0 && rest[0].head() == "import" && len(rest[0].list) == 2 && rest[0].list[1].isStr {
		return rest[0].list[1], true, rest[1:]
	}
	return sx{}, false, rest
}

// deferExports queues a component's inline exports of the item at index i of sort.
func (s *cscope) deferExports(names []sx, sort string, i uint32) error {
	if len(names) == 0 {
		return nil
	}
	if s.kind != scopeComponent {
		return fmt.Errorf("component text: an inline export outside a component")
	}
	for _, nm := range names {
		s.tail = append(s.tail, tailExport{name: nm, sort: sort, index: i})
	}
	return nil
}

// coreModule reads `(core module $id? …)`.
func (s *cscope) coreModule(f sx) error {
	id, rest := optID(f.list[2:])
	// The module's own text is `module`'s operands less the inline exports, which are the
	// component's: the source up to the first export and from the end of the last.
	nOps := len(rest)
	exports, rest := inlineExports(rest)
	modText := string(s.src[f.list[1].end:f.end])
	if len(exports) > 0 {
		first := f.list[len(f.list)-nOps]
		last := f.list[len(f.list)-len(rest)-1]
		modText = string(s.src[f.list[1].end:first.start]) + string(s.src[last.end:f.end])
	}
	var img []byte
	if len(rest) > 0 && (rest[0].isKeyword("binary") || rest[0].isKeyword("quote")) {
		var b []byte
		for _, x := range rest[1:] {
			if !x.isStr {
				return fmt.Errorf("component text: (core module %s …) holds strings only", rest[0].atom)
			}
			b = append(b, x.str...)
		}
		if rest[0].atom == "binary" {
			img = b
		} else {
			var err error
			if img, err = EncodeModule([]byte("(module " + string(b) + ")")); err != nil {
				return err
			}
		}
	} else {
		// The core module as written, with `core` and its inline exports dropped, so the core
		// encoder reads the module the text denotes.
		text := "(module" + modText
		var err error
		if img, err = EncodeModule([]byte(text)); err != nil {
			return fmt.Errorf("component text: core module: %w", err)
		}
	}
	if s.kind != scopeComponent {
		return fmt.Errorf("component text: a core module outside a component")
	}
	i, err := s.define("core module", id)
	if err != nil {
		return err
	}
	s.add(csecCoreModule, img)
	return s.deferExports(exports, "core module", i)
}

// nestedComponent reads `(component $id? …)` inside a component.
func (s *cscope) nestedComponent(f sx) error {
	if s.kind != scopeComponent {
		return fmt.Errorf("component text: a component definition outside a component")
	}
	id, rest := optID(f.list[1:])
	exports, _ := inlineExports(rest)
	if len(exports) > 0 {
		return errNotRead("an inline export of a nested component")
	}
	child := newScope(s.src, s, scopeComponent)
	img, err := child.componentForm(f)
	if err != nil {
		return err
	}
	if _, err := s.define("component", id); err != nil {
		return err
	}
	s.add(csecComponent, img)
	return nil
}

// Sort encodings (Binary.md, `core:sort` and `sort`).
var coreSortByte = map[string]byte{
	"func": 0x00, "table": 0x01, "memory": 0x02, "global": 0x03, "tag": 0x04,
	"type": 0x10, "module": 0x11, "instance": 0x12,
}

var sortByte = map[string]byte{
	"func": 0x01, "value": 0x02, "type": 0x03, "component": 0x04, "instance": 0x05,
}

// writeSort writes a sort named as a space key ("core func", "func", …).
func writeSort(w *writer, sort string) {
	if cs, ok := strings.CutPrefix(sort, "core "); ok {
		w.byte1(0x00)
		w.byte1(coreSortByte[cs])
		return
	}
	w.byte1(sortByte[sort])
}

// writeSortIdx writes a sortidx.
func writeSortIdx(w *writer, sort string, i uint32) {
	writeSort(w, sort)
	w.u32(i)
}

// sortOf reads the sort a form's head names, in a component context: `(func …)` is "func" and
// `(core func …)` is "core func". It returns the sort and the form's operands after the sort.
func sortOf(n sx) (string, []sx, bool) {
	if !n.isList() || len(n.list) == 0 {
		return "", nil, false
	}
	h := n.head()
	if h == "core" {
		if len(n.list) < 2 {
			return "", nil, false
		}
		cs := n.list[1].atom
		if _, ok := coreSortByte[cs]; !ok {
			return "", nil, false
		}
		return "core " + cs, n.list[2:], true
	}
	if _, ok := sortByte[h]; ok {
		return h, n.list[1:], true
	}
	return "", nil, false
}

// coreSortOf reads a core sort in a core context (a core instance's exports, a canon option):
// `(func …)` is "core func".
func coreSortOf(n sx) (string, []sx, bool) {
	if !n.isList() || len(n.list) == 0 {
		return "", nil, false
	}
	if _, ok := coreSortByte[n.head()]; ok {
		return "core " + n.head(), n.list[1:], true
	}
	return "", nil, false
}

// itemRef resolves a reference `(sort idx)` or an inline alias `(sort idx "name")`, whose
// operands are ops. An inline alias is an alias definition emitted here, before its user.
func (s *cscope) itemRef(sort string, ops []sx) (uint32, error) {
	if len(ops) == 0 {
		return 0, fmt.Errorf("component text: (%s) names no index", sort)
	}
	if len(ops) == 1 {
		return s.resolve(sort, ops[0])
	}
	// An inline alias: the first operand is an instance, each string after it an export name. A
	// core instance exports core functions, tables, memories, globals and tags; everything else,
	// a core module included, is a component instance's export.
	instSort := "instance"
	if coreInstanceExport[sort] {
		instSort = "core instance"
	}
	inst, err := s.resolve(instSort, ops[0])
	if err != nil {
		return 0, err
	}
	names := ops[1:]
	for k, nm := range names {
		if !nm.isStr {
			return 0, fmt.Errorf("component text: an inline alias names exports by string")
		}
		target := sort
		if k < len(names)-1 {
			target = instSort
		}
		idx, err := s.emitExportAlias(target, inst, string(nm.str))
		if err != nil {
			return 0, err
		}
		inst = idx
	}
	return inst, nil
}

// coreInstanceExport is the sorts a core instance exports (`core:sort`'s first five).
var coreInstanceExport = map[string]bool{
	"core func": true, "core table": true, "core memory": true, "core global": true, "core tag": true,
}

// emitExportAlias emits `(alias export inst name (sort))` or its core form, and returns the new
// index in sort's space.
func (s *cscope) emitExportAlias(sort string, inst uint32, name string) (uint32, error) {
	w := &writer{}
	writeSort(w, sort)
	if coreInstanceExport[sort] {
		w.byte1(0x01)
	} else {
		w.byte1(0x00)
	}
	w.u32(inst)
	w.name(name)
	i, err := s.define(sort, "")
	if err != nil {
		return 0, err
	}
	s.add(csecAlias, w.b)
	return i, nil
}

// aliasDef reads `(alias export $i "n" (sort $id?))`, `(alias core export $i "n" (core sort
// $id?))` or `(alias outer $c $t (sort $id?))`, and returns the new index.
func (s *cscope) aliasDef(f sx) error {
	ops := f.list[1:]
	if len(ops) == 0 {
		return fmt.Errorf("component text: (alias) is empty")
	}
	target := ops[len(ops)-1]
	sort, tops, ok := sortOf(target)
	if !ok {
		return fmt.Errorf("component text: an alias names no target sort")
	}
	id, _ := optID(tops)
	_, err := s.alias(ops[:len(ops)-1], sort, id)
	return err
}

// alias emits an alias of the given target sort, binding id; head is the alias's operands
// before the target (`export $i "n"`, `core export $i "n"`, `outer $c $t`).
func (s *cscope) alias(head []sx, sort, id string) (uint32, error) {
	w := &writer{}
	writeSort(w, sort)
	switch {
	case len(head) == 3 && head[0].isKeyword("export") && head[2].isStr:
		inst, err := s.resolve("instance", head[1])
		if err != nil {
			return 0, err
		}
		w.byte1(0x00)
		w.u32(inst)
		w.name(string(head[2].str))
	case len(head) == 4 && head[0].isKeyword("core") && head[1].isKeyword("export") && head[3].isStr:
		inst, err := s.resolve("core instance", head[2])
		if err != nil {
			return 0, err
		}
		w.byte1(0x01)
		w.u32(inst)
		w.name(string(head[3].str))
	case len(head) == 3 && head[0].isKeyword("outer"):
		// Numbers are encoded as written: a count past the outermost scope is a validation
		// error, which is the decoder's to report, not a reading error.
		var ct, idx uint32
		var err error
		if !head[1].isID() && !head[2].isID() {
			if ct, err = u32Atom(head[1]); err == nil {
				idx, err = u32Atom(head[2])
			}
		} else {
			var outer *cscope
			if ct, outer, err = s.outerScope(head[1]); err == nil {
				idx, err = outer.lookup(sort, head[2])
			}
		}
		if err != nil {
			return 0, err
		}
		w.byte1(0x02)
		w.u32(ct)
		w.u32(idx)
	default:
		return 0, errNotRead("this alias form")
	}
	i, err := s.define(sort, id)
	if err != nil {
		return 0, err
	}
	s.add(csecAlias, w.b)
	return i, nil
}

// outerScope resolves an outer alias's scope operand: a count of scopes out, or the `$id` of an
// enclosing scope.
func (s *cscope) outerScope(n sx) (uint32, *cscope, error) {
	if n.isID() {
		var ct uint32
		for sc := s; sc != nil; sc = sc.parent {
			if sc.id == n.atom {
				return ct, sc, nil
			}
			ct++
		}
		return 0, nil, fmt.Errorf("component text: outer scope %s is not an enclosing scope", n.atom)
	}
	ct, err := parseU32(n.atom)
	if err != nil {
		return 0, nil, fmt.Errorf("component text: an outer alias's scope is a count or an id")
	}
	sc := s
	for range ct {
		if sc.parent == nil {
			return 0, nil, fmt.Errorf("component text: outer alias count %d leaves the outermost scope", ct)
		}
		sc = sc.parent
	}
	return ct, sc, nil
}

// coreInstance reads `(core instance $id? (instantiate $m (with "n" (instance …))*))` or
// `(core instance $id? (export "n" (sort …))*)`.
func (s *cscope) coreInstance(f sx) error {
	id, rest := optID(f.list[2:])
	exports, rest := inlineExports(rest)
	if len(exports) > 0 {
		return errNotRead("an inline export of a core instance")
	}
	body, err := s.coreInstanceExpr(rest)
	if err != nil {
		return err
	}
	if _, err := s.define("core instance", id); err != nil {
		return err
	}
	s.add(csecCoreInstance, body)
	return nil
}

func (s *cscope) coreInstanceExpr(rest []sx) ([]byte, error) {
	w := &writer{}
	if len(rest) == 1 && rest[0].head() == "instantiate" {
		ops := rest[0].list[1:]
		if len(ops) == 0 {
			return nil, fmt.Errorf("component text: (instantiate) names no module")
		}
		m, err := s.refOrIndex("module", "core module", ops[0])
		if err != nil {
			return nil, err
		}
		type arg struct {
			name string
			inst uint32
		}
		var args []arg
		for _, a := range ops[1:] {
			if a.head() != "with" || len(a.list) != 3 || !a.list[1].isStr {
				return nil, errNotRead("this core instantiate argument")
			}
			ref := a.list[2]
			if ref.head() != "instance" {
				return nil, errNotRead("a core instantiate argument of another sort")
			}
			var inst uint32
			if len(ref.list) >= 2 && !ref.list[1].isList() {
				if inst, err = s.itemRef("core instance", ref.list[1:]); err != nil {
					return nil, err
				}
			} else {
				// An inline instance: a core instance definition of its exports, before its user.
				body, eerr := s.coreInstanceExpr(ref.list[1:])
				if eerr != nil {
					return nil, eerr
				}
				if inst, err = s.define("core instance", ""); err != nil {
					return nil, err
				}
				s.add(csecCoreInstance, body)
			}
			args = append(args, arg{string(a.list[1].str), inst})
		}
		w.byte1(0x00)
		w.u32(m)
		w.u32(uint32(len(args)))
		for _, a := range args {
			w.name(a.name)
			w.byte1(0x12)
			w.u32(a.inst)
		}
		return w.b, nil
	}
	type exp struct {
		name string
		sort string
		idx  uint32
	}
	var exps []exp
	for _, e := range rest {
		if e.head() != "export" || len(e.list) != 3 || !e.list[1].isStr {
			return nil, errNotRead("this core instance form")
		}
		sort, ops, ok := coreSortOf(e.list[2])
		if !ok {
			return nil, fmt.Errorf("component text: a core instance export names no core sort")
		}
		idx, err := s.itemRef(sort, ops)
		if err != nil {
			return nil, err
		}
		exps = append(exps, exp{string(e.list[1].str), sort, idx})
	}
	w.byte1(0x01)
	w.u32(uint32(len(exps)))
	for _, e := range exps {
		w.name(e.name)
		w.byte1(coreSortByte[strings.TrimPrefix(e.sort, "core ")])
		w.u32(e.idx)
	}
	return w.b, nil
}

// coreItemDef reads `(core func $id? (canon …))` or `(core <sort> $id? (alias core export $i "n"))`.
func (s *cscope) coreItemDef(f sx) error {
	sort := "core " + f.list[1].atom
	id, rest := optID(f.list[2:])
	exports, rest := inlineExports(rest)
	if len(exports) > 0 {
		return errNotRead("an inline export of a core definition")
	}
	if len(rest) != 1 {
		return errNotRead("this (" + sort + " …) form")
	}
	switch rest[0].head() {
	case "canon":
		if sort != "core func" {
			return fmt.Errorf("component text: a canon definition is a core func")
		}
		return s.canonCore(rest[0].list[1:], id)
	case "alias":
		_, err := s.alias(rest[0].list[1:], sort, id)
		return err
	}
	return errNotRead("this (" + sort + " …) form")
}

// instanceDef reads `(instance $id? (instantiate $c (with "n" sortref)*))`, `(instance $id?
// (export "n" sortref)*)` or `(instance $id? (alias …))`.
func (s *cscope) instanceDef(f sx) error {
	id, rest := optID(f.list[1:])
	exports, rest := inlineExports(rest)
	if imp, ok, r := inlineImport(rest); ok {
		return s.inlineImportDef(imp, "instance", id, exports, r)
	}
	if len(rest) == 1 && rest[0].head() == "alias" {
		i, err := s.alias(rest[0].list[1:], "instance", id)
		if err != nil {
			return err
		}
		return s.deferExports(exports, "instance", i)
	}
	body, err := s.instanceExpr(rest)
	if err != nil {
		return err
	}
	i, err := s.define("instance", id)
	if err != nil {
		return err
	}
	s.add(csecInstance, body)
	return s.deferExports(exports, "instance", i)
}

func (s *cscope) instanceExpr(rest []sx) ([]byte, error) {
	w := &writer{}
	if len(rest) == 1 && rest[0].head() == "instantiate" {
		ops := rest[0].list[1:]
		if len(ops) == 0 {
			return nil, fmt.Errorf("component text: (instantiate) names no component")
		}
		c, err := s.refOrIndex("component", "component", ops[0])
		if err != nil {
			return nil, err
		}
		type arg struct {
			name string
			sort string
			idx  uint32
		}
		var args []arg
		for _, a := range ops[1:] {
			if a.head() != "with" || len(a.list) != 3 || !a.list[1].isStr {
				return nil, errNotRead("this instantiate argument")
			}
			sort, sops, ok := sortOf(a.list[2])
			if !ok {
				return nil, fmt.Errorf("component text: an instantiate argument names no sort")
			}
			var idx uint32
			if sort == "instance" && len(sops) > 0 && sops[0].isList() {
				// An inline instance of exports, before its user.
				body, eerr := s.instanceExpr(sops)
				if eerr != nil {
					return nil, eerr
				}
				if idx, err = s.define("instance", ""); err != nil {
					return nil, err
				}
				s.add(csecInstance, body)
			} else if idx, err = s.itemRef(sort, sops); err != nil {
				return nil, err
			}
			args = append(args, arg{string(a.list[1].str), sort, idx})
		}
		w.byte1(0x00)
		w.u32(c)
		w.u32(uint32(len(args)))
		for _, a := range args {
			w.name(a.name)
			writeSortIdx(w, a.sort, a.idx)
		}
		return w.b, nil
	}
	// Each export is `(export "name" attribute* sortref)`; its bytes are written as it is read,
	// since an inline alias it needs lands in the enclosing scope, not in this vector.
	var exps [][]byte
	for _, e := range rest {
		if e.head() != "export" {
			return nil, errNotRead("this instance form")
		}
		ew := &writer{}
		ops, err := nameAttrs(ew, e.list[1:])
		if err != nil {
			return nil, err
		}
		if len(ops) != 1 {
			return nil, fmt.Errorf("component text: an instance export names one item")
		}
		sort, sops, ok := sortOf(ops[0])
		if !ok {
			return nil, fmt.Errorf("component text: an instance export names no sort")
		}
		idx, err := s.itemRef(sort, sops)
		if err != nil {
			return nil, err
		}
		writeSortIdx(ew, sort, idx)
		exps = append(exps, ew.b)
	}
	w.byte1(0x01)
	w.u32(uint32(len(exps)))
	for _, e := range exps {
		w.bytes(e)
	}
	return w.b, nil
}

// exportName writes a name as `nameattributes`, the plain 0x00 form.
func (s *cscope) exportName(w *writer, n sx) error {
	if !n.isStr {
		return fmt.Errorf("component text: a name is a string")
	}
	w.byte1(0x00)
	w.name(string(n.str))
	return nil
}

// startDef reads `(start $f (value $v)* (result (value $id?))*)`.
func (s *cscope) startDef(f sx) error {
	if len(f.list) < 2 {
		return fmt.Errorf("component text: (start) names no function")
	}
	fn, err := s.resolve("func", f.list[1])
	if err != nil {
		return err
	}
	var args []uint32
	var results []string
	for _, x := range f.list[2:] {
		switch x.head() {
		case "value":
			if len(x.list) != 2 {
				return fmt.Errorf("component text: (value) in a start names one value")
			}
			v, rerr := s.resolve("value", x.list[1])
			if rerr != nil {
				return rerr
			}
			args = append(args, v)
		case "result":
			if len(x.list) != 2 || x.list[1].head() != "value" {
				return fmt.Errorf("component text: a start's result is (result (value $id?))")
			}
			rid, _ := optID(x.list[1].list[1:])
			results = append(results, rid)
		default:
			return errNotRead("this start operand")
		}
	}
	w := &writer{}
	w.u32(fn)
	w.u32(uint32(len(args)))
	for _, a := range args {
		w.u32(a)
	}
	w.u32(uint32(len(results)))
	for _, r := range results {
		if _, err := s.define("value", r); err != nil {
			return err
		}
	}
	s.add(csecStart, w.b)
	return nil
}

// exportDef reads `(export $id? "name" sortref externtype?)`.
func (s *cscope) exportDef(f sx) error {
	if s.kind != scopeComponent {
		return s.exportDecl(f)
	}
	id, rest := optID(f.list[1:])
	w := &writer{}
	rest, err := nameAttrs(w, rest)
	if err != nil {
		return err
	}
	if len(rest) == 0 {
		return fmt.Errorf("component text: (export) wants a name and an item")
	}
	sort, ops, ok := sortOf(rest[0])
	if !ok {
		return fmt.Errorf("component text: an export names no sort")
	}
	idx, err := s.itemRef(sort, ops)
	if err != nil {
		return err
	}
	writeSortIdx(w, sort, idx)
	switch len(rest) {
	case 1:
		w.byte1(0x00)
	case 2:
		ext, err := s.externType(rest[1], false)
		if err != nil {
			return err
		}
		w.byte1(0x01)
		w.bytes(ext.bytes)
	default:
		return fmt.Errorf("component text: (export) has %d operands", len(rest)+1)
	}
	if _, err := s.define(sort, id); err != nil {
		return err
	}
	s.add(csecExport, w.b)
	return nil
}

// attributeHead reports whether h is a name attribute's head (Binary.md `attribute`).
func attributeHead(h string) bool {
	return h == "implements" || h == "version-suffix" || h == "external-id"
}

// nameAttrs writes a name and the attributes after it as `nameattributes`: 0x00 for a bare name,
// 0x02 with a vector of attributes otherwise. It returns the operands after the attributes.
// `version-suffix` has no witness at the pinned tool (ADR 0171).
func nameAttrs(w *writer, ops []sx) ([]sx, error) {
	if len(ops) == 0 || !ops[0].isStr {
		return nil, fmt.Errorf("component text: a name is a string")
	}
	name := ops[0].str
	ops = ops[1:]
	var attrs []sx
	for len(ops) > 0 && ops[0].isList() && attributeHead(ops[0].head()) {
		attrs = append(attrs, ops[0])
		ops = ops[1:]
	}
	if len(attrs) == 0 {
		w.byte1(0x00)
		w.name(string(name))
		return ops, nil
	}
	w.byte1(0x02)
	w.name(string(name))
	w.u32(uint32(len(attrs)))
	for _, a := range attrs {
		if len(a.list) != 2 || !a.list[1].isStr {
			return nil, fmt.Errorf("component text: (%s) holds one string", a.head())
		}
		switch a.head() {
		case "implements":
			w.byte1(0x00)
		case "external-id":
			w.byte1(0x02)
		default:
			return nil, errNoWitness("(" + a.head() + " …)")
		}
		w.name(string(a.list[1].str))
	}
	return ops, nil
}

// u32Atom reads an atom as a u32.
func u32Atom(n sx) (uint32, error) {
	if n.isList() || n.isStr {
		return 0, fmt.Errorf("component text: expected a number")
	}
	return parseU32(n.atom)
}
