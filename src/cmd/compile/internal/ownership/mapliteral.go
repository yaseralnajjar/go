// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A newly declared map is invisible to its own initializer. Expand the
// literal in the declaring block so each entry is checked as an ordinary
// store. A later failure drops exactly the entries already committed.
// An assignment to an existing map would need a separate transaction.
func lowerMapLiterals(fn *ir.Func) {
	ir.Visit(fn, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.Func:
			expandMaps(fn, &n.Body)
		case *ir.IfStmt:
			expandMaps(fn, n.PtrInit())
			expandMaps(fn, &n.Body)
			expandMaps(fn, &n.Else)
		case *ir.RangeStmt:
			expandMaps(fn, &n.Body)
		case *ir.ForStmt:
			expandMaps(fn, &n.Body)
		case *ir.BlockStmt:
			expandMaps(fn, &n.List)
		case *ir.CaseClause:
			expandMaps(fn, &n.Body)
		case *ir.CommClause:
			expandMaps(fn, &n.Body)
		}
	})
}

func expandMaps(fn *ir.Func, body *ir.Nodes) {
	var out ir.Nodes
	start := 0
	for i, n := range *body {
		as, ok := n.(*ir.AssignStmt)
		if !ok || !as.Def {
			continue
		}
		lit, ok := as.Y.(*ir.CompLitExpr)
		if !ok || lit.Op() != ir.OMAPLIT || lit.Len != 0 || len(lit.Init()) != 0 || lit.Prealloc != nil || !localMapType(lit.Type()) {
			continue
		}
		m, ok := as.X.(*ir.Name)
		if !ok || m.Class != ir.PAUTO || m.Curfn != fn || m.Defn != as || m.Addrtaken() || m.IsClosureVar() || !types.Identical(m.Type(), lit.Type()) {
			continue
		}
		pos := lit.Pos()
		mk := ir.NewMakeExpr(pos, ir.OMAKEMAP, ir.NewInt(pos, 0), nil)
		mk.RType = lit.RType
		mk.SetType(lit.Type())
		mk.SetTypecheck(1)
		as.Y = mk
		out = append(out, (*body)[start:i+1]...)
		start = i + 1
		for _, item := range lit.List {
			kv, ok := item.(*ir.KeyExpr)
			if !ok || len(kv.Init()) != 0 {
				reject(item, "expected a map key and value")
				return
			}
			index := ir.NewIndexExpr(kv.Pos(), m, kv.Key)
			index.RType = lit.RType
			out = append(out, typecheck.Stmt(ir.NewAssignStmt(kv.Pos(), index, kv.Value)))
		}
	}
	if out != nil {
		*body = append(out, (*body)[start:]...)
	}
}
