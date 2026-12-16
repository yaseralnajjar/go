// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// All Linux/amd64 ownership entries start on the initial process stack.
// Check CPU and OS support before executing any target-specific code.
#ifndef GOAMD64_v1
	CALL runtime·ownershipCheckCPU<ABIInternal>(SB)
#endif
	// Save the argument count before changing stacks. The checked test
	// harness never receives pointers into the kernel argument block.
	MOVQ (SP), AX
	MOVQ AX, runtime·ownershipProcess+ownershipProcessState_argc(SB)
	// The ownership entry skips runtime init. Select the stock
	// memmove and memclr paths before starting any other threads.
	XORL AX, AX
	CPUID
	CMPL AX, $7
	JB copy_done
	MOVL $7, AX
	XORL CX, CX
	CPUID
	TESTL $(1<<9), BX // ERMS
	JZ copy_avx
	MOVB $1, internal∕cpu·X86+const_offsetX86HasERMS(SB)
copy_avx:
	MOVL BX, R8
	MOVL $1, AX
	CPUID
	ANDL $((1<<27)|(1<<28)), CX // OSXSAVE and AVX
	CMPL CX, $((1<<27)|(1<<28))
	JNE copy_done
	XORL CX, CX
	XGETBV
	ANDL $6, AX // OS saves both XMM and YMM state
	CMPL AX, $6
	JNE copy_done
	MOVB $const_avxSupported, runtime·memmoveBits(SB)
	TESTL $(1<<5), R8 // AVX2
	JZ copy_done
	MOVB $1, internal∕cpu·X86+const_offsetX86HasAVX2(SB)
copy_done:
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
#ifdef GOOWNERSHIP_OS
	LEAQ 8(SP), AX // argv
	CALL runtime·ownershipInitArgs<ABIInternal>(SB)
#endif
