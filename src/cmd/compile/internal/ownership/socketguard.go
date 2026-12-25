// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Keep one concrete object per binding and family, even if the same
// assertion executes more than once. The address of the slot is only
// available on the success edge. Ordinary borrow checking then governs
// pointers into it, including mutations and repeated loans.
type socketSlots struct {
	bySource map[*ir.Name][]*ir.Name
	reads    map[*ir.IndexExpr]bool
}

func (s socketSlots) byteAt(pos src.XPos, x *ir.Name, i int64) ir.Node {
	b := ir.NewIndexExpr(pos, x, ir.NewInt(pos, i))
	s.reads[b] = true
	return typecheck.Expr(b)
}

func (s socketSlots) materialize(fn *ir.Func, locals ir.NameSet) {
	var dead ir.NameSet
	ir.VisitList(fn.Body, func(n ir.Node) {
		branch, ok := n.(*ir.IfStmt)
		if !ok || len(branch.Init()) != 1 {
			return
		}
		as, ok := branch.Init()[0].(*ir.AssignListStmt)
		if !ok || as.Op() != ir.OAS2 || len(as.Rhs) != 2 || !guardPair(fn, as, false) || branch.Cond != as.Lhs[1] {
			return
		}
		test := guardedAssertion(fn, as)
		if test == nil || !pointer(test.Type()) {
			return
		}
		x, _ := test.X.(*ir.Name)
		if !locals.Has(x) {
			return
		}
		t := test.Type().Elem()
		family := inetFamily(t)
		if family == 0 {
			return
		}
		ptr := as.Lhs[0].(*ir.Name)
		if slices.ContainsFunc(branch.Else, func(stmt ir.Node) bool { return ir.Any(stmt, func(n ir.Node) bool { return n == ptr }) }) {
			return
		}
		pos := as.Pos()
		var slot *ir.Name
		for _, v := range s.bySource[x] {
			if types.Identical(v.Type(), t) {
				slot = v
				break
			}
		}
		if slot == nil {
			slot = fn.NewLocal(pos, typecheck.LookupNum(".ownershipAddress", len(fn.Dcl)), t)
			s.bySource[x] = append(s.bySource[x], slot)
		}
		// The inner tuple only holds the two assertion temporaries.
		inner := as.Rhs[0].Init()[0].(*ir.AssignListStmt)
		for _, v := range inner.Lhs {
			dead.Add(v.(*ir.Name))
		}
		success := as.Lhs[1].(*ir.Name)
		cond := typecheck.Expr(ir.NewBinaryExpr(pos, ir.OEQ, s.byteAt(pos, x, 0), ir.NewInt(pos, family)))
		flag := ir.NewAssignStmt(pos, success, cond)
		flag.Def = true
		success.Defn = flag
		flag.SetInit(as.Init()[1:])
		branch.SetInit(ir.Nodes{typecheck.Stmt(flag)})
		loan := ir.NewAssignStmt(pos, ptr, ir.NewAddrExpr(pos, slot))
		loan.Def = true
		ptr.Defn = loan
		loan.SetInit(as.Init()[:1:1])
		branch.Body = slices.Insert(branch.Body, 0, typecheck.Stmt(loan))
	})
	if len(dead) == 0 {
		return
	}
	fn.Dcl = slices.DeleteFunc(fn.Dcl, dead.Has)
	installed := 0
	rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
		as, ok := stmt.(*ir.AssignListStmt)
		if !ok || len(as.Lhs) < 2 {
			return nil
		}
		for _, dst := range as.Lhs {
			x, _ := dst.(*ir.Name)
			if len(s.bySource[x]) == 0 || x.Defn != as {
				continue
			}
			installed++
			out := ir.Nodes{as}
			for _, slot := range s.bySource[x] {
				out.Append(s.decode(x, slot)...)
			}
			return out
		}
		return nil
	})
	if installed != len(s.bySource) {
		reject(fn, "materialized socket address needs a standalone declaration")
	}
}

// Check the target definition before building field accesses.
func inetFamily(t *types.Type) int64 {
	if !smallAggregate(t) || !t.IsStruct() || t.Sym() == nil || t.Sym().Pkg == nil || t.Sym().Pkg.Path != "syscall" {
		return 0
	}
	field := func(i int, name string, typ *types.Type) bool {
		f := t.Field(i)
		return f.Sym != nil && f.Sym.Name == name && types.IdenticalStrict(f.Type, typ)
	}
	if t.NumFields() < 3 || !field(0, "Port", types.Types[types.TINT]) {
		return 0
	}
	b := types.Types[types.TUINT8]
	if t.Sym().Name == "SockaddrInet4" && t.NumFields() == 3 && field(1, "Addr", types.NewArray(b, 4)) {
		return 2
	}
	if t.Sym().Name == "SockaddrInet6" && t.NumFields() == 4 && field(1, "ZoneId", types.Types[types.TUINT32]) && field(2, "Addr", types.NewArray(b, 16)) {
		return 10
	}
	return 0
}

// Decode only public fields, leaving the private raw record zero as
// in syscall.anyToSockaddr. Ports are big endian and scope IDs native.
func (s socketSlots) decode(x, slot *ir.Name) ir.Nodes {
	pos := x.Pos()
	decl := ir.NewAssignStmt(pos, slot, nil)
	decl.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, slot)})
	out := ir.Nodes{typecheck.Stmt(decl)}
	field := func(i int) ir.Node { return typecheck.DotField(pos, slot, i) }
	number := func(dst ir.Node, offsets ...int64) {
		var n ir.Node
		for _, i := range offsets {
			b := typecheck.Conv(s.byteAt(pos, x, i), dst.Type())
			if n == nil {
				n = b
				continue
			}
			shift := ir.NewBinaryExpr(pos, ir.OLSH, n, ir.NewInt(pos, 8))
			n = typecheck.Expr(ir.NewBinaryExpr(pos, ir.OOR, shift, b))
		}
		out.Append(typecheck.Stmt(ir.NewAssignStmt(pos, dst, n)))
	}
	number(field(0), 2, 3)
	addr, start := 1, int64(4)
	if inetFamily(slot.Type()) == 10 {
		number(field(1), 27, 26, 25, 24)
		addr, start = 2, 8
	}
	for i := int64(0); i < slot.Type().Field(addr).Type.NumElem(); i++ {
		dst := ir.NewIndexExpr(pos, field(addr), ir.NewInt(pos, i))
		out.Append(typecheck.Stmt(ir.NewAssignStmt(pos, dst, s.byteAt(pos, x, start+i))))
	}
	return out
}
