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
		for _, op := range []string{"Load", "Store", "Delete", "Clear"} {
			from := owner + op
			if got := ownershipIndexCall(from, value); got != (op == "Load") {
				t.Errorf("%s may resolve a slot: %t", from, got)
			}
			if ownershipIndexCall(from, index+"Next") || ownershipIndexCall(index+"Next", value) {
				t.Errorf("unexpected iterator call involving %s", from)
			}
		}
	}
}
