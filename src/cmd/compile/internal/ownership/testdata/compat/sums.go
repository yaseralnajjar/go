// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "example.org/ownership-compatibility/selection"

type Score int

func main() {
	if selection.Sum(Score(5), -2, 4) != 18 {
		return
	}
	if selection.Sum(uint8(255), 2, 3) != 6 {
		return
	}
	if selection.Sum(int16(-5), 2, 0) == 0 {
		println("ok")
	}
}
