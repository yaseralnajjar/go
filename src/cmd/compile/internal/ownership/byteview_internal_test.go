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

func TestByteViewProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.proof", "proof")
	str := types.Types[types.TSTRING]
	buf := types.NewSlice(types.Types[types.TUINT8])
	sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, str), types.NewField(pos, nil, str)}, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("other"), sig)
	for _, which := range []string{"valid", "target", "slot", "base", "scope", "bound", "conversion", "deferred", "sibling", "duplicate use", "duplicate proof", "missing call", "result retains", "missing summary"} {
		t.Run(which, func(t *testing.T) {
			caller := ir.NewFunc(pos, pos, pkg.Lookup("caller"), sig)
			b := ir.NewNameAt(pos, pkg.Lookup("b"), buf)
			b.Class, b.Curfn = ir.PAUTO, caller
			x := ir.NewSliceExpr(pos, ir.OSLICE, b, ir.NewInt(pos, 1), ir.NewInt(pos, 2), nil)
			x.SetType(buf)
			arg := ir.NewConvExpr(pos, ir.OBYTES2STR, str, x)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{arg, ir.NewString(pos, "x")})
			caller.Body = ir.Nodes{call}
			v, ok := byteViewSource(arg)
			if !ok {
				t.Fatal("invalid fixture")
			}
			v.Use, v.Target = call, fn
			views := []ir.OwnershipByteView{v}
			facts := map[*ir.Func]ir.OwnershipSummary{fn: {ReadOnly: []byte{3}}}
			switch which {
			case "target":
				call.Fun = other.Nname
			case "slot":
				v.Index = 1
				views[0] = v
			case "base":
				x.X = ir.NewNameAt(pos, pkg.Lookup("c"), buf)
			case "scope":
				b.Curfn = other
			case "bound":
				x.High = ir.NewInt(pos, 3)
			case "conversion":
				arg.SetOp(ir.OBYTES2STRTMP)
			case "deferred":
				call.GoDefer = true
			case "sibling":
				call.Args[1] = ir.NewCallExpr(pos, ir.OCALLFUNC, other.Nname, nil)
			case "duplicate use":
				caller.Body = append(caller.Body, ir.NewCallExpr(pos, ir.OCALLFUNC, other.Nname, ir.Nodes{arg, ir.NewString(pos, "x")}))
			case "duplicate proof":
				views = append(views, v)
			case "missing call":
				caller.Body = nil
			case "result retains":
				facts[fn] = ir.OwnershipSummary{ReadOnly: []byte{2}}
			case "missing summary":
				delete(facts, fn)
			}
			if ok := verifyByteViews(caller, views, facts) == nil; ok != (which == "valid") {
				t.Fatalf("accepted=%v", ok)
			}
		})
	}
}

func TestByteComparisonProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.cmp", "cmp")
	str := types.Types[types.TSTRING]
	buf := types.NewSlice(types.Types[types.TUINT8])
	for _, which := range []string{"valid", "swapped", "sibling", "retained", "duplicate", "operator", "scope", "slot"} {
		t.Run(which, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("caller"), types.NewSignature(nil, nil, nil))
			b := ir.NewNameAt(pos, pkg.Lookup("b"), buf)
			b.Class, b.Curfn = ir.PAUTO, fn
			arg := ir.NewConvExpr(pos, ir.OBYTES2STR, str, b)
			cmp := ir.NewBinaryExpr(pos, ir.ONE, arg, ir.NewString(pos, "ok"))
			fn.Body = ir.Nodes{cmp}
			v, ok := byteViewSource(arg)
			if !ok {
				t.Fatal("invalid fixture")
			}
			v.Use = cmp
			switch which {
			case "swapped":
				cmp.X, cmp.Y = cmp.Y, cmp.X
			case "sibling":
				call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
				call.SetType(str)
				cmp.Y = call
			case "retained":
				fn.Body = ir.Nodes{ir.NewReturnStmt(pos, ir.Nodes{arg})}
			case "duplicate":
				fn.Body = append(fn.Body, cmp)
			case "operator":
				cmp.SetOp(ir.OADD)
			case "scope":
				b.Curfn = nil
			case "slot":
				v.Index = 2
			}
			if ok := verifyByteViews(fn, []ir.OwnershipByteView{v}, nil) == nil; ok != (which == "valid") {
				t.Fatalf("accepted=%v", ok)
			}
		})
	}
}

