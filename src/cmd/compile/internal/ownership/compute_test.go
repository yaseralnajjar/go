// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership

import (
	"testing"

	"cmd/compile/internal/ir"
	"cmd/internal/src"
)

// Compare dispatch with two transitive closures on every three-point
// graph. The full graph tells us which communications are reachable.
// Paths through only neutral vertices connect each such communication
// to the first job on each outgoing path.
func TestComputePaths(t *testing.T) {
	const (
		neutral = iota
		communication
		job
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
		for code := range 3 * 3 * 3 {
			role := [n]int{code % 3, code / 3 % 3, code / 9}
			jobs := make(map[*flowPoint]ir.Node)
			comms := make(map[*flowPoint]bool)
			path := adj
			for k, p := range points {
				switch role[k] {
				case neutral:
					via(&path, k)
				case communication:
					comms[p] = true
				case job:
					jobs[p] = stmts[k]
				}
			}
			plan := computePhases{launch: make(map[*ir.Func]bool), resume: make(map[ir.Node]bool)}
			plan.dispatch(fn, f, points[0], jobs, comms)
			launch := false
			for i, stmt := range stmts {
				if role[i] != job {
					continue
				}
				launch = launch || i == 0 || role[0] == neutral && path[0][i]
				resume := false
				for j := range n {
					if role[j] == communication && (j == 0 || reach[0][j]) && path[j][i] {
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
