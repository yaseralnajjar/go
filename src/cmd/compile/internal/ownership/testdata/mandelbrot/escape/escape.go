// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package escape computes escape times in the complex plane.
package escape

// Shade reports how long the orbit of zero under z -> z² + c stays
// inside the disk of radius two. A point still inside at the iteration
// limit is black.
func Shade(realPart, imagPart float64) byte {
	var x, y float64
	n := 1
	for ; x*x+y*y <= 4; n++ {
		if n == 256 {
			return 0
		}
		x, y = x*x-y*y+realPart, 2*x*y+imagPart
	}
	return byte(256 - n)
}
