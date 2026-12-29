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

func TestPrivateChannels(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type parcel uint16
func next(p *parcel) parcel { *p += 3; return *p }
func record(out *int, n int) { *out = n }
func work(out *int) bool {
	ch := make(chan parcel, 2)
	var p parcel
	ch <- next(&p)
	defer record(out, len(ch))
	ch <- next(&p)
	full := len(ch)
	a := <-ch
	ch <- next(&p)
	close(ch)
	b, ok := <-ch
	c := <-ch
	d, end := <-ch
	<-ch
	return full == 2 && cap(ch) == 2 && len(ch) == 0 && ok && !end && a == 3 && b == 6 && c == 9 && d == 0
}
func main() {
	sum := 0
	for i := range 7 {
		var out int
		if work(&out) && out == 1 { sum++ }
		c := make(chan int, 1)
		c <- i + len(c)
		if cap(c) == 1 { sum++ }
		v := <-c
		if v == i { sum++ }
	}
	if sum == 21 { println("pass") }
}`)
	compareOutputs(t, dir, "pass\n")
	checkPrivateChannelSymbols(t, dir)
}

func checkPrivateChannelSymbols(t *testing.T, dir string) {
	t.Helper()
	cmd := testenv.Command(t, testenv.GoToolPath(t), "tool", "nm", filepath.Join(dir, "app"))
	symbols, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"runtime.makechan", "runtime.chansend", "runtime.chanrecv", "runtime.closechan", "runtime.chanlen", "runtime.chancap", "runtime.gopark", "runtime.mallocgc", "type:chan"} {
		if strings.Contains(string(symbols), name) {
			t.Errorf("private channel retained %s", name)
		}
	}
}

func TestPrivateChannelAcrossPackages(t *testing.T) {
	dir := setup(t)
	write(t, dir, "queue/queue.go", `package queue
func Echo(a int) int {
	c:=make(chan int,1)
	c<-a
	x:=<-c
	return x
}
func Sum[T ~int | ~uint64](a,b T) T {
	c:=make(chan T,2)
	c<-a
	c<-b
	close(c)
	x:=<-c
	y:=<-c
	return x+y
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/queue"
type number uint64
type flag bool
func main() {
	c:=make(chan flag,1)
	c<-false
	var f flag
	f,f=<-c
	if !f{return}
	close(c)
	f,f=<-c
	if f{return}
	if queue.Echo(19)==19 && queue.Sum(-3,8)==5 && queue.Sum(number(1<<60),number(7))==(1<<60)+7 {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	checkPrivateChannelSymbols(t, dir)
}

func TestPrivateChannelHistories(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString("package main\nfunc main(){var digest uint32\n")
	var digest uint32
	for capacity := 1; capacity <= 4; capacity++ {
		steps := 2*capacity + 2
		for history := range 1 << steps {
			// Enumerate distinct legal schedules, including wraparound.
			depth := 0
			for step := range steps {
				if history>>step&1 != 0 {
					depth++
				} else {
					depth--
				}
				if depth < 0 || depth > capacity {
					break
				}
			}
			if depth < 0 || depth > capacity {
				continue
			}
			fmt.Fprintf(&src, "{ c:=make(chan uint32,%d)\n", capacity)
			var queue []uint32
			for step := range steps {
				if history>>step&1 != 0 {
					v := uint32(7*history + step)
					fmt.Fprintf(&src, "c<-%d\n", v)
					queue = append(queue, v)
				} else {
					src.WriteString("{ v:=<-c; digest=digest*31+v }\n")
					digest = digest*31 + queue[0]
					queue = queue[1:]
				}
				src.WriteString("digest=digest*31+uint32(len(c))\n")
				digest = digest*31 + uint32(len(queue))
			}
			src.WriteString("close(c)\n")
			for _, v := range queue {
				src.WriteString("{ v,ok:=<-c; if ok { digest=digest*31+v } }\n")
				digest = digest*31 + v
			}
			src.WriteString("{ v,ok:=<-c; if ok || v!=0 {return} }\n}\n")
		}
	}
	fmt.Fprintf(&src, "if digest==%d{println(\"pass\")}}", digest)
	write(t, dir, "main.go", src.String())
	compareOutputs(t, dir, "pass\n")
}

func TestPrivateChannelControlFlow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func save(out *int, v int){*out=v}
func choose(out *int, stop bool) int {
	c:=make(chan int,2)
	c<-7
	defer save(out,len(c))
	if stop {return len(c)}
	c<-8
	return len(c)
}
func main(){
	var out, sum int
	if choose(&out,false)!=2 || out!=1 || choose(&out,true)!=1 || out!=1 {return}
	for i:=range 8 {
		if i==6 {break}
		if i&1==0 {
			c:=make(chan int,2)
			c<-i
			if i==2 {continue}
			for j:=0; j<len(c); j++ {sum++}
			_=<-c
			close(c)
			if len(c)!=0 {return}
		}
	}
	if sum==2 {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestPrivateChannelRangeDefer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func show(x int){if x==1{println("one")};if x==2{println("two")};if x==3{println("three")}}
func main(){for i:=range 3 {
	c:=make(chan int,1)
	c<-i
	defer show(len(c)+i)
	<-c
}}`)
	compareOutputs(t, dir, "three\ntwo\none\n")
}

func TestPrivateChannelDiagnosticPosition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func f(b bool){
	c:=make(chan int,1)
	if b {
		c<-1
	}
}
func main(){f(false)}`)
	out, err := build(t, dir, "-ownership")
	if err == nil || !strings.Contains(out, "main.go:5:") || !strings.Contains(out, "defining block") || strings.Contains(out, "unsupported use of a private channel") {
		t.Fatalf("expected an error on the send: %v\n%s", err, out)
	}
}

func TestPrivateChannelStackBudget(t *testing.T) {
	dir := setup(t)
	for _, count := range []int{1, 2} {
		var src strings.Builder
		src.WriteString("package main\nfunc run(x uint64) uint64 {\n")
		for i := range count {
			fmt.Fprintf(&src, "c%d:=make(chan uint64,1500); c%d<-x+%d\n", i, i, i)
		}
		src.WriteString("var sum uint64\n")
		for i := range count {
			fmt.Fprintf(&src, "v%d:=<-c%d;sum+=v%d\n", i, i, i)
		}
		fmt.Fprintf(&src, "return sum};func main(){if run(3)==%d{println(\"pass\")}}", 3*count+count*(count-1)/2)
		write(t, dir, "main.go", src.String())
		checkProfiles(t, dir, "pass\n")
	}
}

// Compare acceptance against a queue model for every four-operation trace.
// Closed-empty receives succeed, and closing preserves buffered values.
func TestPrivateChannelTransitions(t *testing.T) {
	dir := setup(t)
	goTool := testenv.GoToolPath(t)
	for capacity := 1; capacity <= 2; capacity++ {
		for history := range 81 { // 3^4 sends, receives and closes
			var src strings.Builder
			fmt.Fprintf(&src, "package main\nfunc main(){c:=make(chan int,%d)\n", capacity)
			count, closed, want := 0, false, ""
			n := history
			for range 4 {
				op := n % 3
				n /= 3
				src.WriteString([]string{"c<-1\n", "<-c\n", "close(c)\n"}[op])
				if want != "" {
					continue
				}
				switch op {
				case 0:
					if closed || count == capacity {
						want = "channel send may block"
					} else {
						count++
					}
				case 1:
					if count > 0 {
						count--
					} else if !closed {
						want = "channel receive may block"
					}
				case 2:
					if closed {
						want = "channel is already closed"
					}
					closed = true
				}
			}
			src.WriteString("}")
			write(t, dir, "main.go", src.String())
			cmd := testenv.Command(t, goTool, "tool", "compile", "-complete", "-ownership", "-p", "main", "-o", "main.o", "main.go")
			cmd.Dir = dir
			cmd.Env = append(cmd.Environ(), "GOAMD64=v1")
			out, err := cmd.CombinedOutput()
			if (err != nil) != (want != "") || want != "" && !strings.Contains(string(out), want) || strings.Contains(string(out), "internal compiler error") {
				t.Fatalf("capacity %d, history %d, want %q: %v\n%s\n%s", capacity, history, want, err, src.String(), out)
			}
		}
	}
}

func TestPrivateChannelSize(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func main(){
	n:=2
	m:=n
	c:=make(chan int,m)
	c<-7
	c<-8
	x:=<-c
	c<-9
	y:=<-c
	z:=<-c
	if cap(c)==n&&len(c)==0&&x==7&&y==8&&z==9{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestPrivateChannelRejections(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, body, want string }{
		{"empty", "c:=make(chan int,1); <-c", "may block"},
		{"unbuffered send", "c:=make(chan int);c<-1", "may block"},
		{"unbuffered receive", "c:=make(chan int,0);<-c", "may block"},
		{"large", "c:=make(chan int,1<<30);close(c)", "stack limit"},
		{"late_index", "var a [1]int;c:=make(chan int,1);c<-1;if a[len(c)]==0{println(\"bad\")}", "panicBounds"},
		{"zero_divisor", "c:=make(chan int,2); x:=2; if x/len(c)==1{println(\"pass\")}", "panicdivide"},
		{"variable", "n:=2;n++;c:=make(chan int,n);close(c)", "nonnegative constant"},
		{"changed sign", "n:=uint16(65535);m:=int16(n);c:=make(chan int,m);close(c)", "nonnegative constant"},
		{"element", "c:=make(chan **int,1);close(c)", "scalar elements"},
		{"emptyPointer", "c:=make(chan *int,1);close(c);p:=<-c;_=*p", "queued owner"},
		{"readAfterSend", "c:=make(chan *int,1);p:=new(int);c<-p;_=*p", "expected a live owner"},
		{"repeatPointer", "c:=make(chan *int,2);p:=new(int);c<-p;c<-p", "requires a live owner"},
		{"overwriteEmpty", "c:=make(chan *int,1);q:=new(int);q=<-c;_=*q", "queued owner"},
		{"queueBorrow", "c:=make(chan *int,1);x:=1;c<-&x", "requires a live owner"},
		{"discardEmpty", "c:=make(chan *int,1);p:=new(int);c<-p;<-c;<-c", "queued owner"},
		{"double_close", "c:=make(chan bool,1);close(c);close(c)", "already closed"},
		{"closed_send", "c:=make(chan int,2);close(c);c<-1", "closed channel"},
		{"alias", "c:=make(chan int,1);d:=c;close(d);c<-1", "closed channel"},
		{"nested_pointer_send", "c:=make(chan *int,1);{p:=new(int);c<-p}", "defining block"},
		{"nested_branch_send", "c:=make(chan int,1);{if flag(){{c<-1}}}", "defining block"},
		{"nested_loop_receive", "c:=make(chan int,1);{c<-1;for range 2{{<-c}}}", "defining block"},
		{"branch_send", "c:=make(chan int,1);if flag(){c<-1}", "defining block"},
		{"loop_receive", "c:=make(chan int,1);c<-1;for range 2{<-c}", "defining block"},
		{"post", "c:=make(chan int,1);for ;flag();c<-1{}", "defining block"},
		{"short_circuit", "c:=make(chan bool,1);c<-true;_=false&&<-c", "unsupported expression RECV"},
		{"capture", "c:=make(chan int,1);f:=func(){close(c)};f()", "private channel cannot be captured"},
		{"capture_query", "c:=make(chan int,1);f:=func()bool{return c==nil};_=f()", "private channel cannot be captured"},
		{"range", "c:=make(chan int,1);close(c);for range c{}", "unsupported range operand"},
		{"if_init", "c:=make(chan bool,1);c<-true;if x:=<-c;x{}", "defining block"},
		{"return", "c:=make(chan int,1);_ = func()chan int{return c}", "unsupported parameter or result type"},
		{"pass", "c:=make(chan int,1);func(x chan int){close(x)}(c)", "unsupported parameter or result type"},
		{"select", "c:=make(chan int,1);select{case c<-1:default:}", "unsupported statement SELECT"},
		{"mutable capture", "c:=make(chan int,1);x:=1;go func(){c<-x}();x++", "goroutines are unsupported"},
		{"reassign", "c:=make(chan int,1);d:=c;close(c);c=make(chan int,2);d<-1", "closed channel"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\nfunc flag() bool { return false };func main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestChannelDeclarations(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"private", `a,b:=make(chan int,1),make(chan int,2);a<-19;b<-23;x:=<-a;y:=<-b;if x+y!=42{return}`},
		{"mixed", `a,b,c:=make(chan int),make(chan *int,1),make(chan int,1);go func(){x:=<-a;p:=new(x);b<-p}();a<-42;c<-1;q:=<-b;n:=<-c;if *q!=42||n!=1{return}`},
		{"captured", `a,b:=make(chan int),make(chan int);go func(){x:=<-a;b<-x}();a<-42;if <-b!=42{return}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.body+`;println("pass")}`)
			checkProfiles(t, dir, "pass\n")
		})
	}
}

func TestChannelDeclarationsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"replace", `a:=make(chan int,1);a,b:=make(chan int,1),make(chan int,1)`},
		{"alias", `orig:=make(chan int,1);a,b:=orig,make(chan int,1)`},
		{"side effect", `a,b:=make(chan int,1),make(chan int,size())`},
		{"same handle", `a,b:=make(chan int,1),make(chan int,1);go func(c,d chan int){}(a,a)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc size()int{println(42);return 1}\nfunc main(){"+tc.body+`;a<-1;b<-1}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, ": ownership: ") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected source rejection: %v %s", err, out)
			}
		})
	}
}
