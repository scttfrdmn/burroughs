// Package cmcorpus builds the cross-check corpus for the component text reader (ADR 0171): for every
// command in the component-model suite that carries a component, the binary image wasm-tools made of
// it.
//
// # Why an outside producer, and why it is not in the verdict path
//
// The reader's question is whether `text.EncodeComponent` emits *the component the text denotes*,
// not merely a well-formed one. Our encoder agreeing with our decoder is one witness talking to
// itself (0011's second appendix), and no reference text reader exists: the reference model,
// `definitions.py`, has no text format. So the images here are produced by **wasm-tools**, and it
// appears exactly once, as a generator whose output is committed with a provenance manifest. It is
// never invoked by a test and never in CI. This is xcorpus's posture toward wabt, for #8's reason.
//
// # What the manifest records
//
// The wasm-tools version, the suite revision, every file the tool could not convert (with its
// diagnostic), and one row per command whose JSON names a file: the file, the command's ordinal
// among those commands, the tool's line, the command's type and its `module_type`. A row whose
// module type is `binary` carries the image. A `text` row (an `assert_malformed` quote form, which
// the tool writes out as a `.wat`) carries none, and is kept so the ordinal counts what the tool
// enumerated.
//
// # The join is an ordinal, with the line as a corroborating signal
//
// For xcorpus's reason: two splitters of one `.wast` agree on the order of its commands, and may
// legitimately disagree on which line a form starts at.
package cmcorpus

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
)

// Dir is where the committed corpus lives, relative to the repo root.
//
// Committed, unlike `testdata/component-model`, for xcorpus.Dir's reason: the subject of the
// never-commit-corpora rule is provenance, and this is an artifact generated here from a pinned
// input by a tool its own manifest names.
const Dir = "testdata/cmcorpus"

// ManifestFile and BlobFile are the corpus's two halves, as in xcorpus.
const (
	ManifestFile = "manifest.json"
	BlobFile     = "images.bin"
)

// PinnedTool is the wasm-tools version the corpus is cut with (ADR 0171). The generator refuses any
// other, because a newer tool can move what the comparator treats as the denotation, and that is a
// PR of its own.
const PinnedTool = "1.258.0"

// Row is one command the tool enumerated with a file.
type Row struct {
	// File is the `.wast` path relative to the suite's `test/`, slash-separated, without its
	// extension (`values/numerics`).
	File string
	// Ordinal is the command's position among the file's commands that name a file, from zero.
	Ordinal int
	// Line is the tool's line for the command, a corroborating signal and not the key.
	Line int
	// Type is the command's JSON type (`module`, `module_definition`, `assert_invalid`, …), and
	// ModuleType is its `module_type` (`binary` or `text`).
	Type, ModuleType string
	// Image is the encoded component for a `binary` row (empty only for an `assert_malformed` of
	// zero bytes), and nil for a `text` row.
	Image []byte
}

// Manifest is the corpus and the facts that make it evidence.
type Manifest struct {
	// ToolVersion is the version `wasm-tools --version` printed.
	ToolVersion string
	// SuiteRev is the suite revision, read from the fetch script's pin rather than typed.
	SuiteRev string
	// Rows is the corpus, sorted by (File, Ordinal).
	Rows []Row
	// SkippedFiles names every `.wast` file the tool could not convert, with its diagnostic.
	SkippedFiles []SkippedFile
}

// SkippedFile is one file the generator got no rows out of.
type SkippedFile struct {
	File   string `json:"file"`
	Reason string `json:"reason"`
}

// reVersion reads `wasm-tools --version`'s output, `wasm-tools 1.258.0` or with a trailing
// parenthesized build note.
var reVersion = regexp.MustCompile(`^wasm-tools (\d+\.\d+\.\d+)( \(.*\))?$`)

// ToolVersion reports the version of the `wasm-tools` on PATH.
func ToolVersion() (string, error) {
	out, err := exec.Command("wasm-tools", "--version").Output()
	if err != nil {
		return "", fmt.Errorf("running wasm-tools --version (is wasm-tools installed?): %w", err)
	}
	m := reVersion.FindStringSubmatch(strings.TrimSpace(string(out)))
	if m == nil {
		return "", fmt.Errorf("wasm-tools --version printed %q, want `wasm-tools x.y.z`: the manifest "+
			"records the version, and a shape this does not recognize would stamp it with something "+
			"that is not one", strings.TrimSpace(string(out)))
	}
	return m[1], nil
}

// wastJSON is the subset of `json-from-wast`'s output this generator reads: each command's type,
// line, file and module type. The assertions' expected values are not read, for xcorpus's reason:
// this corpus answers what a component's text denotes, and borrowing a second engine's expected
// results is a larger claim than that.
type wastJSON struct {
	Commands []struct {
		Type       string `json:"type"`
		Line       int    `json:"line"`
		Filename   string `json:"filename"`
		ModuleType string `json:"module_type"`
	} `json:"commands"`
}

