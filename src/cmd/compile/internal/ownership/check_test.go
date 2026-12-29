// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"debug/elf"
	"fmt"
	"go/importer"
	"go/token"
	"internal/testenv"
	"io"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"testing"
)

func setup(t testing.TB) string {
	t.Helper()
	testenv.MustHaveGoBuild(t)
	if runtime.GOOS != "linux" || runtime.GOARCH != "amd64" {
		t.Skip("ownership runtime requires linux/amd64")
	}
	dir := t.TempDir()
	write(t, dir, "go.mod", "module example.org/check\ngo 1.27\n")
	return dir
}

func write(t testing.TB, dir, name, data string) {
	t.Helper()
	path := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(path), 0777); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0666); err != nil {
		t.Fatal(err)
	}
}

func build(t testing.TB, dir string, args ...string) (string, error) {
	t.Helper()
	return buildAMD64(t, dir, "v1", args...)
}

func buildAMD64(t testing.TB, dir, level string, args ...string) (string, error) {
	t.Helper()
	cmd := testenv.Command(t, testenv.GoToolPath(t), append([]string{"build", "-buildvcs=false", "-o", "app"}, args...)...)
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "GOAMD64="+level, "GOFLAGS=", "CGO_ENABLED=0", "GOWORK=off")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

func TestOwnershipProgram(t *testing.T) {
	dir := setup(t)
	write(t, dir, "data/data.go", `package data
type Pair struct { X, Y int }
func Fresh(i int) *Pair {
	p := new(Pair)
	p.X = i
	p.Y = i+1
	q := p
	return q
}
func Sum(p *Pair) int { return p.X+p.Y }
`)
	write(t, dir, "main.go", `package main
import "example.org/check/data"
import "cmp"
func choose(i int) *data.Pair {
	first := data.Fresh(i)
	second := data.Fresh(i+1)
	if i == 0 { return first }
	return second
}
func accumulate(v []int) int {
	sum := 0
	for i := range v {
		p := choose(i)
		if i == 3 { break }
		if i == 1 { continue }
		v[i] = data.Sum(p)
		sum += v[i]
	}
	return sum
}
func add[T ~int](a, b T) T { return a+b }
func runClosure() int {
	x := 3
	p := new(int)
	*p = 2
	func() { x += *p; *p = 5 }()
	return add(x,*p)
}
func shadow(i int) int {
	p := data.Fresh(1)
	if i > 0 {
		p := data.Fresh(i)
		q := p
		if q.X > 10 { return q.X }
	}
	return p.X
}
func early() int {
	p := choose(2)
	return data.Sum(p)
}
func main() {
	s := make([]int,8)
	var a [8]int
	if accumulate(s) == 8 && accumulate(a[:]) == 8 && early() == 7 && s[2] == 7 && a[1] == 0 && runClosure() == 10 && cmp.Or(s...) == 1 && shadow(4)==1 && shadow(11)==11 { println("pass") }
}
`)
	for buildIndex, flag := range []string{"-ownership", "", "-ownership"} { // exercise build cache transitions
		var args []string
		if flag != "" {
			args = append(args, flag)
		}
		out, err := build(t, dir, args...)
		if err != nil {
			t.Fatalf("build %q: %v\n%s", flag, err, out)
		}
		app := filepath.Join(dir, "app")
		binary, err := elf.Open(app)
		if err != nil {
			t.Fatal(err)
		}
		syms, err := binary.Symbols()
		binary.Close()
		if err != nil {
			t.Fatal(err)
		}
		names := make(map[string]bool)
		for _, sym := range syms {
			names[sym.Name] = true
		}
		for _, name := range []string{"runtime.gcStart", "runtime.main", "runtime.mallocgc"} {
			if names[name] != (flag == "") {
				t.Fatalf("build %q: unexpected presence of %s: %v", flag, name, names[name])
			}
		}
		for _, name := range []string{"runtime.ownershipAlloc", "runtime.ownershipFree", "_rt0_amd64_linux_ownership"} {
			if names[name] != (flag != "") {
				t.Fatalf("build %q: unexpected presence of %s: %v", flag, name, names[name])
			}
		}
		if buildIndex == 0 {
			dump, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^runtime.ownership(Alloc|Free)$", app).CombinedOutput()
			if err != nil {
				t.Fatalf("disassemble allocator: %v\n%s", err, dump)
			}
			for _, sym := range []string{"runtime.ownershipAlloc", "runtime.ownershipFree"} {
				_, body, found := strings.Cut(string(dump), "TEXT "+sym+"(SB)")
				body, _, _ = strings.Cut(body, "\nTEXT ")
				if !found || !strings.Contains(body, "LOCK CMPXCHG") {
					t.Fatalf("missing atomic bitmap update in %s:\n%s", sym, body)
				}
			}
			for sym := range names {
				if strings.HasPrefix(sym, "runtime.morestack") || sym == "runtime.newobject" || strings.HasPrefix(sym, "runtime.Ownership") {
					t.Fatalf("unexpected freestanding symbol %s", sym)
				}
			}
		}
		cmd := testenv.Command(t, app)
		cmd.Env = append(cmd.Environ(), "GOGC=1", "GOMEMLIMIT=1MiB")
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %q: %v, %q", flag, err, out)
		}
	}
	// A checked package cannot consume ordinary import data, even when
	// the only import is blank and no call site survives dead-code removal.
	for _, flags := range []string{"-gcflags=-ownership", "-gcflags=example.org/check/data=-ownership"} {
		out, err := build(t, dir, flags)
		if err == nil || !strings.Contains(out, "ownership:") {
			t.Fatalf("mixed build %s: %v\n%s", flags, err, out)
		}
	}
	write(t, dir, "main.go", "package main\nimport _ \"example.org/check/data\"\nfunc main() {}")
	if out, err := build(t, dir, "-gcflags=-ownership"); err == nil || !strings.Contains(out, "requires checked import") {
		t.Fatalf("blank mixed import: %v\n%s", err, out)
	}
}

func TestRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, code, message string }{
		{"print_move", "func main(){p:=new(int);q:=p;c:=make(chan *int,1);c<-q;println(true,*p)}", "live owner"},
		{"print_deferred_move", "func main(){p:=new(int);q:=p;c:=make(chan *int,1);c<-q;defer print(true,*p)}", "live owner"},
		{"print_pointer", "func main(){x:=0;println(1,&x)}", "print requires"},
		{"print_float", "func main(){println(1,float64(1))}", "print requires"},
		{"print_slice", "func main(){s:=make([]int,3);defer println(s,1)}", "print requires"},
		{"print_deferred_string", "func f(s string){v:=s+s;defer println(1,v)};func main(){f(\"a\")}", "ownership:"},
		{"print_deferred_view", "func f(s string){v:=s+s;defer println(1,v[:])};func main(){f(\"a\")}", "ownership:"},
		{"print_deferred_relay", "func relay(s string)string{return s};func run(s string){v:=s+s;defer println(1,relay(v))};func main(){run(\"a\")}", "ownership:"},
		{"print_short_concat", "func run(s string){v:=s+\"!\";println(1,v[:2])};func main(){run(\"\")}", "ownership:"},
		{"print_past_end", "func f(i int){s:=make([]int,3);println(true,s[i])};func main(){f(4)}", "ownership:"},
		{"print_defer_budget", "func main(){for i:=range 64 {defer println(i,i)}}", "stack budget"},
		{"use_after_move", "func main(){ p:=new(int); q:=p; *q=1; c:=make(chan *int,1); c<-q; *p=2 }", "live owner"},
		{"move_twice", "func main(){ p:=new(int); q:=p; r:=p; *q=1; *r=2 }", "cannot move"},
		{"conditional_use", "func f(b bool){ p:=new(int); if b { q:=p; *q=1; c:=make(chan *int,1); c<-q }; *p=2 }; func main(){f(true)}", "live owner"},
		{"conditional_move_twice", "func f(b bool){ p:=new(int); if b { q:=p; *q=1; c:=make(chan *int,1); c<-q }; r:=p; *r=3 }; func main(){}", "cannot move"},
		{"conditional_return", "func cell()*int{return new(int)};func f(b bool)*int{p:=cell();if b {q:=p;*q=2;c:=make(chan *int,1);c<-q};return p};func main(){}", "cannot return"},
		{"loop_move", "func f(n int){p:=new(int);for i:=0;i<n;i++ {q:=p;*q=i;c:=make(chan *int,1);c<-q}};func main(){f(2)}", "loop backedge"},
		{"exported_mixed_borrow_result", "func F(p,q *int)*int{*p++;if *p<0{return q};return p}; func main(){}", "cannot return"},
		{"return_stack", "func f()*int{var x int; return &x}; func main(){}", "cannot return"},
		{"move_borrow", "func f(p *int){q:=p; *q=1;c:=make(chan *int,1);c<-q}; func main(){}", "cannot move"},
		{"captured_borrow", "func f(p *int){ func(q *int){*p = *q}(p) }; func main(){}", "overlapping"},
		{"moved_capture", "func main(){p:=new(int); q:=p; func(){*p=1}(); *q=2}", "live owner"},
		{"duplicate_borrow", "func f(a,b *int){*a=*b}; func main(){var x int; f(&x,&x)}", "overlapping"},
		{"slice_overlap", "func f(a,b []int){for i:=range a {a[i]++}}; func main(){var x [8]int; f(x[:4],x[2:])}", "overlapping"},
		{"field_overlap", "type S struct{a,b int}; func f(a,b *int){*a=*b}; func main(){p:=new(S); f(&p.a,&p.a)}", "overlapping"},
		{"whole_and_field", "type S struct{x int}; func both(p *S,x *int){*x=p.x};func main(){p:=new(S);both(p,&p.x)}", "overlapping"},
		{"dynamic_projection", "type S struct{x,y int};func set(p,q *int){*p=*q};func f(i int){var a [2]S;set(&a[i].x,&a[0].x)};func main(){f(0)}", "overlapping"},
		{"zero_size_fields", "type Z struct{};type S struct{x Z;y int};func f(p *Z,q *int){*q=2};func main(){var s S; f(&s.x,&s.y)}", "overlapping"},
		{"capture_and_field", "type S struct{x,y int};func main(){p:=new(S);func(q *int){p.x=*q}(&p.y)}", "overlapping"},
		{"partial_slice_capacity", "func f(s []int,p *int){*p=len(s)};func main(){var a [8]int;f(a[2:2:6],&a[5])}", "overlapping"},
		{"nested_slice", "func f(p,q *int){*p=*q};func main(){var a [8]int;f(&a[2:4:5][1],&a[3])}", "overlapping"},
		{"slice_unknown_offset", "func f(p,q *int){*p=*q}; func g(s []int,i int){f(&s[i:][0],&s[1])};func main(){}", "overlapping"},
		{"forwarded_write", "func f(p,q *int){g(q)};func g(x *int){h(x)};func h(x *int){*x=1};func main(){x:=1;f(&x,&x)}", "overlapping"},
		{"range_target", "func f(p,q *int){for *p=range 1 {}};func main(){x:=1;f(&x,&x)}", "overlapping"},
		{"captured_write", "func f(p,q *int){func(){*p=3}()};func main(){x:=1;f(&x,&x)}", "overlapping"},
		{"slice_forwarded_write", "func f(a,b []int){g(b)};func g(s []int){for i:=range s {s[i]=2}};func main(){a:=make([]int,2);f(a,a)}", "overlapping"},
		{"dropped_result_in_post", "func f()*int{return new(int)}; func main(){for i:=0;i<1;f(){i++}}", "discarded owner"},
		{"zero_size", "func f()*struct{}{return new(struct{})}; func main(){}", "zero-sized"},
		{"nil_binding", "func main(){var p *int; *p=3}", "pointer binding"},
		{"unchecked_index", "func f(i int,s []int)int{return s[i]}; func main(){a:=make([]int,1); _=f(2,a)}", "ownership:"},
		{"unchecked_shift", "func f(i int)int{return 1<<i}; func main(){_=f(-1)}", "ownership:"},
		{"implicit_heap", "func use(a *[16<<20]byte){a[1]=2}; func main(){var a [16<<20]byte; use(&a)}", "ownership:"},
		{"slice_return", "func f(s []int,i int)[]int{return s[:i]}; func main(){}", "slice borrow"},
		{"addressed_initializer", "func initValue() int {return 5}; var X = initValue(); func main(){p:=&X;_=*p}", "package variable X of type int"},
		{"global", "var p *int; func main(){p=new(int)}", "package variable p of type *int"},
		{"init", "func init(){panic(1)}; func main(){}", "ownership:"},
		{"go", "func f(i int){}; func main(){go f(1); f(2)}", "unsupported for this worker signature"},
		{"blocking_channel", "func main(){c:=make(chan int,1); c<-1;c<-2}", "channel send may block"},
		{"map", "func main(){m:=make(map[string][]int); m[\"a\"]=nil}", "ownership:"},
		{"interface_escape", "func f(x any)any{return x}; func main(){_ = f(1)}", "ownership:"},
		{"escaping_closure", "func counter()func(){x:=1; return func(){x++}}; func main(){counter()()}", "ownership:"},
		{"panic", "func main(){panic(1)}", "ownership:"},
		{"loop_defer", "func f(){}; func main(){for i:=0;i<2;i++ {defer f()}}", "outside a loop"},
		{"range_defer_too_large", "func main(){for range 65 {defer println(\"x\")}}", "constant bound"},
		{"range_defer_wide", "func main(){for range uint64(1<<63+3){defer println(\"x\")}}", "constant bound"},
		{"range_defer_unknown", "func run(n int){for range n {defer println(\"x\")}};func main(){}", "constant bound"},
		{"range_defer_nested", "func main(){for range 2 {for range 2 {defer println(\"x\")}}}", "constant bound"},
		{"range_defer_pointer", "func use(p *int){};func main(){for i:=range 3 {defer use(&i)}}", "scalar arguments"},
		{"defer_goto_back", "func f(i int){}; func main(){i:=0; L: defer f(i);i++;if i<3 {goto L}}", "unsupported branch"},
		{"range_defer_goto_within", "func f(i int){};func main(){for i:=range 2 {L: defer f(i);if i==1 {goto L}}}", "unsupported branch"},
		{"range_defer_goto_region", "func f(i int){};func main(){i:=0;L: for j:=range 2 {defer f(j)};i++;if i<2 {goto L}}", "unsupported branch"},
		{"range_defer_func_value", "func f(i int){};func main(){g:=f;fp:=&g;for i:=range 2 {defer (*fp)(i)}}", "named function"},
		{"range_defer_literal", "func main(){for i:=range 2 {defer func(n int){}(i)}}", "named function"},
		{"range_defer_method_value", "type T int;func (t T) F(){};func main(){var t T;g:=t.F;for range 2 {defer g()}}", "named function"},
		{"range_defer_indirect_recursion", "var g func();func loop(){g()};func main(){g=loop;for range 2 {defer g()}}", "package variable g of type func()"},
		{"range_defer_nil", "func f(p *int)int{return *p};func report(n int){};func main(){for range 2 {defer report(f(nil))}}", "borrow"},
		{"range_defer_unsafe", "import \"unsafe\";func f(n uintptr){};func main(){var x int;for range 2 {defer f(uintptr(unsafe.Pointer(&x)))}}", "unsafe"},
		{"range_defer_interface", "func f(n any){};func main(){for i:=range 2 {defer f(i)}}", "ownership:"},
		{"range_defer_variadic", "func f(n ...int){};func main(){for i:=range 2 {defer f(i,i)}}", "ownership:"},
		{"range_defer_goexit", "import \"runtime\";func main(){for range 2 {defer runtime.Goexit()}}", "unsupported"},
		{"range_defer_method", "type T int;func (p *T) write(){};func main(){var v T;for range 2 {defer v.write()}}", "ownership:"},
		{"range_defer_recursion", "func again(n int){if n>0 {again(n)}};func main(){for range 2 {defer again(20)}}", "infinite cycle"},
		{"range_defer_result", "func cell()*int{return new(int)};func main(){for range 2 {defer cell()}}", "discarded owner"},
		{"range_defer_division", "func use(x int){};func f(n int){for range 2 {defer use(3/n)}};func main(){f(1)}", "panicdivide"},
		{"range_defer_budget", "func use(n int){};func main(){for i:=range 8 {" + strings.Repeat("defer use(i);", 14) + "}}", "stack budget"},
		{"deferred_move", "func use(p *int){*p=1};func main(){p:=new(int);defer use(p);q:=p;*q=2}", "borrowed by defer"},
		{"deferred_then_move", "func use(p *int){*p++}; func f(b bool){p:=new(int);if b {defer use(p)};q:=p;*q=2};func main(){}", "borrowed by defer"},
		{"deferred_else_move", "func use(p *int){*p++}; func f(b bool){p:=new(int);if b {} else {defer use(p)};q:=p;*q=2};func main(){}", "borrowed by defer"},
		{"deferred_write_alias", "func change(p,q *int){*p=*q};func main(){var x int; defer change(&x,&x)}", "overlapping"},
		{"deferred_view_move", "func use(s []int){if len(s)>0{s[0]++}};func a()*[2]int{return new([2]int)};func move()*[2]int{p:=a();defer use((*p)[:]);q:=p;return q};func main(){_=move()}", "borrowed by defer"},
		{"deferred_inner_owner", "func cell()*int{return new(int)};func use(p *int){*p=1};func main(){if true {p:=cell();defer use(p)}}", "outlive"},
		{"deferred_division_panic", "func divide(n int)int{return 10/n};func f(n int){defer divide(n)};func main(){f(2)}", "runtime.panicdivide"},
		{"deferred_bounds_panic", "func at(s []int,i int)int{return s[i]};func main(){var a [3]int;defer at(a[:],1)}", "runtime.panicBounds"},
		{"deferred_recover", "func main(){defer recover()}", "unsupported deferred call"},
		{"deferred_result", "func cell()*int{return new(int)};func main(){defer cell()}", "discarded owner"},
		{"deferred_nested_closure", "func main(){x:=1;defer func(){func(){x++}()}()}", "named function"},
		{"unsafe", "import \"unsafe\"; func main(){_=unsafe.Sizeof(1)}", "unsupported"},
		{"runtime", "import \"runtime\"; func main(){runtime.GC()}", "unsupported"},
		{"recursion", "func f(x int)int{if x==0{return 0};return x-f(x-1)};func main(){_=f(-3)}", "infinite cycle"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\n"+tc.code+"\n")
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, tc.message) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want rejection containing %q: %v\n%s", tc.message, err, out)
			}
		})
	}
	write(t, dir, "main.go", "package main\nfunc main(){}")
	for _, flags := range [][]string{{"-ownership", "-gcflags=-B"}, {"-ownership", "-buildmode=pie"}, {"-ownership", "-cover"}, {"-ownership", "-ldflags=-E=main.main"}} {
		out, err := build(t, dir, flags...)
		if err == nil || !strings.Contains(out, "ownership") {
			t.Fatalf("%v: %v\n%s", flags, err, out)
		}
	}
}

