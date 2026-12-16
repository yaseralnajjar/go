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
