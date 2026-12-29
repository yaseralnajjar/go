// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "textflag.h"

// ABIInternal supplies AX, BX, CX, DI, SI. The Linux syscall ABI
// expects DI, SI, DX, R10, R8. Save later arguments before moving
// the earlier ones. Keep the operation number fixed in each leaf.
TEXT runtime·ownershipSysDup<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $32, AX // dup
	SYSCALL
	RET

TEXT runtime·ownershipSysDup2<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $33, AX // dup2
	SYSCALL
	RET

TEXT runtime·ownershipSysDup3<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $292, AX // dup3
	SYSCALL
	RET

TEXT runtime·ownershipSysSocket<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $41, AX // socket
	SYSCALL
	RET

TEXT runtime·ownershipSysSocketpair<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $53, AX // socketpair
	SYSCALL
	RET

TEXT runtime·ownershipSysAccept4<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $112, (CX) // sizeof(RawSockaddrAny)
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $288, AX // accept4
	SYSCALL
	RET

TEXT runtime·ownershipSysGetsockname<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $112, (CX) // sizeof(RawSockaddrAny)
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $51, AX // getsockname
	SYSCALL
	RET

TEXT runtime·ownershipSysGetpeername<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $112, (CX) // sizeof(RawSockaddrAny)
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $52, AX // getpeername
	SYSCALL
	RET

TEXT runtime·ownershipSysListen<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $50, AX // listen
	SYSCALL
	RET

TEXT runtime·ownershipSysShutdown<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $48, AX // shutdown
	SYSCALL
	RET

TEXT runtime·ownershipSysGetsockoptInt<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ SI, R8 // option length
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $55, AX // getsockopt
	SYSCALL
	RET

TEXT runtime·ownershipSysSetsockoptInt<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $4, R8 // sizeof(int32)
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $54, AX // setsockopt
	SYSCALL
	RET

// Private scheduler wait. No signal mask is installed.
TEXT runtime·ownershipSysPpoll<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	XORL R10, R10
	XORL R8, R8
	MOVL $271, AX // ppoll
	SYSCALL
	RET

TEXT runtime·ownershipSysSelect<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ SI, R8 // select timeout
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $23, AX // select
	SYSCALL
	RET

TEXT runtime·ownershipSysSetsockoptTimeval<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $16, R8 // sizeof(timeval)
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $54, AX // setsockopt
	SYSCALL
	RET

TEXT runtime·ownershipSysBindInet4<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $16, DX // sizeof(sockaddr_in4)
	MOVL $49, AX // bind
	SYSCALL
	RET

TEXT runtime·ownershipSysConnectInet4<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $16, DX // sizeof(sockaddr_in4)
	MOVL $42, AX // connect
	SYSCALL
	RET

TEXT runtime·ownershipSysBindInet6<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $28, DX // sizeof(sockaddr_in6)
	MOVL $49, AX // bind
	SYSCALL
	RET

TEXT runtime·ownershipSysConnectInet6<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVL $28, DX // sizeof(sockaddr_in6)
	MOVL $42, AX // connect
	SYSCALL
	RET

TEXT runtime·ownershipSysEpollCreate1<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVL $291, AX // epoll_create1
	SYSCALL
	RET

TEXT runtime·ownershipSysEpollCtl<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $233, AX // epoll_ctl
	SYSCALL
	RET

// As in pread, SI holds the final argument and CX is the slice length.
// The kernel counts complete events, never bytes or spare capacity.
TEXT runtime·ownershipSysEpollWait<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ SI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX // maxevents
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $232, AX // epoll_wait
	SYSCALL
	RET

// The interrupted scheduler needs no handler work. RET transfers to
// the standard Linux signal restorer on the initial process stack.
TEXT runtime·ownershipSysPollInterrupt<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	RET

TEXT runtime·ownershipSysPollPID<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $39, AX // getpid
	SYSCALL
	RET

TEXT runtime·ownershipSysBlockPoll<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	XORL DI, DI // SIG_BLOCK
	MOVQ AX, SI
	MOVQ BX, DX
	MOVL $8, R10
	MOVL $14, AX // rt_sigprocmask
	SYSCALL
	RET

TEXT runtime·ownershipSysNotifyPoll<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL AX, DI
	MOVL AX, SI
	MOVL $23, DX // SIGURG
	MOVL $234, AX // tgkill
	SYSCALL
	RET

TEXT runtime·ownershipSysWaitPoll<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ DI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $8, R8
	MOVL $271, AX // ppoll
	SYSCALL
	RET

TEXT runtime·ownershipSysFcntl<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	MOVL $72, AX // fcntl
	SYSCALL
	RET

TEXT runtime·ownershipSysRecvfrom<ABIInternal>(SB),NOSPLIT|NOFRAME,$0
	MOVL $112, (R9) // sizeof(RawSockaddrAny)
	MOVQ SI, R10
	MOVQ AX, DI
	MOVQ BX, SI
	MOVQ CX, DX
	TESTQ DX, DX
	CMOVQEQ SP, SI
	MOVL $45, AX // recvfrom
	SYSCALL
	RET
