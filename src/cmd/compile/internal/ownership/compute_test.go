// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/internal/src"
)

// Compare dispatch with transitive closures on every three-point
// graph. The full graph tells us which communications are reachable.
// A fixed job at the end of a neutral entry path can launch at entry.
// A guarded job needs a statement request. When its condition fails,
// the next job can still run on the scheduler and needs a request too.
func TestComputePaths(t *testing.T) {
	const (
		neutral = iota
		communication
		job
		guarded
		roles
	)
	const n = 3
	type graph [n][n]bool
	via := func(g *graph, k int) {
		for i := range n {
			for j := range n {
				g[i][j] = g[i][j] || g[i][k] && g[k][j]
			}
		}
	}
	fn := new(ir.Func)
	var points [n]*flowPoint
	var stmts [n]ir.Node
	for i := range n {
		points[i] = new(flowPoint)
		stmts[i] = ir.NewBlockStmt(src.NoXPos, nil)
	}
	for edges := range 1 << (n * n) {
		f := newForwardGraph().forward
		var adj graph
		for i, p := range points {
			for j, q := range points {
				if edges&(1<<(n*i+j)) != 0 {
					adj[i][j] = true
					f.next[p] = append(f.next[p], q)
				}
			}
		}
		reach := adj
		for k := range n {
			via(&reach, k)
		}
		for code := range roles * roles * roles {
			role := [n]int{code % roles, code / roles % roles, code / (roles * roles)}
			jobs := make(map[*flowPoint]ir.Node)
			comms := make(map[*flowPoint]bool)
			inputs := make(map[ir.Node]workInput)
			path := adj
			for k, p := range points {
				switch role[k] {
				case neutral:
					via(&path, k)
				case communication:
					comms[p] = true
				case guarded:
					inputs[stmts[k]] = workInput{name: new(ir.Name), scale: 1}
					fallthrough
				case job:
					jobs[p] = stmts[k]
				}
			}
			possible := path
			for k := range n {
				if role[k] == guarded {
					via(&possible, k)
				}
			}
			first := func(i int) bool { return i == 0 || role[0] == neutral && path[0][i] }
			plan := computePhases{inputs: inputs, launch: make(map[*ir.Func]bool), resume: make(map[ir.Node]bool)}
			plan.dispatch(fn, f, points[0], jobs, comms)
			launch := false
			for i, stmt := range stmts {
				if role[i] != job && role[i] != guarded {
					continue
				}
				launch = launch || role[i] == job && first(i)
				resume := role[i] == guarded && first(i)
				for j := range n {
					afterComm := role[j] == communication && (j == 0 || reach[0][j])
					afterGuard := role[j] == guarded && first(j)
					if (afterComm || afterGuard) && possible[j][i] {
						resume = true
					}
				}
				if plan.resume[stmt] != resume {
					t.Fatalf("graph %v roles %v: want resume[%d]=%t", adj, role, i, resume)
				}
			}
			if plan.launch[fn] != launch {
				t.Fatalf("graph %v roles %v: want launch=%t", adj, role, launch)
			}
		}
	}
}

// Compare the backward walk with forward reachability. Point 0 is the
// loop header. Reentering through the lexical entry starts another loop
// invocation and must never be counted as a backedge.
func TestUninterruptedLoop(t *testing.T) {
	const n = 3
	entry := new(flowPoint)
	for edges := range 1 << (n * n) {
		var points [n]flowPoint
		var path [n][n]bool
		for i := range points {
			for j := range points {
				if edges&(1<<(n*i+j)) != 0 {
					path[i][j] = true
					points[j].pred = append(points[j].pred, &points[i])
				}
			}
		}
		points[0].pred = append(points[0].pred, entry)
		entry.pred = []*flowPoint{&points[0]}
		for k := range n {
			for i := range n {
				for j := range n {
					path[i][j] = path[i][j] || path[i][k] && path[k][j]
				}
			}
		}
		for mask := range 1 << n {
			cuts := map[*flowPoint]bool{entry: true}
			want := path[0][0]
			for i := range points {
				if mask&(1<<i) != 0 {
					cuts[&points[i]] = true
					if path[i][0] {
						want = false
					}
				}
			}
			if got := uninterruptedLoop(entry, &points[0], cuts); got != want {
				t.Fatalf("edges %09b cuts %03b: got %t, want %t", edges, mask, got, want)
			}
		}
	}
}
