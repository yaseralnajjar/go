// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

// Package ownership provides compile-time obligations for the checked
// standard library.
package ownership

// Field kinds, shared with the compiler's static field projection.
const (
	Signed = iota + 1
	Unsigned
	Boolean
)

// NumField returns the number of fields visible under the same
// selection rules as Field.
//
//go:noescape
func NumField(v any, spec string) int

// Field returns the label, option bits, kind and value of the exported
// scalar field at index i in declaration order. The literal spec lists
// the tag key followed by comma-separated options. The first option
// has bit 0. A tag of "-" excludes the field. Missing names default to
// the Go field name. An out-of-range index returns four zero values.
//
// The compiler resolves a unique set of simple labels for the concrete
// type or rejects the call. Integer values convert to uint64. Booleans
// map false to 0 and true to 1.
//
//go:noescape
func Field(v any, spec string, i int) (string, uint64, int, uint64)

// Unreachable requires specialization to eliminate the enclosing
// case. A remaining call is a compile-time error with the supplied
// diagnostic. It has no runtime implementation.
//
//go:noescape
func Unreachable(reason string)
