// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "go_asm.h"
#include "go_tls.h"
#include "textflag.h"

// Like runtime.clone, set up TLS in the kernel and start with g0 in
// R14. The child enters the checked dispatch loop. PARENT_SETTID
// publishes the join word before the parent can return. CHILD_CLEARTID
// lets the parent reuse the M and its system stack only after exit.
TEXT runtime·ownershipFork<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	CMPQ AX, $const_ownershipHelpers
	JAE bad
	IMULQ $ownershipThread__size, AX
	LEAQ runtime·ownershipAux(SB), R12
	ADDQ AX, R12
	CMPL ownershipThread_tid(R12), $0
	JNE bad
	MOVL $const_ownershipThreadFlags, DI
	LEAQ (ownershipThread_stack+const_ownershipSystemStack)(R12), SI
	ANDQ $-16, SI
	LEAQ ownershipThread_tid(R12), DX
	MOVQ DX, R10
	LEAQ (ownershipThread_thread+m_tls+8)(R12), R8
	MOVL $56, AX // clone
	SYSCALL
	TESTQ AX, AX
	JE child
	SETGT AL // success in parent, false on error
	RET
child:
	CLD
	XORQ BP, BP
	XORPS X15, X15
	LEAQ ownershipThread_system(R12), R14
	LEAQ ownershipThread_thread(R12), CX
	MOVQ CX, g_m(R14)
	MOVQ R14, m_g0(CX)
	MOVQ SP, (g_stack+stack_hi)(R14)
	LEAQ ownershipThread_stack(R12), AX
	MOVQ AX, (g_stack+stack_lo)(R14)
	ADDQ $const_stackGuard, AX
	MOVQ AX, g_stackguard0(R14)
	MOVQ AX, g_stackguard1(R14)
	get_tls(CX)
	MOVQ R14, g(CX)
	// Reserve ABIInternal spill space for the thread argument. The
	// next helper's M can start immediately above this g0 stack.
	PUSHQ R12
	MOVQ R12, AX
	CALL runtime·ownershipServe<ABIInternal>(SB)
	POPQ R12
	XORL DI, DI
	MOVL $60, AX // exit this thread
	SYSCALL
bad:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

// The kernel uses a shared futex wake for clear_child_tid. Recheck
// after a wake, signal or a child exiting before the wait.
TEXT runtime·ownershipJoin<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	CMPQ AX, $const_ownershipHelpers
	JAE invalid
	IMULQ $ownershipThread__size, AX
	LEAQ runtime·ownershipAux+ownershipThread_tid(SB), DI
	ADDQ AX, DI
wait:
	MOVL (DI), DX
	TESTL DX, DX
	JE done
	XORL SI, SI // FUTEX_WAIT
	XORL R10, R10
	MOVL $202, AX // futex
	SYSCALL
	TESTL AX, AX
	JE wait
	CMPL AX, $-4 // EINTR
	JE wait
	CMPL AX, $-11 // EAGAIN
	JE wait
invalid:
	JMP runtime·ownershipFatal<ABIInternal>(SB)
done:
	RET
