// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

// Each borrow must retire with its source allocation. A release of
// the interior address, or a second release of the base address, would
// break the trace even if the program's output appeared correct.
func TestFieldResultRelease(t *testing.T) {
	const leaf = fieldLeaf + `
type Page [1024]Pair
//go:noinline
func PageOf(n int)*Page{
 p:=new(Page)
 p[0].A=n
 p[1023].B=n
 return p
}
//go:noinline
func Last(p *Page)*int{return &p[1023].B}
func PairAtEnd(p *Page)*Pair{return &p[1023]}
func Right(p *Pair)*int{return &p.B}
//go:noinline
func LastLocal(p *Page)*int{
 pair:=PairAtEnd(p)
 q:=Right(pair)
 return q
}
//go:noinline
func Start(p *Page)*int{return &p[0].A}
type Block[T any] [2048]T
func BlockOf(n int)*Block[int]{p:=new(Block[int]);p[2047]=n;return p}
func End[T any](p *Block[T])*T{return &p[2047]}
func Forward[T any](p *Block[T])*T{return End(p)}
`
	for _, tc := range []struct {
		name, src, want string
		count           int
	}{
		{"replace", `func main(){
 p:=leaf.PageOf(40)
 q:=leaf.Last(p)
 n:=*q
 p=leaf.PageOf(2)
 r:=leaf.Start(p)
 if n+*r==42{println("pass")}
}`, "1 2 -1 write -2", 2},
		{"named replacement", `func main(){
 p:=leaf.PageOf(40)
 pair:=leaf.PairAtEnd(p)
 q:=leaf.Right(pair)
 n:=*q
 p=leaf.PageOf(2)
 if n+p[0].A==42{println("pass")}
}`, "1 2 -1 write -2", 2},
		{"moved source", `func main(){
 p:=leaf.PageOf(40)
 owner:=p
 q:=leaf.Right(leaf.PairAtEnd(owner))
 p=leaf.PageOf(2)
 if *q+p[0].A==42{println("pass")}
}`, "1 2 write -1 -2", 2},
		{"local return panic", `func report(q *int){if *q==42{println("pass")}}
func main(){
 p:=leaf.PageOf(42)
 defer report(leaf.LastLocal(p))
 defer func(){recover()}()
 p=leaf.PageOf(1)
 p[0].A++
 panic(1)
}`, "1 2 write -1 -2", 2},
		{"named panic", `func work(){
 p:=leaf.PageOf(42)
 pair:=leaf.PairAtEnd(p)
 q:=leaf.Right(pair)
 if *q==42{panic(1)}
}
func main(){defer func(){if recover()!=nil{println("pass")}}();work()}`, "1 -1 write", 1},
		{"nested defer", `func report(q *int){if *q==42{println("pass")}}
func main(){
 p:=leaf.PageOf(42)
 defer report(leaf.Right(leaf.PairAtEnd(p)))
 p=leaf.PageOf(1)
 p[1023].B++
}`, "1 2 write -1 -2", 2},
		{"composed panic", `func tail(p *leaf.Page)*int{return &leaf.PairAtEnd(p).B}
func report(a *int){if *a==42{println("pass")}}
func main(){
 p:=leaf.PageOf(42)
 defer report(tail(p))
 defer func(){recover()}()
 p=leaf.PageOf(10)
 p[1023].B++
 panic(1)
}`, "1 2 write -1 -2", 2},
		{"forwarded", `func start(p *leaf.Page)*int{return leaf.Start(p)}
func last(p *leaf.Page)*int{return leaf.Last(p)}
func tail(p *leaf.Page)*int{return last(p)}
func report(a,b *int){if *a+*b==42{println("pass")}}
func main(){
 p:=leaf.PageOf(20)
 p[1023].B+=2
 defer report(start(p),tail(p))
 p=leaf.PageOf(0)
 p[1023].B++
}`, "1 2 write -1 -2", 2},
		{"generic", `func report(q *int){if *q==42{println("pass")}}
func main(){
 p:=leaf.BlockOf(42)
 defer report(leaf.Forward(p))
 p=leaf.BlockOf(2)
 p[2047]++
}`, "1 2 write -1 -2", 2},
		{"retained", `func report(q *int){if *q==42{println("pass")}}
func main(){
 p:=leaf.PageOf(42)
 defer report(leaf.Last(p))
 p=leaf.PageOf(2)
 p[1023].B++
}`, "1 2 write -1 -2", 2},
		{"retained in loop", `func report(q *int){if *q==42{println("pass")}}
func main(){
 p:=leaf.PageOf(42)
 defer report(leaf.Last(p))
 for i:=range 2{p=leaf.PageOf(i)}
 if p[1023].B!=1{println("bad")}
}`, "1 2 3 -2 write -1 -3", 3},
		{"array", `func main(){
 p:=leaf.PageOf(40)
 var a [1]*int
 a[0]=leaf.Last(p)
 *a[0]+=2
 if *a[0]==42{println("pass")}
}`, "1 write -1", 1},
		{"struct", `type item struct{n *int}
func main(){
 p:=leaf.PageOf(40)
 var x item
 x.n=leaf.Start(p)
 *x.n+=2
 if *x.n==42{println("pass")}
}`, "1 write -1", 1},
		{"recover", `func fail(){
 p:=leaf.PageOf(42)
 q:=leaf.Last(p)
 if *q==42{panic(1)}
}
func main(){defer func(){if recover()!=nil{println("pass")}}();fail()}`, "1 -1 write", 1},
		{"loop", `func main(){
 sum:=0
 for i:=range 4{
  p:=leaf.PageOf(20+i)
  q:=leaf.Last(p)
  *q++
  sum+=*q
  if i==0{continue}
  break
 }
 if sum==43{println("pass")}
}`, "1 -1 2 -2 write", 2},
		{"worker", `func wait(c chan int){
 p:=leaf.PageOf(40)
 q:=leaf.Last(p)
 c<-*q+2
 <-c
 c<-*q
}
func main(){c:=make(chan int);go wait(c);if <-c==42{println("pass")}}`, "A B 1 write -1 -B -A", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", leaf)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.src)
			compareOutputs(t, dir, "pass\n")
			const size = 1024 * 16
			sizes := []int{size, size, size}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check/leaf=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want, sizes[:tc.count]...)
			}
		})
	}
}

// Each Box field owns a separate block. After both borrows end,
// replacing Spare drops its previous block and transfers Current's
// obligation. Sum uses its own stack frame for both blocks.
func TestFieldResultBoxRelease(t *testing.T) {
	d := setup(t)
	write(t, d, "leaf/leaf.go", fieldBox)
	write(t, d, "main.go", fieldBoxMain+`
 leaf.Add(p,q)
 n:=*p
 c.Spare=c.Current
 if n==42 && c.Spare[2047]==n && leaf.Sum(score(39),score(3))==n {println("pass")}
}`)
	compareOutputs(t, d, "pass\n")
	const size = 2048 * 8
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check/leaf=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, d, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		app := filepath.Join(d, "app")
		// The first mapping is the guarded main stack. Only the two
		// fields participating in the move require heap storage.
		budgets, _ := readStackBudgets(t, app)
		stack := int(budgets[0][0])
		if stack < 2*size {
			t.Fatalf("stack of %d bytes cannot hold both local blocks", stack)
		}
		checkOwnershipMappingTrace(t, app, "1 2 3 -3 write -2 -1", 2*stack, size, size)
	}
}
