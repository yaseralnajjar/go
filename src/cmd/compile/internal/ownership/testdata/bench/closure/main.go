// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func main() {
	state := 17
	update := func(input int) { state = (state*33 + input) & 65535 }
	for i := range 1_000_000 {
		update(i & 31)
	}
	if state == 58097 {
		println("ok")
	}
}
