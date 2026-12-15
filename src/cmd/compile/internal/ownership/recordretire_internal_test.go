// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Build a sparse tree, detach arbitrary branches, then replace one node.
// Independently follow parent links from each pointer in declaration
// order to decide whether it still belongs to the displaced subtree.
func FuzzRecordRetirement(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{0, 0, 1, 0, 3}, uint32(2), uint32(0), uint8(0))
	f.Add([]byte{0, 0, 0, 0}, uint32(0), uint32(3), uint8(1))
	f.Add([]byte{0, 1, 2, 3, 4}, uint32(8), uint32(0), uint8(2))
	pkg := types.NewPkg("record.retire.fuzz", "recordfuzz")
	ptr := types.NewPtr(types.Types[types.TINT])
	sig := types.NewSignature(nil, nil, nil)
	f.Fuzz(func(t *testing.T, parents []byte, cut, scalarMask uint32, target uint8) {
		if len(parents) == 0 {
			return
		}
		parents = parents[:min(len(parents), 32)]
		fn := ir.NewFunc(src.NoXPos, src.NoXPos, pkg.Lookup("run"), sig)
		fn.Dcl = make([]*ir.Name, 0, len(parents))
		records := make([]*localRecord, len(parents))
		for i, p := range parents {
			var parent *localRecord
			if i > 0 && cut>>i&1 == 0 {
				parent = records[int(p)%i]
			}
			r := newRecord(parent, nil)
			records[i] = r
			if parent != nil {
				parent.children[recordKey{index: int64(i)}] = r
			}
			typ := ptr
			if scalarMask>>i&1 != 0 {
				typ = types.Types[types.TINT]
			}
			field := fn.NewLocal(src.NoXPos, pkg.Lookup("slot"), typ)
			r.fields[recordKey{index: 17}] = field
		}
		root := int(target) % len(records)
		var body ir.Nodes
		var plan ownerSlotPlan
		records[root].retire(fn, &body, &plan, fn)
		k := 0
		for i := len(parents) - 1; i >= 0; i-- {
			if scalarMask>>i&1 != 0 {
				continue
			}
			j := i
			for j > root && cut>>j&1 == 0 {
				j = int(parents[j]) % j
			}
			if j != root {
				continue
			}
			if k >= len(body) {
				t.Fatalf("missing release for field %d", i)
			}
			as, ok := body[k].(*ir.AssignStmt)
			if !ok || plan.drops[as] != fn.Dcl[i] || as.X != fn.Dcl[i] || as.Y.Op() != ir.ONIL {
				t.Fatalf("drop %d must clear field %d", k, i)
			}
			k++
		}
		if len(body) != k || len(plan.drops) != k {
			t.Fatalf("expected %d releases, got %d statements and %d registrations", k, len(body), len(plan.drops))
		}
	})
}
