// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"maps"
	"strings"
	"testing"

	"cmd/compile/internal/ir"
	"cmd/compile/internal/types"
	"cmd/internal/src"
)

func testCycle(sym *types.Sym, typ *types.Type, plan, launch, capacity, drain int64) (taskCycle, *ir.RangeStmt, taskChecks) {
	pos := src.NoXPos
	done := ir.NewNameAt(pos, sym, typ)
	mk := ir.NewMakeExpr(pos, ir.OMAKECHAN, ir.NewInt(pos, capacity), nil)
	as := ir.NewAssignStmt(pos, done, mk)
	as.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, done)})
	as.Def, done.Defn = true, as
	spawn := ir.NewGoDeferStmt(pos, ir.OGO, nil)
	start := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, launch), ir.Nodes{spawn}, true)
	recv := ir.NewUnaryExpr(pos, ir.ORECV, done)
	wait := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, drain), ir.Nodes{recv}, false)
	outer := ir.NewRangeStmt(pos, nil, nil, ir.NewInt(pos, 3), ir.Nodes{start, wait}, true)
	checks := taskChecks{launches: map[*ir.GoDeferStmt]*ir.Name{spawn: done}, waits: map[ir.Node]*ir.Name{wait: done}}
	c := taskCycle{active: ir.Nodes{start}, wait: wait, done: done, count: plan}

	return c, outer, checks
}

func TestCycleAudit(t *testing.T) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("task.cycle", "cycle")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for _, which := range []string{
		"before launch", "before channel", "before changed", "before hidden",
		"during launch", "during channel", "during changed", "during hidden",
		"after launch", "after channel", "after changed", "after hidden",
		"launch count", "wait count", "buffer size", "wrong channel", "empty drain", "extra receive",
		"missing wait", "skipped wait", "unrelated worker", "wrong launch", "wrong wait", "foreign buffer",
		"wrong declaration", "injected launch", "injected receive", "injected capacity", "missing count", "missing operand",
	} {
		t.Run(which, func(t *testing.T) {
			c, outer, checks := testCycle(pkg.Lookup("done"), typ, 4, 4, 4, 4)
			other := ir.NewNameAt(pos, pkg.Lookup("other"), typ)
			start, wait := c.active[0].(*ir.RangeStmt), c.wait
			def := c.done.Defn.(*ir.AssignStmt)
			mk := def.Y.(*ir.MakeExpr)
			spawn := start.Body[0].(*ir.GoDeferStmt)
			recv := wait.Body[0].(*ir.UnaryExpr)
			if (taskSchedule{c}).check(outer, &checks, &checker{}) == nil {
				t.Fatal("original cycle rejected")
			}
			switch which {
			case "before launch", "before channel", "before changed", "before hidden",
				"during launch", "during channel", "during changed", "during hidden",
				"after launch", "after channel", "after changed", "after hidden":
				side, change, _ := strings.Cut(which, " ")
				child := ir.NewBlockStmt(pos, nil)
				index := 0
				if side == "before" {
					c.before = ir.Nodes{child}
				} else if side == "during" {
					c.active = append(c.active, child)
					index = 1
				} else {
					c.after = ir.Nodes{child}
					index = 2
				}
				outer.Body = taskSchedule{c}.body()
				if (taskSchedule{c}).check(outer, &checks, &checker{}) == nil {
					t.Fatal("valid parent work rejected")
				}
				switch change {
				case "launch":
					child.List = ir.Nodes{spawn}
				case "channel":
					child.List = ir.Nodes{recv}
				case "changed":
					outer.Body[index] = ir.NewBlockStmt(pos, nil)
				case "hidden":
					child.SetInit(ir.Nodes{recv})
				}
			case "launch count":
				start.X = ir.NewInt(pos, 5)
			case "wait count":
				wait.X = ir.NewInt(pos, 3)
			case "buffer size":
				mk.Len = ir.NewInt(pos, 3)
			case "wrong channel":
				recv.X = other
			case "empty drain":
				wait.Body = nil
			case "extra receive":
				wait.Body = append(wait.Body, recv)
			case "missing wait":
				outer.Body = outer.Body[:1]
			case "skipped wait":
				outer.Body = ir.Nodes{start, spawn, wait}
			case "unrelated worker":
				start.Body = append(start.Body, spawn)
			case "wrong launch":
				checks.launches[spawn] = other
			case "wrong wait":
				checks.waits[wait] = other
			case "wrong declaration":
				def.SetInit(ir.Nodes{ir.NewDecl(pos, ir.ODCL, other)})
			case "injected launch":
				spawn.SetInit(ir.Nodes{recv})
			case "injected receive":
				recv.SetInit(ir.Nodes{spawn})
			case "injected capacity":
				mk.SetInit(ir.Nodes{spawn})
			case "missing count":
				wait.X = nil
			case "missing operand":
				start.X = nil
			case "foreign buffer":
				def.X = other
			}
			if (taskSchedule{c}).check(outer, &checks, &checker{}) != nil {
				t.Fatal("accepted altered cycle")
			}
		})
	}
}

