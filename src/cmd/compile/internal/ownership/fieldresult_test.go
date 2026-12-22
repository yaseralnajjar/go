// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const fieldLeaf = `package leaf
type Pair struct{ A,B int }
type Row struct{ N int; Values [2]Pair }
//go:noinline
func New(n int)*Row{p:=new(Row);p.N=n;p.Values[1].A=n;return p}
//go:noinline
func Tail(p *Row)*int{return &p.Values[1].A}
func First(p *Row)*int{return &p.N}
func PairAt(p *Row)*Pair{return &p.Values[1]}
func Values(p *Row)*[2]Pair{return &p.Values}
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
		{"stored getter", "f:=leaf.First;return *f(p)+2"},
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

func TestFieldResultConflict(t *testing.T) {
	for _, tc := range []struct{ name, source, access string }{
		{"direct", "&p.Values[1].A", "p.Values[1].A++"},
		{"call", "leaf.Tail(p)", "p.Values[1].A++"},
		{"composed", "pick(p)", "p.Values[1].A++"},
		{"replace", "pick(p)", "p=leaf.New(2)"},
		{"conditional", "pick(p)", "if p.N>1 { p.Values[1].A++ }"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldLeaf)
			write(t, d, "main.go", `package main
import "example.org/check/leaf"
func pick(p *leaf.Row)*int { return &leaf.PairAt(p).A }
func main() {
 p:=leaf.New(40)
 q:=`+tc.source+`
 `+tc.access+`
 println(*q,p.N)
}`)
			if out, err := build(t, d); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, d, flags...)
				if err == nil || strings.Count(out, "ownership:") != 1 ||
					!strings.Contains(out, "main.go:7:") || !strings.Contains(out, "access to p conflicts with live borrow q declared at ") ||
					!strings.Contains(out, "main.go:6:") || strings.Contains(out, "internal compiler error") || strings.Contains(out, "panic:") {
					t.Fatalf("%v: expected one conflict on line 7 referring to line 6: %v %s", flags, err, out)
				}
			}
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
		{"convert", "f:=leaf.Tail;fp:=&f;q:=(*fp)(p);return *q"},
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
		{"composed replacement", "func pick(p *leaf.Row)*int{return &leaf.PairAt(p).B}", "q:=pick(p);p=leaf.New(0);println(*q+p.N)"},
		{"composed dynamic", "func pick(p *leaf.Row)*int{return &leaf.Values(p)[p.N].B}", "println(*pick(p))"},
		{"composed temporary", "func pick(p *leaf.Row)*int{return &leaf.PairAt(leaf.New(42)).A}", "println(*pick(p))"},
		{"composed escape", "func pick(p *leaf.Row)*int{return &leaf.PairAt(p).B}", "q:=pick(p);c:=make(chan *int,1);c<-q"},
		{"composed side effect", "func part(p *leaf.Row)*leaf.Pair{p.N++;return &p.Values[1]};func pick(p *leaf.Row)*int{return &part(p).A}", "println(*pick(p))"},
		{"mutating return", "func leak(p *leaf.Row)*int{q:=leaf.Tail(p);p.N++;return q}", "q:=leak(p);println(*q)"},
		{"rebound return", "func leak(p *leaf.Row)*int{q:=leaf.Tail(p);q=leaf.First(p);return q}", "q:=leak(p);println(*q)"},
		{"local cycle", "func a(p *leaf.Row)*int{q:=b(p);return q};func b(p *leaf.Row)*int{q:=a(p);return q}", "println(*a(p))"},
		{"fresh return", "func leak(p *leaf.Row)*int{r:=leaf.New(40);return leaf.First(r)}", "q:=leak(p);println(*q)"},
		{"wrapper escape", "func leak(p *leaf.Row)*int{return leaf.Tail(p)}", "q:=leak(p);c:=make(chan *int,1);c<-q"},
		{"wrapper owner replaced", "func leak(p *leaf.Row)*int{return leaf.Tail(p)}", "q:=leak(p);p=leaf.New(0);println(*q+p.N)"},
		{"wrapper zero offset", "func leak(p *leaf.Row)*int{return leaf.First(p)}", "c:=make(chan *int,1);c<-leak(p)"},
		{"wrapper moved root", "func leak(p *leaf.Row)*int{return leaf.Tail(p)}", "q:=leak(p);c:=make(chan *leaf.Row,1);c<-p;println(*q)"},
		{"wrapper cycle", "func a(p *leaf.Row)*int{return b(p)};func b(p *leaf.Row)*int{return a(p)}", "println(*a(p))"},
		{"wrapper self", "func a(p *leaf.Row)*int{return a(p)}", "println(*a(p))"},
		{"wrapper temporary", "func a(p *leaf.Row)*int{return leaf.Tail(leaf.New(42))}", "println(*a(p))"},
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
		{"stored getter after move", "", "f:=leaf.First;q:=f(p);c:=make(chan *leaf.Row,1);c<-p;println(*q)"},
		{"indirect getter", "", "f:=leaf.First;fp:=&f;println(*(*fp)(p))"},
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
		{"nested read", "return *left(PairAt(p))+*v-38", false},
		{"named read", "r:=PairAt(p);q:=left(r);return *q+*v-38", false},
		{"nested write", "*left(PairAt(p))=2;return *v", true},
		{"named write", "r:=PairAt(p);q:=left(r);*q++;return *v", true},
		{"copied write", "r:=PairAt(p);q:=left(r);s:=q;*s++;return *v", true},
		{"named helper", "r:=PairAt(p);q:=left(r);Add(q,&p.N);return *v", true},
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
			write(t, d, "leaf/leaf.go", fieldLeaf+`
func left(p *Pair)*int{return &p.A}
//go:noinline
func Act(p *Row,v *int)int{`+tc.body+"}")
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

