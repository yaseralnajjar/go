// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package slices

import (
	"cmp"
	"math/bits"
)

// Sort sorts a slice of any ordered type in ascending order.
// When sorting floating-point numbers, NaNs are ordered before other values.
func Sort[S ~[]E, E cmp.Ordered](x S) {
	n := len(x)
	if n < 2 {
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

	// Twice the word size fits in a byte, even for the largest slice.
	introsort(x, uint8(2*bits.Len(uint(n))))
}

// introsort bounds both the number of active frames and the work on
// bad partitions. Each recursive edge decreases depth. Each subproblem
// borrows only the elements on one side of the final pivot position.
func introsort[E cmp.Ordered](x []E, depth uint8) {
	n := len(x)
	const maxInsertion = 12
	if n <= maxInsertion {
		for i := 1; i < n; i++ {
			for j := i; j > 0 && cmp.Less(x[j], x[j-1]); j-- {
				x[j], x[j-1] = x[j-1], x[j]
			}
		}
		return
	}

	if depth == 0 {
		heapSortOrdered(x)
		return
	}

	// Place the median of the first, middle and last elements at x[0].
	last := n - 1
	mid := n / 2
	if cmp.Less(x[mid], x[0]) {
		x[0], x[mid] = x[mid], x[0]
	}
	if cmp.Less(x[last], x[mid]) {
		x[mid], x[last] = x[last], x[mid]
	}
	if cmp.Less(x[0], x[mid]) {
		x[0], x[mid] = x[mid], x[0]
	}

	// x[1:i] is at most the pivot and x[j+1:] is at least the pivot.
	// Advance both indices on equality so even duplicate keys make progress.
	i, j := 1, last
	for {
		for i <= j && cmp.Less(x[i], x[0]) {
			i++
		}
		for i <= j && cmp.Less(x[0], x[j]) {
			j--
		}
		if i > j {
			break
		}
		x[i], x[j] = x[j], x[i]
		i++
		j--
	}
	x[0], x[j] = x[j], x[0]

	introsort(x[:j], depth-1)
	introsort(x[j+1:], depth-1)
}

func heapSortOrdered[E cmp.Ordered](x []E) {
	n := len(x)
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
		for {
			child := 2*i + 1
			// The child must follow its parent, even if 2*i+1 wrapped.
			if child <= i || child >= n {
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
