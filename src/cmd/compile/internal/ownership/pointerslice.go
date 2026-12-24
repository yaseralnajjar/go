// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A pointer slice has one non-nil owner for every index below len.
// Neither copies of its header nor addresses of its slots may escape.
// Borrowing an element reaches the object, never the backing array.
func pointerSlice(t *types.Type) bool {
	if t == nil || !t.IsSlice() || !pointer(t.Elem()) {
		return false
	}
	// In []*T the element is an explicit pointer and its scalar
	// pointee has a fixed representation within each instantiation.
	// A pointer shape alone erases the pointee type.
	p := t.Elem()
	if t.HasShape() && (t.IsShape() || p.IsShape() || !scalar(p.Elem())) {
		return false
	}
	return validOwnedBytes(p.Elem().Size())
}

func (c *checker) pointerSliceOwner(n ir.Node) *ir.Name {
	p, ok := n.(*ir.Name)
	if !ok || !pointerSlice(p.Type()) || c.live[p] <= 0 || c.growing[p] == nil {
		return nil
	}
	return p
}

func (c *checker) pointerSliceAssign(n *ir.AssignStmt, direct bool) ir.Node {
	s, ok := n.X.(*ir.Name)
	if !direct || !ok || s.Class != ir.PAUTO || s.AutoTemp() || s.Addrtaken() || s.Curfn != c.fn || s.IsClosureVar() || s.Type().Sym() != nil || c.frame != nil && !rowSlice(s.Type()) {
		reject(n, "pointer slice requires a private local header")
		return n
	}
	pos := n.Pos()
	if c.live[s] == 0 && emptyPointerSlice(n, s) {
		c.declare(s)
		if c.growing == nil {
			c.growing = make(map[*ir.Name]*ir.Name)
		}
		record := c.sliceRecord(s)
		c.heap = append(c.heap, s)
		zero := typecheck.Stmt(ir.NewAssignStmt(pos, record, nil))
		if c.frame != nil {
			n.PtrInit().Append(zero)
			return n
		}
		return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{n, zero}))
	}
	if rowSlice(s.Type()) {
		return c.appendRow(n, s)
	}
	if v, ok := n.Y.(*ir.SliceExpr); ok {
		return c.truncatePointers(n, s, v)
	}
	call, ok := n.Y.(*ir.CallExpr)
	if !ok || call.Op() != ir.OAPPEND || call.IsDDD || len(call.Args) < 2 || call.Args[0] != s || len(call.Init()) != 0 || len(n.Init()) != 0 || c.pointerSliceOwner(s) == nil {
		reject(n, "pointer slice requires a zero declaration or an owner append")
		return n
	}
	for _, l := range c.loops {
		if l.rangeRoot == s {
			reject(n, "cannot grow a pointer slice borrowed by range")
			return n
		}
	}
	elem := s.Type().Elem()
	args := call.Args[1:]
	var init, clears ir.Nodes
	for i, arg := range args {
		if len(arg.Init()) != 0 || !types.Identical(arg.Type(), elem) {
			reject(arg, "pointer append requires a matching owner")
			return n
		}
		p, named := arg.(*ir.Name)
		if named {
			if p.Curfn != c.fn || p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() || c.dropSlot(p) != p {
				reject(n, "pointer append requires a local owner")
				return n
			}
			if _, slot, ok := c.move(n, p); !ok {
				return n
			} else if slot < 0 {
				reject(n, "pointer append requires a heap owner")
				return n
			}
			c.guardDrop(p)
		} else {
			if len(args) != 1 {
				reject(arg, "pointer append requires separately checked owners")
				return n
			}
			p = typecheck.TempAt(pos, c.fn, elem)
			init = c.freshPointerElement(p, arg)
			if init == nil {
				return n
			}
			args[i] = p
		}
		clears = append(clears, ir.NewAssignStmt(pos, p, ir.NewNilExpr(pos, elem)))
	}
	c.extend(s, int64(len(args)))
	record := c.growing[s]
	recordSliceStorage(call, record)
	return typecheck.Stmt(ir.NewBlockStmt(pos, append(append(init, n), clears...)))
}

