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

func TestSnapshotAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	str := types.Types[types.TSTRING]
	pkg := types.NewPkg("snapshot.test", "snapshot")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, str)}))
	defs := make(snapshotDefs)
	name := func(s string) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), str)
		x.Curfn, x.Class = fn, ir.PAUTO
		return x
	}
	declare := func(s string, v ir.Node) *ir.Name {
		x := name(s)
		as := ir.NewAssignStmt(pos, x, v)
		as.Def = true
		x.Defn = as
		defs[x] = as
		return x
	}
	create := func(s string) *ir.Name {
		v := ir.NewAddStringExpr(pos, ir.Nodes{ir.NewString(pos, s), ir.NewString(pos, s)})
		v.SetType(str)
		return declare(s, v)
	}
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFreeString"),
		types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, str)}, nil))
	drop := func(v ir.Node) ir.Node { return ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{v}) }
	loop := func(body ...ir.Node) ir.Node { return ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, body, false) }
	branch := func(a, b ir.Nodes) ir.Node { return ir.NewIfStmt(pos, ir.NewBool(pos, true), a, b) }
	a, b, c := create("a"), create("b"), create("c")
	alias := declare("copy", b)
	view := ir.NewSliceExpr(pos, ir.OSLICESTR, b, ir.NewInt(pos, 1), nil, nil)
	view.SetType(str)
	sub := declare("sub", view)
	list := ir.NewNameAt(pos, pkg.Lookup("parts"), types.NewSlice(str))
	list.Curfn, list.Class = fn, ir.PAUTO
	fn.Dcl = append(fn.Dcl, list)
	pack := ir.NewAssignStmt(pos, list, ir.NewCompLitExpr(pos, ir.OSLICELIT, list.Type(), ir.Nodes{a, sub}))
	pack.Def = true
	list.Defn = pack
	// The receiver is the only operand after the drop. Its two
	// fields borrow different snapshots, one through a direct slice.
	record := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Cursor")))
	first := types.NewField(pos, pkg.Lookup("first"), str)
	second := types.NewField(pos, pkg.Lookup("second"), str)
	record.SetUnderlying(types.NewStruct([]*types.Field{first, second}))
	types.CalcSize(record)
	cursor := ir.NewNameAt(pos, pkg.Lookup("cursor"), record.PtrTo())
	cursor.Curfn, cursor.Class = fn, ir.PAUTO
	lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, record, ir.Nodes{ir.NewStructKeyExpr(pos, first, a), ir.NewStructKeyExpr(pos, second, view)})
	lit.SetTypecheck(1)
	ptr := ir.NewAddrExpr(pos, lit)
	ptr.SetType(cursor.Type())
	bind := ir.NewAssignStmt(pos, cursor, ptr)
	bind.Def = true
	cursor.Defn = bind
	fn.Dcl = append(fn.Dcl, cursor)
	readAlias := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{alias})
	readCursor := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{cursor})
	readList := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{list})
	header := func(s string, source ir.Node) *ir.Name {
		v := ir.NewNameAt(pos, pkg.Lookup(s), list.Type())
		v.Curfn, v.Class = fn, ir.PAUTO
		as := ir.NewAssignStmt(pos, v, source)
		as.Def = true
		v.Defn = as
		return v
	}
	static := header("static", ir.NewCompLitExpr(pos, ir.OSLICELIT, list.Type(), ir.Nodes{ir.NewString(pos, "literal")}))
	fn.Dcl = append(fn.Dcl, static)
	readStatic := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{static})
	head := header("head", ir.NewSliceExpr(pos, ir.OSLICE, list, nil, ir.NewInt(pos, 1), nil))
	copyHead := header("copyHead", head)
	tail := header("tail", ir.NewSliceExpr(pos, ir.OSLICE, copyHead, ir.NewInt(pos, 1), ir.NewInt(pos, 2), nil))
	// The declaration table need not be in execution order.
	fn.Dcl = append([]*ir.Name{tail, copyHead, head}, fn.Dcl...)
	readTail := ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{tail})
	tmp := name("tmp")
	tmp.SetAutoTemp(true)
	save := ir.NewAssignStmt(pos, tmp, alias)
	ret := ir.NewReturnStmt(pos, ir.Nodes{tmp})
	end := ir.NewReturnStmt(pos, nil)
	overwrite := func(x *ir.Name) ir.Node {
		return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{ir.BlankNode, x}, ir.Nodes{ir.NewInt(pos, 0), ir.NewString(pos, "")})
	}
	ch := ir.NewNameAt(pos, pkg.Lookup("ch"), types.NewChan(str, types.Cboth))
	ch.Curfn, ch.Class = fn, ir.PPARAM
	receive := ir.NewUnaryExpr(pos, ir.ORECV, ch)
	receive.SetType(str)
	choose := ir.NewSelectStmt(pos, []*ir.CommClause{
		ir.NewCommStmt(pos, ir.NewAssignStmt(pos, tmp, receive), nil),
		ir.NewCommStmt(pos, nil, nil),
	})
	values := ir.NewCompLitExpr(pos, ir.OSLICELIT, list.Type(), ir.Nodes{ir.NewString(pos, "x")})
	replace := ir.NewRangeStmt(pos, ir.BlankNode, alias, values, nil, false)
	extend := ir.NewAssignOpStmt(pos, ir.OADD, b, ir.NewString(pos, "x"))

	// Reconstruct just the outgoing transfer from the frame epilogue.
	// Only storage with a known acquisition can leave this frame.
	t.Run("frame result", func(t *testing.T) {
		audit := fixedAudit{viewCaller: fn, containers: map[ir.Node]*ir.Name{defs[b]: b}}
		for _, tc := range []struct {
			name string
			body ir.Nodes
			want *ir.Name
		}{
			{"whole alias", ir.Nodes{save, drop(a)}, b},
			{"missing store", nil, nil},
			{"view", ir.Nodes{ir.NewAssignStmt(pos, tmp, sub)}, nil},
			{"foreign storage", ir.Nodes{ir.NewAssignStmt(pos, tmp, c)}, nil},
			{"overwritten", ir.Nodes{save, ir.NewAssignStmt(pos, tmp, ir.NewString(pos, ""))}, nil},
		} {
			if got := audit.returnedSnapshot(ret, tc.body, 0); got != tc.want {
				t.Errorf("%s: got %v, want %v", tc.name, got, tc.want)
			}
		}
	})

	t.Run("independent results", func(t *testing.T) {
		original := fn.Type()
		defer fn.Nname.SetType(original)
		fields := textResults{types.NewField(pos, nil, str), types.NewField(pos, nil, str)}
		fn.Nname.SetType(types.NewSignature(nil, nil, fields))
		second := name("second")
		second.SetAutoTemp(true)
		saveA := ir.NewAssignStmt(pos, tmp, a)
		saveB := ir.NewAssignStmt(pos, second, b)
		pair := ir.NewReturnStmt(pos, ir.Nodes{tmp, second})
		for _, tc := range []struct {
			name  string
			body  ir.Nodes
			valid bool
		}{
			{"pair", ir.Nodes{saveA, saveB, pair}, true},
			{"same allocation", ir.Nodes{saveA, ir.NewAssignStmt(pos, second, a), drop(b), pair}, false},
			{"same destination", ir.Nodes{saveA, ir.NewAssignStmt(pos, tmp, b), pair}, false},
			{"repeated result", ir.Nodes{saveA, saveB, ir.NewReturnStmt(pos, ir.Nodes{tmp, tmp})}, false},
			{"missing result", ir.Nodes{saveA, saveB, ret}, false},
			{"lost store", ir.Nodes{saveA, saveB, ir.NewReturnStmt(pos, ir.Nodes{tmp, ir.NewString(pos, "")})}, false},
			{"replaced first", ir.Nodes{saveA, saveB, overwrite(tmp), pair}, false},
			{"replaced second", ir.Nodes{saveA, saveB, overwrite(second), pair}, false},
			{"freed first", ir.Nodes{saveA, saveB, drop(a), pair}, false},
			{"freed second", ir.Nodes{saveA, saveB, drop(b), pair}, false},
			{"branch", ir.Nodes{saveA, branch(ir.Nodes{saveB}, nil), pair}, false},
		} {
			fn.Body = append(ir.Nodes{defs[a], defs[b]}, tc.body...)
			if problem := verifySnapshots(fn, defs, nil, fields); (problem == "") != tc.valid {
				t.Errorf("%s: %q, want valid %v", tc.name, problem, tc.valid)
			}
		}
	})

	guarded := func(nested bool, cleanup ...ir.Node) ir.Node {
		cond := ir.NewBinaryExpr(pos, ir.OEQ, ir.NewInt(pos, 0), ir.NewInt(pos, 0))
		cond.SetType(types.Types[types.TBOOL])
		stmt := ir.NewAssignStmt(pos, ir.BlankNode, cond)
		init := ir.Nodes{branch(append(cleanup, end), nil)}
		if nested {
			cond.SetInit(init)
			stmt.Y = ir.NewLogicalExpr(pos, ir.OANDAND, ir.NewBool(pos, true), cond)
		} else {
			stmt.SetInit(init)
		}
		return stmt
	}
	rotate := func(x, y *ir.Name) ir.Node {
		return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{y, x})
	}
	over := func(input ir.Node, body ...ir.Node) ir.Node {
		return ir.NewRangeStmt(pos, nil, nil, input, body, false)
	}
	stop := ir.NewBranchStmt(pos, ir.OBREAK, nil)
	next := ir.NewBranchStmt(pos, ir.OCONTINUE, nil)
	early := drop(b)
	mismatch := drop(a)
	drops := map[ir.Node]*ir.Name{early: b, mismatch: b}
	for _, tc := range []struct {
		name           string
		body           ir.Nodes
		returns, valid bool
	}{
		{"rotate", ir.Nodes{defs[a], defs[b], rotate(a, b), drop(b), drop(a)}, false, true},
		{"rotate after loan", ir.Nodes{defs[a], defs[b], defs[alias], readAlias, rotate(a, b), drop(b), drop(a)}, false, true},
		{"rotate before loan", ir.Nodes{defs[a], defs[b], rotate(a, b), defs[alias], readAlias, drop(b), drop(a)}, false, true},
		{"rotate across loan", ir.Nodes{defs[a], defs[b], defs[alias], rotate(a, b), readAlias, drop(b), drop(a)}, false, false},
		{"rotate in branch", ir.Nodes{defs[a], defs[b], defs[alias], branch(ir.Nodes{rotate(a, b)}, nil), readAlias, drop(b), drop(a)}, false, false},
		{"rotate in loop", ir.Nodes{defs[a], defs[b], defs[alias], loop(readAlias, rotate(a, b)), drop(b), drop(a)}, false, false},
		{"rotate past list", ir.Nodes{defs[a], defs[b], defs[sub], pack, rotate(a, b), readList, drop(b), drop(a)}, false, false},
		{"range exit", ir.Nodes{defs[a], defs[b], over(a, rotate(a, b), stop), drop(b), drop(a)}, false, true},
		{"range next", ir.Nodes{defs[a], defs[b], over(a, rotate(a, b), next), drop(b), drop(a)}, false, false},
		{"range continue before swap", ir.Nodes{defs[a], defs[b], over(a, branch(ir.Nodes{next}, nil), rotate(a, b), stop), drop(b), drop(a)}, false, true},
		{"range nested", ir.Nodes{defs[a], defs[b], over(a, loop(rotate(a, b), stop)), drop(b), drop(a)}, false, false},
		{"range list", ir.Nodes{defs[a], defs[b], defs[sub], pack, over(list, rotate(a, b)), drop(b), drop(a)}, false, false},
		{"range alias", ir.Nodes{defs[a], defs[b], defs[sub], over(sub, rotate(a, b)), drop(b), drop(a)}, false, false},
		{"range independent", ir.Nodes{defs[a], defs[b], defs[c], over(c, rotate(a, b)), drop(c), drop(b), drop(a)}, false, true},
		{"rotate a view", ir.Nodes{defs[a], defs[b], defs[sub], rotate(a, sub), drop(b), drop(a)}, false, false},
		{"rotate after drop", ir.Nodes{defs[a], defs[b], drop(b), rotate(a, b), drop(a)}, false, false},
		{"rotate after transfer", ir.Nodes{defs[a], defs[b], defs[alias], save, rotate(a, b), drop(a), ret}, true, false},
		{"static list after release", ir.Nodes{static.Defn, defs[a], drop(a), readStatic}, false, true},
		{"released list element", ir.Nodes{defs[a], defs[b], defs[sub], pack, drop(b), readList, drop(a)}, false, false},
		{"missing binding", ir.Nodes{defs[b], readAlias, drop(b)}, false, false},
		{"early read", ir.Nodes{defs[b], readAlias, defs[alias], drop(b)}, false, false},
		{"missing transfer source", ir.Nodes{defs[b], save, ret}, true, false},
		{"conditional binding", ir.Nodes{defs[b], branch(ir.Nodes{defs[alias]}, nil), readAlias, drop(b)}, false, false},
		{"conditional read", ir.Nodes{defs[b], branch(ir.Nodes{defs[alias], readAlias}, nil), drop(b)}, false, true},
		{"loop binding", ir.Nodes{loop(defs[b], defs[alias], readAlias, drop(b))}, false, true},
		{"loop invariant", ir.Nodes{defs[b], defs[alias], loop(readAlias), drop(b)}, false, true},
		{"previous iteration", ir.Nodes{loop(defs[b], readAlias, defs[alias], drop(b))}, false, false},
		{"zero iterations", ir.Nodes{defs[b], loop(defs[alias]), readAlias, drop(b)}, false, false},
		{"missing record", ir.Nodes{defs[a], defs[b], readCursor, drop(b), drop(a)}, false, false},
		{"missing list", ir.Nodes{defs[a], defs[b], readList, drop(b), drop(a)}, false, false},
		{"missing list view", ir.Nodes{defs[a], defs[b], defs[sub], pack, head.Defn, tail.Defn, readTail, drop(b), drop(a)}, false, false},
		{"cursor fields", ir.Nodes{defs[a], defs[b], bind, readCursor, drop(b), drop(a)}, false, true},
		{"expired cursor view", ir.Nodes{defs[a], defs[b], bind, drop(b), readCursor, drop(a)}, false, false},
		{"expired cursor field", ir.Nodes{defs[b], defs[a], bind, drop(a), readCursor, drop(b)}, false, false},
		{"cursor loop", ir.Nodes{loop(defs[a], defs[b], bind, readCursor, drop(b), drop(a))}, false, true},
		{"expired cursor branch", ir.Nodes{defs[a], defs[b], bind, drop(b), branch(ir.Nodes{readCursor}, nil), drop(a)}, false, false},
		{"list view", ir.Nodes{defs[a], defs[b], defs[sub], pack, head.Defn, copyHead.Defn, tail.Defn, readTail, drop(b), drop(a)}, false, true},
		{"expired list view", ir.Nodes{defs[a], defs[b], defs[sub], pack, head.Defn, copyHead.Defn, tail.Defn, drop(b), readTail, drop(a)}, false, false},
		{"list read", ir.Nodes{defs[a], defs[b], defs[sub], pack, readList, drop(b), drop(a)}, false, true},
		{"expired list element", ir.Nodes{defs[a], defs[b], defs[sub], pack, drop(b), readList, drop(a)}, false, false},
		{"guard", ir.Nodes{defs[a], guarded(false, drop(a)), drop(a)}, false, true},
		{"lost in guard", ir.Nodes{defs[a], guarded(false), drop(a)}, false, false},
		{"nested guard", ir.Nodes{defs[a], guarded(true, drop(a)), drop(a)}, false, true},
		{"lost in nested guard", ir.Nodes{defs[a], guarded(true), drop(a)}, false, false},
		{"repeated in guard", ir.Nodes{defs[a], guarded(false, drop(a), drop(a)), drop(a)}, false, false},
		{"branch", ir.Nodes{defs[a], branch(ir.Nodes{drop(a), end}, nil), drop(a)}, false, true},
		{"backedge", ir.Nodes{loop(defs[a], drop(a))}, false, true},
		{"transfer middle", ir.Nodes{defs[a], defs[b], defs[c], defs[alias], save, drop(c), drop(a), ret}, true, true},
		{"retire middle", ir.Nodes{defs[a], defs[b], defs[c], early, drop(c), drop(a)}, false, true},
		{"retire loop", ir.Nodes{defs[a], loop(defs[b], defs[c], early, drop(c)), drop(a)}, false, true},
		{"retire one path", ir.Nodes{defs[a], defs[b], defs[c], branch(ir.Nodes{early}, nil), drop(c), drop(a)}, false, false},
		{"retire then read alias", ir.Nodes{defs[b], defs[alias], defs[c], early, readAlias, drop(c)}, false, false},
		{"retire then read field", ir.Nodes{defs[a], defs[b], bind, defs[c], early, readCursor, drop(c), drop(a)}, false, false},
		{"retire then transfer", ir.Nodes{defs[b], defs[alias], defs[c], early, save, drop(c), ret}, true, false},
		{"retire moved", ir.Nodes{defs[b], defs[alias], defs[c], save, early, drop(c), ret}, true, false},
		{"retire wrong name", ir.Nodes{defs[a], defs[b], mismatch, drop(b)}, false, false},
		{"retire twice", ir.Nodes{defs[b], defs[c], early, drop(c), drop(b)}, false, false},
		{"wrong order", ir.Nodes{defs[a], defs[b], drop(a), drop(b)}, false, false},
		{"forgotten", ir.Nodes{defs[a], end}, false, false},
		{"duplicate", ir.Nodes{defs[a], drop(a), drop(a)}, false, false},
		{"after drop", ir.Nodes{defs[b], drop(b), defs[alias]}, false, false},
		{"drop view", ir.Nodes{defs[b], defs[sub], drop(sub)}, false, false},
		{"drop expression", ir.Nodes{defs[b], drop(view)}, false, false},
		{"lost on branch", ir.Nodes{defs[a], branch(ir.Nodes{drop(a)}, nil)}, false, false},
		{"lost on backedge", ir.Nodes{loop(defs[a])}, false, false},
		{"moved and dropped", ir.Nodes{defs[b], defs[alias], save, drop(b), ret}, true, false},
		{"moved view", ir.Nodes{defs[b], defs[sub], ir.NewAssignStmt(pos, tmp, sub), ret}, true, false},
		{"overwritten", ir.Nodes{defs[b], defs[alias], save, ir.NewAssignStmt(pos, tmp, ir.NewString(pos, "")), ret}, true, false},
		{"other destination", ir.Nodes{defs[b], defs[alias], save, overwrite(name("other")), ret}, true, true},
		{"overwritten in parallel", ir.Nodes{defs[b], defs[alias], save, overwrite(tmp), ret}, true, false},
		{"overwritten on branch", ir.Nodes{defs[b], defs[alias], save, branch(ir.Nodes{overwrite(tmp)}, nil), ret}, true, false},
		{"overwritten in initializer", ir.Nodes{defs[b], defs[alias], save, guarded(true, overwrite(tmp), ret), ret}, true, false},
		{"overwritten by receive", ir.Nodes{defs[b], defs[alias], save, choose, ret}, true, false},
		{"overwritten view", ir.Nodes{defs[b], defs[alias], replace, drop(b)}, false, false},
		{"compound write", ir.Nodes{defs[b], extend, drop(b)}, false, false},
		{"wrong result", ir.Nodes{defs[b], defs[alias], save, ir.NewReturnStmt(pos, ir.Nodes{alias})}, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn.Body = tc.body
			var text textResults
			if tc.returns {
				text = fn.Type().Results()
			}
			if problem := verifySnapshots(fn, defs, drops, text); (problem == "") != tc.valid {
				t.Errorf("valid=%v, got %q", tc.valid, problem)
			}
		})
	}
}

