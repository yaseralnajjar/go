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

func TestFixedSliceDropAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("fixed.audit", "audit")
	elem := types.Types[types.TUINT8]
	slice := types.NewSlice(elem)
	f := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	p := ir.NewNameAt(pos, pkg.Lookup("s"), slice)
	p.Class, p.Curfn = ir.PAUTO, f
	define := ir.NewAssignStmt(pos, p, nil)
	p.Defn = define
	q := ir.NewNameAt(pos, pkg.Lookup("t"), slice)
	q.Class, q.Curfn = ir.PAUTO, f
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{
		types.NewField(pos, nil, types.NewPtr(elem)), types.NewField(pos, nil, types.Types[types.TUINTPTR]),
	}, nil))
	drop := func(v *ir.Name, size int64) *ir.CallExpr {
		addr := ir.NewUnaryExpr(pos, ir.OSPTR, v)
		addr.SetType(types.NewPtr(elem))
		return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{addr, ir.NewUintptr(pos, size)})
	}
	ret := ir.NewReturnStmt(pos, nil)
	cond := ir.NewBool(pos, true)
	nested := ir.NewIfStmt(pos, cond, nil, nil)
	nested.SetInit(ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{drop(p, 19)})})
	length := ir.NewUnaryExpr(pos, ir.OLEN, p)
	length.SetType(types.Types[types.TINT])
	read := ir.NewAssignStmt(pos, ir.NewNameAt(pos, pkg.Lookup("n"), length.Type()), length)
	for _, tc := range []struct {
		name     string
		body     ir.Nodes
		wantPass bool
	}{
		{"fallthrough", ir.Nodes{define, drop(p, 19)}, true},
		{"conditional", ir.Nodes{define, ir.NewIfStmt(pos, cond, ir.Nodes{drop(p, 19), ret}, nil), drop(p, 19)}, true},
		{"early", ir.Nodes{drop(p, 19), define}, false},
		{"duplicate", ir.Nodes{define, drop(p, 19), drop(p, 19)}, false},
		{"missing", ir.Nodes{define, ret}, false},
		{"wrongSize", ir.Nodes{define, drop(p, 1)}, false},
		{"wrongAddress", ir.Nodes{define, drop(q, 19)}, false},
		{"switchExit", ir.Nodes{define, ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{ir.NewCaseStmt(pos, nil, ir.Nodes{ret})}), drop(p, 19)}, false},
		{"nestedDefinition", ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{define}), drop(p, 19)}, false},
		{"hiddenDrop", ir.Nodes{define, nested, drop(p, 19)}, false},
		{"readAfterDrop", ir.Nodes{define, drop(p, 19), read, ret}, false},
		{"readBeforeAdoption", ir.Nodes{read, define, drop(p, 19)}, false},
		{"missingOneArm", ir.Nodes{define, ir.NewIfStmt(pos, cond, ir.Nodes{ret}, nil), drop(p, 19)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.Body = tc.body
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {define, 19}}, defined: make(map[*ir.Name]bool)}
			if a.uses(f, nil) {
				a.flow(f.Body, nil, true)
			}
			if (a.problem == "") != tc.wantPass {
				t.Fatalf("unexpected validation result: %q", a.problem)
			}
		})
	}
	factory := ir.NewFunc(pos, pos, pkg.Lookup("factory"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, slice)}))
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, factory.Nname, nil)
	call.SetType(slice)
	define.Y = call
	call.NoInline = true
	if !fixedAcquisition(f, define, p, call) {
		t.Fatal("rejected certified acquisition")
	}
	call.NoInline = false
	if fixedAcquisition(f, define, p, call) {
		t.Fatal("accepted acquisition after NoInline was cleared")
	}
	inline := ir.NewInlinedCallExpr(pos, ir.Nodes{define}, nil)
	for _, node := range []ir.Node{define, inline, drop(p, 19)} {
		var a fixedAudit
		f.Body = ir.Nodes{node}
		if a.uses(f, nil) || a.problem == "" {
			t.Errorf("missed untracked acquisition or release in %v", node.Op())
		}
	}

}

func TestFixedFactoryProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("fixed.proof", "proof")
	word := types.Types[types.TUINT16]
	array := types.NewArray(word, 11)
	slice := types.NewSlice(word)
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	factory := ir.NewFunc(pos, pos, pkg.Lookup("F"), types.NewSignature(nil, nil, []*types.Field{field(slice)}))
	makeResult := func(symbol string, backing *types.Type, bytes int64, high ir.Node) *ir.SliceExpr {
		ptr := types.NewPtr(backing)
		fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(symbol), types.NewSignature(nil, []*types.Field{field(types.Types[types.TUINTPTR])}, []*types.Field{field(ptr)}))
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{ir.NewUintptr(pos, bytes)})
		call.SetType(ptr)
		s := ir.NewSliceExpr(pos, ir.OSLICEARR, call, nil, high, nil)
		s.SetType(slice)
		return s
	}
	for _, tc := range []struct {
		name     string
		result   *ir.SliceExpr
		wantPass bool
	}{
		{"positive", makeResult("ownershipAlloc", array, 22, ir.NewInt(pos, 7)), true},
		{"emptyWithCapacity", makeResult("ownershipAlloc", array, 22, ir.NewInt(pos, 0)), true},
		{"wrongSize", makeResult("ownershipAlloc", array, 2, ir.NewInt(pos, 7)), false},
		{"wrongSymbol", makeResult("makeslice", array, 22, ir.NewInt(pos, 7)), false},
		{"wrongArray", makeResult("ownershipAlloc", types.NewArray(types.Types[types.TINT16], 11), 22, ir.NewInt(pos, 7)), false},
		{"high", makeResult("ownershipAlloc", array, 22, ir.NewInt(pos, 12)), false},
		{"variable", makeResult("ownershipAlloc", array, 22, ir.NewNameAt(pos, pkg.Lookup("n"), types.Types[types.TINT])), false},
	} {
		factory.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{tc.result})}
		fact, ok := fixedFactorySummary(factory)
		if ok != tc.wantPass || ok && (fact.Result != fixedSliceResult || fact.SliceCap != 11 || fact.ElemBytes != 2) {
			t.Errorf("%s: fact=%v, ok=%v", tc.name, fact, ok)
		}
	}

	factory.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{makeResult("ownershipAlloc", array, 22, ir.NewInt(pos, 7))})}
	expected, ok := fixedFactorySummary(factory)
	if !ok {
		t.Fatal("missing original fact")
	}
	for _, tc := range []struct{ length, capacity, width int64 }{{7, 11, 2}, {6, 11, 2}, {7, 12, 2}, {7, 11, 1}} {
		fact := expected
		fact.SliceCap, fact.ElemBytes = uint64(tc.capacity), uint64(tc.width)
		_, ok := verifiedFixedFactory(factory, fact, tc.length)
		if ok != (tc.length == 7 && tc.capacity == 11 && tc.width == 2) {
			t.Errorf("verifiedFixedFactory with %+v returned %t", tc, ok)
		}
	}
}

func TestMixedDropAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("mixed.audit", "audit")
	elem := types.Types[types.TINT64]
	ptr := types.NewPtr(elem)
	field := func(t *types.Type) *types.Field { return types.NewField(pos, nil, t) }
	fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
	owner := func(name string, typ *types.Type) (*ir.Name, *ir.AssignStmt) {
		n := ir.NewNameAt(pos, pkg.Lookup(name), typ)
		n.Class, n.Curfn = ir.PAUTO, fn
		as := ir.NewAssignStmt(pos, n, nil)
		n.Defn = as
		return n, as
	}
	p, birthP := owner("p", ptr)
	s, birthS := owner("s", types.NewSlice(elem))
	q, _ := owner("q", ptr)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil))
	drop := func(n ir.Node, size int64) *ir.CallExpr {
		return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{n, ir.NewUintptr(pos, size)})
	}
	addr := ir.NewUnaryExpr(pos, ir.OSPTR, s)
	addr.SetType(ptr)
	pdrop, sdrop := drop(p, 8), drop(addr, 16)
	ret := ir.NewReturnStmt(pos, nil)
	conv := ir.NewConvExpr(pos, ir.OCONVNOP, ptr, p)
	deref := ir.NewStarExpr(pos, p)
	deref.SetType(elem)
	seen := ir.NewNameAt(pos, pkg.Lookup("read"), elem)
	guard := ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{pdrop}, nil)
	init := ir.NewIfStmt(pos, ir.NewBool(pos, true), nil, nil)
	init.SetInit(ir.Nodes{pdrop})
	for _, tc := range []struct {
		name string
		tail ir.Nodes
		ok   bool
	}{
		{"reverse", ir.Nodes{sdrop, pdrop, ret}, true},
		{"wrongOrder", ir.Nodes{pdrop, sdrop, ret}, false},
		{"wrongPointerSize", ir.Nodes{sdrop, drop(p, 16), ret}, false},
		{"wrongSliceSize", ir.Nodes{drop(addr, 8), pdrop, ret}, false},
		{"otherSlot", ir.Nodes{sdrop, drop(q, 8), ret}, false},
		{"convertedPointer", ir.Nodes{sdrop, drop(conv, 8), ret}, false},
		{"guard", ir.Nodes{sdrop, guard, ret}, false},
		{"initializer", ir.Nodes{init, sdrop, pdrop, ret}, false},
		{"readAfter", ir.Nodes{sdrop, pdrop, ir.NewAssignStmt(pos, seen, deref), ret}, false},
		{"reassign", ir.Nodes{ir.NewAssignStmt(pos, p, q), sdrop, pdrop, ret}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = append(ir.Nodes{birthP, birthS}, tc.tail...)
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {birthP, 8}, s: {birthS, 16}}, defined: make(map[*ir.Name]bool), mixed: true}
			if a.uses(fn, nil) {
				a.flow(fn.Body, nil, true)
			}
			if (a.problem == "") != tc.ok {
				t.Fatalf("unexpected audit outcome: %q", a.problem)
			}
		})
	}
	// Evaluation of an acquisition may read an earlier owner. Its own
	// destination becomes available only after the assignment completes.
	for _, tc := range []struct {
		name string
		def  *ir.AssignStmt
		want bool
	}{
		{"readDuringAcquisition", birthP, false},
		{"readEarlierOwner", birthS, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.def.SetInit(ir.Nodes{ir.NewAssignStmt(pos, seen, deref)})
			defer tc.def.SetInit(nil)
			fn.Body = ir.Nodes{birthP, birthS, sdrop, pdrop, ret}
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {birthP, 8}, s: {birthS, 16}}, defined: make(map[*ir.Name]bool), mixed: true}
			if got := a.uses(fn, nil); got != tc.want {
				t.Fatalf("accepted %t, want %t: %s", got, tc.want, a.problem)
			}
		})
	}

}
