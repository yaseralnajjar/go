// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "go_asm.h"
#include "textflag.h"

// The Go callees may spill their register argument to the caller's frame.
TEXT runtime·ownershipRunMain<ABIInternal>(SB),NOSPLIT,$8-0
	LEAQ runtime·ownershipMainG(SB), AX
	CALL runtime·ownershipStackAlloc<ABIInternal>(SB)
#define OWNERSHIP_G runtime·ownershipMainG
#define OWNERSHIP_TRAMPOLINE runtime·ownershipMainTrampoline
#include "ownership_initstack_amd64.h"
#undef OWNERSHIP_G
#undef OWNERSHIP_TRAMPOLINE
	MOVQ DI, AX
	CALL runtime·ownershipDispatch<ABIInternal>(SB)
	LEAQ runtime·ownershipMainG(SB), AX
	CMPL g_atomicstatus(AX), $const__Gdead
	JNE bad
	CALL runtime·ownershipStackFree<ABIInternal>(SB)
	RET
bad:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

TEXT runtime·ownershipMainTrampoline<ABIInternal>(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
	CALL main·main<ABIInternal>(SB)
	MOVL $const__Gdead, AX
	CALL runtime·ownershipPark<ABIInternal>(SB)
	HLT