// Enumerate every constant two- and three-index slice of a three-element
// array. Compare compiler diagnostics with the set of writable elements.
// In particular, equal lengths alone say nothing about borrow overlap.
func TestSliceBorrowPairs(t *testing.T) {
	dir := setup(t)
	type window struct {
		expr             string
		low, capacityEnd int
	}
	var windows []window
	const size = 3
	for low := 0; low <= size; low++ {
		for high := low; high <= size; high++ {
			windows = append(windows, window{fmt.Sprintf("a[%d:%d]", low, high), low, size})
			for max := high; max <= size; max++ {
				windows = append(windows, window{fmt.Sprintf("a[%d:%d:%d]", low, high, max), low, max})
			}
		}
	}
	var src strings.Builder
	src.WriteString("package main\nfunc pair(x,y []byte){for i:=range x {x[i]++}}\nfunc main(){var a [3]byte\n")
	want := make(map[string]bool)
	for _, x := range windows {
		for _, y := range windows {
			line := len(want) + 4
			overlap := false
			for i := 0; i < size; i++ {
				if x.low <= i && i < x.capacityEnd && y.low <= i && i < y.capacityEnd {
					overlap = true
				}
			}
			want[fmt.Sprintf("pairs.go:%d", line)] = overlap
			fmt.Fprintf(&src, "pair(%s,%s)\n", x.expr, y.expr)
		}
	}
	src.WriteString("}\n")
	write(t, dir, "pairs.go", src.String())
	checkDiagnostics(t, dir, want, "overlapping exclusive borrows")
}

// Compare the compiler's diagnostics against an independent expectation for
// each generated source line. A crash or an unrelated diagnostic fails too.
func checkDiagnostics(t *testing.T, dir string, want map[string]bool, message string) {
	t.Helper()
	out, err := build(t, dir, "-ownership", "-gcflags=-e")
	if err == nil {
		t.Fatal("expected compiler diagnostics")
	}
	for _, line := range strings.Split(out, "\n") {
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		file, rest, ok := strings.Cut(line, ":")
		number, _, _ := strings.Cut(rest, ":")
		key := filepath.Base(file) + ":" + number
		if !ok || !want[key] || !strings.Contains(line, message) {
			t.Fatalf("unexpected diagnostic: %s", line)
		}
		delete(want, key)
	}
	for pos, rejected := range want {
		if rejected {
			t.Fatalf("missing diagnostic at %s", pos)
		}
	}
}

