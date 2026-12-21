// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Check each allocation's final value and the peak number of live
// owners. An iteration-local drop slot must start empty on reentry.
func TestLoopOwnerRelease(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		values     []uint64
		peak       uint64
	}{
		{"continue and break", "for i:=range 4{var p *int;if i==1{continue};p=cell(i+1);*p+=10;if i==2{break}}", []uint64{11, 13}, 1},
		{"skipped trips", "p,q:=cell(1),cell(2);for i:=range 5{if i%2==0{continue};p=cell(i+3);q=p;*q+=10}", []uint64{1, 2, 14, 16}, 3},
		{"parallel store", "p,q:=cell(1),cell(2);for i:=range 2{p,q=cell(i+3),cell(i+5);q=p;*q+=10}", []uint64{1, 2, 13, 5, 14, 6}, 4},
		{"labeled break", "p,q:=cell(1),cell(2);L:for i:=0;;i++{p=cell(i+3);for range 1{if i==2{break L}};q=p};*p+=10;*q+=20", []uint64{1, 2, 3, 24, 15}, 3},
		{"conditional transfer", "p,q:=cell(1),cell(2);for i:=0;i<4;i++{p=cell(i+3);if i%2==0{q=p}};*q+=10", []uint64{1, 2, 3, 4, 15, 6}, 3},
		{"partial init", "var p *int;for i:=range 5{if i%2==0{p=cell(i+1)}};if p==nil||*p!=5{return}", []uint64{1, 3, 5}, 2},
		{"conditional move", "var p *int;for i:=range 4{p=cell(i+1);if i%2==0{q:=p;*q+=10}}", []uint64{11, 2, 13, 4}, 2},
		{"nested exit", "var p *int;L:for{for i:=range 3{var q *int;q=cell(i+1);if i==1{p=q;break L}};return};*p+=10", []uint64{1, 12}, 1},
		{"post", "p:=cell(1);for ;*p<2;p=cell(2){q:=cell(3);q=p;*q+=10;continue}", []uint64{11, 3, 2}, 2},
		{"channel", "for i:=range 3{var p *int;p=cell(i+1);c:=make(chan *int,1);c<-p;p=<-c;*p+=10}", []uint64{11, 12, 13}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"func main(){"+tc.body+";println(\"ok\")}")
			checkReplacementLedger(t, dir, 8, tc.values, tc.peak)
		})
	}
}

// A failure at the loop header can see the original slot, an empty
// slot after a transfer, or a replacement committed on the last trip.
func TestLoopConditionRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func next(i,stop int) bool {
	if i==stop {panic(1)}
	return true
}
func run(stop int)(caught bool) {
	defer func(){if recover()!=nil{caught=true}}()
	p,q:=cell(1),cell(2)
	for i:=0;next(i,stop);i++ {
		p=cell(i+3)
		if i==0 {q=p;*q+=10}
	}
	return
}
func main(){if run(0)&&run(1)&&run(2){println("ok")}}`)
	checkReplacementLedger(t, dir, 8, []uint64{1, 2, 1, 2, 13, 1, 2, 13, 4}, 3)
}

// A failed acquisition leaves the destination intact. Unwinding must
// drop the occupied outer slot and only the current iteration's locals.
func TestLoopOwnerRollback(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func fresh(i int) *int {
	p:=cell(i)
	if i==3 {panic(1)}
	return p
}
func run()(caught bool) {
	defer func(){if recover()!=nil{caught=true}}()
	var prev *int
	for i:=range 4 {
		var next *int
		next=fresh(i+1)
		prev=next
		*prev+=10
	}
	return
}
func main(){if run(){println("ok")}}`)
	checkReplacementLedger(t, dir, 8, []uint64{11, 12, 3}, 2)
}

// Save the result before cleanup, including when another reserved
// slot sits above it. The receiver must be the one to release it.
func TestReservedResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+cellFactory+`
func pick(first bool) *int {
	var a,b *int
	a=cell(1)
	b=cell(2)
	if first {return a}
	return b
}
func run(first bool) {
	p:=pick(first)
	*p+=10
}
func main(){run(true);run(false);println("ok")}`)
	checkReplacementLedger(t, dir, 8, []uint64{11, 2, 1, 12}, 2)
}
