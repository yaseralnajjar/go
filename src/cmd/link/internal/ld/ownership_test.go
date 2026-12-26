// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import "testing"

func TestOwnershipMapCalls(t *testing.T) {
	const copyMap = "runtime.ownershipIntMapCopy"
	if !ownershipMapEntry(copyMap) {
		t.Fatal("missing integer map copy")
	}
	for _, kind := range []string{"Int", "String", "IntPointer", "StringPointer"} {
		for _, op := range []string{"Load", "Next", "Store", "Delete", "Clear", "Copy"} {
			to := "runtime.ownership" + kind + "Map" + op
			want := kind == "Int" && (op == "Next" || op == "Store")
			if ownershipIndexCall(copyMap, to) != want || ownershipIndexCall(to, copyMap) {
				t.Errorf("invalid copy edge involving %s", to)
			}
		}
	}

	const value = "runtime.ownershipPointerMapValue"
	if !ownershipMapEntry(value) {
		t.Fatal("missing pointer map value operation")
	}
	for _, kind := range []string{"Int", "String"} {
		owner := "runtime.ownership" + kind + "PointerMap"
		index := "runtime.ownership" + kind + "Map"
		if !ownershipMapEntry(index + "Next") {
			t.Errorf("missing %s iterator", kind)
		}
		for _, op := range []string{"Load", "Pin", "Store", "Delete", "Clear"} {
			from := owner + op
			if !ownershipMapEntry(from) {
				t.Errorf("missing %s", from)
			}
			if op == "Pin" {
				for _, other := range []string{"Int", "String"} {
					for _, action := range []string{"Load", "Next", "Store", "Delete", "Clear", "Copy"} {
						to := "runtime.ownership" + other + "Map" + action
						if ownershipIndexCall(from, to) != (kind == other && action == "Load") {
							t.Errorf("unexpected pin policy for %s to %s", from, to)
						}
					}
				}
			}
			if got := ownershipIndexCall(from, value); got != (op == "Load") {
				t.Errorf("%s may resolve a slot: %t", from, got)
			}
			if ownershipIndexCall(from, index+"Next") || ownershipIndexCall(index+"Next", value) {
				t.Errorf("unexpected iterator call involving %s", from)
			}
		}
	}
}

// Changing the comparison register, the offset, the condition, the
// target or a byte of padding must invalidate the stack proof.
func TestOwnershipStackGuard(t *testing.T) {
	for n, pad := range [][]byte{
		nil, {0x90}, {0x66, 0x90}, {0x0f, 0x1f, 0}, {0x0f, 0x1f, 0x40, 0}, {0x0f, 0x1f, 0x44, 0, 0},
	} {
		code := []byte{0x49, 0x3b, 0x66, 24, 0x73, byte(5 + n)}
		code = append(code, pad...)
		call := len(code)
		code = append(code, 0xe8, 0, 0, 0, 0)
		if !ownershipStackGuard(code, call) {
			t.Fatalf("rejected %x", code)
		}
		for i := 0; i <= call; i++ {
			for bit := byte(1); bit != 0; bit <<= 1 {
				code[i] ^= bit
				if ownershipStackGuard(code, call) {
					t.Fatalf("accepted bit change at %d in %x", i, code)
				}
				code[i] ^= bit
			}
		}
		for i := range len(code) {
			if ownershipStackGuard(code[:i], call) {
				t.Fatalf("accepted truncated %x", code[:i])
			}
		}
		for _, off := range []int{-1, 0, call - 1, call + 1, len(code)} {
			if ownershipStackGuard(code, off) {
				t.Fatalf("accepted offset %d in %x", off, code)
			}
		}
	}
}
