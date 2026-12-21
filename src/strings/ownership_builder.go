// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package strings

import "unicode/utf8"

// A Builder accumulates bytes. Its zero value is ready for use.
// The ownership checker requires one local receiver and forbids copies.
type Builder struct {
	buf []byte
}

// Len returns the number of accumulated bytes.
func (b *Builder) Len() int { return len(b.buf) }

// Reset discards the contents. Previously returned strings own their
// bytes, so the private backing array can be reused.
func (b *Builder) Reset() { b.buf = b.buf[:0] }

// String returns a snapshot of the accumulated bytes.
func (b *Builder) String() string { return string(b.buf) }

// Write appends p and returns len(p), nil.
func (b *Builder) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	return len(p), nil
}

// WriteString appends s and returns len(s), nil.
func (b *Builder) WriteString(s string) (int, error) {
	b.buf = append(b.buf, s...)
	return len(s), nil
}

// WriteByte appends c and returns nil.
func (b *Builder) WriteByte(c byte) error {
	b.buf = append(b.buf, c)
	return nil
}

// WriteRune appends the UTF-8 encoding of r. It returns the number of
// bytes written and a nil error.
func (b *Builder) WriteRune(r rune) (int, error) {
	n := len(b.buf)
	b.buf = utf8.AppendRune(b.buf, r)
	return len(b.buf) - n, nil
}

// Grow reserves space for another n bytes. The backing slice is private
// and String returns a snapshot, so its unused capacity is unobservable.
// A negative count panics before the buffer changes.
func (b *Builder) Grow(n int) {
	b.buf = append(b.buf, make([]byte, n)...)[:len(b.buf)]
}
