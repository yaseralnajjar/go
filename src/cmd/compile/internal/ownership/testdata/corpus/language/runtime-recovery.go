// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	defer func() {
		if recover() != nil {
			println("ok")
		}
	}()
	s := make([]int, 1)
	i := 2
	_ = s[i]
}
