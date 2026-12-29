// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// A field read through an implicit dereference or a call
// cannot be treated as a plain load from a named value.
func TestOrderedFieldRead(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("fieldread.test", "fieldread")
	word := types.Types[types.TINT]
	field := types.NewField(pos, pkg.Lookup("n"), word)
	record := types.NewStruct([]*types.Field{field})
	x := ir.NewNameAt(pos, pkg.Lookup("x"), record)
	p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewPtr(record))
	fn := ir.NewFunc(pos, pos, pkg.Lookup("next"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, record)}))
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	call.SetType(record)
	for _, base := range []ir.Node{x, p, call} {
		op := ir.ODOT
		if base == p {
			op = ir.ODOTPTR
		}
		n := ir.NewSelectorExpr(pos, op, base, field.Sym)
		n.Selection = field
		n.SetType(word)
		var slot ir.Node = n
		var order operandOrder
		if got, want := order.collect(&slot), base == x; got != want {
			t.Fatalf("field on %v, got %v, want %v", base.Op(), got, want)
		}
	}
}

// Model assignments to scalars, a field, a local array and a slice. Track which
// storage each source depends on and whether a check must precede the
// first write or stay at the individual store.
func FuzzParallelStore(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("storeorder.test", "storeorder")
	typ := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, nil))
	a := ir.NewNameAt(pos, pkg.Lookup("a"), types.NewArray(typ, 4))
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(typ))
	a.Class, s.Class = ir.PAUTO, ir.PPARAM
	member := types.NewField(pos, pkg.Lookup("index"), typ)
	record := types.NewStruct([]*types.Field{member})
	call := func() ir.Node {
		c := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		c.SetType(typ)
		return c
	}
	index := func(base, i ir.Node) *ir.IndexExpr {
		n := ir.NewIndexExpr(pos, base, i)
		n.SetType(typ)
		return n
	}
	f.Add([]byte{67, 12})
	f.Add([]byte{67, 4, 12})
	f.Add([]byte{4, 1, 10})
	f.Add([]byte{1, 2, 5, 6, 8, 9})
	f.Add([]byte{10, 13})
	f.Add([]byte{1, 12})
	f.Add([]byte{17, 13, 33, 9, 65, 11})
	f.Add([]byte{145, 13, 33, 9, 65, 11})
	f.Add([]byte{0, 129})
	f.Add([]byte{67, 193})
	f.Add([]byte{81, 193})
	f.Add([]byte{1, 65})
	f.Add([]byte{2, 162, 0, 33})
	f.Add([]byte{145, 161, 3, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 32 {
			return
		}
		i := ir.NewNameAt(pos, pkg.Lookup("i"), typ)
		x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
		i.Class, x.Class = ir.PAUTO, ir.PAUTO
		i.SetAddrtaken(data[0]&128 != 0)
		r := ir.NewNameAt(pos, pkg.Lookup("r"), record)
		r.Class = ir.PAUTO
		r.SetAddrtaken(data[0]&64 != 0)
		field := func() ir.Node {
			n := ir.NewSelectorExpr(pos, ir.ODOT, r, member.Sym)
			n.Selection = member
			n.SetType(typ)
			return n
		}
		div := func() ir.Node {
			n := ir.NewBinaryExpr(pos, ir.ODIV, i, i)
			n.SetType(typ)
			return n
		}
		lhs, rhs := make(ir.Nodes, len(data)), make(ir.Nodes, len(data))
		tuple := len(data) > 1 && data[1]&128 != 0
		var left, right, save []*ir.Node
		at := make([][]*ir.Node, len(data))
		var split, named, scalarWrite, fieldWrite, arrayWrite, memoryWrite bool
		for k, b := range data {
			changed := scalarWrite || i.Addrtaken() && memoryWrite
			// Affected values must survive all stores. Other checks
			// belong to the corresponding individual store.
			expect := func(slot *ir.Node, affected, checked bool) {
				if affected {
					save = append(save, slot)
				} else if checked {
					at[k] = append(at[k], slot)
				}
			}
			var base ir.Node = a
			if b&16 != 0 {
				base = s
			}
			switch b & 3 {
			case 0:
				lhs[k] = i
			case 1:
				dst := index(base, i)
				lhs[k] = dst
				if b&64 != 0 {
					dst.Index = field()
					expect(&dst.Index, fieldWrite || r.Addrtaken() && memoryWrite, true)
				} else {
					if b&32 != 0 {
						dst.Index = div()
					}
					expect(&dst.Index, changed, b&32 != 0)
				}
			case 2:
				dst := index(base, call())
				lhs[k] = dst
				left = append(left, &dst.Index)
			case 3:
				lhs[k] = ir.BlankNode
				if b&64 != 0 && tuple {
					lhs[k] = field()
				} else if b&64 != 0 {
					lhs[k] = x
				}
			}
			switch op := b >> 2 & 3; {
			case tuple:
				// Model noder's result temporaries. Only destination
				// operands can require snapshots in this case.
				rhs[k] = ir.NewNameAt(pos, pkg.LookupNum("r", k), typ)
			case op == 0:
				rhs[k] = i
				expect(&rhs[k], changed, false)
			case op == 1:
				rhs[k] = call()
				right = append(right, &rhs[k])
			case op == 2:
				if b&64 != 0 {
					rhs[k] = index(s, i)
				} else {
					rhs[k] = index(a, i)
				}
				expect(&rhs[k], changed || memoryWrite || b&64 == 0 && arrayWrite, true)
			default:
				rhs[k] = div()
				expect(&rhs[k], changed, true)
			}
			if named && len(at[k]) != 0 {
				split = true
			}
			switch {
			case lhs[k] == x:
				named = true
			case lhs[k] == i:
				named = true
				scalarWrite = true
				if i.Addrtaken() {
					memoryWrite = true
				}
			case lhs[k].Op() == ir.ODOT:
				split = true
				fieldWrite = true
				if r.Addrtaken() {
					memoryWrite = true
				}
			case lhs[k].Op() == ir.OINDEX:
				split = true
				if base == a {
					arrayWrite = true
				} else {
					memoryWrite = true
				}
			}
		}
		if tuple {
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, slices.Clone(rhs), ir.Nodes{call()})
			inner.Def = true
			first := ir.NewConvExpr(pos, ir.OCONVNOP, typ, rhs[0])
			first.SetInit(ir.Nodes{inner})
			rhs[0] = first
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		planner := storePlanner{fn: fn}
		plan, ok := planner.operands(as)
		if ok != split {
			t.Fatalf("planned %v, want %v", ok, split)
		}
		if !ok {
			return
		}
		if plan.tuple != tuple || !slices.Equal(plan.calls, slices.Concat(left, right)) || !slices.Equal(plan.saved, save) {
			t.Fatal("incorrect call or snapshot order")
		}
		if !slices.EqualFunc(plan.at, at, slices.Equal[[]*ir.Node]) {
			t.Fatal("check crossed a store")
		}
	})
}