func TestBulkOperand(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	buf := types.NewSlice(types.Types[types.TUINT8])
	text := ir.NewString(pos, "x")
	for _, tc := range []struct {
		name  string
		alter func(*ir.ConvExpr)
	}{
		{"plain", nil},
		{"initializer", func(x *ir.ConvExpr) { x.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)}) }},
		{"type operand", func(x *ir.ConvExpr) { x.TypeWord = text }},
		{"element operand", func(x *ir.ConvExpr) { x.ElemElemRType = text }},
		{"different element", func(x *ir.ConvExpr) { x.SetType(types.NewSlice(types.Types[types.TINT8])) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			x := ir.NewConvExpr(pos, ir.OSTR2BYTES, buf, text)
			var want ir.Node = text
			if tc.alter != nil {
				tc.alter(x)
				want = x
			}
			if bulkOperand(x) != want {
				t.Fatal("incorrect source for byte copy")
			}
		})
	}
}

func TestAppendOperand(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("append.operand", "operand")
	sig := types.NewSignature(nil, nil, nil)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), sig)
	other := ir.NewFunc(pos, pos, pkg.Lookup("g"), sig)
	buf := types.NewSlice(types.Types[types.TUINT8])
	for _, name := range []string{"plain", "initializer", "hidden", "other frame", "addressed", "other element", "nonlocal destination", "addressed destination"} {
		t.Run(name, func(t *testing.T) {
			dst := ir.NewNameAt(pos, pkg.Lookup("dst"), buf)
			src := ir.NewNameAt(pos, pkg.Lookup("src"), buf)
			dst.Class, dst.Curfn = ir.PAUTO, fn
			src.Class, src.Curfn = ir.PAUTO, fn
			x := ir.NewConvExpr(pos, ir.OBYTES2STR, types.Types[types.TSTRING], src)
			var want ir.Node = x
			switch name {
			case "plain":
				want = src
			case "initializer":
				x.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
			case "hidden":
				x.SrcRType = dst
			case "other frame":
				src.Curfn = other
			case "addressed":
				src.SetAddrtaken(true)
			case "other element":
				src.SetType(types.NewSlice(types.Types[types.TINT8]))
			case "nonlocal destination":
				dst.Curfn = other
			case "addressed destination":
				dst.SetAddrtaken(true)
			}
			if appendOperand(fn, dst, x) != want {
				t.Fatal("incorrect source for spread append")
			}
		})
	}
}

func TestByteSwitchProof(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.switch", "test")
	str := types.Types[types.TSTRING]
	for _, which := range []string{"valid", "new tag", "call", "init", "duplicate", "different base", "already compiled"} {
		t.Run(which, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("dispatch"), types.NewSignature(nil, nil, nil))
			p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewSlice(types.Types[types.TUINT8]))
			p.Class, p.Curfn = ir.PAUTO, fn
			conv := ir.NewConvExpr(pos, ir.OBYTES2STR, str, p)
			lit := ir.NewString(pos, "a")
			cc := ir.NewCaseStmt(pos, ir.Nodes{lit}, nil)
			sw := ir.NewSwitchStmt(pos, conv, []*ir.CaseClause{cc})
			fn.Body = ir.Nodes{sw}
			v, ok := byteViewSource(conv)
			if !ok {
				t.Fatal("bad conversion")
			}
			v.Use = sw
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			call.SetType(str)
			switch which {
			case "new tag":
				sw.Tag = lit
			case "call":
				cc.List[0] = call
			case "init":
				conv.PtrInit().Append(call)
			case "duplicate":
				cc.Body = ir.Nodes{conv}
			case "different base":
				conv.X = ir.NewNameAt(pos, pkg.Lookup("q"), p.Type())
			case "already compiled":
				sw.Compiled = ir.Nodes{call}
			}
			if got := verifyByteViews(fn, []ir.OwnershipByteView{v}, nil); (got == nil) != (which == "valid") {
				t.Fatalf("bad conversion = %v", got)
			}
		})
	}
}
