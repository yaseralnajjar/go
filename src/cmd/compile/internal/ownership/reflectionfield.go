// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// An indexed lookup is defined only if every reachable index has a
// well-typed answer. The loop proof supplies a nonempty prefix of the
// record. In particular, no default result can mask an indexing panic.
type reflectionProjection struct {
	access         reflectionAccess
	record, result *types.Type
	count          int
	path, tag      string
}

func (b reflectionBindings) project(n ir.Node) ir.Node {
	if len(b.limits) == 0 {
		return nil
	}
	// Walk back along the receiver chain. Only a literal tag key can
	// accompany a projection. No other argument may disappear.
	var p reflectionProjection
	at := n
	for {
		if s, ok := at.(*ir.SelectorExpr); ok && s.Op() == ir.ODOT && len(s.Init()) == 0 && reflectionType(s.X.Type(), "StructField") {
			p.path = "." + s.Sel.Name + p.path
			at = s.X
			continue
		}
		recv, method, args := reflectionMethod(at)
		if recv == nil {
			return nil
		}
		if method == "Field" && len(args) == 1 && at != n {
			i, ok := args[0].(*ir.Name)
			if !ok || len(i.Init()) != 0 || i.Type() != types.Types[types.TINT] || b.limits[i] <= 0 {
				return nil
			}
			// Both descriptors and value snapshots must already have been
			// evaluated. A fresh receiver could have effects on each iteration.
			x, ok := recv.(*ir.Name)
			q, found := b.names[x]
			if !ok || !found || !q.typ.IsStruct() || b.limits[i] > int64(q.typ.NumFields()) {
				return nil
			}
			p.access = q.reflectionAccess
			p.count = int(b.limits[i])
			p.record, p.result = q.typ, n.Type()
			return b.lookup(n, at, i, q, p)
		}
		if len(args) != 0 {
			if method != "Get" || !reflectionType(recv.Type(), "StructTag") || len(args) != 1 || len(args[0].Init()) != 0 || !ir.IsConst(args[0], constant.String) {
				return nil
			}
			p.tag = ir.StringVal(args[0])
		}
		p.path = "." + method + "()" + p.path
		at = recv
	}
}

func (b reflectionBindings) lookup(n, at, index ir.Node, q reflectionQuery, p reflectionProjection) ir.Node {
	fn := b.fields[p]
	if fn == nil {
		var values ir.Nodes
		recv, method, args := reflectionMethod(n)
		if recv == at && reflectionType(at.Type(), "Value") && len(args) == 0 && valueGetter(method, p.record.Field(0).Type) {
			// Read the private copy only after checking every possible getter.
			for _, f := range p.record.Fields()[:p.count] {
				if f.Sym == nil || f.Sym.IsBlank() || !valueGetter(method, f.Type) {
					return nil
				}
			}
		} else {
			// A query such as v.Field(i).Kind() needs the declared field
			// type only. No value is available for a dynamic read here.
			types.CalcSize(p.record)
			b.at = at
			for _, f := range p.record.Fields()[:p.count] {
				b.selected = reflectionQuery{typ: f.Type, reflectionAccess: q.selectField(f)}
				if reflectionType(at.Type(), "StructField") {
					b.selected.field = f
				}
				v := b.fold(n)
				if v == nil || v.Op() != ir.OLITERAL {
					return nil
				}
				values = append(values, v)
			}
		}
		fn = p.declare(n.Pos(), values, len(b.fields))
		b.fields[p] = fn
	}
	args := ir.Nodes{index}
	if fn.Type().NumParams() == 2 {
		args = append(args, q.input)
	}
	return typecheck.Call(n.Pos(), fn.Nname, args, false)
}

func (p reflectionProjection) declare(pos src.XPos, values ir.Nodes, id int) *ir.Func {
	params := []*types.Field{types.NewField(pos, typecheck.Lookup("index"), types.Types[types.TINT])}
	if values == nil {
		params = append(params, types.NewField(pos, typecheck.Lookup("v"), p.record))
	}
	results := []*types.Field{types.NewField(pos, nil, p.result)}
	sym := typecheck.LookupNum(".ownershipFieldAt.", id)
	fn := ir.NewFunc(pos, pos, sym, types.NewSignature(nil, params, results))
	typecheck.DeclFunc(fn)
	defer typecheck.FinishFuncBody()
	leaf := func(i int) ir.Node {
		var v ir.Node
		if values != nil {
			v = values[i]
		} else {
			v = typecheck.Conv(typecheck.DotField(pos, fn.Dcl[1], i), p.result)
		}
		return typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{v}))
	}
	fn.Body = ir.Nodes{fieldTree(pos, fn.Dcl[0], p.count, leaf)}
	return fn
}
