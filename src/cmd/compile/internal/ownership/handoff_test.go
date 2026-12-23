// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The two sends and two receives impose a partial order. Either G may
// run first after launch, and the worker need not run again after its
// second value has been received and main returns.
func checkHandoffTrace(t *testing.T, data []byte) {
	t.Helper()
	lines := strings.Split(strings.TrimSuffix(string(data), "\n"), "\n")
	if len(lines) < 2 || lines[0] != "evaluated" || lines[1] != "evaluated" {
		t.Fatalf("arguments were not evaluated in the parent:\n%s", data)
	}
	requires := map[string][]string{
		"parent starts":          nil,
		"worker starts":          nil,
		"first send returned":    {"worker starts", "parent starts"},
		"first receive returned": {"worker starts", "parent starts"},
		"second send returned":   {"first send returned", "first receive returned"},
		"pass":                   {"first send returned", "first receive returned"},
	}
	seen := make(map[string]bool)
	for _, line := range lines[2:] {
		prior, ok := requires[line]
		if !ok || seen[line] {
			t.Fatalf("unexpected or repeated event %q:\n%s", line, data)
		}
		for _, before := range prior {
			if !seen[before] {
				t.Fatalf("%q occurred before %q:\n%s", line, before, data)
			}
		}
		seen[line] = true
	}
	if !seen["pass"] {
		t.Fatalf("missing successful second receive:\n%s", data)
	}
}

func TestWorkerHandoffReference(t *testing.T) {
	dir := setup(t)
	for _, file := range []string{"go.mod", "main.go", "leaf/worker.go"} {
		data, err := os.ReadFile(filepath.Join("testdata", "handoff", file))
		if err != nil {
			t.Fatal(err)
		}
		write(t, dir, file, string(data))
	}
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		if len(flags) != 0 {
			checkHandoffSymbols(t, filepath.Join(dir, "app"), "runtime.ownershipExchangeCore")
		}
		for _, cpu := range []string{"1", "2", "4"} {
			for range 8 {
				cmd := testenv.Command(t, filepath.Join(dir, "app"))
				cmd.Env = append(cmd.Environ(), "GOMAXPROCS="+cpu)
				out, err := cmd.CombinedOutput()
				if err != nil {
					t.Fatalf("GOMAXPROCS=%s: %v\n%s", cpu, err, out)
				}
				checkHandoffTrace(t, out)
			}
		}
	}
}

func checkHandoffSymbols(t *testing.T, path, wantCore string) {
	t.Helper()
	f, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	syms, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	entry, core := false, false
	for _, sym := range syms {
		switch sym.Name {
		case "runtime.ownershipExchangeCore", "runtime.ownershipExchangePointerCore":
			if sym.Name != wantCore {
				t.Errorf("unexpected exchange core %s", sym.Name)
			} else {
				core = true
			}
		case "_rt0_amd64_linux_ownership_handoff":
			entry = sym.Value == f.Entry
		case "runtime.mallocgc", "runtime.gcStart", "runtime.newproc", "runtime.chansend1", "runtime.chanrecv1", "runtime.makechan", "runtime.newobject",
			"runtime.growslice", "runtime.growsliceBuf", "runtime.moveSliceNoScan", "runtime.morestack_noctxt":
			t.Errorf("unexpected dependency %s", sym.Name)
		}
	}
	if !core {
		t.Errorf("missing exchange core %s", wantCore)
	}
	if !entry {
		t.Error("missing handoff entry")
	}
}

func TestSharedChannelWords(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ typ, value string }{
		{"int8", "int8(i*37)"}, {"uint16", "uint16(i*8191)"}, {"int32", "int32(i<<29)"}, {"uint64", "(uint64(i)<<63) ^ (uint64(i)*0x9e3779b97f4a7c15)"}, {"bool", "i&1 == 0"},
	} {
		t.Run(tc.typ, func(t *testing.T) {
			write(t, dir, "main.go", fmt.Sprintf(`package main
type word %s
func value(i int) word {return word(%s)}
func worker(c chan word) {
	for i:=range 257 {
		in:=<-c
		if in!=value(i+1){return}
		c<-value(i)
	}
}
func main(){
	c:=make(chan word)
	q:=make(chan int, 1)
	q<-257
	n:=<-q
	go worker(c)
	for i:=range n {
		c<-value(i+1)
		in:=<-c
		if in!=value(i){return}
	}
	println("pass")
}`, tc.typ, tc.value))
			compareOutputs(t, dir, "pass\n")
		})
	}
}

func TestSharedChannelLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, worker, main, output string
		exit                       int
	}{
		{"pending", `println("ran")`, `println("pass")`, "pass\n", 0},
		{"parked send", `defer println("worker returned"); c<-1; c<-2; println("late")`, `<-c; println("pass")`, "pass\n", 0},
		{"parked receive", `c<-1; <-c; println("late")`, `<-c; println("pass")`, "pass\n", 0},
		{"worker done", `<-c; println("done")`, `c<-1; println("pass")`, "done\npass\n", 0},
		{"runnable", `c<-1; <-c; println("late")`, `<-c;c<-2;println("pass")`, "pass\n", 0},
		{"empty worker", ``, `<-c`, "", 2},
		{"both send", `c<-1`, `c<-2`, "", 2},
		{"both receive", `<-c`, `<-c`, "", 2},
		{"worker exits", `println("done")`, `<-c`, "done\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc worker(c chan int){"+tc.worker+"}\nfunc main(){c:=make(chan int);go worker(c);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			want := tc.output
			if tc.exit != 0 {
				if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != tc.exit {
					t.Fatalf("want exit %d, got %v\n%s", tc.exit, err, out)
				}
				want += "fatal error: all goroutines are asleep - deadlock!\n"
			} else if err != nil {
				t.Fatal(err)
			}
			if string(out) != want {
				t.Fatalf("got %q, want %q", out, want)
			}
			if tc.exit == 0 {
				t.Run("stack release", func(t *testing.T) {
					testenv.MustHaveExecPath(t, "strace")
					trace := filepath.Join(dir, "trace")
					if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
						t.Skipf("ptrace unavailable: %v %s", err, out)
					}
					out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "trace=mmap,mprotect,munmap", filepath.Join(dir, "app")).CombinedOutput()
					if err != nil || string(out) != want {
						t.Fatalf("trace: %v %q", err, out)
					}
					data, err := os.ReadFile(trace)
					if err != nil {
						t.Fatal(err)
					}
					count := 2
					if tc.name == "pending" {
						count = 1
					}
					checkOwnershipStackMappings(t, data, count)
				})
			}

		})
	}
}

