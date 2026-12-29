// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/base"
	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Check the work queue against an independent search from each root.
// A path ending at an unknown callee or revisiting any active function
// prevents a static result proof, even if another path returns nil.
func FuzzErrorFlow(f *testing.F) {
	initReleaseTestTypes()
	oldTarget, oldPkg := typecheck.Target, types.LocalPkg
	defer func() { typecheck.Target, types.LocalPkg = oldTarget, oldPkg }()
	types.LocalPkg = types.NewPkg("error.flow", "flow")
	leaf := types.NewPkg("error.flow.leaf", "leaf")
	pos := src.NoXPos
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, types.ErrorType)})
	trusted := ir.NewFunc(pos, pos, leaf.Lookup("Known"), sig)
	unknown := ir.NewFunc(pos, pos, leaf.Lookup("Unknown"), sig)
	wrapped := ir.NewFunc(pos, pos, leaf.Lookup("Wrapped"), sig)
	f.Add([]byte{1, 2, 4, 3, 6, 3})
	f.Add([]byte{1, 1, 2, 3, 3, 3})
	f.Add([]byte{1, 2, 2, 2, 3, 4})
	f.Add([]byte{1, 2, 0, 3, 4, 5})
	f.Add([]byte{0, 0})
	f.Add([]byte{129, 1, 2, 3, 131, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/2, 12)
		if n == 0 {
			return
		}
		pkg := ir.NewPackage(true)
		pkg.OwnershipSummaries = map[*ir.Func]ir.OwnershipSummary{
			trusted: {ErrorResult: true, ErrorMode: ir.ErrorPresence},
			wrapped: {ErrorResult: true, ErrorMode: ir.ErrorMatch},
		}
		typecheck.Target = pkg
		for i := range n {
			// Mix explicit returns and successive assignments before
			// a bare return. Neither write may bypass the proof.
			signature := sig
			if data[2*i]&128 != 0 {
				field := types.NewField(pos, types.LocalPkg.Lookup("err"), types.ErrorType)
				out := ir.NewNameAt(pos, field.Sym, field.Type)
				out.Class = ir.PPARAMOUT
				field.Nname = out
				signature = types.NewSignature(nil, nil, []*types.Field{field})
			}
			fn := ir.NewFunc(pos, pos, types.LocalPkg.LookupNum("f", i), signature)
			pkg.Funcs = append(pkg.Funcs, fn)
		}
		sources := append([]*ir.Func(nil), pkg.Funcs...)
		sources = append(sources, nil, trusted, unknown, wrapped)
		for i, fn := range pkg.Funcs {
			for _, v := range data[2*i : 2*i+2] {
				var result ir.Node = ir.NewNilExpr(pos, types.ErrorType)
				if target := sources[int(v)%len(sources)]; target != nil {
					call := ir.NewCallExpr(pos, ir.OCALLFUNC, target.Nname, nil)
					call.SetType(types.ErrorType)
					result = call
				}
				if out := errorOutput(fn); out != nil {
					fn.Body.Append(ir.NewAssignStmt(pos, out, result))
				} else {
					fn.Body.Append(ir.NewReturnStmt(pos, ir.Nodes{result}))
				}
			}
			if errorOutput(fn) != nil {
				fn.Body.Append(ir.NewReturnStmt(pos, nil))
			}
		}
		plan := errorFunctions(pkg)
		got, limited := plan.changed, plan.limited
		var valid func(int, uint16) bool
		var presence, match bool
		valid = func(i int, path uint16) bool {
			if i >= n {
				presence = presence || i == n+1
				match = match || i == n+3
				return i != n+2
			}
			if path&(1<<i) != 0 {
				return false
			}
			path |= 1 << i
			for _, v := range data[2*i : 2*i+2] {
				if !valid(int(v)%len(sources), path) {
					return false
				}
			}
			return true
		}
		for i, fn := range pkg.Funcs {
			presence, match = false, false
			if got[fn] != valid(i, 0) {
				t.Fatalf("edges=%v function=%d accepted=%v", data[:2*n], i, got[fn])
			}
			want := ir.ErrorFull
			if presence {
				want = ir.ErrorPresence
			} else if match {
				want = ir.ErrorMatch
			}
			if got[fn] && limited[fn] != want {
				t.Fatalf("edges=%v function=%d mode=%v want=%v", data[:2*n], i, limited[fn], want)
			}
		}
	})
}

