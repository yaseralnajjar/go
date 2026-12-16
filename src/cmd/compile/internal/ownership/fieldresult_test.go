// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const fieldLeaf = `package leaf
type Pair struct{ A,B int }
type Row struct{ N int; Values [2]Pair }
//go:noinline
func New(n int)*Row{p:=new(Row);p.N=n;p.Values[1].A=n;return p}
//go:noinline
func Tail(p *Row)*int{return &p.Values[1].A}
func First(p *Row)*int{return &p.N}
func PairAt(p *Row)*Pair{return &p.Values[1]}
func Element(p *[3]int)*int{return &p[2]}
func Add(a,b *int){*a+=*b}
`

const fieldMain = `package main
import "example.org/check/leaf"
//go:noinline
func local(p *leaf.Row)*int{return &p.Values[1].A}
func run(p *leaf.Row)int {
`

func TestFieldResult(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"immediate", "return *leaf.Tail(p)+2"},
		{"write", "*leaf.Tail(p)+=2;return p.Values[1].A"},
		{"nested", "leaf.PairAt(p).A++;return leaf.PairAt(p).A+1"},
		{"argument", "p.N=2;leaf.Add(leaf.Tail(p),&p.N);return *leaf.Tail(p)"},
		{"array slot", "var a [1]*int;a[0]=leaf.Tail(p);*a[0]+=2;return *a[0]"},
		{"struct slot", "type item struct{n *int};var x item;x.n=leaf.First(p);*x.n+=2;return *x.n"},
		{"defer then replace", "r:=leaf.New(40);defer leaf.Add(leaf.Tail(r),&p.N);r=leaf.New(2);return r.N+p.N"},
		{"conditional replacement", "r:=leaf.New(40);defer leaf.Add(leaf.Tail(r),&p.N);if p.N>1{r=leaf.New(2)};return r.N+p.N"},
		{"conditional defer and replacement", "r:=leaf.New(40);if p.N>1{defer leaf.Add(leaf.Tail(r),&p.N);r=leaf.New(2)};return r.N+p.N"},
		{"parameter", "q:=leaf.Tail(p);*q+=2;return *q"},
		{"private", "q:=local(p);*q+=2;return *q"},
		{"owner", "r:=leaf.New(40);q:=leaf.Tail(r);*q+=2;return *q"},
		{"zero offset", "r:=leaf.New(40);q:=leaf.First(r);*q+=2;return *q"},
		{"two calls", "q:=leaf.Tail(p);r:=leaf.First(p);*q+=2;*r++;return *q"},
		{"both directions", "r:=leaf.First(p);q:=leaf.Tail(p);*q++;*r+=2;return *r"},
		{"rebind", "q:=leaf.First(p);q=leaf.Tail(p);*q+=2;return *q"},
		{"selection", "var q *int;if p.N>0{q=leaf.Tail(p)}else{q=leaf.First(p)};p.Values[0].B++;*q+=2;return *q"},
		{"two sources", "r:=leaf.New(10);q:=leaf.First(p);if p.Values[0].A!=0{q=leaf.Tail(r)};*q+=2;return *q"},
		{"loop selection", "q:=leaf.First(p);for i:=range 4{if i%2==0{q=leaf.Tail(p)}else{q=leaf.First(p)};*q++};return *q"},
		{"select address", "q:=&p.N;if p.Values[0].A==0{q=leaf.Tail(p)};*q+=2;return *q"},
		{"sibling", "q:=leaf.Tail(p);p.Values[1].B=2;leaf.Add(q,&p.Values[1].B);return *q"},
		{"after", "q:=leaf.Tail(p);n:=*q;p.Values[1].A=2;return n+p.Values[1].A"},
		{"aggregate", "q:=leaf.PairAt(p);q.B=2;return q.A+q.B"},
		{"array", "a:=new([3]int);a[2]=40;q:=leaf.Element(a);*q+=2;return *q"},
		{"replacement", "r:=leaf.New(40);q:=leaf.Tail(r);n:=*q;r=leaf.New(2);return r.N+n"},
		{"loop", "for range 2{q:=leaf.Tail(p);*q++};return p.Values[1].A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldLeaf)
			write(t, d, "main.go", fieldMain+tc.body+`}
