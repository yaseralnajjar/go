// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"go/constant"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
	"testing"
)

// Compare the backwards worklist with the defining property of live-out:
// some forward path reaches a use before crossing a definition. Include
// loops, disconnected code, joins and simultaneous uses and definitions.
func FuzzFlowLiveness(f *testing.F) {
	f.Add([]byte{1, 2, 0, 0, 1, 0, 1, 0, 1})
	f.Add([]byte{0, 0, 0x11})
	f.Add([]byte{1, 3, 0, 2, 3, 0x12, 1, 1, 0x21, 0, 0, 0x0f})
	f.Fuzz(func(t *testing.T, data []byte) {
		const maxPoints = 64
		n := min(len(data)/3, maxPoints)
		if n == 0 {
			return
		}
		names := [...]*ir.Name{new(ir.Name), new(ir.Name), new(ir.Name), new(ir.Name)}
		g := flowGraph{uses: make(map[*ir.Name][]*flowPoint)}
		points := make([]flowPoint, n)
		for i := range points {
			p := &points[i]
			for _, dst := range data[3*i : 3*i+2] {
				if int(dst) < n {
					g.edge(p, &points[dst])
				}
			}
			flags := data[3*i+2]
			for j, x := range names {
				if flags&(1<<j) != 0 {
					g.uses[x] = append(g.uses[x], p)
				}
				if int(flags>>4) == j+1 {
					p.def = x
				}
			}
		}
		for j, x := range names {
			got := make(map[*flowPoint]bool)
			g.liveOut(x, func(p *flowPoint) {
				if got[p] {
					t.Fatal("repeated live point")
				}
				got[p] = true
			})
			for i := range points {
				var seen uint64
				var reaches func(byte) bool
				reaches = func(k byte) bool {
					if int(k) >= n || seen&(1<<k) != 0 {
						return false
					}
					seen |= 1 << k
					flags := data[3*k+2]
					if flags&(1<<j) != 0 {
						return true
					}
					return int(flags>>4) != j+1 && (reaches(data[3*k]) || reaches(data[3*k+1]))
				}
				want := reaches(data[3*i]) || reaches(data[3*i+1])
				if got[&points[i]] != want {
					t.Fatalf("live-out at %d for name %d = %t, want %t", i, j, !want, want)
				}
			}
		}
	})
}

// Starting at every possible append, follow the backing buffer forward.
// A later view can carry that buffer, and the next growth can invalidate
// it. The backward checker must reject every path to such a stale read.
// Disconnected or ill-scoped generated paths can cause extra rejections.
func FuzzFlowGrowth(f *testing.F) {
	f.Add([]byte{1, 9, 1, 2, 9, 2, 3, 9, 1, 9, 9, 3})
	f.Add([]byte{1, 9, 2, 2, 9, 1, 0, 9, 3})
	f.Add([]byte{1, 9, 6, 2, 9, 1, 9, 9, 3})
	f.Fuzz(func(t *testing.T, data []byte) {
		n := min(len(data)/3, 64)
		if n < 2 {
			return
		}
		owner, dst := new(ir.Name), new(ir.Name)
		// A factory or clone can own a dynamic allocation from birth.
		factory := data[2]&4 != 0
		if factory {
			owner.Defn = ir.NewAssignStmt(src.NoXPos, owner, ir.NewCallExpr(src.NoXPos, ir.OCALLFUNC, nil, nil))
		}
		points := make([]flowPoint, n)
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{}}
		const (
			reset = iota
			grow
			bind
			use
		)
		binding := -1
		for i := range points {
			p := &points[i]
			for _, j := range data[3*i : 3*i+2] {
				if int(j) < n {
					g.edge(p, &points[j])
				}
			}
			switch data[3*i+2] & 3 {
			case reset:
				p.def = owner
			case grow:
				p.grow = owner
			case bind:
				if binding >= 0 {
					return
				}
				binding = i
				p.def = dst
			case use:
				g.uses[dst] = append(g.uses[dst], p)
			}
		}
		if binding < 0 || g.invalidatesView(dst, owner) {
			return
		}
		type state struct {
			at                         int
			dynamic, borrowed, invalid bool
		}
		var queue []state
		for i := range points {
			queue = append(queue, state{at: i, dynamic: factory})
		}
		seen := map[state]bool{}
		for len(queue) > 0 {
			s := queue[0]
			queue = queue[1:]
			if seen[s] {
				continue
			}
			seen[s] = true
			i := s.at
			switch data[3*i+2] & 3 {
			case reset:
				s.dynamic, s.borrowed, s.invalid = factory, false, false
			case grow:
				s.dynamic = true
				s.invalid = s.invalid || s.borrowed
			case bind:
				s.borrowed, s.invalid = s.dynamic, false
			case use:
				if s.invalid {
					t.Fatalf("accepted use %d after growth of view bound at %d", i, binding)
				}
			}
			for _, j := range data[3*i : 3*i+2] {
				if int(j) < n {
					s.at = int(j)
					queue = append(queue, s)
				}
			}
		}
	})
}

