// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ld

import "testing"

func TestOwnershipMapCalls(t *testing.T) {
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
