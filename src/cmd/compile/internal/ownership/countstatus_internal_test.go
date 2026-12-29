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

// Each read returns either a zero count and nil or a
// negative count and a non-nil error. Explore the entire finite state
// space independently of the compiler's backward proof, including any
// number of iterations and any sequence of choices between the arms.
func FuzzCountStatus(f *testing.F) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("ownership.countstatus", "countstatus")
	word := types.Types[types.TINT]
	slice := types.NewSlice(types.Types[types.TUINT8])
	sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, slice)}, []*types.Field{
		types.NewField(pos, nil, word), types.NewField(pos, nil, types.ErrorType),
	})
	read := ir.NewFunc(pos, pos, pkg.Lookup("read"), sig)
	typecheck.Target = ir.NewPackage(true)
	typecheck.Target.OwnershipSummaries = map[*ir.Func]ir.OwnershipSummary{read: {CountParam: 1, ErrorResult: true}}
	for _, ops := range [][]byte{nil, {9}, {18}, {19}, {28}, {39}, {47}, {56, 49}, {64, 75, 49}, {1, 3}, {19, 18, 3, 1}, {28, 41, 2, 18, 7, 9}} {
		f.Add(ops, byte(0), byte(1))
		f.Add(ops, byte(2), byte(0))
		f.Add(ops, byte(1), byte(2))
		f.Add(ops, byte(5), byte(1))
		f.Add(ops, byte(4), byte(5))
	}
	f.Fuzz(func(t *testing.T, ops []byte, first, second byte) {
		fn := ir.NewFunc(pos, pos, pkg.Lookup("f"), types.NewSignature(nil, nil, nil))
		local := func(name string, typ *types.Type) *ir.Name {
			x := ir.NewNameAt(pos, pkg.Lookup(name), typ)
			x.Class, x.Curfn = ir.PAUTO, fn
			return x
		}
		n, other := local("n", word), local("other", word)
		counts := [3]*ir.Name{n, other, local("saved", word)}
		buf, flag := local("buf", slice), local("flag", types.Types[types.TBOOL])
		status := [3]*ir.Name{local("a", types.ErrorType), local("b", types.ErrorType), local("c", types.ErrorType)}
		call := func(dst, err *ir.Name) ir.Node {
			c := ir.NewCallExpr(pos, ir.OCALLFUNC, read.Nname, ir.Nodes{buf})
			c.SetType(sig.ResultsTuple())
			inner := ir.NewAssignListStmt(pos, ir.OAS2FUNC, nil, ir.Nodes{c})
			inner.Def = true
			for i, field := range sig.Results() {
				x := ir.NewNameAt(pos, pkg.LookupNum("tmp", i), field.Type)
				x.Class, x.Curfn, x.Defn = ir.PAUTO, fn, inner
				x.SetAutoTemp(true)
				inner.PtrInit().Append(ir.NewDecl(pos, ir.ODCL, x))
				inner.Lhs.Append(x)
			}
			values := ir.Nodes{ir.InitExpr(ir.Nodes{inner}, inner.Lhs[0]), inner.Lhs[1]}
			return ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{dst, err}, values)
		}
		nilErr := ir.NewNilExpr(pos, types.ErrorType)
		var arms [2]ir.Nodes
		ops = ops[:min(len(ops), 16)]
		for i, op := range ops {
			dst, src := status[op%3], status[(op/3)%3]
			var stmt ir.Node
			x, y := counts[op%3], counts[(op/3)%3]
			switch op / 9 % 9 {
			case 0:
				stmt = ir.NewAssignStmt(pos, dst, src)
			case 1:
				stmt = ir.NewAssignStmt(pos, dst, nilErr)
			case 2:
				stmt = call(n, dst)
			case 3:
				stmt = call(other, dst)
			case 4:
				stmt = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{dst, src}, ir.Nodes{src, dst})
			case 5:
				stmt = ir.NewAssignStmt(pos, x, y)
			case 6:
				stmt = ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{x, y}, ir.Nodes{y, x})
			case 7:
				stmt = ir.NewAssignStmt(pos, x, ir.NewInt(pos, 0))
			case 8:
				stmt = call(counts[2], dst)
			}
			arms[i%2].Append(stmt)
		}
		choose := ir.NewIfStmt(pos, flag, arms[0], arms[1])
		fn.Body = ir.Nodes{
			call(n, status[0]),
			ir.NewAssignStmt(pos, other, ir.NewInt(pos, 0)),
			ir.NewAssignStmt(pos, counts[2], n),
			ir.NewAssignStmt(pos, status[1], nilErr),
			ir.NewAssignStmt(pos, status[2], nilErr),
			ir.NewForStmt(pos, nil, flag, nil, ir.Nodes{choose}, false),
		}
		first, second = first%6, second%6
		for _, idx := range []byte{first, second} {
			var cond *ir.BinaryExpr
			if idx < 3 {
				cond = ir.NewBinaryExpr(pos, ir.ONE, status[idx], nilErr)
			} else {
				cond = ir.NewBinaryExpr(pos, ir.OLT, counts[idx-3], ir.NewInt(pos, 0))
			}
			cond.SetType(types.Types[types.TBOOL])
			fn.Body.Append(ir.NewIfStmt(pos, cond, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil))
		}
		window := ir.NewSliceExpr(pos, ir.OSLICE, buf, nil, n, nil)
		window.SetType(slice)
		fn.Body.Append(ir.NewAssignStmt(pos, local("s", slice), window))
		c := countProofs{windows: make(lengthWindows)}
		c.recordUses(fn, nil)
		if !window.Bounded() {
			original := func(i byte) bool { return i == 0 || i == 3 || i == 5 }
			if len(ops) == 0 && (original(first) || original(second)) {
				t.Fatal("lost the original read guard")
			}
			return
		}

		checkCountStatus(t, ops, first, second)
	})
}