func main(){p:=leaf.New(40);println(run(p))}`)
			checkProfiles(t, d, "42\n")
		})
	}
}

func TestRejectFieldResult(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"same calls", "q:=leaf.Tail(p);r:=leaf.Tail(p);*q+=2;*r++;return *q"},
		{"aggregate alias", "q:=leaf.PairAt(p);r:=leaf.Tail(p);q.A++;*r++;return q.A"},
		{"overlap", "q:=leaf.Tail(p);p.Values[1].A++;return *q"},
		{"whole", "q:=leaf.Tail(p);*p=leaf.Row{};return *q"},
		{"call", "q:=leaf.Tail(p);leaf.Add(q,&p.Values[1].A);return *q"},
		{"old", "r:=leaf.New(40);q:=leaf.Tail(r);r=leaf.New(2);return *q+r.N"},
		{"replace", "r:=leaf.New(40);q:=leaf.Tail(r);q=new(int);return *q"},
		{"move source", "r:=leaf.New(40);q:=leaf.Tail(r);c:=make(chan *leaf.Row,1);c<-r;return *q"},
		{"move result", "q:=leaf.Tail(p);c:=make(chan *int,1);c<-q;return 0"},
		{"zero move", "q:=leaf.First(p);c:=make(chan *int,1);c<-q;return 0"},
		{"move call", "c:=make(chan *int,1);c<-leaf.Tail(p);return 0"},
		{"defer", "q:=leaf.Tail(p);defer leaf.Add(q,&p.N);return 0"},
		{"capture", "q:=leaf.Tail(p);f:=func(){*q++};f();return *q"},
		{"drop", "_=leaf.Tail(p);return 0"},
		{"unnamed owner", "q:=leaf.Tail(leaf.New(40));return *q"},
		{"unbounded", "q:=leaf.Tail(p);var a []*int;a=append(a,q);return 0"},
		{"direct overlap", "leaf.Add(leaf.Tail(p),&p.Values[1].A);return 0"},
		{"two direct", "leaf.Add(leaf.Tail(p),leaf.Tail(p));return 0"},
		{"mixed", "q:=leaf.Tail(p);*leaf.Tail(p)++;return *q"},
		{"conditional defer and transfer", "r,t:=leaf.New(40),leaf.New(2);if p.N>1{defer leaf.Add(leaf.Tail(r),&p.N);t=r};return t.N"},
		{"discarded", "leaf.Tail(p);return 0"},
		{"aggregate into owner", "var s *leaf.Pair;s=leaf.PairAt(p);return s.A"},
		{"returned into replacement", "x:=new(int);x=leaf.First(p);return *x"},
		{"tuple", "a,b:=leaf.First(p),new(int);return *a+*b"},
		{"convert", "f:=leaf.Tail;q:=f(p);return *q"},
		{"defer getter", "defer leaf.Tail(p);return 0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldLeaf)
			write(t, d, "main.go", fieldMain+tc.body+`}
