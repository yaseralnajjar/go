// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"io"
	"path/filepath"
	"strings"
	"testing"
)

const cellFactory = `
//go:noinline
func cell(v int) *int {
	p := new(int)
	*p = v
	return p
}
`

func TestOwnerReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main

import "example.org/check/leaf"
`+cellFactory+`
func loop() *int {
	p := cell(1)
	for i := range 4 {
		if i == 1 { continue }
		p = cell(*p+i)
	}
	return p
}

func branch(take bool) int {
	p := new(int)
	q := cell(7)
	if take { p = q } else { *p = 3 }
	return *p
}

func main() {
	p := loop()
	q := cell(7)
	p, q = q, p
	if *p != 7 || *q != 6 { return }
	p, p = cell(*q), cell(*p+1)
	if *p != 8 { return }
	p, r := cell(*p+1), p
	if *p != 9 || *r != 8 { return }
	a, b, c := cell(1), cell(2), cell(3)
	a, b, c = b, c, a
	if *a != 2 || *b != 3 || *c != 1 { return }
	a, a = b, a
	if *a != 2 { return }
	if branch(false) != 3 || branch(true) != 7 { return }
	x := new(int)
	for i := range 20 {
		y := cell(*x+1)
		x = y
		if i == 8 { break }
	}
	if *x != 9 { return }
	x = new(int)
	if *x != 0 { return }
	left, right := new(int), new(int)
	*left = 1
	*right = 3
	for range 5 { left, right = right, left }
	if *left != 3 || *right != 1 { return }
	sum := 0
	for t := cell(1); *t < 5; t = cell(*t+1) {
		if *t == 3 { continue }
		sum += *t
	}
	if sum != 7 { return }
	for u, v := cell(1), cell(2); *u < 5; u, v = v, cell(*u+*v) {
		sum += *u
	}
	if sum != 13 { return }
	page := leaf.New(11)
	page = leaf.Clone(page)
	page = leaf.New(page[0]+1)
	if page[0] == 12 { println("pass") }
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

// Large owners force a separate mapping per generation. Check address
// reuse as well as the order of acquisition and release at each store.
func TestReplacementLifetimes(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"loop", `p:=leaf.New(1); for i:=range 4 {if i==1{continue}; p=leaf.New(p[0]+i)}; if p[0]==6{println("pass")}`, "1 2 -1 3 -2 4 -3 write -4"},
		{"swap", `p,q:=leaf.New(1),leaf.New(2); p,q=q,p; if p[0]==2 && q[0]==1{println("pass")}`, "1 2 write -1 -2"},
		{"repeat", `p:=leaf.New(1); p,p=leaf.New(p[0]+1),leaf.New(p[0]+2); if p[0]==3{println("pass")}`, "1 2 3 -1 -2 write -3"},
		{"move in loop", `p:=leaf.New(0); for range 2 {q:=leaf.New(p[0]+1); p=q}; if p[0]==2{println("pass")}`, "1 2 -1 3 -2 write -3"},
		{"break after move", `p:=leaf.New(0);for range 3{q:=leaf.New(p[0]+1);p=q;if p[0]==1{continue};break};if p[0]==2{println("pass")}`, "1 2 -1 3 -2 write -3"},
		{"switch swap", `p,q:=leaf.New(1),leaf.New(2);switch p[0]{case 1:p,q=q,p;break};if p[0]==2&&q[0]==1{println("pass")}`, "1 2 write -1 -2"},
		{"move before panic", `defer func(){if recover()!=nil{println("pass")}}(); p,q:=leaf.New(1),leaf.New(2);p=q;panic(p[0])`, "1 2 -1 write -2"},
		{"deferred snapshot", `p:=leaf.New(5);for range 1{defer report(p[0])};p=leaf.New(6);if p[0]!=6{println("bad")}`, "1 2 -1 write -2"},
		{"finished range", `p:=leaf.New(0);for range p[:1]{p[0]++};p=leaf.New(p[0]+1);if p[0]==2{println("pass")}`, "1 2 -1 write -2"},
		{"borrow", `p:=leaf.New(1); p=leaf.Clone(p); if p[0]==1{println("pass")}`, "1 2 -1 write -2"},
		{"recovery", `defer func(){if recover()!=nil{println("pass")}}(); p:=leaf.New(1); p=leaf.New(p[0]); panic(p[0])`, "1 2 -1 write -2"},
		{"branch", `p,q:=leaf.New(1),leaf.New(2); if p[0]==1{p=q}; if p[0]==2{println("pass")}`, "1 2 -1 write -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\nfunc report(v int){if v==5 {println(\"pass\")}}\nfunc main(){"+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

func TestReplacementRejections(t *testing.T) {
	for _, tc := range []struct{ name, body, diagnostic string }{
		{"moved source", "p,q:=cell(1),cell(2); p=q; _=*q+*p", "live owner"},
		{"moved destination", "p:=cell(1); q:=p; p=cell(*p); _=*p+*q", "live owner"},
		{"maybe moved", "p,q:=cell(1),cell(2); if *p==1 {p=q}; q=cell(*q); _=*q", "live owner"},
		{"logical duplicate", "p,q:=cell(1),cell(2);p,b,c:=q,*p>0&&*q>0,q;_=b;_=*c+*p", "same owner twice"},
		{"logical deferred source", "p,q:=cell(1),cell(2);defer use(q);p,b:=q,*p>0&&*q>0;_=b", "borrowed by defer"},
		{"logical live loan", "p:=cell(1);r:=p;p,b,c:=cell(2),*p>0||*r>0,p;_=b;_=*r+*p+*c", "borrow"},
		{"mixed duplicate", "p,q:=cell(1),cell(2);n:=0;p,q,n=q,q,*p+1;_=n", "same owner twice"},
		{"mixed deferred source", "p,q:=cell(1),cell(2);defer use(q);n:=0;p,n=q,*p+1;_=n", "borrowed by defer"},
		{"mixed relay", "p,q:=cell(1),cell(2);n:=0;p,n=relay(q),*p+1;_=n", "requires a fresh result"},
		{"observed interrupted swap", "p,q:=cell(1),cell(2);defer func(){if recover()!=nil{println(*q)}}();n,i:=0,0;p,n,q=q,42/i,p;_=n", "borrowed by defer"},
		{"retained interrupted swap", "p,q:=cell(1),cell(2);defer use(p);n,i:=0,0;p,n,q=q,42/i,p;_=n", "borrowed by defer"},
		{"short declaration duplicate", "p,q:=cell(1),cell(2);i:=0;p,b,c:=q,42/i,q;_=b+*c+*p", "same owner twice"},
		{"short declaration observed source", "p,q:=cell(1),cell(2);defer func(){if recover()!=nil{println(*q)}}();i:=0;p,b,q:=q,42/i,p;_=b", "borrowed by defer"},
		{"short declaration live loan", "p:=cell(1);r:=p;i:=0;p,b,c:=cell(2),42/i,p;_=b+*r+*p+*c", "borrow"},
		{"duplicate across checks", "p,q,r:=cell(1),cell(2),cell(3);n,i:=0,0;p,n,q,r=q,42/i,p,q;_=*r+n", "same owner twice"},
		{"interrupted moved input", "p,q:=cell(1),cell(2);r:=p;n,i:=0,0;p,n,q=q,42/i,p;_=n+*r", "live heap owner"},
		{"interrupted live loan", "p,q:=cell(1),cell(2);r:=p;n,i:=0,0;p,n,q=q,42/i,p;_=n+*r+*p", "borrow"},
		{"duplicate source", "p,q:=cell(1),cell(2); p,q=q,q; _=*p", "same owner twice"},
		{"read before transfer in loop", "p,q:=cell(1),cell(2);defer use(p);for range 2{p=cell(*p);q=p};use(q)", "loop backedge"},
		{"conditional defer and transfer", "p,q:=cell(1),cell(2);if *p==1{defer use(p);q=p};use(q)", "borrowed by defer"},
		{"new defer after replacement", "p,q:=cell(1),cell(2);defer use(p);if *p==1{p=cell(2);defer use(p);q=p};use(q)", "borrowed by defer"},
		{"pinned swap", "p,q:=cell(1),cell(2);defer use(p);p,q=q,p;use(q)", "borrowed by defer"},
		{"range defer before replacement", "p:=cell(1); for range 2{defer use(p)}; p=cell(2)", "requires scalar arguments"},
		{"range defer before move", "p:=cell(1); for range 2{defer use(p)}; {q:=p; _=*q}", "requires scalar arguments"},
		{"defer or move then read", "p,q:=cell(1),cell(2);if *q>0{defer use(p)}else{q=p};p=cell(*p)", "live owner"},
		{"defer or move then swap", "p,q:=cell(1),cell(2);if *q>0{defer use(p)}else{q=p};p,q=q,p", "live heap owner"},
		{"defer survives bypass", "p,q:=cell(1),cell(2);defer use(p);if *q>0{p=cell(3)};q=p", "borrowed by defer"},
		{"deferred source", "p,q:=cell(1),cell(2); defer use(q); p=q; _=*p", "borrowed by defer"},
		{"range", "p:=new([3]int); for range p[:]{p=new([3]int)}", "borrowed by range"},
		{"nested range", "p:=new([3]int); for range p[:]{for range 1{p=new([3]int)}}", "borrowed by range"},
		{"stored view", "p:=new([3]int); s:=p[:]; p=new([3]int); _=s[0]", "local slice requires"},
		{"stored range view", "p:=new([3]int); s:=p[:]; for range s{p=new([3]int)}", "local slice requires"},
		{"deferred closure", "p,q:=cell(1),cell(2); defer func(){use(q)}(); p=q; _=*p", "defer requires a named function"},
		{"relay in parallel", "p,q:=cell(1),cell(2); p,q=relay(q),cell(3); _=*p", "requires a fresh result"},
		{"relay moved root", "p:=cell(1); b:=relay(p); p=cell(*p); _=*b", "live owner"},
		{"backedge", "p,q:=cell(1),cell(2); for range 2{p=q}; _=*p", "loop backedge"},
		{"post consumes external", "p,q:=cell(1),cell(2); for ; *p<2; p=q {}", "loop backedge"},
		{"address", "p:=cell(1); x:=2; p=&x; _=*p", "fresh allocation"},
		{"capture", "p:=cell(1); f:=func()int{return *p}; p=cell(2); _=f()", "stable read-only pointers"},
		{"zero size", "p:=new(struct{}); p=new(struct{}); _=p", "zero-sized"},
		{"nil", "p:=cell(1); p=nil; _=*p", "fresh allocation"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+cellFactory+"func use(p *int){*p++}\nfunc relay(p *int)*int{return p}\nfunc main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v\n%s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				out, err := build(t, dir, flags...)
				if err == nil || !strings.Contains(out, tc.diagnostic) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("want %q with %v: %v\n%s", tc.diagnostic, flags, err, out)
				}
			}
		})
	}
}

