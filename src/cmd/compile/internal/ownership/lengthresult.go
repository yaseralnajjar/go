// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A length bound is one-sided. In particular, a negative search result
// is valid. A caller needs a separate lower bound before slicing.
func lengthSignature(sig *types.Type, param int) bool {
	if param <= 0 || param > sig.NumParams() || sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() ||
		sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TINT] {
		return false
	}
	t := sig.Param(param - 1).Type
	return t.IsString() || view(t)
}

// A byte-string conversion preserves the byte count, including for
// malformed UTF-8. Conversions involving runes need a different proof.
func lengthArgument(call *ir.CallExpr, pkg *ir.Package) *ir.Name {
	fn := directTarget(call)
	if fn == nil || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.Args) != fn.Type().NumParams() {
		return nil
	}
	i := pkg.OwnershipSummaries[fn].LengthParam
	if !lengthSignature(fn.Type(), i) {
		return nil
	}
	arg := call.Args[i-1]
	if conv, ok := arg.(*ir.ConvExpr); ok && len(conv.Init()) == 0 && (conv.Op() == ir.OBYTES2STR || conv.Op() == ir.OSTR2BYTES) {
		arg = conv.X
	}
	x, _ := arg.(*ir.Name)
	return x
}

// The first statement can save the original length before a search
// consumes its input. Never use a snapshot of an already shortened
// or replaced header as evidence about the caller's input.
func initialLength(fn *ir.Func) (snapshot, input *ir.Name) {
	as, ok := fn.Body[0].(*ir.AssignStmt)
	if !ok || as.Op() != ir.OAS || !as.Def || len(as.Init()) != 1 {
		return nil, nil
	}
	x, ok := as.X.(*ir.Name)
	d, declared := as.Init()[0].(*ir.Decl)
	size, measured := as.Y.(*ir.UnaryExpr)
	if !ok || !declared || d.Op() != ir.ODCL || d.X != x || x.Defn != as ||
		!measured || size.Op() != ir.OLEN || len(size.Init()) != 0 || !stableCountLocal(fn, x) {
		return nil, nil
	}
	p, _ := size.X.(*ir.Name)
	return x, p
}

// A proof is relative to a single incoming parameter. A range key is
// bounded by the header evaluated at loop entry. If that header can
// change, only the original length snapshot remains valid.
type lengthLimitProof struct {
	pkg      *ir.Package
	input    *ir.Name
	snapshot *ir.Name
	stable   bool
}

func (b *lengthLimitProof) assignment(n ir.Node, x *ir.Name) (*ir.Name, bool) {
	if r, ok := n.(*ir.RangeStmt); ok {
		return nil, b.stable && r.Key == x && r.Value != x && (r.X == b.input || currentLength(r.X, b.input))
	}
	if as, ok := n.(*ir.AssignStmt); ok && as.Y == nil && as.Op() == ir.OAS {
		return nil, true // implicit zero
	}
	return b.operand(assignmentValue(n, x))
}

// Return an incoming requirement for a copy, or discharge the upper
// bound directly. Subtracting two lengths cannot overflow an int since
// each ranges from zero to MaxInt. The same holds for a folded length.
func (b *lengthLimitProof) operand(v ir.Node) (*ir.Name, bool) {
	if v == nil || len(v.Init()) != 0 || v.Type() != types.Types[types.TINT] {
		return nil, false
	}
	if ir.IsConst(v, constant.Int) {
		return nil, ir.Int64Val(v) <= 0
	}
	if call, ok := v.(*ir.CallExpr); ok {
		return nil, b.stable && lengthArgument(call, b.pkg) == b.input
	}
	if x, ok := v.(*ir.Name); ok && x != b.snapshot {
		return x, x.Class == ir.PAUTO
	}
	if sub, ok := v.(*ir.BinaryExpr); ok && sub.Op() == ir.OSUB && len(sub.Y.Init()) == 0 &&
		(sub.Y.Op() == ir.OLEN || ir.IsConst(sub.Y, constant.Int) && ir.Int64Val(sub.Y) >= 0) {
		v = sub.X
	}
	return nil, v == b.snapshot || b.stable && currentLength(v, b.input)
}

// The same length must bound all exits. Only build a graph if a
// return depends on a local value. A loop can change that value any
// number of times, including zero.
func inferLengthResult(pkg *ir.Package, fn *ir.Func) {
	sig := fn.Type()
	if !concreteBody(fn) || fn.Sym().Linkname != "" || ir.IsIntrinsicSym(fn.Sym()) || sig.NumParams() == 0 ||
		sig.NumResults() != 1 || sig.Result(0).Type != types.Types[types.TINT] || sig.Result(0).Sym != nil {
		return
	}
	var returns []*ir.ReturnStmt
	if ir.Any(fn, func(n ir.Node) bool {
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return n.Op() == ir.ODEFER || n.Op() == ir.OGO || n.Op() == ir.OCLOSURE || n.Op() == ir.OGOTO
		}
		if len(ret.Results) != 1 || len(ret.Init()) != 0 {
			return true
		}
		returns = append(returns, ret)
		return false
	}) || len(returns) == 0 {
		return
	}
	snapshot, initial := initialLength(fn)
	var graph *reachingValues
	oracle := indexOracle(fn)
params:
	for i, field := range sig.Params() {
		p, _ := field.Nname.(*ir.Name)
		if p == nil || p.Class != ir.PPARAM || p.Curfn != fn || p.Addrtaken() || !lengthSignature(sig, i+1) {
			continue
		}
		proof := &lengthLimitProof{pkg: pkg, input: p, stable: !oracle().Reassigned(p)}
		if initial == p {
			proof.snapshot = snapshot
		}
		if !proof.stable && proof.snapshot == nil {
			continue
		}
		var pending []*valueProof
		for _, ret := range returns {
			x, ok := proof.operand(ret.Results[0])
			if !ok {
				continue params
			}
			if x == nil {
				continue
			}
			if graph == nil {
				events := make(map[ir.Node]*flowPoint, len(returns))
				for _, ret := range returns {
					events[ret] = nil
				}
				graph = new(valueFlow).graph(fn, events)
				if graph == nil {
					return
				}
			}
			at := graph.flow.events[ret]
			if at == nil {
				return
			}
			pending = append(pending, graph.require(graph.need(at, x, valueGoal{limit: proof})))
		}
		if len(pending) > 0 {
			graph.solve()
			for _, q := range pending {
				if q.failed {
					continue params
				}
			}
		}
		fact := pkg.OwnershipSummaries[fn]
		fact.LengthParam = i + 1
		saveSummary(pkg, fn, fact)
		return
	}
}
