// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

//go:build goownership.nogc && goownership.heap && goownership.claims

#include "go_asm.h"
#include "textflag.h"

// Compiled code changes numbers of claims so often that it should not have to
// save its registers for that. So the functions below have the arguments of
// ABIInternal, but preserve all general-purpose registers except R11, R12 and R13.
// They clobber FLAGS, and may clobber others (e.g., SSE registers). See LoweredClaim
// in the compiler. Go code calls them like any other function.
//
// What is rare is left to Go code. All of it is nosplit, so nothing looks for
// pointers in the frames here, and a goroutine that ownyield stops keeps its
// stack as it is.

// OWNFIND does what ownfind does for the pointer in AX. It sets R13 to the
// location of the word, or goes to a label of OWNREST or to none, if there is no
// object.
#define OWNFIND \
	MOVQ	AX, R11 \
	SUBQ	runtime·ownPages+ownPageTable_base(SB), R11 \
	SHRQ	$const_logHeapArenaBytes, R11 \
	CMPQ	R11, $const_ownPagesArenas \
	JAE	outside \
	LEAQ	runtime·ownPages+ownPageTable_arenas(SB), R13 \
	MOVQ	(R13)(R11*8), R13 \
	TESTQ	R13, R13 \
	JEQ	none \
	MOVQ	AX, R11 \
	SHRQ	$const_ownPageShift, R11 \
	ANDL	$const_ownPageMask, R11 \
	ADDQ	R11, R13 \
	MOVL	AX, R11 \
	SUBL	ownPage_base(R13), R11 \
	MOVL	ownPage_divMul(R13), R12 \
	IMULQ	R12, R11 \
	SHRQ	$32, R11 \
	MOVQ	ownPage_words(R13), R13 \
	MOVWLZX	R13, R12 \
	CMPQ	R11, R12 \
	JAE	free \
	SHRQ	$16, R13 \
	LEAQ	(R13)(R11*8), R13

// OWNSUB does what ownsub does for the word at R13, or goes to a label of OWNREST
// with the value of the word in R12.
#define OWNSUB \
	MOVQ	(R13), R12 \
	TESTQ	R12, R12 \
	JEQ	other \
	TESTB	$const_ownDead, R12 \
	JNE	special \
	MOVQ	$-const_ownClaim, R12 \
	LOCK \
	XADDQ	R12, (R13) \
	SUBQ	$const_ownClaim, R12 \
	JLT	other \
	TESTB	$3, R12 \
	JNE	special

// OWNREST follows the code at none. It goes there if the object is permanent, if
// there is none, if it is watched and still has claims, or if it is a member of a family
// and the lower half of the word is not member. Else it goes to slow with the address of
// the word in R13 and its value in R12. Both are 0 if ownfindslow has to look for the
// object.
#define OWNREST(slow, member) \
special: \
	MOVL	R12, R11 \
	ANDL	$3, R11 \
	CMPL	R11, $const_ownPermanent \
	JEQ	none \
	CMPL	R11, $const_ownMember \
	JNE	other \
	CMPL	R12, $member \
	JNE	none \
other: \
	MOVQ	R12, R11 \
	SHRQ	$const_ownWatchedShift, R11 \
	CMPL	R11, $const_ownWatchedTop \
	JEQ	none \
	JMP	slow<>(SB) \
free: \
	CMPQ	R13, $const_ownPageFree \
	JNE	none \
	JMP	look \
outside: \
	TESTQ	AX, AX \
	JEQ	none \
	CMPB	runtime·ownPages+ownPageTable_beyond(SB), $0 \
	JEQ	none \
look: \
	XORL	R12, R12 \
	XORL	R13, R13 \
	JMP	slow<>(SB)

// func ownretain(p unsafe.Pointer)
TEXT runtime·ownretain<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-8
	OWNFIND
	MOVQ	(R13), R12
	TESTB	$const_ownDead, R12
	JNE	special
	MOVL	$const_ownClaim, R12
	LOCK
	XADDQ	R12, (R13)
	ADDQ	$const_ownClaim, R12
	TESTQ	R12, R12	// the sum may have overflowed
	JLE	other
	TESTB	$3, R12
	JNE	special
none:
	RET
	OWNREST(ownretainother, const_ownMemberOne)

// func owngive(p unsafe.Pointer)
TEXT runtime·owngive<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-8
	OWNFIND
	OWNSUB
none:
	RET
	OWNREST(owngiveother, const_ownMemberNone)

// func ownrelease(p unsafe.Pointer)
TEXT runtime·ownrelease<ABIInternal>(SB),NOSPLIT|NOFRAME,$0-8
	OWNFIND
	OWNSUB
none:
	CMPQ	(g_own+ownG_drop)(R14), $0
	JNE	drain
	RET
drain:
	XORL	R13, R13
	MOVL	$const_ownPermanent, R12
	JMP	ownreleaseother<>(SB)
	OWNREST(ownreleaseother, const_ownMemberNone)

// OWNOTHER calls the Go function fn with AX, R13 and R12. The first words of the
// frame are room for its arguments.
#define OWNOTHER(fn) \
	MOVQ	AX, 24(SP) \
	MOVQ	BX, 32(SP) \
	MOVQ	CX, 40(SP) \
	MOVQ	DX, 48(SP) \
	MOVQ	SI, 56(SP) \
	MOVQ	DI, 64(SP) \
	MOVQ	R8, 72(SP) \
	MOVQ	R9, 80(SP) \
	MOVQ	R10, 88(SP) \
	MOVQ	R15, 96(SP) \
	MOVQ	R13, BX \
	MOVQ	R12, CX \
	CALL	fn<ABIInternal>(SB) \
	MOVQ	24(SP), AX \
	MOVQ	32(SP), BX \
	MOVQ	40(SP), CX \
	MOVQ	48(SP), DX \
	MOVQ	56(SP), SI \
	MOVQ	64(SP), DI \
	MOVQ	72(SP), R8 \
	MOVQ	80(SP), R9 \
	MOVQ	88(SP), R10 \
	MOVQ	96(SP), R15 \
	RET

TEXT ownretainother<>(SB),NOSPLIT,$104
	OWNOTHER(runtime·ownretainslow)

// Compiled code does not call owngive, so there are no registers to preserve. This
// keeps nosplit stacks small, as below ownmove.
TEXT owngiveother<>(SB),NOSPLIT,$24
	MOVQ	R13, BX
	MOVQ	R12, CX
	CALL	runtime·owngiveslow<ABIInternal>(SB)
	RET

TEXT ownreleaseother<>(SB),NOSPLIT,$104
	OWNOTHER(runtime·ownreleaseslow)
