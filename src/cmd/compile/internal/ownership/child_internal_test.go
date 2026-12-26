// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"internal/abi/ownershipabi"
	"math"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestDescendantIntervals(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	id := new(ir.Name)
	id.SetType(types.Types[types.TINT])
	const (
		step  = ownershipabi.ChildOffset
		limit = ownershipabi.MaxWorkerEntry
	)
	for _, tc := range []struct {
		base, count int64
		valid       bool
	}{
		{0, 1, false}, {1, 1, true}, {step - 2, 2, false}, {step - 1, 1, false},
		{step, 1, false}, {step + 1, 4, true}, {3 * step, 1, false}, {3*step + 1, 257, true},
		{limit, 1, true}, {limit - 7, 8, true}, {limit - 7, 9, false}, {limit + 3, 1, false},
		{math.MinInt64, 1, false}, {math.MaxInt64, 1, false},
	} {
		test := ir.NewBinaryExpr(pos, ir.OEQ, id, ir.NewInt(pos, tc.base))
		if tc.count != 1 {
			sub := ir.NewBinaryExpr(pos, ir.OSUB, id, ir.NewInt(pos, tc.base))
			sub.SetType(id.Type())
			key := ir.NewConvExpr(pos, ir.OCONVNOP, types.Types[types.TUINT], sub)
			test = ir.NewBinaryExpr(pos, ir.OLT, key, ir.NewInt(pos, tc.count))
		}
		if workerInterval(test, id, tc.base, tc.count, 1) != tc.valid {
			t.Errorf("base %d, count %d: want valid=%t", tc.base, tc.count, tc.valid)
		}
	}
}

// Walk each chain afresh in the oracle. Any walk of n edges on n
// vertices must have repeated a vertex, including a one-node cycle.
func FuzzChildDepths(f *testing.F) {
	f.Add([]byte{1, 2, 3, 4, 255})
	f.Add([]byte{1, 2, 3, 1})
	f.Add([]byte{1, 2, 255, 1, 3})
	f.Add([]byte{0})
	f.Fuzz(func(t *testing.T, b []byte) {
		b = b[:min(len(b), 128)]
		nodes := make([]ir.Func, len(b))
		plans := make(map[*ir.Func]childLaunch)
		for i, v := range b {
			if int(v) < len(nodes) {
				stmt := new(ir.GoDeferStmt)
				nodes[i].Body = ir.Nodes{stmt}
				switch (i + int(v)) % 4 {
				case 0:
					nodes[i].Pragma = ir.Noinline
				case 1:
					nodes[i].Body = append(nodes[i].Body, new(ir.ReturnStmt))
				}
				plans[&nodes[i]] = childLaunch{sites: []childSite{{stmt: stmt, target: &ir.Name{Func: &nodes[v]}, tag: int64(v) + 1}}}
			}
		}
		ok := childCounts(plans)
		for i := range b {
			depth := 0
			for j := i; int(b[j]) < len(b); j = int(b[j]) {
				depth++
				if depth == len(b) {
					if ok {
						t.Fatalf("accepted cycle from %d", i)
					}
					return
				}
			}
			if ok {
				var want *ir.Func
				for j := i; int(b[j]) < len(b) && (j+int(b[j]))%4 >= 2; j = int(b[j]) {
					want = &nodes[b[j]]
				}
				got := plans[&nodes[i]].entry
				if (got == nil) != (want == nil) || got != nil && got.Func != want {
					t.Fatalf("node %d: wrong forwarding target", i)
				}
			}
			if got := plans[&nodes[i]].count; ok && got != int64(depth) {
				t.Fatalf("node %d: got depth %d, want %d", i, got, depth)
			}
		}
		if !ok {
			t.Fatal("rejected acyclic graph")
		}
	})
}

