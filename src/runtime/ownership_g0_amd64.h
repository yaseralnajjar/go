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
	MOVQ runtime·ownershipProcess+ownershipProcessState_argc(SB), AX
	LEAQ 16(SP)(AX*8), AX // envp, immediately after argv's terminating nil
	CALL runtime·ownershipInitCPU<ABIInternal>(SB)
#ifdef GOOWNERSHIP_OS
	LEAQ 8(SP), AX // argv
	CALL runtime·ownershipInitArgs<ABIInternal>(SB)
#endif
