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

// A receiver may borrow immutable strings and one exclusive array.
// The strings can share a source. The array has a separate loan even
// when both kinds of headers occur in the same literal.
type recordHeaders uint8

const (
	textHeader recordHeaders = 1 << iota
	bufferHeader
)

func borrowedHeaders(t *types.Type) recordHeaders {
	if !recordReceiver(t) || t.Sym() != nil || t.Elem().Size() > ir.MaxImplicitStackVarSize {
		return 0
	}
	return classifyHeaders(t.Elem().Fields())
}

func classifyHeaders(fields []*types.Field) recordHeaders {
	var headers recordHeaders
	for _, f := range fields {
		switch {
		case scalar(f.Type):
		case f.Type.IsString():
			headers |= textHeader
		case view(f.Type) && scalar(f.Type.Elem()) && headers&bufferHeader == 0:
			headers |= bufferHeader
		default:
			return 0
		}
	}
	return headers
}

func textRecord(t *types.Type) bool     { return borrowedHeaders(t)&textHeader != 0 }
func bufferRecord(t *types.Type) bool   { return borrowedHeaders(t)&bufferHeader != 0 }
func borrowedRecord(t *types.Type) bool { return borrowedHeaders(t) != 0 }

// Static tables can also contain function values with no environment.
// This does not make a function field a copyable value or a call target.
func tableLayout(t *types.Type) bool {
	if !stackRecord(t) || t.Size() > ir.MaxImplicitStackVarSize {
		return false
	}
	text := false
	for _, f := range t.Fields() {
		if f.Type.IsString() {
			text = true
		} else if !scalar(f.Type) && f.Type.Kind() != types.TFUNC {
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
	var forwarded ir.NameSet
	var w nodeWalk
	w.visit = func(n ir.Node) bool {
		parent := w.parent
		if p := bufferProjection(n); p != nil {
			if !c.buffers.project(c.fn, p, n, parent) {
				reject(n, "a receiver buffer requires a fresh local binding")
				return true
			}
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
				if recordArgument(v, x) {
					if bufferRecord(x.Type()) {
						forwarded.Add(x)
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
	if w.visit(c.fn) {
		return
	}
	c.buffers.reborrows(forwarded)
	if !c.buffers.check(c.fn, false) {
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
