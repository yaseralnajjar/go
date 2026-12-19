// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestBisection(t *testing.T) {
	dir := setup(t)
	write(t, dir, "locate/locate.go", `package locate
func Find[T ~int16](s []T, x T) (int,bool) {
	lo:=0
	hi:=len(s)
	for lo<hi{
		i:=int(uint(hi+lo)>>1)
		if x<=s[i]{hi=i}else{lo=i+1}
	}
	return lo,lo<len(s)&&s[lo]==x
}`)
	write(t, dir, "main.go", `package main
import ("slices"; "example.org/check/locate")
type key int16
func check(a []key) bool {
	for x:=key(-3); x<40; x++ {
		i,ok:=slices.BinarySearch(a,x)
		j,has:=locate.Find(a,x)
		pos:=0
		found:=false
		for _,v:=range a{
			if v<x{pos++}
			if v==x{found=true}
		}
		if i!=pos||j!=pos||ok!=found||has!=found{return false}
	}
	return true
}
func main(){
	var s []key
	if !check(s){return}
	for i:=range 96{
		s=append(s,key(i/3)-2)
		if !check(s){return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestBisectionWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func search(c chan int,x int){
	var s [16]int
	for i:=range s{s[i]=2*i}
	i,ok:=slices.BinarySearch(s[:],x)
	if ok{c<-i}else{c<- -i}
}
func main(){
	c:=make(chan int)
	go search(c,30)
	go search(c,31)
	x:= <-c
	y:= <-c
	if x+y == -1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const searchBody = `n:=len(s)
	i,j:=0,n
	for i<j{
		h:=int(uint(i+j)>>1)
		if s[h]<x{i=h+1}else{j=h}
	}
	return i<n&&s[i]==x`

func TestInvalidBisection(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"negative", ":=0,n", ":=-1,n"},
		{"mixed lower", "i,j:=0,n", "i:=0;i,j:=-1,n"},
		{"mixed upper", "i,j:=0,n", "j:=n;i,j:=0,n+1"},
		{"cap", "len(s)", "cap(s)"},
		{"wrong header", "len(s)", "len(t)"},
		{"length overwritten", "i,j:=", "n++;i,j:="},
		{"shortened", "for i<j", "s=s[:0];for i<j"},
		{"before", "for i<j", "i=-1;for i<j"},
		{"during", "if s[h]", "j++;if s[h]"},
		{"after", "return i", "i=-1;return i"},
		{"range", "if s[h]", "for j=range 99{};if s[h]"},
		{"pair", "if s[h]", "i,j=j,-1;if s[h]"},
		{"address", "if s[h]", "inc(&j);if s[h]"},
		{"capture", "if s[h]", "func(){j++}();if s[h]"},
		{"inclusive", "i<j", "i<=j"},
		{"signed", "uint(i+j)", "int(i+j)"},
		{"narrow", "uint(i+j)", "uint32(i+j)"},
		{"wrong shift", ">>1", ">>2"},
		{"wrong operands", "i+j", "j+j"},
		{"changed middle", "if s[h]", "h++;if s[h]"},
		{"overshoot", "i=h+1", "i=h+2"},
		{"undershoot", "j=h", "j=h-1"},
		{"post", "for i<j", "for ;i<j;j++"},
		{"exit condition", "i<n", "i<=n"},
		{"unguarded", "i<n&&", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			body := strings.Replace(searchBody, tc.from, tc.to, 1)
			if body == searchBody {
				t.Fatal("unchanged test body")
			}
			write(t, dir, "main.go", `package main
func inc(p *int){*p++}
//go:noinline
func find(s,t []int,x int)bool{`+body+`}
func main(){s:=make([]int,3);t:=make([]int,4);if find(s,t,0){println("found")}}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("missing rejection: %v %s", err, out)
			}
		})
	}
}

// These loops have no indexed accesses. Bounds safety alone would
// miss a non-shrinking interval and let a worker starve the scheduler.
func TestWorkerBisectionProgress(t *testing.T) {
	for _, tc := range []struct{ name, step string }{
		{"stalled lower", "if x<h{i=h}else{j=h}"},
		{"stalled upper", "if x<h{i=h+1}else{j=h+1}"},
		{"continue", "if x==h{continue};if x<h{i=h+1}else{j=h}"},
		{"extra update", "if x<h{i=h+1}else{j=h;i=0}"},
		{"optional", "if x<h{i=h+1}else if x>h{j=h}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func seek(s []int,x int)int{
	i,j:=0,len(s)
	for i<j{
		h:=int(uint(i+j)>>1)
		`+tc.step+`
	}
	return i
}
func worker(c chan int){var a [16]int;c<-seek(a[:],1)}
func main(){c:=make(chan int);go worker(c);_= <-c}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "worker reaches potentially unbounded function main.seek") {
					t.Fatalf("%v: expected worker rejection: %v %s", flags, err, out)
				}
			}
		})
	}
}