// Run through two package boundaries and a local chain in reverse
// declaration order. The outer caller must see the exact field.
func TestFieldResultForward(t *testing.T) {
	const middle = `package middle

import "example.org/check/leaf"

func Tail(p *leaf.Row) *int { return inside(p) }
func inside(p *leaf.Row) *int { return leaf.Tail(p) }
func First(p *leaf.Row) *int { return leaf.First(p) }
func Pair(p *leaf.Row) *leaf.Pair { return leaf.PairAt(p) }
func Element(p *leaf.Row) *leaf.Pair { return &leaf.Values(p)[1] }
func Left(p *leaf.Row) *int { return &Element(p).A }
func Right(p *leaf.Row) *int { return &leaf.PairAt(p).B }
func Last(p *[3]int) *int { return leaf.Element(p) }
`
	const main = `package main
import (
 "example.org/check/leaf"
 "example.org/check/middle"
)

func forward(p *leaf.Row) *int { return step(p) }
func step(p *leaf.Row) *int { return middle.Tail(p) }
func composed(p *leaf.Row) *int { return &(*middle.Element(p)).B }
func touch(p *leaf.Row) int { p.Values[1].A++; return 2 }
func add(p *int, n int) { *p+=n }
func sum(a,b *int) int { return *a+*b }

func run(p *leaf.Row) int {
`
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"array then field", "q:=middle.Left(p);p.Values[1].B=2;return *q+p.Values[1].B", false},
		{"independent fields", "p.Values[1].B=2;leaf.Add(composed(p),middle.Left(p));return *middle.Right(p)", false},
		{"sibling across calls", "q:=middle.Right(p);*middle.Left(p)+=2;*q=2;return p.Values[1].A", false},
		{"composed overlap", "leaf.Add(composed(p),middle.Right(p));return 42", true},
		{"composed local write", "q:=composed(p);p.Values[1].B++;return *q", true},
		{"composed parent", "q:=middle.Element(p);*middle.Right(p)++;return q.A", true},
		{"composed deferred", "defer leaf.Add(middle.Left(p),leaf.Tail(p));return 42", true},
		{"two fields", "p.N=2;leaf.Add(forward(p),middle.First(p));return p.Values[1].A", false},
		{"same shared field", "p.Values[1].A=21;return sum(forward(p),leaf.Tail(p))", false},
		{"overlap via forwarding", "leaf.Add(forward(p),middle.Tail(p));return 42", true},
		{"sibling write", "add(forward(p),touch(p));return 42", true},
		{"deferred overlap", "defer leaf.Add(forward(p),middle.Tail(p));return 42", true},
		{"direct wrapper", "q:=step(p);return *q+2", false},
		{"sibling", "q:=forward(p);p.Values[1].B=2;*q+=p.Values[1].B;return *q", false},
		{"offset zero", "q:=middle.First(p);p.Values[1].A=2;*q+=p.Values[1].A;return *q", false},
		{"pair", "q:=middle.Pair(p);q.B=2;return q.A+q.B", false},
		{"array", "v:=new([3]int);v[2]=40;q:=middle.Last(v);*q+=2;return v[2]", false},
		{"join", "q:=forward(p);if p.N==40{q=middle.First(p)};return *q+2", false},
		{"last use", "q:=forward(p);n:=*q;p.Values[1].A=2;return n+p.Values[1].A", false},
		{"overlap", "q:=forward(p);p.Values[1].A++;return *q", true},
		{"whole pair", "q:=middle.Pair(p);p.Values[1].B++;return q.A", true},
		{"overlapping call", "leaf.Add(forward(p),&p.Values[1].A);return 42", true},
		{"retain", "q:=forward(p);m:=make(map[int]*int);m[0]=q;return 42", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldLeaf)
			write(t, d, "middle/middle.go", middle)
			write(t, d, "main.go", main+tc.body+`
}
func main(){p:=leaf.New(40);println(run(p))}
`)
			if tc.reject {
				rejectProfiles(t, d)
			} else {
				checkProfiles(t, d, "42\n")
			}
		})
	}
}