// A reserved array can have uninitialized slots only above len. Keep the
// initial backing storage on the stack. As for a nil slice, the first
// growth that allocates storage records the new obligation.
func emptyPointerSlice(as *ir.AssignStmt, s *ir.Name) bool {
	if as.Y == nil {
		return s.Defn == nil
	}
	if s.Defn != as || len(as.Y.Init()) != 0 {
		return false
	}
	if ir.IsNil(as.Y) {
		return true
	}
	m, ok := as.Y.(*ir.MakeExpr)
	if !ok || m.Op() != ir.OMAKESLICE || !integerLiteral(m.Len, 0) {
		return false
	}
	if m.Cap == nil {
		return true
	}
	capacity := bound(m.Cap, -1)
	return len(m.Cap.Init()) == 0 && capacity >= 0 && capacity <= ir.MaxImplicitStackVarSize/s.Type().Elem().Size()
}

// Cutting a suffix retires exactly those elements. The old header still
// owns the backing array, so a later append can reuse its capacity. Save
// the split point once and prohibit a panic between drain and commit.
func (c *checker) truncatePointers(as *ir.AssignStmt, s *ir.Name, v *ir.SliceExpr) ir.Node {
	if as.Def || len(as.Init()) != 0 || c.pointerSliceOwner(s) == nil || c.pinned[s] || c.observed[s] || c.rangeBorrows(s) ||
		v.X != s || v.Op() != ir.OSLICE || v.Max != nil || len(v.Init()) != 0 ||
		v.Low != nil && !integerLiteral(v.Low, 0) || v.High == nil || len(v.High.Init()) != 0 {
		reject(as, "pointer truncation requires an exclusive prefix")
		return as
	}
	for _, l := range c.loops {
		if l.rangeRoot == s {
			reject(as, "cannot shorten a pointer slice during range")
			return as
		}
	}
	e := c.extents[s]
	hi := bound(v.High, -1)
	if fromEnd(v.High, s, e.length) {
		hi = e.length - bound(v.High.(*ir.BinaryExpr).Y, -1)
	}
	if hi < 0 || hi > e.length {
		reject(as, "pointer truncation requires a proven prefix of initialized elements")
		return as
	}
	e.length = hi
	c.setExtent(s, e)

	pos := as.Pos()
	cut := typecheck.TempAt(pos, c.fn, v.High.Type())
	save := ir.NewAssignStmt(pos, cut, v.High)
	tail := ir.NewSliceExpr(pos, ir.OSLICE, s, cut, nil, nil)
	tail.SetBounded(true)
	v.High = cut
	// The cut was checked against the initialized prefix. Preserve
	// that fact when the temporary replaces the original expression.
	c.lengthWindows[v] = s
	v.SetBounded(true)
	elem := s.Type().Elem()
	drop := typecheck.Call(pos, typecheck.LookupRuntime("ownershipDropPointers", elem), ir.Nodes{tail, ir.NewUintptr(pos, elem.Elem().Size())}, false)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{save, drop, as}))
}

// Each element owns a distinct object. Give it a logical interval the
// size of the object so that field offsets remain relative to the object,
// even when its pointer moves to a different backing array. If several
// elements are possible, a later field selection must not narrow the
// loan to a field of the first possible object.
func pointerElementLoan(s *ir.Name, index ir.Node) loan {
	return whole(s).indexed(index, s.Type().Elem().Elem().Size())
}

// A range value borrows an unknown element for the current iteration.
// Named indexed borrows have their own control-flow lifetime proof.
func (c *checker) rangeBorrows(s *ir.Name) bool {
	for q, root := range c.borrowRoots {
		if root == s && c.reborrows[q].root == nil {
			return true
		}
	}
	return false
}

func (c *checker) rangePointers(n *ir.RangeStmt) {
	s := c.pointerSliceOwner(n.X)
	if s == nil || !n.Def && (n.Key != nil || n.Value != nil) {
		reject(n, "pointer slice range requires fresh iteration variables")
		return
	}
	if n.Key != nil && !ir.IsBlank(n.Key) {
		c.write(n.Key)
	}
	if n.Value != nil && !ir.IsBlank(n.Value) {
		v, ok := n.Value.(*ir.Name)
		if !ok || v.Defn != n || v.Curfn != c.fn || v.Addrtaken() || v.IsClosureVar() || !types.Identical(v.Type(), s.Type().Elem()) {
			reject(n, "pointer range value requires a local borrow")
			return
		}
		if c.borrowRoots == nil {
			c.borrowRoots = make(map[*ir.Name]*ir.Name)
		}
		c.borrowRoots[v] = s
		defer delete(c.borrowRoots, v)
	}
	c.loop(n, nil, s)
}