// Compare all graph paths with straight-line execution from each
// possible case. Only an explicit fallthrough executes another body.
func FuzzSwitchFlow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("switch.flow", "flow")
	x := ir.NewNameAt(pos, pkg.Lookup("x"), types.Types[types.TINT])
	f.Add([]byte{1, 1, 2, 3}, uint8(1))
	f.Add([]byte{0, 1, 3, 1, 0}, uint8(5))
	f.Add([]byte{1, 1, 1, 1, 1}, uint8(0))
	f.Add([]byte{5, 1, 4, 6, 7}, uint8(1))
	f.Add([]byte{2, 7, 5, 5, 7}, uint8(5))
	f.Fuzz(func(t *testing.T, steps []byte, def uint8) {
		if len(steps) == 0 || len(steps) > 24 {
			return
		}
		d := int(def) % (len(steps) + 1)
		cases := make([]*ir.CaseClause, len(steps))
		dynamic := false
		for i, step := range steps {
			k := ir.NewInt(pos, int64(i))
			body := ir.Nodes{ir.NewAssignStmt(pos, x, k)}
			switch step & 3 {
			case 1:
				if i+1 < len(steps) {
					body.Append(ir.NewBranchStmt(pos, ir.OFALL, nil))
				}
			case 2:
				body.Append(ir.NewBranchStmt(pos, ir.OBREAK, nil))
			case 3:
				body.Append(ir.NewReturnStmt(pos, nil))
			}
			list := ir.Nodes{k}
			if i == d {
				list = nil
			} else if step&4 != 0 {
				list = append(list, x)
				dynamic = true
			}
			cases[i] = ir.NewCaseStmt(pos, list, body)
		}
		g := newForwardGraph()
		exit := new(flowPoint)
		entry := g.stmt(ir.NewSwitchStmt(pos, x, cases), exit, flowTargets{})
		next := g.forward.next
		stmt := g.forward.stmt
		edges := next[entry]
		if dynamic {
			// A failed comparison must continue with the next expression,
			// even when default occurs before that expression in source.
			if len(edges) != 1 {
				t.Fatal("missing first comparison")
			}
			test := edges[0]
			edges = nil
			for i, cc := range cases {
				for j := range cc.List {
					out := next[test]
					if len(out) != 2 || stmt[out[0]] != cc.Body[0] {
						t.Fatalf("%x: wrong dispatch at case %d expression %d", steps, i, j)
					}
					if j == 0 {
						edges = append(edges, out[0])
					}
					test = out[1]
				}
			}
			if d < len(steps) && stmt[test] != cases[d].Body[0] || d == len(steps) && test != exit {
				t.Fatal("incorrect destination after final miss")
			}
			edges = append(edges, test)
		}
		want := len(steps)
		if d == len(steps) {
			want++
		}
		if !g.valid || len(edges) != want {
			t.Fatalf("%x default %d: %d dispatch edges, want %d", steps, d, len(edges), want)
		}
		starts := make(map[ir.Node]*flowPoint)
		for _, p := range edges {
			starts[stmt[p]] = p
		}
		if len(starts) != want || (starts[nil] == exit) != (d == len(steps)) {
			t.Fatal("incorrect direct dispatch")
		}
		for i, cc := range cases {
			p := starts[cc.Body[0]]
			for j := i; ; j++ {
				if p == nil || stmt[p] != cases[j].Body[0] || len(next[p]) != 1 {
					t.Fatalf("%x from %d: missing case %d", steps, i, j)
				}
				p = next[p][0]
				switch steps[j] & 3 {
				case 1:
					if j+1 < len(steps) {
						continue
					}
				case 2:
					if stmt[p] != cases[j].Body[1] || len(next[p]) != 1 {
						t.Fatal("missing break")
					}
					p = next[p][0]
				case 3:
					if stmt[p] != cases[j].Body[1] || len(next[p]) != 0 {
						t.Fatal("return reaches a successor")
					}
					p = nil
				}
				if p != nil && p != exit {
					t.Fatal("missing switch exit")
				}
				break
			}
		}
	})
}

