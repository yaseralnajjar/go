// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"go/constant"
)

// Freely copyable strings refer to program-lifetime data. A zero
// value, a literal, a substring and a copy from another checked function
// need no owner, even when a result outlives the caller's stack frame.
// Keep this class separate from scalar: string headers contain pointers
// and must not enter the pointer-free allocator or scalar channel ABI.
func copyValue(t *types.Type) bool { return scalar(t) || t.IsString() }

func (c *checker) stringSlot(v ir.Node) bool {
	x, ok := v.(*ir.Name)
	return ok && x.Type().IsString() && x.Curfn == c.fn && !x.IsClosureVar() &&
		(x.Class == ir.PAUTO || x.Class == ir.PPARAM || x.Class == ir.PPARAMOUT)
}

func (c *checker) stringValue(v ir.Node) {
	switch n := v.(type) {
	case *ir.IndexExpr:
		if n.Op() == ir.OINDEX && stringList(n.X.Type()) {
			c.owner(n.X)
			c.value(n.Index)
			c.proveIndex(n)
			if !n.Bounded() {
				reject(n, "string list needs a proven index")
			}
			return
		}
	case *ir.BasicLit:
		if ir.IsConst(n, constant.String) {
			return
		}
	case *ir.Name:
		if c.strings[n] != nil {
			c.owner(n)
			return
		}
		if c.stringSlot(n) {
			return
		}
	case *ir.ConvExpr:
		if n.Op() == ir.OCONVNOP && n.X.Type().IsString() {
			c.value(n.X)
			return
		}
	case *ir.SliceExpr:
		if n.Op() == ir.OSLICESTR && n.X.Type().IsString() && n.Max == nil {
			c.value(n.X)
			if n.Low != nil {
				c.value(n.Low)
			}
			if n.High != nil {
				c.value(n.High)
			}
			c.viewExtent(n)
			return
		}
	case *ir.CallExpr:
		c.call(n, false)
		return
	}
	reject(v, "string requires immutable program-lifetime storage")
}

func (c *checker) printString(n *ir.CallExpr) ir.Node {
	if len(n.Args) != 1 || !n.Args[0].Type().IsString() {
		reject(n, "print requires one string")
		return n
	}
	arg := n.Args[0]
	c.value(arg)
	name := "ownershipWrite"
	if ir.IsConst(arg, constant.String) {
		s := ir.StringVal(arg)
		if n.Op() == ir.OPRINTLN {
			s += "\n"
		}
		arg = ir.NewString(n.Pos(), s)
	} else {
		arg = typecheck.Conv(arg, types.Types[types.TSTRING])
		if n.Op() == ir.OPRINTLN {
			name = "ownershipWriteln"
		}
	}
	write := typecheck.Call(n.Pos(), typecheck.LookupRuntime(name), ir.Nodes{arg}, false)
	write.(ir.InitNode).SetInit(ir.TakeInit(n))
	return write
}