func TestReplacementMixedResult(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
`+cellFactory+`
func pick(p *int) *int {
	if *p > 0 { return p }
	return new(int)
}
func main() {
	p := cell(1)
	p = pick(p)
	if *p == 1 { println("pass") }
}`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot return a borrow") {
		t.Fatalf("accepted ambiguous pointer result or wrong diagnostic: %v\n%s", err, out)
	}
}

// The variable is reusable after a move, but its previous allocation
// belongs to the destination. Check both paths of a join: the guarded
// release must free the displaced value only if that path still owns it.
func TestReinitializeAfterMove(t *testing.T) {
	for _, tc := range []struct {
		name, defs, body string
		values           []uint64
	}{
		{"reassigned after move", "func cell()*int{return new(int)};func use(p *int){*p++}", "p:=cell();q:=p;p=cell();use(q);if *p!=0||*q!=1{return}", []uint64{1, 0}},
		{"deferred owner", cellFactory + "func use(p *int){*p++}", "p:=cell(7);q:=p;defer use(q);p=cell(9);if *p!=9{return}", []uint64{8, 9}},
		{"relay destination", cellFactory + "func relay(x *int)*int{return x}", "p:=cell(7);q:=p;r:=relay(q);p=cell(9);*r++;if *p+*r!=17{return}", []uint64{8, 9}},
		{"captured destination", cellFactory, "p:=cell(7);q:=p;f:=func()int{return *q};p=cell(9);if f()!=7||*p!=9{return}", []uint64{7, 9}},
		{"branch initialization", strings.TrimPrefix(tree, "package main"), "var p *int;if condition(){p=cell(1)}else{p=cell(2)};q:=p;p=cell(3);add(q);if *p!=3||*q!=3{return}", []uint64{3, 3}},
		{"array element", strings.TrimPrefix(tree, "package main"), "a:=[2]*int{cell(1),cell(2)};p:=a[0];a[0]=cell(3);add(p);if *p!=2||*a[0]!=3||*a[1]!=2{return}", []uint64{2, 2, 3}},
		{"split field", strings.TrimPrefix(tree, "package main"), "p:=new(node);p.data=cell(1);q:=p.data;p.data=cell(2);add(q);add(q);if *q!=3||*p.data!=2{return}", []uint64{3, 2}},
		{"ended borrow", cellFactory, "p:=cell(7);q:=p;if *q==6{p=cell(2)};if *p!=7{return}", []uint64{7}},
		{"moved destination", cellFactory, "p:=cell(1); q:=p; p=cell(2); if *p+*q!=3{return}", []uint64{1, 2}},
		{"maybe moved", cellFactory, "p,q:=cell(1),cell(2); if *p==1 {p=q}; q=cell(3); if *p+*q!=5{return}", []uint64{1, 2, 3}},
		{"relay moved root", cellFactory + "func relay(p *int)*int{return p}", "p:=cell(1); b:=relay(p); p=cell(2); if *b+*p!=3{return}", []uint64{1, 2}},
		{"direct", "", "p:=new(7);q:=p;p=new(11);if *p+*q!=18{return}", []uint64{7, 11}},
		{"block", "", "p:=new(7);{q:=p;*q++};p=new(11);if *p!=11{return}", []uint64{8, 11}},
		{"conditional", `func f(b bool)int{p:=new(7);if b{q:=p;*q++};p=new(11);return *p}`, "if f(true)+f(false)!=22{return}", []uint64{8, 11, 7, 11}},
		{"duplicate destination", cellFactory, "p:=cell(7);q:=p;p,p=cell(9),cell(11);if *q+*p!=18{return}", []uint64{7, 9, 11}},
		{"worker", `func work(x *int,out chan<- int){*x++;out<-*x}`, "out:=make(chan int);p:=new(7);go work(p,out);p=new(11);n:=<-out;if n+*p!=19{return}", []uint64{8, 11}},
		{"field", cellFactory + `type pair struct{a,b *int}
func work(x *int,out chan<- int){*x++;out<-*x}`, "out:=make(chan int);r:=pair{new(7),cell(5)};go work(r.a,out);r.a=new(11);n:=<-out;if n+*r.a+*r.b!=24{return}", []uint64{8, 5, 11}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.defs+"\nfunc main(){"+tc.body+";println(\"ok\")}\n")
			checkReplacementLedger(t, dir, 8, tc.values, 0)
		})
	}
}

// A move to q preserves the allocation and any subsequent projection
// of q. Replacing p must neither overwrite nor retire q's storage.
func TestArrayOwnerReplacement(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		original   uint64
	}{
		{"move", "q:=p;p=page();return q[0]", 40},
		{"address", "q:=p;r:=&q[0];p=page();return *r", 40},
		{"deferred address", "q:=p;defer use(&q[0]);p=page();return p[0]", 41},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func page()*[4]int{p:=new([4]int);p[0]=40;return p}
func use(p *int){*p++}
func run()int{p:=page();`+tc.body+`}
func main(){if run()==40{println("ok")}}`)
			checkReplacementLedger(t, dir, 32, []uint64{tc.original, 40}, 2)
		})
	}
}

