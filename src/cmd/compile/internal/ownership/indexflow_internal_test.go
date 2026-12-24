// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"fmt"
	"go/constant"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func indexInt(x int64) ir.Node {
	return ir.NewBasicLit(src.NoXPos, types.Types[types.TINT], constant.MakeInt64(x))
}

// Enumerate the exact set of possible (i,j) pairs at a loop head.
// Every operation maps {-1,0,1,2} into itself. Each iteration can
// choose either arm and the loop may exit at any visit to the head.
func FuzzArrayIndexFlow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.indexflow", "indexflow")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 2)
	types.CalcSize(array)
	signature := types.NewSignature(nil, nil, nil)
	for a := range uint8(11) {
		f.Add(uint8(0), uint8(1), a, 10-a, uint8(6))
		f.Add(uint8(2), uint8(0), a, uint8(8), uint8(7))
	}
	f.Fuzz(func(t *testing.T, startI, startJ, left, right, post uint8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), signature)
		local := func(name string, typ *types.Type) *ir.Name {
			v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			v.Class, v.Curfn = ir.PAUTO, fn
			return v
		}
		i, j := local("i", word), local("j", word)
		x := local("x", array)
		flag := local("flag", types.Types[types.TBOOL])
		type pair struct{ i, j int64 }
		initial := pair{int64(startI%4) - 1, int64(startJ%4) - 1}
		step := func(v pair, k uint8) pair {
			switch k % 11 {
			case 0, 1, 2, 3:
				v.i = int64(k%11) - 1
			case 4, 5:
				v.j = int64(k%11) - 4
			case 6:
				v.i, v.j = v.j, v.i
			case 7:
				v.i = v.j
			case 8:
				v.i = 1 - v.i
			case 9:
				v.j = v.i
			}
			return v
		}
		inBounds := func(v int64) bool { return v == 0 || v == 1 }
		reachable := []pair{initial}
		seen := map[pair]bool{initial: true}
		head, exit := true, true
		for k := 0; k < len(reachable); k++ {
			v := reachable[k]
			head = head && inBounds(v.i)
			exit = exit && inBounds(step(v, post).i)
			for _, arm := range []uint8{left, right} {
				u := step(v, arm)
				if !seen[u] {
					seen[u] = true
					reachable = append(reachable, u)
				}
			}
		}

		assign := func(dst, src ir.Node) *ir.AssignStmt { return ir.NewAssignStmt(pos, dst, src) }
		operation := func(k uint8) ir.Node {
			switch k % 11 {
			case 0, 1, 2, 3:
				return assign(i, indexInt(int64(k%11)-1))
			case 4, 5:
				return assign(j, indexInt(int64(k%11)-4))
			case 6:
				return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{i, j}, ir.Nodes{j, i})
			case 7:
				return assign(i, j)
			case 8:
				sub := ir.NewBinaryExpr(pos, ir.OSUB, indexInt(1), i)
				sub.SetType(word)
				return assign(i, sub)
			case 9:
				return assign(j, i)
			default:
				return assign(i, i)
			}
		}
		initI, initJ := assign(i, indexInt(initial.i)), assign(j, indexInt(initial.j))
		initI.Def, i.Defn = true, initI
		initJ.Def, j.Defn = true, initJ
		before, after := ir.NewIndexExpr(pos, x, i), ir.NewIndexExpr(pos, x, i)
		before.SetType(word)
		after.SetType(word)
		reflected := func() *ir.IndexExpr {
			sub := ir.NewBinaryExpr(pos, ir.OSUB, indexInt(1), i)
			sub.SetType(word)
			at := ir.NewIndexExpr(pos, x, sub)
			at.SetType(word)
			return at
		}
		mirrorHead, mirrorExit := reflected(), reflected()
		// At the same program points the value can fit the array
		// without being constant enough to replace a slice endpoint.
		buf := local("buf", types.NewSlice(word))
		window := func() *ir.SliceExpr {
			v := ir.NewSliceExpr(pos, ir.OSLICE, buf, nil, i, nil)
			v.SetType(buf.Type())
			return v
		}
		headView, exitView := window(), window()
		choose := ir.NewIfStmt(pos, flag, ir.Nodes{operation(left)}, ir.Nodes{operation(right)})
		loop := ir.NewForStmt(pos, nil, flag, nil, ir.Nodes{assign(before, indexInt(1)), assign(mirrorHead, indexInt(1)), assign(buf, headView), choose}, false)
		fn.Body = ir.Nodes{initI, initJ, loop, operation(post), assign(after, indexInt(2)), assign(mirrorExit, indexInt(2)), assign(buf, exitView), assign(i, indexInt(3))}
		resolveIndexNames(fn, nil)
		checkView := func(view *ir.SliceExpr, want int64) {
			if view.Bounded() {
				t.Fatal("a constant endpoint cannot prove the slice capacity")
			}
			if view.High != i && (!ir.IsConst(view.High, constant.Int) || ir.Int64Val(view.High) != want) {
				t.Fatalf("endpoint %v excludes reachable value %d (states %v)", view.High, want, reachable)
			}
		}
		for _, v := range reachable {
			checkView(headView, v.i)
			checkView(exitView, step(v, post).i)
		}
		if mirrorHead.Bounded() != head || mirrorExit.Bounded() != exit {
			t.Fatalf("reflected index: start %v, reachable %v: got %t/%t want %t/%t", initial, reachable, mirrorHead.Bounded(), mirrorExit.Bounded(), head, exit)
		}
		if before.Bounded() != head || after.Bounded() != exit || before.Index != i || after.Index != i {
			t.Fatalf("start %v, arms %d/%d, post %d, reachable %v: got %t/%t want %t/%t", initial, left%11, right%11, post%11, reachable, before.Bounded(), after.Bounded(), head, exit)
		}
	})
}

