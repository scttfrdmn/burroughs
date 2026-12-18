// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"

	bin "github.com/scttfrdmn/burroughs/internal/binary"
)

// ErrComponentInvalid is what every component validation rejection wraps (ADR 0177 choice 3): a component the
// specification rejects, whose bytes are well-formed. The root package's three load doors map it to the public
// ErrInvalid, as they map ErrCanonOptionInvalid and ErrCoreModuleInvalid. A malformed binary does not wear it: a byte
// the grammar does not admit keeps its plain decode error, as the suite's assert_malformed rows have it.
var ErrComponentInvalid = errors.New("component: invalid")

// invalidf is a validation rejection: the rule broken, worded as the reference words it where the suite states it
// (ADR 0177 choice 5), wrapped with ErrComponentInvalid.
func invalidf(format string, args ...any) error {
	return fmt.Errorf("%w: %s", ErrComponentInvalid, fmt.Sprintf(format, args...))
}

// The rules below are checked while reading (ADR 0177 choice 2): a name's grammar, a label set's uniqueness, a core
// module's import names. The authority is the pinned specification at fcdecfa3: Text.md's § Import and Export
// Definitions (the `externname` grammar, and its Kebab Case, Name Annotations, Semver and Name Uniqueness
// subsections), and Binary.md's import and export validation bullets.

// isLabel reports whether s is a `label`: a first fragment that starts with a letter, then `-`-separated fragments,
// each all lowercase (a word) or all uppercase (an acronym), digits allowed in either (Text.md § Kebab Case).
func isLabel(s string) bool { return kebab(s, true) }

// isWords reports whether s is `words`, the grammar of an interface name's namespace and package: a label with no
// acronym, so lowercase letters and digits only.
func isWords(s string) bool { return kebab(s, false) }

func kebab(s string, acronyms bool) bool {
	if s == "" {
		return false
	}
	for i, frag := range strings.Split(s, "-") {
		if frag == "" {
			return false
		}
		if first := frag[0]; i == 0 && (first < 'a' || first > 'z') && (!acronyms || first < 'A' || first > 'Z') {
			return false
		}
		var lower, upper bool
		for j := range len(frag) {
			switch ch := frag[j]; {
			case 'a' <= ch && ch <= 'z':
				lower = true
			case 'A' <= ch && ch <= 'Z':
				upper = true
			case '0' <= ch && ch <= '9':
			default:
				return false
			}
		}
		if lower && upper || upper && !acronyms {
			return false
		}
	}
	return true
}

// notKebab is the reason a piece of a name is not a label, in the reference's words.
func notKebab(piece string) string { return fmt.Sprintf("`%s` is not in kebab case", piece) }

// checkExternName judges one import or export name against the `externname` grammar: an `interfacename` when it
// contains a `:`, and otherwise a `plainname`. `what` is "import" or "export", the scope the name is in.
//
// NEUTER, run: return nil here, and the lane's binary rows 1468 and 1482, extern-names rows 26 to 56, and
// version-suffix rows 61 and 64 fail, with 23 of kebab.wast's rows (a file nyi.txt names). annotated-names' grammar
// rows (17, 56 to 72, 104 to 120) stay rejected, by checkAnnotatedNames, which judges the same names' functions.
func checkExternName(what, name string) error {
	reason, err := externNameReason(name)
	if err != nil || reason == "" {
		return err
	}
	return invalidf("%s name `%s` is not a valid extern name: %s", what, name, reason)
}

// externNameReason is why name is not an `externname`, or "" when it is one. Its error is a decline: a 📡 getter or
// setter name, which this engine does not model the rules of.
func externNameReason(name string) (string, error) {
	if strings.Contains(name, ":") {
		return interfaceNameReason(name), nil
	}
	return plainNameReason(name)
}

