// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

package canon

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"strings"
	"testing"
)

type liftedStringFix struct {
	Value string `json:"value"`
	Hint  int    `json:"hint"`
	Units int    `json:"units"`
}

type stringStoreFix struct {
	Encoding  string          `json:"encoding"`
	Hint      int             `json:"hint"`
	Value     string          `json:"value"`
	Units     int             `json:"units"`
	Ptr       int             `json:"ptr"`
	MemoryHex string          `json:"memory_hex"`
	Realloc   []reallocCall   `json:"realloc"`
	Lifted    liftedStringFix `json:"lifted"`
}

type stringLoadFix struct {
	Name      string           `json:"name"`
	Encoding  string           `json:"encoding"`
	MemoryHex string           `json:"memory_hex"`
	Ptr       int              `json:"ptr"`
	Tagged    int              `json:"tagged"`
	Trap      bool             `json:"trap"`
	Lifted    *liftedStringFix `json:"lifted"`
}

func loadStringEncodingFixtures(t *testing.T) (stores []stringStoreFix, loads []stringLoadFix) {
	t.Helper()
	data, err := os.ReadFile(fixturesPath)
	if err != nil {
		t.Fatal(err)
	}
	var f struct {
		S struct {
			Stores []stringStoreFix `json:"stores"`
			Loads  []stringLoadFix  `json:"loads"`
		} `json:"string_encodings"`
	}
	if err := json.Unmarshal(data, &f); err != nil {
		t.Fatalf("decode %s: %v", fixturesPath, err)
	}
	if len(f.S.Stores) == 0 || len(f.S.Loads) == 0 {
		t.Fatal("no string-encoding fixtures: run make canon-fixtures")
	}
	return f.S.Stores, f.S.Loads
}

func mustEncoding(t *testing.T, s string) StringEncoding {
	t.Helper()
	e, err := ParseStringEncoding(s)
	if err != nil {
		t.Fatal(err)
	}
	return e
}

func assertLifted(t *testing.T, got Value, want liftedStringFix) {
	t.Helper()
	s, ok := got.Str()
	if !ok {
		t.Fatalf("lifted %v is not a string", got)
	}
	hint, units, _ := got.StringHint()
	if s != want.Value || int(hint) != want.Hint || units != want.Units {
		t.Errorf("lifted (%q, hint %d, %d units), want (%q, hint %d, %d units)",
			s, hint, units, want.Value, want.Hint, want.Units)
	}
}

// TestStringEncodingsMatchReferenceModel is #1663's differential. For every destination encoding against every
// source hint, the store's memory image and realloc sequence match def:store_string's, byte for byte and call for
// call, and the lift of what was stored matches def:load_string's (string, hint, code units). Then each of
// def:load_string_from_range's utf16 and latin1+utf16 arms and traps, over a memory image the model read.
//
// NEUTER, run: make storeStringToLatin1OrUTF16 skip its shrink (return the allocation as it is), and the two rows
// it reaches fail, the utf8-hinted "café" and "ÿéx" into latin1+utf16, whose utf8 bytes outnumber their latin-1
// ones. A utf16-hinted latin-1 string has as many code units as bytes, so it never shrinks.
func TestStringEncodingsMatchReferenceModel(t *testing.T) {
	stores, loads := loadStringEncodingFixtures(t)
	for _, c := range stores {
		t.Run("store/"+c.Encoding+"/"+string(rune('0'+c.Hint))+"/"+c.Value, func(t *testing.T) {
			h := newHeap(256)
			h.enc = mustEncoding(t, c.Encoding)
			ptr, err := h.realloc(0, 0, 4, 8)
			if err != nil {
				t.Fatal(err)
			}
			if ptr != c.Ptr {
				t.Fatalf("reserved ptr = %d, want %d", ptr, c.Ptr)
			}
			if err = StoreStringValue(h, strHinted(c.Value, StringHint(c.Hint), c.Units), ptr); err != nil {
				t.Fatalf("store: %v", err)
			}
			if got := hex.EncodeToString(h.mem); got != c.MemoryHex {
				t.Errorf("store memory:\n got %s\nwant %s", got, c.MemoryHex)
			}
			assertRealloc(t, "store", h.calls, c.Realloc)
			v, err := LoadString(h, ptr)
			if err != nil {
				t.Fatalf("lift: %v", err)
			}
			assertLifted(t, v, c.Lifted)
		})
	}
	for _, c := range loads {
		t.Run("load/"+c.Name, func(t *testing.T) {
			h := newHeap(256)
			h.enc = mustEncoding(t, c.Encoding)
			raw, err := hex.DecodeString(c.MemoryHex)
			if err != nil {
				t.Fatal(err)
			}
			copy(h.mem, raw)
			v, err := LoadStringFromRange(h, c.Ptr, c.Tagged)
			if c.Trap {
				if err == nil {
					t.Fatalf("lifted %v, where the model traps", v)
				}
				return
			}
			if err != nil {
				t.Fatalf("lift: %v, where the model lifts %+v", err, *c.Lifted)
			}
			assertLifted(t, v, *c.Lifted)
		})
	}
}

// TestAnEncodedStringRoundTripsAcrossChunkBoundaries stores and lifts strings longer than a chunk in utf16 and
// latin1+utf16, one with a surrogate pair straddling the first chunk's end. The fixtures' strings fit in one chunk, so
// this is the arm they cannot reach: the load carries a pair's high half across two reads, and no heap call is much
// past StringChunk. writeEncoded flushes at the first code point that reaches the chunk, so a write may pass it by up
// to three bytes.
//
// NEUTER, run: reset `high` at the top of each chunk in loadEncodedString, and the straddling rows fail, the lift
// reading the low half alone as an unpaired surrogate.
func TestAnEncodedStringRoundTripsAcrossChunkBoundaries(t *testing.T) {
	straddle := strings.Repeat("a", StringChunk/2-1) + "😀" + "b" // the pair's halves are the chunk's last unit and the next's first
	cases := []struct {
		name string
		enc  StringEncoding
		s    string
	}{
		{"utf16 straddling pair", UTF16, straddle},
		{"latin1+utf16 straddling pair", Latin1UTF16, straddle},
		{"latin1+utf16 latin-1 past a chunk", Latin1UTF16, strings.Repeat("é", StringChunk+3)},
		{"latin1+utf16 inflated past a chunk", Latin1UTF16, strings.Repeat("é", StringChunk+3) + "ψ"},
		{"utf16 latin-1 past a chunk", UTF16, strings.Repeat("ÿ", StringChunk+3)},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			h := &chunkHeap{heap: newHeap(1 << 20)}
			h.enc = c.enc
			ptr, err := h.realloc(0, 0, 4, 8)
			if err != nil {
				t.Fatal(err)
			}
			if err = StoreStringValue(h, Str(c.s), ptr); err != nil {
				t.Fatalf("store: %v", err)
			}
			v, err := LoadString(h, ptr)
			if err != nil {
				t.Fatalf("lift: %v", err)
			}
			if got, _ := v.Str(); got != c.s {
				t.Errorf("lifted %d bytes, not the %d stored", len(got), len(c.s))
			}
			if h.maxRead > StringChunk || h.maxWrite > StringChunk+3 {
				t.Errorf("largest read %d and write %d, past the chunk's %d", h.maxRead, h.maxWrite, StringChunk)
			}
		})
	}
}