// A late assignment should not require walking back to the definition
// independently for each earlier element access.
func BenchmarkArrayIndexFlow(b *testing.B) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.benchindexflow", "benchindexflow")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 2)
	types.CalcSize(array)
	for _, count := range []int{16, 128, 1024} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
			x := ir.NewNameAt(pos, pkg.Lookup("x"), array)
			i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
			i.Class, i.Curfn, x.Class, x.Curfn = ir.PAUTO, fn, ir.PAUTO, fn
			init := ir.NewAssignStmt(pos, i, indexInt(1))
			init.Def, i.Defn = true, init
			fn.Body = ir.Nodes{init}
			var uses []*ir.IndexExpr
			for range count {
				idx := ir.NewIndexExpr(pos, x, i)
				idx.SetType(word)
				uses = append(uses, idx)
				fn.Body.Append(ir.NewAssignStmt(pos, idx, indexInt(1)))
			}
			fn.Body.Append(ir.NewAssignStmt(pos, i, indexInt(2)))
			b.ReportAllocs()
			for b.Loop() {
				for _, at := range uses {
					at.SetBounded(false)
				}
				resolveIndexNames(fn, nil)
				if !uses[count-1].Bounded() {
					b.Fatal("lost array bound")
				}
			}
		})
	}
}

func TestArrayIndexConversion(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT]
	n := ir.NewNameAt(pos, types.NewPkg("ownership.indexwidth", "indexwidth").Lookup("n"), word)
	for _, tc := range []struct {
		kind         types.Kind
		mask, length int64
		fits         bool
	}{
		{types.TINT8, 127, 128, true},
		{types.TINT8, 127, 127, false},
		{types.TINT8, 128, 256, false},
		{types.TINT8, 255, 256, false},
		{types.TUINT8, 255, 256, true},
		{types.TUINT8, 255, 255, false},
		{types.TUINT16, 255, 256, true},
		{types.TINT16, 32768, 65536, false},
		{types.TINT64, 255, 256, true},
		{types.TUINT64, 255, 255, false},
	} {
		masked := ir.NewBinaryExpr(pos, ir.OAND, n, indexInt(tc.mask))
		masked.SetType(word)
		conv := ir.NewConvExpr(pos, ir.OCONV, types.Types[tc.kind], masked)
		if got := indexFits(conv, tc.length); got != tc.fits {
			t.Errorf("%v(n & %d) in [0,%d): got %t, want %t", tc.kind, tc.mask, tc.length, got, tc.fits)
		}
	}
}

