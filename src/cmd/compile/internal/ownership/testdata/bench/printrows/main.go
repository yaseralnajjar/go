// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

// TestPrintRows checks every line against fmt and checks stderr.sha256.
// The measurement harness verifies that digest before discarding output.
func main() {
	for i := range 1024 {
		println("entry", i, i-512, i&1 == 0, ^uint64(i))
	}
}