// interfaceNameReason judges `namespace words projection interfaceversion?`, with `namespace` being `words ':'` and
// `projection` being `'/' label`. The 🪺 nested namespaces and projections are not in the grammar this engine
// admits, so a second `:` or `/` is refused as the reference refuses it.
func interfaceNameReason(name string) string {
	ns, rest, _ := strings.Cut(name, ":")
	if !isWords(ns) {
		return notKebab(ns)
	}
	end := strings.IndexAny(rest, "/:@")
	pkg := rest
	if end >= 0 {
		pkg = rest[:end]
	}
	if !isWords(pkg) {
		return notKebab(pkg)
	}
	if end < 0 || rest[end] != '/' {
		return "expected `/` after package name"
	}
	rest = rest[end+1:]
	end = strings.IndexAny(rest, "/@")
	iface := rest
	if end >= 0 {
		iface = rest[:end]
	}
	if !isLabel(iface) {
		return notKebab(iface)
	}
	if end < 0 {
		return ""
	}
	if rest[end] == '/' {
		return fmt.Sprintf("trailing characters found: `%s`", rest[end:])
	}
	// No attributes are admitted (reader.name declines 0x02), so the 🔗 canonversion, which needs a version-suffix
	// attribute beside it, is never complete here: the version must be a valid semver on its own.
	version := rest[end+1:]
	if why := semverReason(version); why != "" {
		return fmt.Sprintf("version `%s` is not valid: %s", version, why)
	}
	return ""
}

// plainNameReason judges a `plainname`: a label, `[constructor]label`, or `[method]label.label` and
// `[static]label.label`. The 📡 `[get]` and `[set]` forms are declined by name: their validation rules (Binary.md's
// 📡 bullets) are not modeled, and admitting the names without them would accept what those rules refuse.
func plainNameReason(name string) (string, error) {
	switch {
	case strings.HasPrefix(name, "[get]") || strings.HasPrefix(name, "[set]") ||
		strings.HasPrefix(name, "[method][get]") || strings.HasPrefix(name, "[method][set]") ||
		strings.HasPrefix(name, "[static][get]") || strings.HasPrefix(name, "[static][set]"):
		return "", fmt.Errorf("%w: the 📡 getter or setter name %q is not modeled", ErrUnsupportedForm, name)
	case strings.HasPrefix(name, "[constructor]"):
		if l := strings.TrimPrefix(name, "[constructor]"); !isLabel(l) {
			return notKebab(l), nil
		}
		return "", nil
	case strings.HasPrefix(name, "[method]") || strings.HasPrefix(name, "[static]"):
		res, fn, ok := strings.Cut(name[len("[method]"):], ".")
		if !ok {
			return "failed to find `.` character", nil
		}
		if !isLabel(res) {
			return notKebab(res), nil
		}
		if !isLabel(fn) {
			return notKebab(fn), nil
		}
		return "", nil
	}
	if !isLabel(name) {
		return notKebab(name), nil
	}
	return "", nil
}

// semverReason is why v is not a valid semver (Semantic Versioning 2.0.0, which Text.md § Semver names), or "" when
// it is one. The reasons are worded as the Rust `semver` crate words them, since the suite's expected messages are
// that crate's (extern-names.wast's "unexpected character 'x'" and "empty identifier segment").
func semverReason(v string) string {
	if v == "" {
		return "empty string, expected a semver version"
	}
	rest := v
	for i, pos := range []string{"major version number", "minor version number", "patch version number"} {
		n := 0
		for n < len(rest) && '0' <= rest[n] && rest[n] <= '9' {
			if n == 1 && rest[0] == '0' {
				return "invalid leading zero in " + pos
			}
			n++
		}
		if n == 0 {
			if rest == "" {
				return "unexpected end of input while parsing " + pos
			}
			return fmt.Sprintf("unexpected character %s while parsing %s", firstRune(rest), pos)
		}
		if _, err := strconv.ParseUint(rest[:n], 10, 64); err != nil {
			return fmt.Sprintf("value of %s exceeds u64::MAX", pos)
		}
		rest = rest[n:]
		if i == 2 {
			break
		}
		if rest == "" {
			return "unexpected end of input while parsing " + pos
		}
		if rest[0] != '.' {
			return fmt.Sprintf("unexpected character %s after %s", firstRune(rest), pos)
		}
		rest = rest[1:]
	}
	last := "patch version number"
	if strings.HasPrefix(rest, "-") {
		last = "pre-release identifier"
		var why string
		if rest, why = semverIdents(rest[1:], last, true); why != "" {
			return why
		}
	}
	if strings.HasPrefix(rest, "+") {
		last = "build metadata"
		var why string
		if rest, why = semverIdents(rest[1:], last, false); why != "" {
			return why
		}
	}
	if rest != "" {
		return fmt.Sprintf("unexpected character %s after %s", firstRune(rest), last)
	}
	return ""
}

