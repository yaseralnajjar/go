// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "go_asm.h"
#include "go_tls.h"
#include "textflag.h"

// Checked code runs on the initial thread and process stack. Establish
// its g0/m0 identity as rt0_go does, before entering the internal ABI.
TEXT _rt0_amd64_linux_ownership(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
#include "ownership_g0_amd64.h"
	CALL main·main<ABIInternal>(SB)
	XORL DI, DI
	MOVL $231, AX // exit_group
	SYSCALL
	HLT

// Large objects and overflow from the fixed pool get zeroed OS mappings.
TEXT runtime·ownershipMap<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, SI
	XORL DI, DI
	MOVL $3, DX   // PROT_READ | PROT_WRITE
	MOVL $34, R10 // MAP_PRIVATE | MAP_ANONYMOUS
	MOVQ $-1, R8
	XORL R9, R9
	MOVL $9, AX // mmap
	SYSCALL
	CMPQ AX, $-4095
	JCC failed
	TESTQ AX, AX
	JE failed
	RET
failed:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

TEXT runtime·ownershipUnmap<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $11, AX // munmap
	SYSCALL
	TESTQ AX, AX
	JNE failed
	RET
failed:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

TEXT runtime·ownershipFatal<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $2, DI
	MOVL $231, AX // exit_group
	SYSCALL
	HLT

// print and println of a literal write to standard error. As in runtime.write,
// an unavailable output descriptor does not preclude program execution.
TEXT runtime·ownershipWrite<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, SI
	MOVQ BX, DX
loop:
	TESTQ DX, DX
	JE done
	MOVL $2, DI
	MOVL $1, AX // write
	SYSCALL
	CMPQ AX, $-4 // EINTR
	JE loop
	TESTQ AX, AX
	JLE done
	ADDQ AX, SI
	SUBQ AX, DX
	JMP loop
done:
	RET

// A failed mremap leaves the original mapping available for copying.
TEXT runtime·ownershipResize<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $1, R10 // MREMAP_MAYMOVE
	MOVL $25, AX // mremap
	SYSCALL
	CMPQ AX, $-4095
	JCC unavailable
	TESTQ AX, AX
	JEQ unmappedZero
	RET
unavailable:
	XORL AX, AX
	RET
unmappedZero:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

// For larger, bounded call chains, main runs on a private nonmoving stack.
// The g0 frame owns the mapping, including its inaccessible lower half.
TEXT _rt0_amd64_linux_ownership_stack(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
#include "ownership_g0_amd64.h"
	CALL runtime·ownershipRunMain<ABIInternal>(SB)
	XORL DI, DI
	MOVL $231, AX // exit_group
	SYSCALL
	HLT

TEXT runtime·ownershipRunMain<ABIInternal>(SB),NOSPLIT,$8-0
	MOVL $(const_ownershipGuardSize+const_ownershipStackSize), AX
	CALL runtime·ownershipMap<ABIInternal>(SB)
	MOVQ AX, base-8(SP)
	MOVQ AX, DI
	MOVL $const_ownershipGuardSize, SI
	XORL DX, DX // PROT_NONE
	MOVL $10, AX // mprotect
	SYSCALL
	TESTQ AX, AX
	JNE guardFailed

	MOVQ base-8(SP), AX
	LEAQ const_ownershipGuardSize(AX), BX
	LEAQ const_ownershipStackSize(BX), DX
	LEAQ runtime·ownershipMainG(SB), DI
	MOVQ BX, (g_stack+stack_lo)(DI)
	MOVQ DX, (g_stack+stack_hi)(DI)
	ADDQ $const_stackGuard, BX
	MOVQ BX, g_stackguard0(DI)
	MOVQ BX, g_stackguard1(DI)
	SUBQ $8, DX
	MOVQ $0, 0(DX) // end of the frame chain
	MOVQ DX, g_stktopsp(DI)
	MOVQ DX, (g_sched+gobuf_sp)(DI)
	MOVQ DI, (g_sched+gobuf_g)(DI)
	LEAQ runtime·ownershipMainTrampoline<ABIInternal>(SB), BX
	MOVQ BX, (g_sched+gobuf_pc)(DI)
	MOVQ g_m(R14), AX
	MOVQ AX, g_m(DI)
	MOVQ DI, m_curg(AX)
	LEAQ g_sched(DI), AX
	CALL runtime·ownershipEnterMain<ABIInternal>(SB)

	// gogo resumed this frame on g0. Remove every stack reference before
	// unmapping it; gogo already cleared both saved SPs and BPs.
	MOVQ g_m(R14), AX
	MOVQ m_curg(AX), DI
	MOVQ $0, m_curg(AX)
	MOVQ $0, g_m(DI)
	MOVQ $0, (g_stack+stack_lo)(DI)
	MOVQ $0, (g_stack+stack_hi)(DI)
	MOVQ $0, g_stackguard0(DI)
	MOVQ $0, g_stackguard1(DI)
	MOVQ $0, g_stktopsp(DI)
	MOVQ base-8(SP), AX
	MOVL $(const_ownershipGuardSize+const_ownershipStackSize), BX
	CALL runtime·ownershipUnmap<ABIInternal>(SB)
	RET
guardFailed:
	// No user code ran; the failed protection never becomes a stack.
	MOVQ base-8(SP), AX
	MOVL $(const_ownershipGuardSize+const_ownershipStackSize), BX
	CALL runtime·ownershipUnmap<ABIInternal>(SB)
	JMP runtime·ownershipFatal<ABIInternal>(SB)

// Save the continuation exactly as if we had returned to our caller.
// gogo takes its gobuf address on the ABI0 argument stack.
TEXT runtime·ownershipEnterMain<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ 0(SP), BX
	MOVQ BX, (g_sched+gobuf_pc)(R14)
	LEAQ 8(SP), BX
	MOVQ BX, (g_sched+gobuf_sp)(R14)
	MOVQ BP, (g_sched+gobuf_bp)(R14)
	MOVQ R14, (g_sched+gobuf_g)(R14)
	PUSHQ AX // incoming &ownershipMainG.sched
	CALL runtime·gogo(SB)
	POPQ AX
	HLT

TEXT runtime·ownershipMainTrampoline<ABIInternal>(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
	CALL main·main<ABIInternal>(SB)
	MOVQ g_m(R14), AX
	MOVQ m_g0(AX), AX
	LEAQ g_sched(AX), AX
	PUSHQ AX
	CALL runtime·gogo(SB)
	POPQ AX
	HLT
