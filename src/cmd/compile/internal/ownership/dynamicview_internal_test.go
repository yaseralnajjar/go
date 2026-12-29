// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"encoding/binary"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestDynamicViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("dynamic.view", "view")
	buf := types.NewSlice(types.Types[types.TUINT8])
	for _, which := range []string{"wrong header", "missing bounds", "replacement", "address", "lost return", "extra result"} {
		t.Run(which, func(t *testing.T) {
			arg := types.NewField(pos, pkg.Lookup("s"), buf)
			sig := types.NewSignature(nil, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, buf)})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("View"), sig)
			x := ir.NewNameAt(pos, arg.Sym, buf)
			x.Class, x.Curfn, arg.Nname = ir.PPARAM, fn, x
			y := ir.NewNameAt(pos, pkg.Lookup("y"), buf)
			y.Class, y.Curfn = ir.PAUTO, fn
			s := ir.NewSliceExpr(pos, ir.OSLICE, x, nil, ir.NewInt(pos, 0), nil)
			s.SetType(buf)
			s.SetBounded(true)
			ret := ir.NewReturnStmt(pos, ir.Nodes{s})
			fn.Body = ir.Nodes{ret}
			if !validDynamicView(fn, ir.OwnershipView{Dynamic: true}) {
				t.Fatal("rejected original projection")
			}
			if validDynamicView(fn, ir.OwnershipView{Dynamic: true, BoundedTrim: true}) {
				t.Fatal("accepted length proof for a zero prefix")
			}
			switch which {
			case "wrong header":
				s.X = y
			case "missing bounds":
				s.SetBounded(false)
			case "replacement":
				fn.Body = ir.Nodes{ir.NewAssignStmt(pos, x, y), ret}
			case "address":
				x.SetAddrtaken(true)
			case "lost return":
				fn.Body = nil
			case "extra result":
				ret.Results = append(ret.Results, y)
			}
			if validDynamicView(fn, ir.OwnershipView{Dynamic: true}) {
				t.Fatal("accepted changed projection")
			}
		})
	}
}

func TestDynamicViewSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("dynamic.summary", "summary")
	word := types.Types[types.TINT]
	buf := types.NewSlice(word)
	input := types.NewField(pos, pkg.Lookup("s"), buf)
	other := types.NewField(pos, pkg.Lookup("t"), buf)
	index := types.NewField(pos, pkg.Lookup("i"), word)
	result := types.NewField(pos, nil, buf)
	for _, tc := range []struct {
		name   string
		params []*types.Field
		out    *types.Field
		mask   []byte
		valid  bool
	}{
		{"window", []*types.Field{input, index}, result, []byte{0}, true},
		{"second input", []*types.Field{input, other}, result, []byte{2}, true},
		{"no source", nil, result, nil, false},
		{"wrong source", []*types.Field{index, input}, result, []byte{0}, false},
		{"read only", []*types.Field{input, other}, result, []byte{1}, false},
		{"named result", []*types.Field{input}, other, []byte{0}, true},
		{"mismatched result", []*types.Field{input}, types.NewField(pos, nil, types.NewSlice(types.Types[types.TUINT8])), []byte{0}, false},
		{"missing bitmap", []*types.Field{input}, result, nil, false},
		{"trailing data", []*types.Field{input}, result, []byte{0, 0}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			sig := types.NewSignature(nil, tc.params, []*types.Field{tc.out})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("View"), sig)
			wire := trailer(len(tc.params), dynamicViewResult, append([]byte{0}, tc.mask...))
			err := ReadSummary(strings.NewReader(wire), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.valid || ok != tc.valid || ok && (fact.Result != viewResult || fact.View != (ir.OwnershipView{Dynamic: true})) {
				t.Fatalf("valid=%t, fact=%+v: %v", tc.valid, fact, err)
			}
		})
	}
}

func TestTupleViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("tuple.audit", "audit")
	buf := types.NewSlice(types.Types[types.TINT])
	for _, which := range []string{"source", "bounds", "status", "replacement", "lost result", "header"} {
		t.Run(which, func(t *testing.T) {
			param := types.NewField(pos, pkg.Lookup("s"), buf)
			results := []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, buf), types.NewField(pos, nil, types.Types[types.TBOOL])}
			sig := types.NewSignature(nil, []*types.Field{param}, results)
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Parts"), sig)
			x := ir.NewNameAt(pos, param.Sym, buf)
			x.Class, x.Curfn, param.Nname = ir.PPARAM, fn, x
			y := ir.NewNameAt(pos, pkg.Lookup("other"), buf)
			y.Class, y.Curfn = ir.PAUTO, fn
			part := ir.NewSliceExpr(pos, ir.OSLICE, x, ir.NewInt(pos, 0), nil, nil)
			part.SetType(buf)
			part.SetBounded(true)
			ret := ir.NewReturnStmt(pos, ir.Nodes{x, part, ir.NewBool(pos, true)})
			ret.Results[2].SetType(types.Types[types.TBOOL])
			fn.Body = ir.Nodes{ret}
			if !validDynamicView(fn, ir.OwnershipView{Dynamic: true}) || validDynamicView(fn, ir.OwnershipView{Dynamic: true, BoundedTrim: true}) {
				t.Fatal("incorrect split bounds")
			}
			switch which {
			case "source":
				part.X = y
			case "bounds":
				part.SetBounded(false)
			case "status":
				ret.Results[2] = x
			case "replacement":
				fn.Body = ir.Nodes{ir.NewAssignStmt(pos, x, y), ret}
			case "lost result":
				ret.Results = ret.Results[1:]
			case "header":
				ret.Results[0] = y
			}
			if validDynamicView(fn, ir.OwnershipView{Dynamic: true}) {
				t.Fatal("accepted invalid tuple")
			}
		})
	}
}

// Build declarations independently of their wire data. Only a dynamic
// projection can represent two headers. A full-length fact is insufficient.
func FuzzTupleViewSummary(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("tuple.summary", "summary")
	buf := types.NewSlice(types.Types[types.TINT])
	choices := []*types.Type{buf, types.Types[types.TBOOL], types.Types[types.TINT], types.NewSlice(types.Types[types.TUINT8])}
	for _, fields := range [][]byte{{0, 1}, {0, 0, 1}, {0, 0}, {0, 3, 1}, {0, 0, 0, 1}, {4, 5, 4}, {0, 4}} {
		f.Add(fields, byte(0), byte(0))
	}
	f.Fuzz(func(t *testing.T, fields []byte, mask, tag byte) {
		if len(fields) < 2 || len(fields) > 6 {
			return
		}
		old := typecheck.Target
		typecheck.Target = ir.NewPackage(true)
		defer func() { typecheck.Target = old }()
		var results []*types.Field
		for i, which := range fields {
			var sym *types.Sym
			if which&4 != 0 {
				sym = pkg.LookupNum("named", i)
			}
			results = append(results, types.NewField(pos, sym, choices[which%4]))
		}
		sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, pkg.Lookup("s"), buf)}, results)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Split"), sig)
		kind := [4]uint64{dynamicViewResult, lengthViewResult, writeViewResult, writeLengthViewResult}[tag&3]
		data := []byte{mask}
		if tag&1 != 0 {
			data = []byte{tag >> 2, mask}
		}
		wire := trailer(1, kind, append([]byte{0}, data...))
		err := ReadSummary(strings.NewReader(wire), fn)
		fact, saved := typecheck.Target.OwnershipSummaries[fn]
		var header, invalid bool
		for _, f := range fields {
			header = header || f%4 == 0
			invalid = invalid || f%4 == 3 || f&4 != fields[0]&4
		}
		want := header && !invalid && mask == 0 && tag&1 == 0
		if saved != want || (err == nil) != want || saved && fact.WritesView != (tag&2 != 0) {
			t.Fatalf("fields %v, mask %d, tag %d: saved=%v, want %v: %v", fields, mask, tag, saved, want, err)
		}
	})
}

func TestVerifiedResultTemps(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("tuple.temps", "temps")
	buf := types.NewSlice(types.Types[types.TINT])
	fields := []*types.Field{types.NewField(pos, nil, buf), types.NewField(pos, nil, buf), types.NewField(pos, nil, types.Types[types.TBOOL])}
	sig := types.NewSignature(nil, nil, fields)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), sig)
	for _, which := range []string{"order", "repeated", "declaration", "address", "definition", "escaped", "caller", "holder", "status", "wrapper"} {
		t.Run(which, func(t *testing.T) {
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, nil)
			inner.Def = true
			for i, f := range fields {
				x := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), f.Type)
				x.SetAutoTemp(true)
				x.Class, x.Curfn, x.Defn = ir.PAUTO, fn, inner
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
				inner.Lhs.Append(x)
			}
			a, b := inner.Lhs[0].(*ir.Name), inner.Lhs[1].(*ir.Name)
			holder := ir.InitExpr(ir.Nodes{inner}, a).(*ir.ConvExpr)
			values := ir.Nodes{holder, b, inner.Lhs[2]}
			if !verifiedResultTemps(fn, sig, inner, values) {
				t.Fatal("original rejected")
			}
			switch which {
			case "order":
				holder.X, values[1] = b, a
			case "repeated":
				inner.Lhs[1], values[1], inner.Init()[1].(*ir.Decl).X = a, a, a
			case "declaration":
				inner.SetInit(inner.Init()[:2])
			case "address":
				b.SetAddrtaken(true)
			case "definition":
				b.Defn = nil
			case "escaped":
				b.SetEsc(ir.EscHeap)
			case "caller":
				b.Curfn = nil
			case "holder":
				holder.SetInit(nil)
			case "status":
				inner.Lhs[2].(*ir.Name).SetType(buf)
			case "wrapper":
				inner.Def = false
				values[0] = a
				for _, v := range inner.Lhs {
					v.(*ir.Name).Defn = nil
				}
				if !verifiedResultTemps(fn, sig, inner, values) {
					t.Fatal("wrapper rejected")
				}
				b.Defn = inner
			}
			if verifiedResultTemps(fn, sig, inner, values) {
				t.Fatal("accepted changed temporaries")
			}
		})
	}
}

