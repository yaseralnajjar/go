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
