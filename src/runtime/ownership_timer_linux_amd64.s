// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "textflag.h"

// clock_gettime(CLOCK_REALTIME, &ts). Return a negative nsec on error.
TEXT runtime·ownershipWall<ABIInternal>(SB),NOSPLIT,$16-16
	XORL DI, DI
	MOVQ SP, SI
	MOVL $228, AX
	SYSCALL
	MOVQ AX, BX
	TESTQ AX, AX
	JNE walldone
	MOVQ 0(SP), AX
	MOVQ 8(SP), BX
walldone:
	RET

// clock_gettime(CLOCK_MONOTONIC, &ts)
TEXT runtime·ownershipClock<ABIInternal>(SB),NOSPLIT,$16-8
	MOVL $1, DI
	MOVQ SP, SI
	MOVL $228, AX
	SYSCALL
	TESTQ AX, AX
	JNE clockdone
	MOVQ 0(SP), AX
	IMULQ $1000000000, AX
	ADDQ 8(SP), AX
clockdone:
	RET

// clock_nanosleep(CLOCK_MONOTONIC, TIMER_ABSTIME, &ts, nil)
TEXT runtime·ownershipClockSleep<ABIInternal>(SB),NOSPLIT,$16-24
	MOVQ AX, 0(SP)
	MOVQ BX, 8(SP)
	MOVL $1, DI
	MOVL $1, SI
	MOVQ SP, DX
	XORL R10, R10
	MOVL $230, AX
	SYSCALL
	RET
