// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestReadTable(t *testing.T) {
	dir := setup(t)
	write(t, dir, "table/table.go", `package table
type Code uint8
type entry struct{ data [4]int; valid bool }
var lookup = [256]entry{0:{[4]int{7},true},255:{[4]int{3:11},true}}
var marks = [8]int{1,2,3,4,5,6,7,8}
func Read(code Code, j int) int {
	if !lookup[code].valid{return -1}
	return lookup[code].data[j&3]
}
func Sum() int {
	s:=0
	for i,x:=range marks {s+=x+marks[i]}
	return s
}
func Top(x uint64) int {return marks[x>>61]}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/table"
func worker(c chan int) {c<-table.Read(255,-1)+table.Read(0,4)+table.Sum()+table.Top(^uint64(0))}
func main() {
	c:=make(chan int)
	go worker(c)
	if <-c==98 && table.Read(1,0)==-1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestReadTableBits(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "math/bits"
func main() {
	for i:=range 256 {
		x:=uint8(i)
		if bits.Reverse8(bits.Reverse8(x))!=x || bits.OnesCount8(x)!=bits.OnesCount64(uint64(x)){return}
	}
	for i:=range 80 {
		y:=uint64(1)
		y<<=i
		if i>=64 {
			if y!=0 || (^uint64(0)>>i)!=0{return}
			continue
		}
		x:=uint64(1)<<i
		if x!=y || bits.TrailingZeros64(x)!=i{return}
		if i<32 && bits.TrailingZeros32(uint32(x))!=i{return}
		if i<16 && bits.TrailingZeros16(uint16(x))!=i{return}
	}
	if bits.TrailingZeros64(0)==64 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestReadTableReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"write", "func main(){tab[0]=3}"},
		{"increment", "func main(){tab[0]++}"},
		{"parallel", "func main(){tab[0],tab[1]=tab[1],tab[0]}"},
		{"address", "func main(){p:=&tab[0];println(*p)}"},
		{"borrow", "func set(a []int){a[0]=4};func main(){set(tab[:])}"},
		{"range", "func main(){for _,tab[0]=range tab{}}"},
		{"init", "func init(){tab[0]=1};func main(){println(tab[0])}"},
		{"worker", "func run(c chan int){tab[1]=1;c<-tab[1]};func main(){c:=make(chan int);go run(c);<-c}"},
		{"signed", "func read(i int64)int{return tab[i>>61]};func main(){println(read(-1))}"},
		{"wide", "func read(i uint64)int{return tab[i>>60]};func main(){println(read(^uint64(0)))}"},
		{"mask", "func read(i int)int{return tab[i&8]};func main(){println(read(8))}"},
		{"args", "func id(i int)int{return i};func main(){println(tab[id(8)])}"},
		{"outer", "var a [2][8]int;func read(i int)int{return a[i][i&7]};func main(){println(read(2))}"},
		{"string", "func read(i int)byte{return \"abc\"[i&3]};func main(){println(read(3))}"},
		{"converted", "func read(i int)int{return tab[int8(i)]};func main(){println(read(255))}"},
		{"negative", "func read(i int)int{return tab[i&-2]};func main(){println(read(-1))}"},
		{"byte", "func read(i uint8)int{return tab[i]};func main(){println(read(255))}"},
		{"reassigned", "func main(){for i:=range 4{i=-1;println(1<<i)}}"},
		{"shift_assign", "func main(){for i:=range 4{i=-1;x:=1;x>>=i;println(x)}}"},
		{"empty", "var empty [0]int;func read(i uint)int{return empty[i>>64]};func main(){println(read(0))}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nvar tab=[8]int{7:11}\n"+tc.code)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
					t.Fatalf("checked build %v: %v\n%s", flags, err, out)
				}
			}
		})
	}
}

// The ordinary slice header, including its capacity and nil bit, must
// survive the call. The package storage is also shared with a worker.
func TestScalarTableArgument(t *testing.T) {
	dir := setup(t)
	write(t, dir, "reader/reader.go", `package reader
func Sum(a []int)int{
    v:=0
    for _,x:=range a{v+=x}
    return v
}
func Both(a,b []int)int{return Sum(a)+Sum(b)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/reader"
var table=[...]int{1,2,3,4,5}
var empty [0]int
func info(a []int)int{
    if a==nil{return -1}
    return 100*len(a)+10*cap(a)+reader.Sum(a)
}
func worker(c chan int){c<-reader.Both(table[:3],table[1:])}
func main(){
    c:=make(chan int)
    go worker(c)
    a:=info(table[1:3:4])
    b:=info(table[5:])
    if <-c==20 && a==235 && b==0 && info(empty[:])==0 && table[0]==1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A generic call also takes the address of a static array: the
// compiler's type dictionary. Only the user array is a table borrow.
func TestScalarTableDictionary(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
var table=[...]uintptr{1,2,3}
func add[T ~uintptr](p *T,n T){*p+=n}
func sum(a []uintptr)uintptr{
    var total uintptr
    for _,n:=range a{add(&total,n)}
    return total
}
func Total()uintptr{return sum(table[:])}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Total()==6{println("ok")}}
`)
	checkProfiles(t, dir, "ok\n")
}

// A local endpoint can supply the same bound as a literal when all
// reaching definitions agree. The table must still be read-only.
func TestScalarTableEndpoints(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
var table=[...]int{1,2}
func read(a []int){println(len(a),cap(a))}
func main(){
	read(table[:])
	i:=1
	read(table[:i])
	j:=2
	read(table[i:j:j])
	read(table[j:])
}`)
	checkProfiles(t, dir, "2 2\n1 2\n1 1\n0 0\n")
}

func TestScalarTableReject(t *testing.T) {
	for _, tc := range []struct{ name, code string }{
		{"store", "table[0]=4"},
		{"increment", "table[0]++"},
		{"assign", "table[0],table[1]=1,2"},
		{"range", "for _,table[1]=range table{}"},
		{"pointer", "p:=&table[1];*p=3"},
		{"alias", "p:=table[:];println(len(p))"},
		{"writer", "write(table[:])"},
		{"indirect", "forward(table[:])"},
		{"import", "reader.Write(table[:])"},
		{"second", "reader.Pair(table[:],table[1:2:2])"},
		{"clear", "clear(table[:])"},
		{"copy", "copy(table[:],table[1:])"},
		{"defer", "defer read(table[:])"},
		{"async", "go read(table[:])"},
		{"result", "p:=view(table[:]);println(len(p))"},
		{"changed bound", "i:=1;i=3;read(table[:i])"},
		{"negative bound", "i:=-1;read(table[:i])"},
		{"past end", "i:=3;read(table[:i])"},
		{"inverted bounds", "i:=2;j:=1;read(table[i:j])"},
		{"invalid maximum", "i:=1;j:=3;read(table[:i:j])"},
		{"writer with bound", "i:=1;write(table[:i])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "reader/reader.go", `package reader
func Write(a []int){if len(a)>0{a[0]=1}}
func Pair(a,b []int){if len(a)!=0{Write(b)}}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/reader"
var table=[...]int{1,2}
func read(a []int){println(len(a))}
func write(a []int){if len(a)>0{a[0]=0}}
func forward(a []int){write(a)}
func view(a []int)[]int{return a}
func use(a []int){reader.Write(a)}
func main(){read(table[:]);`+tc.code+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// The importer knows the type of each table but cannot assume its
// length. All three packages must agree that the backing data is static.
func TestSharedScalarSlice(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data/data.go", `package data
var Codes=[]int{1,2:5,9}
var Label=[]byte("A\x00\xff")
var Empty=[]byte{}
var Missing []byte
var prefix=[]byte("AB")
func Prefix() int { return int(prefix[1]) }
`)
	write(t, dir, "reader/reader.go", `package reader
func Sum(s []int)int{n:=0;for _,v:=range s{n+=v};return n}
func Size(p []byte)int{if p==nil{return -1};return len(p)+cap(p)}
`)
	write(t, dir, "main.go", `package main
import ("example.org/check/data"; "example.org/check/reader")
func worker(c chan int){c<-reader.Sum(data.Codes)+data.Prefix()}
func main(){
 c:=make(chan int)
 go worker(c)
 n:=0
 for i,b:=range data.Label{n+=int(b)+int(data.Label[i])}
 if <-c==81 && n==640 && reader.Size(data.Label)==6 && reader.Size(data.Empty)==0 && reader.Size(data.Missing)==-1 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
	checkNoAllocations(t, dir, []byte("ok\n"))
}

func TestSharedScalarSliceReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"write", "data.Table[0]=3"},
		{"implicit write", "data.Table[0]++"},
		{"replace", "data.Table=nil"},
		{"clear", "clear(data.Table)"},
		{"copy", "copy(data.Table,[]byte{4})"},
		{"view", "p:=data.Table[:];p[0]=5"},
		{"pointer", "p:=&data.Table[0];*p=6"},
		{"header", "p:=&data.Table;*p=nil"},
		{"callee", "mutate(data.Table)"},
		{"indirect callee", "relay(data.Table)"},
		{"unchecked index", "println(data.Table[3])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "data/data.go", `package data
var Table=[]byte("ab")
`)
			write(t, dir, "main.go", `package main
import "example.org/check/data"
func mutate(s []byte){if len(s)>0{s[0]=9}}
func relay(s []byte){mutate(s)}
func main(){`+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}