func TestSharedChannelReject(t *testing.T) {
	for _, tc := range []struct{ name, worker, main, want string }{
		{"dead site", "c<-1", "go w(c); if false {go w(c)}", "direct worker spawns"},
		{"second launch", "c<-1", "for range 2 {go w(c); <-c; go w(c)}", "direct worker spawns"},
		{"dead second launch", "c<-1", "for range 2 {go w(c); <-c; if false {go w(c)}}", "direct worker spawns"},
		{"after statement", "c<-1", "for range 2 {println(0); go w(c); <-c}", "direct worker spawns"},
		{"two closes", "close(c);close(c)", "go w(c); <-c", "cannot prove exclusive close"},
		{"sender after close", "close(c); c<-1", "go w(c); <-c", "cannot prove exclusive close"},
		{"competing sender", "close(c)", "go w(c); c<-1", "cannot prove exclusive close"},
		{"competing select", "close(c)", "go w(c); select{case c<-1:default:}", "cannot prove exclusive close"},
		{"two producers", "close(c)", "go w(c);go w(c); <-c", "cannot prove exclusive close"},
		{"repeated producer", "close(c)", "for range 2{go w(c)}; <-c", "cannot prove exclusive close"},
		{"overlapping closes", "if len(c)==0{close(c)};close(c)", "go w(c); <-c", "cannot prove exclusive close"},
		{"backedge", "for range 2 {close(c);continue}", "go w(c); <-c", "cannot prove exclusive close"},
		{"fallthrough", "switch len(c){case 0:close(c);fallthrough;default:c<-1}", "go w(c); <-c", "cannot prove exclusive close"},
		{"late select", "if len(c)==0{close(c)};select{case c<-1:default:}", "go w(c); <-c", "cannot prove exclusive close"},
		{"late main send", "if len(c)==0{close(c)}", "go w(c);if len(c)==0{c<-1}", "cannot prove exclusive close"},
		{"live sender", "c<-1", "go w(c);if len(c)==0{close(c)}", "cannot prove exclusive close"},
		{"channel forwarded after user code", "c<-1", "go func(){println(0);w(c)}()", "channel arguments require a direct worker launch"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc w(c chan int){"+tc.worker+"}\nfunc main(){c:=make(chan int);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func checkOwnershipStackMappings(t *testing.T, data []byte, count int) {
	t.Helper()
	sizes := make([]int, count)
	for i := range sizes {
		sizes[i] = ownershipabi.StackSize
	}
	checkStackLifetimes(t, data, sizes)
}

func checkStackLifetimes(t *testing.T, data []byte, sizes []int) {
	t.Helper()
	count := len(sizes)
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3*count {
		t.Fatalf("expected %d map/protect/unmap sets:\n%s", count, data)
	}
	var previous string
	for i, size := range sizes {
		mapping, guard, release := lines[2*i], lines[2*i+1], lines[len(lines)-1-i]
		_, base, ok := strings.Cut(mapping, "= ")
		if !ok || !strings.HasPrefix(mapping, fmt.Sprintf("mmap(NULL, %d, ", 2*size)) || !strings.HasPrefix(base, "0x") || base == previous ||
			!strings.HasPrefix(guard, fmt.Sprintf("mprotect(%s, %d, PROT_NONE)", base, size)) || !strings.HasSuffix(guard, "= 0") ||
			!strings.HasPrefix(release, fmt.Sprintf("munmap(%s, %d)", base, 2*size)) || !strings.HasSuffix(release, "= 0") {
			t.Fatalf("incorrect stack lifetime:\n%s", data)
		}
		previous = base
	}
}

func TestWorkerImportedFootprint(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){c:=make(chan int);go leaf.Send(c); <-c}`)
	write(t, dir, "leaf/leaf.go", `package leaf
import "example.org/check/value"
func Send(c chan<- int){c<-value.Int()}`)
	t.Run("poll", func(t *testing.T) {
		write(t, dir, "value/value.go", "package value\nfunc Int()int{for {}}")
		checkPolledHelper(t, dir)
	})
	t.Run("named result", func(t *testing.T) {
		write(t, dir, "value/value.go", "package value\nfunc Int()(v int){for {}}")
		checkPolledHelper(t, dir)
	})
	for _, tc := range []struct{ name, source, want string }{
		{"nested spawn", `func f(){}; func Int()int{if false { go f() };return 1}`, "direct worker spawns"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "value/value.go", "package value\n"+tc.source)
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v\n%s", tc.want, err, out)
			}
		})
	}
}

func TestWorkerArgumentLayout(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type mask uint64
type signal bool
type pipe chan signal
func check(c chan<- signal, a int8,b bool,d uint16,e int32,f mask,g uint8,h int,i uint,j int16,k int64,m bool){
	c<-signal(a == -128 && b && d == 65535 && e == -1 && f == 1<<63 && g == 255 && h == 18 && i == 19 && j == -30000 && k == -1<<63 && !m)
}
func main(){
	c:=make(pipe)
	go check(c,-128,true,65535,-1,1<<63,255,18,19,-30000,-1<<63,false)
	x:=<-c
	if x {println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestWorkerStackBudget(t *testing.T) {
	dir := setup(t)
	for _, width := range []int{2048, 8192, 65536, 512 << 10, ownershipabi.MaxStackSize / 2} {
		fixture, _, _ := strings.Cut(ownedStackFixture(3, width), "func main()")
		write(t, dir, "main.go", fixture+`
func worker(c chan int) { c<-f0(1) }
func main(){c:=make(chan int);go worker(c);v:=<-c; if v==6{println("pass")}}`)
		if width < ownershipabi.MaxStackSize/2 {
			compareOutputs(t, dir, "pass\n")
			continue
		}
		out, err := build(t, dir, "-ownership")
		if err == nil || !strings.Contains(out, stackBudgetError("worker")) || !strings.Contains(out, "main.worker") {
			t.Fatalf("want worker stack diagnostic: %v\n%s", err, out)
		}
	}
}

// Repeated sends exercise the two independent mailboxes. Direction changes
// exercise a G that consumes a reply and immediately becomes the next sender.
func TestWorkerDirectionChanges(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func next(x uint64) uint64 {
	x ^= x << 13
	x ^= x >> 7
	return x ^ (x << 17)
}
func word(x uint64) uint64 {
	if x&3==0 {return 0}
	if x&3==1 {return ^uint64(0)}
	if x&3==2 {return 1<<63}
	return x
}
func worker(c chan uint64, x uint64){
	for range 16384 {
		x=next(x)
		if x&16!=0 { c<-word(x) } else {
			v:=<-c
			if v!=word(x){println("worker mismatch");return}
		}
	}
}
func main(){
	c:=make(chan uint64)
	x:=uint64(0xd1b54a32d192ed03)
	go worker(c,x)
	for range 16384 {
		x=next(x)
		if x&16==0 {c<-word(x)} else {
			v:=<-c
			if v!=word(x){println("parent mismatch");return}
		}
	}
	println("pass")
}`)
	compareOutputs(t, dir, "pass\n")
}

func TestWorkerSourceBoundaries(t *testing.T) {
	const worker = "func w(c chan int){c<-1}\n"
	const factory = "func page(v int)*[2048]int{p:=new([2048]int);p[2047]=v;return p}\n"
	for _, tc := range []struct{ name, source, want string }{
		{"global borrow", "var shared *int\nfunc w(c chan int){c<-*shared}\nfunc main(){c:=make(chan int); go w(c); <-c}", "cannot establish a lifetime for package variable shared of type *int"},
		{"pointer capture", "func w(c chan int,p *int){c<-*p}\nfunc main(){c:=make(chan int); x:=1;go w(c,&x);<-c}", "goroutines are unsupported for this worker signature"},
		{"second channel", worker + "func main(){a:=make(chan int);b:=make(chan int);go w(b);<-a}", "channel capacity must be a positive constant"},
		{"backward goto", worker + "func main(){c:=make(chan int); L: println(\"again\");go w(c); <-c;goto L}", "unsupported branch"},
		{"function variable", worker + "func main(){c:=make(chan int);f:=w;fp:=&f;go (*fp)(c);<-c}", "goroutines are unsupported for this worker signature"},
		{"method", "type t int\nfunc(t) w(c chan int){c<-1}\nfunc main(){c:=make(chan int);go t(1).w(c);<-c}", "goroutines are unsupported for this worker signature"},
		{"generic pointer capture", "func w[T ~int](c chan T,p *T){c<-*p}\nfunc main(){c:=make(chan int);p:=new(int);go w[int](c,p);<-c}", "goroutines are unsupported for this worker signature"},
		{"conditional helper spawn", worker + "func f(){c:=make(chan int);go w(c);<-c}\nfunc main(){f();if false{f()}}", "goroutines are unsupported outside direct worker spawns"},
		{"init spawn", worker + "func init(){c:=make(chan int);go w(c);<-c}\nfunc main(){}", "goroutines are unsupported outside direct worker spawns"},
		{"call worker twice", worker + "func main(){c:=make(chan int);go w(c);w(c)}", "channel arguments require a direct worker launch"},
		{"recursive worker", "func w(c chan int){w(c)};func main(){c:=make(chan int);go w(c);<-c}", "channel arguments require a direct worker launch"},
		{"forward competing close", "func h(c chan int){close(c)};func w(c chan int){h(c)};func main(){c:=make(chan int);go w(c);h(c)}", "cannot prove exclusive close"},
		{"capture worker channel", "func w(c chan int){func(){c<-1}()};func main(){c:=make(chan int);go w(c);<-c}", "private channel cannot be captured"},
		{"send from receive", "func w(c chan int){c<- <-c};func main(){c:=make(chan int);go w(c);<-c}", "unsupported expression RECV"},
		{"temporary send operand", factory + "func w(c chan int){c<-1;c<-page(5)[2047]};func main(){c:=make(chan int);go w(c);<-c}", "expected a borrow of live storage"},
		{"unassigned owner", factory + "func w(c chan int){var p *[2048]int;c<-1;<-c;_=p[0];p=page(1)};func main(){c:=make(chan int);go w(c);<-c}", "expected a live owner"},
		{"loop defer borrow", factory + "func note(p *[2048]int){};func w(c chan int){a:=page(17);for range 3 {defer note(a)};c<-a[2047];<-c};func main(){c:=make(chan int);go w(c);<-c}", "a deferred call in a loop requires scalar arguments"},
		{"move across backedge", "func page()*[8]int{p:=new([8]int);return p};func w(c chan *[8]int){a:=page();for range 2{q:=a;c<-q}};func main(){c:=make(chan *[8]int);go w(c);<-c}", "cannot move an enclosing owner across a loop backedge"},
		{"aliased worker channels", "func two(a, b chan int){};func main(){a:=make(chan int,1);go two(a,a)}", "worker channel arguments must be distinct"},
		{"conditional receive", worker + "func main(){c:=make(chan int);go w(c);x:=false && <-c==1; _=x}", "unsupported expression RECV"},
		{"range", worker + "func main(){c:=make(chan int);go w(c);for range c{}}", "unsupported range operand"},
		{"select", worker + "func main(){c:=make(chan int);go w(c);select{}}", "unsupported statement SELECT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.source)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary build: %v\n%s", err, out)
			}
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, "main.go:") || !strings.Contains(out, "ownership: "+tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected source-level rejection: %v\n%s", err, out)
			}
		})
	}
	for _, typ := range []string{"complex64", "complex128", "string", "**int", "*struct{}", "*struct{p *int}"} {
		t.Run(typ, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf("package main\nfunc w(c chan %s){<-c}\nfunc main(){c:=make(chan %s);go w(c)}", typ, typ))
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "unsupported parameter or result type") {
				t.Fatalf("unexpected result: %v\n%s", err, out)
			}
		})
	}
}

