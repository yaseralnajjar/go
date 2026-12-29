// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "textflag.h"

TEXT runtime·ownershipSysGetpid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $39, AX // getpid
	SYSCALL
	RET

TEXT runtime·ownershipSysGetppid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $110, AX // getppid
	SYSCALL
	RET

TEXT runtime·ownershipSysGettid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $186, AX // gettid
	SYSCALL
	RET

TEXT runtime·ownershipSysGetuid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $102, AX // getuid
	SYSCALL
	RET

TEXT runtime·ownershipSysGeteuid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $107, AX // geteuid
	SYSCALL
	RET

TEXT runtime·ownershipSysGetgid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $104, AX // getgid
	SYSCALL
	RET

TEXT runtime·ownershipSysGetegid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI
	XORL SI, SI
	XORL DX, DX
	MOVL $108, AX // getegid
	SYSCALL
	RET

TEXT runtime·ownershipSysGetpgid<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $121, AX // getpgid
	SYSCALL
	RET

TEXT runtime·ownershipSysGetpriority<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $140, AX // getpriority
	SYSCALL
	RET

TEXT runtime·ownershipSysGetrlimit<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	// prlimit64(0, resource, nil, old)
	MOVQ BX, R10
	MOVQ AX, SI
	XORL DI, DI
	XORL DX, DX
	MOVL $302, AX // prlimit64
	SYSCALL
	RET

TEXT runtime·ownershipSysSetrlimit<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	// prlimit64(0, resource, new, nil)
	MOVQ BX, DX
	MOVQ AX, SI
	XORL DI, DI
	XORL R10, R10
	MOVL $302, AX // prlimit64
	SYSCALL
	RET

TEXT runtime·ownershipSysGetrusage<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $98, AX // getrusage
	SYSCALL
	RET

TEXT runtime·ownershipSysSysinfo<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $99, AX // sysinfo
	SYSCALL
	RET

TEXT runtime·ownershipSysUname<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $63, AX // uname
	SYSCALL
	RET
