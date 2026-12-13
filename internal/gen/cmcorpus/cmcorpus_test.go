package cmcorpus_test

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/gen/cmcorpus"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

func corpusDir(t *testing.T) string {
	t.Helper()
	dir, err := gen.FromRoot(cmcorpus.Dir)
	if err != nil {
		t.Fatalf("resolving the corpus dir: %v", err)
	}
	return dir
}

// wantSkipped is the corpus's stated gap at this pin and tool (ADR 0171): the three `nyi.txt`
// files use a `canon` builtin wasm-tools 1.258.0 does not parse, and `version-suffix` uses an
// attribute it has no syntax for. An equality rather than a ceiling, so a regeneration that moves
// the gap in either direction is read, not absorbed.
var wantSkipped = []string{
	"async/big-interleaving-test",
	"async/forward",
	"validation/version-suffix",
	"values/post-return",
}

// wantRows is the corpus's row count at this pin and tool, measured at generation. Exact, for the
// reason wantSkipped is: a suite or tool bump re-runs `make cmcorpus` and moves it in that PR.
const wantRows = 831

// TestTheCommittedCorpusLoadsWithItsProvenance asserts the committed artifact reads back, at the
// pinned tool and the suite's pin, with its population and its stated gap. No suite and no tool
// are required, which is the artifact's purpose, so there is no skip.
func TestTheCommittedCorpusLoadsWithItsProvenance(t *testing.T) {
	m, err := cmcorpus.Load(corpusDir(t))
	if err != nil {
		t.Fatalf("loading the committed corpus: %v", err)
	}
	if m.ToolVersion != cmcorpus.PinnedTool {
		t.Errorf("the corpus was cut with wasm-tools %q and the pin is %s", m.ToolVersion, cmcorpus.PinnedTool)
	}
	script, err := gen.FromRoot(testenv.ComponentModelPinScript)
	if err != nil {
		t.Fatal(err)
	}
	rev, err := gen.PinnedRev(script)
	if err != nil {
		t.Fatalf("reading the suite pin: %v", err)
	}
	if m.SuiteRev != rev {
		t.Errorf("the corpus was cut from suite %s but the pin is now %s: regenerate with `make cmcorpus`",
			m.SuiteRev, rev)
	}
	if len(m.Rows) != wantRows {
		t.Errorf("the corpus holds %d rows, want %d (measured at generation)", len(m.Rows), wantRows)
	}
	var skipped []string
	for _, s := range m.SkippedFiles {
		if s.Reason == "" {
			t.Errorf("skipped file %q has no reason: a stated gap with no reason is a gap nobody stated", s.File)
		}
		skipped = append(skipped, s.File)
	}
	if !slices.Equal(skipped, wantSkipped) {
		t.Errorf("skipped files are %q, want %q", skipped, wantSkipped)
	}

	// Keys are unique, ordinals are dense from zero per file, and the populations a comparator
	// reads are not empty.
	next := map[string]int{}
	var images, bytes int
	for _, r := range m.Rows {
		if r.Ordinal != next[r.File] {
			t.Errorf("%s: row ordinal %d where %d was next", r.File, r.Ordinal, next[r.File])
		}
		next[r.File] = r.Ordinal + 1
		if r.ModuleType == "binary" {
			images++
			bytes += len(r.Image)
		}
	}
	if images == 0 || bytes < 250_000 {
		t.Errorf("the corpus holds %d images over %d bytes: a row count with no bytes behind it is a "+
			"population of empty images", images, bytes)
	}
	t.Logf("committed corpus: %d rows, %d images over %d bytes, %d files skipped (wasm-tools %s, suite %s)",
		len(m.Rows), images, bytes, len(m.SkippedFiles), m.ToolVersion, m.SuiteRev[:12])
}

// reFiles reads the pin's `files=`.
var reFiles = regexp.MustCompile(`(?m)^files="([0-9]+)"`)

