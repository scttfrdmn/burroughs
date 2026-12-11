// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build (unix || windows) && !burroughs_noreserve

package burroughs_test

// fallbackBuild is false on the reservation path. It is the exclusive complement of `fallbackbuild_fallback_test.go`,
// so exactly one of the two is ever compiled and the constant can never be undefined.
const fallbackBuild = false