// Resolve leaves first, independent of the compiler's depth-first walk.
// A node cannot be resolved until every outgoing edge is accounted for.
func FuzzChildCounts(f *testing.F) {
	f.Add([]byte{1, 2, 3, 255, 3, 255, 255, 255})
	f.Add([]byte{1, 2, 255, 255, 0, 1})
	f.Add([]byte{1, 1, 255, 255})
	f.Add([]byte{1, 1, 255, 255, 1})
	f.Add([]byte{1, 1, 255, 255, 2})
	f.Add([]byte{1, 1, 255, 255, 3})
	for _, n := range []int{30, 31} {
		var b []byte
		for i := range n {
			b = append(b, byte(i+1), byte(i+1))
		}
		f.Add(append(b, 255, 255))
	}
	f.Fuzz(func(t *testing.T, b []byte) {
		n := min(len(b)/2, 64)
		nodes := make([]ir.Func, n)
		graph := make(map[*ir.Func]childLaunch)
		var flags byte
		if len(b) > 2*n {
			flags = b[2*n]
		}
		for i := range nodes {
			var p childLaunch
			for _, v := range b[i*2 : i*2+2] {
				if int(v) < n {
					p.sites = append(p.sites, childSite{stmt: new(ir.GoDeferStmt), target: &ir.Name{Func: &nodes[v]}, tag: int64(v) + 1})
				}
			}
			if len(p.sites) != 0 {
				for _, site := range p.sites {
					nodes[i].Body.Append(site.stmt)
				}
				switch flags & 3 {
				case 1:
					nodes[i].Pragma = ir.Noinline
				case 2:
					nodes[i].Body.Append(new(ir.ReturnStmt))
				case 3:
					nodes[i].Body[0] = new(ir.GoDeferStmt)
				}
				graph[&nodes[i]] = p
			}
		}
		ok := childCounts(graph)
		counts := make([]int64, n)
		for pass := 0; pass < n; pass++ {
			changed := false
		next:
			for i := range nodes {
				if counts[i] != 0 {
					continue
				}
				total := int64(1) // include this worker
				for _, v := range b[i*2 : i*2+2] {
					if int(v) >= n {
						continue
					}
					if counts[v] == 0 {
						continue next
					}
					total += counts[v]
				}
				if total > ownershipabi.MaxWorkerID {
					if ok {
						t.Fatalf("accepted %d workers at node %d", total, i)
					}
					return
				}
				counts[i] = total
				changed = true
			}
			if !changed {
				break
			}
		}
		for i, total := range counts {
			if total == 0 {
				if ok {
					t.Fatalf("accepted a cycle reachable from %d", i)
				}
				return
			}
			// Use the original graph to check eligibility independently
			// of the compiler's descendant counts.
			left, right := int(b[2*i]), int(b[2*i+1])
			want := flags&3 == 0 && left < n && right < n && counts[left] == 1 && counts[right] == 1
			if got := graph[&nodes[i]].group; ok && got != want {
				t.Fatalf("node %d: direct launch %v, want %v", i, got, want)
			}
			if got := graph[&nodes[i]].count; ok && got != total-1 {
				t.Fatalf("node %d: got %d descendants, want %d", i, got, total-1)
			}
		}
		if !ok {
			t.Fatal("rejected bounded acyclic graph")
		}
	})
}

func childGuardFactory() func(int64, int64) *ir.IfStmt {
	initReleaseTestTypes()
	pos := src.NoXPos
	integer := types.Types[types.TINT]
	param := func() *types.Field { return types.NewField(pos, nil, integer) }
	word := types.Types[types.TUINT64]
	sig := types.NewSignature(nil, []*types.Field{param(), param(), param(), types.NewField(pos, nil, word), types.NewField(pos, nil, word), types.NewField(pos, nil, types.Types[types.TBOOL]), types.NewField(pos, nil, types.NewSlice(word))}, []*types.Field{types.NewField(pos, nil, types.Types[types.TBOOL])})
	fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawnChild"), sig)
	return func(tag, ordinal int64) *ir.IfStmt {
		a, b := ir.NewInt(pos, tag), ir.NewInt(pos, ordinal)
		a.SetType(integer)
		b.SetType(integer)
		call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{a, b, ir.NewZero(pos, integer), ir.NewZero(pos, word), ir.NewZero(pos, word), ir.NewZero(pos, types.Types[types.TBOOL]), ir.NewNilExpr(pos, types.NewSlice(word))})
		call.SetType(types.Types[types.TBOOL])
		return ir.NewIfStmt(pos, call, ir.Nodes{ir.NewReturnStmt(pos, nil)}, nil)
	}
}

