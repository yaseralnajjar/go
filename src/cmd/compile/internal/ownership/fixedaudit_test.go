// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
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
	str := types.Types[types.TSTRING]
	x := ir.NewNameAt(pos, pkg.Lookup("text"), str)
	x.Class, x.Curfn = ir.PAUTO, f
	snapshot := ir.NewAssignStmt(pos, x, nil)
	release := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFreeString"),
		types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, str)}, nil))
	freeText := func() ir.Node { return ir.NewCallExpr(pos, ir.OCALLFUNC, release.Nname, ir.Nodes{x}) }
	clearSlice := ir.NewUnaryExpr(pos, ir.OCLEAR, p)
	fall := ir.NewBranchStmt(pos, ir.OFALL, nil)
	cases := func(first, second ir.Nodes) ir.Nodes {
		return ir.Nodes{ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{
			ir.NewCaseStmt(pos, ir.Nodes{cond}, first),
			ir.NewCaseStmt(pos, nil, second),
		})}
	}
	for _, tc := range []struct {
		name     string
		body     ir.Nodes
		wantPass bool
	}{
		{"clearLive", ir.Nodes{define, clearSlice, drop(p, 19)}, true},
		{"clearReleased", ir.Nodes{define, drop(p, 19), clearSlice}, false},
		{"nestedString", ir.Nodes{define, snapshot, freeText(), read, drop(p, 19)}, true},
		{"nestedSlice", ir.Nodes{snapshot, define, drop(p, 19), freeText()}, true},
		{"wrongStringOrder", ir.Nodes{define, snapshot, drop(p, 19), freeText()}, false},
		{"wrongSliceOrder", ir.Nodes{snapshot, define, freeText(), drop(p, 19)}, false},
		{"extraStringDrop", ir.Nodes{snapshot, freeText(), define, drop(p, 19), freeText()}, false},
		{"fallthrough", ir.Nodes{define, drop(p, 19)}, true},
		{"conditional", ir.Nodes{define, ir.NewIfStmt(pos, cond, ir.Nodes{drop(p, 19), ret}, nil), drop(p, 19)}, true},
		{"early", ir.Nodes{drop(p, 19), define}, false},
		{"duplicate", ir.Nodes{define, drop(p, 19), drop(p, 19)}, false},
		{"missing", ir.Nodes{define, ret}, false},
		{"wrongSize", ir.Nodes{define, drop(p, 1)}, false},
		{"wrongAddress", ir.Nodes{define, drop(q, 19)}, false},
		{"switchExit", ir.Nodes{define, ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{ir.NewCaseStmt(pos, nil, ir.Nodes{ret})}), drop(p, 19)}, false},
		{"nestedValid", ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{define, drop(p, 19)})}, true},
		{"siblingLeak", ir.Nodes{ir.NewIfStmt(pos, cond, ir.Nodes{define, drop(p, 19)}, ir.Nodes{read})}, false},
		{"afterInnerScope", ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{define, drop(p, 19)}), read}, false},
		{"caseBreak", ir.Nodes{ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{ir.NewCaseStmt(pos, nil, ir.Nodes{define, drop(p, 19), ir.NewBranchStmt(pos, ir.OBREAK, nil)})})}, true},
		{"fallthroughDrop", cases(ir.Nodes{define, drop(p, 19), fall}, nil), true},
		{"fallthroughMissing", cases(ir.Nodes{define, fall}, nil), false},
		{"fallthroughLate", cases(ir.Nodes{define, fall}, ir.Nodes{drop(p, 19)}), false},
		{"fallthroughDuplicate", cases(ir.Nodes{define, drop(p, 19), drop(p, 19), fall}, nil), false},
		{"fallthroughLast", cases(nil, ir.Nodes{define, drop(p, 19), fall}), false},
		{"fallthroughMiddle", cases(ir.Nodes{define, fall, drop(p, 19)}, nil), false},
		{"caseMissingDrop", ir.Nodes{ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{ir.NewCaseStmt(pos, nil, ir.Nodes{define, ir.NewBranchStmt(pos, ir.OBREAK, nil)})})}, false},
		{"nestedDefinition", ir.Nodes{ir.NewBlockStmt(pos, ir.Nodes{define}), drop(p, 19)}, false},
		{"hiddenDrop", ir.Nodes{define, nested, drop(p, 19)}, false},
		{"readAfterDrop", ir.Nodes{define, drop(p, 19), read, ret}, false},
		{"readBeforeAdoption", ir.Nodes{read, define, drop(p, 19)}, false},
		{"missingOneArm", ir.Nodes{define, ir.NewIfStmt(pos, cond, ir.Nodes{ret}, nil), drop(p, 19)}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f.Body = tc.body
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {def: define, bytes: 19}}, defined: make(map[*ir.Name]bool)}
			a.containers = map[ir.Node]*ir.Name{snapshot: x}
			if a.uses(f, nil) {
				a.flow(f.Body, nil, true)
			}
			if (a.problem == "") != tc.wantPass {
				t.Fatalf("unexpected validation result: %q", a.problem)
			}
		})
	}
	// Replacing a record field may retire the oldest of two live
	// buffers. A matching registration cannot excuse a late use,
	// incorrect storage size, hidden drop or changed control flow.
	second := ir.NewAssignStmt(pos, q, nil)
	q.Defn = second
	early := drop(p, 19)
	badSize := drop(p, 18)
	late := ir.NewReturnStmt(pos, nil)
	late.SetInit(ir.Nodes{read})
	for _, tc := range []struct {
		name     string
		body     ir.Nodes
		marker   ir.Node
		wantPass bool
	}{
		{"displaceFirst", ir.Nodes{define, second, early, drop(q, 19)}, early, true},
		{"displaceLast", ir.Nodes{second, define, early, drop(q, 19)}, early, true},
		{"earlyRead", ir.Nodes{define, early, read}, early, false},
		{"hiddenRead", ir.Nodes{define, early, late}, early, false},
		{"duplicate", ir.Nodes{define, early, drop(p, 19)}, early, false},
		{"wrongSize", ir.Nodes{define, badSize}, badSize, false},
		{"wrongOwner", ir.Nodes{define, second, early, drop(q, 19)}, early, false},
		{"missingMarker", ir.Nodes{define, drop(p, 19)}, early, false},
		{"outerOwner", ir.Nodes{define, ir.NewIfStmt(pos, cond, ir.Nodes{early}, nil), drop(p, 19)}, early, false},
		{"beforeBirth", ir.Nodes{early, define}, early, false},
		{"droppedSibling", ir.Nodes{define, second, early}, early, false},
		{"afterExit", ir.Nodes{define, drop(p, 19), ret, early}, early, false},
	} {
		t.Run("early/"+tc.name, func(t *testing.T) {
			f.Body = tc.body
			owner := p
			if tc.name == "wrongOwner" {
				owner = q
			}
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {def: define, bytes: 19}, q: {def: second, bytes: 19}}, defined: make(map[*ir.Name]bool), early: map[ir.Node]*ir.Name{tc.marker: owner}}
			a.verifyLifetimes(f)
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
	changed := expected
	changed.SliceLen++
	if _, ok := verifiedFixedFactory(factory, changed, 7); ok {
		t.Fatal("changed length accepted with unchanged capacity")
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
	t.Run("recheck before sharing", func(t *testing.T) {
		host := ir.NewFunc(pos, pos, pkg.Lookup("scalar"), types.NewSignature(nil, nil, []*types.Field{field(elem)}))
		result := ir.NewNameAt(pos, pkg.Lookup("result"), elem)
		result.SetAutoTemp(true)
		end := ir.NewReturnStmt(pos, ir.Nodes{result})
		first := ir.NewBlockStmt(pos, ir.Nodes{sdrop, pdrop, end})
		for _, tc := range []struct {
			name  string
			tail  ir.Nodes
			valid bool
		}{
			{"unchanged", ir.Nodes{drop(addr, 16), drop(p, 8), end}, true},
			{"reordered", ir.Nodes{pdrop, sdrop, end}, false},
			{"wrong owner", ir.Nodes{sdrop, drop(q, 8), end}, false},
			{"wrong size", ir.Nodes{drop(addr, 8), pdrop, end}, false},
			{"removed", ir.Nodes{pdrop, end}, false},
			{"missing result", ir.Nodes{sdrop, pdrop, ret}, false},
			{"unstaged", ir.Nodes{sdrop, pdrop, ir.NewReturnStmt(pos, ir.Nodes{deref})}, false},
		} {
			t.Run(tc.name, func(t *testing.T) {
				second := ir.NewBlockStmt(pos, tc.tail)
				host.Body = ir.Nodes{first, second}
				releases := []ir.OwnershipRelease{{Owner: p, Bytes: 8}, {Owner: s, Bytes: 16}}
				plan := []ir.OwnershipEpilogue{{Block: first, Result: result, Releases: releases}, {Block: second, Result: result, Releases: releases}}
				if validEpilogue(host, plan) != tc.valid {
					t.Fatalf("expected valid=%v", tc.valid)
				}
				if !tc.valid {
					return
				}
				replacement := ir.NewNameAt(pos, pkg.Lookup("different"), elem)
				replacement.SetAutoTemp(true)
				plan[1].Result = replacement
				if validEpilogue(host, plan) {
					t.Fatal("accepted a different staged result")
				}
				plan[1].Result = result
				plan[1].Block = first
				if validEpilogue(host, plan) {
					t.Fatal("rewrote one block twice")
				}
				plan[1].Block = second
				host.Body = ir.Nodes{first, first, second}
				if validEpilogue(host, plan) {
					t.Fatal("accepted two edges with the same exit block")
				}
				host.Body = ir.Nodes{first}
				if validEpilogue(host, plan) {
					t.Fatal("accepted detached exit")
				}
				host.Body = ir.Nodes{first, second}
				second.List = ir.Nodes{drop(p, 8), drop(p, 8), end}
				plan[1].Releases = []ir.OwnershipRelease{{Owner: p, Bytes: 8}, {Owner: p, Bytes: 8}}
				if validEpilogue(host, plan) {
					t.Fatal("accepted repeated release of the same owner")
				}
			})
		}
	})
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
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {def: birthP, bytes: 8}, s: {def: birthS, bytes: 16}}, defined: make(map[*ir.Name]bool)}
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
			a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {def: birthP, bytes: 8}, s: {def: birthS, bytes: 16}}, defined: make(map[*ir.Name]bool)}
			if got := a.uses(fn, nil); got != tc.want {
				t.Fatalf("accepted %t, want %t: %s", got, tc.want, a.problem)
			}
		})
	}

}

