// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A constructor builds a finite tree even when its result type is
// recursive. The only edges are fresh allocations. In particular, a
// second reference to the same scalar parameter never aliases the
// storage created by the first new expression.
func treeConstructor(fn *ir.Func) *ir.AddrExpr {
	lit := recordLiteral(fn)
	if lit == nil || !recordType(lit.Type()) || ir.IsIntrinsicSym(fn.Sym()) {
		return nil
	}
	var pointers, buffers int
	var valid func(ir.Node) bool
	valid = func(n ir.Node) bool {
		if init := newInitializer(fn, n); init != nil {
			pointers++
			return scalar(init.Y.Type()) && valid(init.Y)
		}
		if len(n.Init()) != 0 {
			return false
		}
		switch n.Op() {
		case ir.OLITERAL:
			return scalar(n.Type())
		case ir.ONAME:
			x := n.(*ir.Name)
			if x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || !scalar(x.Type()) {
				return false
			}
			for _, p := range fn.Type().Params() {
				if p.Nname == x {
					return true
				}
			}
			return false
		case ir.OMAKESLICE:
			// The header is local to each caller. Only literal bounds
			// can be copied without a new evaluation obligation.
			m := n.(*ir.MakeExpr)
			if !fixedSlice(m.Type()) {
				return false
			}
			buffers++
			_, _, ok := fixedDimensions(m)
			return ok
		case ir.ONEW:
			if n.(*ir.UnaryExpr).X.Op() != ir.OTYPE {
				return false
			}
			if pointer(n.Type()) && plainResult(n.Type().Elem()) {
				pointers++
				return true
			}
			return recordAllocation(fn, n)
		case ir.OPTRLIT:
			addr := n.(*ir.AddrExpr)
			return addr.Prealloc == nil && recordAllocation(fn, n) && valid(addr.X)
		case ir.OSTRUCTLIT, ir.OARRAYLIT:
			v := n.(*ir.CompLitExpr)
			if !recordType(v.Type()) || v.Prealloc != nil {
				return false
			}
			for _, elem := range v.List {
				switch key := elem.(type) {
				case *ir.StructKeyExpr:
					if len(key.Init()) != 0 || key.Field.Sym == nil || key.Field.Sym.IsBlank() || !types.Identical(key.Value.Type(), key.Field.Type) {
						return false
					}
					elem = key.Value
				case *ir.KeyExpr:
					if len(key.Init()) != 0 || len(key.Key.Init()) != 0 || key.Key.Op() != ir.OLITERAL {
						return false
					}
					elem = key.Value
				}
				if !valid(elem) {
					return false
				}
			}
			return true
		}
		return false
	}
	addr := fn.Body[0].(*ir.ReturnStmt).Results[0].(*ir.AddrExpr)
	// Leave a single buffer to the record factory pass, which can
	// also transfer the whole record over a channel. Separate owners
	// need the field-by-field proof even without a scalar pointer.
	if !valid(addr) || pointers == 0 && buffers < 2 {
		return nil
	}
	return addr
}

// Reconstruct a literal at its declaration or a private list push. The
// record pass checks every later move and schedules each leaf's cleanup.
// verifyTemplates rejects any other use, including hidden function values.
func lowerTreeConstructors(pkg *ir.Package) {
	var trees map[*ir.Func]*ir.AddrExpr
	for _, fn := range pkg.Funcs {
		addr := treeConstructor(fn)
		if addr == nil {
			addr = chainConstructor(fn)
		}
		if addr != nil {
			if trees == nil {
				trees = make(map[*ir.Func]*ir.AddrExpr)
			}
			trees[fn] = addr
			markTemplate(pkg, fn)
		}
	}
	if len(trees) == 0 {
		return
	}
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		return ir.Any(fn, func(n ir.Node) bool {
			target := directTarget(n)
			return trees[target] != nil && target.Type().HasShape()
		})
	})
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			rewriteStatements(fn, func(node ir.Node) ir.Nodes {
				as, ok := node.(*ir.AssignStmt)
				if !ok {
					return nil
				}
				target := directTarget(as.Y)
				addr := trees[target]
				if addr == nil {
					return nil
				}
				link := chainParam(target)
				var call *ir.CallExpr
				if link >= 0 {
					call = chainCall(fn, as, target, link)
				} else if as.Def {
					call = recordCall(fn, as, target)
				}
				if call == nil {
					return nil
				}
				args, init := bindFactory(fn, call, link)
				result := bindTree(fn, target, addr, call, args)
				if target.Type().HasShape() && !specializeChain(result.(*ir.AddrExpr), call.Type()) {
					reject(call, "cannot verify generic chain field types")
					return nil
				}
				as.Y = result
				return append(init, as)
			})
		})
	}
}

// DeepCopy shares names. Allocate a new temporary for every new(value)
// so two calls cannot share an initialization statement or a stack slot.
func bindTree(fn, target *ir.Func, addr *ir.AddrExpr, call *ir.CallExpr, args ir.Nodes) ir.Node {
	pos := call.Pos()
	values := make(map[*ir.Name]ir.Node)
	for i, p := range target.Type().Params() {
		if x, ok := p.Nname.(*ir.Name); ok {
			values[x] = args[i]
		}
	}
	var bind func(ir.Node) ir.Node
	bind = func(n ir.Node) ir.Node {
		switch n.Op() {
		case ir.OLITERAL, ir.OTYPE:
			return n
		case ir.ONAME:
			return values[n.(*ir.Name)]
		case ir.OMAKESLICE:
			return ir.DeepCopy(pos, n)
		}
		if source := newInitializer(target, n); source != nil {
			tmp := typecheck.TempAt(pos, fn, source.Y.Type())
			decl := typecheck.Stmt(ir.NewDecl(pos, ir.ODCL, tmp))
			as := ir.NewAssignStmt(pos, tmp, bind(source.Y))
			as.Def = true
			tmp.Defn = as
			result := ir.NewAddrExpr(pos, tmp)
			result.SetInit(ir.Nodes{decl, typecheck.Stmt(as)})
			return typecheck.Expr(result)
		}
		dst := ir.Copy(n)
		dst.SetPos(pos)
		ir.EditChildren(dst, bind)
		return dst
	}
	return bind(addr)
}