// A failing replacement leaves the previous owner with q. Only the
// newly acquired temporaries unwind before recover. No store commits.
func TestReinitializeRollback(t *testing.T) {
	for _, tc := range []struct {
		name, step string
		values     []uint64
	}{
		{"first", "p,p=cell(0),cell(23)", []uint64{7, 0}},
		{"second", "p,p=cell(17),cell(0)", []uint64{7, 17, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func cell(v int)*int{
 p:=new(v)
 if v==0{panic(1)}
 return p
}
func main(){
 p:=new(7)
 q:=p
 defer func(){if recover()!=nil && *q==7{println("ok")}}()
 `+tc.step+`
 println("wrong")
}`)
			checkReplacementLedger(t, dir, 8, tc.values, uint64(len(tc.values)))
		})
	}
}

// Values are indexed by allocation order, independently of the
// scheduler's release order. A nonzero peak checks simultaneous liveness.
func checkReplacementLedger(t *testing.T, dir string, size uint64, values []uint64, peak uint64) {
	t.Helper()
	checkProfiles(t, dir, "ok\n")
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		want := uint64(len(values))
		stats, err := readLedger(pipe, "ok\n", func(g generation, v uint64) {
			if g.size != size || g.id == 0 || g.id > want || v != values[g.id-1] {
				t.Errorf("unexpected release %+v with value %d, want %v", g, v, values)
			}
		})
		if err != nil || stats.acquired != want || stats.released != want || peak != 0 && stats.peakObjects != peak {
			return fmt.Errorf("ledger %+v, want %v, peak %d: %v", stats, values, peak, err)
		}
		return nil
	})
}

// A slot must be readable on every path reaching the load. A fresh
// store at the join can restore even a conditionally moved slot, but
// cannot read the previous generation while computing its replacement.
func TestReplacementJoins(t *testing.T) {
	arms := []struct {
		code  string
		empty bool // some continuing path leaves p empty
	}{
		{"", false},
		{"q=p", true},
		{"q=p;p=cell(3)", false},
		{"q=p;return *q", false},
		{"if c{q=p}", true},
		{"if c{q=p};p=cell(3)", false},
		{"q=p;if c{p=cell(3)}", true},
		{"q=p;if c{return *q};p=cell(3)", false},
	}
	for _, tc := range []struct {
		name, body string
		reads      bool
	}{
		{"load", "return *p+*q", true},
		{"overwrite", "p=cell(4);return *p+*q", false},
		{"update", "p=cell(*p);return *q", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			var src strings.Builder
			src.WriteString("package main\nfunc cell(x int)*int{return new(x)}\nfunc main(){}\n")
			want := make(map[string]bool)
			for _, left := range arms {
				for _, right := range arms {
					line := len(want) + 4
					want[fmt.Sprintf("joins.go:%d", line)] = left.empty || right.empty
					fmt.Fprintf(&src, "func f%d(b,c bool)int{p,q:=cell(1),cell(2);if b{%s}else{%s};%s}\n", line, left.code, right.code, tc.body)
				}
			}
			write(t, dir, "joins.go", src.String())
			if tc.reads {
				if out, err := build(t, dir); err != nil {
					t.Fatalf("ordinary: %v %s", err, out)
				}
				checkDiagnostics(t, dir, want, "live owner")
			} else {
				checkProfiles(t, dir, "")
			}
		})
	}
}

// Assigning a fresh literal to a moved slot is safe when no field of
// the old value is read during initialization. Check the original and
// replacement independently, including their values on release.
func TestLiteralOwnerReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", newLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main() {
	p:=&leaf.Point{X:42}
	q:=p
	p=&leaf.Point{X:41}
	_=q.X
	if p.X!=41 || q.X!=42 { return }
	q.X+=10
	p.X+=20
	println("ok")
}`)
	checkReplacementLedger(t, dir, 16, []uint64{52, 61}, 2)
}

// An imported constructor must prove the input length again on a later
// assignment. Moving the first result keeps that snapshot independent.
func TestPrefixOwnerReplacement(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", ownerDecoder)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main() {
	b:=make([]byte,6)
	b[5]=41
	p:=leaf.Decode(b)
	q:=p
	b[5]=42
	p=leaf.Decode(b)
	_=q.End
	if q.End!=41 || p.End!=42 { return }
	println("ok")
}`)
	// The ledger records payload bytes only for objects at least a word
	// wide. The program itself checks the values of both four-byte headers.
	checkReplacementLedger(t, dir, 4, []uint64{0, 0}, 2)
}
