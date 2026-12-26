// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package main

import "errors"

func main() {
	a := errors.New("first")
	b := errors.New("second")
	joined := errors.Join(a, nil, b)
	if errors.Is(joined, a) && errors.Is(joined, b) && joined.Error() == "first\nsecond" {
		println("ok")
	}
}
