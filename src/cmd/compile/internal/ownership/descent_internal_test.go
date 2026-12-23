// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Enumerate the inputs reaching a recursive edge. Use mathematical
// integers for the result so wrapping subtraction cannot pass as progress.
func TestRecursionByteDomain(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("recursive.guard", "guard")
	for _, signed := range []bool{false, true} {
		min, max := 0, 255
		typ := types.Types[types.TUINT8]
		if signed {
			min, max = -128, 127
			typ = types.Types[types.TINT8]
		}
		p := ir.NewNameAt(pos, pkg.Lookup("n"), typ)
		for _, guard := range []struct {
			op   ir.Op
			test func(int, int) bool
		}{
			{ir.OLT, func(x, y int) bool { return x < y }},
			{ir.OLE, func(x, y int) bool { return x <= y }},
			{ir.OEQ, func(x, y int) bool { return x == y }},
			{ir.ONE, func(x, y int) bool { return x != y }},
			{ir.OGE, func(x, y int) bool { return x >= y }},
			{ir.OGT, func(x, y int) bool { return x > y }},
		} {
			for k := min; k <= max; k++ {
				c := ir.NewInt(pos, int64(k))
				for _, reverse := range []bool{false, true} {
					test := ir.NewBinaryExpr(pos, guard.op, p, c)
					if reverse {
						test.X, test.Y = test.Y, test.X
					}
					for _, nonnegative := range []bool{false, true} {
						var idx recursionIndex
						in := recursionBound{negative: signed && !nonnegative}
						yes := idx.guardFloor(nil, p, test, true, in)
						no := idx.guardFloor(nil, p, test, false, in)
						for n := min; n <= max; n++ {
							if nonnegative && n < 0 {
								continue
							}
							x, y := n, k
							if reverse {
								x, y = y, x
							}
							floor := no
							if guard.test(x, y) {
								floor = yes
							}
							if !floor.negative && n < int(floor.least) {
								t.Fatalf("%d %v %d admits n=%d below %d", x, guard.op, y, n, floor.least)
							}
						}
					}
				}
			}
		}
	}
	for _, op := range []ir.Op{ir.OSUB, ir.ODIV, ir.ORSH} {
		for step := 0; step <= 255; step++ {
			// Scan downwards. Once an input fails, every proof covering
			// that input must also fail.
			safe := true
			for n := 255; n >= 0; n-- {
				next := n
				switch op {
				case ir.OSUB:
					next = n - step
				case ir.ODIV:
					if step != 0 {
						next = n / step
					}
				case ir.ORSH:
					next = n >> step
				}
				safe = safe && next >= 0 && next < n
				if _, ok := stepInput(op, uint64(step), 0, uint64(n)); ok != safe {
					t.Fatalf("n %v %d for n >= %d: want safe=%v", op, step, n, safe)
				}
			}
		}
	}
}

func FuzzRecursionDescent(f *testing.F) {
	for _, k := range []uint64{0, 1, 2, 63, 64, math.MaxInt64, math.MaxUint64 - 1, math.MaxUint64} {
		f.Add(k, k, k)
		f.Add(k, k+1, k+1)
		f.Add(k, k+1, uint64(1))
	}
	f.Fuzz(func(t *testing.T, k, n, step uint64) {
		for _, guard := range []ir.Op{ir.OLT, ir.OLE, ir.OEQ, ir.OGT} {
			least := (recursionBound{}).refine(guard, k).least
			if least == 0 {
				continue
			}
			if guard == ir.OLT && n < k || guard == ir.OLE && n <= k || guard == ir.OEQ && n == k {
				continue
			}
			if n < least {
				t.Fatalf("guard n %v %d admits %d below %d", guard, k, n, least)
			}
			for _, op := range []ir.Op{ir.OSUB, ir.ODIV, ir.ORSH, ir.OADD} {
				if _, ok := stepInput(op, step, 0, least); !ok {
					continue
				}
				var next uint64
				switch op {
				case ir.OSUB:
					next = n - step
				case ir.ODIV:
					next = n / step
				case ir.ORSH:
					next = n >> step
				default:
					t.Fatalf("accepted %v", op)
				}
				if next >= n {
					t.Fatalf("guard n %v %d admits %d %v %d = %d", guard, k, n, op, step, next)
				}
			}
		}
	})
}

