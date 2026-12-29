// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "go_asm.h"
#include "textflag.h"

// Dispatch resumes gp (AX) from g0. gogo consumes a gobuf's SP and BP,
// so every dispatch arms a new return to its caller on g0's stack.
// The saved caller belongs to this M. A parked user G may be resumed
// on another M only after the original dispatcher has returned.
TEXT runtime·ownershipDispatch<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ g_m(R14), CX
	CMPQ R14, m_g0(CX)
	JNE bad
	CMPQ m_curg(CX), $0
	JNE bad
	TESTQ AX, AX
	JE bad
	CMPL g_atomicstatus(AX), $const__Grunnable
	JNE bad
	CMPQ g_m(AX), $0
	JNE bad
	CMPQ AX, (g_sched+gobuf_g)(AX)
	JNE bad
	CMPQ (g_sched+gobuf_ctxt)(AX), $0
	JNE bad
	MOVQ (g_sched+gobuf_sp)(AX), BX
	TESTQ $7, BX
	JNE bad
	CMPQ BX, (g_stack+stack_lo)(AX)
	JLS bad
	MOVQ g_stktopsp(AX), DX
	CMPQ BX, DX
	JHI bad
	CMPQ DX, (g_stack+stack_hi)(AX)
	JCC bad

	MOVQ CX, g_m(AX)
	MOVQ AX, m_curg(CX)
	MOVL $const__Grunning, g_atomicstatus(AX)
	MOVQ 0(SP), BX
	MOVQ BX, (g_sched+gobuf_pc)(R14)
	LEAQ 8(SP), BX
	MOVQ BX, (g_sched+gobuf_sp)(R14)
	MOVQ BP, (g_sched+gobuf_bp)(R14)
	MOVQ R14, (g_sched+gobuf_g)(R14)
	LEAQ g_sched(AX), AX
	PUSHQ AX
	CALL runtime·gogo(SB)
	POPQ AX
	HLT
bad:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

// Park transfers control back to the outstanding Dispatch. A runnable or syscall G
// resumes immediately after its caller's CALL. A dead G has unwound to
// its launch frame, and has no saved SP that can be dispatched again.
TEXT runtime·ownershipPark<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ g_m(R14), CX
	CMPQ R14, m_curg(CX)
	JNE bad
	LEAQ 8(SP), BX
	CMPL AX, $const__Gsyscall
	JE save
	CMPL AX, $const__Grunnable
	JNE finish
save:
	CMPQ BX, g_stktopsp(R14)
	JHI bad
	MOVQ BX, (g_sched+gobuf_sp)(R14)
	MOVQ 0(SP), BX
	MOVQ BX, (g_sched+gobuf_pc)(R14)
	MOVQ BP, (g_sched+gobuf_bp)(R14)
	JMP detach
finish:
	CMPL AX, $const__Gdead
	JNE bad
	CMPQ BX, g_stktopsp(R14)
	JNE bad
detach:
	MOVL AX, g_atomicstatus(R14)
	MOVQ $0, g_m(R14)
	MOVQ $0, m_curg(CX)
	MOVQ m_g0(CX), AX
	LEAQ g_sched(AX), AX
	PUSHQ AX
	CALL runtime·gogo(SB)
	POPQ AX
	HLT
bad:
	JMP runtime·ownershipFatal<ABIInternal>(SB)
