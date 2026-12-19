// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A text record stores immutable string views alongside a private
// cursor. Only scalar fields may change.
func textRecord(t *types.Type) bool {
	return t.IsPtr() && t.Sym() == nil && textRow(t.Elem())
}

func textRow(t *types.Type) bool { return recordLayout(t, false) }

// Static tables can also contain function values with no environment.
// This does not make a function field a copyable value or a call target.
func recordLayout(t *types.Type, table bool) bool {
	if !stackRecord(t) || t.Size() > ir.MaxImplicitStackVarSize {
		return false
	}
	text := false
	for _, f := range t.Fields() {
		if f.Type.IsString() {
			text = true
		} else if !scalar(f.Type) && !(table && f.Type.Kind() == types.TFUNC) {
			return false
		}
	}
	return text
}

func staticText(n ir.Node) bool {
	if len(n.Init()) != 0 || !n.Type().IsString() {
		return false
	}
	x, ok := n.(*ir.Name)
	return ir.IsConst(n, constant.String) || ok && packageText(x)
}

func textProjection(n ir.Node) *ir.Name {
	v, ok := n.(*ir.SelectorExpr)
	if !ok || v.Op() != ir.ODOTPTR || len(v.Init()) != 0 || !v.Type().IsString() || v.Selection == nil {
		return nil
	}
	x, ok := v.X.(*ir.Name)
	if !ok || !textRecord(x.Type()) {
		return nil
	}
	return x
}

func recordFactorySignature(fn *ir.Func) bool {
	sig := fn.Type()
	return sig.Recv() == nil && !sig.IsVariadic() && !sig.HasShape() && sig.NumParams() == 1 &&
		sig.NumResults() == 1 && (sig.Param(0).Type.IsString() && textRecord(sig.Result(0).Type) ||
		view(sig.Param(0).Type) && bufferRecord(sig.Result(0).Type)) &&
		fn.Sym().Linkname == "" && fn.Pragma&^ir.Noinline == 0 && !ir.IsIntrinsicSym(fn.Sym())
}

// A constructor template is a single literal. Its only nonconstant
// operand uses the parameter exactly once. Check the body both in the
// defining package and after reading the template in a client.
func recordFactory(fn *ir.Func) *ir.AddrExpr {
	if !concreteBody(fn) || !recordFactorySignature(fn) || len(fn.Body) != 1 {
		return nil
	}
	ret, ok := fn.Body[0].(*ir.ReturnStmt)
	if !ok || len(ret.Init()) != 0 || len(ret.Results) != 1 {
		return nil
	}
	addr, ok := ret.Results[0].(*ir.AddrExpr)
	if !ok || addr.Op() != ir.OPTRLIT || len(addr.Init()) != 0 || addr.Type() != fn.Type().Result(0).Type {
		return nil
	}
	if recordInitializer(addr.X, addr.Type(), fn.Type().Param(0).Nname) == nil {
		return nil
	}
	return addr
}

// Both construction and replacement must use the input exactly once.
// Constant scalar fields may initialize the cursor state.
func recordInitializer(value ir.Node, ptr *types.Type, arg types.Object) *ir.CompLitExpr {
	lit, ok := value.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || lit.Type() != ptr.Elem() {
		return nil
	}
	found := false
	for _, elt := range lit.List {
		k, ok := elt.(*ir.StructKeyExpr)
		if !ok || k.Field == nil || k.Value == nil || len(k.Init()) != 0 || len(k.Value.Init()) != 0 || k.Field.Type != k.Value.Type() {
			return nil
		}
		if k.Value == arg && !found {
			found = true
		} else if !scalar(k.Field.Type) || k.Value.Op() != ir.OLITERAL {
			return nil
		}
	}
	if !found {
		return nil
	}
	return lit
}

// Bind the one input checked by recordInitializer on a fresh copy.
func bindRecord(lit *ir.CompLitExpr, param types.Object, input ir.Node) {
	for _, elt := range lit.List {
		k := elt.(*ir.StructKeyExpr)
		if k.Value == param {
			k.Value = input
			return
		}
	}
	panic("missing record input")
}