// Compare the forward verifier to a transitive-closure oracle. Erase
// each edge incident to the binding. A path from entry or a mutation
// to a projection in the remaining graph means the loan is stale.
func FuzzEntryLifetime(f *testing.F) {
	f.Add([]byte{1, 2, 4, 2, 3, 1, 1, 3, 2}, uint8(0))
	f.Add([]byte{1, 1, 0, 2, 2, 2, 1, 3, 1}, uint8(0))
	f.Add([]byte{1, 1, 0, 2, 2, 4, 1, 3, 1}, uint8(0))
	f.Add([]byte{1, 1, 0, 2, 2, 3}, uint8(0))
	f.Fuzz(func(t *testing.T, data []byte, binding uint8) {
		n := min(len(data)/3, 32)
		if n == 0 {
			return
		}
		def := int(binding) % n
		b := entryBinding{value: new(ir.Name), table: new(ir.Name)}
		g := newForwardGraph()
		g.keys = make(entryKeys)
		var key constant.Value
		if binding&128 != 0 {
			key = constant.MakeInt64(1)
		}
		g.uses[b.value] = nil
		g.uses[b.table] = nil
		points := make([]flowPoint, n)
		reach := make([]uint32, n)
		var uses, invalid uint32
		for i := range n {
			p := &points[i]
			for _, dst := range data[3*i : 3*i+2] {
				j := int(dst)
				if j < n {
					g.edge(p, &points[j])
					if i != def && j != def {
						reach[i] |= 1 << j
					}
				}
			}
			if i == def {
				continue
			}
			reach[i] |= 1 << i
			flags := data[3*i+2]
			if flags&1 != 0 {
				uses |= 1 << i
				g.access(p, flowAccess{loan: loan{root: b.value}})
			}
			if flags&2 != 0 || flags&8 != 0 && (key == nil || flags&32 != 0 && binding&64 == 0) || flags&16 != 0 || i == 0 {
				invalid |= 1 << i
			}
			for _, mask := range []byte{8, 16} {
				if flags&mask != 0 {
					g.keys[entryOperand{p, len(p.uses)}] = entryAccess{constant.MakeInt64(int64(mask/8 - 1)), flags&32 != 0}
					g.access(p, flowAccess{loan: loan{root: b.table}})
				}
			}
			for _, mask := range []byte{2, 4} {
				if flags&mask != 0 {
					g.access(p, flowAccess{loan: loan{root: b.table}, read: mask == 4})
				}
			}
		}
		for j := range n {
			for i := range n {
				if reach[i]&(1<<j) != 0 {
					reach[i] |= reach[j]
				}
			}
		}
		want := true
		for i, set := range reach {
			if invalid&(1<<i) != 0 && set&uses != 0 {
				want = false
			}
		}
		if got := g.validEntry(b, &points[0], &points[def], nil, key, binding&64 != 0); got != want {
			t.Fatalf("graph %x with binding at %d: valid %v, want %v", data[:3*n], def, got, want)
		}
	})
}