// A child can rely on its parent's exit only when there is no
// continuation, including compiler-inserted cleanup. The operand
// must be false until after the entire body has passed the audit.
func TestTerminalChild(t *testing.T) {
	guard := childGuardFactory()
	pos := src.NoXPos
	plan := childLaunch{sites: []childSite{{tag: 1}}}
	for _, tc := range []struct {
		name string
		want bool
	}{
		{"last", true},
		{"another statement", false},
		{"inside branch", true},
		{"before join", false},
		{"inside loop", false},
		{"case", true},
		{"fallthrough", false},
		{"cleanup", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			b := guard(1, 1)
			body := ir.Nodes{b}
			switch tc.name {
			case "another statement":
				body.Append(ir.NewReturnStmt(pos, nil))
			case "inside branch", "before join":
				block := ir.NewBlockStmt(pos, body)
				body = ir.Nodes{ir.NewIfStmt(pos, ir.NewBool(pos, true), nil, ir.Nodes{block})}
				if tc.name == "before join" {
					body.Append(ir.NewReturnStmt(pos, nil))
				}
			case "inside loop":
				body = ir.Nodes{ir.NewForStmt(pos, nil, nil, nil, body, false)}
			case "case", "fallthrough":
				if tc.name == "fallthrough" {
					body.Append(ir.NewBranchStmt(pos, ir.OFALL, nil))
				}
				first := ir.NewCaseStmt(pos, ir.Nodes{ir.NewBool(pos, true)}, body)
				last := ir.NewCaseStmt(pos, nil, nil)
				body = ir.Nodes{ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{first, last})}
			case "cleanup":
				b.Body = append(ir.Nodes{ir.NewBlockStmt(pos, nil)}, b.Body...)
			}
			markTerminalChildren(body)
			if got := ir.BoolVal(b.Cond.(*ir.CallExpr).Args[5]); got != tc.want {
				t.Fatalf("terminal = %t, want %t", got, tc.want)
			}
			if tc.want && validChildGuards(ir.Nodes{b}, plan) {
				t.Fatal("accepted a terminal flag before the audit")
			}
		})
	}
}

func TestChildGuards(t *testing.T) {
	guard := childGuardFactory()
	pos := src.NoXPos
	sites := []childSite{{tag: 4}, {tag: 1}}
	a, b := guard(4, 1), guard(1, 2)
	bad := guard(1, 2)
	bad.Body = nil
	for _, tc := range []struct {
		name string
		body ir.Nodes
		ok   bool
	}{
		{"ordered", ir.Nodes{a, b}, true},
		{"missing", ir.Nodes{a}, false},
		{"duplicate", ir.Nodes{a, b, b}, false},
		{"ordinal", ir.Nodes{a, guard(1, 1)}, false},
		{"wrong target", ir.Nodes{a, guard(4, 2)}, false},
		{"missing cancellation", ir.Nodes{a, bad}, false},
		{"nested", ir.Nodes{a, ir.NewBlockStmt(pos, ir.Nodes{b})}, false},
		{"hidden", ir.Nodes{a, ir.NewBlockStmt(pos, ir.Nodes{b}), b}, false},
	} {
		if validChildGuards(tc.body, childLaunch{sites: sites}) != tc.ok {
			t.Errorf("%s: expected valid=%t", tc.name, tc.ok)
		}
	}
	cond := ir.NewBool(pos, true)
	outer := ir.NewIfStmt(pos, cond, ir.Nodes{a}, nil)
	inner := ir.NewIfStmt(pos, cond, nil, ir.Nodes{b})
	outer.Else = ir.Nodes{inner}
	plan := childLaunch{sites: sites, arms: []childArm{
		{&outer.Body, 0, 1}, {&inner.Else, 1, 2}, {&outer.Else, 1, 2},
	}}
	check := func(want bool) {
		t.Helper()
		if validChildGuards(ir.Nodes{outer}, plan) != want {
			t.Fatalf("expected valid=%t", want)
		}
	}
	check(true)
	inner.Body, inner.Else = inner.Else, nil
	check(false)
	inner.Body, inner.Else = nil, inner.Body
	outer.Else = ir.Nodes{b}
	check(false)
	outer.Else = ir.Nodes{inner}
	a.Body = append(ir.Nodes{guard(1, 2)}, a.Body...)
	check(false)
	a.Body = a.Body[1:]
	outer.SetInit(ir.Nodes{guard(4, 1)})
	check(false)
	outer.SetInit(nil)
	check(true)

}

