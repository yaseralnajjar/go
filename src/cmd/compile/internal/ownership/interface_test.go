// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// The concrete receiver must be copied even if its source changes after
// the conversion. Each execution of the declaration makes a fresh copy.
func TestLocalScalarInterface(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type N int8
type Marker interface { Value(int)int; Yes()bool }
func(n N) Value(arg int) int { n++;return int(n)+arg }
func(n N) Yes()bool{return n>0}
func Read(k int8)int{n:=N(k);var x Marker=n;n=25;v:=x.Value(4);x=n;return v+x.Value(1)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next(p *int)int{*p++;return *p}
func score(n int)int{
	var s int
	for i:=range n{
		x:=leaf.Marker(leaf.N(i));a:=x.Value(next(&s));if a!=2*i+2{return -1}
		if x.Yes()!=(i>0){return -2}
		{var x leaf.Marker=leaf.N(127);if x.Value(0)!=-128{return -3}}
	}
	return s
}
func main(){if leaf.Read(3)==35 && score(30)==30{println("ok")}}
`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("build %v %v: %v %s", mode, flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("run %v %v: %v %q", mode, flags, err, out)
			}
		}
	}
}

func TestLocalScalarInterfaceRejections(t *testing.T) {
	const decl = "type N int;type I interface{M()int};func(n N) M()int{return int(n)}\n"
	for _, tc := range []struct{ name, code string }{
		{"zero", "func main(){var x I;x=N(1);_=x.M()}"},
		{"sometimes_unset", "func f(b bool)int{var x I;if b{x=N(1)};return x.M()};func main(){_=f(false)}"},
		{"nil", "func main(){var x I=N(1);x=nil;_=x.M()}"},
		{"copy", "func main(){var x I=N(1);y:=x;_=y.M()}"},
		{"addr", "func main(){var x I=N(1);p:=&x;_=(*p).M()}"},
		{"capture", "func main(){var x I=N(1);_=func()int{return x.M()}()}"},
		{"method_value", "func main(){var x I=N(1);f:=x.M;_=f()}"},
		{"defer", "func main(){var x I=N(1);defer x.M()}"},
		{"go", "func main(){var x I=N(1);go x.M()}"},
		{"assert", "func main(){var x I=N(1);_=x.(N)}"},
		{"compare", "func main(){var x I=N(1);_=x==nil}"},
		{"result", "func f()I{var x I=N(1);return x};func main(){_=f().M()}"},
		{"tagged_argument", "type K int;func(k K)M()int{return int(k)};func f(x I)int{return x.M()};func main(){var x I=N(1);x=K(2);_=f(x)}"},
		{"multi_assign", "func main(){var x I=N(1);n:=2;x,n=N(3),n;_=x.M()}"},
		{"pointer_payload", "func main(){n:=N(2);var x I=&n;_=x.M()}"},
		{"moved_payload", "func main(){p:=new(N);q:=p;c:=make(chan *N,1);c<-q;var x I=*p;_=x.M()}"},
		{"fifth_type", "type A int;type B int;type C int;type D int;func(A)M()int{return 1};func(B)M()int{return 2};func(C)M()int{return 3};func(D)M()int{return 4};func main(){var x I=N(0);x=A(0);x=B(0);x=C(0);x=D(0);_=x.M()}"},
		{"capture_after_join", "type A int;func(A)M()int{return 2};func main(){var x I=N(0);x=A(0);_=func()int{return x.M()}()}"},
		{"generic_nested_literal", "func f[T ~int](k T)int{return func(v int)int{var x I=N(v);return x.M()}(int(k))};func main(){_=f(1)}"},
		{"range_assign", "func main(){var v I=N(0);var arr [2]N;for _,v=range arr{_=v.M()}}"},
		{"map_range_assign", "func main(){var v I=N(0);m:=make(map[N]int);for v=range m{_=v.M()}}"},
		{"channel_range_assign", "func main(){var v I=N(0);c:=make(chan N);for v=range c{_=v.M()}}"},
		{"select_assign", "func main(){var v I=N(0);c:=make(chan N);select{case v=<-c:_=v.M();default:}}"},
		{"transitive_capture", "func main(){var v I=N(0);_=func()int{return func()int{return v.M()}()}()}"},
		{"range_func_capture", "func seq(y func(N)bool){y(2)};func main(){var v I=N(0);for k:=range seq{v=k;_=v.M()}}"},
		{"runtime_caller", "import \"runtime\"\ntype T int;func(T)M()int{_,_,n,_:=runtime.Caller(1);return n};func main(){var x I=T(1);_=x.M()}"},
		{"generic_variant", "type G[T ~int] int;func(n G[T])M()int{return int(n)};type Word int;func main(){var x I=G[int](1);x=G[Word](2);_=x.M()}"},
		{"complex", "type T complex64;func(T)M()int{return 1};func main(){var x I=T(0);_=x.M()}"},
		{"complex", "type T complex128;func(T)M()int{return 1};func main(){var x I=T(0);_=x.M()}"},
		{"string", "type T string;func(T)M()int{return 1};func main(){var x I=T(\"tag\");_=x.M()}"},
		{"generic_host", "func f[T ~int](k T)int{var x I=N(k);return x.M()};func main(){_=f(1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.code+"\n"+decl)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("checked: %v %s", err, out)
			}
		})
	}
}

// Compare the result for every six-step sequence of four possible assignments.
// A and B have identical representation but different methods. Keeping the
// binding unchanged on one branch exercises the tag across loop backedges.
func TestLocalScalarInterfaceDispatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "a/a.go", `package a
type N int64
func(n N) Val(k int)int{return int(n)*3+k}
func(n N) Yes()bool{return n>0}
func(n N) Mark(){println("a")}
`)
	write(t, dir, "b/b.go", `package b
type N int64
func(n N) Val(k int)int{return int(n)*5-k}
func(n N) Yes()bool{return n<0}
func(n N) Mark(){println("b")}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/a";"example.org/check/b")
type I interface{Val(int)int;Yes()bool;Mark()}
type C uint8
type D bool
type Alias=a.N
func(c C)Val(k int)int{return int(c)+1000+k}
func(c C)Yes()bool{return c!=0}
func(c C)Mark(){println("c")}
func(d D)Val(k int)int{if d{return 7+k};return -7+k}
func(d D)Yes()bool{return bool(d)}
func(d D)Mark(){println("d")}
func next(p *int,d int)int{*p=*p*10+d;return d}
//go:noinline
func apply(code int,mark bool)int{
	var x I=Alias(2);sum:=0
	for i:=range 6 {
		k:=code&3;code>>=2
		if k==1{x=b.N(-3)}else if k==2{x=C(255)}else if k==3{x=D(i%2==0)}
		sum=sum*3+x.Val(i)
		if i%2==1&&x.Yes(){sum++}
	}
	if mark{x.Mark()}
	return sum
}
func want(code int)int{
	v:=0;d:=false;sum:=0
	for i:=range 6{k:=code&3;code>>=2;if k!=0{v=k;if k==3{d=i%2==0}}
		sum*=3
		if v==0{sum+=6+i}else if v==1{sum+=-15-i}else if v==2{sum+=1255+i}else if d{sum+=7+i}else{sum+=-7+i}
		if i%2==1&&(v!=3 || d){sum++}
	};return sum
}
func ordered(p bool)int{s:=0;var x I=a.N(next(&s,1));if p{x=b.N(next(&s,2))};r:=next(&s,3)+x.Val(next(&s,4))+next(&s,5);return r*100000+s}
func main(){for i:=range 4096{if apply(i,i==0||i==1||i==2||i==3)!=want(i){return}}
	if ordered(false)==1500000+1345 && ordered(true)==1400000+12345{println("ok")}
}
`)
	const want = "a\nb\nc\nd\nok\n"
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("build %v %v: %v %s", mode, flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
				t.Fatalf("run %v %v: %v %q", mode, flags, err, out)
			}
		}
	}
}

// Inspect relocations before dead-code elimination. Type definitions can
// contain ordinary metadata, but dispatching code must only call the two
// concrete methods and the invalid-tag trap.
func TestLocalScalarInterfaceRelocations(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type I interface{value()int}
type A int
type B int
func(a A)value()int{return int(a)+1}
func(b B)value()int{return int(b)-1}
func pick(k int)int{var x I=A(k);if k>7{x=B(k)};return x.value()}
func main(){_=pick(4);_=pick(9)}
`)
	for _, flags := range [][]string{nil, {"-N", "-l"}} {
		args := []string{"tool", "compile", "-complete", "-ownership", "-p", "main", "-S", "-o", filepath.Join(dir, "main.o")}
		args = append(args, flags...)
		args = append(args, filepath.Join(dir, "main.go"))
		out, err := testenv.Command(t, testenv.GoToolPath(t), args...).CombinedOutput()
		if err != nil {
			t.Fatalf("compile: %v %s", err, out)
		}
		var host, helper []string
		var relocs *[]string
		for line := range strings.SplitSeq(string(out), "\n") {
			if line != "" && line[0] != '\t' {
				relocs = nil
				fields := strings.Fields(line)
				if len(fields) > 1 && fields[1] == "STEXT" {
					switch {
					case fields[0] == "main.pick":
						relocs = &host
					case strings.HasPrefix(fields[0], "main..ownershipDispatch.pick.value."):
						relocs = &helper
					}
				}
			}
			if relocs != nil && strings.HasPrefix(line, "\trel ") {
				if strings.Contains(line, "R_CALLIND") || strings.Contains(line, "R_USEIFACE") || strings.Contains(line, "go:itab.") {
					t.Fatalf("interface relocation: %s", line)
				}
				if before, after, ok := strings.Cut(line, "t=R_CALL "); ok && before != "" {
					*relocs = append(*relocs, strings.TrimSuffix(after, "+0"))
				}
			}
		}
		if len(host) != 1 || !strings.HasPrefix(host[0], "main..ownershipDispatch.pick.value.") {
			t.Fatalf("host targets: %v", host)
		}
		slices.Sort(helper)
		if !slices.Equal(helper, []string{"main.A.value", "main.B.value", "runtime.ownershipFatal"}) {
			t.Fatalf("dispatcher targets: %v", helper)
		}
	}
}

func TestLocalScalarInterfaceFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "types/types.go", `package types
type A uintptr
type B uintptr
type I interface{Value()int}
func(a A)Value()int{a++;return int(a)}
func(b B)Value()int{return 10*int(b)}
`)
	write(t, dir, "host/host.go", `package host
import t "example.org/check/types"
type Host int
func Fetch()t.A{return t.A(1)}
func F(b bool)int{var x t.I=t.A(1);if b{x=t.B(7)};return x.Value()}
func(Host) F(b bool)int{var x t.I=t.B(1);if b{x=t.A(7)};return x.Value()}
func Flow()int{
	var x t.I=t.A(1)
	x=t.B(x.Value())
	{var x t.I=t.B(x.Value());x=t.A(x.Value());if x.Value()!=201 || x.Value()!=201{return -1}}
	if x.Value()!=20{return -2}
	sum:=0
	for i:=range 3{sum+=x.Value();x=t.A(i)}
	i:=0
	for x=t.A(1);i<3;x=t.B(i){i++;if i==2{continue};sum+=x.Value()}
	return sum
}
func step(n *int)t.A{*n++;return t.A(*n)}
func Dead()int{n:=0;var x t.I=step(&n);x=t.B(step(&n));if false{return x.Value()};return n}
`)
	write(t, dir, "left/left.go", `package left
import "example.org/check/host"
func Score()int{return host.F(true)+host.Host(0).F(false)}
`)
	write(t, dir, "right/right.go", `package right
import "example.org/check/host"
func Score()int{return host.F(false)+host.Host(0).F(true)}
`)
	write(t, dir, "main.go", `package main
import("example.org/check/host";"example.org/check/left";"example.org/check/right")
func main(){if left.Score()==80 && right.Score()==10 && host.F(false)==2 && host.F(true)==70 && host.Host(0).F(false)==10 && host.Host(0).F(true)==8 && host.Flow()==45 && host.Dead()==2{println("ok")}}
`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("build %v %v: %v %s", mode, flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("run %v %v: %v %q", mode, flags, err, out)
			}
		}
	}
	write(t, dir, "main.go", `package main
import "example.org/check/host"
type Local int
func(Local)Value()int{return 2}
type I interface{Value()int}
func pick(b bool)int{var x I=Local(0);if b{x=host.Fetch()};return x.Value()}
func main(){_=pick(true)}
`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary indirect import: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "direct checked value or pointer receiver") {
		t.Fatalf("indirect method: %v %s", err, out)
	}

}

func TestInterfaceBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type reader interface { Sum([]byte,[]byte,*int)int }
type A int
type B int
func (n A)Sum(a,b []byte,p *int)int{if len(a)>0&&len(b)>0{return int(a[0])+int(b[0])+*p+int(n)};return -1}
func (n B)Sum(a,b []byte,p *int)int{if len(a)>0&&len(b)>0{return int(a[0])+int(b[0])+*p-int(n)};return -1}
func read(swap bool)int{
	var r reader=A(3)
	if swap{r=B(3)}
	s:=[]byte{9}
	p:=new(int)
	*p=12
	return r.Sum(s,s,p)
}
func main(){if read(false)==33&&read(true)==27{println("ok")}}
`)
	checkProfiles(t, dir, "ok\n")
}

func TestInterfaceBorrowEffects(t *testing.T) {
	dir := setup(t)
	const source = `package main
type op interface { Apply([]byte,[]byte) }
type A int
type B int
func (A)Apply(a,b []byte){}
func (B)Apply(a,b []byte){if len(a)>0&&len(b)>0{a[0]=b[0]}}
func run(write bool)int{
	var f op=A(1)
	if write{f=B(1)}
	x:=[]byte{1}
	y:=[]byte{2}
	f.Apply(x,y)
	return int(x[0])+int(y[0])
}
func main(){if run(false)==3&&run(true)==4{println("ok")}}
`
	write(t, dir, "main.go", source)
	checkProfiles(t, dir, "ok\n")
	write(t, dir, "main.go", strings.Replace(source, "f.Apply(x,y)", "f.Apply(x,x)", 1))
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
		t.Fatalf("expected overlap: %v %s", err, out)
	}
}
