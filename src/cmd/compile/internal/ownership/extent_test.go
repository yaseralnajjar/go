// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// Evaluate a tree of comparisons independently. Every fact emitted for
// the taken edge must hold, even if the expression repeats a variable
// or the other side of a short circuit is false.
func FuzzEdgeLengths(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("length.test", "length")
	pos := src.NoXPos
	typ := types.NewSlice(types.Types[types.TUINT8])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), typ)
	fn := ir.NewFunc(pos, pos, pkg.Lookup("guard"), types.NewSignature(nil, nil, nil))
	x.Curfn, y.Curfn = fn, fn
	f.Add([]byte{0, 1, 0, 2, 1, 0, 3, 1, 128}, int64(0), int64(2))
	f.Add([]byte{4, 0, 9, 255, 1, 2, 0, 1, 5, 255, 7, 6}, int64(1<<63-1), int64(0))
	f.Add([]byte{34, 2, 4, 37, 3, 8}, int64(3), int64(6))
	f.Add([]byte{16, 1, 16, 21, 4, 48}, int64(0), int64(4))
	f.Add([]byte{18, 6, 32, 81, 10, 48}, int64(6), int64(10))
	f.Add([]byte{36, 128, 4}, int64(maxOwnedBytes), int64(maxOwnedBytes))
	f.Fuzz(func(t *testing.T, buf []byte, a, b int64) {
		if len(buf) < 3 || a < 0 || b < 0 {
			return
		}
		reads := make(map[*ir.BinaryExpr]*ir.Name)
		var cond ir.Node
		var result bool
		for i := 0; i+2 < len(buf) && i < 96; i += 3 {
			bits := buf[i]
			p, n := x, a
			if bits&1 != 0 {
				p, n = y, b
			}
			k := int64(buf[i+1])
			switch buf[i+2] & 3 {
			case 1:
				k = n
			case 2:
				k = n - 1
			case 3:
				k = 1<<63 - 1
			}
			var lhs ir.Node = ir.NewUnaryExpr(pos, ir.OLEN, p)
			var rhs ir.Node = ir.NewInt(pos, k)
			read := bits&16 != 0
			if read {
				// A successful call can deliver any prefix, including
				// zero bytes and the entire buffer.
				switch buf[i+2] >> 6 {
				case 0:
					n = 0
				case 1:
					n = min(n, int64(buf[i+1]))
				case 2:
					n /= 2
				}
				lhs = ir.NewNameAt(pos, pkg.Lookup("n"), types.Types[types.TINT])
			} else if bits&32 != 0 {
				q := y
				k = b
				if p == y {
					q, k = x, a
				}
				rhs = ir.NewUnaryExpr(pos, ir.OLEN, q)
				// A length larger than the largest byte slice is still
				// useful for checking unscaled comparisons.
				factor := int64(buf[i+1])
				if factor > 0 && a <= maxOwnedBytes && b <= maxOwnedBytes {
					switch (buf[i+2] >> 2) & 3 {
					case 1:
						lhs = ir.NewBinaryExpr(pos, ir.OMUL, ir.NewInt(pos, factor), lhs)
						lhs.SetType(types.Types[types.TINT])
						n *= factor
					case 2:
						rhs = ir.NewBinaryExpr(pos, ir.ODIV, rhs, ir.NewInt(pos, factor))
						rhs.SetType(types.Types[types.TINT])
						k /= factor
					}
				}
			}
			if buf[i+2]&32 != 0 {
				lhs, rhs = rhs, lhs
				n, k = k, n
			}
			op := (bits >> 1) % 6
			cmp := [...]ir.Op{ir.OLT, ir.OLE, ir.OGE, ir.OGT, ir.OEQ, ir.ONE}[op]
			v := [...]bool{n < k, n <= k, n >= k, n > k, n == k, n != k}[op]
			test := ir.NewBinaryExpr(pos, cmp, lhs, rhs)
			if read {
				reads[test] = p
			}
			switch {
			case cond == nil:
				cond, result = test, v
			case bits&64 == 0:
				cond, result = ir.NewLogicalExpr(pos, ir.OANDAND, cond, test), result && v
			default:
				cond, result = ir.NewLogicalExpr(pos, ir.OOROR, cond, test), result || v
			}
			if bits&128 != 0 {
				cond, result = ir.NewUnaryExpr(pos, ir.ONOT, cond), !result
			}
		}
		c := checker{fn: fn, readGuards: reads, rangeBounds: make(map[*ir.Name]ir.Node)}
		c.edgeLengths(cond, result, func(p *ir.Name, limit int64) {
			if p != x && p != y || p == x && a < limit || p == y && b < limit {
				t.Fatalf("x=%d y=%d %v is %t, inferred len(%v) >= %d", a, b, cond, result, p, limit)
			}
		})
		for _, pair := range c.lengthOrder {
			if pair.rate >= 1 && pair.rate <= maxStride &&
				(pair.short == x && pair.long == y && a <= b/pair.rate ||
					pair.short == y && pair.long == x && b <= a/pair.rate) {
				continue
			}
			t.Fatalf("x=%d y=%d %v is %t, inferred %d*len(%v) <= len(%v)", a, b, cond, result, pair.rate, pair.short, pair.long)
		}
	})
}

