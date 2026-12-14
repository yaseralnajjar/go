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
