// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.heap

package main

// The ordinary runtime has nothing to count. Its garbage collector takes care of
// what the rounds leave.
func liveObjects() int64 { return 0 }

func settle(want int64) {}
