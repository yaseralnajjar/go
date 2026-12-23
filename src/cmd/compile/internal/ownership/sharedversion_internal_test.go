// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Each byte names two pointers and an operation. Compare the compiler's
// component walk with the transitive closure of an eight-slot relation.
// One observed address or mutation must exclude every connected slot,
// including copies made after the observation and before a backedge.
func FuzzVersionSlots(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.versions", "versions")
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	sig := types.NewSignature(nil, nil, nil)
	f.Add([]byte{72, 1, 10, 19}, byte(0))
	f.Add([]byte{72, 1, 10, 19, 131}, byte(0))
	f.Add([]byte{1, 10, 19, 24, 67}, byte(1))
	f.Add([]byte{131, 1, 10, 19, 37}, byte(17))
	f.Add([]byte{1, 10, 194, 29, 46}, byte(9))
	f.Fuzz(func(t *testing.T, ops []byte, shared byte) {
		if len(ops) > 128 {
			return
		}
		fn := ir.NewFunc(pos, pos, pkg.Lookup("run"), sig)
		slots := make(versionSlots)
		var names [8]*ir.Name
		var reach [8]byte
		var replaced, published, invalid byte
		for i := range names {
			x := ir.NewNameAt(pos, pkg.Lookup(string(rune('a'+i))), ptr)
			x.Class, x.Curfn = ir.PAUTO, fn
			names[i] = x
			reach[i] = 1 << i
			slots[x] = &versionSlot{shared: shared&(1<<i) != 0, initialized: true}
		}
		for _, op := range ops {
			i, j := op&7, (op>>3)&7
			x := names[i]
			value := ir.NewStarExpr(pos, x)
			value.SetType(word)
			value.SetTypecheck(1)
			switch op >> 6 {
			case 0:
				fn.Body.Append(ir.NewAssignStmt(pos, x, names[j]))
				replaced |= 1 << i
				reach[i] |= 1 << j
				reach[j] |= 1 << i
			case 1:
				// An atomic publication reads the value and requires a
				// proof even if the binding itself never changes.
				if j&1 != 0 {
					published |= 1 << i
					slots[x].published = true
				}
				fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, value))
			case 2:
				fn.Body.Append(ir.NewAssignStmt(pos, value, ir.NewInt(pos, 1)))
				invalid |= 1 << i
			case 3:
				fn.Body.Append(ir.NewAssignStmt(pos, ir.BlankNode, x))
				invalid |= 1 << i
			}
		}
		for k := range reach {
			for i := range reach {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		slots.inspect(fn)
		slots.selectComponents()
		for i, x := range names {
			want := reach[i]&invalid == 0 && reach[i]&(shared&replaced|published) != 0
			if (slots[x].group != nil) != want {
				t.Fatalf("ops %x shared %08b slot %d: want selection %v", ops, shared, i, want)
			}
		}
	})
}

// Enumerate all concrete pairs in small intervals. No interval theorem
// is used by the oracle, and an unknown signed value can be negative.
func TestVersionComparisons(t *testing.T) {
	for _, tc := range []struct {
		op      ir.Op
		compare func(uint64, uint64) bool
	}{
		{ir.OEQ, func(x, y uint64) bool { return x == y }},
		{ir.ONE, func(x, y uint64) bool { return x != y }},
		{ir.OLT, func(x, y uint64) bool { return x < y }},
		{ir.OLE, func(x, y uint64) bool { return x <= y }},
		{ir.OGT, func(x, y uint64) bool { return x > y }},
		{ir.OGE, func(x, y uint64) bool { return x >= y }},
	} {
		var small []indexInterval
		for hi := uint64(0); hi < 10; hi++ {
			for lo := uint64(0); lo <= hi; lo++ {
				small = append(small, interval(lo, hi))
			}
		}
		for _, x := range small {
			for _, y := range small {
				yes, no := false, false
				for i := x.lo; i <= x.hi; i++ {
					for j := y.lo; j <= y.hi; j++ {
						if tc.compare(i, j) {
							yes = true
						} else {
							no = true
						}
					}
				}
				if v, known := compareIntervals(tc.op, x, y); known != (yes != no) || known && v != yes {
					t.Fatalf("%v %v %v: got %v, known %v, possibilities true=%v false=%v", x, tc.op, y, v, known, yes, no)
				}
			}
			unknown := interval(0, ^uint64(0))
			_, left := compareIntervals(tc.op, unknown, x)
			_, right := compareIntervals(tc.op, x, unknown)
			if left || right {
				t.Fatalf("%v proved a result with unknown sign", tc.op)
			}
		}
	}
}

// Seed each cell with an integer and add directed copies. An unknown
// signed value can reach exactly the readers that depend on its cell.
// Compute their domains by transitive closure, independently of the
// recursive field semantics used by the compiler.
func FuzzVersionRanges(f *testing.F) {
	initReleaseTestTypes()
	f.Add([]byte{1, 2, 3, 4, 5, 6, 7, 8}, []byte{1, 2, 0, 7, 6, 5, 4, 3})
	f.Add([]byte{0, 19, 129}, []byte{1, 2, 0})
	f.Add([]byte{1, 130, 5}, []byte{0, 0, 0})
	pkg := types.NewPkg("ownership.domains", "domains")
	pos := src.NoXPos
	f.Fuzz(func(t *testing.T, seeds, copies []byte) {
		n := len(seeds)
		if n == 0 || n > 8 || len(copies) > 96 {
			return
		}
		r := versionRanges{roots: make(map[ir.Node]*versionGroup), spans: make(map[versionField]indexInterval)}
		var x [8]*ir.Name
		var reach [8]byte
		for i, seed := range seeds {
			x[i] = ir.NewNameAt(pos, pkg.Lookup(string(rune('a'+i))), types.Types[types.TINT])
			x[i].Class = ir.PAUTO
			r.roots[x[i]] = &versionGroup{inputs: []ir.Node{ir.NewBasicLit(pos, x[i].Type(), constant.MakeInt64(int64(int8(seed))))}}
			reach[i] = 1 << i
		}
		for i, op := range copies {
			dst, src := i%n, int(op)%n
			g := r.roots[x[dst]]
			g.inputs = append(g.inputs, x[src])
			reach[dst] |= 1 << src
		}
		for k := range n {
			for i := range n {
				if reach[i]&(1<<k) != 0 {
					reach[i] |= reach[k]
				}
			}
		}
		for i := range n {
			lo, hi := ^uint64(0), uint64(0)
			for j, v := range seeds {
				if reach[i]&(1<<j) == 0 {
					continue
				}
				if int8(v) < 0 {
					lo, hi = 0, ^uint64(0)
					break
				}
				lo, hi = min(lo, uint64(v)), max(hi, uint64(v))
			}
			got, ok := r.operand(x[i])
			if !ok || got.lo != lo || got.hi != hi {
				t.Fatalf("seeds %x copies %x slot %d: got %v, %v, want [%d,%d]", seeds, copies, i, got, ok, lo, hi)
			}
		}
	})
}