// Evaluate a tree twice. Go's own &&, || and ! choose which names
// are read in the interpreter. The graph must visit precisely those
// names in order and arrive at the same branch.
func FuzzConditionalFlow(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("condition.flow", "flow")
	f.Add([]byte{1, 3, 4, 2, 0})
	f.Add([]byte{0, 6, 17, 9, 3, 5, 7})
	f.Add([]byte{7})
	f.Fuzz(func(t *testing.T, data []byte) {
		if len(data) == 0 || len(data) > 64 {
			return
		}
		g := newForwardGraph()
		values := make(map[*ir.Name]bool)
		var expr ir.Node
		for _, code := range data {
			name := ir.NewNameAt(pos, pkg.Lookup("v"), types.Types[types.TBOOL])
			values[name] = code&1 != 0
			g.uses[name] = nil
			var term ir.Node = name
			if code&2 != 0 {
				term = ir.NewUnaryExpr(pos, ir.ONOT, term)
			}
			if expr == nil {
				expr = term
				continue
			}
			if code&4 != 0 {
				expr, term = term, expr
			}
			op := ir.OANDAND
			if code&8 != 0 {
				op = ir.OOROR
			}
			expr = ir.NewLogicalExpr(pos, op, expr, term)
			if code&16 != 0 {
				expr = ir.NewUnaryExpr(pos, ir.ONOT, expr)
			}
		}
		var trace []*ir.Name
		var eval func(ir.Node) bool
		eval = func(n ir.Node) bool {
			switch n := n.(type) {
			case *ir.Name:
				trace = append(trace, n)
				return values[n]
			case *ir.UnaryExpr:
				return !eval(n.X)
			case *ir.LogicalExpr:
				if n.Op() == ir.OANDAND {
					return eval(n.X) && eval(n.Y)
				}
				return eval(n.X) || eval(n.Y)
			}
			panic("unexpected condition")
		}
		yes, no := ir.NewReturnStmt(pos, nil), ir.NewReturnStmt(pos, nil)
		want := no
		if eval(expr) {
			want = yes
		}
		n := ir.NewIfStmt(pos, expr, ir.Nodes{yes}, ir.Nodes{no})
		p := g.stmt(n, new(flowPoint), flowTargets{})
		for i, name := range trace {
			next := g.forward.next[p]
			if len(p.uses) != 1 || p.uses[0].root != name || len(next) != 2 {
				t.Fatalf("%x: wrong test or successors at operand %d", data, i)
			}
			p = next[1]
			if values[name] {
				p = next[0]
			}
		}
		if !g.valid || g.forward.stmt[p] != want || len(g.forward.next[p]) != 0 {
			t.Fatalf("%x: wrong destination", data)
		}
	})
}

// A synthetic retirement is a conflict for a live alias but is not a
// reason for the source itself to stay live. A source assignment with
// the same shape must still be checked in full.
func TestRetirementLiveness(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("retirement.test", "retirement")
	ptr := types.NewPtr(types.Types[types.TINT64])
	p := ir.NewNameAt(pos, pkg.Lookup("p"), ptr)
	p.Class = ir.PAUTO
	drop := ir.NewAssignStmt(pos, p, ir.NewNilExpr(pos, ptr))
	for _, synthetic := range []bool{false, true} {
		g := flowGraph{uses: map[*ir.Name][]*flowPoint{p: nil}, valid: true}
		if synthetic {
			g.drops = map[*ir.AssignStmt]*ir.Name{drop: p}
		}
		before, after := new(flowPoint), new(flowPoint)
		point := g.stmt(drop, after, flowTargets{})
		g.edge(before, point)
		if !g.valid || len(point.uses) != 1 || point.uses[0].read || point.uses[0].loan != whole(p) ||
			len(after.pred) != 1 || after.pred[0] != point {
			t.Fatalf("synthetic %t: missing exclusive access or continuation", synthetic)
		}
		live := false
		g.liveOut(p, func(pt *flowPoint) { live = live || pt == before })
		if live == synthetic {
			t.Fatalf("synthetic %t: source live before retirement = %t", synthetic, live)
		}
	}
}

