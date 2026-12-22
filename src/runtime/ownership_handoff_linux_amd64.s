// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership

#include "go_asm.h"
#include "go_tls.h"
#include "textflag.h"

TEXT _rt0_amd64_linux_ownership_handoff(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
#include "ownership_g0_amd64.h"
	// Seed the scheduler's case ordering before the first dispatch.
	// Xorshift needs nonzero state even if the timestamp is zero.
	RDTSC
	SHLQ $32, DX
	ORQ AX, DX
	ORQ $1, DX
	MOVQ DX, runtime·ownershipHandoff+ownershipScheduler_selectState(SB)
	// envp follows the argc argument pointers and their nil terminator.
	MOVQ runtime·ownershipProcess+ownershipProcessState_argc(SB), AX
	LEAQ 16(SP)(AX*8), AX
	// Pass the deadlock result in AL directly to shutdown.
	CALL runtime·ownershipSchedule<ABIInternal>(SB)
	CALL runtime·ownershipShutdown<ABIInternal>(SB)
#ifdef GOOWNERSHIP_OS
	CALL runtime·ownershipReleaseArgs<ABIInternal>(SB)
#endif
	MOVL runtime·ownershipProcess+ownershipProcessState_status(SB), DI
	MOVL $231, AX // exit_group
	SYSCALL
	HLT

TEXT runtime·ownershipStartMain<ABIInternal>(SB),NOSPLIT,$8-0
	LEAQ runtime·ownershipMainG(SB), AX
	CALL runtime·ownershipStackAlloc<ABIInternal>(SB)
#define OWNERSHIP_G runtime·ownershipMainG
#define OWNERSHIP_TRAMPOLINE runtime·ownershipMainTrampoline
#include "ownership_initstack_amd64.h"
#undef OWNERSHIP_G
#undef OWNERSHIP_TRAMPOLINE
	RET

TEXT runtime·ownershipStartWorker<ABIInternal>(SB),NOSPLIT,$16-8
	MOVQ AX, 8(SP)
	CALL runtime·ownershipStackAlloc<ABIInternal>(SB)
	MOVQ 8(SP), DI
#define OWNERSHIP_TRAMPOLINE runtime·ownershipWorkerTrampoline
#include "ownership_initstack_amd64.h"
#undef OWNERSHIP_TRAMPOLINE
	RET

TEXT runtime·ownershipWorkerTrampoline<ABIInternal>(SB),NOSPLIT|NOFRAME|TOPFRAME,$0
	CALL main·ownership·worker<ABIInternal>(SB)
	MOVL $const__Gdead, AX
	CALL runtime·ownershipPark<ABIInternal>(SB)
	HLT

// runqget uses ABIInternal: AX is the P argument and returned G, BL is
// inheritTime. Only the FIFO ring is populated by the checked publisher.
TEXT runtime·ownershipTake<ABIInternal>(SB),NOSPLIT,$0
	LEAQ	runtime·ownershipP(SB), AX
	// Each worker and main can be present at most once. The
	// counters wrap modulo 2^32. Check the native ring before consuming it.
	MOVL	p_runqtail(AX), CX
	SUBL	p_runqhead(AX), CX
	CMPL	CX, $const_ownershipQueueLimit
	JHI	bad
	CMPQ	p_runnext(AX), $0
	JNE	bad
	CALL	runtime·runqget<ABIInternal>(SB)
	TESTB	BL, BL
	JNE	bad
	RET
bad:
	JMP	runtime·ownershipFatal<ABIInternal>(SB)