type countState struct {
	negative [3]bool
	failed   [3]bool
}

// A read may replace either the checked count or only a status.
// The order of assignments within an arm is significant.
func (s countState) step(op byte, next map[countState]bool) {
	x, y := op%3, (op/3)%3
	switch kind := op / 9 % 9; kind {
	case 0:
		s.failed[x] = s.failed[y]
	case 1:
		s.failed[x] = false
	case 2, 3, 8:
		index := map[byte]int{2: 0, 3: 1, 8: 2}[kind]
		s.failed[x], s.negative[index] = true, true
		next[s] = true
		s.failed[x], s.negative[index] = false, false
	case 4:
		s.failed[x], s.failed[y] = s.failed[y], s.failed[x]
	case 5:
		s.negative[x] = s.negative[y]
	case 6:
		s.negative[x], s.negative[y] = s.negative[y], s.negative[x]
	case 7:
		s.negative[x] = false
	}
	next[s] = true
}

func checkCountStatus(t *testing.T, ops []byte, first, second byte) {
	queue := []countState{{}, {negative: [3]bool{true, false, true}, failed: [3]bool{true}}}
	seen := make(map[countState]bool)
	for i := 0; i < len(queue); i++ {
		v := queue[i]
		if seen[v] {
			continue
		}
		seen[v] = true
		blocked := func(i byte) bool {
			if i < 3 {
				return v.failed[i]
			}
			return v.negative[i-3]
		}
		if v.negative[0] && !blocked(first) && !blocked(second) {
			t.Fatalf("proved a negative count safe in state %+v", v)
		}
		for arm := range 2 {
			states := map[countState]bool{v: true}
			for j := arm; j < len(ops); j += 2 {
				next := make(map[countState]bool)
				for s := range states {
					s.step(ops[j], next)
				}
				states = next
			}
			for s := range states {
				queue = append(queue, s)
			}
		}
	}
}