// Evaluate signed comparisons independently of the checker. Test every
// combination of index and header so a fact attached to a different
// operand can never silently prove a bound.
func FuzzIndexConditions(f *testing.F) {
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	f.Cleanup(func() { typecheck.Target = old })
	initReleaseTestTypes()
	pkg := types.NewPkg("index.condition", "condition")
	pos := src.NoXPos
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, nil, nil))
	name := func(s string, t *types.Type) *ir.Name {
		x := ir.NewNameAt(pos, pkg.Lookup(s), t)
		x.Curfn = fn
		return x
	}
	word := types.Types[types.TINT]
	i, j := name("i", word), name("j", word)
	x, y := name("x", types.NewSlice(word)), name("y", types.NewSlice(word))
	f.Add([]byte{0, 4, 2, 0, 2, 0}, int64(1), int64(-1), int64(2), int64(0))
	// 0 <= i && i <= j && j <= len(x), including an empty suffix.
	f.Add([]byte{4, 0, 1, 0, 1, 1, 1, 2, 1}, int64(2), int64(2), int64(2), int64(1))
	f.Add([]byte{4, 0, 3, 2, 0, 65}, int64(0), int64(1), int64(0), int64(3))
	// 1 <= i && i <= 1, including reslicing past len up to cap.
	f.Add([]byte{5, 0, 1, 0, 5, 1}, int64(1), int64(1<<63-1), int64(0), int64(1))
	f.Add([]byte{4, 0, 1, 0, 1, 1, 1, 5, 1}, int64(0), int64(1), int64(0), int64(0))
	f.Fuzz(func(t *testing.T, data []byte, a, b, m, n int64) {
		if len(data) < 3 || m < 0 || n < 0 {
			return
		}
		operands := [...]ir.Node{i, j, ir.NewUnaryExpr(pos, ir.OLEN, x), ir.NewUnaryExpr(pos, ir.OLEN, y), ir.NewInt(pos, 0), ir.NewInt(pos, 1), ir.NewInt(pos, -1)}
		values := [...]int64{a, b, m, n, 0, 1, -1}
		var cond ir.Node
		var truth bool
		for k := 0; k+2 < len(data) && k < 60; k += 3 {
			l, r, bits := int(data[k])%len(values), int(data[k+1])%len(values), data[k+2]
			p, q := values[l], values[r]
			op := [...]ir.Op{ir.OLT, ir.OLE, ir.OGE, ir.OGT, ir.OEQ, ir.ONE}[bits%6]
			v := [...]bool{p < q, p <= q, p >= q, p > q, p == q, p != q}[bits%6]
			cmp := ir.NewBinaryExpr(pos, op, operands[l], operands[r])
			switch {
			case cond == nil:
				cond, truth = cmp, v
			case bits&64 == 0:
				cond, truth = ir.NewLogicalExpr(pos, ir.OANDAND, cond, cmp), truth && v
			default:
				cond, truth = ir.NewLogicalExpr(pos, ir.OOROR, cond, cmp), truth || v
			}
			if bits&128 != 0 {
				cond, truth = ir.NewUnaryExpr(pos, ir.ONOT, cond), !truth
			}
		}
		c := checker{fn: fn}
		c.edgeLengths(cond, truth, c.scopedLength)
		sum := ir.NewBinaryExpr(pos, ir.OADD, i, j)
		sum.SetType(word)
		array := name("array", types.NewArray(word, 7))
		at := ir.NewIndexExpr(pos, array, sum)
		c.proveIndex(at)
		if at.Bounded() && (a < 0 || b < 0 || a > 6 || b > 6-a) {
			t.Fatalf("%v is %t, marked [%d+%d] bounded in [7]int", cond, truth, a, b)
		}
		for u, key := range []*ir.Name{i, j} {
			if limit := c.workerLimit(key); limit >= 0 && values[u] > limit {
				t.Fatalf("%v is %t, reserved %d slots for %d launches", cond, truth, limit, values[u])
			}
			for v, header := range []*ir.Name{x, y} {
				index := ir.NewIndexExpr(pos, header, key)
				c.proveIndex(index)
				if index.Bounded() && uint64(values[u]) >= uint64(values[v+2]) {
					t.Fatalf("%v is %t, marked %v bounded with index %d and length %d", cond, truth, index, values[u], values[v+2])
				}
			}
		}
		// Check allocation bounds against concrete operands on the taken
		// path. Spare capacity contributes to the product even at length zero.
		for _, l := range []int{0, 1, 4, 5} {
			for _, r := range []int{0, 1, 4, 5} {
				count, cap := values[l], values[r]
				width := int64(1) << uint(data[0]%8)
				e, ok := c.allocationBounds(operands[l], operands[r], width)
				if ok && (count < 0 || count > cap || cap > maxOwnedBytes/width || e.length > count || e.capacity > cap || e.length > e.capacity) {
					t.Fatalf("%v is %t, make(%d, %d) of width %d inferred %+v", cond, truth, count, cap, width, e)
				}
			}
		}
		// Unlike an index, either endpoint can equal len. Try both
		// orders, identical endpoints and the implicit zero and length.
		for h, header := range []*ir.Name{x, y} {
			size := values[h+2]
			endpoints := []ir.Node{i, j, nil}
			for l, low := range endpoints {
				for r, high := range endpoints {
					lo, hi := []int64{a, b, 0}[l], []int64{a, b, size}[r]
					slice := ir.NewSliceExpr(pos, ir.OSLICE, header, low, high, nil)
					e := c.viewExtent(slice)
					if lo < 0 || lo > hi || hi > size {
						if slice.Bounded() {
							t.Fatalf("%v is %t, marked %v bounded with [%d:%d] and length %d", cond, truth, slice, lo, hi, size)
						}
					} else if e.length > hi-lo || e.capacity > size-lo || e.length > e.capacity {
						t.Fatalf("%v is %t, [%d:%d] of cap %d inferred %+v", cond, truth, lo, hi, size, e)
					}
				}
			}
			// A slice can have spare capacity. Check the promises made
			// to the next operation as well as this bounds check.
			capacity := max(m, n)
			c.setExtent(header, extent{size, capacity})
			for _, lo := range []int64{0, 1, size} {
				for k, high := range []*ir.Name{i, j} {
					hi := values[k]
					slice := ir.NewSliceExpr(pos, ir.OSLICE, header, ir.NewInt(pos, lo), high, nil)
					e := c.viewExtent(slice)
					if hi < lo || hi > capacity {
						if slice.Bounded() {
							t.Fatalf("%v is %t, marked [%d:%d] bounded with capacity %d", cond, truth, lo, hi, capacity)
						}
						continue
					}
					if e.length > hi-lo || e.capacity > capacity-lo || e.length > e.capacity {
						t.Fatalf("%v is %t, [%d:%d] of cap %d inferred %+v", cond, truth, lo, hi, capacity, e)
					}
				}
			}
			c.setExtent(header, extent{size, size})
		}
	})
}

