// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A row owns a complete, unshifted allocation. As with returned slices,
// its capacity and element width determine the exact release size.
// Growing the outer array relocates headers, never their allocations.
func rowSlice(t *types.Type) bool {
	return t != nil && t.IsSlice() && !t.HasShape() && t.Sym() == nil && fixedSlice(t.Elem())
}

func ownsElements(t *types.Type) bool { return pointerSlice(t) || rowSlice(t) }

func elementDestructor(t *types.Type) string {
	if rowSlice(t) {
		return "ownershipDropRows"
	}
	return "ownershipDropPointers"
}

func (c *checker) rowOwner(n ir.Node) *ir.Name {
	p, ok := n.(*ir.Name)
	if !ok || p == nil || !rowSlice(p.Type()) || c.live[p] <= 0 || c.growing[p] == nil {
		return nil
	}
	return p
}

// Only direct acquisition can commit a new row. No other argument
// can fail after the allocation and before the header store.
func (c *checker) appendRow(as *ir.AssignStmt, s *ir.Name) ir.Node {
	call, ok := as.Y.(*ir.CallExpr)
	if !ok || c.rowOwner(s) == nil || as.Def || !selfAppend(as, s) || call.IsDDD || len(call.Args) != 2 || len(call.Init()) != 0 || len(as.Init()) != 0 || c.rangeBorrows(s) {
		reject(as, "row append requires one fresh slice and an exclusive destination")
		return as
	}
	for _, loop := range c.loops {
		if loop.rangeRoot == s {
			reject(as, "cannot grow a collection during iteration")
			return as
		}
	}
	row, ok := call.Args[1].(*ir.CallExpr)
	if !ok || !types.IdenticalStrict(row.Type(), s.Type().Elem()) || len(row.Init()) != 0 {
		reject(as, "row must own fresh storage")
		return as
	}
	switch {
	case cloneCallee(row):
		c.checkedCall(row, false)
	case row.Op() == ir.OAPPEND && row.IsDDD && len(row.Args) == 2 && cloneBase(row.Args[0]) && types.IdenticalStrict(row.Type(), row.Args[1].Type()):
		v := row.Args[1]
		c.bulkSlice(v, false)
		elem := row.Type().Elem()
		clone := typecheck.LookupRuntime("ownershipCloneSlice", elem, elem)
		call.Args[1] = typecheck.Call(row.Pos(), clone, ir.Nodes{v, ir.NewUintptr(row.Pos(), elem.Size()), ir.NewBool(row.Pos(), nilSlice(row.Args[0]))}, false)
	default:
		reject(row, "row append requires an independent clone")
		return as
	}
	c.extend(s, 1)
	recordSliceStorage(call, c.growing[s])
	return as
}

// A bulk read borrows the selected row only for the operation. Do not
// lend the header as an ordinary slice variable or expose spare capacity.
func (c *checker) rowRead(n ir.Node) bool {
	if v, ok := n.(*ir.Name); ok && v.Class == ir.PAUTO && !v.Addrtaken() && !v.IsClosureVar() {
		if loop, ok := v.Defn.(*ir.RangeStmt); ok && loop.Value == v && loop.Def && c.rowOwner(loop.X) != nil {
			for _, l := range c.loops {
				if l.rangeRoot == loop.X {
					return true
				}
			}
		}
	}
	idx, ok := n.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || idx.RType != nil || len(idx.Init()) != 0 || c.rowOwner(idx.X) == nil {
		return false
	}
	c.value(idx.Index)
	c.proveIndex(idx)
	return true
}

func (c *checker) rangeRows(n *ir.RangeStmt) {
	s := c.rowOwner(n.X)
	if s == nil || !n.Def && (n.Key != nil || n.Value != nil) {
		reject(n, "row iteration requires a fresh index")
		return
	}
	if n.Key != nil && !ir.IsBlank(n.Key) {
		c.write(n.Key)
	}
	if n.Value != nil && !ir.IsBlank(n.Value) {
		v, ok := n.Value.(*ir.Name)
		if !ok || v.Defn != n || v.Curfn != c.fn || v.Class != ir.PAUTO || v.Addrtaken() || v.IsClosureVar() || !types.IdenticalStrict(v.Type(), s.Type().Elem()) {
			reject(n, "row iteration requires a private row binding")
			return
		}
	}
	c.loop(n, nil, s)
}