func main(){p:=leaf.New(40);println(run(p))}`)
			rejectProfiles(t, d)
		})
	}
}

// A returned address is never a new allocation. Reject promotion through
// a wrapper as well as escape through a container or a call.
func TestFieldResultLifetime(t *testing.T) {
	for _, tc := range []struct{ name, decl, body string }{
		{"borrowed return", "func leak(p *leaf.Row)*int{q:=leaf.Tail(p);return q}", "q:=leak(p);println(*q)"},
		{"fresh return", "func leak(p *leaf.Row)*int{r:=leaf.New(40);return leaf.First(r)}", "q:=leak(p);println(*q)"},
		{"wrapper", "func leak(p *leaf.Row)*int{return leaf.Tail(p)}", "q:=leak(p);println(*q)"},
		{"parameter by value", "func leak(r leaf.Row)*int{return &r.N}", "q:=leak(*p);println(*q)"},
		{"conditional", "func leak(r *leaf.Row)*int{if r.N==40{return &r.N};return &r.Values[0].A}", "q:=leak(p);println(*q)"},
		{"dynamic", "func leak(r *leaf.Row,i int)*int{return &r.Values[i].A}", "q:=leak(p,1);println(*q)"},
		{"temporary", "func leak(r *leaf.Row)*int{q:=leaf.New(40);return &q.N}", "q:=leak(p);println(*q)"},
		{"write hidden in wrapper", "func update(r *leaf.Row,v *int){q:=leaf.Tail(r);*q+=*v}", "update(p,&p.Values[1].A)"},
		{"call after move", "", "c:=make(chan *leaf.Row,1);c<-p;println(*leaf.First(p))"},
		{"rebind conflict", "", "q:=leaf.First(p);q=leaf.Tail(p);p.Values[1].A++;println(*q)"},
		{"shared field then write", "", "r:=leaf.New(10);q:=leaf.First(p);if p.N==0{q=leaf.Tail(r)};*q+=2;println(*q)"},
		{"shared address then write", "", "q:=&p.N;if p.N==40{q=leaf.Tail(p)};*q+=2;println(*q)"},
		{"branch conflict", "", "q:=leaf.First(p);if p.N==40{q=leaf.Tail(p)};p.N++;println(*q)"},
		{"branch lifetime", "", "q:=leaf.First(p);if p.N==40{r:=leaf.New(1);q=leaf.Tail(r)};println(*q)"},
		{"branch moved", "", "q:=leaf.First(p);if p.N==40{q=leaf.Tail(p)};c:=make(chan *leaf.Row,1);c<-p;println(*q)"},
		{"branch escape", "", "q:=leaf.First(p);if p.N==40{q=leaf.Tail(p)};c:=make(chan *int,1);c<-q"},
		{"missing source", "", "var q *int;if p.N==40{q=leaf.Tail(p)};println(*q)"},
		{"retained in map", "", "m:=make(map[int]*int);m[0]=leaf.First(p)"},
		{"retained in array", "", "var a [1]*int;a[0]=leaf.Tail(p);p=leaf.New(41);println(*a[0]+p.N)"},
		{"retained in closure", "", "q:=leaf.First(p);go func(){*q++}()"},
		{"select", "", "c:=make(chan *int,1);select{case c<-leaf.First(p):default:}"},
		{"tuple store", "", "a,b:=new(int),new(int);a,b=leaf.First(p),a;println(*a+*b)"},
		{"indirect moved", "", "q:=leaf.First(p);r:=q;c:=make(chan *int,1);c<-r"},
		{"stored result", "type item struct{n *int}", "var x item;x.n=leaf.First(p);p=leaf.New(41);println(*x.n+p.N)"},
		{"record transfer", "type item struct{n *int}", "var x item;x.n=leaf.First(p);c:=make(chan *int,1);c<-x.n"},
		{"array transfer", "", "var a [1]*int;a[0]=leaf.First(p);c:=make(chan *int,1);c<-a[0]"},
		{"pinned move", "", "defer leaf.Add(leaf.Tail(p),&p.N);c:=make(chan *leaf.Row,1);c<-p"},
		{"stored getter", "", "f:=leaf.First;println(*f(p))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldLeaf)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
`+tc.decl+`
func main(){p:=leaf.New(40);`+tc.body+"}")
			rejectProfiles(t, d)
		})
	}
}

// Merely forming an address has no write effect. A write through that
// address, including through a callee, must reach an importing caller.
func TestFieldResultEffects(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"direct read", "return *Tail(p)+*v-38", false},
		{"local read", "q:=Tail(p);return *q+*v-38", false},
		{"aggregate read", "q:=PairAt(p);return q.A+*v-38", false},
		{"selected read", "q:=First(p);if *v>0{q=Tail(p)};return *q+*v-38", false},
		{"direct store", "*Tail(p)=2;return *v", true},
		{"assign op", "*Tail(p)+=2;return *v", true},
		{"local write", "q:=Tail(p);*q++;return *v", true},
		{"tuple", "*Tail(p),*v=1,2;return *v", true},
		{"aggregate write", "q:=PairAt(p);q.A++;return *v", true},
		{"selected write", "q:=First(p);if *v>0{q=Tail(p)};*q++;return *v", true},
		{"helper", "Add(Tail(p),v);return *v", true},
		{"defer", "defer Add(Tail(p),v);return *v", true},
		{"copied record", "type box struct{q *int};var b box;b.q=Tail(p);*b.q=42;return *v", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldLeaf+"\n//go:noinline\nfunc Act(p *Row,v *int)int{"+tc.body+"}")
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func main(){p:=leaf.New(40);println(leaf.Act(p,&p.Values[1].A))}`)
			if tc.reject {
				rejectProfiles(t, d)
			} else {
				checkProfiles(t, d, "42\n")
			}
		})
	}
}
