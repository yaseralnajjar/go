// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestPacketViewProof(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	typecheck.Target = &ir.Package{}
	pos := src.NoXPos
	pkg := types.NewPkg("packet.proof", "proof")
	elem := types.Types[types.TUINT8]
	view := types.NewSlice(elem)
	results := []*types.Field{types.NewField(pos, nil, view)}
	fn := ir.NewFunc(pos, pos, pkg.Lookup("New"), types.NewSignature(nil, nil, results))
	array := types.NewArray(elem, 8)
	a, b := types.NewField(pos, pkg.Lookup("a"), array), types.NewField(pos, pkg.Lookup("b"), array)
	ptr := types.NewPtr(types.NewStruct([]*types.Field{a, b}))
	p, q := ir.NewNameAt(pos, pkg.Lookup("p"), ptr), ir.NewNameAt(pos, pkg.Lookup("q"), ptr)
	v := packetView{owner: p, layout: &packetLayout{fn, ptr, b, 3}}
	for _, name := range []string{"valid", "owner", "field", "element", "offset", "limit", "length", "capacity", "ordinal", "overflow", "missing", "width", "initializer"} {
		t.Run(name, func(t *testing.T) {
			fact := ir.OwnershipSummary{Result: fixedSliceResult, SliceField: 2, SliceLen: 3, SliceCap: 8, ElemBytes: 1}
			sel := ir.NewSelectorExpr(pos, ir.ODOTPTR, p, b.Sym)
			sel.Selection = b
			sel.SetType(array)
			sel.SetTypecheck(1)
			s := ir.NewSliceExpr(pos, ir.OSLICEARR, ir.NewAddrExpr(pos, sel), nil, ir.NewInt(pos, 3), nil)
			s.SetType(view)
			switch name {
			case "owner":
				sel.X = q
			case "field":
				sel.Selection = a
			case "element":
				s.SetType(types.NewSlice(types.Types[types.TINT8]))
			case "offset":
				s.Low = ir.NewInt(pos, 1)
			case "limit":
				s.Max = ir.NewInt(pos, 4)
			case "length":
				fact.SliceLen = 2
			case "capacity":
				fact.SliceCap = 7
			case "ordinal":
				fact.SliceField = 1
			case "overflow":
				fact.SliceField = ^uint64(0)
			case "missing":
				fact.Result = 0
			case "width":
				fact.ElemBytes = 2
			case "initializer":
				s.SetInit(ir.Nodes{ir.NewAssignStmt(pos, p, q)})
			}
			saveSummary(typecheck.Target, fn, fact)
			if got := v.valid(s); got != (name == "valid") {
				t.Fatalf("accepted=%v", got)
			}
		})
	}
}

// FuzzPacketLoan compares both graph walks with an independent
// reachability matrix. Index zero binds a fresh view on each visit.
// A conflicting access must not reach a use of that generation.
func FuzzPacketLoan(f *testing.F) {
	initReleaseTestTypes()
	elem := types.Types[types.TUINT8]
	field := types.NewField(src.NoXPos, nil, types.NewArray(elem, 8))
	row := types.NewStruct([]*types.Field{types.NewField(src.NoXPos, nil, types.Types[types.TINT64]), field})
	types.CalcSize(row)
	ptr := types.NewPtr(row)
	slice := types.NewSlice(elem)
	f.Add([]byte{0, 2, 1, 8})
	f.Add([]byte{2, 8, 0, 2})
	f.Add([]byte{2, 5, 0, 2})
	f.Add([]byte{0, 10, 1, 1})
	f.Fuzz(func(t *testing.T, b []byte) {
		n := min(len(b)/2, 32)
		if n == 0 {
			return
		}
		x, p := new(ir.Name), new(ir.Name)
		x.SetType(slice)
		p.SetType(ptr)
		v := packetView{owner: p, layout: &packetLayout{ptr: ptr, array: field, length: int64(b[0] % 9)}}
		decl := new(ir.AssignStmt)
		plan := joinedLoan{decl: decl, packet: &v, sources: map[*ir.AssignStmt]loan{decl: v.loan()}}
		g := newForwardGraph()
		g.uses[x], g.uses[p] = nil, nil
		points := make([]flowPoint, n+1)
		g.forward.stmt[&points[0]] = decl
		g.edge(&points[0], &points[1])
		var reads, writes, shared, exclusive uint32
		var reaches [32]uint32
		for i := range n {
			at := &points[i+1]
			bit := uint32(1) << i
			reaches[i] = bit
			if i+1 < n {
				g.edge(at, &points[i+2])
				reaches[i] |= bit << 1
			}
			// An edge through the declaration ends this generation.
			dest := int(b[2*i]) % (n + 1)
			g.edge(at, &points[dest])
			if dest > 0 {
				reaches[i] |= 1 << (dest - 1)
			}
			bits := b[2*i+1]
			if bits&3 != 0 {
				read := bits&3 == 1
				g.access(at, flowAccess{loan: whole(x), read: read})
				if read {
					reads |= bit
				} else {
					writes |= bit
				}
			}
			access := flowAccess{loan: whole(p)}
			switch bits >> 2 & 7 {
			case 0:
				continue
			case 1: // read through the record
				access.read = true
				shared |= bit
			case 2: // whole record transfer
				exclusive |= bit
			case 3: // write another field
				access.hi = 8
			default: // write the last byte, even beyond the original length
				access.lo, access.hi = 15, 16
				exclusive |= bit
			}
			g.access(at, access)
		}
		for k := range n {
			for i := range n {
				if reaches[i]&(1<<k) != 0 {
					reaches[i] |= reaches[k]
				}
			}
		}
		want := true
		for i := range n {
			if exclusive&(1<<i) != 0 && reaches[i]&(reads|writes) != 0 || shared&(1<<i) != 0 && reaches[i]&writes != 0 {
				want = false
			}
		}
		forward := plan.safe(g.forward, &points[0], x)
		backward := plan.verify(g, &points[0], x, v.loan())
		if forward != want || backward != want {
			t.Fatalf("graph %x: forward %t, backward %t, want %t", b[:2*n], forward, backward, want)
		}
	})
}
