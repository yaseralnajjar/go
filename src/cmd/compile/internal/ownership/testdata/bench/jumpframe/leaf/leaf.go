// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package leaf

type Totals struct{ Sum, Skipped int }

var Current Totals
var Status = "ok"

//go:noinline
func Token(i int) *int { return new(i) }
