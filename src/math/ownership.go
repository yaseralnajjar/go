// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package math

// The compiler uses the same bit-preserving operations as for scalar
// channel payloads. No address of the argument escapes into Go code.

// Float32bits returns the IEEE 754 binary representation of f.
//
//go:noescape
func Float32bits(f float32) uint32

// Float32frombits returns the float32 with IEEE 754 binary representation b.
//
//go:noescape
func Float32frombits(b uint32) float32

// Float64bits returns the IEEE 754 binary representation of f.
//
//go:noescape
func Float64bits(f float64) uint64

// Float64frombits returns the float64 with IEEE 754 binary representation b.
//
//go:noescape
func Float64frombits(b uint64) float64
