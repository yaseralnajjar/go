// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestGuardedPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func minimum[T ~int](s []T) T { return slices.Min(s) }
func relay(s []int) int { return minimum(s) }
func third(s []int) int {
 if 2 >= len(s) { panic("short") }
 return s[2]
}
func guarded(s []int) {
 if len(s) >= 4 {
  println(relay(s),slices.Max(s),third(s[1:]))
 }
}
func main() {
 s:=[]int{5,-2,8,4}
 guarded(s)
 guarded(s[:0])
}`)
	checkProfiles(t, dir, "-2 8 4\n")
}

// The same generic declaration is instantiated under different call
// obligations. Only the copy called from main has a proven length.
func TestImportedGuardedPrefix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/first.go", `package leaf
//go:noinline
func First[T ~int](s []T) T {
 if len(s) == 0 {panic("empty")}
 return s[0]
}
func Read(s []int) int {return First(s)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(s []int)(n int) {
 defer func(){if recover()!=nil{n=-1}}()
 return leaf.Read(s)
}
func main(){
 s:=[]int{42}
 println(leaf.First(s),read(s),read(s[:0]))
}`)
	checkProfiles(t, dir, "42 42 -1\n")
}

func TestGuardedPrefixRecovery(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "slices"
func read(s []int)(n int) {
 defer func(){if recover()!=nil{n=-1}}()
 return slices.Min(s)
}
func main(){
 s:=[]int{42,21}
 println(read(s),read(s[:0]))
}`)
	checkProfiles(t, dir, "21 -1\n")
}

func TestGuardedPrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, guard, body string }{
		{"capacity", "len(s)<2", "println(first(s[:1]))"},
		{"second call", "len(s)==0", "println(first(s),first(s[:0]))"},
		{"branch", "len(s)<=1", "if b{s=s[:1]};println(first(s))"},
		{"overflow", "len(s)<=1<<63-1", "println(first(s))"},
		{"exact", "len(s)!=1", "println(first(s))"},
		{"effect", "mark();len(s)==0", "println(first(s))"},
		{"wrong measure", "cap(s)==0", "println(first(s[:0]))"},
		{"defer", "len(s)<2", "defer first(s[:1])"},
		{"indirect", "len(s)<2", "f:=first[int];println(f(s[:1]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func mark(){println("effect")}
func first[T ~int](s []T) T {
 if `+tc.guard+`{panic("bad")}
 return s[0]
}
func run(b bool){s:=make([]int,2,4);`+tc.body+`}
func main(){run(true)}`)
			rejectProfiles(t, dir)
		})
	}
}

// The nonzero test can establish a minimum length after the slice
// succeeds. Negative and oversized endpoints must still recover.
func TestWindowPostcondition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func head(n int)(r int) {
 defer func(){if recover()!=nil{r=-1}}()
 s:=[]int{10,20}
 if n==0{return 0}
 b:=s[:n]
 return b[0]
}
func main(){
 println(head(-1),head(0),head(1),head(2),head(3))
}`)
	checkProfiles(t, dir, "-1 0 10 10 -1\n")
}

func TestWindowPrefixReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"offset", "if n==0{return};println(slices.Min(s[1:n]))"},
		{"reassigned", "if n==0{return};n=0;println(slices.Min(s[:n]))"},
		{"wrong endpoint", "if k==0{return};println(slices.Min(s[:n]))"},
		{"truncated", "if n==0{return};println(slices.Min(s[:uint8(n)]))"},
		{"join", "if n!=0{println(n)};println(slices.Min(s[:n]))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "slices"
func run(n,k int){
 s:=make([]int,256)
 if n<0 || n>256{return}
 `+tc.body+`
}
func main(){run(1,1);run(0,1);run(256,1)}`)
			rejectProfiles(t, dir)
		})
	}
}