// Each branch either retains the owner, consumes it, or exits the function.
// Test the join of every pair against the set of paths reaching the use.
func TestMoveJoins(t *testing.T) {
	for _, use := range []struct {
		name, init, result, use, exit, diagnostic string
	}{
		{"stack_read", "new(int)", "int", "return *p", "return 0", "live owner"},
		{"heap_borrow", "cell()", "int", "return read(p)", "return 0", "live owner"},
		{"heap_return", "cell()", "*int", "return p", "return new(int)", "cannot return"},
	} {
		t.Run(use.name, func(t *testing.T) {
			dir := setup(t)
			arms := []struct {
				code             string
				reaches, retains bool
			}{
				{"", true, true},
				{"q:=p; *q=1", true, false},
				{use.exit, false, false},
				{"q:=p; *q=1; " + use.exit, false, false},
				{"if c {q:=p; *q=1}", true, false},
				{"if c {q:=p; *q=1; " + use.exit + "}", true, true},
				{"if c {" + use.exit + "}; q:=p; *q=1", true, false},
			}
			var src strings.Builder
			src.WriteString("package main\nfunc cell()*int{return new(int)}\nfunc read(p *int)int{return *p}\nfunc main(){}\n")
			want := make(map[string]bool)
			for _, left := range arms {
				for _, right := range arms {
					if !left.reaches && !right.reaches {
						continue
					}
					line := len(want) + 5
					want[fmt.Sprintf("joins.go:%d", line)] = left.reaches && !left.retains || right.reaches && !right.retains
					fmt.Fprintf(&src, "func f%d(b,c bool)%s {p:=%s; if b {%s} else {%s}; %s}\n",
						line, use.result, use.init, left.code, right.code, use.use)
				}
			}
			for _, variant := range []string{"borrow", "assignment", "relay"} {
				t.Run(variant, func(t *testing.T) {
					code := src.String()
					if variant == "assignment" {
						// Sending q consumes it, so the copy is a transfer.
						code = strings.ReplaceAll(code, "*q=1", "*q=1; ch:=make(chan *int,1); ch<-q")
					}
					if variant == "relay" {
						code = strings.ReplaceAll(code, "q:=p;", "q:=identity(p);") +
							"func identity(p *int)*int{return p}\n"
					}
					write(t, dir, "joins.go", code)
					if variant == "borrow" {
						if out, err := build(t, dir, "-ownership"); err != nil {
							t.Fatalf("reborrow: %v\n%s", err, out)
						}
						return
					}
					checkDiagnostics(t, dir, maps.Clone(want), use.diagnostic)
				})
			}
		})
	}
}

func TestDisjointBorrows(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

type Pair struct{ left, right int }
type Box struct {
	row  [2]Pair
	tail int
}

func set(a, b *int) { *a = 11; *b = 23 }
func fill(a, b []int) {
	for i := range a {
		a[i] = 2
	}
	for i := range b {
		b[i] = 3
	}
}
func read(p, q *int) int { return *p + *q }
func forward(p, q *int) int { return read(q,p) }
func count(a,b []int) int { return len(a)+len(b) }

func check(p *Box) bool {
	set(&p.row[0].left, &p.row[0].right)
	set(&p.row[1].left, &p.tail)
	return p.row[0].left == 11 && p.row[0].right == 23 && p.row[1].left == 11 && p.tail == 23
}
func main() {
	var box Box
	var a [8]int
	fill(a[:4:4], a[4:])
	set(&a[1:4:4][1], &a[3])
	s := make([]int, 4)
	fill(s[:2:2], s[2:])
	fill(s[1:1:1], s)
	if check(&box) && forward(&box.tail,&box.tail)==46 && count(s,s)==8 && a[0] == 2 && a[2] == 11 && a[3] == 23 && a[4] == 3 && s[1] == 3 {
		println("pass")
	}
}
`)
	for _, args := range [][]string{nil, {"-ownership"}} {
		if out, err := build(t, dir, args...); err != nil {
			t.Fatalf("build %v: %v\n%s", args, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", args, err, out)
		}
	}
}

func TestImportedBorrowEffects(t *testing.T) {
	dir := setup(t)
	const leaf = `package leaf
type Ptr *int
func Read(p Ptr) int { return *p }
func Mixed(p,q,r *int) int { *r = *p + *q; return *r }
func Put(p *int) { *p = 1 }
func Later(p *int) { defer Put(p) }
func Captured(p *int) { func() { *p = 2 }() }
func Count(p []int, q ...int) int { return len(p) + len(q) }
type Slice []int
func Change(p Ptr, q *int) int { *p = *q; return *p }
func Fill(p Slice, q []int) int { for i := range p { p[i] = len(q) }; return len(p) }
func Skip(_ *int, q, r *int) (v int) { *r = *q; return *r }
func Fresh(p,q *int) *int { v := new(int); *v = *p + *q; return v }
`
	write(t, dir, "leaf/leaf.go", leaf)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Both(p,q *int) int { return leaf.Read(q) + *p }
func Put(p,q *int) { leaf.Mixed(q,q,p) }
func Later(p,q *int) int { leaf.Later(q); return *p }
func Captured(p,q *int) int { leaf.Captured(q); return *p }
`)
	const imports = `package main
import "example.org/check/mid"
import "example.org/check/leaf"
`
	const main = imports + `func main() {
	var a [2]int
	a[0] = 3
	v := leaf.Fresh(&a[0], &a[0])
	if *v != 6 || leaf.Skip(&a[0], &a[1], v) != 0 { return }
	if mid.Both(&a[0], &a[0]) == 6 && leaf.Mixed(&a[0], &a[0], &a[1]) == 6 && leaf.Count(a[:], a[:]...) == 4 {
		println("pass")
	}
}
`
	write(t, dir, "main.go", main)
	check := func(flags ...string) {
		t.Helper()
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v\n%s", flags, err, out)
		}
	}
	reject := func(t *testing.T) {
		t.Helper()
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
			t.Fatalf("wanted overlapping exclusive borrows: %v\n%s", err, out)
		}
	}
	check()
	check("-ownership")
	for _, call := range []string{
		"leaf.Mixed(&x,&y,&x)", "leaf.Mixed(&y,&x,&x)",
		"mid.Put(&x,&x)", "mid.Later(&x,&x)", "mid.Captured(&x,&x)",
		"leaf.Change(&x,&x)", "leaf.Skip(&y,&x,&x)",
		"var a [4]int; leaf.Fill(a[:2],a[2:])",
	} {
		t.Run(call, func(t *testing.T) {
			write(t, dir, "main.go", imports+"func main(){ var x,y int; _ = y; _ = leaf.Read(&x); _ = mid.Both(&x,&y); "+call+" }")
			reject(t)
		})
	}
	// Keep the wrapper and caller fixed. A changed write effect in the
	// leaf must invalidate the wrapper's proof in a warm build cache.
	write(t, dir, "main.go", main)
	write(t, dir, "leaf/leaf.go", strings.Replace(leaf, "return *p", "*p += 1; return *p", 1))
	reject(t)
	write(t, dir, "leaf/leaf.go", leaf)
	check("-ownership")
}

func TestRuntimeSelection(t *testing.T) {
	dir := setup(t)
	// In shared build mode the linker roots all runtime text symbols.
	// Even a dormant reference from the freestanding entry to main.main
	// would stop ordinary shared libraries from linking.
	list := testenv.Command(t, testenv.GoToolPath(t), "list", "-f", "{{.GoFiles}} {{.SFiles}}", "runtime")
	list.Dir = dir
	list.Env = append(list.Environ(), "GOFLAGS=", "GOWORK=off")
	if out, err := list.CombinedOutput(); err != nil || strings.Contains(string(out), "ownership_linux_amd64") {
		t.Fatalf("ordinary runtime sources: %v\n%s", err, out)
	}
	write(t, dir, "main.go", "package main\nfunc main(){}")
	if out, err := build(t, dir, "-gcflags=-ownership"); err == nil || !strings.Contains(out, "requires the ownership runtime") {
		t.Fatalf("checked object with ordinary runtime: %v\n%s", err, out)
	}
}

