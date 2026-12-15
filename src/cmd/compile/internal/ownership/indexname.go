// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
)

// Resolve immutable local offsets before deriving loans. The forward
// and backward passes then see the same constant projection. Keep
// bounds checks independent: knowing the index says nothing about the
// length of a slice. Collect all proofs before changing the IR on which
// the reassignment oracle depends.
func resolveIndexNames(fn *ir.Func) {
	var writes *ir.ReassignOracle
	var indices map[*ir.IndexExpr]ir.Node
	ir.VisitList(fn.Body, func(n ir.Node) {
		at, ok := n.(*ir.IndexExpr)
		if !ok || at.Op() != ir.OINDEX || at.RType != nil || len(at.Init()) != 0 {
			return
		}
		x, ok := at.Index.(*ir.Name)
		if !ok || x.Class != ir.PAUTO || x.Curfn != fn || x.IsClosureVar() || x.AutoTemp() || x.Addrtaken() || !x.Type().IsInteger() {
			return
		}
		if !at.X.Type().IsArray() && !at.X.Type().IsSlice() {
			return
		}
		if writes == nil {
			writes = new(ir.ReassignOracle)
			writes.Init(fn)
			indices = make(map[*ir.IndexExpr]ir.Node)
		}
		// Follow ordinary copies and individual components of parallel
		// declarations. Never convert across index types. Treat the
		// proven value as an offset, without folding the base expression.
		v := writes.StaticValue(x)
		if v != nil && len(v.Init()) == 0 && bound(v, -1) >= 0 && types.Identical(v.Type(), x.Type()) {
			indices[at] = ir.NewBasicLit(at.Pos(), x.Type(), v.Val())
		}
	})
	for at, k := range indices {
		at.Index = k
	}
}