// Exercise effects that have no separate store at the surrounding
// statement's exit. A diagnostic elsewhere must not mask an unsound
// bounds proof in the IR.
func TestArrayIndexEffects(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.indexeffects", "indexeffects")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 2)
	types.CalcSize(array)
	for _, kind := range []string{"unchanged", "select", "range", "initializer", "goto", "shared", "address", "capture", "length", "last store", "last invalid"} {
		t.Run(kind, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
			x := ir.NewNameAt(pos, pkg.Lookup("x"), array)
			i := ir.NewNameAt(pos, pkg.Lookup("i"), word)
			i.Class, i.Curfn, x.Class, x.Curfn = ir.PAUTO, fn, ir.PAUTO, fn
			init := ir.NewAssignStmt(pos, i, indexInt(1))
			init.Def, i.Defn = true, init
			at := ir.NewIndexExpr(pos, x, i)
			at.SetType(word)
			store := ir.NewAssignStmt(pos, at, indexInt(9))
			bad := ir.NewAssignStmt(pos, i, indexInt(2))
			buf := ir.NewNameAt(pos, pkg.Lookup("buf"), types.NewSlice(word))
			buf.Class, buf.Curfn = ir.PAUTO, fn
			view := ir.NewSliceExpr(pos, ir.OSLICE, buf, nil, i, nil)
			view.SetType(buf.Type())
			fn.Body = ir.Nodes{init}
			switch kind {
			case "select":
				ch := ir.NewNameAt(pos, pkg.Lookup("ch"), types.NewChan(word, types.Cboth))
				recv := ir.NewUnaryExpr(pos, ir.ORECV, ch)
				recv.SetType(word)
				comm := ir.NewCommStmt(pos, ir.NewAssignStmt(pos, i, recv), nil)
				fn.Body.Append(ir.NewSelectStmt(pos, []*ir.CommClause{comm}))
			case "range":
				fn.Body.Append(ir.NewRangeStmt(pos, nil, i, x, nil, false))
			case "initializer":
				add := ir.NewBinaryExpr(pos, ir.OADD, indexInt(1), i)
				add.SetType(word)
				add.SetInit(ir.Nodes{bad})
				fn.Body.Append(ir.NewAssignStmt(pos, ir.NewNameAt(pos, pkg.Lookup("sink"), word), add))
			case "goto":
				fn.Body.Append(ir.NewBranchStmt(pos, ir.OGOTO, pkg.Lookup("L")))
			case "shared":
				fn.Body.Append(ir.NewAssignStmt(pos, at, indexInt(3)), ir.NewAssignStmt(pos, buf, view), bad)
			case "address":
				i.SetAddrtaken(true)
			case "capture":
				inner := ir.NewFunc(pos, pos, pkg.Lookup("inner"), types.NewSignature(nil, nil, nil))
				ir.NewClosureVar(pos, inner, i)
				cl := &ir.ClosureExpr{Func: inner}
				cl.SetType(inner.Type())
				fn.Body.Append(ir.NewAssignStmt(pos, ir.NewNameAt(pos, pkg.Lookup("sinkFunc"), inner.Type()), cl))
			case "length":
				y := ir.NewNameAt(pos, pkg.Lookup("y"), types.NewArray(word, 3))
				other := ir.NewIndexExpr(pos, y, i)
				other.SetType(word)
				fn.Body.Append(bad, ir.NewAssignStmt(pos, other, indexInt(4)))
			case "last store", "last invalid":
				a, b := indexInt(2), indexInt(0)
				if kind == "last invalid" {
					a, b = b, a
				}
				fn.Body.Append(ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{i, i}, ir.Nodes{a, b}))
			}
			fn.Body.Append(store, ir.NewAssignStmt(pos, buf, view), ir.NewAssignStmt(pos, i, indexInt(3)))
			resolveIndexNames(fn, nil)
			if kind == "unchanged" {
				if bound(view.High, -1) != 1 || view.Bounded() {
					t.Error("expected an exact endpoint with an independent capacity check")
				}
			} else if view.High != i || view.Bounded() {
				t.Error("an unproven endpoint was folded or marked in bounds")
			}
			if want := kind == "last store" || kind == "unchanged"; at.Bounded() != want || at.Index != i {
				t.Errorf("got bounded=%t, want %t, index retained=%t", at.Bounded(), want, at.Index == i)
			}
		})
	}
}

