// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Interpret return expressions in a fresh environment for each call.
// Only the values of immutable scalar parameters cross the boundary.
// The call and its arguments still execute and are checked normally.
type indexCalls struct {
	remaining int
	active    map[*ir.Func]bool
}

func (c *indexCalls) result(inputs indexIntervals, call *ir.CallExpr) (indexInterval, bool) {
	fn := directTarget(call)
	if fn == nil || call.GoDefer || call.IsDDD || len(call.Init()) != 0 || len(call.Fun.Init()) != 0 {
		return indexInterval{}, false
	}
	sig := fn.Type()
	if sig.Recv() != nil || sig.IsVariadic() || sig.NumResults() != 1 || sig.NumParams() != len(call.Args) || call.Type().Kind() != sig.Result(0).Type.Kind() {
		return indexInterval{}, false
	}
	// The BitLen instructions always return a value in [0, width].
	// Some Go fallback declarations have a named result.
	if ir.IsIntrinsicCall(call) {
		if fn.Sym().Pkg.Path == "math/bits" && len(call.Args) == 1 && call.Type() == types.Types[types.TINT] && call.Args[0].Type().IsUnsigned() && types.IdenticalStrict(sig.Param(0).Type, call.Args[0].Type()) {
			switch fn.Sym().Name {
			case "Len", "Len8", "Len16", "Len32", "Len64":
				return interval(0, uint64(call.Args[0].Type().Size()*8)), true
			}
		}
		return indexInterval{}, false
	}
	if sig.Result(0).Sym != nil || c.remaining <= 0 || c.active[fn] || !concreteBody(fn) && !shapeBody(fn) || !tailFrame(fn) {
		return indexInterval{}, false
	}
	c.remaining--
	if c.active == nil {
		c.active = make(map[*ir.Func]bool)
	}
	c.active[fn] = true
	defer delete(c.active, fn)
	var facts indexIntervals
	oracle := indexOracle(fn)
	for i, f := range sig.Params() {
		x, ok := f.Nname.(*ir.Name)
		if !ok || x == nil || x.Curfn != fn || x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || !f.Type.IsInteger() || !types.IdenticalStrict(f.Type, call.Args[i].Type()) || oracle().Reassigned(x) {
			continue
		}
		facts.set(x, inputs.evaluate(call.Args[i], c))
	}
	found := false
	var out indexInterval
	bad := ir.Any(fn, func(n ir.Node) bool {
		facts.recordValue(fn, n, oracle, c)
		ret, ok := n.(*ir.ReturnStmt)
		if !ok {
			return false
		}
		v := singleReturn(ret)
		if v == nil || v.Type().Kind() != call.Type().Kind() {
			return true
		}
		r := facts.evaluate(v, c)
		if !found {
			out = r
			found = true
		} else {
			out = out.hull(r)
		}
		return false
	})
	return out, found && !bad
}
