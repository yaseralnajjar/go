// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.claims

package live

import _ "unsafe" // for go:linkname

// counting reports whether ownlive counts objects.
const counting = true

// ownlive stops the world and returns the number and size of all objects that
// are neither free nor permanent.
//
//go:linkname ownlive runtime.ownlive
func ownlive() (objects, bytes int64)

// ownkept returns the number and size of the permanent objects.
//
//go:linkname ownkept runtime.ownkept
func ownkept() (objects, bytes int64)