// Drive launch, capacity and drain separately. Checking just two
// against the planned count would admit either a stranded waiter or
// a launch still writing into the next generation.
func FuzzCycleAccounting(f *testing.F) {
	initReleaseTestTypes()
	for _, n := range []int64{-1, 0, 1, 2, 63, 64, 65, maxTasks, maxTasks + 1, 1 << 62} {
		f.Add(n, n, n, n)
		f.Add(n, n-1, n, n)
		f.Add(n, n, n+1, n)
		f.Add(n, n, n, n-1)
	}
	pkg := types.NewPkg("task.cycle.fuzz", "cyclefuzz")
	sym := pkg.Lookup("done")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	f.Fuzz(func(t *testing.T, plan, launch, capacity, drain int64) {
		c, outer, checks := testCycle(sym, typ, plan, launch, capacity, drain)
		want := plan >= 1 && plan <= maxTasks && launch == plan && capacity == launch && drain == launch
		if got := (taskSchedule{c}).check(outer, &checks, &checker{}) != nil; got != want {
			t.Fatalf("plan=%d launch=%d capacity=%d drain=%d: got %t", plan, launch, capacity, drain, got)
		}
	})
}

// Compare the product used by lowering with the roots recovered from
// the drain. An overflowing product cannot certify a smaller generation.
func FuzzTreeCycleAccounting(f *testing.F) {
	initReleaseTestTypes()
	for _, roots := range []int64{1, 2, 64, 65, maxTasks / 3, maxTasks/3 + 1, 1 << 62} {
		total := roots * 3
		f.Add(roots, int64(3), total, total, total)
		f.Add(roots, int64(3), total, total, total-1)
		f.Add(roots, int64(2), total, total, total)
	}
	f.Add(int64(1<<62+1), int64(4), int64(4), int64(4), int64(4))
	pkg := types.NewPkg("task.cycle.tree.fuzz", "treefuzz")
	sym := pkg.Lookup("done")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	f.Fuzz(func(t *testing.T, roots, size, plan, capacity, drain int64) {
		if size == 0 {
			return // Flat launches are covered by FuzzCycleAccounting.
		}
		c, outer, checks := testCycle(sym, typ, plan, roots, capacity, drain)
		site, _ := checks.workerLaunch(c.active[0])
		checks.trees = map[*ir.GoDeferStmt]int64{site: size}
		want := plan > 0 && plan <= maxTasks && roots > 0 && size > 1 &&
			plan%roots == 0 && plan/roots == size && capacity == plan && drain == plan
		if got := (taskSchedule{c}).check(outer, &checks, &checker{}) != nil; got != want {
			t.Fatalf("roots=%d size=%d plan=%d capacity=%d drain=%d: got %t", roots, size, plan, capacity, drain, got)
		}
	})
}

