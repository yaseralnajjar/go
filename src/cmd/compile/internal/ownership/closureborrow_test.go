// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

const borrowedProjectionPackage = `package packet
type Packet struct { N int; Record struct{ Slots [4]int } }
func Fresh()*Packet{return new(Packet)}
func Peek(p *Packet) int { f:=func()int{return p.N+p.Record.Slots[3]};return f() }
func Bump(p *Packet) int { p.N++;return p.N }
func Both(p,q *Packet) int { f:=func()int{return p.N}; q.N++; return f() }
func ReadBoth(p,q *Packet) int { return Peek(p)+Peek(q) }
`

func TestStoredBorrowProjections(t *testing.T) {
	dir := setup(t)
	write(t, dir, "packet/packet.go", borrowedProjectionPackage)
	write(t, dir, "main.go", `package main
import "example.org/check/packet"
func pressure(p *packet.Packet)int {
	read:=func()int{return p.Record.Slots[3]}
	var sum int
	for i:=range 200 {q:=packet.Fresh();q.N=i;sum+=q.N}
	return sum+read()
}
func main(){
	p:=packet.Fresh();p.N=40;p.Record.Slots[3]=3
	add:=1; f:=func()int{add++;return p.N+add}
	a:=f(); p.N=42; b:=f()
	first:=packet.Peek(p)+packet.Bump(p)
	second:=packet.Bump(p)+packet.Peek(p)
	if a==42 && b==45 && first==88 && second==91 && packet.ReadBoth(p,p)==94 && pressure(p)==19903 {println("ok")}
}
`)
	compareOutputs(t, dir, "ok\n")
	for _, flags := range []string{"all=-l", "all=-N -l"} {
		if out, err := build(t, dir, "-ownership", "-gcflags="+flags); err != nil {
			t.Fatalf("%s: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%s: %v %s", flags, err, out)
		}
	}
}

func TestStoredBorrowTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type packet struct{ n int; a [4]int }
func cell()*packet{return new(packet)}
func worker(c chan *packet){p:=<-c;g:=func()int{return p.n};if g()==42{p.n++};c<-p}
func main(){
	p:=cell();p.n=40;f:=func()int{return p.n};a:=f();p.n=42;b:=f()
	c:=make(chan *packet);go worker(c);c<-p;r:=<-c;g:=func()int{return r.n}
	if a==40 && b==42 && g()==43 {println("ok")}
}
`)
	compareOutputs(t, dir, "ok\n")
}

func TestStoredBorrowRejects(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"defer_capture", "p:=cell();f:=func(){_=*p};defer f()", "stored local closure cannot be launched or deferred"},
		{"go_capture", "p:=cell();f:=func(){_=*p};go f()", "stored local closure cannot be launched or deferred"},
		{"sibling_capture", "p:=cell();g:=func(){*p++};f:=func()int{g();return *p};_=f()", "ownership:"},
		{"labeled_continue", "p:=cell();f:=func()int{return *p};L: for range 2{_=f();continue L}", "unsupported branch"},
		{"labeled_break", "p:=cell();f:=func()int{return *p};L: for range 2{_=f();break L}", "unsupported branch"},
		{"goto_move", "p:=cell();f:=func()int{return *p};L: _=f();q:=p;if *q==0{goto L}", "unsupported branch"},
		{"uninitialized", "var p *int;f:=func()int{return *p};_=f()", "stored local closure requires"},
		{"nil_argument", "var p *int;_=peek(p)", "pointer binding requires a fresh owner"},
		{"borrow_to_owner", "p:=cell();_=rebind(p)", "cannot move a borrow"},
		{"channel_capture", "ch:=make(chan int,1);p:=cell();f:=func(){ch<-*p};f()", "stored local closure requires"},
		{"field_slice", "p:=new(struct{a [4]int});f:=func()int{s:=p.a[:];return s[0]};_=f()", "read-only scalar projection"},
		{"range_address", "p:=new(struct{a [4]int});f:=func()int{s:=0;for _,x:=range &p.a{s+=x};return s};_=f()", "read-only scalar projection"},
		{"array_compare", "p:=new(struct{a,b [4]int});f:=func()bool{return p.a==p.b};_=f()", "read-only scalar projection"},
		{"interface_box", "p:=new(struct{x complex128});f:=func()bool{a:=any(p.x);return a!=nil};_=f()", "read-only scalar projection"},
		{"map_key_address", "p:=new(struct{x float64});f:=func()int{m:=make(map[float64]int);return m[p.x]};_=f()", "read-only scalar projection"},
		{"moved", "p:=cell();f:=func()int{return *p};q:=p;_=*q;_=f()", "expected a live owner"},
		{"conditional_move", "p:=cell();f:=func()int{return *p};if *p==0{q:=p;_=*q};_=f()", "expected a live owner"},
		{"sent", "p:=cell();f:=func()int{return *p};c:=make(chan *int);go worker(c);c<-p;_=f()", "expected a live owner"},
		{"returned_same_object", "p:=cell();f:=func()int{return *p};c:=make(chan *int);go worker(c);c<-p;q:=<-c;_=*q;_=f()", "expected a live owner"},
		{"forward", "p:=cell();f:=func()int{return peek(p)};_=f()", "read-only scalar projection"},
		{"address", "p:=cell();f:=func()int{return peek(&*p)};_=f()", "read-only scalar projection"},
		{"copy", "p:=cell();f:=func()int{q:=p;return *q};_=f()", "read-only scalar projection"},
		{"increment", "p:=cell();f:=func(){*p++};f()", "read-only scalar projection"},
		{"rebind", "p:=cell();f:=func()int{return *p};p=cell();_=f()", "stored local closure requires"},
		{"pointer_test", "p:=cell();f:=func()bool{return p==nil};_=f()", "read-only scalar projection"},
		{"variable_index", "p:=new([4]int);i:=1;f:=func()int{return p[i]};_=f()", "read-only scalar projection"},
		{"aggregate_copy", "p:=new([4]int);f:=func()int{q:=*p;return q[0]};_=f()", "read-only scalar projection"},
		{"address_field", "p:=new(struct{n int});f:=func()int{return peek(&p.n)};_=f()", "read-only scalar projection"},
		{"alias_at_import", "p:=packet.Fresh();_=packet.Both(p,p)", "overlapping exclusive borrows"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			source := "package main\n"
			if tc.name == "alias_at_import" {
				write(t, dir, "packet/packet.go", borrowedProjectionPackage)
				source += "import \"example.org/check/packet\"\n"
			}
			if tc.name == "borrow_to_owner" {
				source += "func rebind(p *int)int{q:=p;f:=func()int{return *q};return f()}\n"
			}
			write(t, dir, "main.go", source+"func cell()*int{return new(int)}\nfunc peek(p *int)int{return *p}\nfunc worker(c chan *int){p:=<-c;c<-p}\nfunc main(){"+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				out, err := build(t, dir, append([]string{"-ownership"}, flags...)...)
				if err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
					t.Fatalf("want %q: %v %s", tc.want, err, out)
				}
			}
		})
	}
}

func TestStoredBorrowReturns(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type enabled bool
type level int16
func fresh(v level)*level{p:=new(level);*p=v;return p}
func take(branch bool)*level{
	p:=fresh(3);read:=func()level{return *p}
	if branch{
		v:=read();q:=p;*q=v+4;return q
	}
	*p=read()+6;return p
}
func pair(p *level)level{
	left:=func()level{return *p}
	{p:=fresh(2);left:=func()level{return *p};v:=left();if v!=2{return 0}}
	return left()
}
func flag(p *enabled) bool {f:=func()bool{return bool(*p)};return f()}
func main(){
	a:=take(true);b:=take(false);check:=func()level{return *a+*b}
	ok:=new(enabled);*ok=true
	if check()==16 && pair(a)==7 && flag(ok){println("ok")}
}
`)
	compareOutputs(t, dir, "ok\n")
}

func TestStoredBorrowDiagnosticPosition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func main(){
	p:=cell()
	read:=func()int{return *p}
	q:=p
	_=*q
	_=read()
}
`)
	out, err := build(t, dir, "-ownership")
	if err == nil || !strings.Contains(out, "main.go:8:") || !strings.Contains(out, "expected a live owner") {
		t.Fatalf("missing diagnostic at invocation: %v %s", err, out)
	}
}

// Compile the entire five-operation history for a single captured owner.
// Keep rejected functions on distinct source lines so one failure cannot
// mask another. The oracle records whether each source name still owns p.
func TestStoredBorrowHistories(t *testing.T) {
	const header = "package main\nfunc cell(v int)*int{p:=new(int);*p=v;return p}\n"
	var accepted, rejected, calls strings.Builder
	accepted.WriteString(header)
	rejected.WriteString(header)
	var rejectedLines int
	for history := range 1 << 10 {
		var body strings.Builder
		fmt.Fprintf(&body, "func f%d()int{p:=cell(13);read:=func()int{return *p};score:=0;_=read();", history)
		live, valid := true, true
		value, score := 13, 0
		for step := range 5 {
			switch (history >> (2 * step)) & 3 {
			case 0:
				body.WriteString("score+=read();")
				valid = valid && live
				score += value
			case 1:
				body.WriteString("*p+=2;")
				valid = valid && live
				value += 2
			case 2:
				body.WriteString("{q:=p;score+=*q};")
				valid = valid && live
				score += value
				live = false
			case 3:
				body.WriteString("{q:=cell(31);score+=*q};")
				score += 31
			}
		}
		body.WriteString("return score}\n")
		if valid {
			accepted.WriteString(body.String())
			fmt.Fprintf(&calls, "if f%d()!=%d{println(\"bad %d\")};", history, score, history)
		} else {
			rejected.WriteString(body.String())
			rejectedLines++
		}
	}
	dir := setup(t)
	write(t, dir, "main.go", accepted.String()+"func main(){"+calls.String()+"println(\"ok\")}")
	compareOutputs(t, dir, "ok\n")
	write(t, dir, "main.go", rejected.String()+"func main(){}")
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	out, err := build(t, dir, "-ownership", "-gcflags=-e")
	if err == nil || strings.Contains(out, "internal compiler error") {
		t.Fatalf("checked: %v %s", err, out)
	}
	lines := make(map[int]bool)
	for _, text := range strings.Split(out, "\n") {
		if !strings.Contains(text, "expected a live owner") && !strings.Contains(text, "cannot move a borrow or a moved owner") {
			continue
		}
		_, loc, ok := strings.Cut(text, "main.go:")
		if !ok {
			continue
		}
		var n int
		if _, err := fmt.Sscanf(loc, "%d:", &n); err == nil {
			lines[n] = true
		}
	}
	for i := range rejectedLines {
		if !lines[3+i] {
			t.Errorf("missing ownership diagnostic at line %d", 3+i)
		}
	}
}

// A body-only edit must invalidate read-only facts in both importers.
// Restore the original source using the same Go build cache.
func TestStoredBorrowSummaryChange(t *testing.T) {
	dir := setup(t)
	const reader = `package reader
