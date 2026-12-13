// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

func id[T any](t T) T { return t }
func main() {
	if id(7) == 7 {
		println("ok")
	}
}
