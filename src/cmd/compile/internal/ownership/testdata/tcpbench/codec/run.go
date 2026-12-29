// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package codec

// Size returns the decoded length of a stream of six-bit symbols
// with two-bit repeat counts. left carries an unfinished run.
func Size[T ~byte](p []T, left uint) int {
	if left != 0 {
		return 1 + Size(p, left-1)
	}
	if len(p) == 0 {
		return 0
	}
	return Size(p[1:], uint(p[0]&3)+1)
}

// Histogram counts encoded symbols and their decoded widths by repeat count.
func Histogram[T ~byte](p []T) (int, int) {
	var bins [8]int
	for _, v := range p {
		k := int(v&1) * 2
		if v&2 != 0 {
			k += 4
		}
		symbols, size := &bins[k], &bins[k+1]
		*symbols++
		*size += int(v&3) + 1
	}
	return bins[0] + bins[2] + bins[4] + bins[6], bins[1] + bins[3] + bins[5] + bins[7]
}