// Check each accepted starting value against evaluation with ordinary
// signed Go arithmetic. Include masks with the sign bit set and all
// unsigned source widths, including conversions that reinterpret a bit.
func FuzzRecursionEntry(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	i64 := types.Types[types.TINT64]
	u32 := types.Types[types.TUINT32]
	u64 := types.Types[types.TUINT64]
	pkg := types.NewPkg("descent.test", "descent")
	x := ir.NewNameAt(pos, pkg.Lookup("x"), i64)
	small := ir.NewNameAt(pos, pkg.Lookup("small"), u32)
	wide := ir.NewNameAt(pos, pkg.Lookup("wide"), u64)
	for _, v := range []int64{0, 1, -1, math.MaxInt64, math.MinInt64} {
		f.Add(v, v)
		f.Add(v, ^v)
	}
	f.Fuzz(func(t *testing.T, value, mask int64) {
		var index recursionIndex
		check := func(expr ir.Node, result int64, want bool) {
			expr.SetType(i64)
			if ok := index.nonnegativeArgument(nil, expr); ok != want || ok && result < 0 {
				t.Fatalf("value %d, mask %d: %v evaluated to %d, proved %t", value, mask, expr.Op(), result, ok)
			}
		}
		lit := ir.NewBasicLit(pos, i64, constant.MakeInt64(mask))
		check(lit, mask, mask >= 0)
		check(ir.NewBinaryExpr(pos, ir.OAND, x, lit), value&mask, mask >= 0)
		check(ir.NewBinaryExpr(pos, ir.OAND, lit, x), value&mask, mask >= 0)
		check(ir.NewBinaryExpr(pos, ir.OOR, x, lit), value|mask, false)
		check(ir.NewConvExpr(pos, ir.OCONV, i64, small), int64(uint32(value)), true)
		check(ir.NewConvExpr(pos, ir.OCONV, i64, wide), int64(uint64(value)), false)
	})
}

// The definition nearest the use can hide an earlier mutation or a
// conversion. Check the whole chain against the original integer.
func FuzzRecursionCopies(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT64]
	pkg := types.NewPkg("descent.copy", "copy")
	for _, n := range []int64{-1, 0, 1, math.MaxInt64, math.MinInt64} {
		for mode := range uint8(6) {
			f.Add(n, uint8(5), uint8(2), mode)
		}
	}
	f.Fuzz(func(t *testing.T, n int64, depth, at, mode uint8) {
		count := int(depth)%32 + 1
		bad := int(at) % count
		mode %= 6
		fn := ir.NewFunc(pos, pos, pkg.Lookup("walk"), types.NewSignature(nil, nil, nil))
		value := ir.NewBasicLit(pos, word, constant.MakeInt64(n))
		var v ir.Node = value
		for i := range count {
			x := ir.NewNameAt(pos, pkg.LookupNum("v", i), word)
			x.Class, x.Curfn = ir.PAUTO, fn
			fn.Dcl = append(fn.Dcl, x)
			as := ir.NewAssignStmt(pos, x, v)
			as.Def, x.Defn = true, as
			fn.Body.Append(as)
			if i == bad {
				switch mode {
				case 1:
					fn.Body.Append(ir.NewAssignStmt(pos, x, ir.NewBasicLit(pos, word, constant.MakeInt64(-1))))
				case 2:
					x.SetAddrtaken(true)
				case 3:
					as.Y = x
				case 4:
					as.Def = false
				case 5:
					as.Y = ir.NewConvExpr(pos, ir.OCONVNOP, word, v)
				}
			}
			v = x
		}
		var idx recursionIndex
		if got := idx.operand(fn, v); (got == value) != (mode == 0) {
			t.Fatalf("depth %d at %d mode %d: resolved to %v", count, bad, mode, got.Op())
		}
		if got := idx.nonnegativeArgument(fn, v); got != (mode == 0 && n >= 0) {
			t.Fatalf("depth %d at %d mode %d: accepted %d = %v", count, bad, mode, n, got)
		}
	})
}

