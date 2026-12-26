// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// Records passed to scalar methods start with zero links. The only link
// writes admitted here point back to the same record, so a non-nil link
// must equal the receiver. A link can only be inspected inside another
// verified identity operation. All other uses still go through the ordinary
// record checks, which forbid reading, copying or taking a link's address.
//
// This makes lazy self-initialization unobservable. Don't materialize the
// stores or let the resulting pointer escape the comparison. In particular,
// this is not a summary permitting a pointer result in a package archive.
type selfMethods map[*ir.Func]bool

func selfField(x ir.Node, recv *ir.Name) *types.Field {
	s, ok := x.(*ir.SelectorExpr)
	if !ok || s.Op() != ir.ODOTPTR || len(s.Init()) != 0 || s.X != recv ||
		types.IsExported(s.Sel.Name) || !types.Identical(s.Type(), recv.Type()) {
		return nil
	}
	return s.Selection
}

func (m selfMethods) identity(x ir.Node, recv *ir.Name) bool {
	if x == recv {
		return true
	}
	call, ok := x.(*ir.CallExpr)
	if !ok || call.Op() != ir.OCALLFUNC || len(call.Init()) != 0 || call.GoDefer || call.IsDDD ||
		len(call.Args) != 1 || call.Args[0] != recv || len(call.KeepAlive) != 0 || call.RType != nil || call.DeferAt != nil {
		return false
	}
	s, ok := call.Fun.(*ir.SelectorExpr)
	if !ok || s.Op() != ir.OMETHEXPR || len(s.Init()) != 0 || !types.Identical(s.X.Type(), recv.Type()) {
		return false
	}
	name := ir.MethodExprName(s)
	if name == nil || name.Func == nil {
		return false
	}
	fn := name.Func
	t := fn.Type()
	if !concreteDeclaration(fn) || fn.Pragma&^ir.Noinline != 0 || fn.Sym().Linkname != "" ||
		t.Recv() == nil || !types.Identical(t.Recv().Type, recv.Type()) || t.NumParams() != 0 ||
		t.NumResults() != 1 || !types.Identical(t.Result(0).Type, recv.Type()) || t.Result(0).Sym != nil {
		return false
	}
	if result, ok := m[fn]; ok {
		return result
	}
	r, ok := t.Recv().Nname.(*ir.Name)
	if !ok || ir.IsBlank(r) || r.Addrtaken() {
		return false
	}
	m[fn] = false // a cycle has no proof of termination
	m[fn] = m.returnsSelf(fn.Body, r)
	return m[fn]
}

// Check all paths, including the nil arm of each guard. A fallthrough
// past a terminating nil arm establishes a non-nil fact for that field.
func (m selfMethods) returnsSelf(body ir.Nodes, recv *ir.Name) bool {
	known := make(map[*types.Field]bool)
	for i, stmt := range body {
		if len(stmt.Init()) != 0 {
			return false
		}
		switch n := stmt.(type) {
		case *ir.AssignStmt:
			f := selfField(n.X, recv)
			if f == nil || n.Y != recv {
				return false
			}
			known[f] = true
		case *ir.IfStmt:
			test, ok := n.Cond.(*ir.BinaryExpr)
			if !ok || test.Op() != ir.OEQ || len(test.Init()) != 0 || !ir.IsNil(test.Y) ||
				len(test.Y.Init()) != 0 || len(n.Else) != 0 {
				return false
			}
			f := selfField(test.X, recv)
			if f == nil || !m.returnsSelf(n.Body, recv) {
				return false
			}
			known[f] = true
		case *ir.ReturnStmt:
			if i+1 != len(body) || len(n.Results) != 1 {
				return false
			}
			x := n.Results[0]
			return known[selfField(x, recv)] || m.identity(x, recv)
		default:
			return false
		}
	}
	return false
}

// A loop starting with a fresh alias and continuing only while the alias
// differs from its receiver never executes. The alias is scoped to the
// loop. Never discard a user initializer or an alternate entry via goto.
func (m selfMethods) emptyLoop(loop *ir.ForStmt, recv *ir.Name) bool {
	test, ok := loop.Cond.(*ir.BinaryExpr)
	if !ok || test.Op() != ir.ONE || len(test.Init()) != 0 || len(loop.Init()) != 1 {
		return false
	}
	as, ok := loop.Init()[0].(*ir.AssignStmt)
	if !ok || !as.Def || len(as.Init()) != 1 {
		return false
	}
	decl, ok := as.Init()[0].(*ir.Decl)
	if !ok || decl.Op() != ir.ODCL || decl.X != as.X || decl.X.Defn != as || decl.X.Addrtaken() {
		return false
	}
	return (test.X == as.X && test.Y == recv || test.Y == as.X && test.X == recv) && m.identity(as.Y, recv)
}

func (m selfMethods) fold(fn *ir.Func) {
	t := fn.Type()
	if t.Recv() == nil || !recordReceiver(t.Recv().Type) || !concreteDeclaration(fn) || !supportedMethod(fn) {
		return
	}
	r, ok := t.Recv().Nname.(*ir.Name)
	if !ok || ir.IsBlank(r) || ir.Reassigned(r) || ir.Any(fn, func(n ir.Node) bool {
		return n.Op() == ir.OGOTO || n.Op() == ir.OLABEL || n.Op() == ir.OCLOSURE
	}) {
		return
	}
	var edit func(ir.Node) ir.Node
	edit = func(n ir.Node) ir.Node {
		switch n := n.(type) {
		case *ir.BinaryExpr:
			if (n.Op() == ir.OEQ || n.Op() == ir.ONE) && len(n.Init()) == 0 {
				x, y := n.X, n.Y
				if y == r {
					x, y = y, x
				}
				if x == r && len(y.Init()) == 0 && (ir.IsNil(y) || m.identity(y, r)) {
					equal := !ir.IsNil(y)
					return ir.NewBasicLit(n.Pos(), n.Type(), constant.MakeBool(equal == (n.Op() == ir.OEQ)))
				}
			}
		case *ir.ForStmt:
			if m.emptyLoop(n, r) {
				return typecheck.Stmt(ir.NewBlockStmt(n.Pos(), nil))
			}
		}
		ir.EditChildrenWithHidden(n, edit)
		return n
	}
	ir.WithFunc(fn, func() {
		for i, stmt := range fn.Body {
			fn.Body[i] = edit(stmt)
		}
	})
}
