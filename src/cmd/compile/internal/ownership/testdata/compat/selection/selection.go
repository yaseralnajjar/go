// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package selection exercises borrowers and local recursive storage
// through generic functions instantiated by an importing package.
package selection

import "golang.org/x/exp/constraints"

func Split[T constraints.Integer](a, b *T, values []T) {
	for i, v := range values {
		p := a
		if i&1 != 0 {
			p = b
		}
		*p += v
	}
}

type link[T constraints.Integer] struct {
	item *T
	next *link[T]
}

func cell[T constraints.Integer](v T) *T { return new(v) }

func Sum[T constraints.Integer](a, b T, n int) T {
	var sum T
	for i := range n {
		head := &link[T]{cell(T(i)), nil}
		head = &link[T]{cell(a), &link[T]{cell(b), head}}
		for head != nil {
			sum += *head.item
			head = head.next
		}
	}
	return sum
}
