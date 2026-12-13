// Copyright 2026 Scott Friedman.
// SPDX-License-Identifier: Apache-2.0

package burroughs

import (
	"context"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/scttfrdmn/burroughs/internal/text"
)

// handleIsolationComponent instantiates one component, $T, twice: as $a and as $b. Each instance mints a handle of
// three kinds and drops one by index:
//   - a waitable set (the async table);
//   - a stream's readable end (the async table);
//   - a host resource, the descriptor of the first preopen get-directories grants (the resource table).
//
// The top level exports $a's mints and both instances' drops, so an embedder can carry an index minted in $a to $b.
// $b mints nothing, so its tables hold no handle at any index.
//
// The resource is the host's because a guest cannot mint one of its own type yet: `resource.new` binds a refusing
// stub until #1251.
const handleIsolationComponent = `(component
  (type $types-t (instance (export "descriptor" (type (sub resource)))))
  (import "wasi:filesystem/types@0.3.0" (instance $types (type $types-t)))
  (alias export $types "descriptor" (type $descriptor))
  (type $pre-t (instance
    (alias outer 1 $descriptor (type $d))
    (export "descriptor" (type $d2 (eq $d)))
    (type $own (own $d2))
    (type $pair (tuple $own string))
    (type $list (list $pair))
    (export "get-directories" (func (result $list)))))
  (import "wasi:filesystem/preopens@0.3.0" (instance $pre (type $pre-t)))
  (alias export $pre "get-directories" (func $getdirs))
  (component $T
    (import "descriptor" (type $d (sub resource)))
    (type $own (own $d))
    (type $pair (tuple $own string))
    (type $list (list $pair))
    (import "get-directories" (func $getdirs (result $list)))
    (type $S (stream u8))
    ;; A bump allocator from 1024, for get-directories' list and its strings.
    (core module $mm
      (memory (export "m") 1)
      (global $heap (mut i32) (i32.const 1024))
      (func (export "realloc") (param i32 i32) (param $align i32) (param $size i32) (result i32) (local $p i32)
        (local.set $p (i32.and (i32.add (global.get $heap) (i32.sub (local.get $align) (i32.const 1)))
          (i32.sub (i32.const 0) (local.get $align))))
        (global.set $heap (i32.add (local.get $p) (local.get $size)))
        (local.get $p)))
    (core instance $mi (instantiate $mm))
    (alias core export $mi "m" (core memory $m))
    (alias core export $mi "realloc" (core func $realloc))
    (core func $getdirs-low (canon lower (func $getdirs) (memory $m) (realloc $realloc)))
    (canon waitable-set.new (core func $ws.new))
    (canon waitable-set.drop (core func $ws.drop))
    (canon stream.new $S (core func $s.new))
    (canon stream.drop-readable $S (core func $s.drop))
    (canon resource.drop $d (core func $r.drop))
    (core module $M
      (import "" "m" (memory 1))
      (import "" "getdirs" (func $getdirs (param i32)))
      (import "" "ws.new" (func $ws.new (result i32)))
      (import "" "ws.drop" (func $ws.drop (param i32)))
      (import "" "s.new" (func $s.new (result i64)))
      (import "" "s.drop" (func $s.drop (param i32)))
      (import "" "r.drop" (func $r.drop (param i32)))
      (func (export "mint-set") (result i32) (call $ws.new))
      (func (export "drop-set") (param i32) (call $ws.drop (local.get 0)))
      (func (export "mint-stream") (result i32) (i32.wrap_i64 (call $s.new)))
      (func (export "drop-stream") (param i32) (call $s.drop (local.get 0)))
      ;; The list lands at 0 (its pointer) and 4 (its length); the first pair's own<descriptor> is its first word.
      (func (export "mint-resource") (result i32)
        (call $getdirs (i32.const 0))
        (if (i32.eqz (i32.load (i32.const 4))) (then unreachable))
        (i32.load (i32.load (i32.const 0))))
      (func (export "drop-resource") (param i32) (call $r.drop (local.get 0)))
    )
    (core instance $m (instantiate $M (with "" (instance
      (export "m" (memory $m))
      (export "getdirs" (func $getdirs-low))
      (export "ws.new" (func $ws.new))
      (export "ws.drop" (func $ws.drop))
      (export "s.new" (func $s.new))
      (export "s.drop" (func $s.drop))
      (export "r.drop" (func $r.drop))
    ))))
    (func (export "mint-set") (result u32) (canon lift (core func $m "mint-set")))
    (func (export "drop-set") (param "i" u32) (canon lift (core func $m "drop-set")))
    (func (export "mint-stream") (result u32) (canon lift (core func $m "mint-stream")))
    (func (export "drop-stream") (param "i" u32) (canon lift (core func $m "drop-stream")))
    (func (export "mint-resource") (result u32) (canon lift (core func $m "mint-resource")))
    (func (export "drop-resource") (param "i" u32) (canon lift (core func $m "drop-resource")))
  )
  (instance $a (instantiate $T (with "descriptor" (type $descriptor)) (with "get-directories" (func $getdirs))))
  (instance $b (instantiate $T (with "descriptor" (type $descriptor)) (with "get-directories" (func $getdirs))))
  (func (export "a-mint-set") (alias export $a "mint-set"))
  (func (export "a-drop-set") (alias export $a "drop-set"))
  (func (export "b-drop-set") (alias export $b "drop-set"))
  (func (export "a-mint-stream") (alias export $a "mint-stream"))
  (func (export "a-drop-stream") (alias export $a "drop-stream"))
  (func (export "b-drop-stream") (alias export $b "drop-stream"))
  (func (export "a-mint-resource") (alias export $a "mint-resource"))
  (func (export "a-drop-resource") (alias export $a "drop-resource"))
  (func (export "b-drop-resource") (alias export $b "drop-resource"))
)`