// Compare backward binding checks with a forward simulation. A view
// becomes usable at its declaration. Reacquiring either backing object
// invalidates the old value, even if the new owner has the same name.
func FuzzViewBindings(f *testing.F) {
	f.Add([]byte{1, 2, 3}, false)
	f.Add([]byte{1, 2, 4, 3}, true)
	f.Add([]byte{1, 2, 4, 3}, false)
	f.Add([]byte{1, 2, 3, 17}, true)
	f.Add([]byte{17, 2, 3}, false)
	f.Add([]byte{1, 2, 5, 3}, false)
	f.Add([]byte{1, 2, 3, 21}, true)
	f.Fuzz(func(t *testing.T, data []byte, pair bool) {
		n := min(len(data), 32)
		if n == 0 {
			return
		}
		var first, second, view ir.Name
		roots := map[*ir.Name]*ir.Name{&view: &first}
		var containers map[*ir.Name][]*ir.Name
		view.Defn = ir.NewAssignStmt(src.NoXPos, &view, &first)
		if pair {
			roots = nil
			containers = map[*ir.Name][]*ir.Name{&view: {&first, &second}}
			view.Defn = ir.NewAssignListStmt(src.NoXPos, ir.OAS2, ir.Nodes{&view}, ir.Nodes{&first})
		}
		g := newForwardGraph()
		g.uses[&first], g.uses[&second] = nil, nil
		points := make([]flowPoint, n)
		for i, b := range data[:n] {
			p := &points[i]
			switch b & 7 {
			case 1:
				p.def = &first
				g.forward.stmt[p] = ir.NewAssignStmt(src.NoXPos, &first, nil)
			case 2:
				g.forward.stmt[p] = view.Defn
				if pair {
					g.uses[&view] = append(g.uses[&view], p)
				} else {
					p.def = &view
				}
			case 3:
				g.uses[&view] = append(g.uses[&view], p)
			case 4:
				p.def = &second
				g.forward.stmt[p] = ir.NewAssignStmt(src.NoXPos, &second, nil)
			case 5:
				g.forward.stmt[p] = ir.NewAssignListStmt(src.NoXPos, ir.OAS2, ir.Nodes{&first, &second}, ir.Nodes{&second, &first})
			}
			if i+1 < n {
				g.edge(p, &points[i+1])
			}
			if j := int(b >> 3); j < n {
				g.edge(p, &points[j])
			}
		}

		var visited [32][2]bool
		var valid func(int, int) bool
		valid = func(i, bound int) bool {
			if i >= n || visited[i][bound] {
				return true
			}
			visited[i][bound] = true
			switch data[i] & 7 {
			case 1, 5:
				bound = 0
			case 2:
				bound = 1
			case 3:
				if bound == 0 {
					return false
				}
			case 4:
				if pair {
					bound = 0
				}
			}
			return valid(i+1, bound) && valid(int(data[i]>>3), bound)
		}
		if got, want := g.boundViews(&points[0], roots, containers), valid(0, 0); got != want {
			t.Fatalf("bindings %v, pair=%v: got %v, want %v", data[:n], pair, got, want)
		}
	})
}