// Each bit represents a concrete slice length. Explore every path
// through nested optional blocks, including paths where a reset
// discards the facts established by a dominating append.
func FuzzScopedLength(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("length.scope", "scope")
	x := ir.NewNameAt(src.NoXPos, pkg.Lookup("s"), types.NewSlice(types.Types[types.TUINT8]))
	f.Add([]byte{3, 0, 2, 1, 4})
	f.Add([]byte{3, 1, 3, 2, 4, 4})
	f.Add([]byte{0, 0, 13, 2, 1, 4, 3, 1, 4})
	f.Fuzz(func(t *testing.T, input []byte) {
		// Start at lengths 0 through 3. Each step adds at most two.
		if len(input) > 30 {
			return
		}
		c := checker{depth: 2, ownerState: ownerState{live: map[*ir.Name]int{x: 1}}, resliced: map[*ir.Name]bool{x: true}}
		type arm struct {
			mark    boundsMark
			skipped uint64
		}
		var stack []arm
		possible := uint64(15)
		check := func() {
			if bound := c.extents[x].length; bound < 0 || possible&(uint64(1)<<bound-1) != 0 {
				t.Fatalf("%v: inferred minimum %d, possible lengths %b", input, bound, possible)
			}
		}
		closeArm := func() {
			if len(stack) > 0 {
				a := stack[len(stack)-1]
				stack = stack[:len(stack)-1]
				c.restoreBounds(a.mark)
				possible |= a.skipped
				c.depth--
			}
		}
		for _, op := range input {
			switch op % 5 {
			case 0, 1:
				n := int64(op%5 + 1)
				possible <<= n
				c.extend(x, n)
			case 2:
				if possible != 0 {
					possible = 1
				}
				e := c.extents[x]
				e.length = 0
				c.setExtent(x, e)
			case 3:
				// Either take this block with len(s)>=k or skip it.
				k := int64(op / 5 % 9)
				stack = append(stack, arm{c.markBounds(), possible})
				c.depth++
				possible &^= uint64(1)<<k - 1
				c.scopedLength(x, k)
			case 4:
				closeArm()
			}
			check()
		}
		for len(stack) > 0 {
			closeArm()
			check()
		}
	})
}

