// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build burroughs_compiler && !amd64

package amd64

// readFeatures reports no features on a CPU that is not amd64, where the backend's code never runs.
func readFeatures() CPUFeatures { return 0 }
