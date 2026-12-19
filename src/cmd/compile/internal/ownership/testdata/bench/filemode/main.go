// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "io/fs"

func main() {
	total := 0
	for i := range 1 << 16 {
		flags := fs.FileMode(i&8191) << 19
		m := flags | fs.FileMode(i&511)
		s := m.String()
		total += len(s)
	}
	// All 13 flags occur in half the masks. Each all-zero mask
	// contributes a dash, and every record ends in nine permission bits.
	if total == (13<<15)+8+(9<<16) {
		println("ok")
	}
}