// Construct the dynamic drain independently of completionSum. A
// root bound and the number of live roots are not interchangeable.
func FuzzTreeDrain(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("task.tree.drain", "drain")
	word, narrow := types.Types[types.TINT], types.Types[types.TINT8]
	roots := ir.NewNameAt(pos, pkg.Lookup("roots"), narrow)
	other := ir.NewNameAt(pos, pkg.Lookup("other"), narrow)
	f.Add(int64(3), int64(3), int64(0), byte(0))
	for i := range 8 {
		f.Add(int64(3), int64(3), int64(0), byte(1<<i))
	}
	f.Add(int64(3), int64(2), int64(0), byte(0))
	f.Add(int64(3), int64(3), int64(1), byte(0))
	f.Fuzz(func(t *testing.T, size, factor, low int64, edit byte) {
		clamp := ir.NewCallExpr(pos, ir.OMAX, nil, ir.Nodes{roots, ir.NewInt(pos, low)})
		clamp.SetType(narrow)
		widen := ir.NewConvExpr(pos, ir.OCONV, word, clamp)
		drain := ir.NewBinaryExpr(pos, ir.OMUL, widen, ir.NewInt(pos, factor))
		drain.SetType(word)
		if edit&1 != 0 {
			clamp.Args[0] = other
		}
		if edit&2 != 0 {
			clamp.SetOp(ir.OMIN)
		}
		if edit&4 != 0 {
			clamp.KeepAlive = []*ir.Name{other}
		}
		if edit&8 != 0 {
			widen.SetType(narrow)
		}
		if edit&16 != 0 {
			widen.TypeWord = other
		}
		if edit&32 != 0 {
			drain.SetOp(ir.OADD)
		}
		if edit&64 != 0 {
			drain.SetInit(ir.Nodes{other})
		}
		if edit&128 != 0 {
			drain.X = roots
		}
		want := size >= 2 && size <= maxTasks && factor == size && low == 0 && edit == 0
		if got := validCompletionSum(drain, []completionTerm{{roots, size}}, nil, true); got != want {
			t.Fatalf("size=%d factor=%d low=%d edit=%08b: got %t", size, factor, low, edit, got)
		}
	})
}

// Compare a complete drain with a direct enumeration of roots and
// descendants. Removing or duplicating a site must invalidate the plan
// even when the number of completion signals happens to match.
func FuzzInterleavedCycle(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("task.cycle.interleaved", "interleaved")
	sym := pkg.Lookup("done")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	for i := range 8 {
		f.Add(uint8(4), []byte{0, 2, 0}, uint8(i))
	}
	f.Fuzz(func(t *testing.T, width uint8, edges []byte, change uint8) {
		if len(edges) < 2 || len(edges) > 12 {
			return
		}
		roots := int64(width%4 + 1)
		var total int64
		for range roots {
			for _, children := range edges {
				total++
				for range children % 8 {
					total++
				}
			}
		}
		c, outer, checks := testCycle(sym, typ, total, roots, total, total)
		launch := c.active[0].(*ir.RangeStmt)
		launch.Body = nil
		checks.trees = make(map[*ir.GoDeferStmt]int64)
		for _, children := range edges {
			spawn := ir.NewGoDeferStmt(pos, ir.OGO, nil)
			launch.Body = append(launch.Body, spawn)
			checks.launches[spawn] = c.done
			if n := children % 8; n != 0 {
				checks.trees[spawn] = 1 + int64(n)
			}
		}
		if (taskSchedule{c}).check(outer, &checks, &checker{}) == nil {
			t.Fatal("rejected full drain")
		}
		last := len(launch.Body) - 1
		site := launch.Body[last].(*ir.GoDeferStmt)
		switch change % 7 {
		case 0:
			launch.Body = launch.Body[:last]
		case 1:
			launch.Body[last] = launch.Body[0]
		case 2:
			checks.launches[site] = nil
		case 3:
			site.SetInit(ir.Nodes{c.wait})
		case 4:
			c.wait.X = ir.NewInt(pos, total-1)
		case 5:
			c.count--
		case 6:
			checks.trees[site] = max(1, checks.trees[site]) + 1
		}
		if (taskSchedule{c}).check(outer, &checks, &checker{}) != nil {
			t.Fatalf("accepted change %d", change%7)
		}
	})
}