func TestDynamicImportRejected(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n//go:cgo_import_dynamic _ _ \"libc.so.6\"\nfunc main(){}\n")
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary control: %v\n%s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership: cgo directives") {
		t.Fatalf("dynamic import: %v\n%s", err, out)
	}
}

func TestAssemblyRejected(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nfunc main(){}")
	write(t, dir, "external.s", "// Assembly input\n")
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "complete Go sources") {
		t.Fatalf("%v\n%s", err, out)
	}
}

func archiveCommands(t *testing.T, dir string) (run func(string, ...string) (string, error), must func(string, ...string) string) {
	t.Helper()
	run = func(exe string, args ...string) (string, error) {
		t.Helper()
		cmd := testenv.Command(t, exe, args...)
		cmd.Dir = dir
		cmd.Env = append(cmd.Environ(), "GOAMD64=v1", "GOFLAGS=", "CGO_ENABLED=0", "GOWORK=off")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	must = func(exe string, args ...string) string {
		t.Helper()
		out, err := run(exe, args...)
		if err != nil {
			t.Fatalf("%s %v: %v\n%s", exe, args, err, out)
		}
		return out
	}
	return run, must
}

// Compile ordinary controls first so that a malformed Go fixture cannot
// satisfy a rejection test. A failure in the leaf must come from checking
// its body or signature. Other cases must reach the importing call.
func TestImportedWritePaths(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "cfg", "packagefile leaf=leaf.a\n")
	for _, tc := range []struct {
		name, decl, call, diag string
		rejectLeaf             bool
	}{
		{"pointer_field", "type T struct{ Q *int }; func F(p,q *T) int { a:=*q.Q; *p.Q=a+1; return a+*q.Q }", "var a leaf.T; _=leaf.F(&a,&a)", "unsupported parameter", true},
		{"append", "func F(s,t []int) { _=append(s,len(t)) }", "var a [2]int; leaf.F(a[:1],a[1:])", "ownership:", true},
		{"copy", "func F(s,t []int) { copy(s,t) }", "var a [2]int; leaf.F(a[:],a[:])", "overlapping exclusive borrows", false},
		{"clear", "func F(s,t []int) { clear(s) }", "var a [2]int; leaf.F(a[:],a[:])", "overlapping exclusive borrows", false},
		{"increment", "func F(s,t []int) { s[0]++ }", "var a [2]int; leaf.F(a[:],a[:])", "overlapping exclusive borrows", false},
		{"range_dest", "func F(s,t []int) { for _,s[0]=range t {} }", "var a [2]int; leaf.F(a[:],a[:])", "overlapping exclusive borrows", false},
		{"recursive", "func F(a,b,c *int,n int) int { if n==0 { *a=1; return *b+*c }; return F(b,c,a,n-1) }", "var x,y int; _=leaf.F(&x,&y,&y,2)", "overlapping exclusive borrows", false},
		{"mutually_recursive", "func F(a,b,c *int,n int) int {if n==0 { *a=1; return *b+*c }; return g(b,c,a,n-1) }; func g(a,b,c *int,n int) int {return F(a,b,c,n)}", "var x,y int; _=leaf.F(&x,&y,&y,2)", "overlapping exclusive borrows", false},
		{"methods", "type A int; type B int; func (A) Peek(p,q *int) int{return *p+*q}; func (B) Peek(p,q *int) int{*q=1;return *p}", "var x int; _=leaf.A(0).Peek(&x,&x); _=leaf.B(0).Peek(&x,&x)", "overlapping exclusive borrows", false},
		{"receiver", "type N struct{X int}; func (r *N) Bump(p *N) int {r.X++;return p.X}", "var n leaf.N; _=n.Bump(&n)", "overlapping exclusive borrows", false},
		{"pointer_variadic", "func F(a *int, r ...*int) int { *r[1]=7; return *a }", "var x,y int; _=leaf.F(&x,&y,&x)", "unsupported parameter", true},
		{"generic_writer", "func F[T ~int](a,b *T) T { *b=*a;return *a }", "var x int; _=leaf.F(&x,&x)", "overlapping exclusive borrows", false},
		{"named_elements", "type A struct{ X int }; type B A; func F(p *B,q *A) int { p.X=1; return q.X }", "var a leaf.A; _=leaf.F((*leaf.B)(&a),&a)", "expected a borrow", false},
		{"tagged_elements", "type A struct{ X int `a:\"a\"` };type B struct{ X int `a:\"b\"` }; func F(p *B,q *A) int { p.X=1; return q.X }", "var a leaf.A; _=leaf.F((*leaf.B)(&a),&a)", "expected a borrow", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "leaf.go", "package leaf\n"+tc.decl)
			write(t, dir, "caller.go", "package caller\nimport \"leaf\"\nfunc Use(){"+tc.call+"}")
			leaf := []string{"tool", "compile", "-complete", "-p", "leaf", "-pack", "-o", "leaf.a"}
			caller := []string{"tool", "compile", "-complete", "-p", "caller", "-importcfg", "cfg", "-o", "caller.o"}
			must(goTool, append(leaf, "leaf.go")...)
			must(goTool, append(caller, "caller.go")...)
			out, err := run(goTool, append(leaf, "-ownership", "leaf.go")...)
			if !tc.rejectLeaf {
				if err != nil {
					t.Fatalf("checked leaf: %v\n%s", err, out)
				}
				out, err = run(goTool, append(caller, "-ownership", "caller.go")...)
			}
			if err == nil || !strings.Contains(out, tc.diag) {
				t.Fatalf("wanted %q: %v\n%s", tc.diag, err, out)
			}
		})
	}
}

// Exercise the real import path with fixed-length changes to a compiler
// fixture. Unknown formats must withhold the proof. V3 must reject bits
// on ineligible formals before it checks calls.
func TestBorrowSummaryReader(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "leaf.go", "package leaf\nfunc Read(p,q *int, n int, _ *int) int { return *p + *q + n }")
	must(goTool, "tool", "compile", "-ownership", "-complete", "-p", "leaf", "-pack", "-o", "leaf.a", "leaf.go")
	src, err := os.ReadFile(filepath.Join(dir, "leaf.a"))
	if err != nil {
		t.Fatal(err)
	}
	want := []byte(summaryPrefix + "\x04\x00\x03")
	if bytes.Count(src, want) != 1 {
		t.Fatal("missing unique V3 summary in fixture")
	}
	write(t, dir, "importcfg", "packagefile leaf=fixture.a\n")
	write(t, dir, "caller.go", "package caller\nimport \"leaf\"\nfunc Use(p,q *int) int {return leaf.Read(p,p,0,q)}")
	for _, tc := range []struct{ name, trailer, diag string }{
		{"valid", string(want), ""},
		{"unknown", "GoOB\x7f\x04\x00\x03", "missing ownership summary"},
		{"unrecognized", "test\x02\x04\x00\x03", "missing ownership summary"},
		{"pointer result on scalar", summaryPrefix + "\x04\x01\x03", "result kind does not match signature"},
		{"capacity proof without a slice", summaryPrefix + "\x04\x0d\x03", "invalid slice capacity signature"},
		{"scalar", summaryPrefix + "\x04\x00\x07", "ineligible formal"},
		{"blank", summaryPrefix + "\x04\x00\x0b", "ineligible formal"},
		{"padding", summaryPrefix + "\x04\x00\x13", "invalid bitmap"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "fixture.a", string(bytes.Replace(src, want, []byte(tc.trailer), 1)))
			out, err := run(goTool, "tool", "compile", "-ownership", "-complete", "-p", "caller", "-importcfg", "importcfg", "-o", "caller.a", "caller.go")
			if (err == nil) != (tc.diag == "") || !strings.Contains(out, tc.diag) {
				t.Fatalf("compiler: %v\n%s", err, out)
			}
		})
	}
}

