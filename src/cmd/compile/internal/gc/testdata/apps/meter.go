// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.heap

package main

import (
	"time"
	_ "unsafe"
)

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

//go:linkname ownkept runtime.ownkept
func ownkept() (objects, bytes int64)

// liveObjects returns the number of objects that have not been released, also
// if they are permanent.
func liveObjects() int64 {
	objects, _ := ownlive()
	kept, _ := ownkept()
	return objects + kept
}

// settle waits until there are at most want objects. It does not wait for longer
// than the runtime may keep what atomic pointers have referred to.
func settle(want int64) {
	for range 30 {
		time.Sleep(10 * time.Millisecond)
		if liveObjects() <= want {
			break
		}
	}
}