// The same shape may be emitted in the middle package and in main.
// Offsets depend on the alignment of T. A wrapper must preserve the
// root and must not export an unchecked dictionary-dependent offset.
func TestFieldResultGeneric(t *testing.T) {
	const leaf = `package leaf
type Row[T any] struct { Tag byte; Left, Right T }
//go:noinline
func Left[T any](p *Row[T]) *T { return &p.Left }
func Right[T any](p *Row[T]) *T { return &p.Right }
func Forward[T any](p *Row[T]) *T { return Right(p) }
func Last[T any](p *[4]T) *T { return &p[3] }
func At[T any](p *[4]T, i int) *T { return &p[i] }
`
	const middle = `package middle
import "example.org/check/leaf"
type Score int
func Get(p *leaf.Row[Score]) *Score { return leaf.Right(p) }
func Add(x,y *Score) { *x+=*y }
`
	const main = `package main
import (
 "example.org/check/leaf"
 "example.org/check/middle"
)
type Row = leaf.Row[middle.Score]
func forward[T any](p *leaf.Row[T]) *T { return leaf.Forward(p) }
func main() {
 p:=new(Row)
 p.Right=40
`
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"instantiation", "q:=leaf.Right(p);p.Left=2;*q+=p.Left;println(p.Right)", false},
		{"exported wrapper", "q:=middle.Get(p);p.Left=2;*q+=p.Left;println(p.Right)", false},
		{"subdictionary", "q:=forward(p);*q+=2;println(p.Right)", false},
		{"separate fields", "p.Left=2;middle.Add(middle.Get(p),leaf.Left(p));println(p.Right)", false},
		{"aggregate", "a:=new(leaf.Row[[2]middle.Score]);a.Right[1]=2;q:=leaf.Right(a);a.Left[1]++;println(p.Right+q[1])", false},
		{"overlapping aggregate", "a:=new(leaf.Row[[2]middle.Score]);q:=leaf.Right(a);a.Right[0]++;println(q[1])", true},
		{"same shape", "a:=new(leaf.Row[int]);a.Right=2;q:=leaf.Right(a);r:=leaf.Right(p);println(*r+middle.Score(*q))", false},
		{"different widths", "b:=new(leaf.Row[byte]);b.Right=2;q:=leaf.Right(b);r:=leaf.Right(p);println(*r+middle.Score(*q))", false},
		{"array", "a:=new([4]middle.Score);a[3]=2;q:=leaf.Last(a);println(p.Right+*q)", false},
		{"overlap", "q:=leaf.Right(p);p.Right++;println(*q)", true},
		{"overlap across packages", "middle.Add(middle.Get(p),leaf.Right(p))", true},
		{"overlap via dictionary", "q:=forward(p);p.Right++;println(*q)", true},
		{"owner replacement", "q:=leaf.Right(p);p=new(Row);println(p.Right+*q)", true},
		{"move", "q:=leaf.Right(p);c:=make(chan *Row,1);c<-p;println(*q)", true},
		{"publish", "c:=make(chan *middle.Score,1);c<-leaf.Right(p)", true},
		{"dynamic index", "a:=new([4]middle.Score);q:=leaf.At(a, int(p.Left));println(*q)", true},
		{"pointer element", "r:=new(leaf.Row[*int]);q:=leaf.Right(r);println(**q)", true},
		{"dynamic element", "b:=new(leaf.Row[string]);q:=leaf.Right(b);println(*q)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", leaf)
			write(t, d, "middle/middle.go", middle)
			write(t, d, "main.go", main+tc.body+"\n}")
			if tc.reject {
				rejectProfiles(t, d)
			} else {
				checkProfiles(t, d, "42\n")
			}
		})
	}
}

