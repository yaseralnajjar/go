// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

func TestStoredLocalFunction(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func example(n int)int {
	f:=func(x int)int{return x*3+1}
	if n<0{return f(2)}
	return f(n)+f(f(n+2))
}
func main(){if example(3)==59 && example(-1)==7{println("ok")}}
`)
	compareOutputs(t, dir, "ok\n")
	out, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main.example$", filepath.Join(dir, "app")).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(out), "CALL main.example.func1(SB)"); count != 4 {
		t.Fatalf("direct calls = %d\n%s", count, out)
	}
}

func TestStoredLocalFunctionRejections(t *testing.T) {
	for _, tc := range []struct{ name, src, diagnostic string }{
		{"reassigned", "func main(){f:=func()int{return 1};f=func()int{return 2};_=f()}", "stored local closure may only be called directly"},
		{"copied", "func main(){f:=func()int{return 1};q:=f;_=q()}", "stored local closure may only be called directly"},
		{"address", "func main(){f:=func()int{return 1};p:=&f;_=(*p)()}", "cannot take the address of a stored local closure"},
		{"nil_compare", "func main(){f:=func()int{return 1};_=f!=nil}", "stored local closure may only be called directly"},
		{"returned", "func g()func()int{f:=func()int{return 1};return f};func main(){_=g()()}", "stored local closure may only be called directly"},
		{"captured", "func main(){f:=func()int{return 1};_=func()int{return f()}()}", "stored local closure cannot be captured"},
		{"defer", "func main(){f:=func(){};defer f()}", "stored local closure cannot be launched or deferred"},
		{"go", "func main(){f:=func(){};go f()}", "stored local closure cannot be launched or deferred"},
		{"nil_binding", "func main(){var f func()int;f=func()int{return 1};_=f()}", "calls must target a checked function directly"},
		{"if_init", "func main(){if f:=func()int{return 1};f()>0{_=f()}}", "calls must target a checked function directly"},
		{"generic_host", "func g[T ~int](x T)int{f:=func()int{return 1};return f()};func main(){_=g(1)}", "calls must target a checked function directly"},
		{"read_and_write", "func main(){x:=0;f:=func()int{x++;return x};_=x+f()}", "read of a closure capture is unordered with a call that writes it"},
		{"index_and_write", "func main(){var arr [4]int;x:=0;f:=func()int{x++;return x};arr[x]=f()}", "read of a closure capture is unordered with a call that writes it"},
		{"compound_and_write", "func main(){x:=0;f:=func()int{x++;return x};x+=f()}", "read of a closure capture is unordered with a call that writes it"},
		{"closure_argument_and_write", "func main(){x:=0;f:=func(k int)int{x+=k;return x};_=f(1)+f(x)}", "read of a closure capture is unordered with a call that writes it"},
		{"later_argument", "func id(x int)int{return x};func main(){x:=1;f:=func()int{x++;return x};_=f()+id(x)}", "read of a closure capture is unordered with a call that writes it"},
		{"nested_index", "func main(){var a [8]bool;x:=1;f:=func()int{x++;return x};a[x]=x>0 && f()>0}", "read of a closure capture is unordered with a call that writes it"},
		{"condition", "func main(){x:=0;f:=func()int{x++;return x};for x<f(){break}}", "read of a closure capture is unordered with a call that writes it"},
		{"multiple_assignment", "func main(){x:=1;f:=func()int{x++;return x};var a,b int;a,b=x,f();_=a+b}", "read of a closure capture is unordered with a call that writes it"},
		{"multiple_results", "func main(){x:=1;f:=func()(int,bool){return x,true};_,_=f()}", "requires value parameters and at most one scalar result"},
		{"defer_argument", "func use(int){};func main(){f:=func()int{return 1};defer use(f())}", "stored local closure cannot be launched or deferred"},
		{"range_result", "func main(){f:=func(yield func(int)bool){yield(1)};for v:=range f{_=v}}", "requires value parameters and at most one scalar result"},
		{"range_body_call", "func seq(yield func(int)bool){yield(1)};func main(){f:=func()int{return 2};for range seq{_=f()}}", "callback requires a direct function or a stable local binding"},
		{"range_body_definition", "func seq(yield func(int)bool){yield(1)};func main(){for range seq{f:=func()int{return 2};_=f()}}", "callback requires a direct function or a stable local binding"},
		{"generic_receiver", "type G[T ~int] int;func(g G[T])M()int{x:=1;f:=func()int{return x};return f()};func main(){_=G[int](1).M()}", "method call requires a direct checked value or pointer receiver"},
		{"implicit_list", "func main(){f:=func()int{return 0};f,b:=func()int{return 2},2;_=f()+b}", "stored local closure may only be called directly"},
		{"implicit_receive", "func main(){c:=make(chan func()int,1);f:=func()int{return 0};f=<-c;_=f()}", "stored local closure may only be called directly"},
		{"implicit_map", "func main(){m:=make(map[int]func()int);f:=func()int{return 0};f,ok:=m[0];if ok{_=f()}}", "stored local closure may only be called directly"},
		{"implicit_range", "func main(){fs:=[1]func()int{func()int{return 2}};f:=func()int{return 0};for _,f=range fs{_=f()}}", "stored local closure may only be called directly"},
		{"implicit_select", "func main(){c:=make(chan func()int,1);f:=func()int{return 0};select{case f=<-c:default:};_=f()}", "stored local closure may only be called directly"},
		{"address_of_capture", "func change(x *int){*x++};func main(){x:=1;f:=func()int{change(&x);return x};_=f()}", "requires frame-local value captures"},
		{"address_of_field", "func change(x *int){*x++};func main(){var p struct{x int};f:=func(){change(&p.x)};f()}", "requires frame-local value captures"},
		{"address_of_element", "func change(x *int){*x++};func main(){var p [2]int;f:=func(){change(&p[1])};f()}", "requires frame-local value captures"},
		{"unordered_field", "func main(){var p struct{x int};f:=func()int{p.x++;return p.x};_=p.x+f()}", "read of a closure capture is unordered"},
		{"unordered_element", "func main(){var p [2]int;f:=func()int{p[0]++;return p[0]};_=p[0]+f()}", "read of a closure capture is unordered"},
		{"unordered_dynamic", "func test(i int)int{var a [2]int;f:=func()int{a[i]++;return a[0]};return a[1]+f()};func main(){_=test(1)}", "read of a closure capture is unordered"},
		{"captured_result", "func g()(v int){f:=func(){v++};f();return};func main(){_=g()}", "requires frame-local value captures"},
		{"for_header_capture", "func main(){for i:=0;i<2;i++{f:=func()int{return i};_=f()}}", "requires frame-local value captures"},
		{"range_capture", "func main(){for i:=range 2{f:=func()int{i++;return i};_=f()}}", "requires frame-local value captures"},
		{"nested_literal", "func main(){x:=1;f:=func()int{return func()int{return x}()};_=f()}", "requires frame-local value captures"},
		{"pointer_write", "func main(){p:=new(int);f:=func(){*p=2};f()}", "requires a read-only scalar projection"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
				out, err := build(t, dir, append([]string{"-ownership"}, flags...)...)
				if err == nil || !strings.Contains(out, tc.diagnostic) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("checked %v: expected %q, got %v %s", flags, tc.diagnostic, err, out)
				}
			}
		})
	}
}

// Multiple local callbacks can refer to the same enclosing variable. A
// write changes that storage immediately, including before an early return.
func TestStoredScalarCaptures(t *testing.T) {
	dir := setup(t)
	write(t, dir, "helper/helper.go", `package helper
type N int
func(n N) Compute(limit int)int{
	a:=int(n);b:=10
	f:=func(x int)int{a+=x;if a>limit{return -1};b+=a;return b}
	get:=func()int{return b}
	first:=f(2);b=0;second:=f(100);a=f(1)
	return first*100+second*10+a+get()
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/helper"
func coupled(start int)int{
	total:=start
	add:=func(k int)int{total+=k;return total}
	read:=func()int{return total}
	first:=add(3);total=8;return first+read()+add(7)
}
func epoch(n int)int{
	sum:=0
	for i:=range n{
		local:=i;advance:=func()int{local++;return local}
		sum+=advance();local*=2;sum+=advance()
	}
	return sum
}
func nested()int{
	a:=2;next:=func(k int)int{a=a*10+k;return a}
	r:=next(next(3));return r+a
}
func param(v int)int{f:=func()int{v++;return v};v=12;return f()+f()}
func immutable(k int,b bool)int{f:=func(x int)int{return k+x};if b&&f(2)>5{return f(f(1))};return f(-2)}
func id(x int)int{return x}
func ordered()int{x:=1;bump:=func(k int)int{x+=k;return x};first:=id(x)+bump(3);return first+bump(x)+bump(1)}
func short(b bool)int{x:=7;f:=func()bool{x++;return true};if b&&f() && x==8{return x};return x*2}
func unused()int{x:=11;f:=func()int{x++;return x};if false{return f()};return x}
func shadow()int{k:=1;f:=func()int{k++;return k};{k:=8;return k+f()}}
func main(){if coupled(2)==28 && epoch(8)==116 && nested()==506 && param(2)==27 && immutable(4,true)==9 && immutable(4,false)==2 && shadow()==10 && ordered()==22 && short(true)==8 && short(false)==14 && unused()==11 && helper.N(1).Compute(50)==1289{println("ok")}}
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
		app := filepath.Join(dir, "app")
		obj, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main.param$", app).CombinedOutput()
		if err != nil || strings.Count(string(obj), "CALL main.param.func1(SB)") != 2 {
			t.Fatalf("direct calls %v: %v\n%s", flags, err, obj)
		}
	}
}

