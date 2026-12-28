// Copyright 2026 Scott Friedman. SPDX-License-Identifier: Apache-2.0

//go:build burroughs_compiler

package amd64

// cpuid runs the CPUID instruction for leaf and sub-leaf sub (cpuid_amd64.s).
func cpuid(leaf, sub uint32) (eax, ebx, ecx, edx uint32)

// readFeatures reads the features CPUFeatures names from CPUID. Leaf 7 and extended leaf 0x80000001 are
// read only where the maximum leaf the CPU reports reaches them.
func readFeatures() CPUFeatures {
	var f CPUFeatures
	maxLeaf, _, _, _ := cpuid(0, 0)
	if maxLeaf < 1 {
		return 0
	}
	_, _, ecx1, _ := cpuid(1, 0)
	if ecx1&(1<<19) != 0 {
		f |= FeatureSSE41
	}
	if ecx1&(1<<23) != 0 {
		f |= FeaturePOPCNT
	}
	if maxLeaf >= 7 {
		if _, ebx7, _, _ := cpuid(7, 0); ebx7&(1<<3) != 0 {
			f |= FeatureBMI1
		}
	}
	if maxExt, _, _, _ := cpuid(0x80000000, 0); maxExt >= 0x80000001 {
		// LZCNT is extended leaf 0x80000001's ECX bit 5, which AMD names ABM.
		if _, _, ecx, _ := cpuid(0x80000001, 0); ecx&(1<<5) != 0 {
			f |= FeatureLZCNT
		}
	}
	return f
}
