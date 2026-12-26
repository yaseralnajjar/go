// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "textflag.h"

// Move the Go ABIInternal arguments into the Linux syscall registers.
// Save arguments four through six before overwriting DI, SI and R8.

TEXT runtime·ownershipSysPipe2<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $293, AX // pipe2
	SYSCALL
	RET

TEXT runtime·ownershipSysSeek<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $8, AX // seek
	SYSCALL
	RET

TEXT runtime·ownershipSysFtruncate<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $77, AX // ftruncate
	SYSCALL
	RET

TEXT runtime·ownershipSysFallocate<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $285, AX // fallocate
	SYSCALL
	RET

TEXT runtime·ownershipSysFsync<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $74, AX // fsync
	SYSCALL
	RET

TEXT runtime·ownershipSysFdatasync<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $75, AX // fdatasync
	SYSCALL
	RET

TEXT runtime·ownershipSysSyncFileRange<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $277, AX // syncfilerange
	SYSCALL
	RET

TEXT runtime·ownershipSysSendfile<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $40, AX // sendfile
	SYSCALL
	RET

TEXT runtime·ownershipSysSplice<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ R8, R9
	MOVQ SI, R8
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $275, AX // splice
	SYSCALL
	RET

TEXT runtime·ownershipSysTee<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $276, AX // tee
	SYSCALL
	RET