// semverIdents reads a pre-release or build identifier, dot-separated segments of `[0-9A-Za-z-]`, and returns what
// follows it. A pre-release segment that is numeric has no leading zero; a build segment may.
func semverIdents(s, pos string, pre bool) (rest, why string) {
	for {
		n := 0
		numeric := true
		for n < len(s) {
			ch := s[n]
			if '0' <= ch && ch <= '9' {
				n++
				continue
			}
			if 'a' <= ch && ch <= 'z' || 'A' <= ch && ch <= 'Z' || ch == '-' {
				numeric = false
				n++
				continue
			}
			break
		}
		if n == 0 {
			return "", "empty identifier segment in " + pos
		}
		if pre && numeric && n > 1 && s[0] == '0' {
			return "", "invalid leading zero in " + pos
		}
		s = s[n:]
		if !strings.HasPrefix(s, ".") {
			return s, ""
		}
		s = s[1:]
	}
}

// firstRune is the first character of s, quoted as the reference quotes one: 'x'.
func firstRune(s string) string {
	r, _ := utf8.DecodeRuneInString(s)
	return fmt.Sprintf("%q", r)
}

// strongName is a name's canonical form (Text.md § Name Uniqueness): hyphens removed and lowercased; a resource name
// equal to its function name replacing the whole name; and every `[...]` annotation stripped but `[constructor]`
// and `[set]`. Two names are strongly-unique when their canonical forms differ. A label has no annotation, so its
// canonical form is the first step alone.
func strongName(name string) string {
	s := strings.ToLower(strings.ReplaceAll(name, "-", ""))
	var kept strings.Builder
	annotated := false
	for strings.HasPrefix(s, "[") {
		end := strings.IndexByte(s, ']')
		if end < 0 {
			break
		}
		if a := s[:end+1]; a == "[constructor]" || a == "[set]" {
			kept.WriteString(a)
		}
		annotated = true
		s = s[end+1:]
	}
	if res, fn, ok := strings.Cut(s, "."); annotated && ok && res == fn {
		return res
	}
	return kept.String() + s
}

// nameScope is one scope's names by canonical form, for the strong-uniqueness rule (Binary.md: *"The `externname`s
// of all imports in a given component or component-type must be [strongly-unique]"*, and the same of all exports
// in a component, instance, component type or instance type).
type nameScope map[string]string

// add judges name's grammar and its uniqueness in the scope, and records it. `what` is "import" or "export".
//
// NEUTER, run: skip the conflict check, and the lane's annotated-names rows 193 and 198 and extern-names row 18
// fail, with 8 of kebab.wast's rows, and instantiation row 521 reads as a decline the map does not hold, the walk's
// refusal of an instance's inline export of a component (#1669), which the load no longer reaches.
func (s nameScope) add(what, name string) error {
	if err := checkExternName(what, name); err != nil {
		return err
	}
	k := strongName(name)
	if prev, dup := s[k]; dup {
		return invalidf("%s name `%s` conflicts with previous name `%s`", what, name, prev)
	}
	s[k] = name
	return nil
}

// importScope and exportScope are the scopes the component's imports and exports read so far are in, so a second
// import or export section is judged against the first.
func (c *Component) importScope() nameScope {
	s := make(nameScope, len(c.Imports))
	for _, imp := range c.Imports {
		s[strongName(imp.Name)] = imp.Name
	}
	return s
}

func (c *Component) exportScope() nameScope {
	s := make(nameScope, len(c.Exports))
	for _, e := range c.Exports {
		s[strongName(e.Name)] = e.Name
	}
	return s
}

