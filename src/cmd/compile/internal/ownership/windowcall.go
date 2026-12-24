// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// A caller may guard an offset before handing it to a table lookup.
// Give the guarded calls one private instance per target. Function
// values, unguarded calls and exported entries keep the original body.
func specializeWindows(pkg *ir.Package, read func(*ir.Package, *ir.Func) *ir.Func) {
	type inputs struct {
		calls []*ir.CallExpr
		span  indexInterval
	}
	targets := make(map[*ir.Func]*inputs)
	for _, fn := range pkg.Funcs {
		sig := fn.Type()
		if sig.NumParams() == 1 && sig.Param(0).Type.IsInteger() && fn.Pragma == 0 && literalStringFunction(fn) && tailFrame(fn) && ir.Any(fn, func(n ir.Node) bool { return n.Op() == ir.OSLICESTR }) {
			targets[fn] = new(inputs)
		}
	}
	if len(targets) == 0 {
		return
	}
	for _, fn := range pkg.Funcs {
		events := make(map[ir.Node]*flowPoint)
		ir.Visit(fn, func(n ir.Node) {
			if call, ok := n.(*ir.CallExpr); ok {
				target := directTarget(call)
				if targets[target] != nil && directRecordCall(call, target) != nil && stableOffset(call.Args[0]) && types.IdenticalStrict(call.Args[0].Type(), target.Type().Param(0).Type) {
					events[call] = nil
				}
			}
		})
		if len(events) == 0 {
			continue
		}
		r := new(valueFlow).graph(fn, events)
		if r == nil {
			continue
		}
		spans := r.selectionRanges(events, func(n ir.Node) (ir.Node, int64) { return n.(*ir.CallExpr).Args[0], 0 })
		for n, span := range spans {
			call := n.(*ir.CallExpr)
			if span.hi >= indexTypeMax(call.Args[0].Type()) {
				continue
			}
			in := targets[directTarget(call)]
			if len(in.calls) > 0 {
				span = span.hull(in.span)
			}
			in.calls = append(in.calls, call)
			in.span = span
		}
	}
	// Read in declaration order for deterministic symbol names.
	for _, target := range pkg.Funcs {
		in := targets[target]
		if in == nil || len(in.calls) == 0 {
			continue
		}
		fn := readFrame(pkg, target, read)
		if fn == nil || !literalStringFunction(fn) || !tailFrame(fn) || !proveTableWindows(fn, in.span) {
			continue
		}
		pkg.Funcs = append(pkg.Funcs, fn)
		for _, call := range in.calls {
			call.Fun = fn.Nname
		}
	}
}

// Prove both the start and the order of the endpoints of table[i:i+k].
// i may itself be a scaled offset. Its upper bound must leave room
// for k in both the table and the machine integer type.
func proveTableWindows(fn *ir.Func, span indexInterval) bool {
	x, ok := fn.Type().Param(0).Nname.(*ir.Name)
	if !ok || x == nil || x.Curfn != fn || x.Class != ir.PPARAM || x.Addrtaken() || x.IsClosureVar() || ir.Reassigned(x) {
		return false
	}
	windows := make(map[ir.Node]*flowPoint)
	ir.Visit(fn, func(n ir.Node) {
		s, ok := n.(*ir.SliceExpr)
		if !ok || s.Op() != ir.OSLICESTR || s.Max != nil || !ir.IsConst(s.X, constant.String) || !stableOffset(s.Low) || !stableOffset(s.High) {
			return
		}
		if add, ok := intSum(s.High); ok && s.Low.Type() == add.Type() && bound(add.Y, -1) >= 0 && ir.SameSafeExpr(s.Low, add.X) {
			windows[s] = nil
		}
	})
	if len(windows) == 0 {
		return false
	}
	r := new(valueFlow).graph(fn, windows)
	if r == nil || !r.indexLocal(x) {
		return false
	}
	uses := make(map[*flowPoint][]indexUse)
	for n, p := range windows {
		if p != nil {
			uses[p] = append(uses[p], indexUse{n, n.(*ir.SliceExpr).Low})
		}
	}
	changed := false
	for n, b := range r.indexPathsFrom(uses, indexIntervals{x: span}) {
		s := n.(*ir.SliceExpr)
		size := int64(len(ir.StringVal(s.X)))
		width := bound(s.High.(*ir.BinaryExpr).Y, -1)
		if width <= size && b.hi <= uint64(size-width) {
			s.SetBounded(true)
			changed = true
		}
	}
	return changed
}