// Compare the backward proof with forward evaluation at the smallest
// possible input. Every allowed operation is monotone, so this input
// also gives the smallest intermediate values.
func FuzzRecursionSteps(f *testing.F) {
	for _, n := range []uint64{0, 1, 2, 3, 6, 63, 64, math.MaxInt64, math.MaxUint64} {
		f.Add(n, uint8(1), uint64(2), uint64(1), uint64(1))
		f.Add(n, uint8(3), uint64(1), uint64(2), uint64(1))
		f.Add(n, uint8(2), uint64(64), uint64(1), uint64(1))
		f.Add(n, uint8(0), n, uint64(1), uint64(1))
		f.Add(n, uint8(1), uint64(1<<63), uint64(2), uint64(1))
	}
	f.Fuzz(func(t *testing.T, least uint64, code uint8, a, b, c uint64) {
		ops := [...]ir.Op{ir.OSUB, ir.ODIV, ir.ORSH}
		args := [...]uint64{a, b, c}
		var steps [len(args)]ir.Op
		for i := range steps {
			steps[i] = ops[code%3]
			code /= 3
		}
		value := least
		want := least > 0
		for i, op := range steps {
			k := args[i]
			switch op {
			case ir.OSUB:
				want = want && k > 0 && value >= k
				value -= k
			case ir.ODIV:
				want = want && k > 1
				if k != 0 {
					value /= k
				}
			case ir.ORSH:
				want = want && k > 0
				value >>= k
			}
		}
		var need uint64
		ok := true
		for i := len(steps) - 1; i >= 0 && ok; i-- {
			need, ok = stepInput(steps[i], args[i], need, least)
		}
		if ok != want || ok && (need > least || value >= least) {
			t.Fatalf("input %d, ops %v, args %v: need %d, accepted %t, result %d, want %t", least, steps, args, need, ok, value, want)
		}
	})
}

// A cycle through binary expressions must stop even when following
// each individual chain of local copies would terminate.
func TestRecursionStepCycle(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TUINT]
	pkg := types.NewPkg("descent.cycle", "cycle")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("walk"), types.NewSignature(nil, nil, nil))
	param := ir.NewNameAt(pos, pkg.Lookup("n"), word)
	param.Class, param.Curfn = ir.PPARAM, fn
	x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
	x.Class, x.Curfn = ir.PAUTO, fn
	fn.Dcl = append(fn.Dcl, param, x)
	one := ir.NewBasicLit(pos, word, constant.MakeUint64(1))
	step := ir.NewBinaryExpr(pos, ir.OSUB, x, one)
	step.SetType(word)
	as := ir.NewAssignStmt(pos, x, step)
	as.Def, x.Defn = true, as
	fn.Body.Append(as)
	var idx recursionIndex
	if idx.change(fn, recursionMeasure{param: param, least: math.MaxUint64}, x) != unknownChange {
		t.Fatal("accepted cyclic definition")
	}
}

// Enumerate every directed graph on three functions, including self
// calls. The reference finds cycles by transitive closure.
func TestLevelCalls(t *testing.T) {
	for mask := range uint64(1 << 9) {
		checkLevelCalls(t, 3, mask)
	}
}

func FuzzLevelCalls(f *testing.F) {
	for _, mask := range []uint64{0, ^uint64(0), 0x0102040810204080, 0x0100804020100804, 0x0001010101010101} {
		f.Add(mask)
	}
	f.Fuzz(func(t *testing.T, mask uint64) {
		checkLevelCalls(t, 8, mask)
	})
}

func checkLevelCalls(t *testing.T, n int, mask uint64) {
	nodes := make([]*ir.Func, n)
	for i := range nodes {
		nodes[i] = new(ir.Func)
	}
	level := make(recursiveCalls)
	var reach [8][8]bool
	for i := range nodes {
		for j := range nodes {
			if mask&(1<<(n*i+j)) != 0 {
				reach[i][j] = true
				level[nodes[j]] = append(level[nodes[j]], recursionSite{caller: nodes[i]})
			}
		}
	}
	for k := range nodes {
		for i := range nodes {
			for j := range nodes {
				reach[i][j] = reach[i][j] || reach[i][k] && reach[k][j]
			}
		}
	}
	part := make(map[*ir.Func]int)
	for k, group := range level.cycles(nodes) {
		for _, x := range group {
			if part[x] != 0 {
				t.Fatalf("level edges %b: repeated function", mask)
			}
			part[x] = k + 1
		}
	}
	for i, x := range nodes {
		for j, y := range nodes {
			same := part[x] != 0 && part[x] == part[y]
			if same != (reach[i][j] && reach[j][i]) {
				t.Fatalf("level edges %b: wrong component for %d and %d", mask, i, j)
			}
		}
	}
}