// A replacement invalidates element borrows, unlike growing the backing
// array. A range key alone does not borrow an element. A value does.
func (c *checker) replacePointerElement(as *ir.AssignStmt, idx *ir.IndexExpr, direct bool) ir.Node {
	s := c.pointerSliceOwner(idx.X)
	if s == nil || c.pinned[s] || c.observed[s] || len(idx.Init()) != 0 || idx.RType != nil {
		reject(idx, "pointer replacement requires an exclusive slice")
		return as
	}
	if c.rangeBorrows(s) {
		reject(idx, "pointer replacement conflicts with an element borrow")
		return as
	}
	c.value(idx.Index)
	c.proveIndex(idx)
	if !idx.Bounded() {
		reject(idx, "pointer replacement requires a proven index")
		return as
	}
	return c.storeEntry(as, idx, direct)
}

// Replacing a small, pointer-free value consumes the source without
// exposing its address. The destination has exactly one live owner,
// no outstanding element loans and no observable pointer identity.
// A source that already needs heap storage still transfers its pointer.
func reusePointerElement(idx *ir.IndexExpr) bool {
	if idx.Op() != ir.OINDEX || !pointerSlice(idx.X.Type()) {
		return false
	}
	t := idx.Type().Elem()
	return scalar(t) || smallAggregate(t)
}

func (c *checker) elementLiteral(v ir.Node) ir.Node {
	lit, ok := v.(*ir.AddrExpr)
	if ok && lit.Op() == ir.OPTRLIT && lit.Prealloc == nil && smallAggregate(lit.X.Type()) && c.plainLiteral(lit.X) {
		return lit.X
	}
	return nil
}

// Evaluate the index before any calls in the literal. Snapshot every
// field, including reads of the old element, before the first write.
func (c *checker) replaceElementValue(idx *ir.IndexExpr, v ir.Node) ir.Node {
	pos := idx.Pos()
	if n, ok := v.(*ir.UnaryExpr); ok && n.Op() == ir.ONEW && n.X.Op() == ir.OTYPE {
		return typecheck.Stmt(ir.NewAssignStmt(pos, ir.NewStarExpr(pos, idx), ir.NewZero(pos, idx.Type().Elem())))
	}
	lit := c.elementLiteral(v)
	if lit == nil {
		return nil
	}
	i := typecheck.TempAt(pos, c.fn, idx.Index.Type())
	val := typecheck.TempAt(pos, c.fn, lit.Type())
	index := ir.NewAssignStmt(pos, i, idx.Index)
	idx.Index = i
	eval := ir.NewAssignStmt(pos, val, lit)
	store := ir.NewAssignStmt(pos, ir.NewStarExpr(pos, idx), val)
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{index, eval, store}))
}

// An inline acquisition is live only between the successful initializer
// and the append. Finish evaluating literal fields before allocating, and
// check a fallible factory before making its result visible in the slice.
func (c *checker) freshPointerElement(p *ir.Name, v ir.Node) ir.Nodes {
	pos := v.Pos()
	if lit := c.elementLiteral(v); lit != nil {
		val := typecheck.TempAt(pos, c.fn, lit.Type())
		eval := ir.NewAssignStmt(pos, val, lit)
		alloc := ir.NewAssignStmt(pos, p, heapNew(v))
		store := ir.NewAssignStmt(pos, ir.NewStarExpr(pos, p), val)
		return ir.Nodes{eval, alloc, store}
	}
	if !c.acquireElement(v) {
		reject(v, "pointer append requires a fresh allocation or local owner")
		return nil
	}
	if v.Op() == ir.ONEW {
		v = heapNew(v)
	}
	as := typecheck.Stmt(ir.NewAssignStmt(pos, p, v)).(*ir.AssignStmt)
	if c.signals.owner(directTarget(v)) {
		return ir.Nodes{c.guardAcquisition(as, nil)}
	}
	return ir.Nodes{as}
}

// Local results are provisional until every body in the package has
// been checked. Reuse the final result audit for pointer replacements.
func (c *checker) acquireElement(v ir.Node) bool {
	if !c.acquire(v, true) {
		return false
	}
	if call, ok := v.(*ir.CallExpr); ok {
		if !freshPointerCall(call, true) {
			return false
		}
		c.factoryCalls = append(c.factoryCalls, call)
	}
	return true
}
