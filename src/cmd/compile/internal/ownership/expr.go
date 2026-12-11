// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/internal/objabi"
	"strings"
)

func arithmetic(op ir.Op) bool {
	switch op {
	case ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		return true
	}
	return false
}

func (c *checker) value(v ir.Node) {
	if len(v.Init()) != 0 || v.Type() == nil || !scalar(v.Type()) {
		reject(v, "expected a scalar value")
		return
	}
	switch v.Op() {
	case ir.OLITERAL:
	case ir.ONAME, ir.ODEREF, ir.ODOT, ir.ODOTPTR, ir.OINDEX:
		c.place(v)
	case ir.OCALLFUNC:
		c.call(v.(*ir.CallExpr))
	case ir.OLEN, ir.OCAP:
		x := v.(*ir.UnaryExpr).X
		if view(x.Type()) {
			c.borrow(x)
		} else {
			reject(v, "unsupported length operand")
		}
	case ir.OCONV, ir.OCONVNOP:
		c.value(v.(*ir.ConvExpr).X)
	case ir.ONEG, ir.ONOT, ir.OBITNOT, ir.OPLUS:
		c.value(v.(*ir.UnaryExpr).X)
	case ir.OANDAND, ir.OOROR:
		n := v.(*ir.LogicalExpr)
		c.value(n.X)
		c.value(n.Y)
	case ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE,
		ir.OADD, ir.OSUB, ir.OMUL, ir.ODIV, ir.OMOD, ir.OLSH, ir.ORSH, ir.OAND, ir.OOR, ir.OXOR, ir.OANDNOT:
		n := v.(*ir.BinaryExpr)
		c.value(n.X)
		c.value(n.Y)
	default:
		reject(v, "unsupported expression "+v.Op().String())
	}
}

func (c *checker) owner(v ir.Node) *ir.Name {
	if p, ok := v.(*ir.Name); ok && c.live[p] != 0 {
		return p
	}
	reject(v, "expected a live owner or borrowed parameter")
	return nil
}

// place returns the root storage of a checked location. The linker rejects
// any remaining bounds-panic calls after SSA optimization.
func (c *checker) place(v ir.Node) *ir.Name {
	if len(v.Init()) != 0 {
		reject(v, "unsupported location initializer")
		return nil
	}
	switch n := v.(type) {
	case *ir.Name:
		if n.IsClosureVar() && scalar(n.Type()) {
			return n.Canonical()
		}
		if ir.IsBlank(n) || ((n.Class == ir.PAUTO || n.Class == ir.PPARAM || n.Class == ir.PPARAMOUT) && plain(n.Type())) {
			return n
		}
	case *ir.StarExpr:
		return c.owner(n.X)
	case *ir.SelectorExpr:
		switch n.Op() {
		case ir.ODOT:
			return c.place(n.X)
		case ir.ODOTPTR:
			return c.owner(n.X)
		}
	case *ir.IndexExpr:
		c.value(n.Index)
		if n.X.Type().IsArray() {
			return c.place(n.X)
		}
		if view(n.X.Type()) {
			return c.borrow(n.X)
		}
	}
	reject(v, "unsupported storage location "+v.Op().String())
	return nil
}

func (c *checker) call(n *ir.CallExpr) {
	if n.Op() != ir.OCALLFUNC {
		reject(n, "calls must target a checked function directly")
		return
	}
	seen := make(map[*ir.Name]bool)
	var fn *ir.Func
	switch f := n.Fun.(type) {
	case *ir.ClosureExpr:
		fn = f.Func
		for _, captured := range fn.ClosureVars {
			root := captured.Outer
			if pointer(root.Type()) || view(root.Type()) {
				c.owner(root)
			}
			seen[root.Canonical()] = true
		}
	case *ir.Name:
		if f.Class == ir.PFUNC && (c.functions[f.Func] || f.Sym().Pkg.Direct) {
			fn = f.Func
		}
	}
	if fn == nil {
		reject(n, "calls must target a checked function directly")
		return
	}
	if fn.Type().IsVariadic() && !n.IsDDD {
		reject(n, "variadic calls require a checked slice argument")
		return
	}
	for i, a := range n.Args {
		// Unified IR passes a read-only type dictionary in a hidden first
		// argument. Its symbols and formal name cannot be spelled in Go.
		if i == 0 && fn.Type().HasShape() && fn.Type().NumParams() > 0 &&
			fn.Type().Param(0).Sym != nil && fn.Type().Param(0).Sym.Name == typecheck.LocalDictName {
			if addr, ok := a.(*ir.AddrExpr); ok {
				if sym, ok := addr.X.(*ir.Name); ok && sym.Class == ir.PEXTERN &&
					strings.HasPrefix(sym.Sym().Name, objabi.GlobalDictPrefix+".") {
					continue
				}
			}
		}
		if !a.Type().IsPtr() && !view(a.Type()) {
			c.value(a)
			continue
		}
		root := c.borrow(a)
		if root != nil {
			root = root.Canonical()
		}
		if root != nil && seen[root] {
			reject(a, "overlapping exclusive borrows in call")
		}
		seen[root] = true
	}
}

// borrow identifies the unique root used by a call argument. Treat fields and
// subslices of the same root as overlapping, even if their ranges are disjoint.
func (c *checker) borrow(a ir.Node) *ir.Name {
	if len(a.Init()) != 0 {
		reject(a, "unsupported borrow initializer")
		return nil
	}
	switch n := a.(type) {
	case *ir.AddrExpr:
		return c.place(n.X)
	case *ir.SliceExpr:
		if !view(n.Type()) {
			break
		}
		for _, bound := range []ir.Node{n.Low, n.High, n.Max} {
			if bound != nil {
				c.value(bound)
			}
		}
		if n.X.Type().IsArray() {
			return c.place(n.X)
		}
		return c.borrow(n.X)
	case *ir.Name:
		return c.owner(n)
	}
	reject(a, "expected a borrow of live storage")
	return nil
}
