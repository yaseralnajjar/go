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

type cancelResults struct {
	fields map[*ir.Func][]*types.Field // original result signature
	slots  map[*ir.CallExpr]ir.Nodes   // private destination for each result
}

// A cancellable call must be a statement so its guard can release all
// live owners before the caller resumes. Give each scalar result a
// distinct caller temporary. The callee borrows the temporaries until
// return. Only the normal edge commits them to user variables.
func (r *cancelResults) stage(pkg *ir.Package, helpers map[*ir.Func]bool) {
	r.fields = make(map[*ir.Func][]*types.Field)
	for _, fn := range pkg.Funcs {
		if !helpers[fn] || fn.Type().NumResults() == 0 {
			continue
		}
		sig := fn.Type()
		if sig.Recv() != nil || sig.HasShape() || slices.ContainsFunc(sig.Results(), func(f *types.Field) bool { return f.Sym != nil }) {
			reject(fn, "a cancellable helper requires unnamed scalar results")
			continue
		}
		r.fields[fn] = sig.Results()
	}
	if len(r.fields) == 0 {
		return
	}
	r.slots = make(map[*ir.CallExpr]ir.Nodes)
	for _, fn := range pkg.Funcs {
		ir.WithFunc(fn, func() {
			rewriteStatements(fn, func(stmt ir.Node) ir.Nodes {
				return r.stageCall(fn, stmt)
			})
		})
	}
}

// Match a direct call that can be separated from its result stores
// without changing evaluation order. Planning must not mutate the call.
func cancellableCall(fn *ir.Func, stmt ir.Node) *ir.CallExpr {
	var values ir.Nodes
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		if n.X == nil || n.X.Op() != ir.ONAME || n.Y == nil {
			return nil
		}
		values = ir.Nodes{n.Y}
	case *ir.AssignListStmt:
		if n.Op() != ir.OAS2 || len(n.Lhs) != len(n.Rhs) || slices.ContainsFunc(n.Lhs, func(x ir.Node) bool { return x.Op() != ir.ONAME }) {
			return nil
		}
		values = n.Rhs
	case *ir.SendStmt:
		// The channel is evaluated before the value. Only an
		// unaliased local handle can be read after the call.
		ch, ok := n.Chan.(*ir.Name)
		if !ok || ch.Curfn != fn || ch.Class != ir.PPARAM && ch.Class != ir.PAUTO || ch.Addrtaken() || ch.IsClosureVar() {
			return nil
		}
		values = ir.Nodes{n.Value}
	case *ir.ReturnStmt:
		values = n.Results
	case *ir.CallExpr:
		values = ir.Nodes{n}
	}
	if len(values) == 0 {
		return nil
	}
	for _, v := range stmt.Init() {
		if _, ok := v.(*ir.Decl); !ok || len(v.Init()) != 0 {
			return nil
		}
	}
	operand := values[0]
	if len(values) > 1 {
		inner := resultCallInit(operand)
		if inner == nil || !inner.Def || len(inner.Rhs) != 1 {
			return nil
		}
		if target := directTarget(inner.Rhs[0]); target == nil || !verifiedResultTemps(fn, target.Type(), inner, values) {
			return nil
		}
		operand = inner.Rhs[0]
	}
	target := directTarget(operand)
	if target == nil || stmt != operand && target.Type().NumResults() != len(values) {
		return nil
	}
	call := operand.(*ir.CallExpr)
	if call.GoDefer || call.IsDDD || len(call.Init()) != 0 || call.Reshape {
		return nil
	}
	return call
}

