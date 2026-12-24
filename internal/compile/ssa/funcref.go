// Copyright 2020-2023 wazero authors. Licensed under the Apache License, Version 2.0.
// Modified for Burroughs from wazero v1.12.0, internal/engine/wazevo/ssa/funcref.go: the build constraint and
// the import paths are changed, and it is formatted by gofumpt. Further changes, where there are
// any, are marked in place.

//go:build burroughs_compiler

package ssa

import "fmt"

// FuncRef is a unique identifier for a function of the frontend,
// and is used to reference the function in function call.
type FuncRef uint32

// String implements fmt.Stringer.
func (r FuncRef) String() string {
	return fmt.Sprintf("f%d", r)
}
