// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The loop result is initialized on every exit, including the labeled
// break from the inner loop. No continue reaches the read after it.
func TestLoopOwnerEdges(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+loopCell+`
func choose(n int) int {
	var result *int
Outer:
	for i:=0;;i++ {
		var next *int
		switch i%3 {
		case 0:
			next=makeCell(i)
		case 1:
			next=makeCell(i+10)
		default:
			next=makeCell(i+20)
		}
		for j:=range 2 {
			if i<n {continue Outer}
			if j==0 && i%2==0 {result=next;break Outer}
		}
		result=makeCell(-*next)
		break
	}
	return *result
}
func replace(n int) int {
	var p *int
	for i:=range n {
		if i%2==0 {p=makeCell(i)}
	}
	if p==nil {return -1}
	return *p
}
func post(n int) int {
	p:=makeCell(0)
	for ;*p<n;p=makeCell(n) {
		q:=makeCell(1);q=p
		if *q==0 {continue}
		return -1
	}
	return *p
}
func main(){
	println(choose(0),choose(4),choose(5),replace(0),replace(6),post(7))
}`)
	checkProfiles(t, dir, "0 14 -25 -1 4 7\n")
}

func TestLoopOwnerEdgesReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"zero trips", "var p *int;for range n{p=makeCell(1)};use(p)"},
		{"post only", "var p *int;for ;n>0;p=makeCell(1){use(p);n--}"},
		{"continue bypasses store", "var p *int;for ;n>0;use(p){n--;if n==1{continue};p=makeCell(n)}"},
		{"previous iteration", "for i:=range n{var p *int;if i==0{p=makeCell(i)};use(p)}"},
		{"missing break value", "var p *int;for {if n==0{break};p=makeCell(n);break};use(p)"},
		{"labeled break", "var p *int;L:for {switch n{case 1:break L};p=makeCell(n);break};use(p)"},
		{"post reads moved", "p:=makeCell(1);for ;n>0;p=makeCell(*p){q:=makeCell(0);q=p;use(q);n--}"},
		{"defer on one path", "p:=makeCell(1);if n>0{defer use(p)};q:=p;p=makeCell(2);use(q)"},
		{"loan escapes iteration", "var p *int;for i:=range n{p=makeCell(i);defer use(p)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+loopCell+"func use(p *int){*p++}\nfunc run(n int){"+tc.body+"}\nfunc main(){run(2)}")
			rejectProfiles(t, dir)
		})
	}
}