// Compare a computed length guard with native int64 arithmetic, including
// wraparound. A non-singleton interval must cover the actual index.
func FuzzIndexLimit(f *testing.F) {
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	f.Cleanup(func() { typecheck.Target = old })
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("index.limit", "limit")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("read"), types.NewSignature(nil, nil, nil))
	word := types.Types[types.TINT]
	i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	s := ir.NewNameAt(pos, pkg.Lookup("s"), types.Types[types.TSTRING])
	i.Curfn, s.Curfn = fn, fn
	for _, v := range [][4]int64{
		{4, 3, 1, 4}, {12, 0, 1, 1}, {21, 1, 0, 0},
		{4, -1, 1, 0}, {1, 1<<63 - 1, 1, 0}, {8, 3, -1, 2},
	} {
		f.Add(v[0], v[1], v[2], v[3])
	}
	f.Fuzz(func(t *testing.T, flags, index, delta, length int64) {
		if length < 0 {
			return
		}
		c := checker{fn: fn}
		if index >= 0 {
			lo := index
			if flags&16 != 0 {
				lo = 0
			}
			c.arrayIndices.set(i, interval(uint64(lo), uint64(index)))
		}
		sum := ir.NewBinaryExpr(pos, ir.OADD, i, ir.NewInt(pos, delta))
		sum.SetType(word)
		size := ir.NewUnaryExpr(pos, ir.OLEN, s)
		size.SetType(word)
		var x, y ir.Node = size, sum
		a, b := length, index+delta
		if flags&8 != 0 {
			x, y, a, b = y, x, b, a
		}
		op := [...]ir.Op{ir.OLT, ir.OLE, ir.OGT, ir.OGE, ir.OEQ, ir.ONE}[uint64(flags)%6]
		truth := [...]bool{a < b, a <= b, a > b, a >= b, a == b, a != b}[uint64(flags)%6]
		cond := ir.NewBinaryExpr(pos, op, x, y)
		c.edgeLengths(cond, truth, c.scopedLength)
		if min := c.extents[s].length; min > length {
			t.Fatalf("len=%d i=%d delta=%d, %v is %t, inferred minimum %d", length, index, delta, cond, truth, min)
		}
		at := ir.NewIndexExpr(pos, s, i)
		c.proveIndex(at)
		if at.Bounded() && (index < 0 || index >= length) {
			t.Fatalf("len=%d i=%d delta=%d, %v is %t, marked bounded", length, index, delta, cond, truth)
		}
	})
}