// labelRole names the label set a checkLabels call judges, in the words the reference's messages use.
type labelRole struct{ item, prev string }

var (
	roleField = labelRole{"record field", "field"}
	roleCase  = labelRole{"variant case", "case"}
	roleFlag  = labelRole{"flag", "flag"}
	roleTag   = labelRole{"enum tag", "tag"}
	roleParam = labelRole{"function parameter", "parameter"}
)

// checkLabels judges one label set: each label non-empty and in kebab case, and the set strongly-unique (Binary.md:
// *"All parameter labels, result labels, record field labels, variant case labels, union case labels, flag labels,
// enum case labels … must be [strongly-unique] in their containing scope"*; Text.md § Kebab Case for the grammar).
//
// NEUTER, run: return nil here, and the lane's defined-types rows 31 to 79 return to fail.
func checkLabels(role labelRole, labels []string) error {
	seen := make(map[string]string, len(labels))
	for _, l := range labels {
		if l == "" {
			return invalidf("%s name cannot be empty", role.item)
		}
		if !isLabel(l) {
			return invalidf("%s name `%s` is not in kebab case", role.item, l)
		}
		k := strongName(l)
		if prev, dup := seen[k]; dup {
			return invalidf("%s name `%s` conflicts with previous %s name `%s`", role.item, l, role.prev, prev)
		}
		seen[k] = l
	}
	return nil
}

func paramLabels(ps []NamedVal) []string {
	out := make([]string, len(ps))
	for i, p := range ps {
		out[i] = p.Name
	}
	return out
}

func caseLabels(cs []VarCase) []string {
	out := make([]string, len(cs))
	for i, c := range cs {
		out[i] = c.Name
	}
	return out
}

// checkCoreImportNames refuses a core module of a component that imports one two-level name twice. Core wasm admits
// that; a component does not, since its two-level names mangle to one single-level name (the suite's
// core-modules.wast: *"duplicate two-level core import names are forbidden (in both concrete modules and module
// types) since they mangle to the same single-level name"*). Module types are not decoded (coretype.go), so this
// judges concrete modules.
//
// NEUTER, run: return nil here, and the lane's core-modules rows 86 and 94 return to fail.
func checkCoreImportNames(m *bin.Module) error {
	seen := make(map[[2]string]bool, len(m.Imports))
	for _, imp := range m.Imports {
		k := [2]string{imp.Module, imp.Name}
		if seen[k] {
			return invalidf("duplicate import name `%s:%s`", imp.Module, imp.Name)
		}
		seen[k] = true
	}
	return nil
}

// The pass (ADR 0177 choice 1) applies the rules that span definitions, once every definition is in.

// validate runs the spanning rules over the decoded form, in stream order. outers are the enclosing components'
// index-space sizes at this component's position, innermost last (loadNested).
func (c *Component) validate(outers []enclosing) error {
	if err := c.checkOuterAliases(outers); err != nil {
		return err
	}
	if err := c.checkCoreExportAliases(); err != nil {
		return err
	}
	if err := c.checkExportAliases(); err != nil {
		return err
	}
	if err := c.checkResourceDefs(); err != nil {
		return err
	}
	if err := c.checkInstantiations(); err != nil {
		return err
	}
	if err := c.checkVisibility(outers); err != nil {
		return err
	}
	if err := c.checkCanons(); err != nil {
		return err
	}
	return c.checkAnnotatedNames()
}