// Compare the backward liveness proof with a forward search from
// every move. A declaration, including a tuple or implicit zero store,
// starts a fresh generation on each trip through a loop.
func FuzzLiveTransfer(f *testing.F) {
	f.Add([]byte{0, 1, 2}, false)
	f.Add([]byte{0, 1, 4}, true)
	f.Add([]byte{0, 1, 0}, true)
	f.Add([]byte{0, 1, 3, 2}, false)
	f.Add([]byte{0, 13, 3, 2}, true)
	f.Fuzz(func(t *testing.T, code []byte, tuple bool) {
		n := min(len(code), 64)
		if n == 0 {
			return
		}
		x := new(ir.Name)
		var def ir.Node = ir.NewAssignStmt(src.NoXPos, x, nil)
		if tuple {
			def = ir.NewAssignListStmt(src.NoXPos, ir.OAS2, ir.Nodes{x}, nil)
		}
		g := newForwardGraph()
		g.uses[x] = nil
		moves := make(map[ir.Node]*ir.Name)
		points := make([]flowPoint, n)
		fresh := make(map[*flowPoint]bool)
		var work []*flowPoint
		for i, b := range code[:n] {
			p := &points[i]
			stmt := ir.Node(ir.NewReturnStmt(src.NoXPos, nil))
			switch b & 3 {
			case 0:
				stmt = def
				fresh[p] = true
				g.access(p, flowAccess{loan: loan{root: x}})
			case 1:
				moves[stmt] = x
				work = append(work, p)
				fallthrough
			case 2:
				g.access(p, flowAccess{loan: loan{root: x}})
			case 3:
				if b&4 != 0 {
					break // no use or change of generation
				}
				srcName := new(ir.Name)
				stmt = ir.NewAssignStmt(src.NoXPos, x, srcName)
				moves[stmt] = srcName
				fresh[p] = true
				g.access(p, flowAccess{loan: loan{root: x}})
			}
			g.forward.stmt[p] = stmt
			if i+1 < n {
				g.edge(p, &points[i+1])
			}
			if j := int(b >> 2); j < n {
				g.edge(p, &points[j])
			}
		}
		seen := make(map[*flowPoint]bool)
		conflict := false
		for len(work) > 0 {
			at := work[0]
			work = work[1:]
			for _, p := range g.forward.next[at] {
				if seen[p] || fresh[p] {
					continue
				}
				seen[p] = true
				if len(p.uses) > 0 {
					conflict = true
				}
				work = append(work, p)
			}
		}
		if got := g.liveTransfer(x, def, moves) != nil; got != conflict {
			t.Fatalf("graph %x: conflict %t, want %t", code[:n], got, conflict)
		}
	})
}

// Compute the least fixed point by scanning all edges until no new
// incoming states appear. Each node has an arbitrary transition on
// four states. It can preserve, merge or permute its incoming states.
func FuzzFlowStates(f *testing.F) {
	f.Add([]byte{0x39, 0, 255}, byte(3)) // backedge to entry
	f.Add([]byte{0xe4, 1, 2, 0x55, 3, 255, 0xaa, 3, 255, 0x39, 1, 2}, byte(13))
	f.Add([]byte{0, 1, 1, 0xff, 255, 255, 0, 2, 2}, byte(8)) // duplicate edge, unreachable loop
	f.Fuzz(func(t *testing.T, data []byte, probe byte) {
		n := min(len(data)/3, 64)
		if n == 0 {
			return
		}
		transition := func(i int, s byte) byte { return data[3*i] >> (2 * s) & 3 }
		g := newForwardGraph()
		points := make([]flowPoint, n)
		index := make(map[*flowPoint]int, n)
		for i := range points {
			index[&points[i]] = i
			for _, dst := range data[3*i+1 : 3*i+3] {
				if int(dst) < n {
					g.edge(&points[i], &points[dst])
				}
			}
		}
		want := make([]byte, n)
		want[0] = 1
		for changed := true; changed; {
			changed = false
			for i, inputs := range want {
				for s := range byte(4) {
					if inputs&(1<<s) == 0 {
						continue
					}
					bit := byte(1) << transition(i, s)
					for _, dst := range data[3*i+1 : 3*i+3] {
						if int(dst) < n && want[dst]&bit == 0 {
							want[dst] |= bit
							changed = true
						}
					}
				}
			}
		}
		got := make([]byte, n)
		if !checkFlowStates(g.forward, &points[0], byte(0), func(p *flowPoint, s byte) (byte, bool) {
			i := index[p]
			got[i] |= 1 << s
			return transition(i, s), true
		}) {
			t.Fatal("unexpected rejection")
		}
		for i := range want {
			if want[i] != got[i] {
				t.Fatalf("point %d: incoming states %04b, want %04b", i, got[i], want[i])
			}
		}
		bad, invalid := int(probe>>2)%n, probe&3
		ok := checkFlowStates(g.forward, &points[0], byte(0), func(p *flowPoint, s byte) (byte, bool) {
			i := index[p]
			return transition(i, s), i != bad || s != invalid
		})
		if ok != (want[bad]&(1<<invalid) == 0) {
			t.Fatalf("point %d, rejected state %d, accepted %t", bad, invalid, ok)
		}
	})
}
