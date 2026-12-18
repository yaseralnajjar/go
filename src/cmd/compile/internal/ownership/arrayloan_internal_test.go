// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Check each inferred interval against the entire input domain. The
// mask and addition run in the subscript's type, including any wrap.
// Reassigning a saved subscript can make any element reachable.
func FuzzArrayLoanRanges(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = &ir.Package{}
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("array.loans", "loans")
	word := types.Types[types.TINT32]
	sig := types.NewSignature(nil, nil, nil)
	for _, flags := range []byte{0, 1, 2, 3, 6, 7} {
		f.Add(byte(1), byte(2), byte(3), flags)
		f.Add(byte(7), byte(254), byte(255), flags)
		f.Add(byte(127), byte(1), byte(127), flags)
		f.Add(byte(0), byte(0), byte(0), flags)
	}
	f.Fuzz(func(t *testing.T, mask, offset, last, flags byte) {
		typ := types.Types[types.TUINT8]
		if flags&1 != 0 {
			typ = types.Types[types.TINT8]
		}
		length := int64(last) + 1
		array := types.NewArray(word, length)
		types.CalcSize(array)
		fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), sig)
		local := func(name string, t *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), t)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			return x
		}
		lit := func(b byte) ir.Node {
			v := int64(b)
			if !typ.IsUnsigned() {
				v = int64(int8(b))
			}
			return ir.NewBasicLit(pos, typ, constant.MakeInt64(v))
		}
		binary := func(op ir.Op, x, y ir.Node) ir.Node {
			v := ir.NewBinaryExpr(pos, op, x, y)
			v.SetType(typ)
			return v
		}
		p := local("p", types.NewPtr(array))
		arg := local("i", typ)
		arg.Class = ir.PPARAM
		sub := binary(ir.OADD, binary(ir.OAND, arg, lit(mask)), lit(offset))
		reassigned := flags&6 == 6
		if flags&2 != 0 {
			saved := local("saved", typ)
			def := ir.NewAssignStmt(pos, saved, sub)
			def.Def, saved.Defn = true, def
			fn.Body.Append(def)
			if reassigned {
				fn.Body.Append(ir.NewAssignStmt(pos, saved, arg))
			}
			sub = saved
		}
		deref := ir.NewStarExpr(pos, p)
		deref.SetType(array)
		idx := ir.NewIndexExpr(pos, deref, sub)
		idx.SetType(word)
		read := ir.NewAssignStmt(pos, ir.BlankNode, idx)
		fn.Body.Append(read)
		c := checker{fn: fn}
		c.indexFacts(fn)
		g := flowGraph{arrayIndices: c.arrayIndices, uses: map[*ir.Name][]*flowPoint{p: nil}}
		at := new(flowPoint)
		g.record(at, read)
		if len(at.uses) != 1 || at.uses[0].root != p || idx.Bounded() {
			t.Fatal("lost base or changed bounds while checking the loan")
		}
		l := at.uses[0].loan
		c.proveIndex(idx)
		for i := range 256 {
			v := byte(i)&mask + offset
			if reassigned {
				v = byte(i)
			}
			k := int64(v)
			if !typ.IsUnsigned() {
				k = int64(int8(v))
			}
			if k < 0 || k >= length {
				if idx.Bounded() {
					t.Fatalf("%v: removed bounds check for %d of %d", typ, k, length)
				}
			} else if l.hi >= 0 && (l.lo > k*4 || l.hi < (k+1)*4) {
				t.Fatalf("%v: element %d outside [%d,%d)", typ, k, l.lo, l.hi)
			}
		}
	})
}

// A short declaration must not be split if any source is staged,
// depends on a new binding or has an unproved subscript.
func TestArrayLoanDeclaration(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("array.declaration", "declaration")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 8)
	types.CalcSize(array)
	for _, tc := range []string{"valid", "unproved", "hidden init", "synthetic pointer", "synthetic index", "new pointer", "new index", "staged address"} {
		t.Run(tc, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("check"), types.NewSignature(nil, nil, nil))
			local := func(name string, typ *types.Type) *ir.Name {
				if tc == "synthetic "+name {
					name = ".ownershipSlot1"
				}
				x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
				x.Class, x.Curfn = ir.PAUTO, fn
				return x
			}
			p := local("pointer", types.NewPtr(array))
			i := local("index", word)
			base := ir.NewStarExpr(pos, p)
			base.SetType(array)
			base.SetTypecheck(1)
			index := ir.NewIndexExpr(pos, base, i)
			index.SetType(word)
			index.SetTypecheck(1)
			index.SetBounded(tc != "unproved")
			addr := ir.NewAddrExpr(pos, index)
			addr.SetType(types.NewPtr(word))
			addr.SetTypecheck(1)
			decl := ir.NewAssignListStmt(pos, ir.OAS2, nil, nil)
			switch tc {
			case "hidden init":
				index.SetInit(ir.Nodes{ir.NewAssignStmt(pos, i, ir.NewInt(pos, 0))})
			case "new pointer":
				p.Defn = decl
			case "new index":
				i.Defn = decl
			case "staged address":
				addr.Prealloc = local("other", addr.Type())
			}
			if arrayBorrowDecl(fn, decl, addr) != (tc == "valid") {
				t.Fatalf("unexpected decision for %s", tc)
			}
		})
	}
}