// Corrupt one part of the original multiExpr at a time. A rewrite that
// ignored a conversion or an initializer could lose an observable effect.
func TestErrorTuple(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("error.flow.tuple", "tuple")
	word := types.Types[types.TINT]
	for _, test := range []string{"valid", "definition", "missing declaration", "order", "address", "user variable", "different slot", "other type", "holder", "call initializer", "holder initializer", "conversion", "keep alive", "deferred", "other signature", "missing result"} {
		t.Run(test, func(t *testing.T) {
			fields := []*types.Field{types.NewField(pos, nil, word), types.NewField(pos, nil, types.ErrorType)}
			sig := types.NewSignature(nil, nil, fields)
			fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			call.SetType(sig.ResultsTuple())
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{call})
			inner.Def = true
			for i, f := range fields {
				x := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), f.Type)
				x.SetAutoTemp(true)
				x.Class = ir.PAUTO
				x.Defn = inner
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
				inner.Lhs.Append(x)
			}
			a, b := inner.Lhs[0].(*ir.Name), inner.Lhs[1].(*ir.Name)
			holder := ir.InitExpr(ir.Nodes{inner}, a).(*ir.ConvExpr)
			values := ir.Nodes{holder, b}
			if errorTuple(values) != call {
				t.Fatal("valid tuple rejected")
			}
			effect := ir.NewAssignStmt(pos, a, ir.NewInt(pos, 1))
			switch test {
			case "valid":
				return
			case "definition":
				a.Defn = nil
			case "missing declaration":
				inner.SetInit(inner.Init()[:1])
			case "order":
				init := inner.Init()
				init[0], init[1] = init[1], init[0]
			case "address":
				b.SetAddrtaken(true)
			case "user variable":
				b.SetAutoTemp(false)
			case "different slot":
				values[1] = a
			case "other type":
				b.SetType(word)
			case "holder":
				holder.SetType(types.Types[types.TUINT])
			case "call initializer":
				call.SetInit(ir.Nodes{effect})
			case "holder initializer":
				holder.PtrInit().Append(effect)
			case "conversion":
				values[1] = ir.NewConvExpr(pos, ir.OCONVNOP, types.ErrorType, b)
			case "keep alive":
				call.KeepAlive = append(call.KeepAlive, b)
			case "deferred":
				call.GoDefer = true
			case "other signature":
				call.SetType(types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, word), types.NewField(pos, nil, types.ErrorType)}).ResultsTuple())
			case "missing result":
				inner.Lhs = inner.Lhs[:1]
			}
			if errorTuple(values) != nil {
				t.Fatal("accepted altered tuple")
			}
		})
	}
}

// The original and checked signatures must describe the same leading
// values. Alter any position, including middle results that have the
// same type as a neighbor, before and after the signature change.
func FuzzTrailingError(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("error.flow.many", "many")
	for i := byte(0); i < 12; i++ {
		f.Add(byte(3), byte(1), i, false)
		f.Add(byte(7), byte(6), i, true)
	}
	f.Fuzz(func(t *testing.T, width, slot, change byte, lowered bool) {
		n := int(width%15) + 2
		i := int(slot) % n
		fields := make([]*types.Field, n)
		for k := range fields {
			fields[k] = types.NewField(pos, nil, types.Types[types.TINT])
		}
		fields[n-1].Type = types.ErrorType
		sig := types.NewSignature(nil, nil, fields)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("split"), sig)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
		call.SetType(sig.ResultsTuple())
		inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{call})
		inner.Def = true
		for k, field := range fields {
			x := ir.NewNameAt(pos, pkg.LookupNum("tmp", k), field.Type)
			x.Class, x.Curfn, x.Defn = ir.PAUTO, fn, inner
			x.SetAutoTemp(true)
			inner.Lhs.Append(x)
			inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
		}
		values := append(ir.Nodes(nil), inner.Lhs...)
		values[0] = ir.InitExpr(ir.Nodes{inner}, values[0])
		newsig := append([]*types.Field(nil), fields[:n-1]...)
		if lowered {
			for range 2 {
				newsig = append(newsig, types.NewField(pos, nil, types.Types[types.TSTRING]))
			}
		} else {
			newsig = append(newsig, fields[n-1])
		}
		x := inner.Lhs[i].(*ir.Name)
		other := (i + 1) % n
		switch change % 12 {
		case 1:
			values[i] = values[other]
		case 2:
			inner.Init()[i] = inner.Init()[other]
		case 3:
			x.SetAddrtaken(true)
		case 4:
			x.Defn = nil
		case 5:
			x.SetAutoTemp(false)
		case 6:
			inner.Lhs[i] = inner.Lhs[other]
		case 7:
			newsig[i] = types.NewField(pos, nil, types.Types[types.TBOOL])
		case 8:
			x.SetType(types.Types[types.TBOOL])
		case 9:
			x.Curfn = nil
		case 10:
			x.Class = ir.PPARAM
		case 11:
			values[i] = ir.NewConvExpr(pos, ir.OCONVNOP, values[i].Type(), values[i])
		}
		fn.Nname.SetType(types.NewSignature(nil, nil, newsig))
		if got := trailingErrorCall(values); (got == call) != (change%12 == 0) {
			t.Fatalf("width=%d slot=%d change=%d lowered=%v accepted=%v", n, i, change%12, lowered, got != nil)
		}
	})
}

