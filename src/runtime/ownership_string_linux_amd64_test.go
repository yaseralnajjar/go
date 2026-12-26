// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime_test

import (
	"bytes"
	"runtime"
	"strings"
	"testing"
	"unsafe"
)

// The byte source, its snapshot and each concatenation have independent
// lifetimes. Include allocator boundaries and a single nonempty operand.
func TestOwnershipStringStorage(t *testing.T) {
	beforeC, beforeP := runtime.OwnershipPoolBits()
	for _, size := range []int{0, 1, 63, 64, 65, 255, 256, 257, 4095, 4096, 4097, 8191, 8192, 8193, 65536} {
		b := bytes.Repeat([]byte{0xfa}, size)
		if size > 1 {
			b[size/2] = 0
		}
		want := string(b)
		s := runtime.OwnershipBytesString(b)
		clear(b)
		if s != want {
			t.Fatalf("snapshot changed for %d bytes", size)
		}
		x := runtime.OwnershipConcat([]string{"", s, ""})
		y := runtime.OwnershipConcat([]string{s, ".", x})
		if size > 0 && unsafe.StringData(s) == unsafe.StringData(x) {
			t.Fatalf("shared storage for %d bytes", size)
		}
		runtime.OwnershipFreeString(s)
		if x != want {
			t.Fatalf("copy changed for %d bytes", size)
		}
		runtime.OwnershipFreeString(x)
		if y != want+"."+want {
			t.Fatalf("joined copy changed for %d bytes", size)
		}
		runtime.OwnershipFreeString(y)
		if cells, pages := runtime.OwnershipPoolBits(); cells != beforeC || pages != beforeP {
			t.Fatalf("unreleased storage at %d bytes", size)
		}
	}
}

func FuzzOwnershipStrings(f *testing.F) {
	f.Add([]byte("a\x00b\xff"), uint16(2))
	f.Add([]byte{}, uint16(0))
	f.Add(bytes.Repeat([]byte{1}, 8193), uint16(8192))
	f.Fuzz(func(t *testing.T, data []byte, mid uint16) {
		if len(data) > 1<<16 {
			return
		}
		at := int(mid) % (len(data) + 1)
		parts := []string{"", string(data[:at]), "", string(data[at:]), string(data[:at]), ""}
		got := runtime.OwnershipConcat(parts)
		defer runtime.OwnershipFreeString(got)
		if got != strings.Join(parts, "") {
			t.Fatalf("mismatched concatenation for %d bytes at %d", len(data), at)
		}
	})
}

// Taking a complete allocation cancels the pending slice release.
// Below the private mapping threshold a partial result always copies.
func TestOwnershipTakeString(t *testing.T) {
	beforeC, beforeP := runtime.OwnershipPoolBits()
	for _, n := range []int{1, 63, 64, 65, 255, 256, 257, 4095, 4096, 4097, 8192, 8193, 65536} {
		base := runtime.OwnershipAlloc(uintptr(n))
		b := unsafe.Slice((*byte)(base), n)
		for i := range b {
			b[i] = byte(i + 1)
		}
		for _, src := range [][]byte{nil, b[:0], b[:n-1], b[1:], bytes.Repeat([]byte{'x'}, n)} {
			s, p, size := runtime.OwnershipTakeString(src, base, uintptr(n))
			if p != base || size != uintptr(n) || s != string(src) || len(s) > 0 && unsafe.StringData(s) == unsafe.SliceData(src) {
				t.Fatalf("copy of %d bytes with %d-byte record: base %p, size %d", len(src), n, p, size)
			}
			runtime.OwnershipFreeString(s)
		}
		want := string(b)
		s, p, size := runtime.OwnershipTakeString(b, base, uintptr(n))
		if p != nil || size != 0 || unsafe.StringData(s) != unsafe.SliceData(b) || s != want {
			t.Fatalf("transfer of %d bytes: base %p, size %d", n, p, size)
		}
		runtime.OwnershipFreeString(s)
		if c, p := runtime.OwnershipPoolBits(); c != beforeC || p != beforeP {
			t.Fatalf("unreleased storage after %d bytes", n)
		}
	}
}

// A transfer consumes the whole release obligation. A copy leaves it
// untouched, even if the input is a shifted or clipped view. Exercise
// both pool spans and mappings without assuming that mremap succeeds.
func FuzzOwnershipStringTransfer(f *testing.F) {
	const span = uint32(runtime.OwnershipSpanBytes)
	const page = uint32(runtime.OwnershipPageBytes)
	for _, n := range []uint32{1, 64, page, page + 1, span, span + 1, 2 * span} {
		for _, size := range []uint32{0, page, page + 1, n - 1, n} {
			f.Add(n, size, false)
		}
		f.Add(n, n-1, true)
	}
	f.Fuzz(func(t *testing.T, n, size uint32, shift bool) {
		if n == 0 || n > 2*span || size > n || shift && size == n {
			return
		}
		base := runtime.OwnershipMakeBytes(uintptr(n))
		b := unsafe.Slice((*byte)(base), n)
		if shift {
			b = b[1:]
		}
		b = b[:size:size]
		for i := range b {
			b[i] = byte(i*31 + 7)
		}
		s, p, left := runtime.OwnershipTakeString(b, base, uintptr(n))
		if p != nil {
			if p != base || left != uintptr(n) || size == n || size != 0 && unsafe.StringData(s) == unsafe.SliceData(b) {
				t.Fatalf("invalid copy %d/%d, shifted %t, remaining %d", size, n, shift, left)
			}
			clear(b)
			runtime.OwnershipFree(p, left)
		} else if left != 0 || shift || size == 0 || size < n && (n <= span || size <= page) {
			t.Fatalf("invalid transfer %d/%d, shifted %t, remaining %d", size, n, shift, left)
		}
		defer runtime.OwnershipFreeString(s)
		if len(s) != int(size) {
			t.Fatalf("length %d, want %d", len(s), size)
		}
		for i := range len(s) {
			if s[i] != byte(i*31+7) {
				t.Fatalf("byte %d changed after transfer", i)
			}
		}
	})
}
