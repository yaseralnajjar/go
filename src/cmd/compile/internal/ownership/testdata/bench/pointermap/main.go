// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

const (
	keys    = 256
	updates = 65536
)

//go:noinline
func cell(n int) *int { p := new(int); *p = n; return p }

func main() {
	m := make(map[int]*int)
	for i := range updates {
		m[i%keys] = cell(i)
	}
	if len(m) != keys {
		return
	}
	for k := range keys {
		if v, ok := m[k]; ok {
			if *v != updates-keys+k {
				return
			}
		} else {
			return
		}
		delete(m, k)
	}
	if len(m) == 0 {
		println("ok")
	}
}