// Exercise the complete pass with the source claims and post-escape body
// deliberately out of sync. Equal sizes make address identity essential.
func TestFrameReconstruction(t *testing.T) {
	initReleaseTestTypes()
	oldTarget, oldPkg := typecheck.Target, types.LocalPkg
	defer func() { typecheck.Target, types.LocalPkg = oldTarget, oldPkg }()
	types.LocalPkg = types.NewPkg("audit.frames", "frames")
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	ptr := types.NewPtr(word)
	slice := types.NewSlice(word)
	field := func(typ *types.Type) *types.Field { return types.NewField(pos, nil, typ) }

	for _, tc := range []struct{ name, want string }{
		{"fallible", ""},
		{"missingGuard", "missing pointer acquisition guard"},
		{"missingRollback", "incorrect release count"},
		{"duplicateRollback", "incorrect release count"},
		{"swappedRollback", "incorrect release address"},
		{"valid", ""},
		{"missingSummary", "invalid fresh pointer acquisition"},
		{"returnedFormal", "invalid fresh pointer acquisition"},
		{"zeroSize", "invalid fresh pointer acquisition"},
		{"inline", "invalid allocation binding"},
		{"addressTaken", "invalid allocation binding"},
		{"rotate", ""},
		{"rotateBefore", "invalid frame rotation"},
		{"rotateAfter", "allocation released before exit"},
		{"rotateDuplicate", "invalid frame rotation"},
		{"rotateRepeat", "invalid frame rotation"},
		{"rotateInit", "invalid frame rotation"},
		{"rotateExtraStore", "invalid fresh pointer acquisition"},
		{"rotateAlias", "invalid fresh pointer acquisition"},
		{"reassigned", "invalid fresh pointer acquisition"},
		{"unclaimed", "unverified allocation definition"},
		{"changedSize", "incorrect release address"},
		{"doubleRelease", "incorrect release address"},
		{"swapped", "incorrect release address"},
		{"missingBinding", "acquisition was removed"},
		{"missingFunction", "consumer disappeared"},
		{"wrongBinding", "invalid allocation binding"},
		{"changedLength", "invalid allocation binding"},
		{"changedField", "invalid allocation binding"},
		{"changedCallee", "invalid allocation binding"},
		{"hiddenRelease", "release outside"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("host"), types.NewSignature(nil, nil, nil))
			pkg := ir.NewPackage(true)
			pkg.Funcs = []*ir.Func{fn}
			typecheck.Target = pkg
			acquire := func(name string, typ *types.Type, fact ir.OwnershipSummary) (*ir.Name, *ir.CallExpr) {
				f := ir.NewFunc(pos, pos, types.LocalPkg.Lookup("new"+name), types.NewSignature(nil, nil, []*types.Field{field(typ)}))
				saveSummary(pkg, f, fact)
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, f.Nname, nil)
				call.SetType(typ)
				p := ir.NewNameAt(pos, types.LocalPkg.Lookup(name), typ)
				p.Class, p.Curfn = ir.PAUTO, fn
				as := ir.NewAssignStmt(pos, p, call)
				p.Defn = as
				fn.Body = append(fn.Body, as)
				recordFrameCall(fn, p, call, nil)
				return p, call
			}
			pType := ptr
			if tc.name == "zeroSize" {
				pType = types.NewPtr(types.NewStruct(nil))
			}
			p, call := acquire("p", pType, ir.OwnershipSummary{Result: freshResult})
			s, sliceCall := acquire("s", slice, ir.OwnershipSummary{Result: fixedSliceResult, SliceCap: 1, ElemBytes: 8})
			q, next := acquire("q", ptr, ir.OwnershipSummary{Result: freshResult})
			factory := call.Fun.(*ir.Name).Func
			free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{field(ptr), field(types.Types[types.TUINTPTR])}, nil))
			drop := func(v ir.Node) *ir.CallExpr {
				return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{v, ir.NewUintptr(pos, 8)})
			}
			addr := ir.NewUnaryExpr(pos, ir.OSPTR, s)
			addr.SetType(ptr)
			first, last := drop(q), drop(p)
			switch tc.name {
			case "fallible", "missingGuard", "missingRollback", "duplicateRollback", "swappedRollback":
				saveSummary(pkg, directTarget(next), ir.OwnershipSummary{Result: freshResult, Unwinds: true})
				if tc.name == "missingGuard" {
					break
				}
				exit := ir.Nodes{drop(addr), drop(p)}
				switch tc.name {
				case "missingRollback":
					exit = exit[1:]
				case "duplicateRollback":
					exit = append(ir.Nodes{drop(addr)}, exit...)
				case "swappedRollback":
					exit[0], exit[1] = exit[1], exit[0]
				}
				test := ir.NewBinaryExpr(pos, ir.OEQ, q, ir.NewNilExpr(pos, ptr))
				guard := ir.NewIfStmt(pos, test, append(exit, ir.NewReturnStmt(pos, nil)), nil)
				fn.Body[2] = ir.NewBlockStmt(pos, ir.Nodes{q.Defn, guard})
			case "missingSummary":
				delete(pkg.OwnershipSummaries, factory)
			case "returnedFormal":
				saveSummary(pkg, factory, ir.OwnershipSummary{Result: firstParamResult})
			case "inline":
				call.NoInline = false
			case "addressTaken":
				p.SetAddrtaken(true)
			case "rotate", "rotateBefore", "rotateAfter", "rotateDuplicate", "rotateRepeat", "rotateInit", "rotateExtraStore", "rotateAlias":
				swap := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{p, q}, ir.Nodes{q, p})
				switch tc.name {
				case "rotateDuplicate":
					swap.Rhs[1] = q
				case "rotateRepeat":
					swap.Lhs[1] = p
				case "rotateInit":
					swap.PtrInit().Append(ir.NewAssignStmt(pos, p, q))
				case "rotateExtraStore":
					fn.Body.Append(ir.NewAssignStmt(pos, p, q))
				case "rotateAlias":
					fn.Body.Append(ir.NewAssignStmt(pos, ir.NewNameAt(pos, types.LocalPkg.Lookup("alias"), ptr), p))
				}
				if tc.name == "rotateBefore" {
					fn.Body = append(ir.Nodes{swap}, fn.Body...)
				} else {
					fn.Body.Append(swap)
				}
			case "reassigned":
				fn.Body = append(fn.Body, ir.NewAssignStmt(pos, p, q))
			case "unclaimed":
				delete(pkg.OwnershipFrameCalls[fn], ir.OwnershipResult{Call: call})
			case "changedSize":
				last.Args[1] = ir.NewUintptr(pos, 7)
			case "doubleRelease":
				last = drop(q)
			case "swapped":
				first, last = last, first
			case "missingBinding":
				fn.Body = fn.Body[1:]
			case "missingFunction":
				pkg.Funcs = nil
			case "wrongBinding":
				pkg.OwnershipFrameCalls[fn][ir.OwnershipResult{Call: call}] = frameCall(pkg, q, call, 0)
			case "changedLength", "changedField", "changedCallee":
				target := directTarget(sliceCall)
				fact := pkg.OwnershipSummaries[target]
				switch tc.name {
				case "changedLength":
					fact.SliceLen = 1
				case "changedField":
					fact.SliceField = 2
				case "changedCallee":
					target = ir.NewFunc(pos, pos, types.LocalPkg.Lookup("newer"), target.Type())
					sliceCall.Fun = target.Nname
				}
				saveSummary(pkg, target, fact)
			case "hiddenRelease":
				first.SetInit(ir.Nodes{ir.NewAssignStmt(pos, ir.BlankNode, drop(p))})
			}
			fn.Body = append(fn.Body, first, drop(addr), last)
			if tc.name == "rotateAfter" {
				fn.Body[3], fn.Body[4] = fn.Body[4], fn.Body[3]
			}
			var msg string
			checkFixedConsumers(pkg, false, func(at ir.Node, problem string) {
				if at == nil {
					t.Fatal("unpositioned diagnostic")
				}
				msg += problem + "\n"
			})
			if (msg == "") != (tc.want == "") || !strings.Contains(msg, tc.want) {
				t.Fatalf("want %q, got %q", tc.want, msg)
			}
		})
	}
}

func TestSliceStorageAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.storage", "storage")
	elem := types.Types[types.TUINT8]
	ptr := types.NewPtr(elem)
	word := types.Types[types.TUINTPTR]
	base := types.NewField(pos, pkg.Lookup("base"), ptr)
	size := types.NewField(pos, pkg.Lookup("bytes"), word)
	recordType := types.NewStruct([]*types.Field{base, size})
	record := ir.NewNameAt(pos, pkg.Lookup("r"), recordType)
	record.SetAutoTemp(true)
	other := ir.NewNameAt(pos, pkg.Lookup("other"), recordType)
	other.SetAutoTemp(true)
	field := func(root *ir.Name, f *types.Field) *ir.SelectorExpr {
		x := ir.NewSelectorExpr(pos, ir.ODOT, root, f.Sym)
		x.Selection = f
		x.SetType(f.Type)
		return x
	}
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.NewSlice(elem))
	foreign := ir.NewNameAt(pos, pkg.Lookup("t"), s.Type())
	birth := ir.NewAssignStmt(pos, s, nil)
	owner := frameOwner{def: birth, bytes: 17}
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, ptr), types.NewField(pos, nil, word)}, nil))
	for _, mutation := range []string{"valid", "wrongOwner", "wrongSize", "wrongBaseRecord", "wrongSizeRecord", "missingSeed", "secondSeed", "clobber", "wrongGuard", "wrongDropSize", "missingRelease"} {
		t.Run(mutation, func(t *testing.T) {
			a := fixedAudit{
				owners:  map[*ir.Name]frameOwner{s: owner},
				defined: make(map[*ir.Name]bool),
				storage: map[*ir.Name]*ir.Name{s: record},
				records: map[*ir.Name]*ir.AssignStmt{record: ir.NewAssignStmt(pos, record, nil)},
			}
			addr := ir.NewUnaryExpr(pos, ir.OSPTR, s)
			addr.SetType(ptr)
			seed := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{field(record, base), field(record, size)}, ir.Nodes{addr, ir.NewUintptr(pos, 17)})
			data := field(record, base)
			release := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{data, field(record, size)})
			test := ir.NewBinaryExpr(pos, ir.ONE, data, ir.NewNilExpr(pos, ptr))
			guard := ir.NewIfStmt(pos, test, ir.Nodes{release}, nil)
			body := ir.Nodes{birth, seed, guard}
			switch mutation {
			case "wrongOwner":
				addr.X = foreign
			case "wrongSize":
				seed.Rhs[1] = ir.NewUintptr(pos, 16)
			case "wrongBaseRecord":
				seed.Lhs[0] = field(other, base)
			case "wrongSizeRecord":
				seed.Lhs[1] = field(other, size)
			case "missingSeed":
				body = ir.Nodes{birth, guard}
			case "secondSeed":
				body = ir.Nodes{birth, seed, ir.Copy(seed), guard}
			case "clobber":
				body = ir.Nodes{birth, seed, ir.NewAssignStmt(pos, record, nil), guard}
			case "wrongGuard":
				test.X = field(other, base)
			case "wrongDropSize":
				release.Args[1] = field(other, size)
			case "missingRelease":
				body = body[:2]
			}
			fn := ir.NewFunc(pos, pos, pkg.Lookup(mutation), types.NewSignature(nil, nil, nil))
			fn.Body = body
			if a.uses(fn, nil) {
				a.flow(body, nil, true)
			}
			if (a.problem == "") != (mutation == "valid") {
				t.Fatalf("unexpected audit result: %q", a.problem)
			}
		})
	}
	// The same frame now lends the array to a deferred argument.
	// The forward proof tracks both records. The frame proof checks
	// which allocation and argument each instruction actually names.
	for _, mutation := range []string{"valid", "wrong input", "wrong argument", "before capture", "without transfer", "without clear", "hidden clear", "wrong slot", "extra seed", "early drop", "duplicate drop", "missing current", "missing saved", "escaped header"} {
		t.Run("saved "+mutation, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("saved"), types.NewSignature(nil, nil, nil))
			arg := ir.NewNameAt(pos, pkg.Lookup("arg"), s.Type())
			arg.SetAutoTemp(true)
			for _, x := range []*ir.Name{s, record, other, arg} {
				x.Curfn, x.Class = fn, ir.PAUTO
			}
			init := ir.NewAssignStmt(pos, record, nil)
			birth := ir.NewAssignStmt(pos, s, nil)
			birth.SetInit(ir.Nodes{init})
			s.Defn = birth
			addr := ir.NewUnaryExpr(pos, ir.OSPTR, s)
			addr.SetType(ptr)
			seed := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{field(record, base), field(record, size)}, ir.Nodes{addr, ir.NewUintptr(pos, 17)})
			save := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{arg}, ir.Nodes{s})
			move := ir.NewAssignStmt(pos, other, record)
			clear := ir.NewAssignStmt(pos, record, nil)
			reader := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, s.Type())}, nil))
			read := ir.NewCallExpr(pos, ir.OCALLFUNC, reader.Nname, ir.Nodes{arg})
			drop := func(r *ir.Name) ir.Node {
				data := field(r, base)
				release := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{data, field(r, size)})
				test := ir.NewBinaryExpr(pos, ir.ONE, data, ir.NewNilExpr(pos, ptr))
				return ir.NewIfStmt(pos, test, ir.Nodes{release}, nil)
			}
			body := ir.Nodes{ir.NewAssignStmt(pos, other, nil), birth, seed, save, move, clear, read, drop(other), drop(record)}
			switch mutation {
			case "wrong input":
				save.Rhs[0] = foreign
			case "wrong argument":
				save.Lhs[0] = foreign
			case "before capture":
				body[3], body[4] = body[4], body[3]
			case "without transfer":
				body = slices.Delete(body, 4, 6)
			case "without clear":
				body = slices.Delete(body, 5, 6)
			case "hidden clear":
				clear.SetInit(ir.Nodes{drop(record)})
			case "wrong slot":
				move.X = record
			case "extra seed":
				body = slices.Insert(body, 6, ir.Copy(seed))
			case "early drop":
				body[6], body[7] = body[7], body[6]
			case "duplicate drop":
				body.Append(drop(other))
			case "missing current":
				body = body[:8]
			case "missing saved":
				body = slices.Delete(body, 7, 8)
			case "escaped header":
				body = slices.Insert(body, 6, ir.Node(ir.NewAssignStmt(pos, foreign, arg)))
			}
			fn.Body = body
			proof := map[*ir.Name]ir.OwnershipSliceSave{arg: {Owner: s, Record: record, Slot: other}}
			target := ir.NewPackage(true)
			target.OwnershipSliceSaves = map[*ir.Func]map[*ir.Name]ir.OwnershipSliceSave{fn: proof}
			target.OwnershipFrameCalls = map[*ir.Func]map[ir.OwnershipResult]ir.OwnershipFrameCall{fn: {{Call: read}: {Owner: s}}}
			a := fixedAudit{
				owners:  map[*ir.Name]frameOwner{s: {def: birth, bytes: 17}},
				storage: map[*ir.Name]*ir.Name{s: record},
				records: map[*ir.Name]*ir.AssignStmt{record: init},
				defined: make(map[*ir.Name]bool),
				saves:   proof, savedSlots: map[*ir.Name]*ir.Name{other: record},
			}
			ok := verifySliceSaves(target, fn)
			if ok && a.uses(fn, nil) {
				a.flow(body, nil, true)
			}
			if (ok && a.problem == "") != (mutation == "valid") {
				t.Fatalf("transfer valid %t, frame problem %q", ok, a.problem)
			}
		})
	}

}