// Each field borrows one of four snapshots or a static string. Vary
// the view shape, the number of retired snapshots and the control
// flow around a method use. The oracle only needs the largest root
// index. It does not walk the declarations or use the compiler's CFG.
func FuzzTextRecordLifetimes(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("textloan.test", "textloan")
	str := types.Types[types.TSTRING]
	record := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Record")))
	var fields []*types.Field
	for _, s := range []string{"a", "b", "c", "d"} {
		fields = append(fields, types.NewField(pos, pkg.Lookup(s), str))
	}
	record.SetUnderlying(types.NewStruct(fields))
	types.CalcSize(record)
	mixed := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Mixed")))
	buffer := types.NewField(pos, pkg.Lookup("buf"), types.NewSlice(types.Types[types.TUINT8]))
	var mixedFields []*types.Field
	for _, field := range fields {
		mixedFields = append(mixedFields, types.NewField(pos, field.Sym, str))
	}
	mixed.SetUnderlying(types.NewStruct(append(mixedFields, buffer)))
	types.CalcSize(mixed)
	free := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipFreeString"),
		types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, str)}, nil))
	for _, seed := range []uint32{0, 0x03020100, 0x04040404, 0x03030303, 0x14233201, 0x29290201} {
		for live := range byte(5) {
			f.Add(seed, live, live)
		}
	}
	f.Fuzz(func(t *testing.T, layout uint32, keep, shape uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), types.NewSignature(nil, nil, nil))
		declare := func(name string, typ *types.Type, v ir.Node) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Curfn, x.Class = fn, ir.PAUTO
			as := ir.NewAssignStmt(pos, x, v)
			as.Def = true
			x.Defn = as
			fn.Dcl = append(fn.Dcl, x)
			fn.Body = append(fn.Body, as)
			return x
		}
		defs := make(snapshotDefs)
		var roots, aliases []*ir.Name
		for _, s := range []string{"one", "two", "three", "four"} {
			v := ir.NewAddStringExpr(pos, ir.Nodes{ir.NewString(pos, s), ir.NewString(pos, s)})
			v.SetType(str)
			x := declare(s, str, v)
			y := declare(s+"Copy", str, x)
			defs[x], defs[y] = x.Defn, y.Defn
			roots = append(roots, x)
			aliases = append(aliases, y)
		}
		typ, headers := record, fields
		if shape&1 != 0 {
			typ, headers = mixed, mixedFields
		}
		var items ir.Nodes
		required := 0
		for _, field := range headers {
			code := byte(layout)
			layout >>= 8
			i := int(code % 5)
			var value ir.Node = ir.NewString(pos, "fixed")
			if i < len(roots) {
				required = max(required, i+1)
				value = roots[i]
				if code&16 != 0 {
					value = aliases[i]
				}
				if code&32 != 0 {
					tail := ir.NewSliceExpr(pos, ir.OSLICESTR, value, ir.NewInt(pos, 1), nil, nil)
					tail.SetType(str)
					value = tail
				}
			}
			items = append(items, ir.NewStructKeyExpr(pos, field, value))
		}
		lit := ir.NewCompLitExpr(pos, ir.OSTRUCTLIT, typ, items)
		lit.SetTypecheck(1)
		ptr := ir.NewAddrExpr(pos, lit)
		ptr.SetType(typ.PtrTo())
		cursor := declare("cursor", ptr.Type(), ptr)
		var use ir.Node = ir.NewCallExpr(pos, ir.OPRINT, nil, ir.Nodes{cursor})
		switch shape % 3 {
		case 1:
			use = ir.NewIfStmt(pos, ir.NewBool(pos, true), ir.Nodes{use}, nil)
		case 2:
			use = ir.NewForStmt(pos, nil, ir.NewBool(pos, true), nil, ir.Nodes{use}, false)
		}
		live := int(keep % 5)
		for i := len(roots); i >= 0; i-- {
			if i == live {
				fn.Body = append(fn.Body, use)
			}
			if i != 0 {
				fn.Body = append(fn.Body, ir.NewCallExpr(pos, ir.OCALLFUNC, free.Nname, ir.Nodes{roots[i-1]}))
			}
		}
		if problem := verifySnapshots(fn, defs, nil, nil); (problem == "") != (live >= required) {
			t.Fatalf("live=%d, required=%d, verification=%q", live, required, problem)
		}
	})
}

