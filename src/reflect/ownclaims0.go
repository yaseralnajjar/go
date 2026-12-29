// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !goownership.nogc || !goownership.heap || !goownership.claims

package reflect

import (
	"internal/abi"
	"unsafe"
)

const ownclaims = false

func ownretain(p unsafe.Pointer) {}

func ownclaimframe(t *abi.Type, p unsafe.Pointer) {}

func ownkeep(p unsafe.Pointer) {}
