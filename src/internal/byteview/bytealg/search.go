// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std || goownership

// Package bytealg provides the checked implementation of internal/bytealg.
// Its callers use the same read-only byte views as bytes and strings. The
// runtime keeps its own assembly, CPU feature probes and private symbols.
package bytealg

import "internal/byteview"

func Equal(a, b []byte) bool        { return byteview.Equal(string(a), string(b)) }
func Compare(a, b []byte) int       { return byteview.Compare(string(a), string(b)) }
func CompareString(a, b string) int { return byteview.Compare(a, b) }

func Count(b []byte, c byte) int       { return byteview.CountByte(string(b), c) }
func CountString(s string, c byte) int { return byteview.CountByte(s, c) }

func IndexByte(b []byte, c byte) int           { return byteview.IndexByte(string(b), c) }
func IndexByteString(s string, c byte) int     { return byteview.IndexByte(s, c) }
func LastIndexByte(b []byte, c byte) int       { return byteview.LastIndexByte(string(b), c) }
func LastIndexByteString(s string, c byte) int { return byteview.LastIndexByte(s, c) }

// These are search strategy thresholds. byteview itself chooses when
// to switch from short comparisons to rolling hashes.
const MaxBruteForce = 64

var MaxLen = 32

func Cutover(n int) int           { return (n + 16) / 8 }
func Index(a, b []byte) int       { return byteview.Index(string(a), string(b)) }
func IndexString(a, b string) int { return byteview.Index(a, b) }

func IndexRabinKarp[T string | []byte](s, sep T) int {
	return byteview.Index(string(s), string(sep))
}

func LastIndexRabinKarp[T string | []byte](s, sep T) int {
	return byteview.LastIndex(string(s), string(sep))
}

// MakeNoZero permits unspecified contents. Use a regular owner so
// the allocation follows the same lifetime rules as any other slice.
func MakeNoZero(n int) []byte { return make([]byte, n) }
