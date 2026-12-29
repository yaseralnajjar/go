// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Reconstruct the acquisition from the actual append operand. The
// storage record proves which outer header takes the obligation.
func verifiedRowSource(call *ir.CallExpr, record *ir.Name) ir.Node {
	if record == nil || call == nil || call.Op() != ir.OAPPEND || call.IsDDD || len(call.Args) != 2 || len(call.Init()) != 0 ||
		typecheck.Target.OwnershipAppends[call] != record || !rowSlice(call.Type()) {
		return nil
	}
	row, ok := call.Args[1].(*ir.CallExpr)
	if !ok || row == nil || !types.IdenticalStrict(row.Type(), call.Type().Elem()) || len(row.Init()) != 0 ||
		row.GoDefer || row.DeferAt != nil || len(row.KeepAlive) != 0 {
		return nil
	}
	if cloneCallee(row) {
		// A generic clone may be reshaped from its dictionary signature
		// to the concrete slice. cloneCallee checks both element types.
		if row.Reshape && !directTarget(row).Type().HasShape() {
			return nil
		}
		return row.Args[len(row.Args)-1]
	}
	if plainRuntimeCall(row, "ownershipCloneSlice", 3) && types.IdenticalStrict(row.Args[0].Type(), row.Type()) &&
		len(row.Args[1].Init()) == 0 && bound(row.Args[1], -1) == row.Type().Elem().Size() &&
		ir.IsConst(row.Args[2], constant.Bool) && len(row.Args[2].Init()) == 0 {
		return row.Args[0]
	}
	return nil
}

func verifiedRowAppend(call *ir.CallExpr, record *ir.Name) bool {
	return verifiedRowSource(call, record) != nil
}

// Rebuild the ownership boundary from the lowered body. The flow pass
// checks live intervals and paired drops. Here, rule out any path that
// could copy a row header beyond its owner's lifetime or change it in
// place. A snapshot temporary can feed only its own string conversion.
func validRowUses(fn *ir.Func, storage map[*ir.Name]*ir.Name) bool {
	var rows ir.NameSet
	for x := range storage {
		if rowSlice(x.Type()) {
			rows.Add(x)
		}
	}
	if len(rows) == 0 {
		return true
	}
	var snapshots ir.NameSet
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		x, ok := n.(*ir.Name)
		if !ok {
			return w.children(n)
		}
		if rows.Has(x) {
			switch p := w.parent.(type) {
			case *ir.Decl:
				return p.X != x
			case *ir.AssignStmt:
				return p.X != x || p.Y == x
			case *ir.RangeStmt:
				if p.X != x || p.Key == x || p.Value == x {
					return true
				}
				if p.Value == nil || ir.IsBlank(p.Value) {
					return false
				}
				v, ok := p.Value.(*ir.Name)
				return !ok || !p.Def || v.Defn != p || v.Curfn != fn || v.Class != ir.PAUTO || v.Addrtaken() || v.IsClosureVar() || !types.IdenticalStrict(v.Type(), x.Type().Elem())
			case *ir.UnaryExpr:
				return p.Op() != ir.OLEN && p.Op() != ir.OCAP
			case *ir.IndexExpr:
				return p.Op() != ir.OINDEX || p.X != x || !rowConsumer(fn, p, w.grand, w.outer, &snapshots)
			case *ir.CallExpr:
				if p.Op() == ir.OAPPEND {
					as, ok := w.grand.(*ir.AssignStmt)
					return !ok || as.X != x || as.Y != p || !verifiedRowAppend(p, storage[x])
				}
				return !elementRelease(p, x)
			}
			return true
		}
		if loop, ok := x.Defn.(*ir.RangeStmt); ok && loop.Value == x {
			s, _ := loop.X.(*ir.Name)
			if rows.Has(s) && w.parent != loop {
				if _, decl := w.parent.(*ir.Decl); !decl {
					return !rowConsumer(fn, x, w.parent, w.grand, &snapshots)
				}
			}
		}
		return false
	}
	if w.children(fn) {
		return false
	}
	if len(snapshots) > 0 {
		counts := make(map[*ir.Name]int)
		w.visit = func(n ir.Node) bool {
			if x, ok := n.(*ir.Name); ok && snapshots.Has(x) {
				counts[x]++
			}
			return w.children(n)
		}
		w.children(fn)
		for x := range snapshots {
			// One declaration, one store and one conversion. Hidden
			// operands and extra reads count as uses too.
			if counts[x] != 3 {
				return false
			}
		}
	}
	return true
}

func rowConsumer(fn *ir.Func, row, parent, grand ir.Node, snapshots *ir.NameSet) bool {
	switch p := parent.(type) {
	case *ir.UnaryExpr:
		return p.Op() == ir.OLEN && p.X == row
	case *ir.ConvExpr:
		// Byte views are also rechecked against the exact source and
		// consuming operation immediately before lowering.
		if p.Op() != ir.OBYTES2STR || p.X != row {
			return false
		}
		switch use := grand.(type) {
		case *ir.BinaryExpr:
			return byteViewComparison(use) && (use.X == p || use.Y == p)
		case *ir.SwitchStmt:
			return byteViewSwitch(use, p)
		}
		return false
	case *ir.BinaryExpr:
		return p.Op() == ir.OCOPY && p.Y == row && p.X != row
	case *ir.CallExpr:
		return spreadSource(p, row)
	case *ir.AssignStmt:
		tmp, ok := p.X.(*ir.Name)
		// bindString declares the borrowed header at the copy site.
		// Its lifetime cannot extend across iterations or another store.
		if !ok || !tmp.AutoTemp() || tmp.Curfn != fn || tmp.Class != ir.PAUTO || tmp.IsClosureVar() || tmp.Addrtaken() ||
			!types.IdenticalStrict(tmp.Type(), row.Type()) || p.Y != row || p.Def || !recordDecl(p, tmp) || p.Init()[0].Op() != ir.ODCL {
			return false
		}
		out, ok := grand.(*ir.AssignStmt)
		if !ok || len(out.Init()) == 0 || out.Init()[len(out.Init())-1] != p {
			return false
		}
		conv, ok := out.Y.(*ir.ConvExpr)
		if !ok || conv.X != tmp || len(conv.Init()) != 0 || !ir.StringSnapshotSource(conv) {
			return false
		}
		info := typecheck.Target.OwnershipStringSnapshots[conv]
		if info.Source != tmp || info.Storage != nil {
			return false
		}
		snapshots.Add(tmp)
		return true
	}
	return false
}
