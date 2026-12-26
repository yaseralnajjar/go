// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// Track positions relative to one stable string. Endpoints may equal
// len(s), indices must be strictly smaller. Keep the sign separate
// because a search can return a negative sentinel.
type positionFacts struct {
	nonnegative, positive bool
	endpoint, index, room bool // <= len, < len, < len-1
	match                 int  // one plus the byte at a successful search position
}

// The string's own entry records whether it is nonempty and its
// first byte if known. All other entries describe private int locals.
type searchPath map[*ir.Name]positionFacts

func (s searchPath) join(other searchPath, _ bool) bool {
	changed := false
	for x, a := range s {
		b := other[x]
		merged := positionFacts{
			nonnegative: a.nonnegative && b.nonnegative, positive: a.positive && b.positive,
			endpoint: a.endpoint && b.endpoint, index: a.index && b.index, room: a.room && b.room,
		}
		if a.match == b.match {
			merged.match = a.match
		}
		if merged != a {
			s[x] = merged
			changed = true
		}
	}
	return changed
}

type searchWindow struct {
	*reachingValues
	text *ir.Name
}

func (w searchWindow) position(s searchPath, v ir.Node) positionFacts {
	if v == nil || len(v.Init()) != 0 || v.Type() != types.Types[types.TINT] {
		return positionFacts{}
	}
	switch n := v.(type) {
	case *ir.Name:
		return s[n]
	case *ir.BasicLit:
		if integerLiteral(n, 0) {
			return positionFacts{nonnegative: true, endpoint: true, index: s[w.text].positive}
		}
		if integerLiteral(n, 1) {
			return positionFacts{nonnegative: true, positive: true, endpoint: s[w.text].positive}
		}
	case *ir.CallExpr:
		arg, b := lengthArgument(n, typecheck.Target, 0)
		if b != nil && arg == w.text && n.Args[b.Param] == arg {
			a := positionFacts{endpoint: true, index: b.Strict, nonnegative: b.Nonnegative}
			if b.MatchByte != 0 {
				needle := n.Args[b.MatchByte-1]
				if k := bound(needle, -1); k >= 0 && k <= 255 && len(needle.Init()) == 0 {
					a.match = int(k) + 1
				}
			}
			return a
		}
	case *ir.BinaryExpr:
		if n.Op() == ir.OADD && integerLiteral(n.Y, 1) {
			if x, ok := n.X.(*ir.Name); ok && s[x].index && s[x].nonnegative {
				return positionFacts{nonnegative: true, positive: true, endpoint: true, index: s[x].room}
			}
		}
	}
	return positionFacts{}
}

func (w searchWindow) transfer(p *flowPoint, in searchPath) searchPath {
	stmt := w.flow.stmt[p]
	// A short declaration inside a loop can execute repeatedly, even
	// when no assignment follows it in the body. No offset derived
	// from a previous iteration describes the new header.
	if writesIndex(stmt, w.text, nil) {
		return make(searchPath)
	}
	var out searchPath
	directWrites(stmt, func(x *ir.Name) {
		if x.Type() != types.Types[types.TINT] || !w.indexLocal(x) {
			return
		}
		if out == nil {
			out = maps.Clone(in)
		}
		// Parallel assignments read the old versions of all inputs.
		out[x] = w.position(in, assignmentValue(stmt, x))
	})
	if out == nil {
		return in
	}
	return out
}

func (w searchWindow) branch(in searchPath, cmp *ir.BinaryExpr, yes bool) searchPath {
	if len(cmp.Init()) != 0 || len(cmp.X.Init()) != 0 || len(cmp.Y.Init()) != 0 {
		return in
	}
	v, op, k := limitOperands(cmp)
	if x, ok := v.(*ir.Name); ok && w.indexLocal(x) && x.Type() == types.Types[types.TINT] && countLowerBound(cmp, yes, x, 0) {
		a := in[x]
		a.nonnegative = true
		a.positive = a.positive || countLowerBound(cmp, yes, x, 1)
		out := maps.Clone(in)
		out[x] = a
		if a.index {
			text := in[w.text]
			text.positive = true
			out[w.text] = text
		}
		return out
	}
	if idx, ok := v.(*ir.IndexExpr); ok && idx.Op() == ir.OINDEX && idx.X == w.text && integerLiteral(idx.Index, 0) &&
		k >= 0 && k <= 255 && len(idx.Init()) == 0 && (op == ir.OEQ && yes || op == ir.ONE && !yes) {
		out := maps.Clone(in)
		out[w.text] = positionFacts{positive: true, match: int(k) + 1}
		return out
	}
	// If x < len(s), then x+1 cannot overflow. Excluding equality
	// with len(s) proves that the following byte exists as well.
	if cmp.Op() == ir.OEQ && !yes || cmp.Op() == ir.ONE && yes {
		add, ok := cmp.X.(*ir.BinaryExpr)
		if ok && add.Op() == ir.OADD && len(add.Init()) == 0 && integerLiteral(add.Y, 1) && currentLength(cmp.Y, w.text) {
			if x, ok := add.X.(*ir.Name); ok && in[x].index {
				a := in[x]
				a.room = true
				out := maps.Clone(in)
				out[x] = a
				return out
			}
		}
	}
	return in
}

