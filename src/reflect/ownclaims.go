// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

package reflect

import (
	"internal/abi"
	"unsafe"
)

// ownclaims reports whether compiled code counts the claims on objects. See
// runtime/ownclaims.go. This package has to do so by hand where it handles the
// words of arguments and results without their types. Arguments are lent to the
// callee, but a result comes with a claim for the caller.
const ownclaims = true

// ownretain claims the object that p points into.
//
//go:linkname ownretain runtime.ownretain
//go:noescape
func ownretain(p unsafe.Pointer)

// ownclaimframe claims what the value of type t at p refers to.
//
//go:linkname ownclaimframe runtime.ownclaimframe
//go:noescape
func ownclaimframe(t *abi.Type, p unsafe.Pointer)

// ownkeep makes the object that p points to permanent.
//
//go:linkname ownkeep runtime.ownkeep
//go:noescape
func ownkeep(p unsafe.Pointer)