// Evaluate both endpoints independently of the compiler's backward
// arithmetic. A successful reslice can use capacity beyond the length.
func TestRecursionProjection(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("descent.views", "views")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("walk"), types.NewSignature(nil, nil, nil))
	p := ir.NewNameAt(pos, pkg.Lookup("p"), types.NewSlice(types.Types[types.TUINT8]))
	p.Class, p.Curfn = ir.PPARAM, fn
	fn.Dcl = append(fn.Dcl, p)
	length := ir.NewUnaryExpr(pos, ir.OLEN, p)
	length.SetType(types.Types[types.TINT])
	capacity := ir.NewUnaryExpr(pos, ir.OCAP, p)
	capacity.SetType(length.Type())
	var idx recursionIndex
	for floor := 1; floor <= 8; floor++ {
		m := recursionMeasure{param: p, least: uint64(floor)}
		for n := floor; n <= 16; n++ {
			for c := n; c <= 20; c++ {
				check := func(v ir.Node, value int) {
					t.Helper()
					for _, low := range []bool{false, true} {
						var lo, hi ir.Node
						size := value
						if low {
							lo = v
							size = n - value
						} else {
							hi = v
						}
						arg := ir.NewSliceExpr(pos, ir.OSLICE, p, lo, hi, nil)
						got := idx.change(fn, m, arg)
						if value < 0 || value > c || size < 0 {
							continue
						}
						if got == decreasing && size >= n || got == nonincreasing && size > n {
							t.Fatalf("floor %d, len %d, cap %d, low %t, bound %v=%d, size %d: change %d", floor, n, c, low, v, value, size, got)
						}
						if v == capacity && !low && got != unknownChange {
							t.Fatal("capacity used as length")
						}
					}
				}
				check(length, n)
				check(capacity, c)
				for k := 0; k <= 9; k++ {
					lit := ir.NewInt(pos, int64(k))
					check(lit, k)
					for _, op := range []ir.Op{ir.OSUB, ir.ODIV, ir.ORSH} {
						result := n - k
						switch op {
						case ir.ODIV:
							if k == 0 {
								continue
							}
							result = n / k
						case ir.ORSH:
							result = n >> k
						}
						v := ir.NewBinaryExpr(pos, op, length, lit)
						v.SetType(length.Type())
						check(v, result)
					}
				}
			}
		}
	}
}

// Walk each generated graph with every concrete input, including negative
// entries. Each node has two successors that can join or form a cycle.
// The abstract bound must cover every value that actually reaches it.
func FuzzRecursionBounds(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	x := ir.NewNameAt(pos, types.NewPkg("recursive.bounds", "bounds").Lookup("n"), types.Types[types.TINT8])
	ops := [...]ir.Op{ir.OEQ, ir.ONE, ir.OLT, ir.OLE, ir.OGT, ir.OGE}
	f.Add([]byte{0, 0, 0, 1, 0, 1, 0, 2, 0, 2, 0, 3, 3, 4, 2, 0})
	f.Add([]byte{2, 4, 1, 2, 4, 1, 3, 0, 3, 5, 0, 3, 0, 2, 2, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		var points [8]flowPoint
		n := min(len(data)/4, len(points))
		if n < 2 {
			return
		}
		g := newForwardGraph()
		g.forward.predicate = make(map[*flowPoint]ir.Node)
		for i := range n {
			a := data[4*i:]
			p := &points[i]
			g.forward.predicate[p] = ir.NewBinaryExpr(pos, ops[int(a[0])%len(ops)], x, ir.NewInt(pos, int64(int8(a[1]))))
			g.edge(p, &points[int(a[2])%n])
			g.edge(p, &points[int(a[3])%n])
		}
		r := &reachingValues{entry: &points[0], flow: g.forward}
		for _, low := range []int{-128, 0} {
			bounds := new(recursionIndex).lowerBounds(r, recursionInput{x, low == 0})
			for v := low; v <= 127; v++ {
				i := 0
				for range n { // after n steps we must revisit a point
					b, ok := bounds[&points[i]]
					if !ok || !b.negative && (v < 0 || uint64(v) < b.least) {
						t.Fatalf("input %d reached node %d with bound %+v (visited %t)", v, i, b, ok)
					}
					a := data[4*i:]
					k := int(int8(a[1]))
					yes := [...]bool{v == k, v != k, v < k, v <= k, v > k, v >= k}
					if yes[int(a[0])%len(yes)] {
						i = int(a[2]) % n
					} else {
						i = int(a[3]) % n
					}
				}
			}
		}
	})
}
