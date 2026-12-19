// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "unicode/utf16"

func main() {
	if utf16.IsSurrogate(0xd801) && !utf16.IsSurrogate(127) {
		println("ok")
	}
}