// A generic body can require a concrete function from another package.
// Its private extension must survive relocation intact, including when
// the input and output use different numbers of debug stack frames.
func TestForwardedBorrowProof(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "cfg", "packagefile leaf=leaf.a\npackagefile mid=mid.a\n")
	write(t, dir, "leaf.go", "package leaf\nfunc Sum(p,q *int) int {return *p+*q}")
	write(t, dir, "mid.go", "package mid\nimport \"leaf\"\nfunc Both[T ~int](p,q *int,n T) int {return leaf.Sum(q,p)}")
	write(t, dir, "caller.go", "package caller\nimport \"mid\"\nimport _ \"leaf\"\nfunc F(p *int) int {return mid.Both(p,p,0)}")
	args := func(pkg string, frames int) []string {
		return []string{"tool", "compile", fmt.Sprintf("-d=syncframes=%d", frames), "-ownership", "-complete", "-p", pkg, "-importcfg", "cfg", "-pack", "-o", pkg + ".a", pkg + ".go"}
	}
	for _, frames := range []int{-1, 1} {
		must(goTool, args("leaf", frames)...)
		other := -1
		if frames < 0 {
			other = 0
		}
		if out, err := run(goTool, args("mid", other)...); err == nil || !strings.Contains(out, "export debug markers differ") {
			t.Fatalf("mixed export data formats: %v\n%s", err, out)
		}
		outFrames := frames
		if frames >= 0 {
			outFrames = 0
		}
		must(goTool, args("mid", outFrames)...)
		mid, err := os.ReadFile(filepath.Join(dir, "mid.a"))
		if err != nil {
			t.Fatal(err)
		}
		// The intermediate package declares only a generic function.
		// The only possible concrete two-formal proof is leaf.Sum's.
		if bytes.Count(mid, []byte(summaryPrefix+"\x02\x00\x03")) != 1 {
			t.Fatal("missing forwarded proof for leaf.Sum")
		}
		must(goTool, args("caller", frames)...)
	}
}

// Compile the importer once. Even when the callee's signature and escape
// notes stay the same, replacing its read proof must invalidate the link.
func TestBorrowSummaryArchive(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	const leaf = "package leaf\n//go:noinline\nfunc Read(p,q *int) int { return *p + *q }"
	compileLeaf := func(src string) {
		write(t, dir, "leaf.go", src)
		must(goTool, "tool", "compile", "-d=syncframes=1", "-ownership", "-complete", "-pack", "-p", "demo/leaf", "-o", "leaf.a", "leaf.go")
	}
	compileLeaf(leaf)
	pkg, err := importer.ForCompiler(token.NewFileSet(), "gc", func(path string) (io.ReadCloser, error) {
		return os.Open(filepath.Join(dir, "leaf.a"))
	}).Import("demo/leaf")
	if err != nil || pkg.Scope().Lookup("Read") == nil {
		t.Fatalf("public Go importer: %v, %v", pkg, err)
	}
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "importcfg", cfg+"packagefile demo/leaf=leaf.a\n")
	write(t, dir, "main.go", "package main\nimport \"demo/leaf\"\nfunc main() { var x int; if leaf.Read(&x,&x)==0 { println(\"pass\") } }")
	must(goTool, "tool", "compile", "-d=syncframes=0", "-ownership", "-complete", "-pack", "-p", "main", "-importcfg", "importcfg", "-o", "main.a", "main.go")
	link := []string{"tool", "link", "-linkmode=internal", "-importcfg", "importcfg", "-o", "app", "main.a"}
	must(goTool, link...)
	if out := must(filepath.Join(dir, "app")); out != "pass\n" {
		t.Fatalf("control: %q", out)
	}
	// Keep the intermediate package fixed while replacing its dependency.
	write(t, dir, "mid.go", "package mid\nimport \"demo/leaf\"\nfunc Both(p,q *int) int { return leaf.Read(p,q) }\nfunc Through[T ~int](p,q *int, n T) int { return leaf.Read(q,p) }")
	must(goTool, "tool", "compile", "-d=syncframes=0", "-ownership", "-complete", "-pack", "-p", "demo/mid", "-importcfg", "importcfg", "-o", "mid.a", "mid.go")
	write(t, dir, "importcfg", cfg+"packagefile demo/leaf=leaf.a\npackagefile demo/mid=mid.a\n")
	compileLeaf(strings.Replace(leaf, "return *p", "*p += 1; return *p", 1))
	if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "fingerprint mismatch") {
		t.Fatalf("stale checked caller linked with writable callee: %v\n%s", err, out)
	}
	for _, imports := range []string{`"demo/mid"; "demo/leaf"`, `"demo/leaf"; "demo/mid"`} {
		write(t, dir, "main.go", "package main\nimport ("+imports+")\nfunc main() { var x,y int; _ = mid.Both(&x,&x); _ = mid.Through(&x,&y,0); _ = leaf.Read(&x,&y) }")
		out, err := run(goTool, "tool", "compile", "-d=syncframes=0", "-ownership", "-complete", "-pack", "-p", "main", "-importcfg", "importcfg", "-o", "main.a", "main.go")
		if err == nil {
			out, err = run(goTool, link...)
		}
		if err == nil || !strings.Contains(out, "fingerprint mismatch") {
			t.Fatalf("stale intermediate package, imports %s: %v\n%s", imports, err, out)
		}
	}
}

// Direct linker clients can supply their own archives. Exercise that
// boundary independently of the build driver's pure-Go source check.
func TestOwnershipArchiveMembers(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	run, must := archiveCommands(t, dir)
	write(t, dir, "main.go", "package main\nfunc main(){println(\"pass\")}\n")
	cfg := must(goTool, "list", "-export", "-deps", "-tags=goownership", "-f", "{{if .Export}}packagefile {{.ImportPath}}={{.Export}}{{end}}", "runtime")
	write(t, dir, "importcfg", cfg)
	must(goTool, "tool", "compile", "-complete", "-p", "main", "-ownership", "-pack", "-o", "main.a", "main.go")
	link := []string{"tool", "link", "-linkmode=internal", "-importcfg", "importcfg", "-o", "app", "main.a"}
	must(goTool, link...)
	if out := must(filepath.Join(dir, "app")); out != "pass\n" {
		t.Fatalf("checked control: %q", out)
	}

	// Go assembly has a Go object header but no ownership-check flag.
	// Even an unreferenced no-op from a separate object must be rejected.
	write(t, dir, "nop.s", "#include \"textflag.h\"\nTEXT ·nop(SB),NOSPLIT,$0-0\n\tRET\n")
	must(goTool, "tool", "asm", "-I", filepath.Join(testenv.GOROOT(t), "pkg", "include"), "-p", "main", "-o", "nop.o", "nop.s")
	must(goTool, "tool", "pack", "r", "main.a", "nop.o")
	if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "mixed ownership modes") {
		t.Fatalf("mixed Go assembly archive: %v\n%s", err, out)
	}

	// Use a data-only member. Its presence is sufficient for rejection.
	testenv.MustHaveExecPath(t, "cc")
	write(t, dir, "data.c", "const unsigned char fixture = 1;\n")
	must("cc", "-c", "data.c", "-o", "data.o")
	// Restore the clean archive so the two checks are independent.
	must(goTool, "tool", "compile", "-complete", "-p", "main", "-ownership", "-pack", "-o", "main.a", "main.go")
	must(goTool, "tool", "pack", "r", "main.a", "data.o")
	if out, err := run(goTool, link...); err == nil || !strings.Contains(out, "ownership: native object") || !strings.Contains(out, "data.o") {
		t.Fatalf("mixed archive: %v\n%s", err, out)
	}
}