// A discarded error message must still occupy its original slot.
// Reject an effect, a live destination or a missing call in its place.
func TestDiscardedErrorTemps(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("error.flow.discard", "discard")
	str := types.Types[types.TSTRING]
	sig := types.NewSignature(nil, nil, []*types.Field{
		types.NewField(pos, nil, types.Types[types.TINT]),
		types.NewField(pos, nil, str), types.NewField(pos, nil, str),
	})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
	for _, which := range []string{"nonzero", "address", "live", "effect", "holder", "short", "tag", "wrong type"} {
		t.Run(which, func(t *testing.T) {
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, nil)
			inner.Def = true
			for i, f := range sig.Results() {
				x := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), f.Type)
				x.SetAutoTemp(true)
				x.Class, x.Curfn, x.Defn = ir.PAUTO, fn, inner
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
				inner.Lhs.Append(x)
			}
			first, msg, tag := inner.Lhs[0], inner.Lhs[1], inner.Lhs[2]
			zero := ir.NewBasicLit(base.AutogeneratedPos, types.Types[types.TINT], constant.MakeInt64(0))
			outer := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{first, ir.BlankNode, tag}, ir.Nodes{ir.InitExpr(ir.Nodes{inner}, first), zero, tag})
			if !verifiedAssignmentTemps(fn, sig, inner, outer) || outer.Rhs[1] != zero {
				t.Fatal("unused message should be accepted without rewriting the assignment")
			}
			switch which {
			case "nonzero":
				outer.Rhs[1] = ir.NewBasicLit(base.AutogeneratedPos, types.Types[types.TINT], constant.MakeInt64(1))
			case "address":
				msg.(*ir.Name).SetAddrtaken(true)
			case "live":
				outer.Lhs[1] = msg
			case "effect":
				outer.Rhs[1] = ir.InitExpr(ir.Nodes{ir.NewAssignStmt(pos, tag, msg)}, zero)
			case "holder":
				outer.Lhs[0], outer.Rhs[0] = ir.BlankNode, zero
			case "short":
				outer.Lhs = outer.Lhs[:2]
			case "tag":
				outer.Rhs[2] = msg
			case "wrong type":
				outer.Rhs[1] = ir.NewUintptr(base.AutogeneratedPos, 0)
			}
			if verifiedAssignmentTemps(fn, sig, inner, outer) {
				t.Fatal("accepted altered tuple")
			}
		})
	}
}

// Both error slots are strings. Type equality alone cannot distinguish
// a message from an identity or detect a substituted temporary.
func TestErrorProjectionAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("error.flow.projection", "projection")
	str := types.Types[types.TSTRING]
	for _, change := range []string{"valid", "message", "slot", "hidden", "local", "declaration", "conversion", "effect", "operation"} {
		t.Run(change, func(t *testing.T) {
			sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, str), types.NewField(pos, nil, str)})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
			call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
			call.SetType(sig.ResultsTuple())
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{call})
			inner.Def = true
			for i := range 2 {
				x := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), str)
				x.SetAutoTemp(true)
				x.Class = ir.PAUTO
				x.Curfn = fn
				x.Defn = inner
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
				inner.Lhs.Append(x)
			}
			msg, tag := inner.Lhs[0].(*ir.Name), inner.Lhs[1].(*ir.Name)
			v := ir.InitExpr(ir.Nodes{inner}, tag).(*ir.ConvExpr)
			cmp := ir.NewBinaryExpr(pos, ir.OEQ, v, ir.NewString(pos, ""))
			effect := ir.NewAssignStmt(pos, msg, tag)
			switch change {
			case "message":
				v.X = msg
			case "slot":
				inner.Lhs[0] = tag
			case "hidden":
				v.PtrInit().Append(effect)
			case "local":
				tag.SetAddrtaken(true)
			case "declaration":
				inner.SetInit(inner.Init()[:1])
			case "conversion":
				v.SetType(types.Types[types.TINT])
			case "effect":
				cmp.Y = ir.InitExpr(ir.Nodes{effect}, cmp.Y)
			case "operation":
				cmp.SetOp(ir.OLT)
			}
			if verifiedErrorTest(fn, call, inner, v, cmp) != (change == "valid") {
				t.Fatal("wrong projection audit result")
			}
		})
	}
}
