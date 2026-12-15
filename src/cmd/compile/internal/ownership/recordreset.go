// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// A template can replace a borrowed record with a new literal. The
// signature alone never certifies that the old header can be retired.
func resetMethod(fn *ir.Func) bool {
	if fn == nil {
		return false
	}
	t := fn.Type()
	if t.Recv() == nil || t.NumParams() != 1 || t.NumResults() != 0 || !supportedMethod(fn) ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	p, r := t.Param(0).Type, t.Recv().Type
	return p.IsString() && textRecord(r) || view(p) && bufferRecord(r)
}

// Check the original method and the private copy with its explicit
// receiver. Neither operand may evaluate another expression.
func resetBody(fn *ir.Func) *ir.CompLitExpr {
	if !concreteDeclaration(fn) || len(fn.Body) != 1 {
		return nil
	}
	params := fn.Type().RecvParams()
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 || len(params) != 2 || params[0].Nname == nil || params[1].Nname == nil {
		return nil
	}
	x, ok := as.X.(*ir.StarExpr)
	if !ok || x.Op() != ir.ODEREF || x.X != params[0].Nname || len(x.Init()) != 0 || !borrowedRecord(x.X.Type()) {
		return nil
	}
	return recordInitializer(as.Y, x.X.Type(), params[1].Nname)
}

// Replace a top-level reset with a fresh declaration and redirect all
// later uses. The old cursor and the new one have separate loan ranges.
// The ordinary record checks still reject captures, aliases, deferred
// uses and every operation that could observe the address change.
func lowerRecordResets(pkg *ir.Package) {
	var resets map[*ir.Func]*ir.CompLitExpr
	for fn, original := range pkg.OwnershipMethodOrigins {
		if !resetMethod(original) {
			continue
		}
		lit := resetBody(fn)
		if lit == nil {
			reject(fn, "invalid record replacement template")
			return
		}
		if resets == nil {
			resets = make(map[*ir.Func]*ir.CompLitExpr)
		}
		resets[fn] = lit
		markTemplate(pkg, fn)
	}
	if len(resets) == 0 {
		return
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if resets[fn] != nil {
			fn.Body = nil
			return true
		}
		return false
	})
	for _, fn := range pkg.Funcs {
		if !concreteBody(fn) || ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OGOTO || n.Op() == ir.OLABEL }) {
			continue
		}
		ir.WithFunc(fn, func() { resetBindings(fn, resets) })
	}
}

func resetBindings(fn *ir.Func, resets map[*ir.Func]*ir.CompLitExpr) {
	var current map[*ir.Name]*ir.Name
	var redirect func(ir.Node) ir.Node
	redirect = func(n ir.Node) ir.Node {
		if v, ok := n.(*ir.Name); ok {
			if x := current[v]; x != nil {
				return x
			}
			return n
		}
		ir.EditChildrenWithHidden(n, redirect)
		return n
	}
	for i, stmt := range fn.Body {
		target := directTarget(stmt)
		lit := resets[target]
		if lit == nil {
			if len(current) > 0 {
				fn.Body[i] = redirect(stmt)
			}
			continue
		}
		c := stmt.(*ir.CallExpr)
		if len(c.Init()) != 0 || len(c.Args) != 2 || c.GoDefer || c.IsDDD || c.DeferAt != nil || c.RType != nil ||
			len(c.KeepAlive) != 0 || !constructorInput(fn, c.Args[1]) {
			reject(c, "record replacement requires a direct call with a stable input")
			return
		}
		x, ok := c.Args[0].(*ir.Name)
		if !ok || x.Curfn != fn || x.Addrtaken() || x.AutoTemp() || borrowedLiteral(x) == nil ||
			current[x] == nil && (ir.Reassigned(x) || !slices.Contains(fn.Body[:i], x.Defn)) {
			reject(c, "record replacement requires a private local constructor")
			return
		}
		pos := c.Pos()
		value := ir.DeepCopy(pos, lit).(*ir.CompLitExpr)
		// A substring bound may read the current cursor. Evaluate it
		// with the old bindings before publishing the replacement.
		bindRecord(value, target.Type().Param(1).Nname, redirect(c.Args[1]))
		slot := fn.NewLocal(pos, typecheck.LookupNum(".cursor", len(fn.Dcl)), x.Type())
		def := ir.NewAssignStmt(pos, slot, ir.NewAddrExpr(pos, value))
		def.Def = true
		slot.Defn = def
		def.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, slot))
		fn.Body[i] = typecheck.Stmt(def)
		if current == nil {
			current = make(map[*ir.Name]*ir.Name)
		}
		current[x] = slot
	}
}
