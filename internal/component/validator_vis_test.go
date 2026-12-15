// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package component

import (
	"errors"
	"strings"
	"testing"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// TestAnImportMayNotNameAnExportsName is V5's witness for the one visibility rule no lane row reaches on its own:
// a type import bound `eq` to a type an export named. Its parts are named, so only the rule that an import may not
// use an export's name rejects it (Text.md: *"imported types cannot transitively refer to the external names of
// exported types"*). The control binds the same import to an import's name, which an import may use.
func TestAnImportMayNotNameAnExportsName(t *testing.T) {
	for _, tc := range []struct {
		name, wat, want string
	}{
		{
			"an export's name", `(component
  (type $Rec (record (field "x" u32)))
  (export $Rec' "rec" (type $Rec))
  (import "t" (type (eq $Rec'))))`, "named by an export",
		},
		{
			"an import's name", `(component
  (type $Rec (record (field "x" u32)))
  (import "rec" (type $Rec' (eq $Rec)))
  (import "t" (type (eq $Rec'))))`, "",
		},
	} {
		b, err := text.EncodeComponent([]byte(tc.wat))
		if err != nil {
			t.Fatalf("%s: encode: %v", tc.name, err)
		}
		_, err = Load(b)
		switch {
		case tc.want == "" && err != nil:
			t.Errorf("%s: %v; want it to load", tc.name, err)
		case tc.want != "" && (!errors.Is(err, ErrComponentInvalid) || !strings.Contains(err.Error(), tc.want)):
			t.Errorf("%s: %v; want an invalidity naming %q", tc.name, err, tc.want)
		}
	}
}
