// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const privateColumns = `package main
func column(p *[3]int, i int)int{
    return p[i]
}
func at(i int)int{
    if i<0 || i>=3{return -1}
    x:=[3]int{1,3,4}
    return column(&x,i)+column(&x,0)
}
func main(){ if at(-1)==-1&&at(1)==4&&at(2)==5&&at(3)==-1{println("ok")} }
`

const packedWidth = `package main
var tags=[4]byte{2,3,0xf0,0xf1}
func read(s string, key byte)byte{
    n:=len(s)
    tag:=tags[key&3]
    if tag>=0xf0{return 0}
    size:=int(tag&7)
    if n<size{return 0}
    a:=s[1]
    if size<=2{return a}
    return s[2]
}
func main(){
    if read("ab",0)=='b'&&read("abc",1)=='c'&&read("ab",1)==0&&read("",2)==0&&read("",3)==0{println("ok")}
}
`

const wideIndex = `package main
var table=[3]byte{1,2,3}
func get(i int32)byte {
    if i<0{return 0}
    if int(i)<len(table){return table[i]}
    return 0
}
func main(){if get(-1)==0&&get(1)==2&&get(2)==3&&get(1<<30)==0{println("ok")}}
`

func TestPrivateIndex(t *testing.T) {
	for _, source := range []string{privateColumns, packedWidth, wideIndex} {
		dir := setup(t)
		write(t, dir, "main.go", source)
		checkProfiles(t, dir, "ok\n")
	}
}

func TestPrivateIndexReject(t *testing.T) {
	for _, tc := range []struct{ name, src, from, to string }{
		{"unguarded", privateColumns, "i<0 || ", ""},
		{"upper boundary", privateColumns, "i>=3", "i>3"},
		{"bad second caller", privateColumns, "column(&x,0)", "column(&x,3)"},
		{"reassigned index", privateColumns, "return p[i]", "i++;return p[i]"},
		{"indirect", privateColumns, "return column", "f:=column;fp:=&f;return (*fp)"},
		{"different guard", privateColumns, "if i<0", "j:=i+1;if j<0"},
		{"mutable copy", privateColumns, "x:=[3]int", "i++;x:=[3]int"},
		{"zero width", packedWidth, "2,3,0xf0", "0,3,0xf0"},
		{"sparse", packedWidth, "2,3,0xf0,0xf1", "2,3,3:0xf1"},
		{"tag boundary", packedWidth, "tag>=0xf0", "tag>0xf0"},
		{"mask", packedWidth, "tag&7", "tag&1"},
		{"changed tag", packedWidth, "size:=", "tag=0;size:="},
		{"changed length", packedWidth, "if n<size", "n++;if n<size"},
		{"changed width", packedWidth, "a:=s[1]", "size++;a:=s[1]"},
		{"changed header", packedWidth, "a:=s[1]", "s=\"\";a:=s[1]"},
		{"guard on sibling", packedWidth, "if n<size{return 0}", "if key==0{if n<size{return 0}}"},
		{"narrowing", wideIndex, "int(i)", "int(int8(i))"},
		{"missing lower", wideIndex, "if i<0{return 0}", ""},
		{"one past", wideIndex, "int(i)<", "int(i)<="},
		{"changed argument", wideIndex, "return table[i]", "i=9;return table[i]"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := strings.Replace(tc.src, tc.from, tc.to, 1)
			if source == tc.src {
				t.Fatal("unchanged source")
			}
			write(t, dir, "main.go", source)
			rejectTable(t, dir)
		})
	}
}

const rowArguments = `package main
type row struct{name string;value int}
var levels=[]row{{"zero",0},{"one",1},{"two",2},{"three",3}}
func value(i uint)int{return levels[i].value}
func count(n int)int{
 total:=0
 switch {
 case n>0:
  for n>3 {total+=value(3);n-=3}
  total+=value(uint(n))
 }
 return total
}
func main(){println(count(-1),count(0),count(2),count(99),count(10000))}
`

func TestRowArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", rowArguments)
	checkProfiles(t, dir, "0 0 2 99 10000\n")
}

func TestRowArgumentsReject(t *testing.T) {
	for _, tc := range []struct{ name, from, to string }{
		{"large", "n>3", "n>4"},
		{"wrap", "n-=3", "n-=5"},
		{"negative", "n>0", "n>-2"},
		{"escape", "for n>3 {", "for n>3 {if n==4{break};"},
		{"second caller", "func main(){", "func main(){println(value(4));"},
		{"mutated", "return levels[i].value", "i++;return levels[i].value"},
		{"unstable", "uint(n)", "uint(n+1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "main.go", strings.Replace(rowArguments, tc.from, tc.to, 1))
			rejectProfilesWith(t, d, "ownership:")
		})
	}
}