// Generate runs `wasm-tools json-from-wast` over each of files (paths relative to suiteDir, as
// testenv.RequireComponentModelSuite returns them) and collects the rows. workDir receives the
// tool's scratch output and is the caller's to create and remove.
//
// Every file is attempted and every failure is recorded, rather than stopping at the first, so a
// shortfall is a manifest entry and not an exit code.
func Generate(suiteDir string, files []string, workDir, suiteRev string) (*Manifest, error) {
	version, err := ToolVersion()
	if err != nil {
		return nil, err
	}
	if version != PinnedTool {
		return nil, fmt.Errorf("wasm-tools is %s and the corpus is pinned to %s (ADR 0171): a "+
			"different tool can encode the same text differently, so moving it is a PR of its own",
			version, PinnedTool)
	}
	if len(files) == 0 {
		return nil, fmt.Errorf("no .wast files under %s (run: make cm-tests): a corpus generated "+
			"from an empty suite would agree perfectly with an empty committed corpus", suiteDir)
	}
	m := &Manifest{ToolVersion: version, SuiteRev: suiteRev}
	for i, rel := range files {
		file := strings.TrimSuffix(rel, ".wast")
		dir := filepath.Join(workDir, fmt.Sprintf("%03d", i))
		if err := os.MkdirAll(dir, 0o755); err != nil {
			return nil, err
		}
		rows, ferr := generateOne(filepath.Join(suiteDir, filepath.FromSlash(rel)), file, dir)
		if ferr != nil {
			m.SkippedFiles = append(m.SkippedFiles, SkippedFile{File: file, Reason: ferr.Error()})
			continue
		}
		m.Rows = append(m.Rows, rows...)
	}
	sort.Slice(m.Rows, func(i, j int) bool {
		if m.Rows[i].File != m.Rows[j].File {
			return m.Rows[i].File < m.Rows[j].File
		}
		return m.Rows[i].Ordinal < m.Rows[j].Ordinal
	})
	return m, nil
}

// reDiagnostic pulls the tool's `error: …` line out of its multi-line diagnostic.
var reDiagnostic = regexp.MustCompile(`(?m)^(error: .*)$`)

// generateOne converts one file and reads back the images the tool produced.
func generateOne(path, file, dir string) ([]Row, error) {
	jsonPath := filepath.Join(dir, "x.json")
	out, err := exec.Command("wasm-tools", "json-from-wast", path, "-o", jsonPath, "--wasm-dir", dir).CombinedOutput()
	if err != nil {
		reason := strings.TrimSpace(string(out))
		if mm := reDiagnostic.FindStringSubmatch(reason); mm != nil {
			reason = mm[1]
		}
		if reason == "" {
			reason = err.Error()
		}
		return nil, fmt.Errorf("%s", reason)
	}
	b, err := os.ReadFile(jsonPath)
	if err != nil {
		return nil, err
	}
	var doc wastJSON
	if err := json.Unmarshal(b, &doc); err != nil {
		return nil, fmt.Errorf("parsing %s: %w", jsonPath, err)
	}
	var rows []Row
	for _, c := range doc.Commands {
		if c.Filename == "" {
			continue
		}
		row := Row{File: file, Ordinal: len(rows), Line: c.Line, Type: c.Type, ModuleType: c.ModuleType}
		switch c.ModuleType {
		case "binary":
			img, rerr := os.ReadFile(filepath.Join(dir, c.Filename))
			if rerr != nil {
				return nil, fmt.Errorf("reading the image %s the tool named: %w", c.Filename, rerr)
			}
			if len(img) == 0 && c.Type != "assert_malformed" {
				// A zero-length image would join and compare against nothing (#29). An
				// `assert_malformed` may be empty: `binary/binary.wast:10` asserts that zero bytes
				// are not a component.
				return nil, fmt.Errorf("the tool emitted an empty image for %s ordinal %d (%s)",
					file, row.Ordinal, c.Type)
			}
			row.Image = img
		case "text":
		default:
			return nil, fmt.Errorf("%s ordinal %d has module_type %q, which this generator does not read",
				file, row.Ordinal, c.ModuleType)
		}
		rows = append(rows, row)
	}
	return rows, nil
}

// manifestDoc is the on-disk form. Offsets into the blob replace the in-memory images.
type manifestDoc struct {
	Note        string `json:"note"`
	ToolVersion string `json:"wasm_tools_version"`
	SuiteRev    string `json:"suite_rev"`
	// RowCount and BlobBytes are redundant with Rows and the blob on purpose, for xcorpus's
	// reason: a truncated manifest that still parses is caught by the disagreement.
	RowCount     int           `json:"row_count"`
	BlobBytes    int           `json:"blob_bytes"`
	Rows         []rowDoc      `json:"rows"`
	SkippedFiles []SkippedFile `json:"skipped_files"`
}