// TestTheCorpusCoversTheSuitesPopulation joins the manifest to the door's population: every suite
// file is either in the corpus or a stated gap, never both, and the corpus names no file the
// suite does not hold. A file in neither would be an absence nobody stated.
func TestTheCorpusCoversTheSuitesPopulation(t *testing.T) {
	script, err := gen.FromRoot(testenv.ComponentModelPinScript)
	if err != nil {
		t.Fatal(err)
	}
	src, err := os.ReadFile(script)
	if err != nil {
		t.Fatal(err)
	}
	fm := reFiles.FindSubmatch(src)
	if fm == nil {
		t.Fatalf("%s declares no files=", script)
	}
	want, _ := strconv.Atoi(string(fm[1]))
	dir, err := gen.FromRoot(testenv.ComponentModelSuiteDir)
	if err != nil {
		t.Fatal(err)
	}
	files := testenv.RequireComponentModelSuite(t, dir, want)

	m, err := cmcorpus.Load(corpusDir(t))
	if err != nil {
		t.Fatal(err)
	}
	inCorpus := map[string]bool{}
	for _, r := range m.Rows {
		inCorpus[r.File] = true
	}
	skipped := map[string]bool{}
	for _, s := range m.SkippedFiles {
		skipped[s.File] = true
	}
	suite := map[string]bool{}
	for _, f := range files {
		name := strings.TrimSuffix(f, ".wast")
		suite[name] = true
		switch {
		case inCorpus[name] && skipped[name]:
			t.Errorf("%s is both in the corpus and a stated gap", name)
		case !inCorpus[name] && !skipped[name]:
			t.Errorf("%s is in the suite and neither in the corpus nor a stated gap", name)
		}
	}
	for name := range inCorpus {
		if !suite[name] {
			t.Errorf("the corpus names %s, which the suite does not hold", name)
		}
	}
	for name := range skipped {
		if !suite[name] {
			t.Errorf("the corpus states a gap for %s, which the suite does not hold", name)
		}
	}
}

// TestLoadRejectsAManifestOutOfStepWithItsBlob is Load's falsification, for xcorpus's reason: the
// corpus is two files, and out of step a row returns some other component's bytes under the right
// key. Each case is a real corruption of the committed manifest, loaded back from a temp dir.
func TestLoadRejectsAManifestOutOfStepWithItsBlob(t *testing.T) {
	src := corpusDir(t)
	manifest, err := os.ReadFile(filepath.Join(src, cmcorpus.ManifestFile))
	if err != nil {
		t.Fatal(err)
	}
	blob, err := os.ReadFile(filepath.Join(src, cmcorpus.BlobFile))
	if err != nil {
		t.Fatal(err)
	}
	mutate := func(f func(doc map[string]any)) []byte {
		var doc map[string]any
		if err := json.Unmarshal(manifest, &doc); err != nil {
			t.Fatal(err)
		}
		f(doc)
		b, err := json.Marshal(doc)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	row := func(doc map[string]any, i int) map[string]any { return doc["rows"].([]any)[i].(map[string]any) }
	firstBinary := func(doc map[string]any) int {
		for i, r := range doc["rows"].([]any) {
			if r.(map[string]any)["module_type"] == "binary" && r.(map[string]any)["length"].(float64) > 0 {
				return i
			}
		}
		t.Fatal("no binary row")
		return -1
	}
	cases := []struct {
		name     string
		manifest []byte
		blob     []byte
		want     string
	}{
		{"unmutated", manifest, blob, ""},
		{"row count", mutate(func(d map[string]any) { d["row_count"] = d["row_count"].(float64) + 1 }), blob, "rows and lists"},
		{"blob truncated", manifest, blob[:len(blob)-1], "out of step"},
		{"a row shifted", mutate(func(d map[string]any) { row(d, firstBinary(d))["offset"] = 1.0 }), blob, "do not tile"},
		{"a text row given bytes", mutate(func(d map[string]any) {
			i := firstBinary(d)
			row(d, i)["module_type"] = "text"
		}), blob, "text"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.WriteFile(filepath.Join(dir, cmcorpus.ManifestFile), c.manifest, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, cmcorpus.BlobFile), c.blob, 0o644); err != nil {
				t.Fatal(err)
			}
			_, lerr := cmcorpus.Load(dir)
			switch {
			case c.want == "" && lerr != nil:
				t.Fatalf("the unmutated corpus does not load: %v", lerr)
			case c.want != "" && lerr == nil:
				t.Fatalf("Load accepted a corpus with its %s corrupted", c.name)
			case c.want != "" && !strings.Contains(lerr.Error(), c.want):
				t.Fatalf("Load refused for another reason: %v (want %q)", lerr, c.want)
			}
		})
	}
}
