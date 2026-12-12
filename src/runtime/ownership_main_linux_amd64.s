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
	LEAQ runtime·ownershipMainG(SB), DI
	LEAQ (const_ownershipStackSize-8)(AX), DX
	MOVQ $0, 0(DX) // end of the frame chain
	MOVQ DX, g_stktopsp(DI)
	MOVQ DX, (g_sched+gobuf_sp)(DI)
	MOVQ DI, (g_sched+gobuf_g)(DI)
	LEAQ runtime·ownershipMainTrampoline<ABIInternal>(SB), BX
	MOVQ BX, (g_sched+gobuf_pc)(DI)
	MOVL $const__Grunnable, g_atomicstatus(DI)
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
