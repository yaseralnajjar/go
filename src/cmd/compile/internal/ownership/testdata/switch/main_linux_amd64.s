// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "go_asm.h"
#include "go_tls.h"
#include "textflag.h"

#ifndef EXTRA_ROUNDS
#define EXTRA_ROUNDS 0
#endif

// The overlay replaces only the launcher and trampoline. Both Gs run
// the same trampoline on independent mappings. goid identifies the G
// to the fixture and is never used by the switch primitives.
GLOBL second<>(SB), NOPTR, $g__size

#define FIRST runtime·ownershipMainG(SB)
#define SECOND second<>(SB)
#define LAUNCH(desc, id) \
	LEAQ desc, AX; \
	CALL runtime·ownershipStackAlloc<ABIInternal>(SB); \
	LEAQ desc, DI; \
	MOVQ (g_stack+stack_hi)(DI), BX; SUBQ $8, BX; \
	MOVQ $0, 0(BX); \
	MOVQ BX, g_stktopsp(DI); \
	MOVQ BX, (g_sched+gobuf_sp)(DI); \
	MOVQ DI, (g_sched+gobuf_g)(DI); \
	LEAQ runtime·ownershipMainTrampoline<ABIInternal>(SB), AX; \
	MOVQ AX, (g_sched+gobuf_pc)(DI); \
	MOVQ $id, g_goid(DI); \
	MOVL $const__Grunnable, g_atomicstatus(DI)

#define RUN(desc, status) \
	LEAQ desc, AX; \
	CALL runtime·ownershipDispatch<ABIInternal>(SB); \
	LEAQ desc, AX; \
	CMPL g_atomicstatus(AX), $status; \
	JNE fail; \
	CMPQ g_m(AX), $0; \
	JNE fail; \
	MOVQ g_m(R14), CX; \
	CMPQ R14, m_g0(CX); \
	JNE fail; \
	CMPQ m_curg(CX), $0; \
	JNE fail; \
	CMPQ 8(SP), $12345; \
	JNE fail; \
	CMPQ BP, 24(SP); \
	JNE fail

TEXT runtime·ownershipRunMain<ABIInternal>(SB),NOSPLIT,$32-0
	MOVQ $12345, 8(SP)
	MOVQ BP, 24(SP)
	LAUNCH(FIRST, 1)
	LAUNCH(SECOND, 2)
	// before first dispatch
	RUN(FIRST, const__Grunnable)
	// first suspended
	RUN(SECOND, const__Grunnable)
	RUN(FIRST, const__Grunnable)
	RUN(SECOND, const__Grunnable)
	MOVQ $EXTRA_ROUNDS, 16(SP)
	CMPQ 16(SP), $0
	JEQ last
more:
	RUN(FIRST, const__Grunnable)
	RUN(SECOND, const__Grunnable)
	DECQ 16(SP)
	JNZ more
last:
	RUN(FIRST, const__Gdead)
	// first finished
	RUN(SECOND, const__Gdead)
	LEAQ SECOND, AX
	CALL runtime·ownershipStackFree<ABIInternal>(SB)
	LEAQ FIRST, AX
	CALL runtime·ownershipStackFree<ABIInternal>(SB)
	// both freed
	RET
fail:
	MOVL $99, DI // distinguish a failed fixture assertion from runtime rejection
	MOVL $231, AX // exit_group
	SYSCALL
	HLT

// Each stack holds a different seed and a pointer back to its seed.
// Keep 24 bytes below the locals for register arguments to checked Go.
TEXT runtime·ownershipMainTrampoline<ABIInternal>(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
	PUSHQ BP
	MOVQ SP, BP
	PUSHQ $0 // -8(BP): seed
	PUSHQ $0 // -16(BP): pointer to seed
	PUSHQ $0 // -24(BP): round
	PUSHQ $0
	PUSHQ $0
	PUSHQ $0
	MOVQ g_goid(R14), AX
	CALL main·seed<ABIInternal>(SB)
	MOVQ AX, -8(BP)
	LEAQ -8(BP), AX
	MOVQ AX, -16(BP)
again:
	LEAQ 48(SP), CX
	CMPQ BP, CX
	JNE fail
	get_tls(CX)
	CMPQ R14, g(CX)
	JNE fail
	MOVQ g_m(R14), CX
	CMPQ R14, m_curg(CX)
	JNE fail
	CMPL g_atomicstatus(R14), $const__Grunning
	JNE fail
	MOVQ g_goid(R14), AX
	MOVQ -24(BP), BX
	MOVQ -16(BP), CX
	CALL main·verify<ABIInternal>(SB)
	TESTB AL, AL
	JE fail
	CALL main·main<ABIInternal>(SB)
	INCQ -24(BP)
	CMPQ -24(BP), $(3+EXTRA_ROUNDS)
	JEQ finished
	MOVL $const__Grunnable, AX
	CALL runtime·ownershipPark<ABIInternal>(SB)
	JMP again
finished:
	POPQ AX
	POPQ AX
	POPQ AX
	POPQ AX
	POPQ AX
	POPQ AX
	POPQ BP
	MOVL $const__Gdead, AX
	CALL runtime·ownershipPark<ABIInternal>(SB)
	HLT
fail:
	MOVL $99, DI // distinguish a failed fixture assertion from runtime rejection
	MOVL $231, AX // exit_group
	SYSCALL
	HLT