// The two closures in Run share their receiver’s frame-local accumulator.
// Compare repeated writes, reads and parameter changes with a scalar oracle.
func TestStoredClosureHistories(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Runner interface { Run(int) int }
type Add int
type Other int
func (n Add) Run(history int)int{
	state:=int(n)
	add:=func(x int)int{state+=x;return state}
	read:=func()int{return state}
	score:=0
	for j:=0;j<6;j++{
		op:=(history>>(2*j))&3
		if op==0{score+=add(j+1)}else if op==1{score+=read()}else if op==2{state=j;score+=state}else{score+=add(add(1))}
	}
	return score+state
}
func(n Other)Run(history int)int{return int(n)-history}
func check(h int)int{var r Runner=Add(9);if h<0{r=Other(5)};return r.Run(h)}
func main(){sum:=0;for h:=0;h<4096;h++{sum+=check(h)};if sum==`+strconv.Itoa(historySum())+` && check(-4)==9{println("ok")}}
`)
	for _, version := range []string{"1.21", "1.22"} {
		t.Run(version, func(t *testing.T) {
			write(t, dir, "go.mod", "module example.org/check\ngo "+version+"\n")
			compareOutputs(t, dir, "ok\n")
		})
	}
}

func historySum() int {
	total := 0
	for h := range 4096 {
		value := 9
		for step := range 6 {
			switch h >> (2 * step) & 3 {
			case 0:
				value += step + 1
			case 2:
				value = step
			case 3:
				value = 2 * (value + 1)
			}
			total += value
		}
		total += value
	}
	return total
}

// Captured parameters precede the explicit ones in the direct entry ABI.
// Keep a real array live across the write so the linker must count the frame.
func TestStoredClosureFrame(t *testing.T) {
	dir := setup(t)
	const program = `package main
type pad [WIDTH]byte
func set(p *pad,i int,v byte){p[i&7]=v}
func get(p *pad,i int)int{return int(p[i&7])}
func run(state int8, offset int)int{
	call:=func(a,b,c,d,e,f,g,h,i,j,k int)int{
		var p pad
		set(&p,k,byte(offset))
		state+=int8(a+2*b+3*c+4*d+5*e+6*f+7*g+8*h+9*i+10*j+11*k)
		return int(state)+get(&p,k)
	}
	v:=call(1,2,3,4,5,6,7,8,9,10,11)
	return 100*v+call(11,10,9,8,7,6,5,4,3,2,1)
}
func main(){if run(17,3)==1444{println("ok")}}
`
	// 506 and 286 are the two weighted sums. Accumulation takes place in int8.
	for _, width := range []int{8192, 32768, ownershipabi.MaxStackSize} {
		write(t, dir, "main.go", strings.ReplaceAll(program, "WIDTH", strconv.Itoa(width)))
		if width < ownershipabi.MaxStackSize {
			compareOutputs(t, dir, "ok\n")
			continue
		}
		out, err := build(t, dir, "-ownership")
		if err == nil || !strings.Contains(out, stackBudgetError("main")) || !strings.Contains(out, "main.run.func1") {
			t.Fatalf("oversized callback: %v\n%s", err, out)
		}
	}
}

func TestStoredClosureImportedHost(t *testing.T) {
	dir := setup(t)
	const pkg = `package accum
NOINLINE
func Sum(enabled bool, narrow int8, wide int64) int64 {
	add:=func(a,b,c,d,e,f,g,h,i,j,k int64)int64{
		if enabled{narrow+=int8(k)}
		wide+=a+2*b+3*c+4*d+5*e+6*f+7*g+8*h+9*i+10*j+11*k
		return wide+int64(narrow)
	}
	first:=add(1,2,3,4,5,6,7,8,9,10,11)
	narrow-=5
	return first+add(11,10,9,8,7,6,5,4,3,2,1)
}
func A()int64{return Sum(true,120,10000000000)}
func B()int64{return Sum(false,-120,-10000000000)}
`
	write(t, dir, "main.go", `package main
import "example.org/check/accum"
func main(){if accum.A()==20000001300 && accum.B()==-19999998947 && accum.Sum(true,2,0)==1320{println("ok")}}
`)
	for _, directive := range []string{"", "//go:noinline"} {
		write(t, dir, "accum/accum.go", strings.Replace(pkg, "NOINLINE", directive, 1))
		for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
			for _, mode := range [][]string{nil, {"-ownership"}} {
				if out, err := build(t, dir, append(mode, flags...)...); err != nil {
					t.Fatalf("build %s %v %v: %v %s", directive, flags, mode, err, out)
				}
				if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
					t.Fatalf("run %s %v %v: %v %q", directive, flags, mode, err, out)
				}
			}
			out, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^example.org/check/accum.Sum$", filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || strings.Count(string(out), "CALL example.org/check/accum.Sum.func1(SB)") != 2 {
				t.Fatalf("checked host %s %v: %v\n%s", directive, flags, err, out)
			}
		}
	}
}

func TestStoredClosureGenericImports(t *testing.T) {
	dir := setup(t)
	write(t, dir, "g/g.go", `package g
//go:noinline
func Host[T ~int64](v T) T{x:=v;bump:=func()T{x++;return x};return bump()+bump()}
`)
	write(t, dir, "client/client.go", `package client
import "example.org/check/g"
func Run()int64{return g.Host[int64](1)}`)
	write(t, dir, "main.go", `package main
import("example.org/check/g";"example.org/check/client")
func main(){if client.Run()==5 && g.Host[int64](1)==5{println("ok")}}`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("ordinary run: %v %s", err, out)
	}
	if err := os.Remove(app); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		flags      []string
		diagnostic string
	}{
		{[]string{"-ownership"}, "calls must target a checked function directly"},
		{[]string{"-gcflags=example.org/check/client=-ownership"}, "calls must target a checked function directly"},
		{[]string{"-gcflags=example.org/check/g=-ownership"}, "requires a checked main"},
		{[]string{"-gcflags=example.org/check=-ownership", "-gcflags=example.org/check/g=-ownership"}, "calls must target a checked function directly"},
	} {
		flags := tc.flags
		out, err := build(t, dir, flags...)
		if err == nil || !strings.Contains(out, tc.diagnostic) || strings.Contains(out, "internal compiler error") {
			t.Fatalf("%v: expected %q, got %v %s", flags, tc.diagnostic, err, out)
		}
		if _, err := os.Stat(app); !os.IsNotExist(err) {
			t.Fatalf("%v left an executable: %v", flags, err)
		}
	}
}

func TestStoredClosureDivide(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func host(d int64)int64{x:=int64(0);div:=func(n int64)int64{x+=n/d;return x};return div(1)+div(2)}
func main(){if host(1)==4{println("ok")}}
`)
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("ordinary run: %v %s", err, out)
	}
	if err := os.Remove(app); err != nil {
		t.Fatal(err)
	}
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		out, err := build(t, dir, append([]string{"-ownership"}, flags...)...)
		if err == nil || !strings.Contains(out, "runtime.panicdivide") {
			t.Fatalf("unproven divisor %v: %v %s", flags, err, out)
		}
		if _, err := os.Stat(app); !os.IsNotExist(err) {
			t.Fatalf("%v left an executable: %v", flags, err)
		}
	}
}
