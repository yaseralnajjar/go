// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

// Select a group of counters before launching the writers. Check the
// original selection after each join, including the untouched groups.
package main

import "sync"

type counter struct{ hits, total int }

type metrics struct {
	groups [32][64]counter
}

const (
	workers = 8
	phases  = 4
	rounds  = 1 << 20
	stride  = 1024
)

//go:noinline
func group(n int) int { return n }

func main() {
	t := new(metrics)
	k := group(19)
	if k < 0 || k >= 32 {
		return
	}
	g := &t.groups[k]
	k = 0
	var mu sync.Mutex
	var wg sync.WaitGroup
	for phase := range phases {
		for id := range workers {
			wg.Go(func() {
				for i := range rounds {
					if i%stride != 0 {
						continue
					}
					j := (i/stride + id) & 63
					mu.Lock()
					g[j&63].hits++
					g[j&63].total += id + 1
					mu.Unlock()
				}
			})
		}
		wg.Wait()
		n := (phase + 1) * (rounds / stride / 64)
		for i := range 64 {
			if t.groups[19][i].hits != n*workers || t.groups[19][i].total != n*workers*(workers+1)/2 || t.groups[k][i].hits != 0 {
				return
			}
		}
	}
	println("ok")
}
