// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Compare private timer expiry and explicit cancellation without sleeping.
package main

import (
	"context"
	"time"
)

func observe(d time.Duration) bool {
	ctx, cancel := context.WithTimeout(context.Background(), d)
	cancel()
	<-ctx.Done()
	return ctx.Err() == context.Canceled
}

func main() {
	var canceled int
	for i := range 32768 {
		d := time.Hour
		if i%2 == 0 {
			d = -1
		}
		if observe(d) {
			canceled++
		}
	}
	if canceled == 16384 {
		println("ok")
	}
}