// Compare bounds at three different reads of a reused range variable.
// The implicit assignment happens only on the edge into the body. The
// exit can see either the initial value or the last explicit assignment.
func FuzzRangeIndexFlow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.rangeindex", "rangeindex")
	word := types.Types[types.TINT]
	array := types.NewArray(word, 3)
	types.CalcSize(array)
	sig := types.NewSignature(nil, nil, nil)
	for kind := range uint8(6) {
		f.Add(kind, uint8(3), int8(-1), int8(1))
		f.Add(kind, uint8(4), int8(0), int8(3))
		f.Add(kind, uint8(0), int8(2), int8(1))
	}
	f.Fuzz(func(t *testing.T, kind, count uint8, initial, last int8) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), sig)
		local := func(name string, typ *types.Type) *ir.Name {
			v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			v.Class, v.Curfn = ir.PAUTO, fn
			return v
		}
		i := local("i", word)
		x := local("x", array)
		at := func() *ir.IndexExpr {
			n := ir.NewIndexExpr(pos, x, i)
			n.SetType(word)
			return n
		}
		assign := func(dst, src ir.Node) *ir.AssignStmt { return ir.NewAssignStmt(pos, dst, src) }
		init := assign(i, indexInt(int64(initial)))
		init.Def, i.Defn = true, init
		head, body, exit := at(), at(), at()
		stmts := ir.Nodes{assign(head, indexInt(0)), assign(i, indexInt(int64(last))), assign(body, indexInt(1))}
		var key, value, source ir.Node = i, nil, indexInt(int64(count))
		keyFits := count > 0 && count <= 3
		switch kind % 6 {
		case 1:
			source, keyFits = x, true
		case 2:
			source, keyFits = local("p", types.NewPtr(array)), true
		case 3:
			source, keyFits = local("c", types.NewChan(word, types.Cboth)), false
		case 4:
			key, value, source, keyFits = nil, i, x, false
		case 5:
			value, source, keyFits = i, x, false
		}
		loop := ir.NewRangeStmt(pos, key, value, source, stmts, false)
		fn.Body = ir.Nodes{init, loop, assign(exit, indexInt(2)), assign(i, indexInt(3))}
		resolveIndexNames(fn, nil)
		lastFits := last >= 0 && last < 3
		exitFits := initial >= 0 && initial < 3 && lastFits
		if head.Bounded() != keyFits || body.Bounded() != lastFits || exit.Bounded() != exitFits ||
			head.Index != i || body.Index != i || exit.Index != i {
			t.Fatalf("entry, body, exit bounds = %t, %t, %t, want %t, %t, %t",
				head.Bounded(), body.Bounded(), exit.Bounded(), keyFits, lastFits, exitFits)
		}
	})
}