// Keep more small allocations live than fit in the pool. Each value must
// retain its contents independently and be zero on the next acquisition.
func TestPoolOverflow(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString(`package main
func cell() *[64]byte { return new([64]byte) }
func check() bool {
`)
	const count = 66
	for i := 0; i < count; i++ {
		fmt.Fprintf(&src, "p%d:=cell(); if p%d[63]!=0 { return false }; p%d[63]=%d\n", i, i, i, i+1)
	}
	for i := 0; i < count; i++ {
		fmt.Fprintf(&src, "if p%d[63]!=%d {return false}\n", i, i+1)
	}
	src.WriteString("return true }\nfunc main(){ for i:=0;i<32;i++ {if !check(){return}}; println(\"pass\") }")
	write(t, dir, "main.go", src.String())
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("%v %q", err, out)
	}
}

// Objects above the reusable page size require mappings. Without unmapping,
// this loop would require 256 MiB under a 32 MiB address-space limit.
func TestBoundedLiveMemory(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page()*[16384]byte{return new([16384]byte)}
func main(){
	for i:=0;i<16384;i++ {
		p:=page()
		if p[0]!=0 {println("dirty"); return}
		p[0]=42
		if i%2==0 {continue}
	}
	println("pass")
}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("limited execution: %v %q", err, out)
	}
}

func TestPageReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

func page() *[4096]byte { return new([4096]byte) }
func medium() *[65]byte { return new([65]byte) }
// Return the second live page, releasing the first slot out of order.
func second() *[4096]byte {
    first := page()
    p := page()
    first[0] = 13
    p[0] = 17
    return p
}
func hole() bool {
    kept := second()
    next := page()
    spill := page()
    if next[0] != 0 || spill[0] != 0 { return false }
    next[0] = 23
    spill[0] = 29
    return kept[0] == 17 && next[0] == 23 && spill[0] == 29
}
func test() bool {
	p := page()
	for i := 0; i < 4096; i++ {
		if p[i] != 0 {
			return false
		}
		p[i] = 7
	}
	q := page()
	for i := 0; i < 4096; i++ {
		if q[i] != 0 {
			return false
		}
		q[i] = 9
	}
	r := medium()
	r[64] = 11
	return p[64] == 7 && q[64] == 9 && r[64] == 11
}
func main() {
	for i := 0; i < 20; i++ {
		p := medium()
		if p[64] != 0 {
			return
		}
		p[64] = 1
		if !test() {
			return
		}
	}
	if test() && hole() && hole() && test() {
		println("pass")
	}
}
`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("%v %q", err, out)
	}
}

// Keep both size classes and several overflow mappings live together. Writing
// the ends catches overlap, and repeating in reverse order checks clearing when
// a slot previously held an object of another size.
func TestAllocatorSizeBoundaries(t *testing.T) {
	dir := setup(t)
	sizes := []int{1, 63, 64, 65, 255, 256, 257, 4095, 4096, 4097, 8191, 8192, 8193}
	var source strings.Builder
	source.WriteString("package main\n")
	for _, size := range sizes {
		fmt.Fprintf(&source, "func cell%d()*[%d]byte{return new([%d]byte)}\n", size, size, size)
	}
	for run := 0; run < 2; run++ {
		fmt.Fprintf(&source, "func sweep%d()bool{\n", run)
		for i, size := range sizes {
			last := size - 1
			fmt.Fprintf(&source, "p%d:=cell%d(); if p%d[0]!=0 || p%d[%d]!=0{return false}\n", i, size, i, i, last)
			fmt.Fprintf(&source, "p%d[0]=%d; p%d[%d]=%d\n", i, i+1, i, last, i+1)
		}
		for i, size := range sizes {
			fmt.Fprintf(&source, "if p%d[0]!=%d || p%d[%d]!=%d{return false}\n", i, i+1, i, size-1, i+1)
		}
		source.WriteString("return true}\n")
		slices.Reverse(sizes)
	}
	source.WriteString(`func main(){for i:=0;i<100;i++ {if !sweep0() || !sweep1(){return}};println("pass")}`)
	write(t, dir, "main.go", source.String())
	compareOutputs(t, dir, "pass\n")
}

func TestConditionalMoves(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

func page(n byte) *[8192]byte { p := new([8192]byte); p[8191] = n; return p }
func choose(a, b bool) *[8192]byte {
	p := page(5)
	if a {
		q := p
		if b {
			r := q
			r[0] = 1
			return r
		}
		q[0] = 2
		return q
	}
	q := p
	q[0] = 3
	return q
}
func use(b bool) int {
	p := page(3)
	sum := 0
	if b {
		q := p
		sum += int(q[8191])
	} else {
		q := p
		sum += int(q[8191]) + 1
	}
	return sum
}
func maybe(b bool) int {
	p := page(5)
	if b {
		q := p
		q[0] = 1
	}
	return 7
}
func exits() int {
	sum := 0
	for i := 0; i < 5; i++ {
		p := page(byte(i))
		if i == 1 {
			q := p
			sum += int(q[8191])
			continue
		}
		if i == 3 {
			q := p
			sum += int(q[8191])
			break
		}
		sum += int(p[8191])
	}
	return sum
}
func main() {
	for i := 0; i < 16384; i++ {
		b := i%2 == 0
		p := choose(b, i%4 == 0)
		want := byte(3)
		if b {
			want = 2
			if i%4 == 0 {
				want = 1
			}
		}
		if p[8191] != 5 || p[0] != want || use(true) != 3 || use(false) != 4 || maybe(b) != 7 {
			return
		}
	}
	if exits() == 6 {
		println("pass")
	}
}
`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("%v %q", err, out)
	}
}

func TestDeferredCalls(t *testing.T) {
	dir := setup(t)
	if err := os.CopyFS(dir, os.DirFS("testdata/defer")); err != nil {
		t.Fatal(err)
	}
	compareOutputs(t, dir, "pass\nlast\n")
}

