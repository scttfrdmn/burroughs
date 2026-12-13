// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package spec

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/binary"
	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/gen/cmcorpus"
	"github.com/scttfrdmn/burroughs/internal/testenv"
	"github.com/scttfrdmn/burroughs/internal/text"
)

// componentEncoderIdenticalFloor is the comparator's identical population, measured at the
// suite's pin with the committed corpus (ADR 0171). Exact, re-based in the PR that moves it: the
// count grows as the reader does, and a count that shrinks is a comparison over fewer rows.
const componentEncoderIdenticalFloor = 680

// componentEncoderElemClassCeiling is the rows in onlyElemTableSpellingsDiffer's class, and
// componentEncoderDeclinedCeiling the rows the reader declines by name. Both exact: the first
// must not absorb rows silently, and the second is the reader's frontier, at zero because every
// text component in the corpus is read; a decline there is a regression.
const (
	componentEncoderElemClassCeiling = 14
	componentEncoderDeclinedCeiling  = 0
)

// componentCommand is one top-level command of a component `.wast` that the witness enumerates
// with a file: a component, a definition, or an assertion holding one.
type componentCommand struct {
	line int
	// form is "text", "binary" or "quote": how the component is written.
	form string
	// source is the component's text with wast's `definition` keyword dropped, for a "text" form.
	source []byte
}

// componentCommands enumerates src's commands in the witness's order.
func componentCommands(src []byte) ([]componentCommand, error) {
	nodes, err := newParser(src).parseAll()
	if err != nil {
		return nil, err
	}
	var out []componentCommand
	for _, n := range nodes {
		c := n
		switch n.head() {
		case "component":
			if len(n.list) > 1 && n.list[1].atom == "instance" {
				continue // `(component instance $i $C)` instantiates; it carries no component
			}
		case "assert_invalid", "assert_malformed", "assert_unlinkable", "assert_uninstantiable", "assert_trap":
			if len(n.list) < 2 || n.list[1].head() != "component" {
				continue
			}
			c = n.list[1]
		default:
			continue
		}
		cmd := componentCommand{line: n.line, form: "text"}
		ops := c.list[1:]
		def := len(ops) > 0 && ops[0].atom == "definition"
		if def {
			ops = ops[1:]
		}
		if len(ops) > 0 && !ops[0].isList() && strings.HasPrefix(ops[0].atom, "$") {
			ops = ops[1:]
		}
		if len(ops) > 0 && (ops[0].atom == "binary" || ops[0].atom == "quote") {
			cmd.form = ops[0].atom
		}
		if cmd.form == "text" {
			if def {
				cmd.source = append([]byte("(component"), src[c.list[1].end:c.end]...)
			} else {
				cmd.source = c.span(src)
			}
		}
		out = append(out, cmd)
	}
	return out, nil
}

// stripCustomSections drops every custom section of a component image, at every nesting level:
// the witness encodes the text's identifiers as `name` and `component-name` sections, and an
// identifier denotes nothing in the binary (ADR 0171).
func stripCustomSections(img []byte) ([]byte, error) {
	if len(img) < 8 {
		return nil, fmt.Errorf("an image of %d bytes has no preamble", len(img))
	}
	component := img[6] == 0x01
	out := append([]byte{}, img[:8]...)
	r := img[8:]
	for len(r) > 0 {
		id := r[0]
		size, n := readU32(r[1:])
		if n == 0 || 1+n+int(size) > len(r) {
			return nil, fmt.Errorf("a malformed section at offset %d", len(img)-len(r))
		}
		body := r[1+n : 1+n+int(size)]
		r = r[1+n+int(size):]
		if id == 0 {
			continue
		}
		if component && (id == 1 || id == 4) {
			inner, err := stripCustomSections(body)
			if err != nil {
				return nil, err
			}
			body = inner
		}
		out = append(out, id)
		out = appendU32(out, uint32(len(body)))
		out = append(out, body...)
	}
	return out, nil
}

func readU32(b []byte) (uint32, int) {
	var v uint32
	for i := 0; i < len(b) && i < 5; i++ {
		v |= uint32(b[i]&0x7f) << (7 * i)
		if b[i]&0x80 == 0 {
			return v, i + 1
		}
	}
	return 0, 0
}

func appendU32(b []byte, v uint32) []byte {
	for {
		c := byte(v & 0x7f)
		v >>= 7
		if v != 0 {
			b = append(b, c|0x80)
			continue
		}
		return append(b, c)
	}
}

// reComponentFiles reads the pin's `files=`.
var reComponentFiles = regexp.MustCompile(`(?m)^files="([0-9]+)"`)

