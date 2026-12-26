// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "errors"

//go:noinline
func check(b []byte, code byte) bool {
	if len(b) != 64 {
		return false
	}
	b[0] = code
	text := string(b)
	a := errors.New(text)
	other := errors.New(text)
	b[0]++
	return a != nil && a != other && len(a.Error()) == 64 && a.Error()[0] == code && other.Error() == a.Error()
}

func main() {
	b := make([]byte, 64)
	for i := range 100_000 {
		if !check(b, byte(i)) {
			return
		}
	}
	println("ok")
}