type rowDoc struct {
	File       string `json:"file"`
	Ordinal    int    `json:"ordinal"`
	Line       int    `json:"line"`
	Type       string `json:"type"`
	ModuleType string `json:"module_type"`
	Offset     int    `json:"offset"`
	Length     int    `json:"length"`
}

const manifestNote = "Generated cross-check corpus for the component text reader (ADR 0171): the " +
	"binary images wasm-tools made of each component-carrying command in the component-model suite. " +
	"Produced once by wasm-tools json-from-wast (version below) over the suite revision below; the tool " +
	"is not invoked by any test and is not in the verdict path. Regenerate with `make cmcorpus`. The " +
	"join key is (file, ordinal); `line` is the tool's and is a corroborating signal only. A `text` row " +
	"is a quote form and carries no image. `skipped_files` is the corpus's stated gap."

// Write emits the manifest and blob under dir, creating it if needed.
func (m *Manifest) Write(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	doc := manifestDoc{Note: manifestNote, ToolVersion: m.ToolVersion, SuiteRev: m.SuiteRev, SkippedFiles: m.SkippedFiles}
	if doc.SkippedFiles == nil {
		doc.SkippedFiles = []SkippedFile{}
	}
	var blob []byte
	for _, r := range m.Rows {
		doc.Rows = append(doc.Rows, rowDoc{
			File: r.File, Ordinal: r.Ordinal, Line: r.Line, Type: r.Type, ModuleType: r.ModuleType,
			Offset: len(blob), Length: len(r.Image),
		})
		blob = append(blob, r.Image...)
	}
	doc.RowCount = len(doc.Rows)
	doc.BlobBytes = len(blob)
	b, err := json.MarshalIndent(doc, "", " ")
	if err != nil {
		return err
	}
	b = append(b, '\n')
	if err := os.WriteFile(filepath.Join(dir, ManifestFile), b, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(dir, BlobFile), blob, 0o644)
}

// Load reads a committed corpus back. Every row's extent is checked against the blob, and the
// redundant counts must agree, for xcorpus.Load's reason: out of step, a row would hand its
// consumer some other component's bytes under the right key.
func Load(dir string) (*Manifest, error) {
	b, err := os.ReadFile(filepath.Join(dir, ManifestFile))
	if err != nil {
		return nil, fmt.Errorf("%w (run: make cmcorpus)", err)
	}
	var doc manifestDoc
	if uerr := json.Unmarshal(b, &doc); uerr != nil {
		return nil, fmt.Errorf("parsing %s: %w", ManifestFile, uerr)
	}
	blob, err := os.ReadFile(filepath.Join(dir, BlobFile))
	if err != nil {
		return nil, err
	}
	if doc.RowCount != len(doc.Rows) {
		return nil, fmt.Errorf("manifest says %d rows and lists %d: the two disagree, so one of them "+
			"is not being maintained", doc.RowCount, len(doc.Rows))
	}
	if doc.BlobBytes != len(blob) {
		return nil, fmt.Errorf("manifest says the blob is %d bytes and it is %d: the manifest and the "+
			"images are out of step, and a row read under those conditions would return some other "+
			"component's bytes", doc.BlobBytes, len(blob))
	}
	m := &Manifest{ToolVersion: doc.ToolVersion, SuiteRev: doc.SuiteRev, SkippedFiles: doc.SkippedFiles}
	at := 0
	for _, r := range doc.Rows {
		end := r.Offset + r.Length
		switch {
		case r.Offset != at:
			return nil, fmt.Errorf("%s ordinal %d starts at %d, and the previous row ended at %d: the "+
				"rows do not tile the blob", r.File, r.Ordinal, r.Offset, at)
		case r.ModuleType == "binary" && r.Length == 0 && r.Type != "assert_malformed",
			r.ModuleType == "binary" && r.Length < 0,
			r.ModuleType == "text" && r.Length != 0,
			r.ModuleType != "binary" && r.ModuleType != "text":
			return nil, fmt.Errorf("%s ordinal %d is a %s %s row of %d bytes",
				r.File, r.Ordinal, r.ModuleType, r.Type, r.Length)
		case end > len(blob):
			return nil, fmt.Errorf("%s ordinal %d has extent [%d,%d) in a %d-byte blob",
				r.File, r.Ordinal, r.Offset, end, len(blob))
		}
		row := Row{File: r.File, Ordinal: r.Ordinal, Line: r.Line, Type: r.Type, ModuleType: r.ModuleType}
		if r.ModuleType == "binary" {
			row.Image = blob[r.Offset:end:end]
		}
		m.Rows = append(m.Rows, row)
		at = end
	}
	if at != len(blob) {
		return nil, fmt.Errorf("the rows cover %d of the blob's %d bytes", at, len(blob))
	}
	return m, nil
}
