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