// TestComponentAHandleMintedInOneInstanceTrapsInAnother is contract §6 R-4's per-instance isolation of handle tables,
// on the public path (X1c, #1613): a handle that instance A mints is live in A, and the same index presented to
// instance B traps, naming the index. It is asked of each of the three tables a guest mints into: a waitable set
// (R-5's per-instance object), a stream end, and a resource.
//
// Each row loads the component twice, because a trap locks the store (def:Store.lock_down): once to show the index
// is live in A, by dropping it there, and once to present it to B.
//
// NEUTER THIS by giving each nested instance its parent's tables (the walker's `async` and `hostRes`, made in
// internal/component's walkComponentIn) rather than its own, and every row's B drop returns instead of trapping.
// Run: all three rows fail so.
func TestComponentAHandleMintedInOneInstanceTrapsInAnother(t *testing.T) {
	wasm, err := text.EncodeComponent([]byte(handleIsolationComponent))
	if err != nil {
		t.Fatalf("encode: %v", err)
	}
	cfg := ComponentConfig{Preopens: []Preopen{{Host: t.TempDir(), Guest: "/"}}}
	for _, kind := range []string{"set", "stream", "resource"} {
		t.Run(kind, func(t *testing.T) {
			call := func(comp *Component, name string, args ...ComponentValue) ([]ComponentValue, error) {
				ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
				defer cancel()
				return comp.Call(ctx, name, args...)
			}
			mint := func(comp *Component) uint32 {
				t.Helper()
				res, err := call(comp, "a-mint-"+kind)
				idx, ok := firstU32(res)
				if err != nil || !ok {
					t.Fatalf("a-mint-%s: %v, %v; want one u32", kind, res, err)
				}
				return idx
			}

			// The control: the index A minted names a live handle in A.
			comp, err := cfg.LoadComponent(wasm)
			if err != nil {
				t.Fatalf("LoadComponent: %v", err)
			}
			idx := mint(comp)
			if _, derr := call(comp, "a-drop-"+kind, ComponentU32(idx)); derr != nil {
				t.Fatalf("a-drop-%s(%d): %v; the index A minted must be live in A", kind, idx, derr)
			}
			_ = comp.Close()

			// The clause: the same index presented to B traps, naming it.
			comp, err = cfg.LoadComponent(wasm)
			if err != nil {
				t.Fatalf("LoadComponent: %v", err)
			}
			defer func() { _ = comp.Close() }()
			idx = mint(comp)
			_, err = call(comp, "b-drop-"+kind, ComponentU32(idx))
			if err == nil {
				t.Fatalf("b-drop-%s(%d) returned; a handle A minted is not in B's table (R-4), so B's drop of "+
					"its index must trap", kind, idx)
			}
			if !strings.Contains(err.Error(), strconv.FormatUint(uint64(idx), 10)) {
				t.Errorf("b-drop-%s(%d): the trap does not name the index: %v", kind, idx, err)
			}
			t.Logf("b-drop-%s(%d): %v", kind, idx, err)
		})
	}
}
