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
// an exclusive, growing slice. Once the backing array
// leaves the frame, every subsequent growth goes to ownershipGrowSlice.
func (s *state) ownershipAppendBuffer(grow, assign *ssa.Block, info *backingStoreInfo, p, length, capacity *ssa.Value, elem *types.Type) *ssa.Block {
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
	s.vars[capVar] = s.ownershipBufferCap(info, elem, length)
	s.vars[ptrVar] = buf
	s.vars[lenVar] = length
	s.endBlock().AddEdgeTo(assign)
	return next
}

// ownershipBorrowFrame exposes the capacity moveSliceNoCapNoScan would
// choose for the small append buffer. The borrow ends before the owning
// frame returns. An allocation already on the heap retains its capacity.
func (s *state) ownershipBorrowFrame(owner ir.Node, slice *ssa.Value) *ssa.Value {
	info := s.getBackingStoreInfo(owner)
	if info == nil {
		return slice
	}
	elem := slice.Type.Elem()
	integer := types.Types[types.TINT]
	ptr := s.newValue1(ssa.OpSlicePtr, types.NewPtr(elem), slice)
	length := s.newValue1(ssa.OpSliceLen, integer, slice)
	capacity := s.newValue1(ssa.OpSliceCap, integer, slice)
	inBuffer := s.newValue2(ssa.OpEqPtr, types.Types[types.TBOOL], ptr, s.addr(info.store))
	trimmed := s.ownershipBufferCap(info, elem, length)
	capacity = s.newValue3(ssa.OpCondSelect, integer, trimmed, capacity, inBuffer)
	return s.newValue3(ssa.OpSliceMake, slice.Type, ptr, length, capacity)
}

// Go's first four pointer-free size classes are 8, 16, 24 and 32 bytes.
func (s *state) ownershipBufferCap(info *backingStoreInfo, elem *types.Type, length *ssa.Value) *ssa.Value {
	width := elem.Size()
	if width <= 0 || width > 32 || info.K != 32/width {
		base.Fatalf("invalid ownership append buffer layout")
	}
	// Round the request to a whole size class, then expose only
	// complete elements. Both divisors are compile-time constants.
	if width%8 == 0 {
		return length
	}
	integer := types.Types[types.TINT]
	w := s.constInt(integer, width)
	size := s.newValue2(s.ssaOp(ir.OMUL, integer), integer, length, w)
	size = s.newValue2(s.ssaOp(ir.OADD, integer), integer, size, s.constInt(integer, 7))
	size = s.newValue2(s.ssaOp(ir.OAND, integer), integer, size, s.constInt(integer, -8))
	return s.newValue2(s.ssaOp(ir.ODIV, integer), integer, size, w)
}

// Align the body of a rotated, two-block loop without calls. The
// amd64 assembler may pad a compare and branch at a 32-byte boundary.
// Aligning the body can keep the whole loop in one such block. The
// initial jump and the backedge both skip the padding. Leave loops
// with profile data to the normal alignment policy.
func ownershipAlignLoop(body *ssa.Block) bool {
	if body.Hotness != ssa.HotInitialNotFlowIn || body.Kind != ssa.BlockPlain || len(body.Preds) != 1 || len(body.Succs) != 1 {
		return false
	}
	test := body.Succs[0].Block()
	if test != body.Preds[0].Block() || len(test.Succs) != 2 {
		return false
	}
	for _, b := range []*ssa.Block{body, test} {
		for _, v := range b.Values {
			if v.Op.IsCall() {
				return false
			}
		}
	}
	return true
}
