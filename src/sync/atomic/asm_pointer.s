// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build !race && !goownership.claims

#include "textflag.h"

// If the runtime counts the claims on objects, the compiler makes the body of
// this function: the load and the claim on the result are one operation. See
// ownloadptr in runtime/ownclaims.go.
TEXT ·LoadPointer(SB),NOSPLIT,$0
	JMP	internal∕runtime∕atomic·Loadp(SB)
