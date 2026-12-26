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

// A cancellable call needs a statement for its guard. Keep the original
// results in the Go calling convention and collect them into distinct,
// private temporaries. Only the normal edge can use those temporaries.
func (r *cancelResults) stage(pkg *ir.Package, helpers map[*ir.Func]bool) {
	r.fields = make(map[*ir.Func][]*types.Field)
	for _, fn := range pkg.Funcs {
		if !helpers[fn] || fn.Type().NumResults() == 0 || returnsOwnedSlice(fn) {
			continue
		}
		sig := fn.Type()
		if sig.Recv() != nil || sig.HasShape() {
			reject(fn, "a cancellable helper requires a non-generic function without a receiver")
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
				return r.stageOperands(fn, stmt)
			})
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
		if !stableSendChannel(fn, n) {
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
	if !declarationsOnly(stmt.Init()) {
		return nil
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
	var temps ir.Nodes
	for _, field := range fields {
		temps.Append(typecheck.TempAt(call.Pos(), fn, field.Type))
	}
	r.slots[call] = slices.Clone(temps)
	call.SetType(nil)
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
		return ir.Nodes{call}
	}
	return ir.Nodes{call, stmt}
}

// Check the actual result order after cleanup insertion, independently
// of the augmented signature. A temporary cannot belong to two sites.
func (r *cancelResults) verify(proof cancellationProof) bool {
	seen := make(map[ir.Node]bool)
	count := 0
	for n, edge := range proof {
		fields := r.fields[edge.target]
		if len(fields) == 0 {
			continue
		}
		block, ok := n.(*ir.BlockStmt)
		if !ok {
			return false
		}
		as := checkedSignal(block)
		if as == nil || as.Rhs[0] != edge.call || directTarget(edge.call) != edge.target || len(as.Lhs) != len(fields)+1 {
			return false
		}
		call := as.Rhs[0].(*ir.CallExpr)
		if len(call.Args) != edge.target.Type().NumParams() || !slices.Equal(as.Lhs[:len(fields)], r.slots[call]) {
			return false
		}
		for i, dst := range as.Lhs {
			x := dst.(*ir.Name)
			if seen[x] || x.Curfn != edge.caller || !plainResult(x.Type()) || i < len(fields) && x.Type() != fields[i].Type {
				return false
			}
			seen[x] = true
		}
		count++
	}
	return count == len(r.slots)
}
