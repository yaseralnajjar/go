// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

#ifdef OWNERSHIP_G
	LEAQ OWNERSHIP_G(SB), DI
#endif
	MOVQ (g_stack+stack_hi)(DI), DX
	SUBQ $8, DX
	MOVQ $0, 0(DX) // end of the frame chain
	MOVQ DX, g_stktopsp(DI)
	MOVQ DX, (g_sched+gobuf_sp)(DI)
	MOVQ DI, (g_sched+gobuf_g)(DI)
	LEAQ OWNERSHIP_TRAMPOLINE<ABIInternal>(SB), BX
	MOVQ BX, (g_sched+gobuf_pc)(DI)
	MOVL $const__Grunnable, g_atomicstatus(DI)
