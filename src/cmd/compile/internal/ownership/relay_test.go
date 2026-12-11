// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPointerRelay(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type Big [8192]byte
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
	if total==1376 && stack() {println("pass")}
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
			if !ok || len(value) != 2 || value[0] != "=" || len(fields) < 2 || fields[1] != "8192" {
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
		{"source_moved", "func main(){p:=new(int);q:=id(p);use(q);use(p)}", "live owner"},
		{"bind_stack_address", "func main(){var x int;q:=id(&x);use(q)}", "fresh owner"},
		{"bind_formal", "func f(p *int){q:=id(p);use(q)};func main(){}", "cannot move"},
		{"discard_fresh", "func main(){id(fresh())}", "borrow"},
		{"discard_new", "func main(){_=id(new(int))}", "borrow"},
		{"return_interior", "func f()*int{var x struct{n int};return id(&x.n)};func main(){}", "cannot return"},
		{"return_borrow", "func F(p *int)*int{return id(p)};func main(){}", "cannot return"},
		{"return_mixed", "func f(p *int,b bool)*int{if b{return p};return new(int)};func main(){}", "cannot return"},
		{"different_formals", "func f(p,q *int,b bool)*int{if b{return p};return q};func main(){}", "cannot return"},
		{"pinned_move", "func main(){p:=fresh();defer use(id(p));q:=id(p);use(q)}", "borrowed by defer"},
		{"overlap", "func main(){var x int;set(id(&x),&x)}", "overlapping exclusive"},
		{"arg_timing", "func main(){var x int;_=inspect(id(&x),inc(&x))}", "sibling computation"},
		{"capture_timing", "func main(){var x int;_=inspect(id(&x),func()int{x++;return x}())}", "sibling computation"},
		{"loop_backedge", "func main(){p:=fresh();for range 2 {q:=id(p);use(q)}}", "loop backedge"},
		{"indirect", "func main(){f:=id;var x int;use(f(&x))}", "ownership:"},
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
