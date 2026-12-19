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

func TestNullableSlotUses(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("nullable.uses", "uses")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), types.NewSignature(nil, nil, nil))
	p := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
	p.Class, p.Curfn = ir.PAUTO, fn
	pending := map[*ir.Name]bool{p: true}
	load := ir.NewStarExpr(pos, p)
	load.SetType(word)
	load.SetTypecheck(1)
	read := ir.NewCallExpr(pos, ir.OPRINTLN, nil, ir.Nodes{load})
	fn.Body = ir.Nodes{read}
	if !nullableSlots(fn, pending).Has(p) {
		t.Fatal("scalar read lost")
	}
	keep := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	keep.KeepAlive = []*ir.Name{p}
	for _, tc := range []struct {
		name string
		use  ir.Node
	}{
		{"transfer", ir.NewReturnStmt(pos, ir.Nodes{p})},
		{"argument", ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{p})},
		{"alias", ir.NewAddrExpr(pos, load)},
		{"keepalive", keep},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, body := range []ir.Nodes{{tc.use, read}, {read, tc.use}} {
				fn.Body = body
				if nullableSlots(fn, pending).Has(p) {
					t.Fatal("unproven slot retained")
				}
			}
		})
	}
}

// The bits in a mask are the eight possible initial states of three
// independent pointers. A fact inferred on an edge must hold in every
// state reaching that edge, even through negations and nested disjunctions.
func FuzzNullableEdges(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("nullable.edges", "edges")
	ptr := types.NewPtr(types.Types[types.TINT])
	var c checker
	var names []*ir.Name
	masks := make(map[*ir.Name]byte)
	for j, mask := range []byte{0xaa, 0xcc, 0xf0} {
		x := ir.NewNameAt(pos, pkg.Lookup("pqr"[j:j+1]), ptr)
		x.Class = ir.PAUTO
		c.nullable.Add(x)
		names = append(names, x)
		masks[x] = mask
	}
	f.Add([]byte{0})
	f.Add([]byte{1, 2, 4, 8, 16})
	f.Add([]byte{15, 7, 3, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 32 {
			return
		}
		var cond ir.Node
		var mask byte
		for _, b := range data {
			p := names[b%3]
			op, bits := ir.ONE, masks[p]
			if b&4 != 0 {
				op, bits = ir.OEQ, ^bits
			}
			term := ir.NewBinaryExpr(pos, op, p, ir.NewNilExpr(pos, ptr))
			if cond == nil {
				cond, mask = term, bits
			} else if b&8 != 0 {
				cond, mask = ir.NewLogicalExpr(pos, ir.OOROR, cond, term), mask|bits
			} else {
				cond, mask = ir.NewLogicalExpr(pos, ir.OANDAND, cond, term), mask&bits
			}
			if b&16 != 0 {
				cond, mask = ir.NewUnaryExpr(pos, ir.ONOT, cond), ^mask
			}
		}
		g := newForwardGraph()
		yes, no := new(flowPoint), new(flowPoint)
		entry := g.condition(new(flowPoint), cond, yes, no)
		for _, truth := range []bool{true, false} {
			dest, states := yes, mask
			if !truth {
				dest, states = no, ^mask
			}
			for _, p := range names {
				if g.forward.provesPresent(entry, dest, p) && states&^masks[p] != 0 {
					t.Fatalf("graph for %v on %v edge: %v can be nil", data, truth, p)
				}
			}
			c.presentOn(cond, truth, func(p *ir.Name) {
				if states&^masks[p] != 0 {
					t.Fatalf("expression %v on %v edge: %v can be nil", data, truth, p)
				}
			})
		}
	})
}
