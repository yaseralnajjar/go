// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"go/token"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A virtual object has an identity even when none of its fields have
// been read. Store links, never copies of the destination. Inline fields
// get their own stable identity on first access.
type graphObject struct {
	fields map[*types.Field]graphValue
}

type graphValue struct {
	typ    *types.Type
	object *graphObject
	leaf   ir.Node // scalar or concrete scalar held by an empty interface
}

func graphZero(n ir.Node, t *types.Type) graphValue {
	v := graphValue{typ: t}
	if t.IsStruct() {
		v.object = &graphObject{fields: make(map[*types.Field]graphValue)}
	} else if scalar(t) {
		v.leaf = ir.NewZero(n.Pos(), t)
	}
	return v
}

type closedGraph struct {
	bodies *graphBodies
	caller *ir.Func
	active map[*ir.Func]bool
	budget int
	prefix ir.Nodes
	bad    ir.Node
	reason string
}

type graphField struct {
	object *graphObject
	field  *types.Field
}

type graphFrame struct {
	parent *graphFrame
	reads  map[graphField]bool
	*closedGraph
	fn   *ir.Func
	vars map[*ir.Name]graphValue
}

func (g *closedGraph) fail(n ir.Node) graphValue {
	return g.conflict(n, "cannot prove the lifetime or effect of this graph operation")
}
func (g *closedGraph) conflict(n ir.Node, reason string) graphValue {
	if g.bad == nil {
		g.bad = n
		g.reason = reason
	}
	return graphValue{}
}

// An inline value copy duplicates only the materialized fields. A link
// continues to point to its original object, including a back edge.
// When the copy is an operand in a larger expression, record a read
// of each whole inline object. A later call can change even a field
// that has never been materialized. A nil field denotes such a read.
func (v graphValue) copied(reads map[graphField]bool) graphValue {
	if !v.typ.IsStruct() {
		return v
	}
	if reads != nil {
		reads[graphField{object: v.object}] = true
	}
	next := &graphObject{fields: make(map[*types.Field]graphValue, len(v.object.fields))}
	for k, field := range v.object.fields {
		next.fields[k] = field.copied(reads)
	}
	v.object = next
	return v
}

func (f *graphFrame) load(n *ir.SelectorExpr) graphValue {
	parent := f.expr(n.X).object
	if parent == nil || n.Selection == nil || n.Prealloc != nil || n.Op() != ir.ODOT && n.Op() != ir.ODOTPTR {
		return f.fail(n)
	}
	if f.reads == nil {
		f.reads = make(map[graphField]bool)
	}
	f.reads[graphField{parent, n.Selection}] = true
	v, ok := parent.fields[n.Selection]
	if !ok {
		v = graphZero(n, n.Type())
		parent.fields[n.Selection] = v
	}
	return v
}

// Materialize an ordinary typed expression exactly where the graph
// operation consumed it. Preserve native arithmetic, including overflow.
func (f *graphFrame) save(value ir.Node) graphValue {
	as := ir.NewAssignStmt(value.Pos(), nil, value)
	slot := bindOwnerSlot(f.caller, as, value.Type())
	f.prefix.Append(typecheck.Stmt(as))
	return graphValue{typ: slot.Type(), leaf: slot}
}

func (f *graphFrame) expr(n ir.Node) graphValue {
	if f.bad != nil {
		return graphValue{}
	}
	if len(n.Init()) != 0 {
		return f.fail(n)
	}
	t := n.Type()
	if t == nil {
		return f.fail(n)
	}
	switch n := n.(type) {
	case *ir.Name:
		if v, ok := f.vars[n]; ok {
			return v
		}
		if f.fn == f.caller && scalar(t) && sourceName(f.fn, n) && (n.Class == ir.PAUTO || n.Class == ir.PPARAM) && !n.Addrtaken() {
			// Capture the value at the store, even if the caller assigns
			// the original variable again before reading the field.
			return f.save(n)
		}
	case *ir.BasicLit:
		if scalar(t) || t.IsString() {
			return graphValue{typ: t, leaf: n}
		}
	case *ir.NilExpr:
		return graphZero(n, t)
	case *ir.SelectorExpr:
		return f.load(n)
	case *ir.AddrExpr:
		if n.Prealloc != nil {
			break
		}
		if (n.Op() == ir.OADDR || n.Op() == ir.OPTRLIT && n.X.Op() == ir.OSTRUCTLIT) && graphFamily(n.X.Type()) {
			v := f.expr(n.X)
			if v.object != nil {
				return graphValue{typ: t, object: v.object}
			}
		}
	case *ir.CompLitExpr:
		if n.Op() != ir.OSTRUCTLIT || n.Prealloc != nil || !graphFamily(t) {
			break
		}
		v := graphZero(n, t)
		for _, elt := range n.List {
			k, ok := elt.(*ir.StructKeyExpr)
			if !ok || k.Field == nil || len(k.Init()) != 0 {
				return f.fail(elt)
			}
			val := f.expr(k.Value)
			if val.typ == nil || !types.IdenticalStrict(k.Field.Type, val.typ) {
				return f.fail(elt)
			}
			if val.typ.IsStruct() && f.reads == nil {
				f.reads = make(map[graphField]bool)
			}
			v.object.fields[k.Field] = val.copied(f.reads)
		}
		return v
	case *ir.StarExpr:
		if n.Op() == ir.ODEREF && graphFamily(t) {
			v := f.expr(n.X)
			if v.object != nil {
				v.typ = t
				return v
			}
		}
	case *ir.UnaryExpr:
		if n.Op() == ir.ONEW && n.X.Op() == ir.OTYPE && graphFamily(t.Elem()) {
			v := graphZero(n, t.Elem())
			v.typ = t
			return v
		}
	case *ir.ConvExpr:
		if t.IsEmptyInterface() && (scalar(n.X.Type()) || n.X.Op() == ir.OLITERAL && n.X.Type().IsString()) && concreteArgument(n, t, true) == n.X {
			v := f.expr(n.X)
			v.typ = t
			return v
		}
	case *ir.TypeAssertExpr:
		if n.Op() == ir.ODOTTYPE && n.ITab == nil && n.Descriptor == nil && !n.UseNilPanic && (scalar(t) || t.IsString()) {
			v := f.expr(n.X)
			if v.leaf != nil && types.IdenticalStrict(v.leaf.Type(), t) {
				v.typ = t
				return v
			}
		}
	case *ir.CallExpr:
		return f.call(n)
	case *ir.BinaryExpr:
		if n.RType != nil {
			break
		}
		x := f.expr(n.X)
		y := f.expr(n.Y)
		if x.typ == nil || y.typ == nil {
			break
		}
		if x.typ.IsPtr() && y.typ.IsPtr() && types.IdenticalStrict(x.typ, y.typ) && (n.Op() == ir.OEQ || n.Op() == ir.ONE) {
			return graphBool(n, (x.object == y.object) == (n.Op() == ir.OEQ))
		}
		if x.typ.IsInteger() && y.typ.IsInteger() && x.leaf != nil && y.leaf != nil && x.leaf.Op() == ir.OLITERAL && y.leaf.Op() == ir.OLITERAL {
			if b, ok := compareConstants(n.Op(), x.leaf, y.leaf); ok {
				return graphBool(n, b)
			}
		}
		if x.typ.IsInteger() && y.typ.IsInteger() && types.IdenticalStrict(x.typ, y.typ) && x.leaf != nil && y.leaf != nil {
			switch n.Op() {
			case ir.OADD, ir.OSUB, ir.OMUL, ir.OXOR, ir.OAND, ir.OANDNOT, ir.OOR, ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE:
				op := ir.Copy(n).(*ir.BinaryExpr)
				op.X, op.Y = x.leaf, y.leaf
				return f.save(op)
			}
		}
	case *ir.LogicalExpr:
		b, ok := graphTruth(f.expr(n.X))
		if !ok {
			break
		}
		if n.Op() == ir.OANDAND && !b || n.Op() == ir.OOROR && b {
			return graphBool(n, b)
		}
		return f.expr(n.Y)
	}
	return f.fail(n)
}

