// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "errors"

type token struct {
	value *int
	next  *token
}

//go:noinline
func cell(i int) *int {
	p := new(int)
	*p = i
	return p
}

//go:noinline
func pair(i int) (n int, err error) {
	if i&1 != 0 {
		err = errors.New("unaligned")
		return
	}
	n = i
	return
}

func main() {
	const rounds = 1 << 15
	sum, failed := 0, 0
	for i := range rounds {
		t := &token{value: cell(i), next: &token{value: cell(i + 1)}}
		n, err := pair(*t.value)
		if err != nil {
			if err.Error() != "unaligned" {
				return
			}
			failed++
			continue
		}
		tail := t.next
		sum += n + *tail.value
	}
	if failed == rounds/2 && sum == rounds/2*(rounds-1) {
		println("ok")
	}
}