// A runtime termination call is allowed only on the private ordinal
// guard's impossible edge. Perturb each part of the generated guard.
func TestRangeDeferGuardAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	fatal := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFatal"), types.NewSignature(nil, nil, nil))
	for _, mutation := range []string{"valid", "wrongSeed", "wrongStep", "wrongBound", "signed", "notPrivate", "wrongArm", "extraArgument", "otherLoop"} {
		t.Run(mutation, func(t *testing.T) {
			ordinal := ir.NewNameAt(pos, types.LocalPkg.Lookup("ordinal"), types.Types[types.TINT])
			ordinal.SetAutoTemp(true)
			seed := ir.NewAssignStmt(pos, ordinal, ir.NewInt(pos, -1))
			step := ir.NewAssignOpStmt(pos, ir.OADD, ordinal, ir.NewInt(pos, 1))
			index := ir.NewConvExpr(pos, ir.OCONV, types.Types[types.TUINT], ordinal)
			test := ir.NewBinaryExpr(pos, ir.OLT, index, ir.NewInt(pos, 2))
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fatal.Nname, nil)
			guard := ir.NewIfStmt(pos, test, nil, ir.Nodes{call})
			loop := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 2), ir.Nodes{step, guard}, false)
			loop.SetInit(ir.Nodes{seed})
			a := fixedAudit{statements: map[ir.Node]ir.Node{guard: loop}}
			switch mutation {
			case "wrongSeed":
				seed.Y = ir.NewInt(pos, 0)
			case "wrongStep":
				step.Y = ir.NewInt(pos, 2)
			case "wrongBound":
				test.Y = ir.NewInt(pos, 3)
			case "signed":
				test.X = ordinal
			case "notPrivate":
				ordinal.SetAutoTemp(false)
			case "wrongArm":
				guard.Body, guard.Else = guard.Else, nil
			case "extraArgument":
				call.Args = ir.Nodes{ordinal}
			case "otherLoop":
				delete(a.statements, guard)
			}
			if a.rangeDeferFailure(call, guard) != (mutation == "valid") {
				t.Fatalf("unexpected verdict for %s", mutation)
			}
		})
	}
}

// A cloned slice may be empty. On every non-empty result the record
// must cover the entire allocation, including any unused capacity.
func TestCloneAdoption(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("clone.audit", "audit")
	slice := types.NewSlice(types.Types[types.TINT64])
	p := ir.NewNameAt(pos, pkg.Lookup("s"), slice)
	q := ir.NewNameAt(pos, pkg.Lookup("t"), slice)
	typ := types.NewStruct([]*types.Field{
		types.NewField(pos, pkg.Lookup("base"), types.NewPtr(types.Types[types.TUINT8])),
		types.NewField(pos, pkg.Lookup("bytes"), types.Types[types.TUINTPTR]),
	})
	record := ir.NewNameAt(pos, pkg.Lookup("record"), typ)
	a := fixedAudit{owners: map[*ir.Name]frameOwner{p: {}}, storage: map[*ir.Name]*ir.Name{p: record}}
	for _, mutation := range []string{"valid", "unguarded", "wrong guard", "wrong extent", "wrong width", "wrong address", "missing store", "both arms", "hidden effect"} {
		t.Run(mutation, func(t *testing.T) {
			saved := typecheck.Target
			defer func() { typecheck.Target = saved }()
			typecheck.Target = ir.NewPackage(true)
			n := adoptStorage(p, record, 0)
			g := n.(*ir.IfStmt)
			stores := g.Body[0].(*ir.AssignListStmt)
			size := stores.Rhs[1].(*ir.BinaryExpr)
			caps := typecheck.Target.OwnershipStorageCaps
			guard := g.Cond.(*ir.BinaryExpr).X.(*ir.UnaryExpr)
			count := size.X.(*ir.ConvExpr).X.(*ir.UnaryExpr)
			if len(caps) != 2 || caps[guard] != p || caps[count] != p || caps[ir.NewUnaryExpr(pos, ir.OCAP, p)] != nil {
				t.Fatal("storage capacities must be identified by expression and owner")
			}
			switch mutation {
			case "unguarded":
				n = stores
			case "wrong guard":
				g.Cond.(*ir.BinaryExpr).X.(*ir.UnaryExpr).X = q
			case "wrong extent":
				size.X.(*ir.ConvExpr).X = ir.NewUnaryExpr(pos, ir.OLEN, p)
			case "wrong width":
				size.Y = ir.NewUintptr(pos, 4)
			case "wrong address":
				stores.Rhs[0].(*ir.ConvExpr).X.(*ir.UnaryExpr).X = q
			case "missing store":
				stores.Lhs = stores.Lhs[:1]
			case "both arms":
				g.Else = g.Body
			case "hidden effect":
				size.SetInit(ir.Nodes{stores})
			}
			if a.validAdoption(n, p) != (mutation == "valid") {
				t.Fatal("unexpected audit result")
			}
		})
	}
}

func TestSizedSliceAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("sized.audit", "audit")
	typ := types.NewSlice(types.Types[types.TINT16])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), typ)
	makeSlice := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMakeSlice"), types.NewSignature(nil, nil, nil))
	m := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewUnaryExpr(pos, ir.OLEN, x), nil)
	m.SetType(typ)
	for _, mutation := range []string{"valid", "different source", "wrong width", "empty", "capacity", "hidden effect", "different result"} {
		t.Run(mutation, func(t *testing.T) {
			length := ir.NewUnaryExpr(pos, ir.OLEN, x)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, makeSlice.Nname, ir.Nodes{length, ir.NewUnaryExpr(pos, ir.OLEN, x), ir.NewUintptr(pos, 2)})
			call.SetType(typ)
			switch mutation {
			case "different source":
				length.X = y
			case "wrong width":
				call.Args[2] = ir.NewUintptr(pos, 1)
			case "empty":
				call.Args[0] = ir.NewInt(pos, 0)
			case "capacity":
				call.Args[1] = ir.NewUnaryExpr(pos, ir.OCAP, x)
			case "hidden effect":
				length.SetInit(ir.Nodes{ir.NewAssignStmt(pos, x, y)})
			case "different result":
				call.SetType(types.NewSlice(types.Types[types.TINT64]))
			}
			if verifiedSizedSlice(call, m) != (mutation == "valid") {
				t.Fatal("unexpected verdict")
			}
		})
	}
}

func TestLargeSliceAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	typ := types.NewSlice(types.Types[types.TINT16])
	fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMakeSlice"), types.NewSignature(nil, nil, nil))
	m := ir.NewMakeExpr(pos, ir.OMAKESLICE, ir.NewInt(pos, 3), ir.NewInt(pos, 65537))
	m.SetType(typ)
	for _, tc := range []struct {
		name                    string
		length, capacity, width int64
		valid                   bool
	}{
		{"partial", 3, 65537, 2, true}, {"short", 2, 65537, 2, false}, {"long", 4, 65537, 2, false},
		{"reduced capacity", 3, 65536, 2, false}, {"inflated capacity", 3, 65538, 2, false},
		{"wrong width", 3, 65537, 4, false}, {"swapped", 65537, 3, 2, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{ir.NewInt(pos, tc.length), ir.NewInt(pos, tc.capacity), ir.NewUintptr(pos, tc.width)})
			call.SetType(typ)
			if verifiedSizedSlice(call, m) != tc.valid {
				t.Fatal("unexpected large slice verdict")
			}
		})
	}
}

func TestVariableSliceAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("make.sizes", "sizes")
	typ := types.NewSlice(types.Types[types.TINT16])
	fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMakeSlice"), types.NewSignature(nil, nil, nil))
	for _, tc := range []string{"same", "count only", "swapped", "replace length", "replace capacity", "wrong width", "address taken", "closure", "missing width"} {
		t.Run(tc, func(t *testing.T) {
			local := func(sym string) *ir.Name {
				x := ir.NewNameAt(pos, pkg.Lookup(sym), types.Types[types.TINT])
				x.Class = ir.PAUTO
				return x
			}
			x, y := local("x"), local("y")
			m := ir.NewMakeExpr(pos, ir.OMAKESLICE, x, y)
			m.SetType(typ)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{x, y, ir.NewUintptr(pos, 2)})
			call.SetType(typ)
			switch tc {
			case "count only":
				m.Cap = nil
				call.Args[1] = x
			case "swapped":
				call.Args[0], call.Args[1] = y, x
			case "replace length":
				call.Args[0] = local("x")
			case "replace capacity":
				call.Args[1] = local("y")
			case "wrong width":
				call.Args[2] = ir.NewUintptr(pos, 1)
			case "address taken":
				y.SetAddrtaken(true)
			case "closure":
				x.SetIsClosureVar(true)
			case "missing width":
				call.Args = call.Args[:2]
			}
			if got := verifiedSizedSlice(call, m); got != (tc == "same" || tc == "count only") {
				t.Fatalf("valid = %v", got)
			}
		})
	}
}

// FuzzFrameUnwind checks both edges of a guard in a nested allocation
// scope. The failure edge must drop the outer owners too. The fallthrough
// edge must leave them live for the enclosing block.
func FuzzFrameUnwind(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("unwind.audit", "audit")
	elem := types.Types[types.TUINT8]
	slice := types.NewSlice(elem)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, []*types.Field{
		types.NewField(pos, nil, types.NewPtr(elem)), types.NewField(pos, nil, types.Types[types.TUINTPTR]),
	}, nil))
	f.Add(uint8(1), uint8(1), []byte{1, 0}, []byte{1})
	f.Add(uint8(2), uint8(2), []byte{3, 2, 1, 0}, []byte{3, 2})
	f.Add(uint8(1), uint8(1), []byte{1}, []byte{1})
	f.Add(uint8(1), uint8(1), []byte{0, 1}, []byte{1})
	f.Add(uint8(1), uint8(1), []byte{1, 0}, []byte{1, 0})
	f.Add(uint8(1), uint8(1), []byte{1, 0}, []byte{9})
	f.Fuzz(func(t *testing.T, outer, inner uint8, fail, pass []byte) {
		if outer > 4 || inner > 4 || inner == 0 || len(fail) > 10 || len(pass) > 10 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
		a := fixedAudit{owners: make(map[*ir.Name]frameOwner), defined: make(map[*ir.Name]bool)}
		var locals []*ir.Name
		var body ir.Nodes
		var all []byte
		for i := range outer + inner {
			x := ir.NewNameAt(pos, pkg.Lookup(string('a'+rune(i))), slice)
			x.Class, x.Curfn = ir.PAUTO, fn
			as := ir.NewAssignStmt(pos, x, nil)
			x.Defn = as
			a.owners[x] = frameOwner{def: as, bytes: 19}
			locals = append(locals, x)
			body = append(body, as)
			all = append(all, i)
		}
		drops := func(order []byte) ir.Nodes {
			var list ir.Nodes
			for _, op := range order {
				// An out-of-range slot encodes a release with the wrong size.
				addr := ir.NewUnaryExpr(pos, ir.OSPTR, locals[int(op)%len(locals)])
				addr.SetType(types.NewPtr(elem))
				args := ir.Nodes{addr, ir.NewUintptr(pos, 19+int64(int(op)/len(locals)))}
				list = append(list, ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, args))
			}
			return list
		}
		slices.Reverse(all)
		want := slices.Equal(fail, all) && slices.Equal(pass, all[:inner])
		exit := append(drops(fail), ir.NewReturnStmt(pos, nil))
		guard := ir.NewIfStmt(pos, ir.NewBool(pos, true), exit, nil)
		block := append(body[outer:], guard)
		block = append(block, drops(pass)...)
		fn.Body = append(body[:outer:outer], ir.NewBlockStmt(pos, block))
		fn.Body = append(fn.Body, drops(all[inner:])...)
		if a.uses(fn, nil) {
			a.flow(fn.Body, nil, true)
		}
		if (a.problem == "") != want {
			t.Fatalf("outer=%d inner=%d fail=%v pass=%v expected success=%t, got %q", outer, inner, fail, pass, want, a.problem)
		}
	})
}

// Start at the point where both fresh acquisitions have been certified.
// The late audit has to rediscover all of the selector's bindings from
// the body even if an earlier compiler pass changed just one operand.
func TestFrameSelectionAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.selection", "selection")
	typ := types.NewSlice(types.Types[types.TINT])
	for _, name := range []string{"valid", "early left", "early right", "missing", "growth", "alias", "capture address", "observed length", "live range", "lost binding", "borrower escapes", "outlives"} {
		t.Run(name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("host"), types.NewSignature(nil, nil, nil))
			slot := func(name string) (*ir.Name, *ir.AssignStmt) {
				x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
				x.Class, x.Curfn = ir.PAUTO, fn
				as := ir.NewAssignStmt(pos, x, nil)
				as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, x)})
				fn.Dcl = append(fn.Dcl, x)
				return x, as
			}
			a, left := slot("a")
			b, right := slot("b")
			x, decl := slot("x")
			first := ir.NewAssignStmt(pos, x, a)
			second := ir.NewAssignStmt(pos, x, b)
			use := ir.NewUnaryExpr(pos, ir.OCLEAR, x)
			fn.Body = ir.Nodes{left, right, decl, first, use, second, ir.NewUnaryExpr(pos, ir.OCLEAR, x)}
			audit := fixedAudit{owners: map[*ir.Name]frameOwner{a: {def: left}, b: {def: right}}}
			switch name {
			case "early left", "early right":
				audit.defined = map[*ir.Name]bool{a: name != "early left", b: name != "early right"}
			case "missing":
				delete(audit.owners, b)
			case "growth":
				fn.Body[4] = ir.NewAssignStmt(pos, a, ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{a, ir.NewInt(pos, 1)}))
			case "alias":
				other, _ := slot("other")
				fn.Body[4] = ir.NewAssignStmt(pos, other, a)
			case "capture address":
				b.SetAddrtaken(true)
			case "observed length":
				length := ir.NewUnaryExpr(pos, ir.OLEN, x)
				length.SetType(types.Types[types.TINT])
				fn.Body[4] = ir.NewAssignStmt(pos, ir.BlankNode, length)
			case "live range":
				v := ir.NewNameAt(pos, pkg.Lookup("v"), typ.Elem())
				v.Class, v.Curfn = ir.PAUTO, fn
				loop := ir.NewRangeStmt(pos, ir.BlankNode, v, x, ir.Nodes{second}, false)
				fn.Body = ir.Nodes{left, right, decl, first, loop, use}
			case "lost binding":
				fn.Body[3] = ir.NewBlockStmt(pos, nil)
			case "borrower escapes":
				fn.Body[4] = ir.NewReturnStmt(pos, ir.Nodes{x})
			case "outlives":
				fn.Body = ir.Nodes{left, decl, first, ir.NewBlockStmt(pos, ir.Nodes{right, second}), use}
			}
			audit.findSelections(fn, nil)
			// Reconstruct the origins independently of the release
			// schedule, then check that both remain live at the read.
			early := name == "early left" || name == "early right"
			want := name == "valid" || name == "observed length" || early
			if want && audit.uses(x, use) == early {
				t.Fatalf("selection access after release=%t: %s", early, audit.problem)
			}
			if audit.viewSource(a, first) != want || audit.viewSource(b, second) != want || audit.viewSource(b, first) || audit.viewSource(a, second) {
				t.Fatalf("reconstructed selections %v, want valid=%t", audit.selections, want)
			}
		})
	}
}

