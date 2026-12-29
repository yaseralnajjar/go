// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"strconv"
	"strings"
)

func main() {
	n := 0
	for i := range 16384 {
		a := strconv.Itoa(100000 + i)
		b := strconv.Itoa(200000 + i)
		parts := []string{"tag", a, "to", b}
		first := parts[1:2]
		line := strings.Join(first[:3], "/")
		if len(line) != 16 || line[0] != '1' || line[9] != '/' || line[10] != '2' {
			return
		}
		n += len(line)
	}
	if n == 16*16384 {
		println("ok")
	}
}
