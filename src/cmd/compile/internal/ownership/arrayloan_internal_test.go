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
// For range loops, enumerate the actual keys, including the last
// iteration. A write to the key or saved index can select any element.
func FuzzArrayLoanRanges(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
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
	const (
		signed = 1 << iota
		save
		overwrite
		loop
		reverse
		changeKey
		shiftKey
	)
	for _, flags := range []byte{loop, loop | signed, loop | save, loop | save | overwrite, loop | changeKey, loop | shiftKey} {
		for _, op := range []byte{flags, flags | reverse} {
			f.Add(byte(2), byte(2), byte(3), op)
			f.Add(byte(3), byte(1), byte(3), op)
			f.Add(byte(2), byte(255), byte(255), op)
			f.Add(byte(2), byte(127), byte(127), op|signed)
		}
	}
	f.Fuzz(func(t *testing.T, mask, offset, last, flags byte) {
		typ := types.Types[types.TUINT8]
		if flags&signed != 0 {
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
		var r *ir.RangeStmt
		count := 256
		if flags&loop != 0 {
			key := local("key", typ)
			n := mask
			if !typ.IsUnsigned() {
				n &= 127
			}
			n = max(1, n)
			r = ir.NewRangeStmt(pos, key, nil, lit(n), nil, true)
			r.Def, key.Defn = true, r
			count = int(n)
			if flags&changeKey != 0 {
				fn.Body.Append(ir.NewAssignStmt(pos, key, arg))
				count = 256
			}
			var v ir.Node = key
			if flags&shiftKey != 0 {
				v = binary(ir.ORSH, key, lit(1))
			}
			sub = binary(ir.OADD, v, lit(offset))
			if flags&reverse != 0 {
				sub = binary(ir.OSUB, lit(offset), v)
			}
		}
		reassigned := flags&(save|overwrite) == save|overwrite
		if flags&save != 0 {
			saved := local("saved", typ)
			def := ir.NewAssignStmt(pos, saved, sub)
			def.Def, saved.Defn = true, def
			fn.Body.Append(def)
			if reassigned {
				count = 256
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
		if r != nil {
			r.Body, fn.Body = fn.Body, ir.Nodes{r}
		}
		c := checker{fn: fn}
		c.indexFacts(fn)
		g := flowGraph{arrayIndices: c.arrayIndices, uses: map[*ir.Name][]*flowPoint{p: nil}}
		at := new(flowPoint)
		g.record(at, read)
		if len(at.uses) != 1 || at.uses[0].root != p || idx.Bounded() {
			t.Fatal("lost base or changed bounds while checking the loan")
		}
		l := at.uses[0].loan
		resolveIndexNames(fn, nil)
		c.proveIndex(idx)
		for i := range count {
			v := byte(i)&mask + offset
			if r != nil {
				key := byte(i)
				if flags&shiftKey != 0 {
					if typ.IsUnsigned() {
						key >>= 1
					} else {
						key = byte(int8(key) >> 1)
					}
				}
				v = key + offset
				if flags&reverse != 0 {
					v = offset - key
				}
			}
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
			} else if !l.overlaps(loan{lo: k * 4, hi: (k + 1) * 4}) {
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

// Compare against an independent enumeration of the bytes touched by
// each projection. The arithmetic check is allowed to retain a conflict
// between finite progressions whose first intersection lies past an end.
func FuzzStridedLoans(f *testing.F) {
	f.Add(uint32(0x07070800), uint32(0x07070804), uint64(0))
	f.Add(uint32(0x03010610), uint32(0x02020416), uint64(1<<63-1))
	f.Add(uint32(0x00010100), uint32(0x03010200), uint64(1<<62))
	f.Fuzz(func(t *testing.T, a, b uint32, offset uint64) {
		base := int64(offset % (1<<63 - 8192))
		parts := func(v uint32) (loan, []int64) {
			start := base + int64(v&255)
			stride := int64(1 + (v>>8)&255)
			width := 1 + int64(v>>16&255)%stride
			count := int64(1 + (v>>24)&15)
			l := loan{lo: start, hi: start + (count-1)*stride + width}
			if count > 1 {
				l.ranged = true
				l.Stride = uint32(stride)
				l.Width = uint32(width)
			}
			var bytes []int64
			for k := range count {
				for i := range width {
					bytes = append(bytes, start+k*stride+i)
				}
			}
			return l, bytes
		}
		x, left := parts(a)
		y, right := parts(b)
		if x.overlaps(y) != y.overlaps(x) {
			t.Fatalf("asymmetric overlap for %+v and %+v", x, y)
		}
		if x.overlaps(y) {
			return
		}
		for i, j := 0, 0; i < len(left) && j < len(right); {
			switch {
			case left[i] < right[j]:
				i++
			case left[i] > right[j]:
				j++
			default:
				t.Fatalf("missed shared byte %d of %+v and %+v", left[i], x, y)
			}
		}
	})
}

// Compare a compact projection with every address in a small padded
// matrix. The projection may fill gaps but must contain every selected
// byte and stay inside the parent allocation.
func TestMatrixProjection(t *testing.T) {
	for count := int64(1); count <= 8; count++ {
		for width := int64(1); width <= 8; width++ {
			row := count * width
			for pad := int64(0); pad <= 4; pad++ {
				pitch := row + pad
				base := loan{lo: 3, hi: 3 + 3*pitch + row, ranged: true, OwnershipPattern: ir.OwnershipPattern{Stride: uint32(pitch), Width: uint32(row)}}
				for first := int64(0); first < count; first++ {
					for step := int64(1); step <= count; step++ {
						for last := first; last < count; last += step {
							r := interval(uint64(first), uint64(last))
							if first != last {
								r.step = uint64(step)
							}
							got := r.projectArray(base, row, width)
							if got.lo < base.lo || got.hi > base.hi || got.Stride == 0 {
								t.Fatalf("invalid projection %+v of %+v", got, base)
							}
							// Every byte in the projection must still belong to
							// the enclosing rows, even where there is padding.
							for b := got.lo; b < got.hi; b++ {
								if (b-got.lo)%int64(got.Stride) < int64(got.Width) && (b-base.lo)%pitch >= row {
									t.Fatalf("projection %+v includes a gap at byte %d in %+v", got, b, base)
								}
							}
							for i := range 4 {
								for j := first; j <= last; j += step {
									for k := range width {
										b := base.lo + int64(i)*pitch + j*width + k
										if b < got.lo || b >= got.hi || (b-got.lo)%int64(got.Stride) >= int64(got.Width) {
											t.Fatalf("projection %+v of %+v by %+v omits byte %d", got, base, r, b)
										}
									}
								}
							}
						}
					}
				}
			}
		}
	}
}
