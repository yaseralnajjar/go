// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "strings"

func main() {
	var buf [4096]byte
	for i := range buf {
		buf[i] = 'a'
	}
	middle := string(buf[:])
	s := " \u3000\t" + middle + "\t\u2003 "
	count := 0
	for range 1 << 16 {
		a := strings.TrimSpace(s)
		b := strings.Trim(s, " \t\u3000\u2003")
		if len(a) == len(buf) && len(b) == len(buf) && a == b {
			count++
		}
	}
	if count == 1<<16 {
		println("ok")
	}
}
