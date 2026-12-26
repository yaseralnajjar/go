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
	MOVB $1, runtime·ownershipSerial(SB)
	CALL main·main<ABIInternal>(SB)
#ifdef GOOWNERSHIP_OS
	CALL runtime·ownershipReleaseArgs<ABIInternal>(SB)
#endif
	MOVL runtime·ownershipProcess+ownershipProcessState_status(SB), DI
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
// The user G owns the mapping, including its inaccessible lower half.
TEXT _rt0_amd64_linux_ownership_stack(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
#include "ownership_g0_amd64.h"
	MOVB $1, runtime·ownershipSerial(SB)
	CALL runtime·ownershipRunMain<ABIInternal>(SB)
#ifdef GOOWNERSHIP_OS
	CALL runtime·ownershipReleaseArgs<ABIInternal>(SB)
#endif
	MOVL runtime·ownershipProcess+ownershipProcessState_status(SB), DI
	MOVL $231, AX // exit_group
	SYSCALL
	HLT

// Reserve an inaccessible stack. Only address-space exhaustion can
// justify retrying with a smaller limit.
TEXT runtime·ownershipReserveStack<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, SI
	XORL DI, DI
	XORL DX, DX // PROT_NONE
	MOVL $34, R10 // MAP_PRIVATE | MAP_ANONYMOUS
	MOVQ $-1, R8
	XORL R9, R9
	MOVL $9, AX // mmap
	SYSCALL
	CMPQ AX, $-12 // ENOMEM
	JEQ exhausted
	CMPQ AX, $-4095
	JCC failed
	TESTQ AX, AX
	JE failed
	RET
exhausted:
	XORL AX, AX
	RET
failed:
	JMP runtime·ownershipFatal<ABIInternal>(SB)

TEXT runtime·ownershipProtectStack<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	XORL DX, DX // PROT_NONE
	MOVL $10, AX // mprotect
	SYSCALL
	TESTQ AX, AX
	SETEQ AL
	RET

// Make only the next part of the reserved stack accessible.
TEXT runtime·ownershipOpenStack<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $3, DX // PROT_READ | PROT_WRITE
	MOVL $10, AX // mprotect
	SYSCALL
	TESTQ AX, AX
	SETEQ AL
	RET
