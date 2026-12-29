// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package goobj

import "testing"

func TestOwnershipReturnLeaf(t *testing.T) {
	if returnsOnly("amd64", nil) || returnsOnly("arm64", []byte{0xc3}) {
		t.Fatal("accepted empty or wrong-architecture body")
	}
	for op := range 256 {
		if returnsOnly("amd64", []byte{byte(op)}) != (op == 0xc3) {
			t.Fatalf("single instruction %x", op)
		}
		if returnsOnly("amd64", []byte{byte(op), 1, 0xcc, 0xc3}) != (op == 0xeb) {
			t.Fatalf("branch instruction %x", op)
		}
	}
	// Check the complete short displacement domain, including the
	// first distance that would wrap into a backwards jump.
	for n := range 257 {
		body := make([]byte, n+3)
		body[0] = 0xeb
		for d := range 256 {
			body[1] = byte(d)
			body[n+2] = 0xc3
			if returnsOnly("amd64", body) != (d == n && d < 128) {
				t.Fatalf("length %d, displacement %d", n, d)
			}
			body[n+2] = 0
			if returnsOnly("amd64", body) {
				t.Fatalf("missing return at length %d, displacement %d", n, d)
			}
		}
	}
}
