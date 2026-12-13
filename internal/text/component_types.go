package text

import (
	"fmt"
)

// primValType is Binary.md's `primvaltype`, keyed by its text keyword.
var primValType = map[string]byte{
	"bool": 0x7f, "s8": 0x7e, "u8": 0x7d, "s16": 0x7c, "u16": 0x7b, "s32": 0x7a, "u32": 0x79,
	"s64": 0x78, "u64": 0x77, "f32": 0x76, "f64": 0x75, "char": 0x74, "string": 0x73,
	"error-context": 0x64,
}

// typeDef reads `(type $id? (export "n")* deftype)` in a component or a type scope.
func (s *cscope) typeDef(f sx) error {
	id, rest := optID(f.list[1:])
	exports, rest := inlineExports(rest)
	if len(rest) != 1 {
		return fmt.Errorf("component text: (type) holds one type")
	}
	body, err := s.defType(rest[0], id)
	if err != nil {
		return err
	}
	i, err := s.define("type", id)
	if err != nil {
		return err
	}
	s.add(csecType, body)
	return s.deferExports(exports, "type", i)
}

// defType encodes a `deftype`. scopeID names a component or instance type's scope for an outer
// alias inside it.
func (s *cscope) defType(n sx, scopeID string) ([]byte, error) {
	if !n.isList() {
		if b, ok := primValType[n.atom]; ok {
			return []byte{b}, nil
		}
		return nil, fmt.Errorf("component text: %q is not a type", n.atom)
	}
	switch n.head() {
	case "func":
		return s.funcType(n.list[1:])
	case "component":
		return s.typeScope(n.list[1:], scopeComponentType, scopeID)
	case "instance":
		return s.typeScope(n.list[1:], scopeInstanceType, scopeID)
	case "resource":
		return s.resourceType(n.list[1:])
	}
	return s.defValType(n)
}

// defValType encodes a compound `defvaltype`.
func (s *cscope) defValType(n sx) ([]byte, error) {
	w := &writer{}
	ops := n.list[1:]
	switch n.head() {
	case "record":
		w.byte1(0x72)
		w.u32(uint32(len(ops)))
		for _, fl := range ops {
			if fl.head() != "field" || len(fl.list) != 3 || !fl.list[1].isStr {
				return nil, fmt.Errorf("component text: a record holds (field \"label\" type)")
			}
			w.name(string(fl.list[1].str))
			if err := s.valType(w, fl.list[2]); err != nil {
				return nil, err
			}
		}
	case "variant":
		w.byte1(0x71)
		w.u32(uint32(len(ops)))
		for _, c := range ops {
			if c.head() != "case" {
				return nil, fmt.Errorf("component text: a variant holds (case …)")
			}
			_, cops := optID(c.list[1:])
			if len(cops) == 0 || !cops[0].isStr {
				return nil, fmt.Errorf("component text: a case has a label")
			}
			w.name(string(cops[0].str))
			cops = cops[1:]
			if len(cops) > 0 && cops[0].head() != "refines" {
				w.byte1(0x01)
				if err := s.valType(w, cops[0]); err != nil {
					return nil, err
				}
				cops = cops[1:]
			} else {
				w.byte1(0x00)
			}
			if len(cops) > 0 {
				return nil, errNotRead("a case's refines clause")
			}
			w.byte1(0x00)
		}
	case "list":
		switch len(ops) {
		case 1:
			w.byte1(0x70)
			if err := s.valType(w, ops[0]); err != nil {
				return nil, err
			}
		case 2:
			w.byte1(0x67)
			if err := s.valType(w, ops[0]); err != nil {
				return nil, err
			}
			k, err := u32Atom(ops[1])
			if err != nil {
				return nil, err
			}
			w.u32(k)
		default:
			return nil, fmt.Errorf("component text: (list) holds a type and an optional length")
		}
	case "tuple":
		w.byte1(0x6f)
		w.u32(uint32(len(ops)))
		for _, t := range ops {
			if err := s.valType(w, t); err != nil {
				return nil, err
			}
		}
	case "flags", "enum":
		if n.head() == "flags" {
			w.byte1(0x6e)
		} else {
			w.byte1(0x6d)
		}
		w.u32(uint32(len(ops)))
		for _, l := range ops {
			if !l.isStr {
				return nil, fmt.Errorf("component text: (%s) holds labels", n.head())
			}
			w.name(string(l.str))
		}
	case "option":
		if len(ops) != 1 {
			return nil, fmt.Errorf("component text: (option) holds one type")
		}
		w.byte1(0x6b)
		if err := s.valType(w, ops[0]); err != nil {
			return nil, err
		}
	case "result":
		w.byte1(0x6a)
		var ok, errT *sx
		for k := range ops {
			if ops[k].head() == "error" {
				if len(ops[k].list) != 2 {
					return nil, fmt.Errorf("component text: (error) holds one type")
				}
				errT = &ops[k].list[1]
				continue
			}
			if ok != nil || errT != nil {
				return nil, fmt.Errorf("component text: (result t? (error u)?)")
			}
			ok = &ops[k]
		}
		for _, t := range []*sx{ok, errT} {
			if t == nil {
				w.byte1(0x00)
				continue
			}
			w.byte1(0x01)
			if err := s.valType(w, *t); err != nil {
				return nil, err
			}
		}
	case "own", "borrow":
		if len(ops) != 1 {
			return nil, fmt.Errorf("component text: (%s) names one resource", n.head())
		}
		if n.head() == "own" {
			w.byte1(0x69)
		} else {
			w.byte1(0x68)
		}
		i, err := s.resolve("type", ops[0])
		if err != nil {
			return nil, err
		}
		w.u32(i)
	case "stream", "future":
		if n.head() == "stream" {
			w.byte1(0x66)
		} else {
			w.byte1(0x65)
		}
		switch len(ops) {
		case 0:
			w.byte1(0x00)
		case 1:
			w.byte1(0x01)
			if err := s.valType(w, ops[0]); err != nil {
				return nil, err
			}
		default:
			return nil, fmt.Errorf("component text: (%s) holds at most one type", n.head())
		}
	case "map":
		if len(ops) != 2 {
			return nil, fmt.Errorf("component text: (map) holds a key and a value type")
		}
		w.byte1(0x63)
		for _, t := range ops {
			if err := s.valType(w, t); err != nil {
				return nil, err
			}
		}
	default:
		return nil, errNotRead("the type (" + n.head() + " …)")
	}
	return w.b, nil
}

