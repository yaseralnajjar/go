// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A load immediately followed by removing exactly the last element
// transfers ownership. No user operation may observe the temporary hole.
// Keep the declaration and shortening as separate statements so the
// usual lexical cleanup applies to the destination.
type pointerTakes map[*ir.AssignStmt]*ir.AssignStmt

// Both operations must refer to len(s)-1. Permit a local index
// defined by the immediately preceding statement. Its initializer
// reads only the same private header, so repeating it cannot change
// the value or duplicate a side effect.
func lastPointer(a ir.Node, s *ir.Name, high ir.Node, preceding ir.Nodes) ir.Node {
	idx, ok := a.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.X != s || idx.RType != nil || len(idx.Init()) != 0 {
		return nil
	}
	if fromEnd(idx.Index, s, 1) && fromEnd(high, s, 1) {
		return high
	}
	i, ok := idx.Index.(*ir.Name)
	if !ok || i != high || len(preceding) == 0 || i.Class != ir.PAUTO || i.Curfn != s.Curfn || i.Addrtaken() || i.IsClosureVar() || i.AutoTemp() {
		return nil
	}
	def, ok := preceding[len(preceding)-1].(*ir.AssignStmt)
	if !ok || !def.Def || i.Defn != def || def.X != i || !recordDecl(def, i) || !fromEnd(def.Y, s, 1) {
		return nil
	}
	return ir.DeepCopy(def.Pos(), def.Y)
}

func takeBinding(fn *ir.Func, load, shorten *ir.AssignStmt) (*ir.Name, *ir.Name) {
	if load == nil || shorten == nil || !load.Def || shorten.Def || len(shorten.Init()) != 0 {
		return nil, nil
	}
	s, ok := shorten.X.(*ir.Name)
	if !ok || !pointerSlice(s.Type()) {
		return nil, nil
	}
	q, ok := load.X.(*ir.Name)
	if !ok || q.Curfn != fn || q.Class != ir.PAUTO || q.AutoTemp() || q.Defn != load || !recordDecl(load, q) ||
		q.Addrtaken() || q.IsClosureVar() || !types.Identical(q.Type(), s.Type().Elem()) {
		return nil, nil
	}
	v, ok := shorten.Y.(*ir.SliceExpr)
	if !ok || v.Op() != ir.OSLICE || v.X != s || len(v.Init()) != 0 || v.Max != nil ||
		v.Low != nil && !integerLiteral(v.Low, 0) || v.High == nil {
		return nil, nil
	}
	return s, q
}

func (c *checker) takePointer(load, shorten *ir.AssignStmt, preceding ir.Nodes) bool {
	s, q := takeBinding(c.fn, load, shorten)
	if s == nil || c.pointerSliceOwner(s) == nil || c.extents[s].length < 1 || c.rangeBorrows(s) ||
		c.pinned[s] || c.observed[s] || c.joined[q] != nil || c.live[q] != 0 || c.workers.phases.resume[shorten] {
		return false
	}
	for _, loop := range c.loops {
		if loop.rangeRoot == s {
			return false
		}
	}
	if _, captured := c.captureDrops[q]; captured {
		return false
	}
	cut := shorten.Y.(*ir.SliceExpr)
	high := lastPointer(load.Y, s, cut.High, preceding)
	if high == nil {
		return false
	}
	cut.High = high
	cut.SetBounded(true)
	// Clearing a slot in non-GC storage must not emit a heap write
	// barrier, including when SSA optimizations are disabled.
	elem := s.Type().Elem()
	load.Y = typecheck.Call(load.Pos(), typecheck.LookupRuntime("ownershipTakePointer", elem, elem), ir.Nodes{s}, false)
	e := c.extents[s]
	e.length--
	c.setExtent(s, e)
	delete(c.reborrows, q)
	c.declare(q)
	c.heap = append(c.heap, q)
	if c.takes == nil {
		c.takes = make(pointerTakes)
	}
	c.takes[load] = shorten
	return true
}

// Recover the transfer from the actual predecessor chain. The extent
// verifier separately proves that each incoming path has an element.
func (takes pointerTakes) valid(fn *ir.Func, f *forwardFlow, point *flowPoint) *ir.AssignStmt {
	if len(point.pred) != 1 {
		return nil
	}
	prev := point.pred[0]
	if len(f.next[prev]) != 1 || f.next[prev][0] != point {
		return nil
	}
	load, _ := f.stmt[prev].(*ir.AssignStmt)
	shorten, _ := f.stmt[point].(*ir.AssignStmt)
	if load == nil || shorten == nil || takes[load] != shorten || borrowRuntimeCall(load.Y) != "ownershipTakePointer" {
		return nil
	}
	s, q := takeBinding(fn, load, shorten)
	call := load.Y.(*ir.CallExpr)
	if s == nil || len(call.Init()) != 0 || len(call.Args) != 1 || call.Args[0] != s ||
		!types.Identical(call.Type(), q.Type()) {
		return nil
	}
	cut := shorten.Y.(*ir.SliceExpr)
	if !cut.Bounded() || !fromEnd(cut.High, s, 1) {
		return nil
	}
	return load
}
