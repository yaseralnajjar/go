// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

package ru_lib

import _ "unsafe" // for go:linkname

//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

func count() int64 {
	n, _ := ownlive()
	return n
}