func graphBool(n ir.Node, b bool) graphValue {
	return graphValue{typ: n.Type(), leaf: ir.NewBasicLit(n.Pos(), n.Type(), constant.MakeBool(b))}
}

func graphTruth(v graphValue) (bool, bool) {
	if v.leaf != nil && v.leaf.Op() == ir.OLITERAL && v.leaf.Type().IsBoolean() {
		return constant.BoolVal(v.leaf.Val()), true
	}
	return false, false
}

// Evaluate a field address first. The right side may change a link on
// the path to that field. Whole-record stores require copy semantics
// and cannot be treated as link replacements.
func (f *graphFrame) assign(dst, src ir.Node, op ir.Op) {
	var slots map[*types.Field]graphValue
	var field *types.Field
	var x *ir.Name
	switch n := dst.(type) {
	case *ir.Name:
		if n.Curfn != f.fn || n.Class != ir.PAUTO || n.Addrtaken() || n.IsClosureVar() {
			f.fail(n)
			return
		}
		x = n
	case *ir.SelectorExpr:
		r := f.expr(n.X).object
		if r == nil || n.Selection == nil || n.Prealloc != nil || len(n.Init()) != 0 || n.Op() != ir.ODOT && n.Op() != ir.ODOTPTR {
			f.fail(n)
			return
		}
		// Go orders calls lexically, but a simple field read can be
		// delayed until after a later call in the same expression.
		// Do not freeze a read across a competing store, even when it
		// reaches the field through a different alias or a nested call.
		for caller := f.parent; caller != nil; caller = caller.parent {
			if caller.reads[graphField{r, n.Selection}] || caller.reads[graphField{object: r}] {
				f.conflict(n, "graph field read and replacement in the same expression require separate statements")
				return
			}
		}
		slots, field = r.fields, n.Selection
	default:
		f.fail(dst)
		return
	}
	var v graphValue
	if src == nil {
		if !scalar(dst.Type()) && !dst.Type().IsEmptyInterface() && !graphRecord(dst.Type()) {
			f.fail(dst)
			return
		}
		v = graphZero(dst, dst.Type())
	} else {
		if dst.Type().IsStruct() {
			f.fail(dst)
			return
		}
		if op != ir.OAS {
			if !dst.Type().IsInteger() || src.Op() != ir.OLITERAL || len(src.Init()) != 0 || (op != ir.OADD && op != ir.OSUB) || field == nil {
				f.fail(dst)
				return
			}
			old := slots[field]
			if old.typ == nil {
				old = graphZero(dst, dst.Type())
			}
			if old.leaf == nil || old.leaf.Op() != ir.OLITERAL {
				f.fail(dst)
				return
			}
			tok := token.ADD
			if op == ir.OSUB {
				tok = token.SUB
			}
			val := constant.BinaryOp(old.leaf.Val(), tok, src.Val())
			t := dst.Type()
			if ir.ConstOverflow(val, t) {
				f.fail(dst)
				return
			}
			v = graphValue{typ: t, leaf: ir.NewBasicLit(dst.Pos(), t, val)}
		} else {
			v = f.expr(src)
		}
	}
	if v.typ == nil || !types.IdenticalStrict(v.typ, dst.Type()) {
		f.fail(dst)
		return
	}
	if x != nil {
		f.vars[x] = v
	} else {
		slots[field] = v
	}
}
