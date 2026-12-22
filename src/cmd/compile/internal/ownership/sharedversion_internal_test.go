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

// Each byte names two pointers and an operation. Compare the compiler's
// component walk with the transitive closure of an eight-slot relation.
// One observed address or mutation must exclude every connected slot,
// including copies made after the observation and before a backedge.
func FuzzVersionSlots(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.versions", "versions")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	sig := types.NewSignature(nil, nil, nil)
	f.Add([]byte{1, 10, 19, 24, 67}, byte(1))
	f.Add([]byte{131, 1, 10, 19, 37}, byte(17))
	f.Add([]byte{1, 10, 194, 29, 46}, byte(9))
	f.Fuzz(func(t *testing.T, ops []byte, shared byte) {
		if len(ops) > 128 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), sig)
		slots := make(versionSlots)
		var names [8]*ir.Name
		var reach [8]byte
		var replaced, invalid byte
		for i := range names {
			x := ir.NewNameAt(pos, pkg.Lookup(string(rune('a'+i))), ptr)
			x.Class, x.Curfn = ir.PAUTO, fn
			names[i] = x
			reach[i] = 1 << i
			slots[x] = &versionSlot{shared: shared&(1<<i) != 0, initialized: true}
		}
		for _, op := range ops {
			i, j := op&7, (op>>3)&7
			x := names[i]
			value := ir.NewStarExpr(pos, x)
			value.SetType(word)
			value.SetTypecheck(1)
			switch op >> 6 {
			case 0:
				fn.Body.Append(ir.NewAssignStmt(pos, x, names[j]))
				replaced |= 1 << i
				reach[i] |= 1 << j
				reach[j] |= 1 << i
			case 1:
				fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, value))
			case 2:
				fn.Body.Append(ir.NewAssignStmt(pos, value, ir.NewInt(pos, 1)))
				invalid |= 1 << i
			case 3:
				fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, x))
				invalid |= 1 << i
			}
		}
		for k := range reach {
			for i := range reach {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		slots.inspect(fn)
		slots.selectComponents()
		for i, x := range names {
			want := reach[i]&invalid == 0 && reach[i]&shared&replaced != 0
			if slots[x].lower != want {
				t.Fatalf("ops %x shared %08b slot %d: want selection %v", ops, shared, i, want)
			}
		}
	})
}
