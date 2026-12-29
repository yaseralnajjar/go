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

// A function field can name a top-level function with no captured
// state. This establishes only its identity. The caller still has to
// prove which definition reaches every use and check the direct call.
func constructorFunction(n ir.Node) *ir.Name {
	if !callbackContract(n.Type()) || len(n.Init()) != 0 {
		return nil
	}
	x, ok := callbackValue(n).(*ir.Name)
	if !ok || x.Class != ir.PFUNC || x.Func == nil || x.Func.Nname != x || x.Func.OClosure != nil ||
		!callbackTarget(x.Func) || !types.IdenticalStrict(n.Type().Underlying(), x.Func.Type().Underlying()) {
		return nil
	}
	return x
}

// A constructor builds a finite tree even when its result type is
// recursive. Distinguish independent allocations from references to
// the caller's storage. Each reference retains the argument identity
// through substitution and ordinary field lowering.
func treeConstructor(fn *ir.Func) *ir.AddrExpr {
	link, ok := constructorParams(fn)
	if !ok || link >= 0 || !fn.Type().HasShape() && !concreteBody(fn) {
		return nil
	}
	lit := returnedLiteral(fn)
	if lit == nil || !recordType(lit.Type()) || ir.IsIntrinsicSym(fn.Sym()) {
		return nil
	}
	return checkedTree(fn, fn.Body[0].(*ir.ReturnStmt).Results[0].(*ir.AddrExpr))
}

func checkedTree(fn *ir.Func, addr *ir.AddrExpr) *ir.AddrExpr {
	var pointers, buffers int
	var references, dispatch bool
	var valid func(ir.Node) bool
	valid = func(n ir.Node) bool {
		if init := newInitializer(fn, n); init != nil {
			pointers++
			return scalar(init.Y.Type()) && valid(init.Y)
		}
		if len(n.Init()) != 0 {
			return false
		}
		if constructorFunction(n) != nil {
			dispatch = true
			return true
		}
		switch n.Op() {
		case ir.OLITERAL:
			return scalar(n.Type())
		case ir.ONAME:
			x := n.(*ir.Name)
			if x.Class != ir.PPARAM || x.Curfn != fn || x.Addrtaken() || x.IsClosureVar() || !scalar(x.Type()) && !referenceInput(x.Type()) {
				return false
			}
			for i, p := range fn.Type().Params() {
				if p.Nname == x && (i != 0 || !fn.Type().HasShape()) {
					dispatch = dispatch || x.Type().IsInterface()
					references = references || referenceInput(x.Type())
					return true
				}
			}
			return false
		case ir.OMAKESLICE:
			// Check the form here. The caller must still prove the
			// size and byte product for each concrete allocation.
			m := n.(*ir.MakeExpr)
			if !fixedSlice(m.Type()) {
				return false
			}
			buffers++
			if m.Cap == nil && (m.Len.Op() == ir.OMAX || m.Len.Op() == ir.OMIN) {
				return validDimension(m.Len, valid)
			}
			if src := sizedSource(m); src != nil {
				return valid(src)
			}
			if length, capacity := variableSlice(m); length != nil {
				return valid(length) && valid(capacity)
			}
			_, _, ok := fixedDimensions(m)
			return ok
		case ir.ONEW:
			if !recordDescriptor(fn, n.(*ir.UnaryExpr).X, n.Type().Elem()) {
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
	// A stored interface or function requires projection even when
	// the surrounding record has no other owned fields.
	if !valid(addr) || pointers+buffers == 0 && !dispatch {
		return nil
	}
	// Leave an independent single buffer to the record factory
	// pass, which can also transfer the whole record over a channel.
	if pointers == 0 && buffers == 1 && !references && !dispatch && !fn.Type().HasShape() {
		return nil
	}
	return addr
}

// Reconstruct a literal at its declaration or a private list push. The
// record pass checks every later move and schedules each leaf's cleanup.
// verifyTemplates rejects any other use, including hidden function values.
func (d *dispatchRecords) lowerTreeConstructors(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) map[*ir.Func]*recordInit {
	trees, initializers := collectTrees(pkg)
	if len(trees) == 0 {
		return initializers
	}
	methods := make(map[*ir.Func]*ir.Func)
	for target := range trees {
		if interfaceFactorySignature(target) {
			d.placeFactoryInputs(pkg, trees)
			break
		}
	}
	discardUnusedWrappers(pkg, func(fn *ir.Func) bool {
		return ir.Any(fn, func(n ir.Node) bool {
			target := directTarget(n)
			return trees[target] != nil && target.Type().HasShape()
		})
	})
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			bindRecordReceivers(fn, trees)
			var aliases map[*ir.Name]*ir.Name
			var receivers map[*ir.Name]*types.Type
			rewriteStatements(fn, func(node ir.Node) ir.Nodes {
				as, ok := node.(*ir.AssignStmt)
				if !ok {
					return nil
				}
				target := directTarget(as.Y)
				plan := trees[target]
				if plan == nil {
					return nil
				}
				link := chainParam(target)
				call := constructorCall(fn, as, target, link)
				if call == nil {
					return nil
				}
				if plan.guard != nil && !disjointReceiver(call.Args[plan.inputs[plan.guard].slot], call.Type()) {
					if x := plan.reuse(fn, as, call); x != nil {
						if aliases == nil {
							aliases = make(map[*ir.Name]*ir.Name)
						}
						aliases[as.X.(*ir.Name)] = x
						as.Y = x
					} else {
						reject(call, "cannot prove whether the constructor returns its input or a fresh record")
					}
					return nil
				}
				args, init := bindFactory(fn, call, link, target.Type().HasShape())
				if call.Type().IsInterface() {
					if receivers == nil {
						receivers = make(map[*ir.Name]*types.Type)
					}
					receivers[as.X.(*ir.Name)] = plan.literal.Type()
					call.SetType(plan.literal.Type())
				}
				result := plan.instantiate(fn, call, args, &init)
				if result == nil {
					reject(call, "cannot verify record constructor field types")
					return nil
				}
				as.Y = result
				return append(init, as)
			})
			if len(aliases) != 0 {
				substituteAliases(fn, aliases)
			}
			if len(receivers) != 0 {
				resolveFactoryResults(pkg, fn, receivers, methods, read)
			}
		})
	}
	return initializers
}

