// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build race

package burroughs_test

// raceBuild reports a `-race` build. C8's release witness reads it to leave its one-agent row out under `-race`, for
// the reason its doc comment states (#1579). It is a row left out, not a skip: CI sets BURROUGHS_NO_SKIP=1, which
// revokes every licensed skip, and every plain lane runs the row.
const raceBuild = true
