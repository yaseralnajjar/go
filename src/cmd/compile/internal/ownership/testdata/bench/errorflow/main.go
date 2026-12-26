// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "errors"

//go:noinline
func digit(c byte) (int, error) {
	if c < '0' || c > '9' {
		return 0, errors.New("digit")
	}
	return int(c - '0'), nil
}

//go:noinline
func number(a, b byte) (int, error) {
	tens, err := digit(a)
	if err != nil {
		return 0, err
	}
	units, other := digit(b)
	if other != nil {
		return 0, other
	}
	return 10*tens + units, nil
}

//go:noinline
func decode(a, b byte) (int, error) {
	return number(a, b)
}

func main() {
	const rounds = 1 << 20
	sum, failed := 0, 0
	for i := range rounds {
		a, b := byte('4'), byte('2')
		switch i & 3 {
		case 0:
			a = 'a'
		case 1:
			b = 'x'
		}
		n, err := decode(a, b)
		if err == nil {
			sum += n
			continue
		}
		if n != 0 || err.Error() != "digit" {
			return
		}
		failed++
	}
	if failed == rounds/2 && sum == 21*rounds {
		println("ok")
	}
}
