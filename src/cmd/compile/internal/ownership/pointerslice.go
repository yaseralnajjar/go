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
	return t != nil && t.IsSlice() && pointer(t.Elem()) && validOwnedBytes(t.Elem().Elem().Size())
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
	if !direct || !ok || s.Class != ir.PAUTO || s.AutoTemp() || s.Addrtaken() || s.Curfn != c.fn || s.IsClosureVar() || s.Type().HasShape() || s.Type().Sym() != nil || c.frame != nil {
		reject(n, "pointer slice requires a private local header")
		return n
	}
	pos := n.Pos()
	if n.Y == nil && s.Defn == nil && c.live[s] == 0 {
		c.declare(s)
		if c.growing == nil {
			c.growing = make(map[*ir.Name]*ir.Name)
		}
		record := c.sliceRecord(s)
		c.heap = append(c.heap, s)
		return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{n, ir.NewAssignStmt(pos, record, nil)}))
	}
	call, ok := n.Y.(*ir.CallExpr)
	if !ok || call.Op() != ir.OAPPEND || call.IsDDD || len(call.Args) != 2 || call.Args[0] != s || len(call.Init()) != 0 || len(n.Init()) != 0 || c.pointerSliceOwner(s) == nil {
		reject(n, "pointer slice requires a zero declaration or a single owner append")
		return n
	}
	for _, l := range c.loops {
		if l.rangeRoot == s {
			reject(n, "cannot grow a pointer slice borrowed by range")
			return n
		}
	}
	p, ok := call.Args[1].(*ir.Name)
	if !ok || p.Curfn != c.fn || p.Class != ir.PAUTO || p.IsClosureVar() || p.Addrtaken() || c.dropSlot(p) != p || !types.Identical(p.Type(), s.Type().Elem()) {
		reject(n, "pointer append requires a named owner")
		return n
	}
	if _, slot, ok := c.move(n, p); !ok {
		return n
	} else if slot < 0 {
		reject(n, "pointer append requires a heap owner")
		return n
	}
	c.guardDrop(p)
	c.extend(s, 1)
	elem := p.Type()
	record := c.growing[s]
	if typecheck.Target.OwnershipAppends == nil {
		typecheck.Target.OwnershipAppends = make(map[*ir.CallExpr]*ir.Name)
	}
	typecheck.Target.OwnershipAppends[call] = record
	clear := ir.NewAssignStmt(pos, p, ir.NewNilExpr(pos, elem))
	return typecheck.Stmt(ir.NewBlockStmt(pos, ir.Nodes{n, clear}))
}

// The range value borrows the slice's contents for the current iteration.
// All dynamic indices share the same loan, including explicit s[i] uses.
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
	for _, root := range c.borrowRoots {
		if root == s {
			reject(idx, "pointer replacement conflicts with an element borrow")
			return as
		}
	}
	c.value(idx.Index)
	c.proveIndex(idx)
	if !idx.Bounded() {
		reject(idx, "pointer replacement requires a proven index")
		return as
	}
	return c.storeEntry(as, idx, direct)
}
