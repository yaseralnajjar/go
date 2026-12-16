// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

const cellFactory = `
//go:noinline
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}
`

func TestOwnerReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"
`+cellFactory+`
func loop() *int {
	p := cell(1)
	for i := range 4 {
		if i == 1 { continue }
		p = cell(*p+i)
	}
	return p
}

func branch(take bool) int {
	p := new(int)
	q := cell(7)
	if take { p = q } else { *p = 3 }
	return *p
}

func main() {
	p := loop()
	q := cell(7)
	p, q = q, p
	if *p != 7 || *q != 6 { return }
	p, p = cell(*q), cell(*p+1)
	if *p != 8 { return }
	p, r := cell(*p+1), p
	if *p != 9 || *r != 8 { return }
	a, b, c := cell(1), cell(2), cell(3)
	a, b, c = b, c, a
	if *a != 2 || *b != 3 || *c != 1 { return }
	a, a = b, a
	if *a != 2 { return }
	if branch(false) != 3 || branch(true) != 7 { return }
	x := new(int)
	for i := range 20 {
		y := cell(*x+1)
		x = y
		if i == 8 { break }
	}
	if *x != 9 { return }
	x = new(int)
	if *x != 0 { return }
	left, right := new(int), new(int)
	*left = 1
	*right = 3
	for range 5 { left, right = right, left }
	if *left != 3 || *right != 1 { return }
	sum := 0
	for t := cell(1); *t < 5; t = cell(*t+1) {
		if *t == 3 { continue }
		sum += *t
	}
	if sum != 7 { return }
	for u, v := cell(1), cell(2); *u < 5; u, v = v, cell(*u+*v) {
		sum += *u
	}
	if sum != 13 { return }
	page := leaf.New(11)
	page = leaf.Clone(page)
	page = leaf.New(page[0]+1)
	if page[0] == 12 { println("pass") }
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

// Large owners force a separate mapping per generation. Check address
// reuse as well as the order of acquisition and release at each store.
func TestReplacementLifetimes(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"loop", `p:=leaf.New(1); for i:=range 4 {if i==1{continue}; p=leaf.New(p[0]+i)}; if p[0]==6{println("pass")}`, "1 2 -1 3 -2 4 -3 write -4"},
		{"swap", `p,q:=leaf.New(1),leaf.New(2); p,q=q,p; if p[0]==2 && q[0]==1{println("pass")}`, "1 2 write -1 -2"},
		{"repeat", `p:=leaf.New(1); p,p=leaf.New(p[0]+1),leaf.New(p[0]+2); if p[0]==3{println("pass")}`, "1 2 3 -1 -2 write -3"},
		{"move in loop", `p:=leaf.New(0); for range 2 {q:=leaf.New(p[0]+1); p=q}; if p[0]==2{println("pass")}`, "1 2 -1 3 -2 write -3"},
		{"break after move", `p:=leaf.New(0);for range 3{q:=leaf.New(p[0]+1);p=q;if p[0]==1{continue};break};if p[0]==2{println("pass")}`, "1 2 -1 3 -2 write -3"},
		{"switch swap", `p,q:=leaf.New(1),leaf.New(2);switch p[0]{case 1:p,q=q,p;break};if p[0]==2&&q[0]==1{println("pass")}`, "1 2 write -1 -2"},
		{"move before panic", `defer func(){if recover()!=nil{println("pass")}}(); p,q:=leaf.New(1),leaf.New(2);p=q;panic(p[0])`, "1 2 -1 write -2"},
		{"deferred snapshot", `p:=leaf.New(5);for range 1{defer report(p[0])};p=leaf.New(6);if p[0]!=6{println("bad")}`, "1 2 -1 write -2"},
		{"finished range", `p:=leaf.New(0);for range p[:1]{p[0]++};p=leaf.New(p[0]+1);if p[0]==2{println("pass")}`, "1 2 -1 write -2"},
		{"borrow", `p:=leaf.New(1); p=leaf.Clone(p); if p[0]==1{println("pass")}`, "1 2 -1 write -2"},
		{"recovery", `defer func(){if recover()!=nil{println("pass")}}(); p:=leaf.New(1); p=leaf.New(p[0]); panic(p[0])`, "1 2 -1 write -2"},
		{"branch", `p,q:=leaf.New(1),leaf.New(2); if p[0]==1{p=q}; if p[0]==2{println("pass")}`, "1 2 -1 write -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc report(v int){if v==5 {println(\"pass\")}}\nfunc main(){"+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

func TestReplacementRejections(t *testing.T) {
	for _, tc := range []struct{ name, body, diagnostic string }{
		{"moved source", "p,q:=cell(1),cell(2); p=q; _=*q+*p", "live owner"},
		{"moved destination", "p:=cell(1); q:=p; p=cell(2); _=*p+*q", "live heap owner"},
		{"maybe moved", "p,q:=cell(1),cell(2); if *p==1 {p=q}; q=cell(3); _=*q", "live heap owner"},
		{"duplicate source", "p,q:=cell(1),cell(2); p,q=q,q; _=*p", "same owner twice"},
		{"defer then transfer in loop", "p,q:=cell(1),cell(2);defer use(p);for range 2{p=cell(2);q=p};use(q)", "borrowed by defer"},
		{"conditional defer and transfer", "p,q:=cell(1),cell(2);if *p==1{defer use(p);q=p};use(q)", "borrowed by defer"},
		{"new defer after replacement", "p,q:=cell(1),cell(2);defer use(p);if *p==1{p=cell(2);defer use(p);q=p};use(q)", "borrowed by defer"},
		{"pinned swap", "p,q:=cell(1),cell(2);defer use(p);p,q=q,p;use(q)", "borrowed by defer"},
		{"range defer before replacement", "p:=cell(1); for range 2{defer use(p)}; p=cell(2)", "requires scalar arguments"},
		{"range defer before move", "p:=cell(1); for range 2{defer use(p)}; {q:=p; _=*q}", "requires scalar arguments"},
		{"deferred source", "p,q:=cell(1),cell(2); defer use(q); p=q; _=*p", "borrowed by defer"},
		{"range", "p:=new([3]int); for range p[:]{p=new([3]int)}", "borrowed by range"},
		{"nested range", "p:=new([3]int); for range p[:]{for range 1{p=new([3]int)}}", "borrowed by range"},
		{"stored view", "p:=new([3]int); s:=p[:]; p=new([3]int); _=s[0]", "local slice requires"},
		{"stored range view", "p:=new([3]int); s:=p[:]; for range s{p=new([3]int)}", "local slice requires"},
		{"deferred closure", "p,q:=cell(1),cell(2); defer func(){use(q)}(); p=q; _=*p", "defer requires a named function"},
		{"relay in parallel", "p,q:=cell(1),cell(2); p,q=relay(q),cell(3); _=*p", "requires a fresh result"},
		{"relay moved root", "p:=cell(1); b:=relay(p); p=cell(2); _=*b", "live heap owner"},
		{"backedge", "p,q:=cell(1),cell(2); for range 2{p=q}; _=*p", "loop backedge"},
		{"post consumes external", "p,q:=cell(1),cell(2); for ; *p<2; p=q {}", "loop backedge"},
		{"address", "p:=cell(1); x:=2; p=&x; _=*p", "fresh allocation"},
		{"capture", "p:=cell(1); f:=func()int{return *p}; p=cell(2); _=f()", "stable read-only pointers"},
		{"zero size", "p:=new(struct{}); p=new(struct{}); _=p", "zero-sized"},
		{"nil", "p:=cell(1); p=nil; _=*p", "fresh allocation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"func use(p *int){*p++}\nfunc relay(p *int)*int{return p}\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(out, tc.diagnostic) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("want %q with %v: %v\n%s", tc.diagnostic, flags, err, out)
				}
			}
		})
	}
}

func TestReplacementMixedResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
`+cellFactory+`
func pick(p *int) *int {
	if *p > 0 { return p }
	return new(int)
}
func main() {
	p := cell(1)
	p = pick(p)
	if *p == 1 { println("pass") }
}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot return a borrow") {
		t.Fatalf("accepted ambiguous pointer result or wrong diagnostic: %v\n%s", err, out)
	}
}
