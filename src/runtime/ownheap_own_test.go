// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap

package runtime_test

import "unsafe"

//go:linkname runtime_ownrelease runtime.ownrelease
func runtime_ownrelease(p unsafe.Pointer)

func init() { ownRelease = runtime_ownrelease }
