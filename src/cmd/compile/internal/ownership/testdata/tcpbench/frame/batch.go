// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package frame keeps the borrowed input and the owned work area together.
package frame

type Batch[T any] struct {
	Input     []T
	Output    []T
	Processed *int
}

func New[T any](input []T, size int) *Batch[T] {
	return &Batch[T]{Input: input, Output: make([]T, size), Processed: new(int)}
}

func Source[T any](b *Batch[T]) []T      { return b.Input }
func Destination[T any](b *Batch[T]) []T { return b.Output }
