// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.std

package bytes

import "unicode/utf8"

// A Buffer is a variable-sized buffer of bytes. Its zero value is ready for use.
// The ownership checker requires an uncopied local receiver.
type Buffer struct {
	buf []byte
}

// Bytes returns a slice of the unread bytes. The slice aliases the
// buffer and is valid only until the next buffer modification.
func (b *Buffer) Bytes() []byte { return b.buf }

// Len returns the number of accumulated bytes.
func (b *Buffer) Len() int { return len(b.buf) }

// Reset discards the contents. It retains the underlying storage
// for use by future writes.
func (b *Buffer) Reset() { b.buf = b.buf[:0] }

// String returns a snapshot of the accumulated bytes.
func (b *Buffer) String() string { return string(b.buf) }

// Write appends p and returns len(p), nil.
func (b *Buffer) Write(p []byte) (int, error) {
	b.buf = append(b.buf, p...)
	return len(p), nil
}

// WriteString appends s and returns len(s), nil.
func (b *Buffer) WriteString(s string) (int, error) {
	b.buf = append(b.buf, s...)
	return len(s), nil
}

// WriteByte appends c and returns nil.
func (b *Buffer) WriteByte(c byte) error {
	b.buf = append(b.buf, c)
	return nil
}

// WriteRune appends the UTF-8 encoding of r. It returns the number of
// bytes written and a nil error.
func (b *Buffer) WriteRune(r rune) (int, error) {
	n := len(b.buf)
	b.buf = utf8.AppendRune(b.buf, r)
	return len(b.buf) - n, nil
}
