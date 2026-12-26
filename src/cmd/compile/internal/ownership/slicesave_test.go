// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Construct lowered IR directly. A branch can omit a transfer, split the
// copy from its clear, or drop the wrong allocation before a shared exit.
func FuzzSliceSave(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	names := types.NewPkg("save.slice", "audit")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, names.Lookup("host"), sig)
	local := func(id string, t *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, names.Lookup(id), t)
		x.Class, x.Curfn = ir.PAUTO, fn
		x.SetAutoTemp(true)
		return x
	}
	elem := types.Types[types.TUINT8]
	owner := local("s", types.NewSlice(elem))
	arg := local("arg", owner.Type())
	view := local("view", owner.Type())
	view.SetAutoTemp(false)
	bind := ir.NewAssignStmt(pos, view, owner)
	bind.Def = true
	view.Defn = bind
	child := local("child", owner.Type())
	child.SetAutoTemp(false)
	sub := ir.NewAssignStmt(pos, child, view)
	sub.Def = true
	child.Defn = sub
	read := ir.NewUnaryExpr(pos, ir.OCLEAR, child)
	owner.SetAutoTemp(false)
	base := types.NewField(pos, names.Lookup("base"), types.NewPtr(elem))
	size := types.NewField(pos, names.Lookup("bytes"), types.Types[types.TUINTPTR])
	storage := types.NewStruct([]*types.Field{base, size})
	record, slot := local("record", storage), local("slot", storage)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFree"), sig)
	drop := func(x *ir.Name) *ir.IfStmt {
		field := func(f *types.Field) *ir.SelectorExpr {
			v := ir.NewSelectorExpr(pos, ir.ODOT, x, f.Sym)
			v.Selection = f
			v.SetType(f.Type)
			return v
		}
		addr := field(base)
		test := ir.NewBinaryExpr(pos, ir.ONE, addr, ir.NewNilExpr(pos, addr.Type()))
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{addr, field(size)})
		return ir.NewIfStmt(pos, test, ir.Nodes{call}, nil)
	}
	grow := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{owner, ir.NewInt(pos, 1)})
	grow.SetType(owner.Type())
	unsafeGrow := ir.NewCallExpr(pos, ir.OAPPEND, nil, ir.Nodes{owner, ir.NewInt(pos, 2)})
	unsafeGrow.SetType(owner.Type())
	pkg := ir.NewPackage(true)
	pkg.OwnershipAppends = map[*ir.CallExpr]*ir.Name{grow: record, unsafeGrow: record}
	pkg.OwnershipRetainedAppends = map[*ir.CallExpr]bool{grow: true}
	pkg.OwnershipSliceSaves = map[*ir.Func]map[*ir.Name]ir.OwnershipSliceSave{fn: nil}
	hidden := drop(slot)
	hidden.Body[0].(*ir.CallExpr).KeepAlive = []*ir.Name{owner}
	ops := map[byte]ir.Node{
		't': ir.NewAssignStmt(pos, slot, record),
		'c': ir.NewAssignStmt(pos, record, nil),
		'o': drop(record),
		's': drop(slot),
		'g': ir.NewAssignStmt(pos, owner, grow),
		'u': ir.NewAssignStmt(pos, owner, unsafeGrow),
		'h': hidden,
		'x': ir.NewAssignStmt(pos, local("other", storage), record),
	}
	decode := func(input string) ir.Nodes {
		var body ir.Nodes
		for i := range len(input) {
			if op := ops[input[i]]; op != nil {
				body.Append(op)
			} else {
				body.Append(hidden)
			}
		}
		return body
	}
	valid := func(path string) bool {
		if !strings.HasPrefix(path, "tc") || strings.Count(path, "s") != 1 || strings.Count(path, "o") != 1 {
			return false
		}
		for i := 2; i < len(path); i++ {
			switch path[i] {
			case 's', 'o':
			case 'r':
				if strings.Contains(path[:i], "s") {
					return false
				}
			case 'g':
				if strings.ContainsAny(path[:i], "so") {
					return false
				}
			default:
				return false
			}
		}
		return true
	}
	makeBody := func(dst *ir.Name, capture ir.Node, body ...ir.Node) {
		pkg.OwnershipSliceSaves[fn] = map[*ir.Name]ir.OwnershipSliceSave{dst: {Owner: owner, Record: record, Slot: slot}}
		fn.Body = ir.Nodes{
			ir.NewAssignStmt(pos, slot, nil),
			ir.NewAssignStmt(pos, owner, nil),
			ir.NewAssignStmt(pos, record, nil),
			capture,
		}
		fn.Body.Append(body...)
	}
	// A child can survive its parent header. The owner's release
	// does not retire the saved array, but the slot's release does.
	for _, tc := range []struct {
		first, second byte
		valid         bool
	}{
		{'o', 's', true}, {'s', 'o', false},
	} {
		makeBody(view, bind, ops['t'], ops['c'], sub, ops['g'], ops[tc.first], read, ops[tc.second])
		if got := verifySliceSaves(pkg, fn); got != tc.valid {
			f.Fatalf("derived view after %c: got %t, want %t", tc.first, got, tc.valid)
		}
	}
	// Re-enter with a previously saved generation. Every path must
	// retire it under the new record's guard, then disarm that record.
	// A descendant from the previous iteration cannot be reused.
	for _, tc := range []struct {
		name            string
		guard           *ir.Name
		transfer, after string
		valid           bool
	}{
		{"refresh", record, "stc", "vgr", true},
		{"no growth", record, "stc", "vr", true},
		{"wrong guard", slot, "stc", "vgr", false},
		{"wrong release", record, "otc", "vgr", false},
		{"missing release", record, "tc", "vgr", false},
		{"overwrite", record, "tsc", "vgr", false},
		{"duplicate release", record, "sstc", "vgr", false},
		{"hidden operand", record, "htc", "vgr", false},
		{"clear first", record, "sct", "vgr", false},
		{"missing clear", record, "st", "vgr", false},
		{"unverified append", record, "stc", "vur", false},
		{"stale descendant", record, "stc", "grv", false},
		{"unguarded transfer", record, "stc", "tcvgr", false},
	} {
		ops['v'], ops['r'] = sub, read
		refresh := ir.NewIfStmt(pos, drop(tc.guard).Cond, decode(tc.transfer), nil)
		body := append(ir.Nodes{bind, refresh}, decode(tc.after)...)
		loop := ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, body, false)
		makeBody(view, loop, ops['s'], ops['o'])
		if got := verifySliceSaves(pkg, fn); got != tc.valid {
			f.Fatalf("loop %s: got %t, want %t", tc.name, got, tc.valid)
		}
	}
	// A second binding of the same slot must invalidate every earlier
	// reader after a possible growth, including the child of a dead name.
	sibling := local("sibling", owner.Type())
	sibling.SetAutoTemp(false)
	next := ir.NewAssignStmt(pos, sibling, owner)
	next.Def = true
	sibling.Defn = next
	refresh := func() ir.Node {
		return ir.NewIfStmt(pos, drop(record).Cond, decode("stc"), nil)
	}
	ops['b'] = next
	ops['f'] = refresh()
	ops['a'] = ir.NewUnaryExpr(pos, ir.OCLEAR, view)
	for _, tc := range []struct {
		path string
		want bool
	}{
		{"vbfgra", true},  // same array when the sibling is bound
		{"vgrabf", true},  // all old readers finish before replacement
		{"vgbfr", false},  // child remains live
		{"vgbfa", false},  // direct reader remains live
		{"gbfvr", false},  // late projection from stale view
		{"vbgr", false},   // missing refresh
		{"vfbgr", false},  // refresh before binding
		{"vbffgr", false}, // two refreshes
	} {
		body := append(ir.Nodes{bind, refresh()}, decode(tc.path)...)
		loop := ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, body, false)
		makeBody(view, loop, ops['s'], ops['o'])
		pkg.OwnershipSliceSaves[fn][sibling] = pkg.OwnershipSliceSaves[fn][view]
		if got := verifySliceSaves(pkg, fn); got != tc.want {
			f.Fatalf("shared slot %q: got %t, want %t", tc.path, got, tc.want)
		}
	}
	delete(ops, 'a')
	delete(ops, 'b')
	delete(ops, 'f')
	delete(ops, 'v')
	for _, input := range [][3]string{
		{"tc", "tcg", "rso"}, {"tc", "t", "rso"}, {"tc", "ct", "rso"}, {"tc", "tc", "gros"},
		{"tcr", "tcg", "so"}, {"tcg", "tcu", "rso"}, {"tcr", "tcs", "ro"}, {"tc", "tc", "rho"},
		{"tcx", "tc", "so"}, {"tcs", "tc", "gro"}, {"tco", "tc", "gso"}, {"tcs", "tc", "so"},
	} {
		f.Add(input[0], input[1], input[2])
	}
	f.Fuzz(func(t *testing.T, left, right, tail string) {
		if len(left)+len(right)+len(tail) > 32 {
			return
		}
		// A clear at a join is never paired with one unique copy.
		want := left != "t" && right != "t" && valid(left+tail) && valid(right+tail)
		check := func(dst *ir.Name, capture ir.Node) {
			ops['r'] = ir.NewUnaryExpr(pos, ir.OCLEAR, dst)
			makeBody(dst, capture, ir.NewIfStmt(pos, ir.NewBool(pos, true), decode(left), decode(right)))
			fn.Body.Append(decode(tail)...)
			if got := verifySliceSaves(pkg, fn); got != want {
				t.Fatalf("%v branches %q and %q, tail %q: got %t, want %t", dst, left, right, tail, got, want)
			}
		}
		check(arg, ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{arg}, ir.Nodes{owner}))
		check(view, bind)
	})
}
