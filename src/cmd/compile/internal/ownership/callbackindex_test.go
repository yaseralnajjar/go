// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// Compare every insertion position against a linear scan. Include empty
// inputs and duplicate values, with the final probe on both sides of n.
func TestSearchCallbackIndex(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sort"
func search(b []int)bool{
 for x:=-1;x<36;x++{
  want:=0
  found:=false
  for _,v:=range b{if v<x{want++};if v==x{found=true}}
  i:=sort.Search(len(b),func(k int)bool{return b[k]>=x})
  j,ok:=sort.Find(len(b),func(k int)int{return x-b[k]})
  if i!=want||j!=want||ok!=found{return false}
 }
 return true
}
func text(s string,x byte)int{return sort.Search(len(s),func(i int)bool{return s[i]>=x})}
func main(){
 var b []int
 if !search(b){return}
 for i:=range 96{b=append(b,i/3);if !search(b){return}}
 if text("abcdefgh",'d')==3&&text("",'z')==0{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestSearchCallbackWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sort"
func run(out chan int,target int){
 data:=make([]int,32)
 for i:=range data{data[i]=2*i}
 x:=sort.Search(len(data),func(i int)bool{return data[i]>=target})
 y,ok:=sort.Find(len(data),func(i int)int{return target-data[i]})
 if ok&&y==x{out<-x}else{out<- -1}
}
func main(){
 c:=make(chan int,2)
 go run(c,10)
 go run(c,60)
 a:=<-c
 b:=<-c
 println(a+b)
}`)
	checkProfiles(t, dir, "35\n")
}

func TestSearchCallbackLimit(t *testing.T) {
	for _, tc := range []struct{ name, limit, body string }{
		{"capacity", "cap(b)", "return b[i]>0"},
		{"long", "len(b)+1", "return b[i]>0"},
		{"other", "len(a)", "return b[i]>0"},
		{"index", "len(b)", "i++;return b[i]>0"},
		{"offset", "len(b)", "return b[i+1]>0"},
		{"shortened", "len(b)", "b=b[:0];return b[i]>0"},
		{"extra", "len(b)", "return b[i]>0&&a[i]>0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sort"
//go:noinline
func check(a,b []int)int{return sort.Search(`+tc.limit+`,func(i int)bool{`+tc.body+`})}
func main(){a:=make([]int,5);b:=make([]int,2,8);println(check(a,b))}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestSearchCallbackProof(t *testing.T) {
	const source = `package leaf
func Lookup(n int, f func(int)int)(i int,ok bool){
 i,j:=0,n
 for i<j{
 h:=int(uint(i+j)>>1)
 if f(h)>0{i=h+1}else{j=h}
 }
 return i,i<n&&f(i)==0
}`
	for _, tc := range []struct{ name, from, to string }{
		{"exact", "", ""},
		{"inclusive", "i<j", "i<=j"},
		{"upper", "j:=0,n", "j:=0,n+1"},
		{"initial", "j:=0,n", "j:=-1,n"},
		{"extra", "for i<j", "f(n);for i<j"},
		{"stalled", "i=h+1", "i=h"},
		{"overshoot", "i=h+1", "i=h+2"},
		{"signed", "uint(i+j)", "int(i+j)"},
		{"narrow", "uint(i+j)", "uint32(i+j)"},
		{"shift", ">>1", ">>2"},
		{"wrong", "f(h)", "f(j)"},
		{"post", "for i<j", "for ;i<j;j++"},
		{"hidden", "if f(h)", "if i++;f(h)"},
		{"unguarded", "i<n&&", ""},
		{"reversed", "i<n&&f(i)==0", "f(i)==0&&i<n"},
		{"pastEnd", "i<n&&", "i<=n&&"},
		{"changed", "f(i)==0", "f(i+1)==0"},
		{"replace", "i<n&&", "i<n||"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := strings.Replace(source, tc.from, tc.to, 1)
			if tc.from != "" && src == source {
				t.Fatal("unchanged test input")
			}
			write(t, dir, "leaf/find.go", src)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
//go:noinline
func lookup(b []int,x int)(int,bool){
 return leaf.Lookup(len(b),func(k int)int{return x-b[k]})
}
func main(){b:=make([]int,12);i,ok:=lookup(b,1);println(i,ok)}`)
			if tc.from == "" {
				checkProfiles(t, dir, "12 false\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

func TestSearchLibrary(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sort"
func main(){
 a:=[]int{-4,-2,-2,0,1}
 f:=[]float64{-2,-1,-1,2}
 s:=[]string{"","a","aa","aa","b","π"}
 println(sort.SearchInts(a,-2),sort.SearchInts(a,5),sort.SearchInts(nil,5))
 println(sort.SearchFloat64s(f,-1),sort.SearchFloat64s(f,1),sort.SearchFloat64s(nil,5))
 println(sort.SearchStrings(s,"aa"),sort.SearchStrings(s,"z"),sort.SearchStrings(nil,""))
}`)
	checkProfiles(t, dir, "1 5 0\n1 3 0\n2 5 0\n")
}

func TestSearchLibraryCaller(t *testing.T) {
	dir := setup(t)
	// The template is local to a dependency, with a reachable wrapper.
	// Its unused sibling has an unsupported callback. Only the reached
	// definitions should participate in specialization and verification.
	write(t, dir, "main.go", `package main
import "example.org/check/lookup"
func main(){
 a:=[]int{1,3,5,7}
 println(lookup.At(a,6),lookup.At(nil,1))
}`)
	const source = `package lookup
func locate(n int,f func(int)bool)int{
 i,j:=0,n
 for i<j{
 h:=int(uint(i+j)>>1)
 if !f(h){i=h+1}else{j=h}
 }
 return i
}
func At(a []int,x int)int{return locate(len(a),func(k int)bool{return a[k]>=x})}
func Other()int{return locate(3,nil)}
`
	for _, change := range []bool{false, true, false} {
		content := source
		if change {
			content = strings.Replace(content, "f(h)", "f(j)", 1)
		}
		write(t, dir, "lookup/lookup.go", content)
		if change {
			rejectProfiles(t, dir)
		} else {
			checkProfiles(t, dir, "3 0\n")
		}
	}
}

func TestCallbackLibraryCaller(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Apply(n int,fn func(int)int)int{return fn(fn(n))}`)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Count(n int)int{
 x:=2
 y:=leaf.Apply(n,func(v int)int{x++;return x+v})
 return x+y
}
func Unused()int{return leaf.Apply(0,nil)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
func main(){println(relay.Count(1))}`)
	checkProfiles(t, dir, "12\n")
}
