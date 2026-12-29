// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package list

type Node[T any] struct {
	Value T
	Next  *Node[T]
}

func Push[T any](head *Node[T], v T) *Node[T] {
	return &Node[T]{Value: v, Next: head}
}
