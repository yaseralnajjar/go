// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

var verbs = [...]string{"POST", "HEAD", "COPY", "MOVE"}
var labels = []string{"red", "tan", "sky", "ice"}

//go:noinline
func label(i int) string {
	if i >= 0 && i < len(labels) {
		return labels[i]
	}
	return ""
}

func main() {
	var total int
	for i := range 1 << 16 {
		j := i & 3
		key := verbs[j] + " " + label(j)
		total += len(key)
	}
	if total == 8<<16 {
		println("ok")
	}
}
