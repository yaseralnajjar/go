// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.heap

package main

import _ "unsafe"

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