// Both fields of Box own separate allocations. Last and First only
// borrow elements, including across the hidden dictionary in Sum.
const fieldBox = `package leaf
type Block[T any] [2048]T
type Box[T any] struct {
 Current *Block[T]
 Spare *Block[T]
}
func Last[T any](p *Block[T]) *T {return &p[2047]}
func First[T any](p *Block[T]) *T {return &p[0]}
func Add[T ~int](dst,src *T) {*dst+=*src}
func Sum[T ~int](a,b T) T {
 var c Box[T]
 c.Current=new(Block[T])
 c.Spare=new(Block[T])
 c.Current[2047]=a
 c.Spare[0]=b
 p:=Last(c.Current)
 q:=First(c.Spare)
 Add(p,q)
 return *p
}
`

const fieldBoxMain = `package main
import "example.org/check/leaf"
type score int
func main(){
 var c leaf.Box[score]
 c.Current=new(leaf.Block[score])
 c.Spare=new(leaf.Block[score])
 c.Current[2047]=40
 c.Spare[0]=2
 p:=leaf.Last(c.Current)
 q:=leaf.First(c.Spare)
`

func TestFieldResultOwners(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"generic body", "leaf.Add(p,q);if *p==42 && leaf.Sum(score(39),score(3))==42{println(\"pass\")}", false},
		{"disjoint", "leaf.Add(p,q);c.Current[0]++;if *p==42{println(\"pass\")}", false},
		{"after last use", "leaf.Add(p,q);n:=*p;c.Current=new(leaf.Block[score]);if n+c.Current[0]==42{println(\"pass\")}", false},
		{"transfer", "leaf.Add(p,q);n:=*p;ch:=make(chan *leaf.Block[score],1);ch<-c.Current;r:=<-ch;if n==42 && r[2047]==n{println(\"pass\")}", false},
		{"overwrite", "c.Current=new(leaf.Block[score]);println(*p+*q+c.Current[0])", true},
		{"move", "c.Spare=c.Current;println(*p+c.Spare[2047]+*q)", true},
		{"overlap", "leaf.Add(p,leaf.Last(c.Current));println(*q)", true},
		{"send field", "ch:=make(chan *score,1);ch<-p;println(*q)", true},
		{"send owner", "ch:=make(chan *leaf.Block[score],1);ch<-c.Current;println(*q+*p)", true},
		{"replace source", "c.Spare=new(leaf.Block[score]);leaf.Add(p,q);println(*p)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", fieldBox)
			write(t, d, "main.go", fieldBoxMain+tc.body+"\n}")
			if tc.reject {
				rejectProfiles(t, d)
			} else {
				checkProfiles(t, d, "pass\n")
			}
		})
	}
}