// checkOuterAliases judges every outer alias's count and index (Binary.md's alias; outer-alias.wast's "acyclicity
// and index bounds"): a count of 0 names this component's own space, which the index must be within at the alias's
// position, and a count of n names the nth enclosing component, which must exist, and within whose space at this
// component's position the index must be. A top-level component has no enclosing one, so any count but 0 is invalid.
//
// NEUTER, run: return nil here, and the lane's outer-alias rows 203 to 257 and binary rows 483 and 495 fail.
func (c *Component) checkOuterAliases(outers []enclosing) error {
	var count spaceCounts
	for _, d := range c.Defs {
		if d.Section == SectionAlias && d.Item < len(c.Aliases) && c.Aliases[d.Item].Kind == AliasOuter {
			a := c.Aliases[d.Item]
			s := a.space()
			switch {
			case a.Count == 0:
				if a.Index >= count[s] {
					return invalidf("index out of bounds: outer alias 0 %d, of %s, where %d are defined", a.Index,
						spaceName(s), count[s])
				}
			case int(a.Count) > len(outers):
				return invalidf("invalid outer alias count of %d: %d enclosing component(s)", a.Count, len(outers))
			default:
				o := outers[len(outers)-int(a.Count)]
				if n := o.counts[s]; a.Index >= n {
					return invalidf("index out of bounds: outer alias %d %d, of %s, where %d are defined", a.Count,
						a.Index, spaceName(s), n)
				}
				// **Only a resource-free type crosses a component boundary** (Explainer.md's outer aliases, at
				// fcdecfa3: a resource type is generative, so an alias of one, or of a type that refers to one, from
				// inside a component definition is invalid; outer-alias.wast's "transitively refers to resources").
				// ADR 0177's V4.
				//
				// NEUTER, run: drop this check, and the lane's outer-alias rows 39 to 62 and 82 to 90 fail.
				if s == SpaceType && o.c != nil && o.c.typeRefersToResources(a.Index, 0) {
					return invalidf("type index %d, aliased from %d component(s) out, transitively refers to resources",
						a.Index, a.Count)
				}
			}
		}
		count[d.Space]++
	}
	// **An outer type alias inside a type definition that reaches past this component** is judged by the same two
	// rules, against the enclosing component it names (#1667): the reader holds only this component's scopes, so it
	// records the alias rather than resolving it (judgeOuterTypeAlias).
	//
	// NEUTER, run: skip this loop, and the lane's outer-alias row 69 fails.
	for _, e := range c.typeEscapes {
		if int(e.count) > len(outers) {
			return invalidf("invalid outer alias count of %d: %d enclosing component(s)", e.count, len(outers))
		}
		o := outers[len(outers)-int(e.count)]
		if n := o.counts[SpaceType]; e.index >= n {
			return invalidf("index out of bounds: outer alias %d %d, of %s, where %d are defined", e.count, e.index,
				spaceName(SpaceType), n)
		}
		if o.c != nil && o.c.typeRefersToResources(e.index, 0) {
			return invalidf("type index %d, aliased from %d component(s) out, transitively refers to resources", e.index,
				e.count)
		}
	}
	return nil
}

// isDecline reports whether a load error is a decline, a form this engine declines by name, rather than a
// rejection. A nested component's decline stays deferred to the walk (ADR 0177 choice 4).
func isDecline(err error) bool {
	for _, s := range []error{
		ErrUnsupportedForm, ErrCoreModuleDeclined, bin.ErrFeatureDisabled,
		ErrAsyncGated, ErrCMThreadsGated, ErrCMThreadsNeedsAsync, ErrAsyncNotImplemented,
	} {
		if errors.Is(err, s) {
			return true
		}
	}
	return false
}

// checkNested fails the load when a nested component's load failed for any reason but a decline (ADR 0177 choice 4):
// a nested component's invalidity is its parent's, whether or not the parent instantiates it. It runs after
// loadNested, so each nested component is loaded once.
//
// NEUTER, run: return nil here, and TestANestedComponentsInvalidityIsItsParents' parent loads. The lane's board does
// not move: no row V1 repairs needs it, and the rows that will (an instantiation's arguments, V3) are V3's.
func (c *Component) checkNested() error {
	for i, f := range c.nestedForms {
		if f.err != nil && !isDecline(f.err) {
			return fmt.Errorf("component: nested component %d: %w", i, f.err)
		}
	}
	return nil
}

// resourceNames is one namespace's resource names by resource identity (ValType.Resource's form): the names a
// `[constructor]`, `[method]` or `[static]` name may name. Imports and exports are separate namespaces.
type resourceNames map[string][]string

