// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"math"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
)

// headerSizes records lengths, never capacities or identities. Two
// views of the same bytes may have completely different lengths. A
// missing name has no useful bound beyond its representation.
type headerSizes map[*ir.Name]sizeInterval

func (r *reachingValues) privateHeader(x *ir.Name) bool {
	return x.Curfn == r.fn && (x.Class == ir.PAUTO || x.Class == ir.PPARAM) &&
		!x.IsClosureVar() && !x.Addrtaken() && !r.blocked[x] && !ir.IsBlank(x) &&
		x.Type() != nil && (x.Type().IsString() || x.Type().IsSlice())
}

func (s headerSizes) join(other headerSizes, loop bool) bool {
	changed := false
	for x, old := range s {
		b, ok := other[x]
		if !ok {
			delete(s, x)
			changed = true
			continue
		}
		if b.low < old.low && loop {
			b.low = 0
		}
		if b.high > old.high && loop {
			b.high = math.MaxInt64
		}
		b = sizeInterval{min(old.low, b.low), max(old.high, b.high)}
		if old != b {
			s[x] = b
			changed = true
		}
	}
	return changed
}

// A successful concatenation or append has the sum of the lengths.
// Keep the old check if we cannot represent that sum.
func (a sizeInterval) plus(b sizeInterval) sizeInterval {
	if a.high < 0 || b.high < 0 || a.high > math.MaxInt64-b.high {
		return exactSize(-1)
	}
	return sizeInterval{a.low + b.low, a.high + b.high}
}

func (s headerSizes) length(v ir.Node) sizeInterval {
	if v == nil || len(v.Init()) != 0 {
		return exactSize(-1)
	}
	switch n := v.(type) {
	case *ir.Name:
		if b, ok := s[n]; ok {
			return b
		}
	case *ir.BasicLit:
		if n.Type().IsString() {
			return exactSize(int64(len(ir.StringVal(n))))
		}
	case *ir.MakeExpr:
		if n.Op() == ir.OMAKESLICE && n.Len != nil && len(n.Len.Init()) == 0 {
			return exactSize(bound(n.Len, -1))
		}
	case *ir.ConvExpr:
		if n.Op() == ir.OBYTES2STR || n.Op() == ir.OSTR2BYTES {
			return s.length(n.X)
		}
	case *ir.AddStringExpr:
		b := exactSize(0)
		for _, part := range n.List {
			b = b.plus(s.length(part))
		}
		return b
	case *ir.SliceExpr:
		// A two-index slice can grow up to capacity. Only strings
		// and suffixes with omitted high stay within the old length.
		if n.Op() == ir.OSLICESTR || n.Op() == ir.OSLICE && n.High == nil {
			return s.view(n.X)
		}
	case *ir.CallExpr:
		if n.Op() == ir.OAPPEND && len(n.Args) > 0 {
			extra := exactSize(int64(len(n.Args) - 1))
			if n.IsDDD {
				if len(n.Args) != 2 {
					return exactSize(-1)
				}
				extra = s.length(n.Args[1])
			}
			return s.length(n.Args[0]).plus(extra)
		}
		if n.Op() == ir.OCALLFUNC {
			if input := stringViewInput(n); input != nil {
				return s.view(input)
			}
		}
	}
	return exactSize(-1)
}

func (s headerSizes) view(v ir.Node) sizeInterval {
	return sizeInterval{0, s.length(v).high}
}

// All right hand sides see the incoming state, even in an exchange.
// Only data projections of a certified string result can inherit the
// input ceiling. The lowered error pair may have unrelated lengths.
func (r *reachingValues) transferSizes(p *flowPoint, in headerSizes) headerSizes {
	stmt := r.flow.stmt[p]
	var out headerSizes
	directWrites(stmt, func(x *ir.Name) {
		if !r.privateHeader(x) {
			return
		}
		if out == nil {
			out = maps.Clone(in)
		}
		b := in.length(assignmentValue(stmt, x))
		if as, ok := stmt.(*ir.AssignListStmt); ok && x.Type().IsString() {
			if call := stringProjection(as, x); call != nil {
				b = in.view(stringViewInput(call))
			}
		}
		if b.high < 0 {
			delete(out, x)
		} else {
			out[x] = b
		}
	})
	if out == nil {
		return in
	}
	return out
}

