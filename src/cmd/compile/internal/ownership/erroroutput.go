// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Retain the source name until the final audit. The two new output
// slots are zero on entry, exactly the representation of a nil error.
// A bare return therefore needs no synthesized assignment.
func errorOutput(fn *ir.Func) *ir.Name {
	sig := fn.Type()
	f := sig.Result(sig.NumResults() - 1)
	if f.Sym == nil || f.Sym.IsBlank() {
		return nil
	}
	x, _ := f.Nname.(*ir.Name)
	return x
}

// Only names may precede the final error destination. An indexed
// destination can introduce a panic or an alias during the commit.
func errorDestinations(as *ir.AssignListStmt) bool {
	n := len(as.Lhs)
	if as.Op() != ir.OAS2 || n < 2 || len(as.Rhs) != n {
		return false
	}
	for _, dst := range as.Lhs[:n-1] {
		if x, ok := dst.(*ir.Name); ok && !ir.IsBlank(x) && (view(x.Type()) || x.Type().IsString()) && as.Def && x.Defn == as {
			continue
		}
		if dst.Op() != ir.ONAME || !ir.IsBlank(dst) && !plainResult(dst.Type()) {
			return false
		}
	}
	return true
}

// Only replace an existing binding. In v, err := next(), v may
// be new even when err is already in scope. Keep v's declaration.
func errorWrite(stmt ir.Node) (*ir.Name, ir.Nodes) {
	var dst ir.Node
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if !n.Def && n.Y != nil && len(n.Init()) == 0 {
			dst, values = n.X, ir.Nodes{n.Y}
		}
	case *ir.AssignListStmt:
		if errorDestinations(n) {
			dst, values = n.Lhs[len(n.Lhs)-1], n.Rhs
		}
	}
	x, ok := dst.(*ir.Name)
	if !ok || ir.IsBlank(x) || x.Type() != types.ErrorType || x.Defn == stmt {
		return nil, nil
	}
	return x, values
}

// Update the message and identity tag together, at the same commit
// point as the preceding values.
func (g *errorGuards) assignError(stmt ir.Node, dst errorBinding, values ir.Nodes) ir.Node {
	rhs := g.expand(stmt, values)
	if len(rhs) != len(values)+1 {
		return stmt
	}
	as, ok := stmt.(*ir.AssignListStmt)
	if !ok {
		as = ir.NewAssignListStmt(stmt.Pos(), ir.OAS2, nil, nil)
	} else {
		as.Lhs = as.Lhs[:len(as.Lhs)-1]
	}
	as.Lhs.Append(dst.text, dst.tag)
	as.Rhs = rhs
	as.SetTypecheck(0)
	return typecheck.Stmt(as)
}

// Expand parallel error copies as one assignment. A swap must read
// both old pairs before writing either destination. Leave calls with
// multiple results to the checked result convention.
func (g *errorGuards) parallelCopies(as *ir.AssignListStmt) bool {
	if as.Op() != ir.OAS2 || as.Def || len(as.Init()) != 0 || len(as.Lhs) != len(as.Rhs) {
		return false
	}
	var lhs, rhs ir.Nodes
	for i, dst := range as.Lhs {
		x, ok := dst.(*ir.Name)
		if !ok || g.locals[x].text == nil || len(as.Rhs[i].Init()) != 0 {
			return false
		}
		text, tag := g.errorPair(as, as.Rhs[i])
		if text == nil {
			return false
		}
		lhs.Append(g.locals[x].text, g.locals[x].tag)
		rhs.Append(text, tag)
	}
	as.Lhs, as.Rhs = lhs, rhs
	as.SetTypecheck(0)
	return true
}