// Compare local count proofs with every reachable (index, length)
// pair. The loop can exit immediately, take either arm any number of
// times or replace the header without changing the saved count.
func TestLocalCountStates(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.countflow", "countflow")
	word := types.Types[types.TINT]
	slice := types.NewSlice(word)
	signature := types.NewSignature(nil, nil, nil)
	check := func(start, length int64, left, right int) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), signature)
		local := func(name string, typ *types.Type) *ir.Name {
			v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			v.Class, v.Curfn = ir.PAUTO, fn
			return v
		}
		i, buf := local("i", word), local("buf", slice)
		flag := local("flag", types.Types[types.TBOOL])
		literal := func(n int64) *ir.CompLitExpr {
			v := ir.NewCompLitExpr(pos, ir.OSLICELIT, slice, nil)
			v.Len = n
			return v
		}
		arm := func(k int) ir.Nodes {
			switch k {
			case 0, 1, 2, 3, 4:
				return ir.Nodes{ir.NewAssignStmt(pos, i, indexInt(int64(k)-1))}
			case 5, 6, 7:
				return ir.Nodes{ir.NewAssignStmt(pos, buf, literal(int64(k)-5))}
			default:
				n := ir.NewUnaryExpr(pos, ir.OLEN, buf)
				n.SetType(word)
				return ir.Nodes{ir.NewAssignStmt(pos, i, n)}
			}
		}
		type state struct{ i, n int64 }
		first := state{start, length}
		at := ir.NewIndexExpr(pos, buf, i)
		at.SetType(word)
		window := ir.NewSliceExpr(pos, ir.OSLICE, buf, nil, i, nil)
		window.SetType(slice)
		choose := ir.NewIfStmt(pos, flag, arm(left), arm(right))
		fn.Body = ir.Nodes{
			ir.NewAssignStmt(pos, buf, literal(first.n)),
			ir.NewAssignStmt(pos, i, indexInt(first.i)),
			ir.NewForStmt(pos, nil, flag, nil, ir.Nodes{choose}, false),
			ir.NewAssignStmt(pos, local("x", word), at),
			ir.NewAssignStmt(pos, local("s", slice), window),
		}
		c := countProofs{windows: make(lengthWindows)}
		c.recordUses(fn, promotedSlices{})
		if at.Bounded() || window.Bounded() || len(c.windows) != 0 {
			t.Fatal("field pass marked an unrelated header")
		}
		c.recordUses(fn, promotedSlices{buf: recordFieldSlice})
		indexOK, windowOK := at.Bounded(), window.Bounded()
		at.SetBounded(false)
		window.SetBounded(false)
		c.windows = make(lengthWindows)
		c.recordUses(fn, nil)
		if at.Bounded() != indexOK || window.Bounded() != windowOK {
			t.Fatal("field and local proofs disagree")
		}
		if window.Bounded() != (c.windows[window] == buf) {
			t.Fatal("window proof lost its header")
		}
		seen := map[state]bool{first: true}
		queue := []state{first}
		for j := 0; j < len(queue); j++ {
			v := queue[j]
			if at.Bounded() && (v.i < 0 || v.i >= v.n) || window.Bounded() && (v.i < 0 || v.i > v.n) {
				t.Fatalf("reachable %v: index bounded %t, window bounded %t", v, at.Bounded(), window.Bounded())
			}
			for _, k := range []int{left, right} {
				next := v
				switch {
				case k < 5:
					next.i = int64(k) - 1
				case k < 8:
					next.n = int64(k) - 5
				default:
					next.i = v.n
				}
				if !seen[next] {
					seen[next] = true
					queue = append(queue, next)
				}
			}
		}
	}
	for i := int64(-1); i <= 3; i++ {
		for n := range int64(3) {
			for left := range 9 {
				for right := 0; right <= left; right++ {
					check(i, n, left, right)
				}
			}
		}
	}
}