func TestBoundedTrimWire(t *testing.T) {
	for _, tag := range []uint64{lengthViewResult, writeLengthViewResult} {
		for _, n := range []uint64{0, 1, 127, 128, maxOwnedBytes, maxOwnedBytes + 1, ^uint64(0)} {
			payload := append(binary.AppendUvarint([]byte{0}, n), 0)
			v, err := readSummary(strings.NewReader(trailer(1, tag, payload)), 1)
			if n > maxOwnedBytes {
				if err == nil || v != nil {
					t.Errorf("accepted trim %d", n)
				}
				continue
			}
			want := ir.OwnershipView{Dynamic: true, BoundedTrim: true, MaxTrim: int64(n)}
			if err != nil || v == nil || v.View != want || v.WritesView != (tag == writeLengthViewResult) {
				t.Fatalf("tag %d trim %d: %+v, %v", tag, n, v, err)
			}
		}
		for _, data := range [][]byte{nil, {0}, {0, 0}, {0, 128, 0, 0}, {0, 1, 0, 0}, {2, 0, 0}, {3, 0, 0}} {
			if v, err := readSummary(strings.NewReader(trailer(1, tag, data)), 1); err == nil || v != nil {
				t.Errorf("accepted %x", data)
			}
		}
	}
}

// Check the inferred lower bound against actual slices on both paths.
// A bound on the count alone must never establish element coordinates.
func FuzzBoundedTrim(f *testing.F) {
	initReleaseTestTypes()
	f.Add(uint8(4), uint8(1), uint8(2), uint8(0))
	f.Add(uint8(0), uint8(2), uint8(1), uint8(1))
	f.Add(uint8(5), uint8(0), uint8(0), uint8(0))
	pos := src.NoXPos
	pkg := types.NewPkg("view.trim", "trim")
	buf := types.NewSlice(types.Types[types.TUINT8])
	f.Fuzz(func(t *testing.T, size, head, tail, other uint8) {
		arg := types.NewField(pos, pkg.Lookup("s"), buf)
		sig := types.NewSignature(nil, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, buf)})
		fn := ir.NewFunc(pos, pos, pkg.Lookup("Trim"), sig)
		x := ir.NewNameAt(pos, arg.Sym, buf)
		x.Class, x.Curfn, arg.Nname = ir.PPARAM, fn, x
		result := func(i, j uint8) ir.Node {
			high := ir.NewBinaryExpr(pos, ir.OSUB, ir.NewUnaryExpr(pos, ir.OLEN, x), ir.NewInt(pos, int64(j)))
			s := ir.NewSliceExpr(pos, ir.OSLICE, x, ir.NewInt(pos, int64(i)), high, nil)
			s.SetType(buf)
			s.SetBounded(true)
			return ir.NewReturnStmt(pos, ir.Nodes{s})
		}
		fn.Body = ir.Nodes{result(head, tail), result(other, 0)}
		trim := max(int64(head)+int64(tail), int64(other))
		v := ir.OwnershipView{Dynamic: true, BoundedTrim: true, MaxTrim: trim}
		if !validDynamicView(fn, v) {
			t.Fatal("rejected valid trim")
		}
		base := whole(x)
		l, e := projectView(base, extent{int64(size), int64(size) + 8}, v)
		if (trim == 0 && l != base) || (trim != 0 && l.hi >= 0) || e.capacity != e.length {
			t.Fatalf("loan %+v, extent %+v", l, e)
		}
		b := make([]byte, int(size), int(size)+8)
		a, c := b, b
		if int(head)+int(tail) <= len(b) {
			a = b[head : len(b)-int(tail)]
		}
		if int(other) <= len(b) {
			c = b[other:]
		}
		if e.length < 0 || int(e.length) > min(len(a), len(c)) || trim <= int64(size) && int(e.length) != min(len(a), len(c)) {
			t.Fatalf("extent %+v, lengths %d and %d", e, len(a), len(c))
		}
		if trim > 0 {
			v.MaxTrim--
			if validDynamicView(fn, v) {
				t.Fatal("accepted a stronger bound than the body proves")
			}
		}
	})
}

func TestViewSourceSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("view.source", "source")
	word := types.Types[types.TINT]
	buf := types.NewSlice(word)
	sig := types.NewSignature(nil, []*types.Field{
		types.NewField(pos, pkg.Lookup("s"), buf),
		types.NewField(pos, pkg.Lookup("n"), word),
		types.NewField(pos, pkg.Lookup("t"), buf),
	}, []*types.Field{types.NewField(pos, nil, buf)})
	for _, tc := range []struct {
		name  string
		wire  []byte
		valid bool
	}{
		{"last", []byte{4, 1}, true},
		{"within length", []byte{5, 1}, true},
		{"source marked nonretaining", []byte{4, 4}, false},
		{"scalar", []byte{2, 0}, false},
		{"out of range", []byte{6, 0}, false},
		{"missing source", []byte{0}, false},
		{"noncanonical", []byte{132, 0, 1}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("View"), sig)
			wire := trailer(3, writeViewResult, tc.wire)
			err := ReadSummary(strings.NewReader(wire), fn)
			fact, ok := typecheck.Target.OwnershipSummaries[fn]
			if (err == nil) != tc.valid || ok != tc.valid || ok && (fact.View.Source != 2 || fact.ViewWithinLen != (tc.name == "within length") || !fact.WritesView || !readsParam(fact.ReadOnly, 0)) {
				t.Fatalf("saved=%t, fact=%+v: %v", ok, fact, err)
			}
		})
	}
}

// A later transform must not retarget the loan to another parameter,
// even when the headers have the same type and both remain live.
func TestViewSourceAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.audit", "audit")
	buf := types.NewSlice(types.Types[types.TUINT8])
	a, b := types.NewField(pos, pkg.Lookup("a"), buf), types.NewField(pos, pkg.Lookup("b"), buf)
	sig := types.NewSignature(nil, []*types.Field{a, b}, []*types.Field{types.NewField(pos, nil, buf)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("View"), sig)
	for _, p := range sig.Params() {
		x := ir.NewNameAt(pos, p.Sym, buf)
		x.Class, x.Curfn, p.Nname = ir.PPARAM, fn, x
	}
	ret := ir.NewReturnStmt(pos, ir.Nodes{b.Nname.(*ir.Name)})
	fn.Body = ir.Nodes{ret}
	for _, source := range []int{-1, 0, 1, 2} {
		if validDynamicView(fn, ir.OwnershipView{Source: source, Dynamic: true}) != (source == 1) {
			t.Errorf("wrong verdict for parameter %d", source)
		}
	}
	ret.Results[0] = a.Nname.(*ir.Name)
	if validDynamicView(fn, ir.OwnershipView{Source: 1, Dynamic: true}) {
		t.Fatal("accepted substitution of another backing store")
	}
}

func TestReturnedViewAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("view.chain", "chain")
	buf := types.NewSlice(types.Types[types.TUINT8])
	arg := types.NewField(pos, pkg.Lookup("s"), buf)
	sig := types.NewSignature(nil, []*types.Field{arg}, []*types.Field{types.NewField(pos, nil, buf)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("Tail"), sig)
	x := ir.NewNameAt(pos, arg.Sym, buf)
	x.Class, x.Curfn, arg.Nname = ir.PPARAM, fn, x
	y := ir.NewNameAt(pos, pkg.Lookup("v"), buf)
	y.Class, y.Curfn = ir.PAUTO, fn
	fn.Dcl = []*ir.Name{x, y}
	part := ir.NewSliceExpr(pos, ir.OSLICE, x, ir.NewInt(pos, 1), nil, nil)
	part.SetType(buf)
	part.SetBounded(true)
	def := ir.NewAssignStmt(pos, y, part)
	def.Def, y.Defn = true, def
	ret := ir.NewReturnStmt(pos, ir.Nodes{y})
	fn.Body = ir.Nodes{def, ret}
	v := ir.OwnershipView{Dynamic: true, BoundedTrim: true, MaxTrim: 1}
	if !validDynamicView(fn, v) {
		t.Fatal("lost immutable projection")
	}
	v.MaxTrim = 0
	if validDynamicView(fn, v) {
		t.Fatal("accepted a stale length")
	}
	v.MaxTrim = 1
	part.SetBounded(false)
	if validDynamicView(fn, v) {
		t.Fatal("accepted missing local bounds")
	}
	part.SetBounded(true)
	fn.Body = ir.Nodes{ret}
	if validDynamicView(fn, v) {
		t.Fatal("accepted detached definition")
	}
	fn.Body = ir.Nodes{def, ir.NewAssignStmt(pos, y, x), ret}
	if validDynamicView(fn, v) {
		t.Fatal("accepted header replacement")
	}
}
