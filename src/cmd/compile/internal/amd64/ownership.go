// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package amd64

import (
	"cmd/compile/internal/ssa"
	"cmd/compile/internal/ssagen"
	"cmd/internal/obj"
	"cmd/internal/obj/x86"
	"internal/abi/ownershipabi"
)

// The linker measures the largest recursive step reachable from each
// stack. SP here is exactly the caller SP seen by ownershipStackCheck.
// Keep the slow call at its original position and depth so the linker
// can verify it before granting a fresh budget to any recursive edge.
func ownershipStackCheck(s *ssagen.State, v *ssa.Value) {
	if s.ABI != obj.ABIInternal || v.Aux.(*ssa.AuxCall).Fn.ABI() != obj.ABIInternal {
		v.Fatalf("ownership stack check requires the internal ABI")
	}
	cmp := s.Prog(x86.ACMPQ)
	cmp.From.Type = obj.TYPE_REG
	cmp.From.Reg = x86.REG_SP
	cmp.To.Type = obj.TYPE_MEM
	cmp.To.Reg = x86.REG_R14
	cmp.To.Offset = ownershipabi.RecursiveGuardOffset
	ok := s.Prog(x86.AJCC)
	ok.To.Type = obj.TYPE_BRANCH
	s.Call(v)
	ok.To.SetTarget(s.Pc())
}
