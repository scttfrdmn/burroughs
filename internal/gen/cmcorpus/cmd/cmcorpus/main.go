// Command cmcorpus regenerates the component text reader's cross-check corpus (ADR 0171): the
// images wasm-tools makes of the component-model suite's component-carrying commands.
//
// Usage:
//
//	go run ./internal/gen/cmcorpus/cmd/cmcorpus
//
// or, normally, 'make cmcorpus'. Requires wasm-tools 1.258.0 on PATH and the suite vendored; the
// output is committed, so neither is needed to *use* the corpus.
//
// The suite revision is read from the fetch script's pin rather than passed in, for xcorpus's
// reason: a SHA typed at a second site can drift from the pin it claims to describe.
package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/scttfrdmn/burroughs/internal/gen"
	"github.com/scttfrdmn/burroughs/internal/gen/cmcorpus"
	"github.com/scttfrdmn/burroughs/internal/testenv"
)

func main() {
	out := flag.String("o", "", "output directory (default: the committed corpus dir)")
	flag.Parse()
	if err := run(*out); err != nil {
		fmt.Fprintf(os.Stderr, "cmcorpus: %v\n", err)
		os.Exit(1)
	}
}

func run(out string) error {
	script, err := gen.FromRoot(testenv.ComponentModelPinScript)
	if err != nil {
		return err
	}
	rev, err := gen.PinnedRev(script)
	if err != nil {
		return err
	}
	suiteDir, err := gen.FromRoot(testenv.ComponentModelSuiteDir)
	if err != nil {
		return err
	}
	if out == "" {
		if out, err = gen.FromRoot(cmcorpus.Dir); err != nil {
			return err
		}
	}
	// The door's own population, so the corpus and the board are cut from one set (#340). The
	// count is not reconciled here: the fetch script reconciled it, and the corpus's test compares
	// the manifest's population with the door's.
	files, err := testenv.ComponentModelSuiteFiles(suiteDir)
	if err != nil {
		return err
	}
	// A temp dir rather than a path under the repo: the tool writes one `.json` per file and one
	// `.wasm` per command, and none of them is the artifact.
	work, err := os.MkdirTemp("", "cmcorpus-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)

	m, err := cmcorpus.Generate(suiteDir, files, work, rev)
	if err != nil {
		return err
	}
	if err := m.Write(out); err != nil {
		return err
	}
	fmt.Printf("cmcorpus: %d rows from %d files in %s (wasm-tools %s, suite %s), %d files skipped\n",
		len(m.Rows), len(files), suiteDir, m.ToolVersion, rev[:12], len(m.SkippedFiles))
	for _, s := range m.SkippedFiles {
		fmt.Printf("  skipped %-36s %s\n", s.File, s.Reason)
	}
	return nil
}