// Materialize each constructor in the caller's frame. A stored value
// needs a distinct local. A temporary lives through the consuming call.
func lowerBorrowedFactories(pkg *ir.Package) {
	var factories map[*ir.Func]*ir.AddrExpr
	for _, fn := range pkg.Funcs {
		if addr := recordFactory(fn); addr != nil {
			if factories == nil {
				factories = make(map[*ir.Func]*ir.AddrExpr)
			}
			factories[fn] = addr
			markTemplate(pkg, fn)
		}
	}
	if len(factories) == 0 {
		return
	}
	pkg.Funcs = slices.DeleteFunc(pkg.Funcs, func(fn *ir.Func) bool {
		if factories[fn] != nil {
			fn.Body = nil
			return true
		}
		expand := func(slot *ir.Node) {
			target := directTarget(*slot)
			addr := factories[target]
			if addr == nil {
				return
			}
			call := (*slot).(*ir.CallExpr)
			if call.Fun != target.Nname || len(call.Init()) != 0 || len(call.Args) != 1 || call.GoDefer ||
				call.IsDDD || call.DeferAt != nil || call.RType != nil || len(call.KeepAlive) != 0 || !constructorInput(fn, call.Args[0]) {
				return
			}
			value := ir.DeepCopy(call.Pos(), addr).(*ir.AddrExpr)
			bindRecord(value.X.(*ir.CompLitExpr), target.Type().Param(0).Nname, call.Args[0])
			*slot = value
		}
		ir.Visit(fn, func(n ir.Node) {
			switch n := n.(type) {
			case *ir.AssignStmt:
				if n.Def {
					expand(&n.Y)
				}
			case *ir.CallExpr:
				if n.Op() != ir.OCALLFUNC || n.GoDefer {
					return
				}
				for i, arg := range n.Args {
					if conv, ok := arg.(*ir.ConvExpr); ok && conv.Op() == ir.OCONVIFACE {
						expand(&conv.X)
					} else {
						expand(&n.Args[i])
					}
				}
			}
		})
		return false
	})
}

// borrowedLiteral recognizes only the defining assignment of a private
// stack slot. Reconstruct the loans from this same shape again on the
// lowered control-flow graph, independently of last-use placement.
func borrowedLiteral(x *ir.Name) *ir.CompLitExpr {
	if x.Class != ir.PAUTO || x.IsClosureVar() || !borrowedRecord(x.Type()) {
		return nil
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	if !ok || !as.Def || as.X != x {
		return nil
	}
	return borrowedPointer(as.Y)
}

func borrowedPointer(n ir.Node) *ir.CompLitExpr {
	ptr, ok := n.(*ir.AddrExpr)
	if !ok || ptr.Op() != ir.OPTRLIT || len(ptr.Init()) != 0 || !borrowedRecord(ptr.Type()) {
		return nil
	}
	lit, ok := ptr.X.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 || lit.Type() != ptr.Type().Elem() {
		return nil
	}
	return lit
}

func constructorInput(fn *ir.Func, n ir.Node) bool {
	if view(n.Type()) {
		return nilBuffer(n) || bufferSource(fn, n) != nil
	}
	return textInput(fn, n)
}

func textInput(fn *ir.Func, n ir.Node) bool {
	if staticText(n) {
		return true
	}
	if tail, ok := n.(*ir.SliceExpr); ok && tail.Op() == ir.OSLICESTR && len(tail.Init()) == 0 && tail.Max == nil {
		n = tail.X
	}
	x, ok := n.(*ir.Name)
	return ok && x.Curfn == fn && x.Type().IsString() && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) &&
		!x.IsClosureVar() && !x.Addrtaken() && !ir.Reassigned(x)
}

