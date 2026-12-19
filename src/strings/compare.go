// Copyright 2015 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.std

package strings

import "internal/bytealg"

// Compare returns -1 if a < b, 0 if a == b, and +1 if a > b.
// Use it for three-way comparisons such as [slices.SortFunc].
// For a single comparison the built-in operators are usually
// clearer and always faster.
func Compare(a, b string) int {
	return bytealg.CompareString(a, b)
}
