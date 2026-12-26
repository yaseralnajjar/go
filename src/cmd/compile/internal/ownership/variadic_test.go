// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestVariadicArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Digits(a int, rest ...int)int {for _,v:=range rest {a=10*a+v};return a}
func Touch(s ...int) int {n:=0;for i:=range s{s[i]++;n+=s[i]};return n}
func Nil(s ...bool)bool{return s==nil && len(s)==0 && cap(s)==0}
`)
	write(t, dir, "main.go", `package main
import ("cmp";"example.org/check/leaf")
type Digit int16
func step(p *int,n int)int{*p=10 * *p+n; return n}
//go:noinline
func id(p *int)*int{return p}
//go:noinline
func inc(p *int)int{*p++;return *p}
//go:noinline
func pair(i,j int)int{return 10*i+j}
func copied()bool{
	var x,y int
	a:=leaf.Digits(0,*id(&x),inc(&x))
	b:=pair(*id(&y),inc(&y))
	return a==b && (a==1 || a==11)
}
func check(p *int,s ...bool){if s==nil{*p++}}
func deferred()(n int){defer check(&n);defer check(&n,nil...);return 0}
func count(s ...bool)int{n:=0;for _,v:=range s{if v{n++}};return n}
func main(){
	var state int
	if leaf.Digits(step(&state,1),step(&state,2),step(&state,3))!=123 || state!=123{return}
	if leaf.Digits(1,leaf.Digits(0,2),3)!=123{return}
	if !leaf.Nil() || !leaf.Nil(nil...) || count(true,false,true)!=2{return}
	var a [1]bool
	if leaf.Nil(a[:0]...){return}
	if !copied() || deferred()!=2{return}
	if cmp.Or(0,7)!=7 || cmp.Or[Digit](0,4)!=4 || cmp.Or[int]()!=0{return}
	local:=7
	for range 3{if leaf.Touch(local,local)!=16 || local!=7{return}}
	if func(xs ...int)int{return len(xs)+cap(xs)}(1,2,3)!=6{return}
	println("pass")
}
`)
	compareOutputs(t, dir, "pass\n")
}

// Fixed and packed operands use the same Go evaluation order. A step
// records its digit and returns it; a nested pack does the same recursively.
func TestVariadicCallOrder(t *testing.T) {
	dir := setup(t)
	var src, checks strings.Builder
	src.WriteString(`package main
func step(p *int, v int)int{*p=10 * *p+v;return v}
func digits(first int, tail ...int)int{for _,v:=range tail{first=10*first+v};return first}
`)
	for pattern := range 81 {
		var args []string
		trace, choices := 0, pattern
		for digit := 1; digit <= 4; digit++ {
			arg := fmt.Sprint(digit)
			switch choices % 3 {
			case 1, 2:
				arg = fmt.Sprintf("step(&state,%d)", digit)
				trace = 10*trace + digit
				if choices%3 == 2 {
					arg = "digits(0," + arg + ")"
				}
			}
			choices /= 3
			args = append(args, arg)
		}
		fmt.Fprintf(&src, "func c%d()bool{var state int;return digits(%s)==1234 && state==%d}\n", pattern, strings.Join(args, ","), trace)
		fmt.Fprintf(&checks, "if !c%d(){return}\n", pattern)
	}
	write(t, dir, "main.go", src.String()+"func main(){"+checks.String()+"println(\"pass\")}\n")
	compareOutputs(t, dir, "pass\n")
}

func TestVariadicPackRejections(t *testing.T) {
	dir := setup(t)
	const decls = `package main