func (ns resourceNames) knows(name string) bool {
	for _, names := range ns {
		for _, n := range names {
			if strings.EqualFold(n, name) {
				return true
			}
		}
	}
	return false
}

// checkAnnotatedNames applies Binary.md's annotation rules to the component's imports and exports, in stream order:
//
//   - *"`plainname`s annotated with `[constructor]`, `[method]`, `[static]` … only occur on `func` imports or
//     exports"*;
//   - *"the resource name `label` matches the `plainname` of a preceding `resource` import or export, respectively,
//     in the same scope"*;
//   - a `[constructor]`'s result is *"either `(own $R)` or `(result (own $R) (error $E)?)`"*, and a `[method]`'s
//     first parameter is *"`(param "self" (borrow $R))`, where `$R` is the named resource type"*.
//
// A resource is known by its identity (ValType.Resource), which is "" for a resource the component defines itself,
// so a handle to one is not judged; neither is a function whose type does not resolve to one in this component's
// type section. Both are rule 6's reading of ADR 0177: a rule judges only what the decoder resolves, never a guess.
// Instance types' export declarations are judged for grammar and uniqueness (instanceType), not for these rules.
//
// NEUTER, run: return nil here, and the lane's annotated-names rows 21 to 44, 76 to 92, 124, 128, 143 and 153 return
// to fail.
func (c *Component) checkAnnotatedNames() error {
	imports, exports := resourceNames{}, resourceNames{}
	var count [SpaceCoreTag + 1]uint32
	for _, d := range c.Defs {
		ord := count[d.Space]
		count[d.Space]++
		switch d.Section {
		case SectionImport:
			imp := c.Imports[d.Item]
			ft, ok := c.importFuncType(imp)
			if err := checkAnnotation("import", imp.Name, imp.Kind == ExternFunc, ft, ok, imports, c.derefVal); err != nil {
				return err
			}
			if imp.Kind == ExternType {
				imports.register(c, ord, imp.Name)
			}
		case SectionExport:
			e := c.Exports[d.Item]
			ft, ok := c.exportFuncType(e)
			if err := checkAnnotation("export", e.Name, e.Kind == SortFunc, ft, ok, exports, c.derefVal); err != nil {
				return err
			}
			if e.Kind == SortType {
				exports.register(c, e.Index, e.Name)
			}
		default:
			// No other section adds a name to either namespace.
		}
	}
	return nil
}

// register names the resource that type ordinal ord resolves to, when it resolves to one with an identity.
func (ns resourceNames) register(c *Component, ord uint32, name string) {
	td, ok := c.typeOrdinal(ord, 0)
	if ok && td.Kind == TDResource && td.Resource != "" {
		ns[td.Resource] = append(ns[td.Resource], name)
	}
}

// localFuncType is the function type that type ordinal ord names, when it is one of this component's type section
// entries. A function type reached any other way (an alias out of an instance type) has its references in another
// scope, so it is not returned.
func (c *Component) localFuncType(ord uint32) (*FuncType, bool) {
	d, _, ok := c.spaceDef(SpaceType, ord)
	if !ok || d.Section != SectionType || d.Item >= len(c.Types) {
		return nil, false
	}
	td := c.Types[d.Item]
	return td.Func, td.Kind == TDFunc && td.Func != nil
}

func (c *Component) importFuncType(imp Import) (*FuncType, bool) {
	if imp.Kind != ExternFunc {
		return nil, false
	}
	return c.localFuncType(imp.TypeIndex)
}

// exportFuncType is an exported function's type, inferred from the definition it exports: an imported function's
// type, or a lifted one's.
func (c *Component) exportFuncType(e Export) (*FuncType, bool) {
	if e.Kind != SortFunc {
		return nil, false
	}
	return c.funcTypeAt(e.Index)
}

