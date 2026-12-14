// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"internal/testenv"
	"path/filepath"
	"slices"
	"testing"
)

// Releasing at function exit instead would preserve some short examples'
// output but overlap successive temporaries and grow memory in loops.
func TestDiscardedLifetimes(t *testing.T) {
	const frameData = `package leaf
//go:noinline
func Data()[]int{return make([]int,512,512)}`
	overlay := ledgerOverlay(t)
	for _, tc := range []struct {
		name, leaf, body string
		want             []generation
		values           []uint64
		peak             uint64
	}{
		{"propagate", frameData, `func read(k int)int{
			a:=leaf.Data()
			a[0]=11
			n:=leaf.Data()[k]
			return n+a[0]
		}
		func run(k int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			n=read(k)
			return
		}
		func main(){if run(512)==10 && run(511)==11 && run(-1)==10{println("pass")}}`,
			[]generation{{2, 4096}, {1, 4096}, {4, 4096}, {3, 4096}, {6, 4096}, {5, 4096}}, []uint64{0, 11, 0, 11, 0, 11}, 2},
		{"loop", frameData, `func run(k int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			for i:=range 3{
				a:=leaf.Data()
				a[0]=i+1
				a[k+i]=31
				n++
			}
			return
		}
		func main(){if run(511)==11 && run(1)==3 && run(-1)==10{println("pass")}}`,
			[]generation{{1, 4096}, {2, 4096}, {3, 4096}, {4, 4096}, {5, 4096}, {6, 4096}}, []uint64{1, 2, 1, 2, 3, 1}, 1},
		{"bounds", frameData, `func run(k int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			n=leaf.Data()[k]
			return
		}
		func main(){if run(512)==10 && run(511)==0 && run(-1)==10{println("pass")}}`,
			[]generation{{1, 4096}, {2, 4096}, {3, 4096}}, []uint64{0, 0, 0}, 1},
		{"dereference", exportingFactory, `func run(k int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			n=*leaf.Cell(k)
			return
		}
		func main(){if run(0)==10 && run(41)==42{println("pass")}}`,
			[]generation{{1, 8}, {2, 8}}, []uint64{0, 42}, 1},
		{"argument rollback", exportingFactory, `func sum(a,b *int)int{return *a+*b}
		func run(left,right int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			n=sum(leaf.Cell(left),leaf.Cell(right))
			return
		}
		func main(){
			if run(0,2)==10 && run(4,0)==10 && run(6,8)==16{println("pass")}
		}`, []generation{{1, 8}, {3, 8}, {2, 8}, {5, 8}, {4, 8}}, []uint64{0, 0, 5, 9, 7}, 2},
		{"callee rollback", exportingFactory, `func use(a,b *int)int{
			if *a==2 {panic(1)}
			return *a+*b
		}
		func run(left int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			v:=use(leaf.Cell(left),leaf.Cell(5))
			n=v
			return
		}
		func main(){if run(1)==10 && run(6)==13{println("pass")}}`,
			[]generation{{2, 8}, {1, 8}, {4, 8}, {3, 8}}, []uint64{6, 2, 6, 7}, 2},
		{"recovery", exportingFactory, `func run(stop int)(n int){
			defer func(){if recover()!=nil{n+=10}}()
			leaf.Cell(4)
			n++
			_=leaf.Cell(stop)
			n++
			return
		}
		func main(){if run(0)==11 && run(6)==2 {println("pass")}}`,
			[]generation{{1, 8}, {2, 8}, {3, 8}, {4, 8}}, []uint64{5, 0, 5, 7}, 1},
		{"borrow survives discard", `package leaf
		func New(n int)*int{p:=new(int);*p=n;return p}
		func Next(p *int)*int{*p++;return p}`, `func main(){
			p:=leaf.New(40)
			leaf.Next(p)
			leaf.New(5)
			_=leaf.Next(p)
			_=leaf.New(6)
			if *p==42{println("pass")}
		}`, []generation{{2, 8}, {3, 8}, {1, 8}}, []uint64{5, 6, 42}, 2},
		{"strings", `package leaf
		func Text()string{a:=make([]byte,8193);a[0]=7;return string(a)}`, `func main(){
			for i:=range 2{if i==0{leaf.Text()}else{_=leaf.Text()}}
			println("pass")
		}`, []generation{{1, 8193}, {2, 8193}}, []uint64{7, 7}, 1},
		{"slices", `package leaf
//go:noinline
func Data()[]int{return make([]int,512)}
		func Clone(a []int)[]int{return append([]int{},a...)}`, `func main(){
			a:=[]int{31,32}
			for range 2{leaf.Data();_=leaf.Clone(a)}
			if a[0]==31{println("pass")}
		}`, []generation{{1, 4096}, {2, 16}, {3, 4096}, {4, 16}}, []uint64{0, 31, 0, 31}, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", tc.leaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			for _, flags := range [][]string{{"-ownership", overlay}, {"-ownership", overlay, "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if err != nil {
					t.Fatalf("run: %v %q", err, out)
				}
				var got []generation
				var values []uint64
				stats, err := readLedger(bytes.NewReader(out), "pass\n", func(g generation, v uint64) { got = append(got, g); values = append(values, v) })
				if err != nil || stats.resizes != 0 || stats.peakObjects != tc.peak || !slices.Equal(got, tc.want) || !slices.Equal(values, tc.values) {
					t.Fatalf("drops %v values %v stats %+v: %v", got, values, stats, err)
				}
			}
		})
	}
}
