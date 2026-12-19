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

// Partial collection is unsafe. A later argument could change the
// divisor after an earlier guard but before the actual division.
func TestArgumentFaultSites(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("argument.fault", "fault")
	word := types.Types[types.TINT]
	d := ir.NewNameAt(pos, pkg.Lookup("d"), word)
	div := ir.NewBinaryExpr(pos, ir.ODIV, ir.NewInt(pos, 42), d)
	div.SetType(word)
	valid := func() *ir.CallExpr { return auditRuntimeCall("emit", div, d) }
	if sites := faultSites(valid()); len(sites) != 1 || sites[0] != div {
		t.Fatalf("missing division check: %v", sites)
	}
	for _, tc := range []struct {
		name   string
		change func(*ir.CallExpr)
	}{
		{"go or defer", func(c *ir.CallExpr) { c.GoDefer = true }},
		{"nested", func(c *ir.CallExpr) { c.SetType(word) }},
		{"callee", func(c *ir.CallExpr) { c.Fun = d }},
		{"initializer", func(c *ir.CallExpr) { c.SetInit(ir.Nodes{ir.NewAssignStmt(pos, d, ir.NewInt(pos, 0))}) }},
		{"effect before", func(c *ir.CallExpr) { c.Args[0], c.Args[1] = auditRuntimeCall("change", d), div }},
		{"effect after", func(c *ir.CallExpr) { c.Args[1] = auditRuntimeCall("change", d) }},
		{"print effect", func(c *ir.CallExpr) { c.SetOp(ir.OPRINTLN); c.Fun = nil; c.Args[1] = auditRuntimeCall("change", d) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := valid()
			tc.change(c)
			if faultSites(c) != nil || div.Bounded() {
				t.Fatal("invalid operand group acquired a guard")
			}
		})
	}
}

func TestAppendFaultSites(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("append.fault", "fault")
	word := types.Types[types.TINT]
	p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewSlice(word))
	d := ir.NewNameAt(pos, pkg.Lookup("d"), word)
	div := ir.NewBinaryExpr(pos, ir.ODIV, ir.NewInt(pos, 42), d)
	div.SetType(word)
	grow := func() *ir.CallExpr {
		c := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{p, div, d})
		c.SetType(p.Type())
		return c
	}
	store := func(c *ir.CallExpr) ir.Node { return ir.NewAssignStmt(pos, p, c) }
	if sites := faultSites(store(grow())); len(sites) != 1 || sites[0] != div {
		t.Fatalf("missing division check: %v", sites)
	}
	for _, tc := range []struct {
		name   string
		change func(*ir.CallExpr)
	}{
		{"invalid spread", func(c *ir.CallExpr) { c.IsDDD = true }},
		{"different base", func(c *ir.CallExpr) { c.Args[0] = ir.NewNameAt(pos, pkg.Lookup("q"), p.Type()) }},
		{"initializer", func(c *ir.CallExpr) { c.SetInit(ir.Nodes{ir.NewAssignStmt(pos, d, ir.NewInt(pos, 0))}) }},
		{"later call", func(c *ir.CallExpr) { c.Args[2] = auditRuntimeCall("change", d) }},
		{"nested append", func(c *ir.CallExpr) { c.Args[2] = ir.NewUnaryExpr(pos, ir.OLEN, grow()) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := grow()
			tc.change(c)
			if faultSites(store(c)) != nil || div.Bounded() {
				t.Fatal("invalid append acquired a guard")
			}
		})
	}
}