// Each byte transfers a distinct entry allocation to a possibly
// repeated destination. Its high bit inserts a possible failure after
// that store. Interpret the resulting groups, tracking allocation IDs
// independently of the names chosen to hold them.
func FuzzTransferGroups(f *testing.F) {
	initReleaseTestTypes()
	old := types.LocalPkg
	defer func() { types.LocalPkg = old }()
	pkg := types.NewPkg("transfer.test", "transfer")
	types.LocalPkg = pkg
	pos := src.NoXPos
	ptr := types.NewPtr(types.Types[types.TINT])
	sig := types.NewSignature(nil, nil, nil)
	f.Add([]byte{129, 0})
	f.Add([]byte{2, 131, 1, 0})
	f.Add([]byte{129, 130, 0})
	f.Add([]byte{130, 130, 2})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 32 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), sig)
		fn.Dcl = make([]*ir.Name, 0, len(data))
		state := make(map[*ir.Name]int)
		for i := range data {
			x := fn.NewLocal(pos, pkg.LookupNum("x", i), ptr)
			state[x] = i
		}
		s := storePlanner{fn: fn, slots: new(ownerSlotPlan)}
		first := make(map[*ir.Name]*ir.AssignListStmt)
		var groups []*ir.AssignListStmt
		var group *ir.AssignListStmt
		for i, b := range data {
			if group == nil {
				group = ir.NewAssignListStmt(pos, ir.OAS2, nil, nil)
			}
			group.Lhs.Append(fn.Dcl[int(b&127)%len(data)])
			group.Rhs.Append(fn.Dcl[i])
			if b&128 != 0 || i == len(data)-1 {
				s.transferGroup(first, group)
				groups = append(groups, group)
				group = nil
			}
		}
		next := 0
		for _, as := range groups {
			values := make([]int, len(as.Rhs))
			for i, v := range as.Rhs {
				src := v.(*ir.Name)
				id, ok := state[src]
				if !ok {
					t.Fatalf("read of an empty slot at transfer %d", next)
				}
				values[i] = id
				delete(state, src)
			}
			declared := 0
			for i, dst := range as.Lhs {
				x := dst.(*ir.Name)
				if s.slots.pending.Has(x) {
					if x.Defn != as || !as.Def || as.Init()[declared].(*ir.Decl).X != x || x.Curfn != fn {
						t.Fatal("invalid temporary declaration")
					}
					declared++
				} else {
					if values[i] != next || x != fn.Dcl[int(data[next]&127)%len(data)] {
						t.Fatalf("transfer %d carried allocation %d", next, values[i])
					}
					next++
				}
				state[x] = values[i]
			}
			if declared != len(as.Init()) {
				t.Fatal("unmatched temporary")
			}
			var live uint64
			for x, id := range state {
				if live&(1<<id) != 0 || s.slots.pending.Has(x) && id < next {
					t.Fatalf("duplicate or stale allocation %d at exit %d", id, next)
				}
				live |= 1 << id
			}
			for i := next; i < len(data); i++ {
				if live&(1<<i) == 0 {
					t.Fatalf("lost allocation %d before transfer %d", i, next)
				}
			}
		}
		if next != len(data) {
			t.Fatalf("completed %d transfers, want %d", next, len(data))
		}
	})
}