func TestGroupSpawnOperands(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	word := types.Types[types.TINT]
	args := []*types.Field{types.NewField(pos, nil, types.Types[types.TBOOL]), types.NewField(pos, nil, word), types.NewField(pos, nil, word)}
	fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipSpawn"), types.NewSignature(nil, args, nil))
	local := func(s string) *ir.Name { return ir.NewNameAt(pos, fn.Sym().Pkg.Lookup(s), word) }
	key, other := local("i"), local("j")
	edges := []childSite{{tag: 1}, {tag: 2}, {tag: 2}}
	spawn := func(tag, base int64, x ir.Node) ir.Node {
		var v ir.Node = ir.NewInt(pos, base+tag*ownershipabi.ChildOffset)
		v.SetType(word)
		if x != nil {
			v = ir.NewBinaryExpr(pos, ir.OADD, v, x)
			v.SetType(word)
		}
		return ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{ir.NewBool(pos, false), v, ir.NewInt(pos, 1)})
	}
	for _, index := range []ir.Node{nil, key} {
		primary := spawn(0, 3, index)
		sibling := spawn(1, 3, index)
		last := spawn(2, 3, index)
		if !validGroupSpawns(ir.Nodes{primary, sibling, last}, 3, 1, index, edges) {
			t.Fatal("valid repeated sibling rejected")
		}
		parallel := spawn(2, 3, index).(*ir.CallExpr)
		parallel.Args[0] = ir.NewBool(pos, true)
		for i, body := range []ir.Nodes{
			{primary, sibling},
			{primary, sibling, sibling, sibling},
			{sibling, primary, sibling},
			{primary, last, last},
			{primary, sibling, spawn(2, 4, index)},
			{primary, sibling, spawn(2, 3, other)},
			{primary, sibling, parallel},
		} {
			if validGroupSpawns(body, 3, 1, index, edges) {
				t.Errorf("mutation %d accepted", i)
			}
		}
	}
}

