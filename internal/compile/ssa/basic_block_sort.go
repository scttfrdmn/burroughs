// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/ssa/basic_block_sort.go: the build constraint and
// the import paths are changed, and it is formatted by gofumpt. Further changes, where there are
// any, are marked in place.

//go:build burroughs_compiler

package ssa

import (
	"slices"
)

func sortBlocks(blocks []*basicBlock) {
	slices.SortFunc(blocks, func(i, j *basicBlock) int {
		jIsReturn := j.ReturnBlock()
		iIsReturn := i.ReturnBlock()
		if iIsReturn && jIsReturn {
			return 0
		}
		if jIsReturn {
			return 1
		}
		if iIsReturn {
			return -1
		}
		iRoot, jRoot := i.rootInstr, j.rootInstr
		if iRoot == nil && jRoot == nil { // For testing.
			return 0
		}
		if jRoot == nil {
			return 1
		}
		if iRoot == nil {
			return -1
		}
		return i.rootInstr.id - j.rootInstr.id
	})
}
