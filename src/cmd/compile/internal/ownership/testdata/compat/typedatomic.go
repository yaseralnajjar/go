// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync/atomic"

var count atomic.Uint64
var value atomic.Value

func main() {
	value.Store(count.Add(1))
	if value.Load().(uint64) == 1 {
		println("ok")
	}
}