// Projecting through several calls must preserve the original root and
// borrow just the final field. End exports a composed offset from the middle package.
func TestFieldResultLocals(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"return name", "q:=leaf.Tail(p);return q"},
		{"return selector", "q:=leaf.PairAt(p);return &q.A"},
		{"name selector", "q:=&leaf.PairAt(p).A;return q"},
		{"name index", "q:=&leaf.Values(p)[1].A;return q"},
		{"copy selector", "r:=p;q:=&leaf.PairAt(r).A;return q"},
		{"return call", "q:=p;return leaf.Tail(q)"},
		{"copy", "r:=&p.Values[1];q:=&r.A;s:=q;return s"},
		{"mixed", "a:=leaf.Values(p);b:=&a[1];c:=b;return &c.A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fieldLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func pick(p *leaf.Row)*int{`+tc.body+`}
func main(){p:=leaf.New(40);q:=pick(p);p.Values[1].B=2;*q+=p.Values[1].B;println(*q)}`)
			compareOutputs(t, dir, "42\n")
		})
	}
}

func TestFieldResultChainCalls(t *testing.T) {
	const leaf = `package leaf
type Block[T any] struct { N int; Values [3][2]T }
func Values[T any](p *Block[T]) *[3][2]T { return &p.Values }
func Row[T any](p *[3][2]T) *[2]T { return &p[2] }
func Tail[T any](p *[2]T) *T { return &p[1] }
func Head[T any](p *[2]T) *T { return &p[0] }
`
	const middle = `package middle
import "example.org/check/leaf"
type Score int
func End(p *leaf.Block[Score]) *Score { return leaf.Tail(leaf.Row(leaf.Values(p))) }
func Local(p *leaf.Block[Score]) *Score {
 cells:=leaf.Values(p)
 row:=leaf.Row(cells)
 v:=leaf.Tail(row)
 return v
}
func Tail[T any](p *leaf.Block[T]) *T {
 cells:=leaf.Values(p)
 row:=leaf.Row(cells)
 return leaf.Tail(row)
}
`
	const main = `package main
import (
 "example.org/check/leaf"
 "example.org/check/middle"
)
type Block = leaf.Block[middle.Score]
func add(a,b *middle.Score){*a+=*b}
func tail[T any](p *leaf.Block[T]) *T {return leaf.Tail(leaf.Row(leaf.Values(p)))}
func main(){
 p:=new(Block)
 p.Values[2][1]=40
 p.Values[2][0]=2
`
	const named = "a:=leaf.Values(p);b:=leaf.Row(a);q:=leaf.Tail(b);"
	for _, tc := range []struct {
		name, body string
		reject     bool
	}{
		{"local result", "q:=middle.Local(p);p.N=2;println(int(*q)+p.N)", false},
		{"generic local result", "q:=middle.Tail(p);*q+=p.Values[2][0];println(*q)", false},
		{"overlapping result", "q:=middle.Local(p);p.Values[2][1]++;println(*q)", true},
		{"replaced result", "q:=middle.Tail(p);p=new(Block);println(*q+middle.Score(p.N))", true},
		{"send result", "q:=middle.Local(p);c:=make(chan *middle.Score,1);c<-q", true},
		{"named siblings", named + "r:=leaf.Head(b);add(q,r);println(*q)", false},
		{"named parent", named + "b[0]++;println(*q+2)", false},
		{"named last use", named + "x:=*q;p=new(Block);p.N=2;println(int(x)+p.N)", false},
		{"named copy", "a:=p;q:=middle.End(a);p.N=2;println(int(*q)+p.N)", false},
		// The first copy may move the old allocation when p is only
		// reassigned. Reading or writing through p first requires a
		// borrow. Replacing p would then invalidate the field.
		{"moved original", "a:=p;q:=middle.End(a);p=new(Block);p.N=2;println(int(*q)+p.N)", false},
		{"borrowed original", "a:=p;q:=middle.End(a);p.N++;p=new(Block);p.N=2;println(int(*q)+p.N)", true},
		{"named address", "b:=&p.Values[2];q:=leaf.Tail(b);println(*q+2)", false},
		{"named loop", named + "for i:=range 2{*q+=middle.Score(i+1)};println(*q-1)", false},
		{"named overlap", named + "r:=leaf.Tail(b);*q++;*r++;println(*q)", true},
		{"named parent write", named + "b[1]++;println(*q)", true},
		{"named row write", named + "a[2]=[2]middle.Score{};println(*q)", true},
		{"named owner write", named + "p.Values[2][1]++;println(*q)", true},
		{"named alias", named + "r:=middle.End(p);*r++;println(*q)", true},
		{"named transfer", named + "c:=make(chan *Block,1);c<-p;println(*q)", true},
		{"named branch", named + "if *q==40{p=new(Block)};println(*q,p.N)", true},
		{"named backedge", named + "for i:=range 2{println(*q);p=new(Block);p.N=i}", true},
		{"named capture", named + "f:=func(){*q++};p=new(Block);f();println(p.N)", true},
		{"named publish", named + "c:=make(chan *middle.Score,1);c<-q", true},
		{"disjoint", "a:=middle.End(p);b:=leaf.Head(leaf.Row(leaf.Values(p)));add(a,b);println(*a)", false},
		{"reverse", "a:=leaf.Head(leaf.Row(leaf.Values(p)));b:=middle.End(p);add(b,a);println(*b)", false},
		{"direct", "add(leaf.Tail(leaf.Row(leaf.Values(p))),leaf.Head(leaf.Row(leaf.Values(p))));println(*middle.End(p))", false},
		{"generic", "a:=tail(p);p.Values[2][0]++;*a+=2;println(*a)", false},
		{"replace after last use", "a:=leaf.Tail(leaf.Row(leaf.Values(p)));x:=*a;p=new(Block);p.N=2;println(int(x)+p.N)", false},
		{"overlap", "a:=middle.End(p);b:=leaf.Tail(leaf.Row(leaf.Values(p)));add(a,b);println(*a)", true},
		{"enclosing write", "a:=leaf.Tail(leaf.Row(leaf.Values(p)));p.Values[2]=[2]middle.Score{};println(*a)", true},
		{"direct alias", "add(leaf.Tail(leaf.Row(leaf.Values(p))),middle.End(p))", true},
		{"replace", "a:=leaf.Tail(leaf.Row(leaf.Values(p)));p=new(Block);println(*a,p.N)", true},
		{"move", "a:=leaf.Tail(leaf.Row(leaf.Values(p)));c:=make(chan *Block,1);c<-p;println(*a)", true},
		{"publish", "c:=make(chan *middle.Score,1);c<-leaf.Head(leaf.Row(leaf.Values(p)))", true},
		{"temporary", "a:=leaf.Head(leaf.Row(leaf.Values(new(Block))));println(*a)", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := setup(t)
			write(t, d, "leaf/leaf.go", leaf)
			write(t, d, "middle/middle.go", middle)
			write(t, d, "main.go", main+tc.body+"\n}")
			if tc.reject {
				rejectProfiles(t, d)
			} else {
				checkProfiles(t, d, "42\n")
			}
		})
	}
}
