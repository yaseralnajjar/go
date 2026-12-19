// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

package runtime

import "unsafe"

// Every nonempty result has its own storage even when just one operand
// is nonempty. The compiler can therefore drop it independently of both inputs.
//
//go:nosplit
func ownershipConcat(parts []string) string {
	var n uintptr
	for _, part := range parts {
		if uintptr(len(part)) > maxAlloc-n {
			ownershipFatal()
		}
		n += uintptr(len(part))
	}
	if n == 0 {
		return ""
	}
	p := ownershipAlloc(n)
	var offset uintptr
	for _, part := range parts {
		if len(part) != 0 {
			memmove(unsafe.Add(p, offset), unsafe.Pointer(unsafe.StringData(part)), uintptr(len(part)))
			offset += uintptr(len(part))
		}
	}
	s := stringStruct{p, int(n)}
	return *(*string)(unsafe.Pointer(&s))
}

//go:nosplit
func ownershipBytesString(b []byte) string {
	if len(b) == 0 {
		return ""
	}
	p := ownershipAlloc(uintptr(len(b)))
	memmove(p, unsafe.Pointer(unsafe.SliceData(b)), uintptr(len(b)))
	s := stringStruct{p, len(b)}
	return *(*string)(unsafe.Pointer(&s))
}

//go:nosplit
func ownershipFreeString(s string) {
	if len(s) != 0 {
		ownershipFree(unsafe.Pointer(unsafe.StringData(s)), uintptr(len(s)))
	}
}

// The caller is about to release storage and return the result. A string
// stores no capacity, so it can take over only a complete allocation.
// A nil base denotes stack storage. A short result cannot own the unused
// tail, even when it fits in the same size class.
//
//go:nosplit
func ownershipTakeString(b []byte, storage *ownershipSliceStorage) string {
	if len(b) == 0 || storage.bytes != uintptr(len(b)) || unsafe.Pointer(storage.base) != unsafe.Pointer(unsafe.SliceData(b)) {
		return ownershipBytesString(b)
	}
	s := stringStruct{unsafe.Pointer(storage.base), len(b)}
	*storage = ownershipSliceStorage{}
	return *(*string)(unsafe.Pointer(&s))
}

// The caller owns this exact array. Its elements borrow immutable bytes.
// Copy both header words into private storage without a GC write barrier.
//
//go:nosplit
func ownershipStoreString(a slice, i int, s string) {
	if uint(i) >= uint(a.len) {
		ownershipFatal()
		return
	}
	const width = unsafe.Sizeof(s)
	memmove(add(a.array, uintptr(i)*width), unsafe.Pointer(&s), width)
}

// Returning a prefix preserves both the allocation base and capacity.
//
//go:nosplit
func ownershipFreeList(a slice) {
	if a.cap != 0 {
		ownershipFree(a.array, uintptr(a.cap)*unsafe.Sizeof(""))
	}
}

// The longest unsigned decimal has 20 digits. The most negative signed
// value needs 19 digits and a minus sign. Reserve a final byte for the
// optional newline and submit the whole number in one synchronous write.
//
//go:nosplit
func ownershipWriteInt(v uint64, signed, newline bool) {
	var buf [32]byte
	neg := signed && int64(v) < 0
	if neg {
		v = -v
	}
	const last = len(buf) - 1
	i, end := last, last
	if newline {
		buf[last] = '\n'
		end++
	}
	for {
		i--
		buf[i&last] = '0' + byte(v%10)
		v /= 10
		if v == 0 {
			break
		}
	}
	if neg {
		i--
		buf[i&last] = '-'
	}
	s := stringStruct{unsafe.Pointer(&buf[i&last]), end - i}
	ownershipWrite(*(*string)(unsafe.Pointer(&s)))
}

//go:nosplit
func ownershipWriteBool(v, newline bool) {
	s := "false"
	if v {
		s = "true"
	}
	if newline {
		ownershipWriteln(s)
	} else {
		ownershipWrite(s)
	}
}
