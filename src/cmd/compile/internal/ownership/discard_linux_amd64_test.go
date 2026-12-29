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
	// A factory with an argument keeps a real allocation even when
	// each read has a constant offset. Check releases in both profiles.
	const recordData = `package leaf
type Item struct{Data []byte; Extra []uint16}
func New(i int)*Item{return &Item{Data:make([]byte,3,8213)}}
func More(i int)*Item{return &Item{Extra:make([]uint16,2,4097)}}`
	overlay := ledgerOverlay(t)
	for _, tc := range []struct {
		name, leaf, body string
		want             []generation
		values           []uint64
		peak             uint64
	}{
		{"generic temporary", genericFactoryLibrary, `func main(){
 a,b:=leaf.Cell(21),leaf.Cell(20)
 b=leaf.Cell(*a)
 _=leaf.Cell(7)
 if leaf.Sum(a,b)==42{println("pass")}
}`, []generation{{2, 8}, {4, 8}, {3, 8}, {1, 8}}, []uint64{20, 7, 21, 21}, 3},
		{"initializer panic", newLibrary, `func run()(n int){
 a,b:=leaf.Cell(20),leaf.Cell(22)
 defer func(){if recover()!=nil&&*a==21&&*b==22{n=7}}()
 a,b=new(leaf.Next(a)),new(leaf.Add(b,true))
 return *a+*b
}
func main(){if run()==7{println("pass")}}`, []generation{{2, 8}, {1, 8}}, []uint64{22, 21}, 2},
		{"initialized replacement", newLibrary, `func run(bad bool)(n int){
 p:=leaf.Cell(41)
 defer func(){if recover()!=nil&&*p==41{n=7}}()
 p=new(leaf.Add(p,bad))
 return *p
}
func main(){if run(true)==7&&run(false)==42{println("pass")}}`, []generation{{1, 8}, {2, 8}, {3, 8}}, []uint64{41, 41, 42}, 2},
		{"shared failure", sharedFailureLibrary, sharedFailure, []generation{{1, 8}, {2, 8}}, []uint64{21, 21}, 1},
		{"record iterations", recordData, `func main(){
            for i:=range 3 {
                x:=leaf.New(i)
                x.Data[0]=byte(i+1)
                if i==0{continue}
                leaf.More(17)
                if i==1{break}
            }
            _=leaf.New(42)
            println("pass")
        }`, []generation{{1, 8213}, {3, 8194}, {2, 8213}, {4, 8213}}, []uint64{1, 0, 2, 0}, 2},
		{"record projection", recordData, `func main(){
            if leaf.New(42).Data[1]!=0{return}
            if cap(leaf.More(17).Extra)==4097{println("pass")}
        }`, []generation{{1, 8213}, {2, 8194}}, []uint64{0, 0}, 1},
		{"partial record", exportingFactory, `type Node struct{a *int; child *Node}
        func run()(n int){
            defer func(){if recover()!=nil{n+=10}}()
            for i:=range 3{
                x:=&Node{a:leaf.Cell(i+1),child:&Node{a:leaf.Cell(2-i)}}
                n+=*x.a+*x.child.a
            }
            return
        }
        func main(){if run()==20{println("pass")}}`,
			[]generation{{2, 8}, {1, 8}, {4, 8}, {3, 8}, {6, 8}, {5, 8}}, []uint64{3, 2, 2, 3, 0, 4}, 2},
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
		{"short circuit", exportingFactory, `func yes(p *int)bool{return *p==2}
        func run(k int)(n int){
            defer func(){if recover()!=nil{n+=10}}()
            if k==0 || yes(leaf.Cell(k)) && yes(leaf.Cell(1-k)){n=1}
            return
        }
        func main(){if run(0)==1&&run(2)==0&&run(1)==10{println("pass")}}`,
			[]generation{{1, 8}, {2, 8}, {3, 8}}, []uint64{3, 2, 0}, 1},
		{"parallel rollback", exportingFactory, `func read(p *int)int{return *p}
        func run(k int)(a,b int){
            a,b=5,6
            defer func(){if recover()!=nil{a+=10}}()
            a,b=read(leaf.Cell(k)),read(leaf.Cell(2-k))
            return
        }
        func main(){
            a,b:=run(0);if a!=15||b!=6{return}
            a,b=run(2);if a!=15||b!=6{return}
            a,b=run(1);if a==2&&b==2{println("pass")}
        }`, []generation{{1, 8}, {2, 8}, {3, 8}, {4, 8}, {5, 8}}, []uint64{0, 3, 0, 2, 2}, 1},
		{"sibling scopes", exportingFactory, `func read(p *int)int{return *p}
        func join(a,b int)int{return a*10+b}
        func run(k int)(n int){
            defer func(){if recover()!=nil{n+=10}}()
            n=join(read(leaf.Cell(k)),read(leaf.Cell(2-k)))
            return
        }
        func main(){if run(0)==10 && run(2)==10 && run(1)==22{println("pass")}}`,
			[]generation{{1, 8}, {2, 8}, {3, 8}, {4, 8}, {5, 8}}, []uint64{0, 3, 0, 2, 2}, 1},
		{"outer scope", exportingFactory, `func use(a *int,n int,b *int)int{return *a*100+n*10+*b}
        func read(p *int)int{return *p}
        func run(k int)(n int){
            defer func(){if recover()!=nil{n+=10}}()
            n=use(leaf.Cell(1),read(leaf.Cell(k)),leaf.Cell(3))
            return
        }
        func main(){if run(0)==10 && run(2)==234{println("pass")}}`,
			[]generation{{2, 8}, {1, 8}, {4, 8}, {5, 8}, {3, 8}}, []uint64{0, 2, 3, 4, 2}, 2},
		{"scalar rollback", exportingFactory, `func use(a *int,n int,b *int)int{return *a*100+n*10+*b}
        func check(n int)int{if n==0{panic(1)};return n}
        func run(k int)(n int){
            defer func(){if recover()!=nil{n+=10}}()
            n=use(leaf.Cell(1),check(k),leaf.Cell(3))
            return
        }
        func main(){if run(0)==10 && run(3)==234{println("pass")}}`,
			[]generation{{1, 8}, {3, 8}, {2, 8}}, []uint64{2, 4, 2}, 2},
		{"early scalar rollback", exportingFactory, `func use(a int,b *int)int{return a*10+*b}
        func check(n int)int{if n==0{panic(1)};return n}
        func run(k int)(n int){
            defer func(){if recover()!=nil{n+=10}}()
            n=use(check(k),leaf.Cell(3))
            return
        }
        func main(){if run(0)==10 && run(2)==24{println("pass")}}`,
			[]generation{{1, 8}}, []uint64{4}, 1},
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
		{"string comparisons", `package leaf
		func Text(v byte)string{a:=make([]byte,8193);a[0]=v;return string(a)}`, `func main(){
			a,b:=leaf.Text(4)<leaf.Text(5),leaf.Text(6)!=""
			if a&&b||leaf.Text(7)==""{println("pass")}
		}`, []generation{{2, 8193}, {1, 8193}, {3, 8193}}, []uint64{5, 4, 6}, 2},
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
