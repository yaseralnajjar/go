// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import (
	"strconv"
	"strings"
)

func main() {
	var sum uint64
	for i := range 100_000 {
		x := strconv.Itoa(i)
		y := strconv.Itoa(-i)
		fields := []string{"item", x, y}
		row := strings.Join(fields, "/")
		for j := range len(row) {
			sum = sum*31 + uint64(row[j])
		}
	}
	if sum == 14876271806875068491 {
		println("ok")
	}
}