// Two independent loop counts and a fixed launch use three different
// proofs. Try substituting counts with identical bounds, omitting clamps,
// changing a multiplier and introducing extra actions at the drain.
func FuzzCompletionSum(f *testing.F) {
	initReleaseTestTypes()
	pos := src.NoXPos
	pkg := types.NewPkg("task.completion.sum", "sum")
	word := types.Types[types.TINT]
	x := ir.NewNameAt(pos, pkg.Lookup("x"), word)
	y := ir.NewNameAt(pos, pkg.Lookup("y"), word)
	f.Add(byte(2), byte(3), byte(0))
	for i := range 8 {
		f.Add(byte(1), byte(1), byte(1<<i))
	}
	f.Fuzz(func(t *testing.T, weight, extra, edit byte) {
		size, fixed := int64(weight)+1, int64(extra)+1
		var count completionCount
		if !count.add(x, 8, size) || !count.add(y, 8, 1) || !count.add(nil, fixed, 1) || count.limit != 8*(size+1)+fixed {
			t.Fatal("incorrect completion bound")
		}
		clamp := func(name *ir.Name) *ir.CallExpr {
			c := ir.NewCallExpr(pos, ir.OMAX, nil, ir.Nodes{name, ir.NewInt(pos, 0)})
			c.SetType(word)
			return c
		}
		binary := func(op ir.Op, a, b ir.Node) *ir.BinaryExpr {
			n := ir.NewBinaryExpr(pos, op, a, b)
			n.SetType(word)
			return n
		}
		var a, b ir.Node = clamp(x), clamp(y)
		if edit&1 != 0 {
			a = clamp(y)
		}
		if edit&2 != 0 {
			b = y
		}
		if edit&4 != 0 {
			size++
		}
		if size > 1 {
			a = binary(ir.OMUL, a, ir.NewInt(pos, size))
		}
		sum := binary(ir.OADD, a, b)
		if edit&8 != 0 {
			sum.SetOp(ir.OSUB)
		}
		if edit&16 != 0 {
			fixed--
		}
		total := binary(ir.OADD, sum, ir.NewInt(pos, fixed))
		if edit&32 != 0 {
			total.SetInit(ir.Nodes{x})
		}
		if edit&64 != 0 {
			sum.RType = x
		}
		if edit&128 != 0 {
			total.SetType(types.Types[types.TINT8])
		}
		if count.matches(total, nil) != (edit == 0) {
			t.Fatalf("weight=%d extra=%d edit=%08b", weight, extra, edit)
		}
	})
}