func (r *reachingValues) sizeBranch(in headerSizes, cmp *ir.BinaryExpr, yes bool) headerSizes {
	v, op, k := limitOperands(cmp)
	read, ok := v.(*ir.UnaryExpr)
	if !ok || read.Op() != ir.OLEN || k < 0 || len(read.Init()) != 0 || len(cmp.Init()) != 0 {
		return in
	}
	x, ok := read.X.(*ir.Name)
	if !ok || !r.privateHeader(x) {
		return in
	}
	b, known := in[x]
	if !known {
		b = sizeInterval{0, countLimit(read)}
	}
	_, lo, other := lengthLimit(x, op, k)
	if !yes {
		lo = other
	}
	b.low = max(b.low, lo)
	switch {
	case op == ir.OLT && yes || op == ir.OGE && !yes:
		b.high = min(b.high, k-1)
	case op == ir.OLE && yes || op == ir.OGT && !yes || op == ir.OEQ && yes || op == ir.ONE && !yes:
		b.high = min(b.high, k)
	}
	if b.low > b.high {
		return in
	}
	out := maps.Clone(in)
	out[x] = b
	return out
}

func (r *reachingValues) sizes() map[*flowPoint]headerSizes {
	initial := make(headerSizes)
	if req := typecheck.Target.OwnershipSummaries[r.fn].IntRange; req != nil && req.StringBytes {
		if x, ok := r.fn.Type().Param(req.Param).Nname.(*ir.Name); ok && r.privateHeader(x) {
			initial[x] = sizeInterval{0, req.High}
		}
	}
	return solveForward(r, initial, r.transferSizes, r.sizeBranch, maps.Clone[headerSizes], headerSizes.join)
}

func textLimit(call *ir.CallExpr) (ir.Node, int64) {
	if fn := directTarget(call); fn != nil {
		req := typecheck.Target.OwnershipSummaries[fn].IntRange
		if req != nil && req.StringBytes && req.Param >= 0 && req.Param < len(call.Args) {
			return call.Args[req.Param], req.High
		}
	}
	return nil, -1
}

func sizeUses(fn *ir.Func) (map[ir.Node]*flowPoint, bool) {
	reads := make(map[ir.Node]*flowPoint)
	var sized bool
	ir.Visit(fn, func(n ir.Node) {
		switch n := n.(type) {
		case *ir.MakeExpr:
			if x, _ := variableSlice(n); x != nil {
				sized = true
			}
		case *ir.CallExpr:
			if arg, _ := textLimit(n); arg != nil {
				reads[n] = nil
			}
		}
	})
	return reads, sized
}

func sizeFlow(fn *ir.Func, reads map[ir.Node]*flowPoint) *reachingValues {
	return new(valueFlow).region(fn, reads, func(g *flowGraph) *flowPoint {
		g.forward.headers = make(map[*flowPoint]ir.Node)
		return g.list(fn.Body, new(flowPoint), flowTargets{})
	})
}

// Infer the tightest outstanding requirement on a forwarded input.
// A call guarded in this body must not impose a limit on callers.
// The checker independently verifies every call after staging operands.
func forwardTextLimit(fn *ir.Func) *ir.OwnershipRange {
	calls, _ := sizeUses(fn)
	if len(calls) == 0 {
		return nil
	}
	r := sizeFlow(fn, calls)
	if r == nil {
		return nil
	}
	states := r.sizes()
	var result *ir.OwnershipRange
	for n, at := range calls {
		call := n.(*ir.CallExpr)
		arg, limit := textLimit(call)
		if at == nil || states[at] == nil || call.GoDefer || len(call.Init()) != 0 {
			continue
		}
		if b := states[at].length(arg); b.high >= 0 && b.high <= limit {
			continue
		}
		index := rangeParam(fn, ir.StaticValue(arg))
		if index < 0 {
			continue
		}
		if result != nil && result.Param != index {
			return nil
		}
		if result == nil || limit < result.High {
			result = &ir.OwnershipRange{Param: index, High: limit, StringBytes: true}
		}
	}
	return result
}
