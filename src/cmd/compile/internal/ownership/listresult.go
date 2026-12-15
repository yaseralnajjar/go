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

// A fresh []string result transfers its array and borrows only the first
// parameter's bytes. The normal slice ABI suffices: a returned prefix
// must preserve the allocation base and the entire original capacity.
func listResultType(sig *types.Type) bool {
	if sig.Recv() != nil || sig.IsVariadic() || sig.HasShape() || sig.NumParams() == 0 || sig.NumResults() != 1 ||
		sig.Result(0).Sym != nil || !stringList(sig.Result(0).Type) || sig.Result(0).Type.Sym() != nil ||
		sig.Param(0).Type != types.Types[types.TSTRING] || !borrowFormal(sig.Param(0)) {
		return false
	}
	for _, f := range sig.Params()[1:] {
		if !copyValue(f.Type) {
			return false
		}
	}
	return true
}

func returnsList(fn *ir.Func) bool {
	return fn != nil && listResultType(fn.Type()) && typecheck.Target.OwnershipSummaries[fn].Result == freshResult
}

func listCall(n ir.Node) *ir.CallExpr {
	if returnsList(directTarget(n)) {
		return n.(*ir.CallExpr)
	}
	return nil
}

func listInput(fn *ir.Func) *ir.Name {
	if !returnsList(fn) {
		return nil
	}
	x, _ := fn.Type().Param(0).Nname.(*ir.Name)
	return x
}

// The only writes to a fresh list are checked stores of the original
// input or a substring. A caller may read the result, never initialize it.
func listStore(as *ir.AssignStmt, source *ir.Name) bool {
	idx, ok := as.X.(*ir.IndexExpr)
	if !ok || idx.Op() != ir.OINDEX || !stringList(idx.X.Type()) || source == nil {
		return false
	}
	return as.Y == source || as.Y != nil && as.Y.Op() == ir.OSLICESTR && stringSource(as.Y) == source
}

func (c *checker) storeList(as *ir.AssignStmt, idx *ir.IndexExpr) ir.Node {
	x, ok := idx.X.(*ir.Name)
	if !ok || c.listStorage[x] == nil || borrowRuntimeCall(c.listStorage[x].Y) != "ownershipMakeSlice" ||
		!listStore(as, listInput(c.fn)) || len(as.Init()) != 0 || len(idx.Init()) != 0 || idx.Index.Type() != types.Types[types.TINT] {
		reject(as, "string list store requires a fresh array and a view of the first parameter")
		return as
	}
	c.owner(x)
	c.value(idx.Index)
	c.proveIndex(idx)
	c.value(as.Y)
	if !idx.Bounded() {
		reject(idx, "string list store requires a proven index")
		return as
	}
	return typecheck.Call(as.Pos(), typecheck.LookupRuntime("ownershipStoreString"), ir.Nodes{x, idx.Index, as.Y}, false)
}

func (c *checker) acquireList(as *ir.AssignStmt, x *ir.Name, direct bool) {
	if !direct || !listBinding(as, as.Y) || c.live[x] != 0 || x.Curfn != c.fn || x.AutoTemp() || x.Addrtaken() || x.IsClosureVar() ||
		c.frame != nil || len(as.Y.Init()) != 0 || x.Type().Sym() != nil {
		reject(as, "string list storage requires a fresh local")
		return
	}
	if m, ok := as.Y.(*ir.MakeExpr); ok {
		// Read the count twice only when it has no effects.
		n := m.Len
		if m.Op() != ir.OMAKESLICE || m.Cap != nil || n.Type() != types.Types[types.TINT] || n.Op() != ir.ONAME && bound(n, -1) < 0 {
			reject(as, "string list allocation requires a single named or constant length")
			return
		}
		c.value(n)
		width := x.Type().Elem().Size()
		// This is an exact runtime allocation, never a synthesized
		// stack array. ownershipSliceSize checks the byte product
		// before multiplication, including for dynamic counts.
		lo, hi := c.allocationRange(n)
		if lo < 0 || lo > hi || lo > maxOwnedBytes/width {
			reject(n, "string list allocation requires a nonnegative length")
			return
		}
		c.setExtent(x, extent{lo, lo})
		as.Y = typecheck.Call(as.Pos(), typecheck.LookupRuntime("ownershipMakeSlice", x.Type().Elem()), ir.Nodes{n, n, ir.NewUintptr(as.Pos(), width)}, false)
	} else {
		call := listCall(as.Y)
		if call == nil || call.GoDefer || len(call.Args) == 0 || call.Args[0].Op() != ir.ONAME && !ir.IsConst(call.Args[0], constant.String) {
			reject(as, "string list result needs a named or constant source")
			return
		}
		c.checkedCall(call, false)
	}
	if c.listStorage == nil {
		c.listStorage = make(map[*ir.Name]*ir.AssignStmt)
	}
	c.listStorage[x] = as
	c.declare(x)
	c.heap = append(c.heap, x)
}

func listPrefix(v ir.Node) *ir.Name {
	if s, ok := v.(*ir.SliceExpr); ok && (s.Op() != ir.OSLICE || s.Low != nil || s.Max != nil || s.High == nil) {
		return nil
	}
	return listSource(v)
}

func (c *checker) transferList(v ir.Node) ir.Node {
	if ir.IsNil(v) && len(v.Init()) == 0 {
		return nil
	}
	x := listPrefix(v)
	as := c.listStorage[x]
	if as == nil || c.live[x] <= 0 {
		reject(v, "return requires a fresh string list or its prefix")
		return nil
	}
	if call := listCall(as.Y); call != nil && call.Args[0] != listInput(c.fn) {
		reject(v, "returned list must borrow the first parameter")
		return nil
	}
	c.listView(v)
	return x
}