// A reset can reuse an allocation record only if the header still
// starts at the same base. Recheck the entire assignment in the audit.
func TestSliceResetAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("audit.reset", "reset")
	typ := types.NewSlice(types.Types[types.TUINT8])
	s := ir.NewNameAt(pos, pkg.Lookup("s"), typ)
	other := ir.NewNameAt(pos, pkg.Lookup("t"), typ)
	for _, change := range []string{"valid", "base", "target", "definition", "offset", "length", "capacity", "statement init", "slice init", "bound init", "type"} {
		t.Run(change, func(t *testing.T) {
			zero := ir.NewInt(pos, 0)
			v := ir.NewSliceExpr(pos, ir.OSLICE, s, nil, zero, nil)
			v.SetType(typ)
			as := ir.NewAssignStmt(pos, s, v)
			init := ir.Nodes{ir.NewAssignStmt(pos, s, other)}
			switch change {
			case "base":
				v.X = other
			case "target":
				as.X = other
			case "definition":
				as.Def = true
			case "offset":
				v.Low = ir.NewInt(pos, 1)
			case "length":
				v.High = ir.NewInt(pos, 1)
			case "capacity":
				v.Max = zero
			case "statement init":
				as.SetInit(init)
			case "slice init":
				v.SetInit(init)
			case "bound init":
				zero.(*ir.BasicLit).SetInit(init)
			case "type":
				v.SetType(types.NewSlice(types.Types[types.TUINT16]))
			}
			if change == "valid" && len(faultSites(as)) != 0 {
				t.Fatal("reset needs no bounds guard")
			}
			if selfReset(as, s) != (change == "valid") {
				t.Fatalf("unexpected reset proof for %s", change)
			}
		})
	}
}

func TestOwnedSliceTransferAudit(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	pkg := types.NewPkg("slice.transfer", "transfer")
	typ := types.NewSlice(types.Types[types.TINT16])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Build"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, typ)}))
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{Result: ownedSliceResult})
	handoff := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipReturnSlice"), types.NewSignature(nil, nil, nil))
	p := ir.NewNameAt(pos, pkg.Lookup("p"), typ)
	q := ir.NewNameAt(pos, pkg.Lookup("q"), typ)
	rec := ir.NewNameAt(pos, pkg.Lookup("record"), types.NewStruct([]*types.Field{
		types.NewField(pos, pkg.Lookup("base"), types.NewPtr(types.Types[types.TUINT8])),
		types.NewField(pos, pkg.Lookup("bytes"), types.Types[types.TUINTPTR]),
	}))
	def := ir.NewAssignStmt(pos, p, nil)
	for _, mutation := range []string{"valid", "base", "record", "width", "hidden effect", "stack growth", "missing acquisition", "missing release", "release before transfer"} {
		t.Run(mutation, func(t *testing.T) {
			a := fixedAudit{viewCaller: fn, owners: map[*ir.Name]frameOwner{p: {def: def}}, storage: map[*ir.Name]*ir.Name{p: rec}}
			addr := ir.NewAddrExpr(pos, rec)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, handoff.Nname, ir.Nodes{p, addr, ir.NewUintptr(pos, 2)})
			call.SetType(typ)
			ret := ir.NewReturnStmt(pos, ir.Nodes{call})
			body := ir.Nodes{ret}
			live := []*ir.Name{p}
			switch mutation {
			case "base":
				call.Args[0] = q
			case "record":
				addr.X = ir.NewNameAt(pos, pkg.Lookup("other"), rec.Type())
			case "width":
				call.Args[2] = ir.NewUintptr(pos, 1)
			case "hidden effect":
				addr.SetInit(ir.Nodes{def})
			case "stack growth":
				a.stackGrowth.Add(p)
			case "missing acquisition":
				live = nil
			case "missing release":
				live = append(live, q)
			case "release before transfer":
				free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), types.NewSignature(nil, nil, nil))
				body = ir.Nodes{ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{typecheck.DotField(pos, rec, 0), typecheck.DotField(pos, rec, 1)}), ret}
			}
			a.flow(body, live, true)
			if (a.problem == "") != (mutation == "valid") {
				t.Fatalf("unexpected audit result %q", a.problem)
			}
		})
	}
}

// A recovery exit bypasses the result temporaries only for a literal
// zero tuple. In particular, no initializer may read released storage.
func TestSliceRecoveryAudit(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	pkg := types.NewPkg("slice.recovery", "recovery")
	buf := types.NewSlice(types.Types[types.TUINT8])
	word := types.Types[types.TINT]
	fn := ir.NewFunc(pos, pos, pkg.Lookup("produce"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, word)}))
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{Result: ownedSliceResult})
	a := fixedAudit{viewCaller: fn}
	for _, mutation := range []string{"zero", "nonzero", "wrong type", "hidden effect", "ordinary local"} {
		t.Run(mutation, func(t *testing.T) {
			v := ir.NewZero(pos, word)
			switch mutation {
			case "nonzero":
				v = ir.NewInt(pos, 1)
			case "wrong type":
				v = ir.NewZero(pos, types.Types[types.TUINT])
			case "hidden effect":
				v.(ir.InitNode).SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
			case "ordinary local":
				v = ir.NewNameAt(pos, pkg.Lookup("n"), word)
			}
			ret := ir.NewReturnStmt(pos, ir.Nodes{ir.NewNilExpr(pos, buf), v})
			if p, ok := a.returnedSlices(ret); p != nil || ok != (mutation == "zero") {
				t.Fatalf("transfer %v, approved %v", p, ok)
			}
		})
	}
}

func TestSliceStoreAudit(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	pkg := types.NewPkg("slice.store", "store")
	typ := types.NewSlice(types.Types[types.TINT16])
	move := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMoveSlice"), types.NewSignature(nil, nil, nil))
	for _, mutation := range []string{"valid", "width", "swapped", "same owner", "missing record", "escaping", "hidden effect", "deferred", "wrong result", "wrong destination", "mismatched registration"} {
		t.Run(mutation, func(t *testing.T) {
			p := ir.NewNameAt(pos, pkg.Lookup("p"), typ)
			q := ir.NewNameAt(pos, pkg.Lookup("q"), typ)
			rec := types.NewStruct([]*types.Field{
				types.NewField(pos, pkg.Lookup("base"), types.NewPtr(types.Types[types.TUINT8])),
				types.NewField(pos, pkg.Lookup("bytes"), types.Types[types.TUINTPTR]),
			})
			from, to := ir.NewNameAt(pos, pkg.Lookup("from"), rec), ir.NewNameAt(pos, pkg.Lookup("to"), rec)
			storage := map[*ir.Name]*ir.Name{p: from, q: to}
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, move.Nname, ir.Nodes{p, ir.NewAddrExpr(pos, from), ir.NewAddrExpr(pos, to), ir.NewUintptr(pos, 2)})
			call.SetType(typ)
			recordSliceStorage(call, to)
			as := ir.NewAssignStmt(pos, q, call)
			switch mutation {
			case "width":
				call.Args[3] = ir.NewUintptr(pos, 1)
			case "swapped":
				call.Args[1], call.Args[2] = call.Args[2], call.Args[1]
			case "same owner":
				call.Args[0] = q
			case "missing record":
				delete(storage, p)
			case "escaping":
				from.SetEsc(ir.EscHeap)
			case "hidden effect":
				call.Args[2].(ir.InitNode).SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
			case "deferred":
				call.GoDefer = true
			case "wrong result":
				call.SetType(types.NewSlice(types.Types[types.TINT8]))
			case "wrong destination":
				as.X = p
			case "mismatched registration":
				recordSliceStorage(call, from)
			}
			if got := validSliceMove(as, call, storage); got != (mutation == "valid") {
				t.Fatalf("validSliceMove = %v", got)
			}
		})
	}
}

