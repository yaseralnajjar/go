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
	typecheck.Target = ir.NewPackage(true)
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
		forward := plan.safe(g.forward, &points[0], x, nil)
		backward := plan.verify(g, &points[0], x, v.loan(), nil)
		if forward != want || backward != want {
			t.Fatalf("graph %x: forward %t, backward %t, want %t", b[:2*n], forward, backward, want)
		}
	})
}

// Compare layout propagation with transitive closure. Distinguish two
// initial lengths with the same allocation size, so checking just the
// pointer type would miss a conflict at a join.
func FuzzPacketRoutes(f *testing.F) {
	initReleaseTestTypes()
	ptr := types.NewPtr(types.NewArray(types.Types[types.TUINT8], 8))
	short, long := &packetLayout{ptr: ptr, length: 1}, &packetLayout{ptr: ptr, length: 8}
	f.Add([]byte{0x41, 2, 3, 0})
	f.Add([]byte{0x42, 0x82, 0x23, 3})
	f.Add([]byte{0, 1})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data), 32)
		var names [32]ir.Name
		var reach [32]uint32
		var seeds [2]uint32
		next := make(map[*ir.Name][]*ir.Name)
		layouts := make(map[*ir.Name]*packetLayout)
		var work []*ir.Name
		for i, b := range data[:n] {
			x := &names[i]
			j := int(b&31) % n
			reach[i] = 1<<i | 1<<j
			next[x] = append(next[x], &names[j])
			if b&32 != 0 && i+1 < n {
				next[x] = append(next[x], &names[i+1])
				reach[i] |= 1 << (i + 1)
			}
			if b&0xc0 != 0 {
				kind := b >> 7
				seeds[kind] |= 1 << i
				layouts[x] = [2]*packetLayout{short, long}[kind]
				work = append(work, x)
			}
		}
		for k := range n {
			for i := range n {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		var from [2]uint32
		for kind, mask := range seeds {
			for i := range n {
				if mask&(1<<i) != 0 {
					from[kind] |= reach[i]
				}
			}
		}
		propagatePackets(next, layouts, work)
		conflict := false
		for i := range n {
			x := &names[i]
			got := layouts[x]
			a, b := from[0]&(1<<i) != 0, from[1]&(1<<i) != 0
			if got == nil && (a || b) || got == short && !a || got == long && !b {
				t.Fatalf("graph %x: invalid layout for channel %d", data[:n], i)
			}
			for _, dst := range next[x] {
				if got != nil && !got.matches(layouts[dst]) {
					conflict = true
				}
			}
		}
		if conflict != (from[0]&from[1] != 0) {
			t.Fatalf("graph %x: conflict %t, reachable %x", data[:n], conflict, from)
		}

		// The fixed representation is valid only if every channel in
		// the undirected component has the same known dimensions.
		component := reach
		var variable ir.NameSet
		var dynamic uint32
		for i, b := range data[:n] {
			if b&0xc0 == 0xc0 {
				variable.Add(&names[i])
				dynamic |= 1 << i
			}
			for j := range n {
				if reach[i]&(1<<j) != 0 {
					component[j] |= 1 << i
				}
			}
		}
		for k := range n {
			for i := range n {
				if component[i]&(1<<k) != 0 {
					component[i] |= component[k]
				}
			}
		}
		filterSliceLayouts(next, layouts, variable)
		for i, mask := range component[:n] {
			var want *packetLayout
			if mask&dynamic == 0 {
				switch {
				case mask&^from[0] == 0 && mask&from[1] == 0:
					want = short
				case mask&^from[1] == 0 && mask&from[0] == 0:
					want = long
				}
			}
			if layouts[&names[i]] != want {
				t.Fatalf("graph %x: wrong representation for channel %d in component %x", data[:n], i, mask)
			}
		}
	})
}

// A backedge to a fresh receive cannot extend the previous offer.
// A retry inside that iteration, or a use on the losing arm, can.
func TestOfferLifetimes(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("packet.select", "packet")
	buf := types.NewSlice(types.Types[types.TUINT8])
	channel := types.NewChan(buf, types.Cboth)
	for _, tc := range []struct {
		name                             string
		fresh, retry, losing, descriptor bool
	}{
		{"new element", true, false, false, false},
		{"losing arm", true, false, true, true},
		{"retry", true, true, false, true},
		{"outer slot", false, false, false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("forward"), types.NewSignature(nil, nil, nil))
			in := ir.NewNameAt(pos, pkg.Lookup("in"), channel)
			out := ir.NewNameAt(pos, pkg.Lookup("out"), channel)
			x := ir.NewNameAt(pos, pkg.Lookup("x"), buf)
			x.Curfn, x.Class = fn, ir.PAUTO
			var other ir.Nodes
			if tc.losing {
				other = ir.Nodes{ir.NewUnaryExpr(pos, ir.OCLEAR, x)}
			}
			offer := ir.NewSelectStmt(pos, []*ir.CommClause{
				ir.NewCommStmt(pos, ir.NewSendStmt(pos, out, x), nil),
				ir.NewCommStmt(pos, nil, other),
			})
			body := ir.Nodes{offer}
			if tc.retry {
				body = ir.Nodes{ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, body, false)}
			}
			loop := ir.NewRangeStmt(pos, x, nil, in, body, tc.fresh)
			if tc.fresh {
				loop.Def = true
				x.Defn = loop
			}
			fn.Body = ir.Nodes{loop}
			var descriptors ir.NameSet
			retainSelectHeaders(fn, ir.NameSet{x: {}}, map[*ir.Name]*ir.Name{x: out}, &descriptors)
			if got := descriptors.Has(out); got != tc.descriptor {
				t.Fatalf("descriptor = %t, want %t", got, tc.descriptor)
			}
		})
	}
}