func compareOutputs(t *testing.T, dir, want string) {
	t.Helper()
	for _, args := range [][]string{nil, {"-ownership"}} {
		if out, err := build(t, dir, args...); err != nil {
			t.Fatalf("build %v: %v\n%s", args, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("run %v: %v %q", args, err, out)
		}
	}
}

func TestIfInitializerCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page(v byte) *[8192]byte {
    p := new([8192]byte)
    p[0] = v
    return p
}
func choose(v byte) *[8192]byte {
    if p := page(v); p[0] == 1 {
        return p
    } else if q := page(2); v == 2 {
        return q
    }
    return page(3)
}
func main() {
    var sum int
    for i := 0; i < 6000; i++ {
        if p := choose(byte(i%3)); p[0] == 3 {
            sum += int(p[0])
            continue
        } else {
            q := p
            sum += int(q[0])
        }
    }
    if sum == 12000 { println("pass") }
}`)
	for _, args := range [][]string{nil, {"-ownership"}} {
		if out, err := build(t, dir, args...); err != nil {
			t.Fatalf("build %v: %v\n%s", args, err, out)
		}
		app := filepath.Join(dir, "app")
		cmd := testenv.Command(t, app)
		if len(args) != 0 {
			cmd = testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", app)
		}
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", args, err, out)
		}
	}
}

func TestDeferredExitMatrix(t *testing.T) {
	dir := setup(t)
	// Each set bit registers one call. An early return after any site
	// observes exactly those earlier registrations, in descending order.
	const sites = 5
	var source strings.Builder
	source.WriteString("package main\nfunc digit(p *int, n int) { *p = 10 * *p + n }\n")
	source.WriteString("func run(mask, stop int) (result int) {\n")
	for i := 0; i < sites; i++ {
		fmt.Fprintf(&source, "if mask & %d != 0 { defer digit(&result, %d) }; if stop == %d { return 1 }\n", 1<<i, i+1, i)
	}
	source.WriteString("return 1\n}\nfunc main() {\n")
	for mask := 0; mask < 1<<sites; mask++ {
		for stop := 0; stop <= sites; stop++ {
			want := 1
			for i := min(stop, sites-1); i >= 0; i-- {
				if mask&(1<<i) != 0 {
					want = 10*want + i + 1
				}
			}
			fmt.Fprintf(&source, "if run(%d, %d) != %d { println(\"fail %d %d\"); return }\n", mask, stop, want, mask, stop)
		}
	}
	source.WriteString("println(\"pass\")\n}")
	write(t, dir, "main.go", source.String())
	compareOutputs(t, dir, "pass\n")
}

func TestBoundedRangeDefers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func digit(i int) {
    if i==0 {println("0")}
    if i==1 {println("1")}
    if i==2 {println("2")}
    if i==3 {println("3")}
}
func next(x *int) int { n:=*x; *x++; return n }
func work(stop int) {
    defer println("end")
    for i:=range 4 {
        if stop==i {return}
        defer digit(i)
        i=7
        if stop==7 {continue}
        defer println("x")
        if stop==8 {break}
        for range 2 { if stop==9 {break} }
    }
    defer println("tail")
}
func side() {
    x:=0
    for range 2 { defer digit(next(&x)); defer digit(next(&x)) }
    if x==4 {println("saved")}
}
func observe(a,b int){ if a==b {println("same")} else {println("different")} }
func readAfterCall() {
    var x int
    defer observe(x,nextValue(&x))
    for range 2 {defer observe(x,nextValue(&x))}
}
func nextValue(p *int)int { *p++;return *p }
func skip(t bool) {
    if t {for range 8 {defer println("bad")}}
    for range 0 {defer digit(1)}
    for range -2 {defer println("bad")}
}
func main() {work(0);work(2);work(7);work(8);side();skip(false);readAfterCall()}`)
	compareOutputs(t, dir, "end\nx\n1\nx\n0\nend\ntail\n3\n2\n1\n0\nend\ntail\nx\n0\nend\nsaved\n3\n2\n1\n0\nsame\nsame\nsame\n")
}

func TestRangeDeferHighestBit(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func run(stop int) {
    for i:=range 8 {
        if i==stop {return}
        if i==7 {defer println("seventh")}
        defer println("registered")
    }
}
func main(){run(1);run(8)}`)
	compareOutputs(t, dir, "registered\nregistered\nseventh\n"+strings.Repeat("registered\n", 7))
}

func TestRangeDeferAcrossPackages(t *testing.T) {
	dir := setup(t)
	write(t, dir, "shared/work.go", `package shared
func emit(v int){if v==1 {println("shared")}}
func Work[T ~int](v T){for range int8(1){defer emit(int(v))}}
`)
	for _, pkg := range []string{"first", "second"} {
		write(t, dir, pkg+"/work.go", fmt.Sprintf(`package %s
import "example.org/check/shared"
func emit(n int) { if n==1 {println("%s")} }
func Shared(n int){shared.Work(n)}
func Work[T ~int](n T) { for range uint8(2) {defer emit(int(n))} }
`, pkg, pkg))
	}
	write(t, dir, "main.go", `package main
import "example.org/check/first"
import "example.org/check/second"
func main(){for range 2 {first.Shared(1);first.Work(1);second.Shared(1);second.Work(1)}}
`)
	compareOutputs(t, dir, strings.Repeat("shared\nfirst\nfirst\nshared\nsecond\nsecond\n", 2))
}

func TestRangeDeferExitMatrix(t *testing.T) {
	dir := setup(t)
	var source, want strings.Builder
	source.WriteString("package main\nfunc tag(i int){\n")
	for i := 1; i <= 8; i++ {
		fmt.Fprintf(&source, "if i==%d {println(%q)}\n", i, fmt.Sprint(i))
	}
	source.WriteString(`}
func run(mask,stop int) {
    defer println("e")
    for i:=range 3 {
        if i==stop {return}
        if mask & (1 << uint(i)) != 0 {defer tag(i+1)}
        if mask & (8 << uint(i)) != 0 {continue}
        defer tag(i+4)
    }
    for i:=range 2 {
        if stop==4 && i==1 {break}
        defer tag(i+7)
    }
    defer println("z")
}
func main(){for mask:=range 64 {for stop:=range 5 {run(mask,stop)}}}
`)
	for mask := range 64 {
		for stop := range 5 {
			var calls []string
			for i := 0; i < min(stop, 3); i++ {
				if mask&(1<<i) != 0 {
					calls = append(calls, fmt.Sprint(i+1))
				}
				if mask&(8<<i) == 0 {
					calls = append(calls, fmt.Sprint(i+4))
				}
			}
			if stop >= 3 {
				calls = append(calls, "7")
				if stop == 3 {
					calls = append(calls, "8")
				}
				calls = append(calls, "z")
			}
			for _, call := range slices.Backward(calls) {
				fmt.Fprintln(&want, call)
			}
			want.WriteString("e\n")
		}
	}
	write(t, dir, "main.go", source.String())
	compareOutputs(t, dir, want.String())
}

func TestRangeDeferOwnerReturn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page()*[8192]byte{return new([8192]byte)}
func mark(p *[8192]byte){p[8191]=7}
func validate(value uintptr, i int8, odd bool) {
    if value!=uintptr(i) || odd!=(i&1==1) {println("bad")}
}
func acquire(stop byte)*[8192]byte {
    p:=page()
    defer mark(p)
    for i:=range uint8(8) {
        scratch:=page()
        scratch[0]=i
        if i==stop {return p}
        defer validate(uintptr(i),int8(scratch[0]),i&1==1)
    }
    return p
}
func inc(p *int){*p++}
func result()(n int){defer inc(&n);for range 2 {defer validate(1,1,true)};return 40}
func main(){
    for i:=range 1600 {
        p:=acquire(byte(i%9))
        if p[8191]!=7 {return}
    }
    if result()==41 {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	// compareOutputs leaves the checked executable in place. Leaking the
	// scratch mapping at each iteration would exceed this address-space limit.
	cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
	if out, err := cmd.CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("limited execution: %v %q", err, out)
	}
}