// Build the expected intervals directly from four independent lists of
// launches. A cancellation guard can be correct in isolation but belong
// to the wrong arm or execute more than once.
func FuzzChildGuards(f *testing.F) {
	guard := childGuardFactory()
	pos := src.NoXPos
	for bad := range uint8(9) {
		f.Add(uint8(0xe4), uint8(0x91), bad)
	}
	f.Fuzz(func(t *testing.T, widths, tags, mutation uint8) {
		yes := ir.NewBool(pos, true)
		branch := ir.NewIfStmt(pos, yes, nil, nil)
		a, b := ir.NewCaseStmt(pos, ir.Nodes{yes}, nil), ir.NewCaseStmt(pos, nil, nil)
		sw := ir.NewSwitchStmt(pos, nil, []*ir.CaseClause{a, b})
		var plan childLaunch
		body := ir.Nodes{branch}
		fill := func(list *ir.Nodes) {
			first := len(plan.sites)
			for range widths & 3 {
				tag := int64(1 + tags&3)
				tags = tags>>2 | tags<<6
				plan.sites = append(plan.sites, childSite{tag: tag})
				*list = append(*list, guard(tag, int64(len(plan.sites))))
			}
			widths >>= 2
			if list != &body && first != len(plan.sites) {
				plan.arms = append(plan.arms, childArm{list, first, len(plan.sites)})
			}
		}
		fill(&branch.Body)
		first := len(plan.sites)
		fill(&a.Body)
		fill(&b.Body)
		branch.Else = ir.Nodes{sw}
		if first != len(plan.sites) {
			plan.arms = append(plan.arms, childArm{&branch.Else, first, len(plan.sites)})
		}
		fill(&body)
		mutation %= 9
		if len(plan.sites) == 0 {
			return
		}
		switch mutation {
		case 1:
			plan.sites[0].tag++
		case 2:
			plan.sites = plan.sites[1:]
		case 3:
			branch.SetInit(ir.Nodes{guard(1, 1)})
		case 4:
			body = ir.Nodes{ir.NewForStmt(pos, nil, yes, nil, body, false)}
		case 5:
			body = append(body, guard(1, 1))
		case 6:
			body = ir.Nodes{ir.NewBlockStmt(pos, body)}
		case 7:
			if len(plan.arms) == 0 {
				return
			}
			plan.arms[0].end++
		case 8:
			if len(plan.arms) == 0 {
				return
			}
			clone := *plan.arms[0].body
			plan.arms[0].body = &clone
		}
		if validChildGuards(body, plan) != (mutation == 0) {
			t.Fatalf("mutation %d, sites %d, arms %d", mutation, len(plan.sites), len(plan.arms))
		}
	})
}

// Compare the compact launch plan with an explicit traversal of a
// family of loop nests. Reserving every branch gives the maximal trace.
// Any skipped branch or iteration must leave the same order on the rest.
func TestChildIndices(t *testing.T) {
	guard := childGuardFactory()
	pos := src.NoXPos
	pkg := types.NewPkg("child.indices", "indices")
	integer := types.Types[types.TINT]
	number := func(v int64) ir.Node {
		x := ir.NewInt(pos, v)
		x.SetType(integer)
		return x
	}
	loop := func(name string, count int64, body ...ir.Node) *ir.RangeStmt {
		key := ir.NewNameAt(pos, pkg.Lookup(name), integer)
		key.Class = ir.PAUTO
		r := ir.NewRangeStmt(pos, key, nil, number(count), body, false)
		r.Def = true
		key.Defn = r
		return r
	}
	for a := int64(1); a <= 6; a++ {
		for b := int64(1); b <= 6; b++ {
			inner := loop("j", b, guard(1, 1), guard(1, 1))
			outer := loop("i", a, guard(1, 1), inner, guard(1, 1))
			body := ir.Nodes{guard(1, 1), outer, guard(1, 1)}
			_, loops := childIntervals(body, func(n ir.Node) bool { return n.Op() == ir.OIF })
			indices, ok := childIndices(6, loops)
			if !ok || len(indices) != 6 {
				t.Fatal("missing launch indices")
			}
			var next int64
			var visits [6]int64
			keys := make(map[ir.Node]int64)
			visit := func(site int) {
				visits[site]++
				next++
				idx := indices[site]
				got := idx.base
				for _, term := range idx.steps {
					got += keys[term.key] * term.stride
				}
				if got != next {
					t.Fatalf("range %d x %d, site %d got %d, want %d", a, b, site, got, next)
				}
			}
			visit(0)
			for i := range a {
				keys[outer.Key] = i
				visit(1)
				for j := range b {
					keys[inner.Key] = j
					visit(2)
					visit(3)
				}
				visit(4)
			}
			visit(5)
			for i, want := range visits {
				if indices[i].repeat != want {
					t.Fatalf("site %d reserved %d launches, want %d", i, indices[i].repeat, want)
				}
			}
		}
	}

	// Construct guards independently of ordinal generation. A stale
	// count, a wrong stride, or an effect in an operand must fail audit.
	first, second := guard(1, 1), guard(1, 2)
	r := loop("k", 3, first, second)
	body := ir.Nodes{r}
	bin := func(op ir.Op, x, y ir.Node) *ir.BinaryExpr {
		b := ir.NewBinaryExpr(pos, op, x, y)
		b.SetType(integer)
		return b
	}
	product := bin(ir.OMUL, r.Key, number(2))
	first.Cond.(*ir.CallExpr).Args[1] = bin(ir.OADD, number(1), product)
	second.Cond.(*ir.CallExpr).Args[1] = bin(ir.OADD, number(2), bin(ir.OMUL, r.Key, number(2)))
	plan := childLaunch{sites: []childSite{{tag: 1}, {tag: 1}}, arms: []childArm{{&r.Body, 0, 2}}}
	for i := range 2 {
		plan.indices = append(plan.indices, childIndex{int64(i + 1), 3, []childStep{{r.Key.(*ir.Name), 2}}})
	}
	if !validChildGuards(body, plan) {
		t.Fatal("rejected repeated guards")
	}
	r.X = number(4)
	if validChildGuards(body, plan) {
		t.Error("accepted a changed trip count")
	}
	r.X = number(3)
	product.Y = number(1)
	if validChildGuards(body, plan) {
		t.Error("accepted overlapping ordinals")
	}
	product.Y = number(2)
	product.X = loop("other", 3).Key
	if validChildGuards(body, plan) {
		t.Error("accepted an unrelated key")
	}
	product.X = r.Key
	product.SetInit(ir.Nodes{ir.NewReturnStmt(pos, nil)})
	if validChildGuards(body, plan) {
		t.Error("accepted hidden control flow")
	}
}

