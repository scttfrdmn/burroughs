// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/backend/isa/amd64/ext.go: the build constraint and
// the import paths are changed, and it is formatted by gofumpt. Further changes, where there are
// any, are marked in place.

//go:build burroughs_compiler

package amd64

// extMode represents the mode of extension in movzx/movsx.
type extMode byte

const (
	// extModeBL represents Byte -> Longword.
	extModeBL extMode = iota
	// extModeBQ represents Byte -> Quadword.
	extModeBQ
	// extModeWL represents Word -> Longword.
	extModeWL
	// extModeWQ represents Word -> Quadword.
	extModeWQ
	// extModeLQ represents Longword -> Quadword.
	extModeLQ
)

// String implements fmt.Stringer.
func (e extMode) String() string {
	switch e {
	case extModeBL:
		return "bl"
	case extModeBQ:
		return "bq"
	case extModeWL:
		return "wl"
	case extModeWQ:
		return "wq"
	case extModeLQ:
		return "lq"
	default:
		panic("BUG: invalid ext mode")
	}
}
