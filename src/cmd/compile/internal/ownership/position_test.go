// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestInsertionPoint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "sort"
func Position(a []int, key int) int {
	return sort.Search(len(a),func(i int) bool { return a[i]>=key })
}
func Forward(a []int, key int) int {return Position(a,key)}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/leaf"; "sort")
func check(a []int) bool {
	for key:=-1;key<=20;key++ {
		want:=0
		for _,v:=range a { if v<key { want++ } }
		i:=leaf.Forward(a,key)
		j:=sort.SearchInts(a,key)
		if i<len(a) && a[i]<key { return false }
		if j!=len(a) && a[j]<key { return false }
		if i!=want || j!=want || len(a[i:])!=len(a)-want {return false}
	}
	return true
}
func main(){
	var a []int
	if !check(a){return}
	for i:=range 48 {
		a=append(a,i/3)
		if !check(a) {return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestInsertionPointReject(t *testing.T) {
	for _, tc := range []struct{ name, stmt string }{
		{"end", "println(a[i])"},
		{"inclusive", "if i<=len(a){println(a[i])}"},
		{"other", "b:=make([]int,1);if i<len(a){println(b[i])}"},
		{"reassigned", "i=-1;if i<len(a){println(a[i])}"},
		{"different header", "b:=make([]int,4);if i<len(b){println(a[i])}"},
		{"shortened", "a=a[:1];if i!=len(a){println(a[i])}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "sort"
func main(){
	a:=make([]int,3)
	i:=sort.SearchInts(a,42)
`+tc.stmt+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestIndexFromEnd(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fill(b []byte){
	if len(b)<7{return}
	for i:=range 5 {
		b[len(b)-2-i]=byte(i+1)
	}
	for i:=range 5 {
		b[len(b)-(i+2)]++
	}
}
func main(){
	b:=make([]byte,7)
	fill(b)
	for _,v:=range b {println(v)}
}`)
	checkProfiles(t, dir, "0\n6\n5\n4\n3\n2\n0\n")
}

func TestIndexFromEndReject(t *testing.T) {
	for _, index := range []string{
		"len(a)-i",
		"len(a)-3-i",
		"len(a)-(i+3)",
		"len(a)-(i-1)",
		"len(a)-1-(i+9223372036854775807)",
		"len(b)-2-i",
	} {
		t.Run(index, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func fill(a,b []byte){
	if len(a)<6{return}
	for i:=range 5 {
		a[`+index+`]=byte(i)
	}
}
func main(){a:=make([]byte,6);b:=make([]byte,8);fill(a,b)}`)
			rejectProfiles(t, dir)
		})
	}
}