// TestTheComponentEncoderEmitsTheComponentTheTextDenotes is ADR 0171's comparator: for every
// component the witness, wasm-tools 1.258.0, encoded from component text, `text.EncodeComponent`
// of the same source must equal the witness's image with every custom section stripped.
//
// The reader's frontier is declined by name and counted, not failed: `… is not read yet` is the
// C3–C8 slices' work, and `… has no witness …` is a construct no pinned witness encodes. Any other
// refusal, and any difference in the bytes, fails.
func TestTheComponentEncoderEmitsTheComponentTheTextDenotes(t *testing.T) {
	root := filepath.Join("..", "..")
	script := filepath.Join(root, testenv.ComponentModelPinScript)
	pin, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	fm := reComponentFiles.FindSubmatch(pin)
	if fm == nil {
		t.Fatalf("%s declares no files=", script)
	}
	want, _ := strconv.Atoi(string(fm[1]))
	dir := filepath.Join(root, testenv.ComponentModelSuiteDir)
	testenv.RequireComponentModelSuite(t, dir, want)

	corpusDir, err := gen.FromRoot(cmcorpus.Dir)
	if err != nil {
		t.Fatal(err)
	}
	m, err := cmcorpus.Load(corpusDir)
	if err != nil {
		t.Fatalf("the corpus is the comparator's other side, and it does not load: %v", err)
	}
	byFile := map[string][]cmcorpus.Row{}
	var files []string
	for _, r := range m.Rows {
		if _, ok := byFile[r.File]; !ok {
			files = append(files, r.File)
		}
		byFile[r.File] = append(byFile[r.File], r)
	}
	sort.Strings(files)

	identical, elemClass, notText := 0, 0, 0
	declined := map[string]int{}
	var failures []string
	for _, file := range files {
		src, rerr := os.ReadFile(filepath.Join(dir, filepath.FromSlash(file)+".wast"))
		if rerr != nil {
			t.Fatal(rerr)
		}
		cmds, perr := componentCommands(src)
		if perr != nil {
			t.Fatalf("%s: %v", file, perr)
		}
		rows := byFile[file]
		if len(cmds) != len(rows) {
			t.Errorf("%s: this reader enumerates %d component commands and the witness %d: the two "+
				"splitters disagree, so the ordinal join would pair the wrong commands", file, len(cmds), len(rows))
			continue
		}
		for k, row := range rows {
			c := cmds[k]
			key := fmt.Sprintf("%s:%d", file, c.line)
			if d := c.line - row.Line; d < -2 || d > 2 {
				t.Errorf("%s: the witness's row %d is at line %d, %d lines away: the command sequences diverged",
					key, row.Ordinal, row.Line, d)
				continue
			}
			if c.form != "text" {
				notText++
				continue
			}
			ours, eerr := text.EncodeComponent(c.source)
			if eerr != nil {
				msg := eerr.Error()
				if i := strings.Index(msg, " is not read yet"); i >= 0 {
					declined[strings.TrimPrefix(msg[:i], "component text: ")]++
					continue
				}
				if i := strings.Index(msg, " has no witness"); i >= 0 {
					declined["no witness: "+strings.TrimPrefix(msg[:i], "component text: ")]++
					continue
				}
				failures = append(failures, fmt.Sprintf("%s: the reader refuses a component the witness encoded: %v", key, eerr))
				continue
			}
			a, aerr := stripCustomSections(ours)
			b, berr := stripCustomSections(row.Image)
			if aerr != nil || berr != nil {
				failures = append(failures, fmt.Sprintf("%s: stripping custom sections: ours %v, the witness's %v", key, aerr, berr))
				continue
			}
			if !bytes.Equal(a, b) {
				if why := onlyElemTableSpellingsDiffer(t, a, b); why != "" {
					failures = append(failures, fmt.Sprintf("%s: the bytes differ from the witness's%s, outside every named "+
						"divergence (%s)", key, firstDifference(a, b), why))
					continue
				}
				elemClass++
				continue
			}
			identical++
		}
	}
	for _, f := range failures {
		t.Error(f)
	}
	var reasons []string
	total := 0
	for r, n := range declined {
		reasons = append(reasons, fmt.Sprintf("%4d %s", n, r))
		total += n
	}
	sort.Strings(reasons)
	t.Logf("compared %d corpus rows: %d identical, %d in the named element-segment class, %d failed, %d declined, "+
		"%d not text (binary or quote)\n\t%s",
		len(m.Rows), identical, elemClass, len(failures), total, notText, strings.Join(reasons, "\n\t"))
	boardBound(t, "componentEncoderIdenticalFloor", identical, componentEncoderIdenticalFloor, 0, floorBound,
		"the component encoder's identical population shrank")
	boardBound(t, "componentEncoderElemClassCeiling", elemClass, componentEncoderElemClassCeiling, 0, ceilingBound,
		"more rows differ from the witness in the element-segment spelling than were read")
	boardBound(t, "componentEncoderDeclinedCeiling", total, componentEncoderDeclinedCeiling, 0, ceilingBound,
		"the reader declines more of the witness's components than it did")
}