// Compare independently generated completion channels and waits with
// the schedule reconstructed from the body. Each mutation breaks exactly
// one boundary, including when adjacent phases have equal trip counts.
func FuzzTaskSchedule(f *testing.F) {
	initReleaseTestTypes()
	pkg := types.NewPkg("audit.schedule", "schedule")
	typ := types.NewChan(types.Types[types.TINT], types.Cboth)
	const mutations = 13
	for i := range byte(mutations) {
		f.Add([]byte{1, 1, 3}, i, byte(0))
	}
	f.Fuzz(func(t *testing.T, widths []byte, change, index byte) {
		if len(widths) < 2 || len(widths) > 32 {
			return
		}
		var schedule taskSchedule
		var checks taskChecks
		var outer *ir.RangeStmt
		for i, width := range widths {
			n := int64(width) + 1
			c, r, audit := testCycle(pkg.Lookup("done"), typ, n, n, n, n)
			if i == 0 {
				outer, checks = r, audit
			} else {
				maps.Copy(checks.waits, audit.waits)
				maps.Copy(checks.launches, audit.launches)
			}
			if width&1 != 0 {
				c.before = ir.Nodes{ir.NewBlockStmt(src.NoXPos, nil)}
			}
			// Vary the amount of parent work independently of the
			// preceding phase. Each block is inside the publication interval.
			for range width >> 1 & 3 {
				c.active = append(c.active, ir.NewBlockStmt(src.NoXPos, nil))
			}
			schedule = append(schedule, c)
		}
		schedule.install(outer)
		proofs := schedule.check(outer, &checks, &checker{})
		if len(proofs) != len(widths) {
			t.Fatal("valid phases rejected")
		}
		at := 0
		for k, p := range proofs {
			at += int(widths[k] & 1)
			if p.first != at || p.taskCycle != &schedule[k] {
				t.Fatalf("phase %d starts at %d, want %d", k, p.first, at)
			}
			at += 2 + int(widths[k]>>1&3)
		}
		i := int(index) % len(schedule)
		p, q := proofs[i], proofs[(i+1)%len(schedule)]
		switch change % mutations {
		case 0:
			outer.Body = outer.Body[:p.first+1]
		case 1:
			outer.Body[p.first+len(p.active)] = q.wait
		case 2:
			outer.Body[p.first] = q.active[0]
		case 3:
			p.wait.X = ir.NewInt(src.NoXPos, p.count-1)
		case 4:
			checks.waits[p.wait] = q.done
		case 5:
			stmt := ir.NewBlockStmt(src.NoXPos, nil)
			stmt.SetInit(ir.Nodes{q.wait.Body[0]})
			p.before = ir.Nodes{stmt}
			schedule.install(outer)
		case 6:
			p.done = q.done
			checks.waits[p.wait] = q.done
			p.wait.Body = q.wait.Body
			checks.launches[p.active[0].(*ir.RangeStmt).Body[0].(*ir.GoDeferStmt)] = q.done
		case 7:
			p.wait.Body = nil
		case 8:
			p.before = ir.Nodes{q.active[0]}
			schedule.install(outer)
		case 12:
			// Replacing a declaration must update the parent work
			// observed on the next replay, including hidden effects.
			start := p.first - len(p.before)
			p.before = ir.Nodes{ir.NewBlockStmt(src.NoXPos, nil)}
			schedule.install(outer)
			stmt := ir.NewBlockStmt(src.NoXPos, nil)
			stmt.SetInit(ir.Nodes{q.wait.Body[0]})
			outer.Body[start] = stmt
			if p.before[0] != stmt {
				t.Fatal("stale parent statement")
			}
		case 9, 10, 11:
			// Keep the plan and body in agreement. Only an inspection of
			// the block itself can find a bypass or forged completion.
			var effect ir.Node
			switch change % mutations {
			case 9:
				effect = ir.NewBranchStmt(src.NoXPos, ir.OCONTINUE, nil)
			case 10:
				effect = q.wait.Body[0]
			case 11:
				effect = q.active[0]
			}
			p.active = append(p.active, ir.NewBlockStmt(src.NoXPos, ir.Nodes{effect}))
			schedule.install(outer)
		}
		if schedule.check(outer, &checks, &checker{}) != nil {
			t.Fatalf("accepted mutation %d in phase %d", change%mutations, i)
		}
	})
}

// The structural mutation tests only consume successful proofs.
func (s taskSchedule) check(r *ir.RangeStmt, tasks *taskChecks, bounds *checker) []phaseProof {
	proofs, _ := s.prove(r, tasks, bounds)
	return proofs
}
func (tasks *taskChecks) channelJoins(main *ir.Func) channelJoins {
	joins, _ := tasks.proveChannelJoins(main)
	return joins
}
