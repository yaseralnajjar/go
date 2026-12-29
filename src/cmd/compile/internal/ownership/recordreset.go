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
	if t.Recv() == nil || t.NumResults() != 0 || !supportedMethod(fn) ||
		fn.Sym().Linkname != "" || fn.Pragma&^ir.Noinline != 0 || ir.IsIntrinsicSym(fn.Sym()) {
		return false
	}
	return recordInputs(t.Recv().Type, t.Params())
}

// Check the original method and the private copy with its explicit
// receiver. Neither operand may evaluate another expression.
func resetBody(fn *ir.Func) *recordInit {
	if !concreteDeclaration(fn) || len(fn.Body) != 1 {
		return nil
	}
	params := fn.Type().RecvParams()
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Def || len(as.Init()) != 0 || len(params) < 2 || params[0].Nname == nil {
		return nil
	}
	x, ok := as.X.(*ir.StarExpr)
	if !ok || x.Op() != ir.ODEREF || x.X != params[0].Nname || len(x.Init()) != 0 || !recordInputs(x.X.Type(), params[1:]) {
		return nil
	}
	return recordInitializer(as.Y, x.X.Type(), params[1:])
}

// Replace a top-level reset with a fresh declaration and redirect all
// later uses. The old cursor and the new one have separate loan ranges.
// Stable aliases already share a name. Reject captures, deferred
// uses and every operation that could observe the address change.
func lowerRecordResets(pkg *ir.Package) ir.NameSet {
	var receivers ir.NameSet
	var resets map[*ir.Func]*recordInit
	for fn, original := range pkg.OwnershipMethodOrigins {
		// A field transfer can have the same signature as a whole
		// record replacement. Its checked body was already consumed.
		if pkg.OwnershipTemplates[fn] || !resetMethod(original) {
			continue
		}
		lit := resetBody(fn)
		if lit == nil {
			reject(fn, "invalid record replacement template")
			return nil
		}
		if resets == nil {
			resets = make(map[*ir.Func]*recordInit)
		}
		resets[fn] = lit
		markTemplate(pkg, fn)
	}
	if len(resets) == 0 {
		return nil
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
		ir.WithFunc(fn, func() { resetBindings(fn, resets, &receivers) })
	}
	return receivers
}

func resetBindings(fn *ir.Func, resets map[*ir.Func]*recordInit, receivers *ir.NameSet) {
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
		plan := resets[target]
		if plan == nil {
			if len(current) > 0 {
				fn.Body[i] = redirect(stmt)
			}
			continue
		}
		c := stmt.(*ir.CallExpr)
		if len(c.Args) == 0 || !plan.accepts(fn, c, c.Args[1:]) {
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
		// Substring bounds may read the current cursor. Resolve them
		// with the old bindings before publishing the new receiver.
		value := plan.bind(c, c.Args[1:])
		redirect(value)
		slot := fn.NewLocal(pos, typecheck.LookupNum(".cursor", len(fn.Dcl)), x.Type())
		def := ir.NewAssignStmt(pos, slot, ir.NewAddrExpr(pos, value))
		def.Def = true
		slot.Defn = def
		def.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, slot))
		fn.Body[i] = typecheck.Stmt(def)
		if current == nil {
			current = make(map[*ir.Name]*ir.Name)
		}
		// Even a receiver replaced before its first read must keep
		// its initializer and its own loan. Once the call is gone,
		// the record splitter cannot infer that from later uses.
		receivers.Add(x)
		receivers.Add(slot)
		current[x] = slot
	}
}
