// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestStoredAggregateCapture(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type point struct{x,y int}
func apply(seed point)int{
	var counts [2]int
	f:=func(delta point)int{
		counts[0]++
		seed.x+=delta.x
		seed.y+=delta.y
		delta.x=99
		return seed.x+seed.y
	}
	step:=point{2,3}
	for i:=range 4096{
		if f(step)!=5*(i+1)+1||step.x!=2{return -1}
	}
	return counts[0]+seed.x+seed.y
}
func main(){
	x:=point{1,0}
	if apply(x)==24577&&x.x==1&&x.y==0{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// Each factory result owns an independent copy of the arguments.
// Subsequent calls must see the state left by the preceding call.
func TestReturnedAggregateCapture(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type pair struct{a,b int}
func counter(p pair,delta [2]int)func(pair)int{
	return func(x pair)int{
		p.a+=x.a*delta[0]
		p.b+=x.b*delta[1]
		return p.a+p.b
	}
}
func main(){
	p:=pair{1,2}
	x:=counter(p,[2]int{1,2})
	y:=counter(p,[2]int{2,3})
	p.a=1000
	if x(pair{1,1})==6&&y(pair{1,1})==8&&x(pair{2,2})==12&&y(pair{2,2})==18&&p.a==1000{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestDisjointAggregateCapture(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type row struct{x,y int}
func main(){
	var a [2]row
	a[0].y=7
	a[1].x=9
	next:=func()int{a[0].x++;return a[0].x}
	if a[0].y+next()==8 && next()+a[1].x==11{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