// A named clone can move straight into the following append while
// retaining the length of its source as a scalar. Never move a call
// past another operation or redirect a later read to a changed source.
func foldRowTransfers(fn *ir.Func) {
	var candidates ir.NameSet
	for _, s := range fn.Dcl {
		if rowSlice(s.Type()) && s.Class == ir.PAUTO {
			candidates.Add(s)
		}
	}
	if len(candidates) == 0 {
		return
	}
	type transfer struct {
		call  *ir.CallExpr
		dest  *ir.CallExpr
		src   *ir.Name
		reads []*ir.UnaryExpr
	}
	moves := make(map[*ir.Name]*transfer)
	ir.Visit(fn, func(n ir.Node) {
		statementLists(n, func(body *ir.Nodes) {
			list := *body
			for i := 1; i < len(list); i++ {
				as, ok := list[i].(*ir.AssignStmt)
				if !ok || as.Def || len(as.Init()) != 0 {
					continue
				}
				s, ok := as.X.(*ir.Name)
				if !ok || !candidates.Has(s) || !selfAppend(as, s) {
					continue
				}
				app := as.Y.(*ir.CallExpr)
				if app.IsDDD || len(app.Args) != 2 || len(app.Init()) != 0 {
					continue
				}
				x, ok := app.Args[1].(*ir.Name)
				if !ok || !sourceName(fn, x) || x.Class != ir.PAUTO || x.Addrtaken() {
					continue
				}
				def, ok := list[i-1].(*ir.AssignStmt)
				if !ok || x.Defn != def || def.X != x || !def.Def || !declarationsOnly(def.Init()) || len(def.Init()) != 1 {
					continue
				}
				decl, ok := def.Init()[0].(*ir.Decl)
				if !ok || decl.X != x {
					continue
				}
				call, ok := def.Y.(*ir.CallExpr)
				if !ok || !cloneCallee(call) || !types.IdenticalStrict(x.Type(), call.Type()) {
					continue
				}
				src, ok := call.Args[len(call.Args)-1].(*ir.Name)
				if !ok || !assignmentName(fn, src) {
					continue
				}
				moves[x] = &transfer{call: call, dest: app, src: src}
			}
		})
	})
	if len(moves) == 0 {
		return
	}
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		switch n := n.(type) {
		case *ir.ClosureExpr:
			for _, x := range n.Func.ClosureVars {
				delete(moves, x.Canonical())
			}
		case *ir.Name:
			if m := moves[n]; m != nil && w.parent != n.Defn && w.parent != m.dest {
				switch p := w.parent.(type) {
				case *ir.Decl:
				case *ir.UnaryExpr:
					if p.Op() == ir.OLEN && len(p.Init()) == 0 {
						m.reads = append(m.reads, p)
						return false
					}
					delete(moves, n)
				default:
					delete(moves, n)
				}
			}
			return false
		}
		return w.children(n)
	}
	w.children(fn)
	if len(moves) == 0 {
		return
	}
	replacements := make(map[ir.Node]ir.Node)
	for _, x := range fn.Dcl {
		m := moves[x]
		if m == nil {
			continue
		}
		m.dest.Args[1] = m.call
		if len(m.reads) == 0 {
			replacements[x.Defn] = typecheck.Stmt(ir.NewBlockStmt(x.Pos(), nil))
		} else {
			length := ir.NewUnaryExpr(x.Pos(), ir.OLEN, m.src)
			init := ir.NewAssignStmt(x.Pos(), nil, length)
			size := bindOwnerSlot(fn, init, types.Types[types.TINT])
			replacements[x.Defn] = typecheck.Stmt(init)
			for _, read := range m.reads {
				replacements[read] = size
			}
		}
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		if v := replacements[n]; v != nil {
			return v
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.EditChildren(fn, edit)
	fn.Dcl = slices.DeleteFunc(fn.Dcl, func(x *ir.Name) bool { return moves[x] != nil })
}