// A record parameter is an exclusive synchronous loan. A local initialized
// with a borrowed header cannot be moved into an enclosing scope. Both
// may be forwarded directly, but only parameters may project fields.
func (c *checker) recordLoans() {
	var slots map[*ir.Name]bool
	track := func(x *ir.Name) {
		if slots == nil {
			slots = make(map[*ir.Name]bool)
		}
		slots[x] = true
	}
	for _, f := range c.fn.Type().Params() {
		if !borrowedRecord(f.Type) {
			continue
		}
		x, _ := f.Nname.(*ir.Name)
		if x == nil || x.Curfn != c.fn || x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() ||
			c.fn.IsClosure() || types.IsExported(c.fn.Sym().Name) || c.fn.Type().HasShape() {
			reject(c.fn, "record receiver requires a private synchronous function")
			return
		}
		track(x)
		c.live[x] = -1
	}
	for _, x := range c.fn.Dcl {
		if lit := borrowedLiteral(x); lit != nil && x.Curfn == c.fn && !x.Addrtaken() && !ir.Reassigned(x) && (c.borrowTextFields(lit) || c.buffers.plans[x] != nil) {
			track(x)
		}
	}
	var exposed, forwarded map[*ir.Name]bool
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		parent := w.parent
		if p := bufferProjection(n); p != nil {
			if exposed[p] || forwarded[p] || !c.buffers.project(c.fn, p, n, parent) {
				reject(n, "a receiver buffer requires one exclusive local binding")
				return true
			}
			if exposed == nil {
				exposed = make(map[*ir.Name]bool)
			}
			exposed[p] = true
			return false
		}
		switch x := n.(type) {
		case *ir.Name:
			if !slots[x] {
				return false
			}
			switch v := parent.(type) {
			case *ir.AssignStmt:
				if v == x.Defn && v.X == x {
					return false
				}
			case *ir.Decl:
				if v.X == x {
					return false
				}
			case *ir.SelectorExpr:
				if x.Class == ir.PPARAM && v.Op() == ir.ODOTPTR && v.X == x && len(v.Init()) == 0 && copyValue(v.Type()) {
					return false
				}
			case *ir.CallExpr:
				if recordArgument(v, x) && !exposed[x] {
					if bufferRecord(x.Type()) {
						if forwarded == nil {
							forwarded = make(map[*ir.Name]bool)
						}
						forwarded[x] = true
					}
					return false
				}
			}
			reject(x, "borrowed record requires a synchronous call or parameter projection")
			return true
		case *ir.CallExpr:
			if x.Op() != ir.OCALLFUNC || x.GoDefer {
				break
			}
			for _, arg := range x.Args {
				if lit := borrowedPointer(arg); lit != nil {
					c.borrowTextFields(lit)
				}
			}
		case *ir.AddrExpr:
			if len(slots) != 0 && x.Op() == ir.OADDR && ir.Any(x.X, func(n ir.Node) bool { v, _ := n.(*ir.Name); return slots[v] }) {
				reject(x, "cannot take the address of a borrowed record projection")
				return true
			}
		case *ir.GoDeferStmt:
			if ir.Any(x.Call, func(n ir.Node) bool {
				v, _ := n.(*ir.Name)
				return slots[v] || borrowedPointer(n) != nil
			}) {
				reject(x, "cannot delay a borrowed record call")
				return true
			}
		case *ir.ClosureExpr:
			for _, v := range x.Func.ClosureVars {
				if slots[v.Canonical()] {
					reject(x, "cannot capture a borrowed record")
					return true
				}
			}
		}
		return w.children(n)
	}
	if !w.visit(c.fn) && !c.buffers.check(c.fn, false) {
		reject(c.fn, "backing slice conflicts with a live record borrow")
	}
}

func (c *checker) borrowTextFields(lit *ir.CompLitExpr) bool {
	found := false
	for _, elt := range lit.List {
		k, ok := elt.(*ir.StructKeyExpr)
		if !ok || !k.Field.Type.IsString() || staticText(k.Value) || !textInput(c.fn, k.Value) {
			continue
		}
		if c.textInputs == nil {
			c.textInputs = make(map[*ir.StructKeyExpr]bool)
		}
		c.textInputs[k] = true
		found = true
	}
	return found
}

func recordArgument(call *ir.CallExpr, x *ir.Name) bool {
	return call.Op() == ir.OCALLFUNC && !call.GoDefer && call.DeferAt == nil && len(call.KeepAlive) == 0 && slices.Contains(call.Args, ir.Node(x))
}

// A projected header can be measured immediately or bound to a fresh
// borrow for this call. The ordinary string effect analysis checks all
// copies, slices, captures and forwarding of that binding.
func textRead(n, parent ir.Node, borrowed map[*ir.Name]bool) bool {
	switch v := parent.(type) {
	case *ir.UnaryExpr:
		return v.Op() == ir.OLEN && v.X == n
	case *ir.AssignStmt:
		x, _ := v.X.(*ir.Name)
		return borrowed[x] && x.Defn == v && v.Y == n
	}
	return false
}
