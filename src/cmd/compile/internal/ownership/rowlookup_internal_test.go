// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"bytes"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/typecheck"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func TestRowLookupSummary(t *testing.T) {
	initReleaseTestTypes()
	old := typecheck.Target
	defer func() { typecheck.Target = old }()
	pos := src.NoXPos
	pkg := types.NewPkg("lookup.archive", "leaf")
	str := types.Types[types.TSTRING]
	word := types.Types[types.TINT]
	row := types.NewNamed(ir.NewDeclNameAt(pos, ir.OTYPE, pkg.Lookup("Row")))
	row.SetUnderlying(types.NewStruct([]*types.Field{types.NewField(pos, pkg.Lookup("Text"), str)}))
	types.CalcSize(row)
	ptr := types.NewPtr(row)
	for _, tt := range []struct {
		name     string
		arg, out *types.Type
		tag      uint64
		bits     byte
		valid    bool
	}{
		{"string", str, ptr, rowResult, 1, true},
		{"index", word, ptr, rowResult, 0, true},
		{"fresh", str, ptr, freshResult, 1, false},
		{"copy", str, row, rowResult, 1, false},
		{"other pointer", str, types.NewPtr(word), rowResult, 1, false},
		{"owner key", types.NewPtr(word), ptr, rowResult, 0, false},
		{"scalar borrow", word, ptr, rowResult, 1, false},
		{"field borrow", str, ptr, firstParamResult, 0, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			typecheck.Target = ir.NewPackage(true)
			key := types.NewField(pos, pkg.Lookup("key"), tt.arg)
			result := types.NewField(pos, nil, tt.out)
			sig := types.NewSignature(nil, []*types.Field{key}, []*types.Field{result})
			fn := ir.NewFunc(pos, pos, pkg.Lookup("Find"), sig)
			wire := trailer(1, tt.tag, []byte{tt.bits})
			err := ReadSummary(strings.NewReader(wire), fn)
			if (err == nil) != tt.valid || rowLookup(fn) != tt.valid {
				t.Fatalf("accepted=%t, error=%v", rowLookup(fn), err)
			}
			if tt.valid {
				var out bytes.Buffer
				WriteSummary(&out, fn)
				if out.String() != wire {
					t.Fatalf("lookup changed from %x to %x", wire, out.Bytes())
				}
			}
		})
	}
}

// Compare the backwards proof with forward reachability of a nil
// value. Each of three points can test either polarity, test another
// name, or define a new value. Both edges may lead to any of the
// points, including the read, the point itself, or a common join.
func TestRowLookupPresence(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("lookup.presence", "presence")
	ptr := types.NewPtr(types.Types[types.TINT])
	x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), ptr)
	zero := ir.NewNilExpr(pos, ptr)
	tests := [...]*ir.BinaryExpr{
		ir.NewBinaryExpr(pos, ir.OEQ, x, zero),
		ir.NewBinaryExpr(pos, ir.ONE, zero, x),
		ir.NewBinaryExpr(pos, ir.ONE, y, zero),
		nil,
	}
	tuple := ir.NewAssignListStmt(pos, ir.OAS2, ir.Nodes{y, x}, ir.Nodes{zero, zero})
	var points [4]flowPoint
	f := forwardFlow{stmt: make(map[*flowPoint]ir.Node), predicate: make(map[*flowPoint]ir.Node), next: make(map[*flowPoint][]*flowPoint)}
	for graph := range 1 << 18 {
		for i := range points {
			p := &points[i]
			p.seen, p.def = nil, nil
			p.pred = p.pred[:0]
			f.next[p] = f.next[p][:0]
		}
		var edges [3]int
		reachable := 1
		for i := range edges {
			p := &points[i]
			bits := graph >> (6 * i)
			yes, no, kind := bits&3, bits>>2&3, bits>>4&3
			f.predicate[p] = tests[kind]
			for _, j := range []int{yes, no} {
				q := &points[j]
				f.next[p] = append(f.next[p], q)
				q.pred = append(q.pred, p)
			}
			switch kind {
			case 0:
				edges[i] = 1 << yes
			case 1:
				edges[i] = 1 << no
			default:
				edges[i] = 1<<yes | 1<<no
				if kind == 3 {
					p.def = x
					reachable |= 1 << i
				}
			}
		}
		for range edges {
			for i, mask := range edges {
				if reachable&(1<<i) != 0 {
					reachable |= mask
				}
			}
		}
		want := reachable&(1<<3) == 0
		if got := f.provesPresent(&points[0], &points[3], x); got != want {
			t.Fatalf("graph %#x: proved presence = %t, want %t", graph, got, want)
		}
		// Error receivers use the same proof with a different edge
		// predicate and can be reassigned by a tuple. Replace every
		// definition with a tuple store and ask the same oracle.
		for i := range points {
			p := &points[i]
			p.seen = nil
			if p.def == x {
				p.def = nil
				f.stmt[p] = tuple
			}
		}
		got := f.provesGuard(&points[0], &points[3], x, func(test *ir.BinaryExpr, yes bool) bool {
			name, _, nonNil := errorTest(test)
			return name == x && nonNil == yes
		})
		if got != want {
			t.Fatalf("graph %#x: proved tuple presence = %t, want %t", graph, got, want)
		}
		clear(f.stmt)
	}
}