// Compare cached origins with an independent walk from each name.
// A view can precede its source in the declaration table. Missing
// sources and cycles must fail even when no read reaches them.
func FuzzSnapshotOrigins(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	str := types.Types[types.TSTRING]
	pkg := types.NewPkg("snapshot.origins", "origins")
	f.Add([]byte{0, 1, 2, 3})
	f.Add([]byte{2, 3, 4, 0, 2, 1})
	f.Add([]byte{0, 3, 2})
	f.Add([]byte{1})
	f.Add([]byte{0, 1, 4})
	f.Fuzz(func(t *testing.T, data []byte) {
		data = data[:min(64, len(data))]
		names := make([]*ir.Name, len(data)+1)
		for i := range names {
			names[i] = ir.NewNameAt(pos, pkg.Lookup("s"), str)
		}
		defs := make(snapshotDefs)
		for i, b := range data {
			var value ir.Node
			if b == 0 {
				v := ir.NewAddStringExpr(pos, ir.Nodes{ir.NewString(pos, "a"), ir.NewString(pos, "b")})
				v.SetType(str)
				value = v
			} else {
				value = names[min(int(b)-1, len(data))]
				if i%2 != 0 {
					view := ir.NewSliceExpr(pos, ir.OSLICESTR, value, ir.NewInt(pos, 0), nil, nil)
					view.SetType(str)
					value = view
				}
			}
			as := ir.NewAssignStmt(pos, names[i], value)
			as.Def = true
			names[i].Defn, defs[names[i]] = as, as
		}
		got, problem := defs.origins()
		for i := range data {
			j := i
			var seen uint64
			for {
				if j >= len(data) || seen&(1<<j) != 0 {
					if problem == "" {
						t.Fatalf("accepted invalid chain from %d in %v", i, data)
					}
					return
				}
				if data[j] == 0 {
					break
				}
				seen |= 1 << j
				j = int(data[j]) - 1
			}
			if problem == "" && got[names[i]] != names[j] {
				t.Fatalf("wrong origin for %d in %v, want %d", i, data, j)
			}
		}
		if problem != "" {
			t.Fatalf("rejected valid chains %v: %s", data, problem)
		}
	})
}