// Reconstruct the handoff from the lowered return, independently of the
// source checker. Both elements have the same type, so a swapped record
// or a duplicated owner cannot be detected by signature checks alone.
func TestTupleTransferAudit(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	pkg := types.NewPkg("slice.tuple", "tuple")
	typ := types.NewSlice(types.Types[types.TUINT8])
	fn := ir.NewFunc(pos, pos, pkg.Lookup("pair"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, typ), types.NewField(pos, nil, typ)}))
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{Result: ownedSliceResult})
	handoff := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipReturnSlice"), types.NewSignature(nil, nil, nil))
	p, q := ir.NewNameAt(pos, pkg.Lookup("p"), typ), ir.NewNameAt(pos, pkg.Lookup("q"), typ)
	record := types.NewStruct(nil)
	x, y := ir.NewNameAt(pos, pkg.Lookup("x"), record), ir.NewNameAt(pos, pkg.Lookup("y"), record)
	transfer := func(p, storage *ir.Name) *ir.CallExpr {
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, handoff.Nname, ir.Nodes{p, ir.NewAddrExpr(pos, storage), ir.NewUintptr(pos, 1)})
		call.SetType(typ)
		return call
	}
	// A successful call may transfer both owners. The same transfer
	// with the failure bit set would abandon them in the caller.
	bit := types.Types[types.TBOOL]
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, typ), types.NewField(pos, nil, typ), types.NewField(pos, nil, bit)})
	fallible := ir.NewFunc(pos, pos, pkg.Lookup("fallible"), sig)
	saveSummary(typecheck.Target, fallible, ir.OwnershipSummary{Result: ownedSliceResult, Unwinds: true})
	for _, mutation := range []string{"valid", "reverse", "duplicate", "crossed", "shared", "missing", "extra", "width", "hidden", "success", "failure with owners", "hidden flag"} {
		t.Run(mutation, func(t *testing.T) {
			a := fixedAudit{viewCaller: fn, owners: map[*ir.Name]frameOwner{
				p: {def: ir.NewAssignStmt(pos, p, nil)},
				q: {def: ir.NewAssignStmt(pos, q, nil)},
			}, storage: map[*ir.Name]*ir.Name{p: x, q: y}}
			values := ir.Nodes{transfer(p, x), transfer(q, y)}
			live := []*ir.Name{p, q}
			switch mutation {
			case "success", "failure with owners", "hidden flag":
				a.viewCaller = fallible
				flag := ir.NewBool(pos, mutation == "failure with owners")
				flag.SetType(bit)
				if mutation == "hidden flag" {
					flag.(ir.InitNode).SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
				}
				values.Append(flag)
			case "reverse":
				values[0], values[1] = values[1], values[0]
			case "duplicate":
				values[1] = transfer(p, x)
			case "crossed":
				values[0], values[1] = transfer(p, y), transfer(q, x)
			case "shared":
				a.storage[q] = x
				values[1] = transfer(q, x)
			case "missing":
				live = live[:1]
			case "extra":
				values[1] = ir.NewNilExpr(pos, typ)
			case "width":
				values[1].(*ir.CallExpr).Args[2] = ir.NewUintptr(pos, 2)
			case "hidden":
				values[1].(*ir.CallExpr).SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
			}
			a.flow(ir.Nodes{ir.NewReturnStmt(pos, values)}, live, true)
			if (a.problem == "") != (mutation == "valid" || mutation == "reverse" || mutation == "success") {
				t.Fatalf("audit result %q", a.problem)
			}
		})
	}
}

// Both booleans have the same type. Only the last one controls
// publication, and no failed result is readable on the unwind edge.
func TestSliceGuardAudit(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	pkg := types.NewPkg("guarded.slice", "stream")
	b := types.Types[types.TBOOL]
	buf := types.NewSlice(types.Types[types.TUINT8])
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, b), types.NewField(pos, nil, b)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Build"), sig)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{Result: ownedSliceResult, Unwinds: true})
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	call.SetType(sig.ResultsTuple())
	as := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{call})
	as.Def = true
	for i, name := range []string{"buf", "ok", "failed"} {
		tmp := ir.NewNameAt(pos, pkg.Lookup(name), sig.Result(i).Type)
		tmp.SetAutoTemp(true)
		tmp.Class, tmp.Defn = ir.PAUTO, as
		as.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
		as.Lhs.Append(tmp)
	}
	exit := ir.NewReturnStmt(pos, nil)
	guard := ir.NewIfStmt(pos, as.Lhs[2], ir.Nodes{exit}, nil)
	block := ir.NewBlockStmt(pos, ir.Nodes{as, guard})
	accept := func(want bool) {
		t.Helper()
		if got := checkedSliceSignal(block) != nil; got != want || checkedSignal(block) != nil {
			t.Fatalf("slice guard accepted %t, want %t", got, want)
		}
	}
	accept(true)
	guard.Cond = as.Lhs[1]
	accept(false)
	guard.Cond = as.Lhs[2]
	guard.Body = ir.Nodes{ir.NewAssignStmt(pos, ir.BlankNode, as.Lhs[0]), exit}
	accept(false)
	guard.Body = ir.Nodes{exit}
	as.Init()[0], as.Init()[1] = as.Init()[1], as.Init()[0]
	accept(false)
	as.Init()[0], as.Init()[1] = as.Init()[1], as.Init()[0]
	accept(true)
	saveSummary(typecheck.Target, fn, ir.OwnershipSummary{Result: ownedSliceResult})
	accept(false)
}

// The move record can be valid even when the source has the wrong
// length. Check both the recorded make and its actual operands.
func TestMoveLengthAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	syms := types.NewPkg("move.length", "length")
	typ := types.NewSlice(types.Types[types.TINT16])
	sig := types.NewSignature(nil, nil, nil)
	makeSlice := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMakeSlice"), sig)
	move := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipMoveSlice"), sig)
	for _, mutation := range []string{"valid", "count", "operand", "record", "source", "reassign", "missing definition", "deferred"} {
		t.Run(mutation, func(t *testing.T) {
			pkg := ir.NewPackage(true)
			pkg.OwnershipSliceMakes = make(map[*ir.CallExpr]*ir.MakeExpr)
			fn := ir.NewFunc(pos, pos, syms.Lookup("f"), sig)
			define := func(name string, val ir.Node) *ir.Name {
				x := ir.NewNameAt(pos, syms.Lookup(name), val.Type())
				x.Class, x.Curfn = ir.PAUTO, fn
				fn.Dcl = append(fn.Dcl, x)
				as := ir.NewAssignStmt(pos, x, val)
				as.Def, x.Defn = true, as
				fn.Body.Append(as)
				return x
			}
			count := func(name string, value int64) *ir.Name {
				n := ir.NewInt(pos, value)
				n.SetType(types.Types[types.TINT])
				return define(name, n)
			}
			n, k := count("n", 7), count("k", 3)
			allocate := func(count *ir.Name) *ir.CallExpr {
				m := ir.NewMakeExpr(pos, ir.OMAKESLICE, count, nil)
				m.SetType(typ)
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, makeSlice.Nname, ir.Nodes{count, count, ir.NewUintptr(pos, 2)})
				call.SetType(typ)
				pkg.OwnershipSliceMakes[call] = m
				return call
			}
			a := define("a", allocate(n))
			call := allocate(n)
			b := define("b", call)
			short := define("short", allocate(k))
			transfer := ir.NewCallExpr(pos, ir.OCALLFUNC, move.Nname, ir.Nodes{b, ir.NewInt(pos, 0), ir.NewInt(pos, 0), ir.NewUintptr(pos, 2)})
			transfer.SetType(typ)
			switch mutation {
			case "count":
				call.Args[0], call.Args[1] = k, k
				pkg.OwnershipSliceMakes[call].Len = k
			case "operand":
				call.Args[0] = k
			case "record":
				delete(pkg.OwnershipSliceMakes, call)
			case "source":
				transfer.Args[0] = short
			case "reassign":
				fn.Body.Append(ir.NewAssignStmt(pos, n, k))
			case "missing definition":
				fn.Body = slices.Delete(fn.Body, 2, 3)
			case "deferred":
				transfer.GoDefer = true
			}
			fn.Body.Append(ir.NewAssignStmt(pos, a, transfer))
			proof := moveLengths{a: {count: n}}
			if got := proof.verify(pkg, fn); got != (mutation == "valid") {
				t.Fatalf("verify = %v", got)
			}
		})
	}
}