// Bind the result of New(...).Method(...) exactly where the method
// statement executes. The constructor is the first operand, so later
// arguments cannot run before it. Keep if initializers in their scope.
// The usual constructor and field passes must prove both calls.
func bindRecordReceivers(fn *ir.Func, trees map[*ir.Func]*construction) {
	rewriteRecordCalls(fn, func(stmt ir.Node) ir.Nodes {
		call := recordAccessCall(fn, stmt)
		if !directErrorCall(call) || call.RType != nil || len(call.Args) == 0 {
			return nil
		}
		recv := call.Args[0]
		if trees[directTarget(recv)] == nil || !recordTransferSignature(errorTarget(call)) {
			return nil
		}
		as := ir.NewAssignStmt(recv.Pos(), nil, recv)
		call.Args[0] = bindOwnerSlot(fn, as, recv.Type())
		return ir.Nodes{typecheck.Stmt(as), stmt}
	})
}

type treeBinder struct {
	fn, target *ir.Func
	call       *ir.CallExpr
	values     map[*ir.Name]ir.Node
	init       *ir.Nodes
}

// Follow the caller's type down the tree. The dictionary is private
// to the constructor. Never copy a lookup into the caller.
func (b *treeBinder) bind(n ir.Node, t *types.Type) ir.Node {
	pos := b.call.Pos()
	if !types.Identical(n.Type(), t) || t.IsShape() && !scalar(t) {
		return nil
	}
	if x := constructorFunction(n); x != nil && types.IdenticalStrict(n.Type(), t) {
		return typecheck.Conv(x, t)
	}
	switch n.Op() {
	case ir.OLITERAL:
		return ir.NewBasicLit(pos, t, n.Val())
	case ir.ONAME:
		v := b.values[n.(*ir.Name)]
		if v == nil || !types.IdenticalStrict(v.Type(), t) {
			return nil
		}
		return v
	case ir.OMAKESLICE:
		if !fixedSlice(t) {
			return nil
		}
		m := ir.Copy(n).(*ir.MakeExpr)
		m.SetPos(pos)
		m.SetType(t)
		m.RType = nil
		m.Len = b.dimension(m.Len)
		if m.Len == nil {
			return nil
		}
		if m.Cap != nil {
			m.Cap = b.dimension(m.Cap)
			if m.Cap == nil {
				return nil
			}
		}
		return m
	case ir.ONEW:
		if !pointer(t) && !recordType(t.Elem()) {
			return nil
		}
		u := ir.Copy(n).(*ir.UnaryExpr)
		u.SetPos(pos)
		u.SetType(t)
		u.X = ir.TypeNode(t.Elem())
		return u
	case ir.OPTRLIT:
		child := b.bind(n.(*ir.AddrExpr).X, t.Elem())
		if child == nil {
			return nil
		}
		return typecheck.Expr(ir.NewAddrExpr(pos, child))
	case ir.OSTRUCTLIT, ir.OARRAYLIT:
		return b.literal(n.(*ir.CompLitExpr), t)
	case ir.OADDR:
		return b.initializer(n, t)
	}
	return nil
}

