// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssagen

import (
	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ssa"
	"cmd/compile/internal/types"
)

// ownershipAppendBuffer implements the stack-only part of growsliceBuf for
// an exclusive, monotonically growing scalar slice. Once the backing array
// leaves the frame, every subsequent growth goes to ownershipGrowSlice.
func (s *state) ownershipAppendBuffer(grow, assign *ssa.Block, info *backingStoreInfo, p, length, capacity *ssa.Value, elem *types.Type) *ssa.Block {
	width := elem.Size()
	if width <= 0 || width > 8 || width&(width-1) != 0 || info.K*width != 32 {
		base.Fatalf("invalid ownership append buffer layout")
	}
	next := s.f.NewBlock(ssa.BlockPlain)
	fits := s.f.NewBlock(ssa.BlockPlain)
	clear := s.f.NewBlock(ssa.BlockPlain)
	use := s.f.NewBlock(ssa.BlockPlain)
	integer, boolean := types.Types[types.TINT], types.Types[types.TBOOL]

	s.startBlock(grow)
	buf := s.addr(info.store)
	empty := s.newValue2(s.ssaOp(ir.OEQ, integer), boolean, capacity, s.constInt(integer, 0))
	onStack := s.newValue2(ssa.OpEqPtr, boolean, p, buf)
	available := s.newValue2(ssa.OpOrB, boolean, empty, onStack)
	small := s.newValue2(s.ssaOp(ir.OLE, types.Types[types.TUINT]), boolean, length, s.constInt(integer, info.K))
	useBuf := s.newValue2(ssa.OpAndB, boolean, small, available)
	b := s.endBlock()
	b.Kind = ssa.BlockIf
	b.SetControl(useBuf)
	b.AddEdgeTo(fits)
	b.AddEdgeTo(next)

	s.startBlock(fits)
	b = s.endBlock()
	b.Kind = ssa.BlockIf
	b.SetControl(empty)
	b.AddEdgeTo(clear)
	b.AddEdgeTo(use)

	s.startBlock(clear)
	s.zero(info.store.Type(), buf)
	s.endBlock().AddEdgeTo(use)

	s.startBlock(use)
	// Go's first four pointer-free size classes are 8, 16, 24 and 32
	// bytes. Round in elements so cap agrees with ordinary growsliceBuf.
	quantum := 8 / width
	rounded := s.newValue2(s.ssaOp(ir.OADD, integer), integer, length, s.constInt(integer, quantum-1))
	s.vars[capVar] = s.newValue2(s.ssaOp(ir.OAND, integer), integer, rounded, s.constInt(integer, -quantum))
	s.vars[ptrVar] = buf
	s.vars[lenVar] = length
	s.endBlock().AddEdgeTo(assign)
	return next
}