func TestStorePlanDeclarations(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("storedecl.test", "storedecl")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, nil))
	fn.Dcl = make([]*ir.Name, 0)
	s := storePlanner{fn: fn}
	for _, test := range []string{"valid", "missing", "extra", "reversed", "executable", "foreign", "duplicate", "assignment"} {
		t.Run(test, func(t *testing.T) {
			x := fn.NewLocal(pos, pkg.Lookup("x"), types.Types[types.TINT])
			y := fn.NewLocal(pos, pkg.Lookup("y"), x.Type())
			z := fn.NewLocal(pos, pkg.Lookup("z"), x.Type())
			as := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y, z}, ir.Nodes{x, x, x})
			as.Def, y.Defn, z.Defn = true, as, as
			dy, dz := ir.NewDecl(pos, ir.ODCL, y), ir.NewDecl(pos, ir.ODCL, z)
			as.SetInit(ir.Nodes{dy, dz})
			switch test {
			case "missing":
				as.SetInit(ir.Nodes{dy})
			case "extra":
				as.PtrInit().Append(dz)
			case "reversed":
				as.SetInit(ir.Nodes{dz, dy})
			case "executable":
				as.Init()[1] = ir.NewAssignStmt(pos, x, x)
			case "foreign":
				z.Curfn = nil
			case "duplicate":
				as.Lhs[2], as.Init()[1] = y, dy
			case "assignment":
				as.Def = false
			}
			plan, ok := s.newPlan(as)
			if ok != (test == "valid") || x.Defn != nil || y.Defn != as || z.Defn != as {
				t.Fatalf("plan accepted %v, definitions %v %v %v", ok, x.Defn == nil, y.Defn == as, z.Defn == as)
			}
			if ok && (len(plan.decls) != 2 || plan.decls[y] != dy || plan.decls[z] != dz) {
				t.Fatal("lost declaration")
			}
		})
	}
}
