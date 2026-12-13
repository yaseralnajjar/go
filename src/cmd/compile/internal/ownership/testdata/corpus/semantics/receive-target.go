// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

//go:noinline
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}

func main() {
	c := make(chan *int, 1)
	c <- cell(42)
	var dst [1]*int
	i := len(dst)
	defer func() {
		if recover() != nil && len(c) == 0 && dst[0] == nil {
			println("ok")
		}
	}()
	select {
	case dst[i] = <-c:
	default:
	}
}