// Model a simultaneous store on numbered allocations. All live slots
// must still own distinct storage after applying the original inputs.
func FuzzSnapshotRotation(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	str := types.Types[types.TSTRING]
	pkg := types.NewPkg("rotate.snapshot", "rotation")
	var names [8]*ir.Name
	for i := range names {
		x := ir.NewNameAt(pos, pkg.LookupNum("s", i), str)
		x.Class = ir.PAUTO
		names[i] = x
	}
	f.Add([]byte{1, 16}, byte(3), byte(0))
	f.Add([]byte{1, 18, 32}, byte(7), byte(0))
	f.Add([]byte{1, 17}, byte(3), byte(0))
	f.Add([]byte{1, 16}, byte(1), byte(0))
	f.Add([]byte{1, 16, 35, 50}, byte(3), byte(12))
	f.Add([]byte{2, 16, 35, 49}, byte(3), byte(12))
	f.Fuzz(func(t *testing.T, ops []byte, live, static byte) {
		if len(ops) < 2 || len(ops) > len(names) {
			return
		}
		roots := make(map[*ir.Name]*ir.Name)
		var state dropState
		order := make(dropOrder)
		var slots [8]int
		for i, x := range names {
			slots[i] = i
			if static&(1<<i) != 0 {
				continue
			}
			roots[x] = x
			if live&(1<<i) != 0 {
				state.push(order, x)
			}
		}
		var lhs, rhs ir.Nodes
		var written [8]bool
		want := true
		for _, op := range ops {
			i, j := (op>>4)&7, op&7
			lhs.Append(names[i])
			rhs.Append(names[j])
			if written[i] || (live|static)&(1<<i) == 0 {
				want = false
			}
			slots[i] = int(j)
			written[i] = true
		}
		var seen [8]bool
		for i, id := range slots {
			if seen[id] || (static>>id)&1 != (static>>i)&1 {
				want = false
			}
			seen[id] = true
		}
		as := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		if got := state.snapshotRotation(as, order, roots); got != want {
			t.Fatalf("live=%08b ops=%x valid=%t, want %t", live, ops, got, want)
		}
	})
}