func (r *cancelResults) stageCall(fn *ir.Func, stmt ir.Node) ir.Nodes {
	call := cancellableCall(fn, stmt)
	if call == nil {
		return nil
	}
	fields := r.fields[directTarget(call)]
	if len(fields) == 0 {
		return nil
	}
	pos := call.Pos()
	var before, temps ir.Nodes
	for _, field := range fields {
		tmp := typecheck.TempAt(pos, fn, field.Type)
		before.Append(typecheck.Stmt(ir.NewAssignStmt(pos, tmp, ir.NewZero(pos, field.Type))))
		call.Args.Append(typecheck.Expr(ir.NewAddrExpr(pos, tmp)))
		temps.Append(tmp)
	}
	r.slots[call] = slices.Clone(temps)
	call.SetType(nil)
	before.Append(call)
	switch n := stmt.(type) {
	case *ir.AssignStmt:
		n.Y = temps[0]
	case *ir.AssignListStmt:
		n.Rhs = temps
	case *ir.SendStmt:
		n.Value = temps[0]
	case *ir.ReturnStmt:
		n.Results = temps
	default:
		return before
	}
	return append(before, stmt)
}

// No caller can observe any intermediate stores. Evaluate the original
// return operands together, before cleanup or a user defer can change
// them. A recovered panic leaves the caller's zero values in place.
func lowerCancelReturns(fn *ir.Func, fields []*types.Field) {
	sig := fn.Type()
	var params []*types.Field
	var names []*ir.Name
	for i, f := range fields {
		p := ir.NewNameAt(fn.Pos(), typecheck.LookupNum(".output", i), types.NewPtr(f.Type))
		p.Class, p.Curfn = ir.PPARAM, fn
		field := types.NewField(p.Pos(), p.Sym(), p.Type())
		field.Nname = p
		params = append(params, field)
		names = append(names, p)
	}
	off := sig.NumParams()
	fn.Dcl = slices.Replace(fn.Dcl, off, off+len(fields), names...)
	fn.Nname.SetType(types.NewSignature(nil, slices.Concat(sig.Params(), params), nil))
	ir.Visit(fn, func(n ir.Node) {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return
		}
		if len(ret.Results) != len(fields) {
			reject(ret, "a cancellable helper must return its results explicitly")
			return
		}
		var dst ir.Nodes
		for _, p := range names {
			dst.Append(ir.NewStarExpr(ret.Pos(), p))
		}
		var as ir.Node
		if len(dst) == 1 {
			as = ir.NewAssignStmt(ret.Pos(), dst[0], ret.Results[0])
		} else {
			as = ir.NewAssignListStmt(ret.Pos(), ir.OAS2, dst, ret.Results)
		}
		ret.PtrInit().Append(typecheck.Stmt(as))
		ret.Results = nil
	})
}

// Recheck the actual calls after cleanup insertion. The original result
// fields determine the output arity independently of the rewritten ABI.
// A guard must borrow exactly the private slots created for this call,
// in result order. No two outputs can share storage.
func (r *cancelResults) verify(proof cancellationProof) bool {
	if len(r.fields) == 0 {
		return len(r.slots) == 0
	}
	seen := make(map[ir.Node]bool)
	count := 0
	for _, edge := range proof {
		fields := r.fields[edge.target]
		if len(fields) == 0 {
			continue
		}
		call, ok := edge.call.(*ir.CallExpr)
		if !ok || len(call.Args) != edge.target.Type().NumParams() || len(r.slots[call]) != len(fields) {
			return false
		}
		start := len(call.Args) - len(fields)
		if start < 0 {
			return false
		}
		for i, f := range fields {
			addr, ok := call.Args[start+i].(*ir.AddrExpr)
			if !ok || addr.Op() != ir.OADDR || len(addr.Init()) != 0 || addr.X != r.slots[call][i] || addr.Type() != edge.target.Type().Param(start+i).Type {
				return false
			}
			x, ok := addr.X.(*ir.Name)
			if !ok || seen[x] || x.Curfn != edge.caller || x.Class != ir.PAUTO || !x.AutoTemp() || !x.Addrtaken() || x.Type() != f.Type || !scalar(x.Type()) || !addr.Type().IsPtr() || addr.Type().Elem() != x.Type() {
				return false
			}
			seen[x] = true
		}
		count++
	}
	return count == len(r.slots)
}
