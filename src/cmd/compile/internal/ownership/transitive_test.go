// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// Only bridge imports leaf. A copied generic body must still prove the
// identity and borrow effects of each direct dependency it references.
func TestImportedShapeContracts(t *testing.T) {
	const leaf = `package leaf
type Pair struct{Left,Right int}
type Num int
func(n Num) Next()int{return int(n)+1}
func Make(x int)*int{return new(x)}
func Update(p,q *int){*p+=*q}
func Right(p *Pair)*int{return &p.Right}
func Sum(p,q *int)int{return *p+*q}
`
	const bridge = `package bridge
import "example.org/check/leaf"
type Row = leaf.Pair
func Make[T ~int](x T)*int{return leaf.Make(leaf.Num(x).Next())}
func Sum[T ~int](x T,p,q *int)int{return int(x)+leaf.Sum(p,q)}
func Update[T ~int](x T,p,q *int){leaf.Update(p,q)}
func Inner[T ~int](x T,p *Row)int{q:=leaf.Right(p);*q+=int(x);return *q}
func Project[T any](p *Row)*int{return leaf.Right(p)}
func Run[T ~int](x T,p *Row)int{return Inner(x,p)}
`
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"methods and owners", "p:=bridge.Make(40);println(*p+1)", false},
		{"shared read", "p:=new(20);println(bridge.Sum(2,p,p))", false},
		{"disjoint writes", "p:=new(40);q:=new(2);bridge.Update(0,p,q);println(*p)", false},
		{"write alias", "p:=new(21);bridge.Update(0,p,p);println(*p)", true},
		{"disjoint projection", "p:=new(bridge.Row);p.Right=40;q:=bridge.Project[int](p);p.Left=2;println(*q+p.Left)", false},
		{"active projection", "p:=new(bridge.Row);q:=bridge.Project[int](p);p.Right++;println(*q)", true},
		{"replace source", "p:=new(bridge.Row);q:=bridge.Project[int](p);p=new(bridge.Row);println(*q)", true},
		{"nested field", "p:=new(bridge.Row);p.Right=40;println(bridge.Run(2,p))", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/l.go", leaf)
			write(t, dir, "bridge/b.go", bridge)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/bridge\"\nfunc main(){"+tc.body+"}")
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "42\n")
			}
		})
	}
}

// The dependencies export only the original function and receiver
// declarations. Every instantiating package must infer the same checked
// tuple, including the distinction between nil and empty error text.
func TestGenericErrorContracts(t *testing.T) {
	const leaf = `package leaf
import "errors"
//go:noinline
func Read(x int)(int,error){
 if x<0{return 1,errors.New("")}
 if x==0{return 2,errors.New("zero")}
 return x,nil
}
`
	const bridge = `package bridge
import "example.org/check/leaf"
//go:noinline
func Read[T ~int](x T)(int,error){return leaf.Read(int(x))}
func Echo[T ~int](x T)(value T, err error){value=x;return}
func Forward[T ~int](x T)(int,error){return Read(x)}
func Local(x int)(int,error){return Forward(x)}
`
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"named shape", "x,e:=bridge.Echo(N(42));if e==nil{println(x)}", false},
		{"coalesced", `
			a,e:=bridge.Local(-1)
			if e==nil||e.Error()!=""{return}
			b,f:=bridge.Forward(0)
			if f==nil||f.Error()!="zero"{return}
			c,g:=bridge.Read(N(39))
			if g==nil{println(a+b+c)}`, false},
		{"discard", "bridge.Forward(0);_,_=bridge.Read(N(-1));println(42)", false},
		{"stale", "_,e:=bridge.Read(-1);if e!=nil{e=nil;println(e.Error())}", true},
		{"unguarded", "_,e:=bridge.Read(0);println(e.Error())", true},
		{"address", "_,e:=bridge.Read(1);_= &e", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/l.go", leaf)
			write(t, dir, "bridge/b.go", bridge)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/bridge\"\ntype N int\nfunc main(){"+tc.body+"}")
			if tc.reject {
				rejectProfiles(t, dir)
			} else {
				checkProfiles(t, dir, "42\n")
			}
		})
	}
}

func TestReturnedReceiver(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/l.go", `package leaf
type N int
func(n *N)Add(x *int){*n+=N(*x)}
func(n N)Next()N{return n+1}
func(n N)Read()(int,error){return int(n),nil}
func(n N)Dangerous()any{return new(int)}
`)
	write(t, dir, "middle/m.go", `package middle
import item "example.org/check/leaf"
type Alias=item.N
`)
	write(t, dir, "bridge/b.go", `package bridge
import "example.org/check/middle"
func Get()middle.Alias{return 39}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){
 n:=bridge.Get().Next()
 x:=2
 n.Add(&x)
 v,err:=n.Read()
 if err==nil{println(v)}
}`)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){_=bridge.Get().Dangerous()}`)
	rejectProfiles(t, dir)
}

// Only the body of a transitive dependency changes. Its signature,
// callers, and import roots are identical across all three builds.
func TestTransitiveEffectsRebuild(t *testing.T) {
	dir := setup(t)
	write(t, dir, "bridge/b.go", `package bridge
import "example.org/check/leaf"
func Sum[T ~int](p,q *int, n T)int{return leaf.Sum(p,q)+int(n)}`)
	write(t, dir, "main.go", `package main
import "example.org/check/bridge"
func main(){p:=new(20);println(bridge.Sum(p,p,2))}`)
	const read = `package leaf
//go:noinline
func Sum(p,q *int)int{return *p+*q}`
	write(t, dir, "leaf/l.go", read)
	checkProfiles(t, dir, "42\n")
	write(t, dir, "leaf/l.go", `package leaf
//go:noinline
func Sum(p,q *int)int{*p++;return *p+*q}`)
	rejectProfiles(t, dir)
	write(t, dir, "leaf/l.go", read)
	checkProfiles(t, dir, "42\n")
}
