// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ssagen

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/ssa"
)

// Verify the actual uses introduced by order and walk. A derived pointer
// may only address a scalar load. Debug builds may first spill an incoming
// register to its own parameter slot; stack arguments start in that slot.
func verifyBorrowUses(f *ssa.Func, plan *ir.OwnershipClosure) string {
	type incoming struct{ slot, arg bool }
	formals := make(map[*ir.Name]*incoming)
	for _, c := range plan.Captures {
		if c.Type.IsPtr() {
			formals[c.Inner] = new(incoming)
		}
	}
	var work []*ssa.Value
	seen := make([]bool, f.NumValues())
	add := func(v *ssa.Value) {
		if !seen[v.ID] {
			seen[v.ID] = true
			work = append(work, v)
		}
	}
	type use struct {
		v   *ssa.Value
		arg int
	}
	uses := make([][]use, f.NumValues())
	for _, b := range f.Blocks {
		for _, ctrl := range b.ControlValues() {
			uses[ctrl.ID] = append(uses[ctrl.ID], use{})
		}
		for _, v := range b.Values {
			if v.Op == ssa.OpArg || v.Op == ssa.OpLocalAddr {
				name, _ := v.Aux.(*ir.Name)
				if in := formals[name]; in != nil {
					if v.Op == ssa.OpArg {
						if v.Type != name.Type() {
							return "wrong incoming pointer type"
						}
						in.arg = true
					} else {
						if !v.Type.IsPtr() || v.Type.Elem() != name.Type() {
							return "wrong incoming slot type"
						}
						in.slot = true
					}
					add(v)
				}
			}
			for i, a := range v.Args {
				uses[a.ID] = append(uses[a.ID], use{v, i})
			}
		}
	}
	for name, in := range formals {
		abi := ssa.ParamAssignmentForArgName(f, name)
		if !in.slot || len(abi.Registers) != 0 && !in.arg {
			return "missing incoming hidden pointer"
		}
	}
	for len(work) != 0 {
		ptr := work[len(work)-1]
		work = work[:len(work)-1]
		for _, u := range uses[ptr.ID] {
			v := u.v
			if v == nil {
				return "pointer used as block control"
			}
			if ptr.Op == ssa.OpLocalAddr {
				switch {
				case v.Op == ssa.OpLoad && u.arg == 0 && v.Type == ptr.Type.Elem():
					add(v)
					continue
				case v.Op == ssa.OpStore && u.arg == 0 && v.Args[1].Op == ssa.OpArg && v.Args[1].Aux == ptr.Aux && v.Block == f.Entry:
					continue
				}
				return "parameter address used by " + v.Op.String()
			}
			switch v.Op {
			case ssa.OpStore:
				if ptr.Op == ssa.OpArg && u.arg == 1 && v.Block == f.Entry &&
					v.Args[0].Op == ssa.OpLocalAddr && v.Args[0].Aux == ptr.Aux {
					continue
				}
			case ssa.OpLoad:
				if u.arg == 0 && (v.Type.IsInteger() || v.Type.IsBoolean() || v.Type.IsFloat()) && v.Type == ptr.Type.Elem() {
					continue
				}
			case ssa.OpCopy, ssa.OpPhi, ssa.OpNilCheck:
				if v.Type == ptr.Type && (v.Op == ssa.OpPhi || u.arg == 0) {
					add(v)
					continue
				}
			case ssa.OpOffPtr:
				if u.arg == 0 && v.Type.IsPtr() && v.AuxInt >= 0 &&
					v.AuxInt <= ptr.Type.Elem().Size()-v.Type.Elem().Size() {
					add(v)
					continue
				}
			case ssa.OpPtrIndex:
				if u.arg == 0 && ptr.Type.Elem().IsArray() && v.Type.IsPtr() && v.Type.Elem() == ptr.Type.Elem().Elem() {
					idx := v.Args[1]
					if (idx.Op == ssa.OpConst64 || idx.Op == ssa.OpConst32) && idx.AuxInt >= 0 && idx.AuxInt < ptr.Type.Elem().NumElem() {
						add(v)
						continue
					}
				}
			}
			return "borrowed pointer used by " + v.Op.String()
		}
	}
	return ""
}