// Rebuild dimensions from the saved arguments. Never copy the
// constructor's parameter names or evaluate a call argument twice.
// A length reads the caller's saved header, including its concrete
// element type for the allocation width check.
func (b *treeBinder) dimension(n ir.Node) ir.Node {
	if n.Op() == ir.OMIN || n.Op() == ir.OMAX {
		var args ir.Nodes
		for _, arg := range n.(*ir.CallExpr).Args {
			operand := b.bind(arg, arg.Type())
			if operand == nil {
				return nil
			}
			args.Append(operand)
		}
		if !slices.ContainsFunc(args, func(n ir.Node) bool { return n.Op() != ir.OLITERAL }) {
			best := args[0]
			for _, arg := range args[1:] {
				if (ir.Int64Val(arg) < ir.Int64Val(best)) == (n.Op() == ir.OMIN) {
					best = arg
				}
			}
			return best
		}
		value := typecheck.Expr(ir.NewCallExpr(b.call.Pos(), n.Op(), nil, args))
		return b.save(value)
	}
	if n.Op() == ir.OLEN {
		src := n.(*ir.UnaryExpr).X
		x, ok := src.(*ir.Name)
		if !ok || b.values[x] == nil || !types.Identical(src.Type(), b.values[x].Type()) {
			return nil
		}
		return typecheck.Expr(ir.NewUnaryExpr(b.call.Pos(), ir.OLEN, b.values[x]))
	}
	return b.bind(n, n.Type())
}

// Struct keys refer to fields of the original instantiation. Rebind
// them by position, checking the name and each value's exact type.
func (b *treeBinder) literal(n *ir.CompLitExpr, t *types.Type) ir.Node {
	pos := b.call.Pos()
	if !recordType(t) {
		return nil
	}
	lit := ir.Copy(n).(*ir.CompLitExpr)
	lit.SetPos(pos)
	lit.SetType(t)
	lit.RType = nil
	for i, elem := range lit.List {
		switch key := elem.(type) {
		case *ir.StructKeyExpr:
			j := slices.Index(n.Type().Fields(), key.Field)
			if j < 0 || j >= t.NumFields() || t.Field(j).Sym != key.Field.Sym {
				return nil
			}
			f := t.Field(j)
			v := b.bind(key.Value, f.Type)
			if v == nil {
				return nil
			}
			lit.List[i] = ir.NewStructKeyExpr(pos, f, v)
		case *ir.KeyExpr:
			v := b.bind(key.Value, t.Elem())
			if v == nil {
				return nil
			}
			lit.List[i] = ir.NewKeyExpr(pos, key.Key, v)
		default:
			lit.List[i] = b.bind(elem, t.Elem())
			if lit.List[i] == nil {
				return nil
			}
		}
	}
	return lit
}

// DeepCopy shares names. Allocate a new temporary for every new(value)
// so two calls cannot share an initialization statement or a stack slot.
func (b *treeBinder) initializer(n ir.Node, t *types.Type) ir.Node {
	pos := b.call.Pos()
	source := newInitializer(b.target, n)
	if source == nil || !scalar(t.Elem()) {
		return nil
	}
	value := b.bind(source.Y, t.Elem())
	if value == nil {
		return nil
	}
	// Keep the exact type node used by the initializer. Predeclared
	// aliases can be identical while retaining distinct IR type nodes.
	tmp := typecheck.TempAt(pos, b.fn, value.Type())
	decl := typecheck.Stmt(ir.NewDecl(pos, ir.ODCL, tmp))
	as := ir.NewAssignStmt(pos, tmp, value)
	as.Def = true
	tmp.Defn = as
	result := ir.NewAddrExpr(pos, tmp)
	result.SetInit(ir.Nodes{decl, typecheck.Stmt(as)})
	return typecheck.Expr(result)
}