func TestChildLoopGuards(t *testing.T) {
	guard := childGuardFactory()
	pos := src.NoXPos
	integer := types.Types[types.TINT]
	param := func() *types.Field { return types.NewField(pos, nil, integer) }
	fn := ir.NewFunc(pos, pos, ir.Pkgs.Runtime.Lookup("ownershipChildLoop"), types.NewSignature(nil, []*types.Field{param(), param()}, nil))
	reset := func(first, last int64) *ir.CallExpr {
		a, b := ir.NewInt(pos, first), ir.NewInt(pos, last)
		a.SetType(integer)
		b.SetType(integer)
		return ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, ir.Nodes{a, b})
	}
	a, b, c := guard(1, 1), guard(2, 2), guard(3, 3)
	inner := ir.NewForStmt(pos, nil, nil, nil, ir.Nodes{reset(2, 2), b}, false)
	outer := ir.NewForStmt(pos, nil, nil, nil, nil, false)
	body := ir.Nodes{outer}
	plan := childLaunch{stream: true, sites: []childSite{{tag: 1}, {tag: 2}, {tag: 3}},
		cycles: []childRange{{inner, 1, 2}, {outer, 0, 3}},
		arms:   []childArm{{&inner.Body, 1, 2}, {&outer.Body, 0, 3}},
	}
	for _, tc := range []struct {
		name string
		body ir.Nodes
		ok   bool
	}{
		{"ordered", ir.Nodes{reset(1, 3), a, inner, c}, true},
		{"missing", ir.Nodes{a, inner, c}, false},
		{"late", ir.Nodes{a, reset(1, 3), inner, c}, false},
		{"extra", ir.Nodes{reset(1, 3), a, inner, reset(1, 3), c}, false},
		{"short", ir.Nodes{reset(1, 2), a, inner, c}, false},
		{"wide", ir.Nodes{reset(0, 3), a, inner, c}, false},
		{"reordered", ir.Nodes{reset(1, 3), inner, a, c}, false},
	} {
		outer.Body = tc.body
		if validChildGuards(body, plan) != tc.ok {
			t.Errorf("%s: expected valid=%t", tc.name, tc.ok)
		}
	}
}