// valType writes a `valtype`: a primitive, an index (a non-negative SLEB128, Binary.md's note on
// type opcodes), or an inline compound type defined before its user.
func (s *cscope) valType(w *writer, n sx) error {
	if !n.isList() {
		if b, ok := primValType[n.atom]; ok {
			w.byte1(b)
			return nil
		}
		i, err := s.resolve("type", n)
		if err != nil {
			return err
		}
		w.sleb(int64(i))
		return nil
	}
	if n.head() == "type" && len(n.list) == 2 {
		i, err := s.resolve("type", n.list[1])
		if err != nil {
			return err
		}
		w.sleb(int64(i))
		return nil
	}
	body, err := s.defValType(n)
	if err != nil {
		return err
	}
	i, err := s.define("type", "")
	if err != nil {
		return err
	}
	s.add(csecType, body)
	w.sleb(int64(i))
	return nil
}

// funcType encodes `(func async? (param "l" t)* (result t)?)`'s operands.
func (s *cscope) funcType(ops []sx) ([]byte, error) {
	w := &writer{}
	tag := byte(0x40)
	if len(ops) > 0 && ops[0].isKeyword("async") {
		tag = 0x43
		ops = ops[1:]
	}
	var params []sx
	var result *sx
	for k := range ops {
		switch ops[k].head() {
		case "param":
			if result != nil {
				return nil, fmt.Errorf("component text: a param after the result")
			}
			if len(ops[k].list) != 3 || !ops[k].list[1].isStr {
				return nil, fmt.Errorf("component text: a param is (param \"label\" type)")
			}
			params = append(params, ops[k])
		case "result":
			if result != nil || len(ops[k].list) != 2 {
				return nil, fmt.Errorf("component text: a function has at most one unnamed result")
			}
			result = &ops[k].list[1]
		default:
			return nil, fmt.Errorf("component text: unexpected (%s) in a function type", ops[k].head())
		}
	}
	// Operand types first, in order, so their inline definitions precede this one.
	body := &writer{}
	body.u32(uint32(len(params)))
	for _, p := range params {
		body.name(string(p.list[1].str))
		if err := s.valType(body, p.list[2]); err != nil {
			return nil, err
		}
	}
	if result == nil {
		body.byte1(0x01)
		body.byte1(0x00)
	} else {
		body.byte1(0x00)
		if err := s.valType(body, *result); err != nil {
			return nil, err
		}
	}
	w.byte1(tag)
	w.bytes(body.b)
	return w.b, nil
}