// componentSection is one section of an image: its id and its body.
type componentSection struct {
	id   byte
	body []byte
}

// sectionsOf splits an image (a component or a core module) into its sections.
func sectionsOf(img []byte) ([]componentSection, error) {
	if len(img) < 8 {
		return nil, fmt.Errorf("an image of %d bytes has no preamble", len(img))
	}
	var out []componentSection
	r := img[8:]
	for len(r) > 0 {
		size, n := readU32(r[1:])
		if n == 0 || 1+n+int(size) > len(r) {
			return nil, fmt.Errorf("a malformed section at offset %d", len(img)-len(r))
		}
		out = append(out, componentSection{r[0], r[1+n : 1+n+int(size)]})
		r = r[1+n+int(size):]
	}
	return out, nil
}

// onlyElemTableSpellingsDiffer reports, as "", that ours and the witness's (both stripped of
// custom sections) differ only in how an active element segment on table 0 is spelled.
//
// This is the comparator's one named divergence class, and its reason was read: the core encoder
// writes an active segment on table 0 as flag 0 (`Active ({it = 0l; _}, c) -> u32 0x00l`, the
// reference's `elem` in `interpreter/binary/encode.ml`), and the witness keeps the explicit-table
// form (flag 2, with the table index and the elemkind) when the text writes `(table $t)`. Both
// decode to one segment. So the class requires every component-level section to be identical, and
// in each core module that differs, every section but the element section to be identical and the
// decoded element segments to be equal.
func onlyElemTableSpellingsDiffer(t *testing.T, ours, theirs []byte) string {
	t.Helper()
	a, err := sectionsOf(ours)
	if err != nil {
		return "ours: " + err.Error()
	}
	b, err := sectionsOf(theirs)
	if err != nil {
		return "the witness's: " + err.Error()
	}
	if len(a) != len(b) {
		return fmt.Sprintf("%d sections against %d", len(a), len(b))
	}
	for i := range a {
		if a[i].id != b[i].id {
			return fmt.Sprintf("section %d is id %d against %d", i, a[i].id, b[i].id)
		}
		if bytes.Equal(a[i].body, b[i].body) {
			continue
		}
		switch a[i].id {
		case 4:
			if why := onlyElemTableSpellingsDiffer(t, a[i].body, b[i].body); why != "" {
				return why
			}
		case 1:
			if why := onlyElemSectionDiffers(t, a[i].body, b[i].body); why != "" {
				return why
			}
		default:
			return fmt.Sprintf("component section %d (id %d) differs", i, a[i].id)
		}
	}
	return ""
}

// onlyElemSectionDiffers is onlyElemTableSpellingsDiffer's core-module half.
func onlyElemSectionDiffers(t *testing.T, ours, theirs []byte) string {
	t.Helper()
	a, err := sectionsOf(ours)
	if err != nil {
		return "ours: " + err.Error()
	}
	b, err := sectionsOf(theirs)
	if err != nil {
		return "the witness's: " + err.Error()
	}
	if len(a) != len(b) {
		return fmt.Sprintf("a core module of %d sections against %d", len(a), len(b))
	}
	for i := range a {
		if a[i].id != b[i].id || (a[i].id != 9 && !bytes.Equal(a[i].body, b[i].body)) {
			return fmt.Sprintf("core section %d (id %d) differs outside the element section", i, a[i].id)
		}
	}
	d := &binary.Decoder{Features: allFeaturesOn(t)}
	ma, err := d.DecodeModule(ours)
	if err != nil {
		return "ours does not decode: " + err.Error()
	}
	mb, err := d.DecodeModule(theirs)
	if err != nil {
		return "the witness's does not decode: " + err.Error()
	}
	if !reflect.DeepEqual(ma.Elems, mb.Elems) {
		return "the element segments decode differently"
	}
	return ""
}

// firstDifference describes where two images first differ.
func firstDifference(a, b []byte) string {
	n := min(len(a), len(b))
	for i := range n {
		if a[i] != b[i] {
			lo, hi := max(0, i-8), min(n, i+8)
			return fmt.Sprintf(" at byte %d of %d/%d: ours % x, the witness's % x", i, len(a), len(b), a[lo:min(len(a), hi)], b[lo:min(len(b), hi)])
		}
	}
	return fmt.Sprintf(": ours is %d bytes and the witness's %d, equal to the shorter", len(a), len(b))
}
