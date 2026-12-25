// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"slices"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
)

// A string header cannot cross the guarded copy ABI. If all possible
// strings are constants, their bytes already have program lifetime.
// Number distinct byte sequences within the cell, including values used
// only as expectations. Equality of the numbers is then Go string
// equality. The zero value always denotes the empty string.
type snapshotText struct {
	layout   *types.Type
	ids      map[string]int64
	literals []string
	lookup   *ir.Func
}

func newSnapshotText(t *types.Type) *snapshotText {
	if !t.IsString() && (!t.IsStruct() || classifyHeaders(t.Fields()) != textHeader) {
		return nil
	}
	word := types.Types[types.TINT]
	s := &snapshotText{layout: word, ids: map[string]int64{"": 0}, literals: []string{""}}
	if t.IsString() {
		return s
	}
	var fields []*types.Field
	for i, f := range t.Fields() {
		elem := f.Type
		if elem.IsString() {
			elem = word
		}
		if f.Sym.IsBlank() {
			return nil
		}
		fields = append(fields, types.NewField(f.Pos, typecheck.LookupNum("F", i), elem))
	}
	s.layout = types.NewStruct(fields)
	types.CalcSize(s.layout)
	return s
}

func (s *snapshotText) encode(v ir.Node) ir.Node {
	if len(v.Init()) != 0 {
		return nil
	}
	if x, ok := v.(*ir.Name); ok && x.Type().IsString() && x.Class == ir.PAUTO && !x.Addrtaken() && !ir.Reassigned(x) {
		v = ir.StaticValue(x)
	}
	if v.Type().IsString() {
		if !ir.IsConst(v, constant.String) {
			return nil
		}
		text := ir.StringVal(v)
		id, ok := s.ids[text]
		if !ok {
			id = int64(len(s.literals))
			s.ids[text] = id
			s.literals = append(s.literals, text)
		}
		return ir.NewInt(v.Pos(), id)
	}
	// Evaluate scalar fields in source order, exactly once. Do not
	// duplicate the initialization of a previously constructed record.
	lit, ok := v.(*ir.CompLitExpr)
	if !ok || lit.Op() != ir.OSTRUCTLIT || len(lit.Init()) != 0 {
		return nil
	}
	var fields ir.Nodes
	for _, n := range lit.List {
		k, ok := n.(*ir.StructKeyExpr)
		if !ok || len(k.Init()) != 0 {
			return nil
		}
		i := slices.Index(lit.Type().Fields(), k.Field)
		if i < 0 {
			return nil
		}
		value := k.Value
		if k.Field.Type.IsString() {
			value = s.encode(value)
			if value == nil {
				return nil
			}
		}
		fields.Append(ir.NewStructKeyExpr(n.Pos(), s.layout.Field(i), value))
	}
	return typecheck.Expr(ir.NewCompLitExpr(v.Pos(), ir.OCOMPLIT, s.layout, fields))
}

// The reader never holds the lock during lookup. A balanced decision
// tree returns literals directly, so no table address or dynamic backing
// storage enters the executable's shared state.
func (s *snapshotText) declare(x *ir.Name, prefix string, id int) {
	pos := x.Pos()
	param := types.NewField(pos, typecheck.Lookup("id"), types.Types[types.TINT])
	result := types.NewField(pos, nil, types.Types[types.TSTRING])
	s.lookup = ir.NewFunc(pos, pos, typecheck.LookupNum(prefix+"text", id), types.NewSignature(nil, []*types.Field{param}, []*types.Field{result}))
	typecheck.DeclFunc(s.lookup)
	defer typecheck.FinishFuncBody()
	var build func(int, int) ir.Node
	build = func(lo, hi int) ir.Node {
		if hi-lo == 1 {
			lit := ir.NewBasicLit(pos, types.Types[types.TSTRING], constant.MakeString(s.literals[lo]))
			return typecheck.Stmt(ir.NewReturnStmt(pos, ir.Nodes{lit}))
		}
		mid := lo + (hi-lo)/2
		test := ir.NewBinaryExpr(pos, ir.OLT, s.lookup.Dcl[0], ir.NewInt(pos, int64(mid)))
		return typecheck.Stmt(ir.NewIfStmt(pos, test, ir.Nodes{build(lo, mid)}, ir.Nodes{build(mid, hi)}))
	}
	s.lookup.Body.Append(build(0, len(s.literals)))
}

func (s *snapshotText) decode(v ir.Node, t *types.Type) ir.Node {
	if !t.IsString() {
		return v
	}
	text := typecheck.Call(v.Pos(), s.lookup.Nname, ir.Nodes{v}, false)
	return typecheck.Conv(text, t)
}

// messagePublications preserves the dynamic type proof while the
// message pass replaces a verified non-nil error by its text. A cell
// must use the same constructor throughout. Its only permitted error
// observation is Error. Equal messages need not have equal identities.
type messagePublications map[*ir.CallExpr]*ir.Func

func (pub messagePublications) collect(fn *ir.Func) {
	if pub == nil {
		return
	}
	ir.Visit(fn, func(n ir.Node) {
		call, ok := n.(*ir.CallExpr)
		if !ok {
			return
		}
		_, op := valueCall(call)
		if op != "Store" && op != "Swap" && !(op == "CompareAndSwap" && plainNil(call.Args[1])) {
			return
		}
		i := len(call.Args) - 1
		arg := call.Args[i]
		if box, ok := arg.(*ir.ConvExpr); ok && box.Op() == ir.OCONVIFACE && len(box.Init()) == 0 {
			arg = box.X
		}
		if arg.Type() != types.ErrorType || len(arg.Init()) != 0 {
			return
		}
		if x, ok := arg.(*ir.Name); ok {
			as := messageLocal(x)
			if as == nil || x.Curfn != fn || x.Addrtaken() || ir.Reassigned(x) {
				return
			}
			arg = as.Y
		}
		ctor := messageCall(arg)
		if ctor == nil || !ir.IsConst(ctor.Args[0], constant.String) || len(ctor.Args[0].Init()) != 0 {
			return
		}
		pub[call] = directTarget(ctor)
		call.Args[i] = typecheck.Conv(ctor.Args[0], call.Args[i].Type())
	})
}

func snapshotAssertion(v *ir.TypeAssertExpr) bool {
	return v.Op() == ir.ODOTTYPE && len(v.Init()) == 0 && v.ITab == nil && v.Descriptor == nil && !v.UseNilPanic
}

// Only the checked projections can read an encoded record. Keep the
// source type on the user's binding until all references are accounted
// for. In particular, a capture must not expose the representation.
func (p *valuePlan) checkProjections(fn *ir.Func) {
	removed := func(x *ir.Name) bool { return p.projections[x].cell != nil }
	ir.Visit(fn, func(n ir.Node) {
		switch v := n.(type) {
		case *ir.Name:
			if removed(v) {
				reject(v, "atomic.Value snapshot requires a field or Error call")
			}
		case *ir.ClosureExpr:
			for _, x := range v.Func.ClosureVars {
				if removed(x.Canonical()) {
					reject(v, "atomic.Value snapshot cannot escape through a closure")
				}
			}
		}
	})
	fn.Dcl = slices.DeleteFunc(fn.Dcl, removed)
	clear(p.projections)
}
