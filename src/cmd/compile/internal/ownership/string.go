// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"go/constant"
)

// Freely copyable strings refer to program-lifetime data. A zero
// value, a literal, a substring and a copy from another checked function
// need no owner, even when a result outlives the caller's stack frame.
// Keep this class separate from scalar: string headers contain pointers
// and must not enter the pointer-free allocator or scalar channel ABI.
func copyValue(t *types.Type) bool { return scalar(t) || t.IsString() }

// A checked package can expose a string initialized from static data.
// Imported names have no Defn. The defining package checks the initializer,
// and no package admits these names as writable string slots or places.
// Even a worker can therefore copy the header without synchronization.
func packageText(x *ir.Name) bool {
	if !x.Type().IsString() || !packageStorage(x) {
		return false
	}
	if x.Defn == nil {
		return true
	}
	as, ok := x.Defn.(*ir.AssignStmt)
	return ok && as.X == x && len(as.Init()) == 0 && as.Y != nil &&
		len(as.Y.Init()) == 0 && ir.IsConst(as.Y, constant.String)
}

func (c *checker) stringSlot(v ir.Node) bool {
	x, ok := v.(*ir.Name)
	return ok && x.Type().IsString() && x.Curfn == c.fn && !x.IsClosureVar() &&
		(x.Class == ir.PAUTO || x.Class == ir.PPARAM || x.Class == ir.PPARAMOUT)
}

func (c *checker) stringValue(v ir.Node) {
	if x := textProjection(v); x != nil && x.Class == ir.PPARAM && x.Curfn == c.fn && !x.IsClosureVar() && c.live[x] != 0 {
		return
	}
	switch n := v.(type) {
	case *ir.IndexExpr:
		if n.Op() == ir.OINDEX && c.tableLoans.table(n.X) {
			c.value(n.Index)
			c.proveIndex(n)
			return
		}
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
		if c.stringSlot(n) || packageText(n) {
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

// Leave argument ordering and literal coalescing to walkPrint, just as
// for an ordinary Go call. Only values with synchronous writers can pass.
func (c *checker) printValues(call *ir.CallExpr) {
	for i, arg := range call.Args {
		if !arg.Type().IsString() && !wordScalar(arg.Type()) {
			reject(arg, "print requires strings, integers or booleans")
			continue
		}
		c.value(arg)
		if ir.IsConst(arg, constant.Int) || ir.IsConst(arg, constant.Bool) {
			call.Args[i] = ir.NewBasicLit(arg.Pos(), types.Types[types.TSTRING], constant.MakeString(arg.Val().ExactString()))
		}
	}
}
