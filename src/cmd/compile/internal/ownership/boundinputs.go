// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import "cmd/compile/internal/ir"

// boundInputs records the source bindings used by comparison proofs
// during a single call to block. Branch checkers share the evidence,
// but the inequalities themselves remain local to the relevant edge.
type boundInputs struct {
	stable map[*ir.Name]ir.Node
	used   ir.NameSet
}

// Snapshot only parameters and ordinary short declarations. The IR
// changes during lowering, so the oracle must not survive this walk.
// Range bindings have their own per-iteration rules.
func (b *boundInputs) collect(fn *ir.Func) {
	var writes ir.ReassignOracle
	writes.Init(fn)
	b.stable = make(map[*ir.Name]ir.Node)
	for _, x := range fn.Dcl {
		if x.Curfn != fn || !x.Type().IsInteger() || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() {
			continue
		}
		if x.Class != ir.PPARAM {
			as, ok := x.Defn.(*ir.AssignStmt)
			if x.Class != ir.PAUTO || !ok || !as.Def || as.X != x {
				continue
			}
		}
		if !writes.Reassigned(x) {
			b.stable[x] = x.Defn
		}
	}
}

func (b *boundInputs) unchanged(x *ir.Name) bool {
	if b == nil || x.Curfn == nil || x.AutoTemp() {
		return !ir.Reassigned(x)
	}
	if x.Addrtaken() || x.IsClosureVar() {
		return false
	}
	if b.stable == nil {
		b.collect(x.Curfn)
	}
	if def, ok := b.stable[x]; !ok || x.Defn != def {
		return !ir.Reassigned(x)
	}
	b.used.Add(x)
	return true
}

// Rebuild the evidence after lowering. A new store, a change of
// definition or an address taken through another path invalidates it.
func (b *boundInputs) verify(fn *ir.Func) bool {
	if len(b.used) == 0 {
		return true
	}
	var writes ir.ReassignOracle
	writes.Init(fn)
	for x := range b.used {
		if x.Curfn != fn || x.Defn != b.stable[x] || x.Addrtaken() || x.IsClosureVar() || writes.Reassigned(x) {
			return false
		}
	}
	return true
}
