// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "textflag.h"

// fd, p.data, p.len arrive in AX, BX and CX. For an empty buffer
// pass a valid address, as the ordinary syscall wrappers do. No bytes
// are transferred, but the kernel still checks the descriptor.
TEXT runtime·ownershipSysRead<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	XORL AX, AX // read
	SYSCALL
	RET

TEXT runtime·ownershipSysWrite<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $1, AX // write
	SYSCALL
	RET

// The descriptor and slice occupy AX, BX, CX and DI. Linux takes
// the 64-bit position in R10, independently of the descriptor offset.
TEXT runtime·ownershipSysPread<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ SI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $17, AX // pread64
	SYSCALL
	RET

TEXT runtime·ownershipSysPwrite<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ SI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $18, AX // pwrite64
	SYSCALL
	RET

TEXT runtime·ownershipSysFstat<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
 MOVQ AX, DI
 MOVQ BX, SI
 MOVL $5, AX // fstat
 SYSCALL
 RET

TEXT runtime·ownershipSysOpen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $257, AX // openat
	SYSCALL
	RET

TEXT runtime·ownershipSysClose<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $3, AX // close
	SYSCALL
	RET

TEXT runtime·ownershipSysRecv<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $0x40, R10 // MSG_DONTWAIT
	XORL R8, R8
	XORL R9, R9
	MOVL $45, AX // recvfrom
	SYSCALL
	RET

TEXT runtime·ownershipSysSend<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $0x4040, R10 // MSG_DONTWAIT | MSG_NOSIGNAL
	XORL R8, R8
	XORL R9, R9
	MOVL $44, AX // sendto
	SYSCALL
	RET
