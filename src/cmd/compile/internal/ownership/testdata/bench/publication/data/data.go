// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Package data defines the immutable record exchanged by the workers.
package data

type Sample[T any] struct {
	Index int
	Pair  [2]T
}