func TestWorkerReceiveOnly(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(c <-chan bool){b:=<-c;if b{println("pass")}}
func main(){c:=make(chan bool);go worker(c);c<-true;c<-false}`)
	// The second send forces the worker to finish. With no remaining peer,
	// main must then deadlock.
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
		e, ok := err.(*exec.ExitError)
		if !ok || e.ExitCode() != 2 || string(out) != "pass\nfatal error: all goroutines are asleep - deadlock!\n" {
			t.Fatalf("run %v: %v\n%s", flags, err, out)
		}
	}
}

func TestSharedChannelCapacity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(c chan<- int8){c<- -1}
func main(){c:=make(chan int8,0);go w(c);v:=<-c;if v== -1{println("pass")}}`)
	compareOutputs(t, dir, "pass\n")
	for _, capExpr := range []string{"hint()", "int16(small())", "int8(small())", "hint() & -1", "min(hint(),1025)", "max(hint(),0)", "min(max(hint(),-1),1025)", fmt.Sprint(ownershipabi.MaxBuffered + 1)} {
		write(t, dir, "main.go", `package main
func hint()int{println("evaluated");return 2}
func small() uint16{return 65535}
func w(c <-chan int){<-c}
func main(){n:=2;_=n;c:=make(chan int,`+capExpr+`);go w(c);c<-1;c<-2}`)
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "cannot prove shared channel capacity") {
			t.Fatalf("dynamic capacity %s: %v\n%s", capExpr, err, out)
		}
	}
}