// Bounds can come from separate edges. A stale lower or upper bound
// must not survive a write, even one that maps the interval to itself.
func TestIndexGuardFlow(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.indexguard", "indexguard")
	word := types.Types[types.TINT]
	for _, edit := range []string{"both", "commute", "only low", "only high", "stale", "copy", "reflected", "strict", "wide", "address", "bypass"} {
		t.Run(edit, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("lookup"), types.NewSignature(nil, nil, nil))
			x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
			x.Class, x.Curfn = ir.PPARAM, fn
			y := ir.NewNameAt(pos, pkg.Lookup("y"), word)
			y.Class, y.Curfn = ir.PAUTO, fn
			data := ir.NewNameAt(pos, pkg.Lookup("data"), types.NewArray(word, 4))
			data.Class, data.Curfn = ir.PAUTO, fn
			types.CalcSize(data.Type())
			guard := func(a ir.Node, op ir.Op, b ir.Node) *ir.IfStmt {
				test := ir.NewBinaryExpr(pos, op, a, b)
				test.SetType(types.Types[types.TBOOL])
				return ir.NewIfStmt(pos, test, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
			}
			if edit == "address" {
				x.SetAddrtaken(true)
			}
			if edit != "only high" {
				low := guard(x, ir.OLT, indexInt(0))
				if edit == "commute" {
					low = guard(indexInt(0), ir.OGT, x)
				}
				fn.Body.Append(low)
			}
			i := x
			switch edit {
			case "copy", "reflected":
				var src ir.Node = x
				if edit == "reflected" {
					src = ir.NewBinaryExpr(pos, ir.OSUB, indexInt(3), x)
					src.SetType(word)
				}
				fn.Body.Append(ir.NewAssignStmt(pos, y, src))
				i = y
			case "stale":
				fn.Body.Append(ir.NewAssignStmt(pos, x, indexInt(-1)))
			}
			high := guard(i, ir.OGE, indexInt(4))
			switch edit {
			case "only low":
			case "commute":
				fn.Body.Append(guard(indexInt(4), ir.OLE, i))
			case "strict":
				fn.Body.Append(guard(i, ir.OGT, indexInt(4)))
			case "wide":
				fn.Body.Append(guard(i, ir.OGE, indexInt(5)))
			case "bypass":
				fn.Body.Append(ir.NewIfStmt(pos, ir.NewBool(pos, false), ir.Nodes{high}, nil))
			default:
				fn.Body.Append(high)
			}
			at := ir.NewIndexExpr(pos, data, i)
			at.SetType(word)
			fn.Body.Append(ir.NewAssignStmt(pos, at, indexInt(0)))
			resolveIndexNames(fn, nil)
			if want := edit == "both" || edit == "commute" || edit == "copy"; at.Bounded() != want {
				t.Fatalf("bounded = %v, want %v", at.Bounded(), want)
			}
		})
	}
}

// Error lowering may leave a store after a return in an arm. Flipping
// that return must make the same store invalidate the count.
func TestCountReachability(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.countreach", "countreach")
	word := types.Types[types.TINT]
	slice := types.NewSlice(word)
	for _, tc := range []struct {
		name                        string
		stop, negative, replace, ok bool
	}{
		{"dead store", true, false, false, true},
		{"live store", false, false, false, false},
		{"negative input", true, true, false, false},
		{"live replacement", false, false, true, false},
		{"dead replacement", true, false, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
			local := func(name string, typ *types.Type) *ir.Name {
				v := ir.NewNameAt(pos, pkg.Lookup(name), typ)
				v.Class, v.Curfn = ir.PAUTO, fn
				return v
			}
			x, buf := local("x", word), local("buf", slice)
			flag := local("flag", types.Types[types.TBOOL])
			k := int64(3)
			if tc.negative {
				k = -1
			}
			length := ir.NewUnaryExpr(pos, ir.OLEN, buf)
			length.SetType(word)
			short := ir.NewBinaryExpr(pos, ir.OLT, length, x)
			short.SetType(types.Types[types.TBOOL])
			var arm ir.Nodes
			if tc.stop {
				arm.Append(ir.NewReturnStmt(pos, nil))
			}
			if tc.replace {
				arm.Append(ir.NewAssignStmt(pos, buf, ir.NewCompLitExpr(pos, ir.OSLICELIT, slice, nil)))
			} else {
				arm.Append(ir.NewAssignStmt(pos, x, indexInt(-1)))
			}
			window := ir.NewSliceExpr(pos, ir.OSLICE, buf, x, nil, nil)
			window.SetType(slice)
			fn.Body = ir.Nodes{
				ir.NewAssignStmt(pos, x, indexInt(k)),
				ir.NewIfStmt(pos, short, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil),
				ir.NewIfStmt(pos, flag, arm, nil),
				ir.NewAssignStmt(pos, local("v", slice), window),
			}
			c := countProofs{windows: make(lengthWindows)}
			c.recordUses(fn, nil)
			if window.Bounded() != tc.ok {
				t.Fatalf("bounded = %v, want %v", window.Bounded(), tc.ok)
			}
		})
	}
}
