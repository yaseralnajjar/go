// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "sync"

type row struct {
	coeff [2]int
	data  [1023]int
}

//go:noinline
func transform() *[2]row {
	p := new([2]row)
	p[0].coeff[0] = 17
	p[0].coeff[1] = 3
	p[1].coeff[0] = 5
	p[1].coeff[1] = 11
	return p
}

func main() {
	const tasks = 4097
	var wg sync.WaitGroup
	var result [tasks]int
	p := transform()
	origin := [2]int{7, 2}
	bias := &origin[1]
	for i := range tasks {
		wg.Go(func() {
			x := p[0].coeff[0]*i + p[0].coeff[1]
			y := p[1].coeff[0]*i + p[1].coeff[1]
			result[i] = x - y + *bias
		})
	}
	wg.Wait()
	p[0].coeff[0]++
	origin[1]++
	for i, v := range result {
		if v != 12*i-6 {
			return
		}
	}
	if p[0].coeff[0] == 18 && origin[1] == 3 {
		println("ok")
	}
}