func TestEliminatedLaunch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func w(c chan int){<-c;println("unexpected worker")}
func main(){c:=make(chan int);x:=1;if x==1{println("ok");return};go w(c)}`)
	checkProfiles(t, dir, "ok\n")
}

func TestWorkerCallEdges(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, code, want string }{
		{"nil helper", `func w(c chan int){<-c};func h(){w(nil)};func main(){c:=make(chan int);go w(c);h()}`, "channel arguments require a direct worker launch"},
		{"reenter main", `func w(c chan int){c<-1;main()};func main(){c:=make(chan int);go w(c);<-c}`, "worker may not call main.main"},
		{"public spin", `func w(c chan int){println("worker started")};func Spin(){for{}};func main(){c:=make(chan int);go w(c);Spin()}`, "main reaches potentially unbounded function main.Spin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\n"+tc.code)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, tc.want) {
					t.Fatalf("%v: want %q: %v\n%s", flags, tc.want, err, out)
				}
			}
		})
	}
}

// A leading receive precedes the remainder of the condition. The
// short-circuited side must not contribute any effects.
func TestSharedReceiveCondition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func test()bool{println("late");return false}
func worker(c chan int,b chan bool){
	if <-c==1{c<-2}
	if !<-b {b<-true}
	if <-c+1==4{c<-4}
}
func main(){
	c:=make(chan int)
	b:=make(chan bool)
	go worker(c,b)
	c<-1
	if <-c==2 || test(){println("first")}
	b<-false
	if <-b && true {println("second")}
	c<-3
	if k:=4; <-c==k{println("last")}
}`)
	checkProfiles(t, dir, "first\nsecond\nlast\n")
}

// A local copy used only for indexing can borrow the outer array on
// each iteration. Both the owner and its updated value cross the edge.
func TestWorkerArrayReborrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func page()*[8]int{return new([8]int)}
func w(c chan int){
    a:=page()
    for i:=range 2{
        c<-i
        if i==0{q:=a;q[0]++}
    }
    c<-a[0]
}
func main(){
    c:=make(chan int)
    go w(c)
    a:=<-c
    b:=<-c
    n:=<-c
    if a==0&&b==1&&n==1{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
