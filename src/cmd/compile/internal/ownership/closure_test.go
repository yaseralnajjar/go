// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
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
	for _, tc := range []struct{ name, src string }{
		{"reassigned", "func main(){f:=func()int{return 1};f=func()int{return 2};_=f()}"},
		{"copied", "func main(){f:=func()int{return 1};q:=f;_=q()}"},
		{"address", "func main(){f:=func()int{return 1};p:=&f;_=(*p)()}"},
		{"nil_compare", "func main(){f:=func()int{return 1};_=f!=nil}"},
		{"returned", "func g()func()int{f:=func()int{return 1};return f};func main(){_=g()()}"},
		{"captured", "func main(){f:=func()int{return 1};_=func()int{return f()}()}"},
		{"defer", "func main(){f:=func(){};defer f()}"},
		{"go", "func main(){f:=func(){};go f()}"},
		{"nil_binding", "func main(){var f func()int;f=func()int{return 1};_=f()}"},
		{"if_init", "func main(){if f:=func()int{return 1};f()>0{_=f()}}"},
		{"generic_host", "func g[T ~int](x T)int{f:=func()int{return 1};return f()};func main(){_=g(1)}"},
		{"read_and_write", "func main(){x:=0;f:=func()int{x++;return x};_=x+f()}"},
		{"index_and_write", "func main(){var arr [4]int;x:=0;f:=func()int{x++;return x};arr[x]=f()}"},
		{"compound_and_write", "func main(){x:=0;f:=func()int{x++;return x};x+=f()}"},
		{"closure_argument_and_write", "func main(){x:=0;f:=func(k int)int{x+=k;return x};_=f(1)+f(x)}"},
		{"address_of_capture", "func change(x *int){*x++};func main(){x:=1;f:=func()int{change(&x);return x};_=f()}"},
		{"captured_result", "func g()(v int){f:=func(){v++};f();return};func main(){_=g()}"},
		{"for_header_capture", "func main(){for i:=0;i<2;i++{f:=func()int{return i};_=f()}}"},
		{"range_capture", "func main(){for i:=range 2{f:=func()int{i++;return i};_=f()}}"},
		{"nested_literal", "func main(){x:=1;f:=func()int{return func()int{return x}()};_=f()}"},
		{"pointer_capture", "func main(){p:=new(int);f:=func()int{return *p};_=f()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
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
	for _, width := range []int{8192, 32768} {
		write(t, dir, "main.go", strings.ReplaceAll(program, "WIDTH", strconv.Itoa(width)))
		if width == 8192 {
			compareOutputs(t, dir, "ok\n")
			continue
		}
		out, err := build(t, dir, "-ownership")
		if err == nil || !strings.Contains(out, "exceeds the 16384-byte main stack") || !strings.Contains(out, "main.run.func1") {
			t.Fatalf("oversized callback: %v\n%s", err, out)
		}
	}
}
