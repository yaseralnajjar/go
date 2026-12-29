// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

func TestPointerRelay(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Big [12288]byte
func relay(p *Big, short bool) *Big {
	if short { return p }
	return p
}
func make1() *Big { p:=new(Big); p[0]=10; return relay(p,false) }
func make2() *Big { p:=new(Big); p[0]=10; q:=relay(p,true); return q }
func plus(p *Big) { p[0]++ }
func Make() *Big {
	p:=make1()
	defer plus(p)
	return relay(p,true)
}
func Flip(take bool) int {
	p:=make2()
	if take { q:=relay(p,false); q[0]++; return int(q[0]) }
	return 10
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(p,q *int) int {return *p+*q}
func id(p *int) *int { *p+=1; return p }
func readonly(p *int) *int { return p }
func add(p *int) { *p+=1 }
func copyInt(to,from *int) { *to=*from }
func projected() bool {
	var a [2]struct{x,y int}
	a[1].y=7
	copyInt(readonly(&a[0].x),readonly(&a[1].y))
	return a[0].x==7
}
func count(p *int) int {
	defer add(readonly(p))
	return *p
}
func stack() bool {
	p:=new(int)
	id(p)
	_=id(p)
	p=id(p)
	q:=id(p)
	if *q!=4 {return false}
	var pair struct { x,y int }
	pair.y=3
	*readonly(&pair.x)=2
	if sum(readonly(&pair.x),&pair.y)!=5 {return false}
	return count(&pair.x)==2 && pair.x==3
}
func main(){
	total:=0
	for i:=range 64 {
		p:=leaf.Make()
		total+=int(p[0])+leaf.Flip(i%2==0)
	}
	if total==1376 && stack() && projected() {println("pass")}
}
`)
	for _, flags := range [][]string{nil, {"-ownership"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
	t.Run("mapping_lifetimes", func(t *testing.T) {
		testenv.MustHaveExecPath(t, "strace")
		trace := filepath.Join(dir, "trace")
		if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
			t.Skipf("requires ptrace: %v %s", err, out)
		}
		if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap", "-o", trace, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("traced program: %v %q", err, out)
		}
		data, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		live := make(map[string]bool)
		count := 0
		for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
			call, args, _ := strings.Cut(line, "(")
			args, result, ok := strings.Cut(args, ")")
			value := strings.Fields(result)
			fields := strings.Split(args, ", ")
			if !ok || len(value) != 2 || value[0] != "=" || len(fields) < 2 || fields[1] != "12288" {
				t.Fatalf("unexpected syscall: %s", line)
			}
			addr := value[1]
			switch call {
			case "mmap":
				if live[addr] || !strings.HasPrefix(addr, "0x") {
					t.Fatalf("invalid allocation: %s", line)
				}
				live[addr] = true
				count++
			case "munmap":
				if !live[fields[0]] || strings.TrimSpace(addr) != "0" {
					t.Fatalf("release without allocation: %s", line)
				}
				delete(live, fields[0])
			default:
				t.Fatalf("unexpected syscall: %s", line)
			}
		}
		if count != 128 || len(live) != 0 {
			t.Fatalf("%d allocations; %d still live", count, len(live))
		}
	})
}

func TestPointerRelayRejections(t *testing.T) {
	dir := setup(t)
	const declarations = `package main
func id(p *int)*int{return p}
func use(p *int){}
func set(p,q *int){*p=*q}
func inc(p *int)int{*p++; return *p}
func inspect(p *int, n int)int{return *p+n}
func fresh()*int{return new(int)}
`
	for _, tc := range []struct{ name, code, diag string }{
		{"immediate_closure", "func main(){p:=fresh();q:=func(x *int)*int{return x}(p);*q=1}", "cannot return"},
		{"closure_result_escape", "func leak(p *int)*int{return func(x *int)*int{return x}(p)};func Leak(p *int)*int{return leak(p)};func main(){}", "cannot return"},
		{"mutating_sibling", "func bump(p *int)*int{*p++;return p};func main(){var a [2]int;set(id(&a[0]),bump(&a[0]))}", "sibling computation"},
		{"identity_index_evaluation", "func main(){var a [4]int;set(id(&a[0]),id(&a[a[0]&3]))}", "sibling computation"},
		{"index_evaluation", "func main(){p:=fresh();var a [4]int;set(id(p),&a[*p&3])}", "sibling computation"},
		{"slice_low_evaluation", "func f(p *int,s []int){};func main(){p:=fresh();var a [4]int;f(id(p),a[*p&3:])}", "sibling computation"},
		{"slice_high_evaluation", "func f(s []int,p *int){};func main(){p:=fresh();var a [4]int;f(a[:*p&3],id(p))}", "sibling computation"},
		{"slice_max_evaluation", "func f(p *int,s []int){};func main(){p:=fresh();var a [4]int;f(id(p),a[:0:*p&3])}", "sibling computation"},
		{"source_moved", "func main(){p:=new(int);q:=id(p);use(q);use(p)}", "live owner"},
		{"bind_stack_address", "func main(){var x int;q:=id(&x);use(q)}", "fresh owner"},
		{"bind_formal", "func f(p *int){q:=id(p);use(q)};func main(){}", "cannot move"},
		{"discard_fresh", "func main(){id(fresh())}", "borrow"},
		{"discard_new", "func main(){_=id(new(int))}", "borrow"},
		{"return_interior", "func f()*int{var x struct{n int};return id(&x.n)};func main(){}", "cannot return"},
		{"zero_heap", "type Z struct{};func z(p *Z)*Z{return p};func makeZ()*Z{p:=new(Z);q:=z(p);return q};func main(){}", "zero-sized heap"},
		{"nested_owner_result", "func f()*int{p:=new(int);return id(id(p))};func main(){}", "cannot return"},
		{"return_borrow", "func F(p *int)*int{return id(p)};func main(){}", "cannot return"},
		{"return_mixed", "func f(p *int,b bool)*int{if b{return p};return new(int)};func main(){}", "cannot return"},
		{"different_formals", "func f(p,q *int,b bool)*int{if b{return p};return q};func main(){}", "cannot return"},
		{"pinned_move", "func main(){p:=fresh();defer use(id(p));q:=id(p);use(q)}", "borrowed by defer"},
		{"overlap", "func main(){var x int;set(id(&x),&x)}", "overlapping exclusive"},
		{"arg_timing", "func main(){var x int;_=inspect(id(&x),inc(&x))}", "sibling computation"},
		{"capture_timing", "func main(){var x int;_=inspect(id(&x),func()int{x++;return x}())}", "sibling computation"},
		{"loop_backedge", "func main(){p:=fresh();for range 2 {q:=id(p);use(q)}}", "loop backedge"},
		{"deferred_fresh", "func main(){defer id(fresh())}", "borrow"},
		{"late_fresh_borrow", "func main(){x:=1;set(&x,fresh())}", "borrow"},
		{"nil_actual", "func main(){q:=id(nil);use(q)}", "borrow"},
		{"tuple_argument", "func pair()(*int,int){return new(int),0};func ix(p *int,n int)*int{return p};func main(){q:=ix(pair());use(q)}", "ownership:"},
		{"multi_assign", "func main(){p:=fresh();q,n:=id(p),1;use(q);_=n}", "pointer replacement requires a fresh result"},
		{"rebind_formal", "func r(p,q *int)*int{p,_=q,0;return p};func main(){}", "unsupported statement"},
		{"named_pointer", "type P *int;func main(){var p P=new(int);q:=id(p);use(q)}", "ownership:"},
		{"carrier_second", "func second(p,q *int)*int{return q};func main(){p:=fresh();second(p,p)}", "overlapping exclusive"},
		{"two_results", "func two(p *int)(*int,*int){return id(p),id(p)};func main(){}", "returning scalars"},
		{"moved_selector", "type T struct{n int};func main(){p:=new(T);q:=p;q.n=2;c:=make(chan *T,1);c<-q;p.n=1}", "live owner"},
		{"moved_self", "func main(){p:=fresh();q:=p;p=id(p);use(q)}", "live owner"},
		{"indirect", "func main(){f:=id;fp:=&f;var x int;use((*fp)(&x))}", "ownership:"},
		{"exported_generic", "func private[T ~int](p *int,t T)*int{return id(p)};func Leaks[T ~int](p *int,t T)*int{return private(p,t)};func main(){}", "cannot appear in package export data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", declarations+tc.code)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary fixture: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.diag) {
				t.Fatalf("want %q: %v\n%s", tc.diag, err, out)
			}
		})
	}
}

// Scalar argument evaluation can read a parameter before entering a relay,
// or finish reading through a returned pointer before calling another
// function. Neither scalar carries a pointer into the surrounding call.
func TestPointerRelayCallArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Cell struct{ N int }
func id(p *Cell) *Cell {return p}
func before(p *Cell,n int) *Cell {p.N+=n;return p}
func bump(p *Cell) *Cell {p.N++;return p}
func add(a,b int)int{return a+b}
func Bump(p *Cell){id(p).N++}
func at(p *Cell, v *int) int {return p.N+*v}
func count(s []int, p *Cell) int {return len(s)+p.N}
func IndexAndBound(p,q *Cell) int {
	var a [4]int
	a[q.N&3]=9
	return at(bump(p),&a[q.N&3])+count(a[:q.N&3],bump(p))
}
func Touch(p,q *Cell)int{bump(p);return q.N}
func Run(p,q *Cell)int {
	before(p,p.N)
	return add(bump(p).N+bump(q).N,q.N)
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var p,q leaf.Cell;p.N=2;q.N=3;leaf.Bump(&p)
	if leaf.Run(&p,&q)==15 && p.N==7 && q.N==4 && leaf.IndexAndBound(&p,&q)==26 {println("pass")}
}
`)
	compareOutputs(t, dir, "pass\n")
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){var v leaf.Cell; _=leaf.Touch(&v,&v)}
`)
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
		t.Fatalf("hidden write in public function: %v\n%s", err, out)
	}
}

// Wrapping a projected address in a private pointer helper must preserve
// its byte range. An independently chosen field is writable exactly when
// it differs from the other field passed at the same call.
func TestPointerRelayProjections(t *testing.T) {
	dir := setup(t)
	var source strings.Builder
	source.WriteString("package main\ntype Pair struct{x,y int}\nfunc id(p *int)*int{return p}\nfunc set(p,q *int){*p=*q}\nfunc main(){}\n")
	var places []string
	for i := range 3 {
		for _, f := range []string{"x", "y"} {
			places = append(places, fmt.Sprintf("&a[%d].%s", i, f))
		}
	}
	want := make(map[string]bool)
	for _, left := range places {
		for _, right := range places {
			for _, form := range []string{"id(%s)", "id(id(%s))", "&*id(%s)"} {
				for _, other := range []string{right, fmt.Sprintf("id(%s)", right)} {
					for _, swap := range []bool{false, true} {
						p, q := fmt.Sprintf(form, left), other
						if swap {
							p, q = q, p
						}
						line := 6 + len(want)
						fmt.Fprintf(&source, "func f%d(){var a [3]Pair; set(%s,%s)}\n", line, p, q)
						want[fmt.Sprintf("places.go:%d", line)] = left == right
					}
				}
			}
		}
	}
	write(t, dir, "places.go", source.String())
	checkDiagnostics(t, dir, want, "overlapping exclusive borrows")
}

// BenchmarkPointerRelayChecking measures compilation of calls whose pointer
// arguments all have independent storage. It includes frontend and backend
// work and starts a new compiler process for each iteration.
func BenchmarkPointerRelayChecking(b *testing.B) {
	testenv.MustHaveGoBuild(b)
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		b.Skip("ownership runtime requires linux/amd64")
	}
	goTool := testenv.GoToolPath(b)
	for _, count := range []int{32, 128, 512, 1024} {
		b.Run(fmt.Sprint(count), func(b *testing.B) {
			dir := b.TempDir()
			var params, locals, args []string
			for i := range count {
				params = append(params, fmt.Sprintf("p%d", i))
				locals = append(locals, fmt.Sprintf("x%d", i))
				args = append(args, fmt.Sprintf("id(&x%d)", i))
			}
			source := fmt.Sprintf("package bench\nfunc id(p *int)*int{return p}\nfunc sink(%s *int){}\nfunc Run(){var %s int;sink(%s)}",
				strings.Join(params, ","), strings.Join(locals, ","), strings.Join(args, ","))
			if err := os.WriteFile(filepath.Join(dir, "bench.go"), []byte(source), 0666); err != nil {
				b.Fatal(err)
			}
			for b.Loop() {
				cmd := testenv.Command(b, goTool, "tool", "compile", "-ownership", "-complete", "-c", "1", "-p", "bench", "-o", "bench.a", "bench.go")
				cmd.Dir = dir
				cmd.Env = append(cmd.Environ(), "GOMAXPROCS=1", "GOAMD64=v1", "GOFLAGS=")
				if out, err := cmd.CombinedOutput(); err != nil {
					b.Fatalf("compile: %v\n%s", err, out)
				}
			}
		})
	}
}