func (w searchWindow) covers(s searchPath, v *ir.SliceExpr) bool {
	if v.High == nil {
		a := w.position(s, v.Low)
		return a.nonnegative && a.endpoint
	}
	a := w.position(s, v.High)
	if !a.nonnegative || !a.endpoint {
		return false
	}
	if v.Low == nil || integerLiteral(v.Low, 0) {
		return true
	}
	// A known different byte at offset zero excludes zero as a
	// successful position, even after a join of several searches.
	first := s[w.text].match
	return integerLiteral(v.Low, 1) && (a.positive || first != 0 && a.match != 0 && first != a.match)
}

func (c countProofs) searchWindows(fn *ir.Func) {
	var inputs ir.NameSet
	ir.Visit(fn, func(n ir.Node) {
		if call, ok := n.(*ir.CallExpr); ok {
			arg, b := lengthArgument(call, typecheck.Target, 0)
			if x, ok := arg.(*ir.Name); ok && b.Strict && x.Type().IsString() {
				inputs.Add(x)
			}
		}
	})
	if len(inputs) == 0 {
		return
	}
	flow := valueFlow{points: make(map[*ir.IndexExpr]*flowPoint), endpoints: make(map[*ir.SliceExpr]*flowPoint)}
	ir.Visit(fn, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.IndexExpr:
			if v.Op() == ir.OINDEX && v.X.Type().IsString() && len(v.Init()) == 0 {
				flow.points[v] = nil
			}
		case *ir.SliceExpr:
			if v.Op() == ir.OSLICESTR && len(v.Init()) == 0 {
				flow.endpoints[v] = nil
			}
		}
	})
	if len(flow.points)+len(flow.endpoints) == 0 {
		return
	}
	// A switch saves its tag once, before any case operands run.
	// Retain its comparison only if every tag input stays unchanged.
	tests := make(map[*flowPoint]*ir.BinaryExpr)
	flow.switchCase = func(p *flowPoint, tag, v ir.Node) {
		add, ok := tag.(*ir.BinaryExpr)
		if !ok || add.Op() != ir.OADD || len(add.Init()) != 0 || !integerLiteral(add.Y, 1) || v.Op() != ir.OLEN {
			return
		}
		x, ok := add.X.(*ir.Name)
		if !ok || x.Type() != types.Types[types.TINT] || x.Curfn != fn || x.IsClosureVar() || x.Addrtaken() || ir.Reassigned(x) {
			return
		}
		tests[p] = ir.NewBinaryExpr(v.Pos(), ir.OEQ, tag, v)
	}
	r := flow.graph(fn, nil)
	if r == nil {
		return
	}
	for p, cmp := range tests {
		if r.flow.predicate == nil {
			r.flow.predicate = make(map[*flowPoint]ir.Node)
		}
		r.flow.predicate[p] = cmp
	}
	for text := range inputs {
		if !r.privateHeader(text) || ir.Reassigned(text) {
			continue
		}
		w := searchWindow{r, text}
		states := solveForward(r, make(searchPath), w.transfer, w.branch, maps.Clone[searchPath], searchPath.join)
		for idx, p := range flow.points {
			if s := states[p]; s != nil && idx.X == text {
				if a := w.position(s, idx.Index); a.index && a.nonnegative {
					idx.SetBounded(true)
				}
			}
		}
		for view, p := range flow.endpoints {
			if s := states[p]; s != nil && view.X == text && w.covers(s, view) {
				view.SetBounded(true)
				c.windows[view] = text
			}
		}
	}
}