// Both parameters and both results have the same type. The signature
// alone cannot detect a changed allocation operand or a reordered return.
func TestResultLengthAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	syms := types.NewPkg("result.length", "length")
	typ := types.NewSlice(types.Types[types.TUINT8])
	field := func() *types.Field { return types.NewField(pos, nil, typ) }
	pkg := ir.NewPackage(true)
	pkg.OwnershipSliceMakes = make(map[*ir.CallExpr]*ir.MakeExpr)
	sig := types.NewSignature(nil, []*types.Field{field(), field()}, []*types.Field{field(), field()})
	fn := ir.NewFunc(pos, pos, syms.Lookup("pair"), sig)
	local := func(name string, class ir.Class) *ir.Name {
		x := ir.NewNameAt(pos, syms.Lookup(name), typ)
		x.Class, x.Curfn = class, fn
		fn.Dcl = append(fn.Dcl, x)
		return x
	}
	a, b := local("a", ir.PPARAM), local("b", ir.PPARAM)
	sig.Param(0).Nname, sig.Param(1).Nname = a, b
	helper := func(name string) *ir.Name {
		return ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup(name), types.NewSignature(nil, nil, nil)).Nname
	}
	alloc, release := helper("ownershipMakeSlice"), helper("ownershipReturnSlice")
	allocate := func(name string, src *ir.Name) (*ir.CallExpr, *ir.CallExpr) {
		x := local(name, ir.PAUTO)
		size := ir.NewUnaryExpr(pos, ir.OLEN, src)
		size.SetType(types.Types[types.TINT])
		m := ir.NewMakeExpr(pos, ir.OMAKESLICE, size, nil)
		m.SetType(typ)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, alloc, ir.Nodes{size, size, ir.NewUintptr(pos, 1)})
		call.SetType(typ)
		pkg.OwnershipSliceMakes[call] = m
		as := ir.NewAssignStmt(pos, x, call)
		as.Def, x.Defn = true, as
		fn.Body.Append(as)
		transfer := ir.NewCallExpr(pos, ir.OCALLFUNC, release, ir.Nodes{x, ir.NewInt(pos, 0), ir.NewUintptr(pos, 1)})
		transfer.SetType(typ)
		return call, transfer
	}
	first, x := allocate("x", a)
	second, y := allocate("y", b)
	ret := ir.NewReturnStmt(pos, ir.Nodes{x, y})
	fn.Body.Append(ret)
	fact := ir.OwnershipSummary{Result: ownedSliceResult, SliceResults: []ir.OwnershipSliceResult{{LengthParam: 1}, {LengthParam: 2}}}
	if !verifySliceResults(pkg, fn, fact) {
		t.Fatal("rejected matching pair")
	}
	ret.Results = ir.Nodes{y, x}
	if verifySliceResults(pkg, fn, fact) {
		t.Fatal("accepted swapped results")
	}
	ret.Results = ir.Nodes{x, y}
	first.Args[0] = second.Args[0]
	if verifySliceResults(pkg, fn, fact) {
		t.Fatal("accepted changed count")
	}
}

// The exported capacity fact must still describe the header passed to
// the runtime after lowering. A surviving expression elsewhere in the
// body cannot justify a different transfer.
func TestResultCapacityAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	syms := types.NewPkg("result.capacity", "capacity")
	typ := types.NewSlice(types.Types[types.TUINT8])
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, typ)})
	fn := ir.NewFunc(pos, pos, syms.Lookup("prefix"), sig)
	x := ir.NewNameAt(pos, syms.Lookup("x"), typ)
	v := ir.NewNameAt(pos, syms.Lookup("v"), typ)
	for _, n := range []*ir.Name{x, v} {
		n.Class, n.Curfn = ir.PAUTO, fn
		fn.Dcl = append(fn.Dcl, n)
	}
	view := ir.NewSliceExpr(pos, ir.OSLICE3, x, nil, ir.NewInt(pos, 1), ir.NewInt(pos, 2))
	view.SetType(typ)
	as := ir.NewAssignStmt(pos, v, view)
	as.Def, v.Defn = true, as
	helper := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipReturnSlice"), types.NewSignature(nil, nil, nil))
	transfer := ir.NewCallExpr(pos, ir.OCALLFUNC, helper.Nname, ir.Nodes{v, ir.NewInt(pos, 0), ir.NewUintptr(pos, 1)})
	transfer.SetType(typ)
	fn.Body = ir.Nodes{as, ir.NewReturnStmt(pos, ir.Nodes{transfer})}
	fact := ir.OwnershipSummary{Result: ownedSliceResult, SliceResults: []ir.OwnershipSliceResult{{ExplicitCap: true}}}
	pkg := ir.NewPackage(true)
	if !verifySliceResults(pkg, fn, fact) {
		t.Fatal("rejected full slice")
	}
	transfer.Args[0] = x
	if verifySliceResults(pkg, fn, fact) {
		t.Fatal("accepted transfer of original header")
	}
	transfer.Args[0] = v
	view.SetOp(ir.OSLICE)
	view.Max = nil
	if verifySliceResults(pkg, fn, fact) {
		t.Fatal("accepted two-index slice")
	}
}

// The data and both static error fields have identical Go types. Only
// the original projections of this call may supply these bindings.
func TestTextFrameInitializer(t *testing.T) {
	initReleaseTestTypes()
	saved := typecheck.Target
	defer func() { typecheck.Target = saved }()
	typecheck.Target = ir.NewPackage(true)
	pos := src.NoXPos
	pkg := types.NewPkg("text.frame", "frame")
	str := types.Types[types.TSTRING]
	arg := types.NewField(pos, pkg.Lookup("input"), str)
	fields := []*types.Field{types.NewField(pos, nil, str), types.NewField(pos, nil, str), types.NewField(pos, nil, str)}
	sig := types.NewSignature(nil, []*types.Field{arg}, fields)
	leaf := ir.NewFunc(pos, pos, pkg.Lookup("Next"), sig)
	caller := ir.NewFunc(pos, pos, pkg.Lookup("caller"), types.NewSignature(nil, nil, nil))
	for _, change := range []string{"borrow", "owner", "missing owner", "status", "defer", "destination", "parent", "escaped", "missing source"} {
		t.Run(change, func(t *testing.T) {
			fact := ir.OwnershipSummary{Result: stringViewResult, ErrorResult: true}
			input := ir.NewNameAt(pos, pkg.Lookup("s"), str)
			input.Class, input.Curfn = ir.PAUTO, caller
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, leaf.Nname, ir.Nodes{input})
			call.SetType(sig.ResultsTuple())
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{call})
			inner.Def = true
			outer := ir.NewAssignListStmt(pos, ir.OAS2, nil, nil)
			outer.Def = true
			for i := range fields {
				tmp := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), str)
				tmp.SetAutoTemp(true)
				tmp.Class, tmp.Curfn, tmp.Defn = ir.PAUTO, caller, inner
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, tmp))
				inner.Lhs.Append(tmp)
				dst := ir.NewNameAt(pos, pkg.LookupNum("dst", i), str)
				dst.Class, dst.Curfn, dst.Defn = ir.PAUTO, caller, outer
				outer.Lhs.Append(dst)
				outer.Rhs.Append(tmp)
			}
			holder := ir.InitExpr(ir.Nodes{inner}, inner.Lhs[0])
			outer.Rhs[0] = holder
			a := fixedAudit{viewCaller: caller, tuple: outer}
			parent := outer
			data := outer.Lhs[0].(*ir.Name)
			switch change {
			case "owner", "missing owner":
				fact.Result = freshResult
				if change == "owner" {
					a.textTuples = map[ir.Node][]*ir.Name{outer: {data}}
				}
			case "status":
				outer.Rhs[1], outer.Rhs[2] = outer.Rhs[2], outer.Rhs[1]
			case "defer":
				call.GoDefer = true
			case "destination":
				data.Defn = nil
			case "parent":
				parent = inner
			case "escaped":
				inner.Lhs[0].(*ir.Name).SetEsc(ir.EscHeap)
			case "missing source":
				call.Args = nil
			}
			saveSummary(typecheck.Target, leaf, fact)
			want := change == "borrow" || change == "owner"
			if a.frameInitializer(inner, holder, parent) != want {
				t.Fatalf("wrong frame initializer verdict, want %t", want)
			}
		})
	}
}
