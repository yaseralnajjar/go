// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package slices

import "cmp"

// Sort sorts a slice of any ordered type in ascending order.
// When sorting floating-point numbers, NaNs are ordered before other values.
//
// Use the nonrecursive fallback from Go's sorting algorithm. Keep all
// offsets relative to a single borrowed header. Storage stays constant
// and worst-case work is O(n log n), even for adversarial input.
func Sort[S ~[]E, E cmp.Ordered](x S) {
	n := len(x)
	if n < 2 {
		return
	}
	const maxInsertion = 12
	if n <= maxInsertion {
		for i := 1; i < n; i++ {
			for j := i; j > 0 && cmp.Less(x[j], x[j-1]); j-- {
				x[j], x[j-1] = x[j-1], x[j]
			}
		}
		return
	}

	// Handle monotone runs in linear time.
	up, down := true, true
	for i := 1; i < n; i++ {
		if cmp.Less(x[i], x[i-1]) {
			up = false
		} else if cmp.Less(x[i-1], x[i]) {
			down = false
		}
		if !up && !down {
			break
		}
	}
	if up {
		return
	}
	if down {
		Reverse(x)
		return
	}

	// First build a max heap bottom up. Once the root is reached,
	// move the maximum into the sorted suffix and restore the heap.
	root := n / 2
	for n > 1 {
		if root > 0 {
			root--
		} else {
			n--
			x[0], x[n] = x[n], x[0]
		}
		i := root
		for i >= 0 && i < n {
			child := 2*i + 1
			// A wrapped child index is negative and has no successor.
			if child <= 0 || child >= n {
				break
			}
			if child+1 < n && cmp.Less(x[child], x[child+1]) {
				child++
			}
			if !cmp.Less(x[i], x[child]) {
				break
			}
			x[i], x[child] = x[child], x[i]
			i = child
		}
	}
}