// funcTypeAt is the type of the function at ord in this component's function space: an imported function's type, or
// a lifted one's. It reports false for any other function (an alias of an instance's export, a lowered core
// function's component signature is not in this space).
func (c *Component) funcTypeAt(ord uint32) (*FuncType, bool) {
	d, _, ok := c.spaceDef(SpaceFunc, ord)
	if !ok {
		return nil, false
	}
	switch d.Section {
	case SectionImport:
		if d.Item < len(c.Imports) {
			return c.importFuncType(c.Imports[d.Item])
		}
	case SectionCanon:
		if d.Item < len(c.Canons) && c.Canons[d.Item].Kind == CanonLift {
			return c.localFuncType(c.Canons[d.Item].TypeIdx)
		}
	default:
		// An alias of an instance's function: its type's references are in that instance type's scope.
	}
	return nil, false
}

// derefVal is a function parameter's or result's value type with a type index followed to this component's type
// section entry, which is resolved (resolveDefined). It reports false where the index reaches anything else.
func (c *Component) derefVal(vt ValType) (ValType, bool) {
	if vt.Kind != VRef {
		return vt, vt.Kind != VUnresolvedAlias
	}
	d, _, ok := c.spaceDef(SpaceType, vt.Ref)
	if !ok || d.Section != SectionType || d.Item >= len(c.Types) || c.Types[d.Item].Kind != TDVal {
		return ValType{}, false
	}
	v := c.Types[d.Item].Val
	return v, v.Kind != VRef && v.Kind != VUnresolvedAlias
}

// checkAnnotation applies the annotation rules to one import or export. isFunc is whether it is a function, and ft
// its type when ok. deref follows a parameter's or result's type index in the scope ft was declared in: the
// component's (Component.derefVal), or a component type's, whose declarations are resolved first (#1667).
func checkAnnotation(what, name string, isFunc bool, ft *FuncType, ok bool, ns resourceNames,
	deref func(ValType) (ValType, bool),
) error {
	var ann, res string
	switch {
	case strings.HasPrefix(name, "[constructor]"):
		ann, res = "constructor", strings.TrimPrefix(name, "[constructor]")
	case strings.HasPrefix(name, "[method]"), strings.HasPrefix(name, "[static]"):
		ann = name[1 : len("[method]")-1]
		res, _, _ = strings.Cut(name[len("[method]"):], ".")
	default:
		return nil
	}
	if !isFunc {
		return invalidf("%s name `%s` is not a func", what, name)
	}
	if !ok {
		return nil
	}
	switch ann {
	case "constructor":
		if ft.Result == nil {
			return invalidf("%s name `%s`: function should return one value", what, name)
		}
		rv, ok := deref(*ft.Result)
		if !ok {
			return nil
		}
		if rv.Kind == VResult && rv.Ok != nil {
			rv = *rv.Ok
		}
		if rv.Kind != VOwn {
			return invalidf("%s name `%s`: function should return `(own $T)` or `(result (own $T))`", what, name)
		}
		return ns.matches(what, name, rv.Resource, res)
	case "method":
		if len(ft.Params) == 0 {
			return invalidf("%s name `%s`: function should have at least one argument", what, name)
		}
		if ft.Params[0].Name != "self" {
			return invalidf("%s name `%s`: function should have a first argument called `self`", what, name)
		}
		pv, ok := deref(ft.Params[0].Type)
		if !ok {
			return nil
		}
		if pv.Kind != VBorrow {
			return invalidf("%s name `%s`: function should take a first argument of `(borrow $T)`", what, name)
		}
		return ns.matches(what, name, pv.Resource, res)
	default: // static
		if !ns.knows(res) {
			return invalidf("%s name `%s`: static resource name is not known in this context", what, name)
		}
		return nil
	}
}

// matches judges that the resource with identity id is named res in this namespace. An identity of "" is a resource
// the component defines itself, which this pass does not judge (checkAnnotatedNames).
func (ns resourceNames) matches(what, name, id, res string) error {
	if id == "" {
		return nil
	}
	names := ns[id]
	if len(names) == 0 {
		return invalidf("%s name `%s`: resource used in function does not have a name in this context", what, name)
	}
	for _, n := range names {
		if strings.EqualFold(n, res) {
			return nil
		}
	}
	return invalidf("%s name `%s`: function does not match expected resource name `%s`", what, name, names[0])
}
