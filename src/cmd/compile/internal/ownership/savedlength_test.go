// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestSavedLength(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(grow bool) {
	var b []byte
	b=append(b,65,66)
	n:=len(b)
	if grow { b=append(b,make([]byte,1024)...)}
	b=b[:n]
Outer:
	for i:=range 4 {
		if i==1 { continue Outer }
		b=append(b,67)
		b=b[0:n]
	}
	b=append(b,68)
	println(string(b))
}
func main(){run(true);run(false)}`)
	checkProfiles(t, dir, "ABD\nABD\n")
}

func TestRejectSavedLength(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"shorter branch", "if ok { b=b[:0] }; b=b[:n]"},
		{"shorter backedge", "for range 2 { b=b[:n]; b=b[:0] }"},
		{"post", "for i:=0;i<2;b=b[:0]{i++;b=b[:n];continue}"},
		{"count", "n+=99; b=b[:n]"},
		{"other header", "var p []byte;p=append(p,65);p=p[:n];println(len(p))"},
		{"indirect", "p:=&n;*p=99;b=b[:n]"},
		{"captured header", "f:=func(){b=b[:0]};f();b=b[:n]"},
		{"captured", "f:=func(){n+=99};f();b=b[:n]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(ok bool){var b []byte;b=append(b,65,66);n:=len(b);`+tc.body+`;println(len(b))}
func main(){run(false)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestBuilderGrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "strings"
func size(n int)int{println("count",n);return n}
func run(n int){
	defer func(){if recover()!=nil{println("caught")}}()
	var b strings.Builder
	b.Grow(0)
	b.Grow(8)
	b.WriteString("hi")
	s:=b.String()
	b.Grow(size(n))
	b.WriteRune('π')
	if s=="hi" && b.Len()==4 && b.String()=="hiπ" {println("ok")}
	b.Reset()
	for range 3 {b.Grow(32); b.WriteByte(65)}
	println(b.String())
}
func main(){run(0);run(-1);run(65536)}`)
	checkProfiles(t, dir, "count 0\nok\nAAA\ncount -1\ncaught\ncount 65536\nok\nAAA\n")
}

func TestSliceReservation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func size(n int)int{println("count",n);return n}
func run(n int){
	defer func(){if recover()!=nil{println("caught")}}()
	var b []int
	b=append(b,1,2)
	b=append(b,make([]int,size(n))...)[:len(b)]
	b=append(b,3)
	for _,x:=range b {println(x)}
}
func main(){
	var b []byte
	b=append(b,make([]byte,0)...)[:len(b)]
	println(b==nil)
	b=append(b,make([]byte,100)...)[:len(b)]
	println(b==nil,len(b))
	run(0);run(8192);run(-1);run(1<<62)
}`)
	checkProfiles(t, dir, "true\nfalse 0\ncount 0\n1\n2\n3\ncount 8192\n1\n2\n3\ncount -1\ncaught\ncount 4611686018427387904\ncaught\n")
}

// Restoring a saved length says nothing about an independent observation
// of capacity, even if both operations use the same header.
func TestSavedLengthCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(){
	var b []byte
	b=append(b,1)
	n:=len(b)
	b=append(b,2)
	b=b[:n]
	println(cap(b))
}
func main(){for range 2{run()}}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "slice capacity may change") {
		t.Fatalf("want capacity diagnostic: %v %s", err, out)
	}
}

// An incoming cursor can follow its backing array through growth.
// Writes to the cursor or a shorter header still kill the bound.
func TestGrowingCursor(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func fill(p []byte) int {
 if len(p)==0{return 0}
 p[0]=1
 return 1
}
func count(limit int) int {
 data:=make([]byte,2)
 used:=0
 for range limit {
  if used==len(data){data=append(data,make([]byte,len(data))...)}
  n:=fill(data[used:])
  used+=n
 }
 data=data[:used]
 sum:=0
 for _,v:=range data{sum+=int(v)}
 return sum
}
func main(){println(count(0),count(2),count(513))}`)
	checkProfiles(t, dir, "0 2 513\n")
}

func TestRejectGrowingCursor(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"shortened", "if flag{b=b[:0]};b=append(b,1)"},
		{"shortened after growth", "b=append(b,1);if flag{b=b[:0]}"},
		{"changed cursor", "b=append(b,1);if flag{n+=2}"},
		{"negative cursor", "if flag{n= -1};b=append(b,1)"},
		{"other source", "q:=make([]byte,0);b=append(q,1)"},
		{"loop", "for range 2{if flag{b=b[:0]};b=append(b,1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func run(flag bool){b:=make([]byte,4);n:=len(b);`+tc.body+`;b=b[:n];println(len(b))}
func main(){run(false)}`)
			rejectProfiles(t, dir)
		})
	}
}