// Evaluate each pair of endpoints at the minimum and at a larger
// length. A proof must be valid for both, including at MaxInt.
func FuzzEndWindow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.end", "window")
	const maxInt = int64(1<<63 - 1)
	for mode := range byte(16) {
		f.Add(int64(3), int64(2), int64(1), mode)
		f.Add(maxInt, maxInt, int64(1), mode)
		f.Add(int64(0), int64(0), int64(0), mode)
	}
	f.Fuzz(func(t *testing.T, minimum, left, right int64, mode byte) {
		if minimum < 0 || left < 0 || right < 0 {
			return
		}
		op, typ := ir.OSLICE, types.NewSlice(types.Types[types.TUINT8])
		if mode&1 != 0 {
			op, typ = ir.OSLICESTR, types.Types[types.TSTRING]
		}
		x := ir.NewNameAt(pos, pkg.Lookup("x"), typ)
		x.Class = ir.PPARAM
		sub := func(x *ir.Name, k int64) ir.Node {
			size := ir.NewUnaryExpr(pos, ir.OLEN, x)
			size.SetType(types.Types[types.TINT])
			v := ir.NewBinaryExpr(pos, ir.OSUB, size, ir.NewInt(pos, k))
			v.SetType(size.Type())
			return v
		}
		var low ir.Node = ir.NewInt(pos, left)
		if mode&2 != 0 {
			low = sub(x, left)
		}
		base := x
		if mode&4 != 0 {
			base = ir.NewNameAt(pos, pkg.Lookup("y"), typ)
		}
		win := ir.NewSliceExpr(pos, op, x, low, sub(base, right), nil)
		if mode&8 != 0 {
			win.Max = ir.NewInt(pos, minimum)
		}
		got, ok := endWindow(win, x, extent{minimum, minimum})
		for _, size := range []int64{minimum, maxInt} {
			lo, hi := left, size-right
			if mode&2 != 0 {
				lo = size - left
			}
			valid := mode&12 == 0 && lo >= 0 && lo <= hi
			if ok && !valid || size == minimum && ok != valid {
				t.Fatalf("mode %d, length >= %d, left %d, right %d: bounded = %t", mode, minimum, left, right, ok)
			}
			if ok {
				capacity := size - lo
				if typ.IsString() {
					capacity = hi - lo
				}
				if got.length < 0 || got.length > hi-lo || got.capacity < got.length || got.capacity > capacity {
					t.Fatalf("mode %d, length %d, [%d:%d]: got %+v", mode, size, lo, hi, got)
				}
			}
		}
	})
}

// A full slice must remain in bounds for any actual length at least
// minimum, even when the underlying allocation is larger still.
func FuzzFullEndWindow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("window.full", "window")
	const maxInt = int64(1<<63 - 1)
	for mode := range byte(4) {
		f.Add(int64(5), int64(3), int64(2), int64(1), mode)
		f.Add(maxInt, maxInt, maxInt, int64(0), mode)
		f.Add(int64(0), int64(0), int64(0), int64(0), mode)
	}
	f.Fuzz(func(t *testing.T, minimum, left, right, limit int64, mode byte) {
		if minimum < 0 || left < 0 || right < 0 || limit < 0 {
			return
		}
		buf := types.NewSlice(types.Types[types.TUINT8])
		x := ir.NewNameAt(pos, pkg.Lookup("s"), buf)
		x.Class = ir.PPARAM
		end := func(src *ir.Name, k int64) ir.Node {
			size := ir.NewUnaryExpr(pos, ir.OLEN, src)
			size.SetType(types.Types[types.TINT])
			if k == 0 {
				return size
			}
			sub := ir.NewBinaryExpr(pos, ir.OSUB, size, ir.NewInt(pos, k))
			sub.SetType(size.Type())
			return sub
		}
		var lo ir.Node = ir.NewInt(pos, left)
		if mode&1 != 0 {
			lo = end(x, left)
		}
		y := x
		if mode&2 != 0 {
			y = ir.NewNameAt(pos, pkg.Lookup("t"), buf)
		}
		s := ir.NewSliceExpr(pos, ir.OSLICE3, x, lo, end(x, right), end(y, limit))
		got, ok := endWindow(s, x, extent{minimum, maxInt})
		for _, size := range []int64{minimum, maxInt} {
			l, h, m := left, size-right, size-limit
			if mode&1 != 0 {
				l = size - left
			}
			valid := x == y && 0 <= l && l <= h && h <= m && m <= size
			if ok && !valid || size == minimum && ok != valid {
				t.Fatalf("mode %d, size %d, [%d:%d:%d]: bounded = %t", mode, size, l, h, m, ok)
			}
			if ok && (got.length < 0 || got.capacity < got.length || got.length > h-l || got.capacity > m-l || size == minimum && got != (extent{h - l, m - l})) {
				t.Fatalf("size %d, [%d:%d:%d]: got %+v", size, l, h, m, got)
			}
		}
	})
}