// typeScope encodes a component type (0x41) or an instance type (0x42) from its declarators.
func (s *cscope) typeScope(decls []sx, kind scopeKind, id string) ([]byte, error) {
	child := newScope(s.src, s, kind)
	child.id = id
	for _, d := range decls {
		if err := child.decl(d); err != nil {
			return nil, err
		}
	}
	w := &writer{}
	if kind == scopeComponentType {
		w.byte1(0x41)
	} else {
		w.byte1(0x42)
	}
	w.u32(uint32(len(child.items)))
	for _, it := range child.items {
		w.bytes(it.body)
	}
	return w.b, nil
}

// decl reads one declarator of a component or instance type.
func (s *cscope) decl(d sx) error {
	switch d.head() {
	case "core":
		if len(d.list) > 1 && d.list[1].isKeyword("type") {
			return s.coreTypeDef(d)
		}
	case "type":
		return s.typeDef(d)
	case "alias":
		return s.aliasDef(d)
	case "import":
		if s.kind == scopeComponentType {
			return s.importDecl(d)
		}
		return fmt.Errorf("component text: an import in an instance type")
	case "export":
		return s.exportDecl(d)
	}
	return errNotRead("the declarator (" + d.head() + " …)")
}

// resourceType encodes `(resource (rep i32) (dtor …)?)`.
func (s *cscope) resourceType(ops []sx) ([]byte, error) {
	w := &writer{b: []byte{0x3f}}
	if len(ops) == 0 || ops[0].head() != "rep" || len(ops[0].list) != 2 {
		return nil, fmt.Errorf("component text: a resource has (rep i32)")
	}
	switch ops[0].list[1].atom {
	case "i32":
		w.byte1(0x7f)
	case "i64":
		w.byte1(0x7e)
	default:
		return nil, fmt.Errorf("component text: a resource's rep is a core value type")
	}
	ops = ops[1:]
	if len(ops) == 0 {
		w.byte1(0x00)
		return w.b, nil
	}
	if ops[0].head() != "dtor" || len(ops[0].list) != 2 || len(ops) != 1 {
		return nil, errNotRead("this resource form")
	}
	ref := ops[0].list[1]
	var f uint32
	var err error
	switch {
	case !ref.isList():
		f, err = s.resolve("core func", ref)
	default:
		sort, rops, ok := sortOf(ref)
		if !ok {
			sort, rops, ok = coreSortOf(ref)
		}
		if !ok || sort != "core func" {
			return nil, fmt.Errorf("component text: a dtor names a core func")
		}
		f, err = s.itemRef(sort, rops)
	}
	if err != nil {
		return nil, err
	}
	w.byte1(0x01)
	w.u32(f)
	return w.b, nil
}

// extern is an `externtype` read from text, with the sort and the id it binds.
type extern struct {
	sort  string
	id    string
	bytes []byte
}

