// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build burroughs_compiler

package amd64

// CPUFeatures is the set of CPU features the backend reads or requires, from Burroughs's own CPUID read
// (cpuid_amd64.s). It replaces wazero's platform.CpuFeatures, which reads golang.org/x/sys/cpu, a dependency
// the engine's go.mod does not take (ADR 0205).
type CPUFeatures uint8

const (
	// FeatureSSE41 is SSE4.1: ROUNDSS and ROUNDSD, which ceil, floor, trunc and nearest emit with no
	// fallback. Required.
	FeatureSSE41 CPUFeatures = 1 << iota
	// FeaturePOPCNT is POPCNT, which popcnt emits with no fallback. Required. wazero does not check it.
	FeaturePOPCNT
	// FeatureBMI1 is BMI1, whose TZCNT ctz emits where it is present, and BSF with a fix-up where not.
	FeatureBMI1
	// FeatureLZCNT is LZCNT, which clz emits where it is present, and BSR with a fix-up where not.
	FeatureLZCNT
)

// Has reports whether every feature in x is in f.
func (f CPUFeatures) Has(x CPUFeatures) bool { return f&x == x }

// Features is this CPU's, read once at initialisation. A test may replace it before a backend is
// constructed, so the decline and the fallbacks run on a CPU that has every feature.
var Features = readFeatures()

// Missing names the first feature the backend requires that f lacks, or is empty when f has them all.
// A module the tier would otherwise compile is declined `cpu` when it is not empty.
func Missing(f CPUFeatures) string {
	switch {
	case !f.Has(FeatureSSE41):
		return "SSE4.1"
	case !f.Has(FeaturePOPCNT):
		return "POPCNT"
	default:
		return ""
	}
}