func Get(p *int)int{read:=func()int{return *p};return read()}
`
	write(t, dir, "wrap/wrap.go", `package wrap
import "example.org/check/reader"
func Pair(p,q *int)int{return reader.Get(p)+reader.Get(q)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/wrap"
func main(){p:=new(int);*p=7;v:=wrap.Pair(p,p);if v==14{println("read")}else if v==17{println("write")}}
`)
	for _, change := range []bool{false, true, false} {
		body := reader
		want := "read\n"
		if change {
			body = strings.Replace(reader, "return read()", "*p++;return read()", 1)
			want = "write\n"
		}
		write(t, dir, "reader/reader.go", body)
		if out, err := build(t, dir); err != nil {
			t.Fatal(err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("ordinary: %v %q", err, out)
		}
		out, err := build(t, dir, "-ownership")
		if change {
			if err == nil || !strings.Contains(out, "overlapping exclusive borrows") {
				t.Fatalf("changed writer: %v %s", err, out)
			}
			continue
		}
		if err != nil {
			t.Fatalf("checked reader: %v %s", err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != want {
			t.Fatalf("checked: %v %q", err, out)
		}
	}
}

func TestStoredBorrowRegisterBoundary(t *testing.T) {
	for _, n := range []int{1, 9, 10, 16, 17} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			var decls strings.Builder
			var loads []string
			for i := range n {
				fmt.Fprintf(&decls, "p%d:=new(int);*p%d=%d;", i, i, i+1)
				loads = append(loads, fmt.Sprintf("*p%d", i))
			}
			src := fmt.Sprintf("package main\nfunc main(){%sread:=func()int{return %s};if ((read))()==%d{println(\"ok\")}}",
				decls.String(), strings.Join(loads, "+"), n*(n+1)/2)
			write(t, dir, "main.go", src)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
					t.Fatalf("run %v: %v %q", flags, err, out)
				}
			}
		})
	}
}

func TestStoredBorrowNilArgument(t *testing.T) {
	dir := setup(t)
	write(t, dir, "packet/packet.go", borrowedProjectionPackage)
	write(t, dir, "main.go", "package main\nimport \"example.org/check/packet\"\nfunc main(){_=packet.Peek(nil)}")
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary: %v %s", err, out)
	}
	out, err := build(t, dir, "-ownership")
	if err == nil || !strings.Contains(out, "expected a borrow of live storage") {
		t.Fatalf("nil borrow: %v %s", err, out)
	}
}

func TestStoredBorrowStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){p:=new(int);*p=9;read:=func()int{return *p};if read()==9{println("ok")}}
`)
	compareOutputs(t, dir, "ok\n")
	out, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "nm", filepath.Join(dir, "app")).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runtime.mallocgc", "runtime.gcStart", "runtime.ownershipAlloc", "runtime.ownershipFree"} {
		if strings.Contains(string(out), " "+name+"\n") {
			t.Errorf("stack-only closure references %s", name)
		}
	}
}

func TestStoredBorrowLoopCleanup(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell(i int)*int{p:=new(int);*p=i;return p}
func main(){
	sum:=0
	for i:=range 300 {
		p:=cell(i); read:=func()int{return *p}; v:=read()
		if v%2==0 {q:=p;sum+=*q;continue}
		if v==251 {q:=p;sum+=*q;break}
		sum+=v
	}
	if sum==31626 {println("ok")}
}
`)
	compareOutputs(t, dir, "ok\n")
}