// externType reads an `externdesc`. bind says whether a `$id` in it names the item (an import or
// an export declarator), as against an ascribed export type, where it is not read.
func (s *cscope) externType(n sx, bind bool) (extern, error) {
	sort, ops, ok := sortOf(n)
	if !ok {
		return extern{}, fmt.Errorf("component text: an extern type names no sort")
	}
	id, ops := optID(ops)
	if !bind && id != "" {
		return extern{}, fmt.Errorf("component text: an ascribed type binds no name")
	}
	w := &writer{}
	typeUse := func(kind string, def func() ([]byte, error)) error {
		if len(ops) == 1 && ops[0].head() == "type" && len(ops[0].list) == 2 {
			sp := "type"
			if kind == "core" {
				sp = "core type"
			}
			i, err := s.resolve(sp, ops[0].list[1])
			if err != nil {
				return err
			}
			w.u32(i)
			return nil
		}
		body, err := def()
		if err != nil {
			return err
		}
		var i uint32
		if kind == "core" {
			if i, err = s.define("core type", ""); err != nil {
				return err
			}
			s.add(csecCoreType, body)
		} else {
			if i, err = s.define("type", ""); err != nil {
				return err
			}
			s.add(csecType, body)
		}
		w.u32(i)
		return nil
	}
	var err error
	switch sort {
	case "core module":
		w.byte1(0x00)
		w.byte1(0x11)
		err = typeUse("core", func() ([]byte, error) { return s.moduleType(ops) })
	case "func":
		w.byte1(0x01)
		err = typeUse("", func() ([]byte, error) { return s.funcType(ops) })
	case "component":
		w.byte1(0x04)
		err = typeUse("", func() ([]byte, error) { return s.typeScope(ops, scopeComponentType, "") })
	case "instance":
		w.byte1(0x05)
		err = typeUse("", func() ([]byte, error) { return s.typeScope(ops, scopeInstanceType, "") })
	case "type":
		w.byte1(0x03)
		switch {
		case len(ops) == 1 && ops[0].head() == "eq" && len(ops[0].list) == 2:
			var i uint32
			if i, err = s.resolve("type", ops[0].list[1]); err == nil {
				w.byte1(0x00)
				w.u32(i)
			}
		case len(ops) == 1 && ops[0].head() == "sub" && len(ops[0].list) == 2 && ops[0].list[1].isKeyword("resource"):
			w.byte1(0x01)
		default:
			err = fmt.Errorf("component text: a type import is (type (eq i)) or (type (sub resource))")
		}
	case "value":
		w.byte1(0x02)
		switch {
		case len(ops) == 1 && ops[0].head() == "eq" && len(ops[0].list) == 2:
			var i uint32
			if i, err = s.resolve("value", ops[0].list[1]); err == nil {
				w.byte1(0x00)
				w.u32(i)
			}
		case len(ops) == 1:
			w.byte1(0x01)
			err = s.valType(w, ops[0])
		default:
			err = fmt.Errorf("component text: a value import names one type")
		}
	default:
		err = fmt.Errorf("component text: %s is not an extern type's sort", sort)
	}
	if err != nil {
		return extern{}, err
	}
	return extern{sort: sort, id: id, bytes: w.b}, nil
}

// importDecl reads `(import "name" externdesc)` in a component or a component type.
func (s *cscope) importDecl(f sx) error {
	return s.namedDecl(f.list[1:], csecImport)
}

// exportDecl reads `(export "name" externdesc)` in a component or instance type.
func (s *cscope) exportDecl(f sx) error {
	_, rest := optID(f.list[1:])
	return s.namedDecl(rest, csecExport)
}

// namedDecl reads `"name" <attribute>* externdesc` and emits it as an import or an export
// declarator.
func (s *cscope) namedDecl(ops []sx, sec byte) error {
	w := &writer{}
	rest, err := nameAttrs(w, ops)
	if err != nil {
		return err
	}
	if len(rest) != 1 {
		return fmt.Errorf("component text: a declarator wants a name and a type")
	}
	ext, err := s.externType(rest[0], true)
	if err != nil {
		return err
	}
	w.bytes(ext.bytes)
	if _, err := s.define(ext.sort, ext.id); err != nil {
		return err
	}
	s.add(sec, w.b)
	return nil
}

// inlineImportDef reads `(func $id? (export "n")* (import "name") <type>)`'s sugar for an import.
func (s *cscope) inlineImportDef(name sx, sort, id string, exports, rest []sx) error {
	if s.kind != scopeComponent {
		return fmt.Errorf("component text: an inline import outside a component")
	}
	desc := sx{list: append([]sx{{atom: sort}}, rest...)}
	ext, err := s.externType(desc, true)
	if err != nil {
		return err
	}
	w := &writer{}
	if nerr := s.exportName(w, name); nerr != nil {
		return nerr
	}
	w.bytes(ext.bytes)
	i, err := s.define(sort, id)
	if err != nil {
		return err
	}
	s.add(csecImport, w.b)
	return s.deferExports(exports, sort, i)
}
