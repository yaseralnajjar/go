// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

const chunk = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"

func main() {
	const block = chunk + chunk + chunk + chunk
	parts := []string{block, block, block, block, block, block, block, block}
	for range 4096 {
		s := strings.Join(parts, "\x00/")
		if len(s) != 2062 || s[0] != '0' || s[256] != 0 || s[257] != '/' || s[258] != '0' || s[2061] != 'f' {
			return
		}
	}
	println("ok")
}