func f(v ...int){}
func with(p *int, v ...int){}
func id(p *int)*int{return p}
func inc(p *int)int{*p++;return *p}
`
	for _, tc := range []struct{ name, code, diag string }{
		{"defer", "func main(){defer f(1,2)}", "immediate call"},
		{"nil_range_defer", "func main(){for range 2{defer f()}}", "scalar arguments"},
		{"range_defer", "func main(){for range 2{defer f(1,2)}}", "scalar arguments"},
		{"deferred_literal", "func main(){defer f([]int{1,2}...)}", "immediate call"},
		{"sparse_literal", "func main(){f([]int{100:2}...)}", "positional scalar"},
		{"moved_literal", "func main(){p:=new(int);q:=p;f([]int{*p,*q}...)}", "live owner"},
		{"moved", "func main(){p:=new(int);q:=p;f(*p,*q)}", "live owner"},
		{"nested_write", "func use(a,b *int){f(inc(a),*b)};func main(){var x int;use(&x,&x)}", "overlapping exclusive borrows"},
		{"relay_sibling", "func main(){var x int;with(id(&x),inc(&x))}", "sibling computation"},
		{"escaping_element", "func leak(s ...int)*int{return &s[0]};func main(){p:=leak(1);_=*p}", "cannot return"},
		{"escaping_slice", "func leak(s ...int)[]int{return s};func main(){_=leak(1)}", "cannot return a slice"},
		{"pointer_elements", "func ptrs(s ...*int){};func main(){var x int;ptrs(&x)}", "unsupported parameter"},
		{"indirect", "func main(){g:=f;fp:=&g;(*fp)(2)}", "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", decls+tc.code)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.diag) {
				t.Fatalf("want %q: %v\n%s", tc.diag, err, out)
			}
		})
	}
}

func TestVariadicPackPlacement(t *testing.T) {
	dir := setup(t)
	run, must := archiveCommands(t, dir)
	goTool := testenv.GoToolPath(t)
	// A checked caller needs both the callee’s ownership proof and stack
	// placement for the implicit backing array.
	write(t, dir, "caller.go", "package caller\nimport \"leaf\"\nfunc Pass(){leaf.Hold(1,2)}")
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	args := []string{"tool", "compile", "-complete", "-p", "caller", "-importcfg", "cfg", "-o", "caller.a"}
	for _, pragma := range []string{"", "//go:noinline\n"} {
		write(t, dir, "leaf.go", "package leaf\nvar saved []int\n"+pragma+"func Hold(s ...int){saved=s}")
		must(goTool, "tool", "compile", "-complete", "-p", "leaf", "-pack", "-o", "leaf.a", "leaf.go")
		must(goTool, append(args, "caller.go")...)
		checked := append(args, "-ownership", "caller.go")
		if out, err := run(goTool, checked...); err == nil || !strings.Contains(out, "missing ownership summary for Hold") {
			t.Fatalf("expected uncertified call rejection with pragma %q: %v\n%s", pragma, err, out)
		}
		write(t, dir, "leaf.go", "package leaf\n"+pragma+"func Hold(s ...int){}")
		must(goTool, "tool", "compile", "-ownership", "-complete", "-p", "leaf", "-pack", "-o", "leaf.a", "leaf.go")
		must(goTool, checked...)

		// Leave ownership export data intact, but give escape analysis an
		// unknown parameter tag. It must conservatively choose the heap.
		archive, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
		if err != nil {
			t.Fatal(err)
		}
		if bytes.Count(archive, []byte("esc:")) != 1 {
			t.Fatal("expected a unique escape tag")
		}
		write(t, dir, "leaf.a", string(bytes.Replace(archive, []byte("esc:"), []byte("xxxx"), 1)))
		if out, err := run(goTool, checked...); err == nil || !strings.Contains(out, "backing array requires heap allocation") {
			t.Fatalf("expected heap placement rejection with pragma %q: %v\n%s", pragma, err, out)
		}
	}
}

func TestVariadicPackStackBudget(t *testing.T) {
	dir := setup(t)
	const decls = `package main
func touch(s ...int)int{n:=0;for i:=range s{s[i]++;n+=s[i]};return n}
`
	args := func(n int) string { return strings.TrimSuffix(strings.Repeat("1,", n), ",") }
	write(t, dir, "main.go", fmt.Sprintf(decls+`func main(){for range 3 {if touch(%s)!=82{return}};println("pass")}`, args(41)))
	compareOutputs(t, dir, "pass\n")
	nested := "func nested(s ...int)int{n:=touch(" + args(60) + ");for _,v:=range s{n+=v};return n}\n"
	for _, tc := range []struct{ call, want string }{
		{"touch(" + args(100) + ")", "200"},
		{"nested(" + args(60) + ")", "180"},
	} {
		write(t, dir, "main.go", decls+nested+"func main(){if "+tc.call+"=="+tc.want+"{println(\"pass\")}}")
		compareOutputs(t, dir, "pass\n")
	}
	write(t, dir, "main.go", decls+"func main(){_=touch("+args(101)+")}")
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "pack exceeds the nosplit stack budget") {
		t.Fatalf("oversized argument pack: %v\n%s", err, out)
	}
}

func TestLiteralArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(n *int)int{*n++;return *n}
func touch(s []int)int{n:=0;for i:=range s{s[i]++;n=n*10+s[i]};return n}
func pack(s ...int)int{return touch(s)}
func main(){
	n:=0
	if touch([]int{next(&n),next(&n)})!=23 || n!=2{return}
	if pack([]int{3,4}...)!=45 || touch(nil)!=0{return}
	for range 4 {if touch([]int{4,5})!=56{return}}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}
