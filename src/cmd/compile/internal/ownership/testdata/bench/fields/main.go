// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "bytes"

// Parse a fixed-width station number, a label and a reading. The label
// can contain separators, so search for its end from the right.
func read(line, sep []byte) int {
	id, tail, ok := bytes.Cut(line, sep)
	if !ok || len(id) != 2 {
		return -1
	}
	label, reading, found := bytes.CutLast(tail, sep)
	if !found || len(label) == 0 || len(reading) != 1 {
		return -1
	}
	return (int(id[0])-'0')*100 + (int(id[1])-'0')*10 + int(reading[0]) - '0'
}

func main() {
	line := []byte{'4', '2', ':', 't', ':', 'a', ':', '0'}
	sep := []byte{':'}
	total := 0
	for i := range 65536 {
		line[7] = '0' + byte(i&7)
		total += read(line, sep)
	}
	if total == 65536*420+8192*28 {
		println("ok")
	}
}
