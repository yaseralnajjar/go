// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"slices"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

// An unsupported last operand must prevent extraction of the first
// receive. Compare slot addresses to distinguish repeated channel reads.
func FuzzReceiveAssignment(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("test.receive", "receive")
	local := func(name string, t *types.Type) *ir.Name {
		n := ir.NewNameAt(pos, pkg.Lookup(name), t)
		n.Class = ir.PAUTO
		return n
	}
	word := types.Types[types.TINT]
	ptr := types.NewPtr(word)
	x, p := local("x", word), local("p", ptr)
	words := local("words", types.NewChan(word, types.Cboth))
	owners := local("owners", types.NewChan(ptr, types.Cboth))
	shared := local("shared", owners.Type())
	shared.SetAddrtaken(true)
	recv := func(ch *ir.Name) *ir.UnaryExpr {
		r := ir.NewUnaryExpr(pos, ir.ORECV, ch)
		r.SetType(ch.Type().Elem())
		return r
	}
	withInit := recv(owners)
	withInit.SetInit(ir.Nodes{ir.NewBlockStmt(pos, nil)})
	load := ir.NewStarExpr(pos, p)
	load.SetType(word)
	alloc := ir.NewUnaryExpr(pos, ir.ONEW, ir.TypeNode(word))
	alloc.SetType(ptr)
	lit := ir.NewInt(pos, 7)
	lit.SetType(word)
	sig := types.NewSignature(nil, []*types.Field{types.NewField(pos, nil, word)}, []*types.Field{types.NewField(pos, nil, ptr)})
	factory := ir.NewFunc(pos, pos, pkg.Lookup("cell"), sig)
	call := func(fn, arg ir.Node) *ir.CallExpr {
		c := ir.NewCallExpr(pos, ir.OCALLFUNC, fn, ir.Nodes{arg})
		c.SetType(ptr)
		return c
	}

	const (
		keep = iota
		receive
		stage
		reject
	)
	operands := []struct {
		dst, src ir.Node
		action   int
	}{
		{p, recv(owners), receive},
		{x, recv(words), receive},
		{p, recv(shared), reject},
		{p, withInit, reject},
		{p, p, keep},
		{x, x, keep},
		{x, lit, keep},
		{x, load, reject},
		{p, alloc, reject},
		{load, x, reject},
		{p, call(factory.Nname, x), stage},
		{p, call(factory.Nname, lit), stage},
		{p, call(factory.Nname, load), reject},
		{p, call(local("indirect", sig), x), reject},
	}
	for i := range operands {
		f.Add([]byte{0, 1, 0, byte(i)})
	}
	f.Add([]byte{10, 4, 11})
	f.Fuzz(func(t *testing.T, input []byte) {
		if len(input) > 32 {
			return
		}
		// Start with a pointer destination to exercise mixed assignments.
		lhs, rhs := ir.Nodes{p}, ir.Nodes{p}
		var indices []int
		valid := true
		hasReceive := false
		for _, b := range input {
			op := operands[int(b)%len(operands)]
			switch op.action {
			case receive, stage:
				hasReceive = hasReceive || op.action == receive
				indices = append(indices, len(rhs))
			case reject:
				valid = false
			}
			lhs = append(lhs, op.dst)
			rhs = append(rhs, op.src)
		}
		stmt := ir.NewAssignListStmt(pos, ir.OAS2, lhs, rhs)
		before := slices.Clone(rhs)
		var plan receivePlan
		ok := plan.collect(stmt)
		if ok != valid || !slices.Equal(before, stmt.Rhs) {
			t.Fatalf("input %x: accepted %t, want %t, original operands intact %t", input, ok, valid, slices.Equal(before, stmt.Rhs))
		}
		if !ok {
			return
		}
		// Collection records candidate calls even in a receive-free
		// assignment. Only a receive authorizes lowering those slots.
		if plan.hasReceive != hasReceive {
			t.Fatalf("input %x: hasReceive = %t, want %t", input, plan.hasReceive, hasReceive)
		}
		if len(plan.slots) != len(indices) {
			t.Fatalf("input %x: collected %d expressions, want indices %v", input, len(plan.slots), indices)
		}
		for i, j := range indices {
			if plan.slots[i] != &stmt.Rhs[j] {
				t.Fatalf("input %x: wrong operand for expression %d, want %d", input, i, j)
			}
		}
	})
}
