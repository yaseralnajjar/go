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
	CLD
	XORQ BP, BP
	LEAQ runtime·g0(SB), CX
	MOVQ SP, (g_stack+stack_hi)(CX)
	LEAQ (-64*1024)(SP), AX // same initial stack window as rt0_go
	MOVQ AX, (g_stack+stack_lo)(CX)
	ADDQ $const_stackGuard, AX
	MOVQ AX, g_stackguard0(CX)
	MOVQ AX, g_stackguard1(CX)

	LEAQ runtime·m0+m_tls(SB), DI
	CALL runtime·settls(SB)
	LEAQ runtime·g0(SB), R14
	LEAQ runtime·m0(SB), AX
	MOVQ AX, g_m(R14)
	MOVQ R14, m_g0(AX)
	get_tls(CX)
	MOVQ R14, g(CX)
	XORPS X15, X15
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