// Enumerate the concrete slices represented by three independent
// endpoint intervals. Both the decision to omit the bounds check and
// the minimum length and capacity of the new view must hold for each.
func TestEndpointIntervals(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("window.intervals", "window")
	buf := ir.NewNameAt(pos, pkg.Lookup("b"), types.NewSlice(types.Types[types.TUINT8]))
	integer := types.Types[types.TINT]
	i := ir.NewNameAt(pos, pkg.Lookup("i"), integer)
	j := ir.NewNameAt(pos, pkg.Lookup("j"), integer)
	k := ir.NewNameAt(pos, pkg.Lookup("k"), integer)
	var c checker
	c.setExtent(buf, extent{2, 4})
	var spans []indexInterval
	for lo := range uint64(6) {
		for hi := lo; hi <= 5; hi++ {
			spans = append(spans, interval(lo, hi))
		}
	}
	for _, a := range spans {
		c.arrayIndices.set(i, a)
		for _, b := range spans {
			c.arrayIndices.set(j, b)
			for _, d := range spans {
				c.arrayIndices.set(k, d)
				s := ir.NewSliceExpr(pos, ir.OSLICE3, buf, i, j, k)
				got := c.viewExtent(s)
				all := true
				for x := a.lo; x <= a.hi; x++ {
					for y := b.lo; y <= b.hi; y++ {
						for z := d.lo; z <= d.hi; z++ {
							if x > y || y > z || z > 4 {
								all = false
								continue
							}
							if got.length > int64(y-x) || got.capacity > int64(z-x) {
								t.Fatalf("%v %v %v: inferred %+v for b[%d:%d:%d]", a, b, d, got, x, y, z)
							}
						}
					}
				}
				if s.Bounded() != all {
					t.Fatalf("%v %v %v: bounded %t, want %t", a, b, d, s.Bounded(), all)
				}
			}
		}
	}
}

// Compare both parenthesizations with mathematical distances. Two
// nonnegative signed operands always fit in the unsigned sum, even
// when adding them in the index expression would overflow int.
func FuzzIndexFromEnd(f *testing.F) {
	old := typecheck.Target
	typecheck.Target = ir.NewPackage(true)
	f.Cleanup(func() { typecheck.Target = old })
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("index.tail", "tail")
	fn := ir.NewFunc(pos, pos, pkg.Lookup("fill"), types.NewSignature(nil, nil, nil))
	word := types.Types[types.TINT]
	i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
	buf := ir.NewNameAt(pos, pkg.Lookup("buf"), types.NewSlice(types.Types[types.TUINT8]))
	i.Curfn, buf.Curfn = fn, fn
	length := ir.NewUnaryExpr(pos, ir.OLEN, buf)
	length.SetType(word)
	binary := func(op ir.Op, x, y ir.Node) ir.Node {
		n := ir.NewBinaryExpr(pos, op, x, y)
		n.SetType(word)
		return n
	}
	for _, tc := range [][4]int64{
		{0, 4, 2, 6}, {0, 5, 2, 6}, {0, 4, 0, 6}, {1, 5, 0, 6}, {1, 2, -1, 2},
		{0, 1, 1<<63 - 1, 1<<63 - 1}, {0, 0, 1<<63 - 1, 1<<63 - 1},
	} {
		f.Add(tc[0], tc[1], tc[2], tc[3])
	}
	f.Fuzz(func(t *testing.T, low, high, offset, minimum int64) {
		if low < 0 || high < low || minimum < 0 {
			return
		}
		c := checker{fn: fn, intLimits: []intLimit{{x: i, low: low, high: high}}}
		k := ir.NewInt(pos, offset)
		want := offset >= 0 && (low > 0 || offset > 0) && uint64(high)+uint64(offset) <= uint64(minimum)
		for _, index := range []ir.Node{
			binary(ir.OSUB, binary(ir.OSUB, length, k), i),
			binary(ir.OSUB, length, binary(ir.OADD, k, i)),
		} {
			if got := c.indexFromEnd(index, buf, minimum); got != want {
				t.Fatalf("minimum %d, i in [%d,%d], offset %d: got %t for %v, want %t", minimum, low, high, offset, got, index, want)
			}
		}
	})
}