// A rewrite must preserve the identity of the defining expression,
// even if the replacement has the same type and calls the same helper.
func TestRowLookupGuard(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("lookup.binding", "binding")
	ptr := types.NewPtr(types.Types[types.TINT])
	sig := types.NewSignature(nil, nil, []*types.Field{types.NewField(pos, nil, ptr)})
	fn := ir.NewFunc(pos, pos, pkg.Lookup("find"), sig)
	call := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	call.NoInline = true
	x := ir.NewNameAt(pos, pkg.Lookup("row"), ptr)
	as := ir.NewAssignStmt(pos, x, call)
	as.Def = true
	x.Defn = as
	test := ir.NewBinaryExpr(pos, ir.ONE, call, ir.NewNilExpr(pos, ptr))
	binding := lookupGuard{stmt: as, row: x, target: fn}
	direct := lookupGuard{stmt: test, target: fn}
	if !binding.valid(call, as, nil) || !direct.valid(call, test, nil) {
		t.Fatal("lost original lookup")
	}
	if binding.valid(call, test, nil) || direct.valid(call, as, nil) {
		t.Fatal("accepted a different use")
	}
	call.NoInline = false
	if binding.valid(call, as, nil) || direct.valid(call, test, nil) {
		t.Fatal("accepted an unprotected origin")
	}
	call.NoInline = true
	other := ir.NewCallExpr(pos, ir.OCALLFUNC, fn.Nname, nil)
	other.NoInline = true
	as.Y = other
	test.X = other
	if binding.valid(call, as, nil) || direct.valid(call, test, nil) {
		t.Fatal("accepted a detached lookup")
	}
}

// An incomplete walk (for instance, before lowering an implicit
// nil fault) must never prove a subsequent dereference safe.
func TestRowLookupPresenceQueries(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	ptr := types.NewPtr(types.Types[types.TINT])
	pkg := types.NewPkg("lookup.queries", "queries")
	x := ir.NewNameAt(pos, pkg.Lookup("x"), ptr)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), ptr)
	g := newForwardGraph()
	entry, guard, fail, ok, write, read := new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint), new(flowPoint)
	g.edge(entry, guard)
	g.condition(guard, ir.NewBinaryExpr(pos, ir.ONE, x, ir.NewNilExpr(pos, ptr)), ok, fail)
	g.edge(ok, write)
	g.edge(write, read)
	g.forward.stmt[write] = ir.NewAssignStmt(pos, x, y)
	for range 2 {
		if g.forward.provesPresent(entry, fail, x) || g.forward.provesPresent(entry, read, x) || g.forward.provesPresent(entry, ok, y) {
			t.Fatal("failed query, write or different binding established presence")
		}
		if !g.forward.provesPresent(entry, ok, x) {
			t.Fatal("lost non-nil edge")
		}
	}
}
