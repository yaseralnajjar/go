// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package leaf

func Worker(out chan<- int, first, second int) {
	println("worker starts")
	out <- first
	println("first send returned")
	out <- second
	println("second send returned")
}
