// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Compare every visible capacity and element with ordinary Go, including
// growth in an imported worker and in a helper shared between both Gs.
func TestWorkerSliceCapacities(t *testing.T) {
	const grow = `var s []Word
	var h uint64
	for i:=range n {
		s=append(s,Word(i))
		h=h*16777619^uint64(cap(s))
	}
	for _,x:=range s {h=h*16777619^uint64(x)}
`
	for _, typ := range []string{"uint8", "uint16", "uint32", "uint64"} {
		t.Run(typ, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "example.org/check/data"
import "example.org/check/worker"
func emit(v uint64){
	for i:=range 64 {if v&(1<<uint(i))!=0 {print("1")}else{print("0")}}
	println("")
}
func main(){c:=make(chan uint64);go worker.Run(c,40000)
	x:=<-c;emit(x)
	y:=<-c;emit(y)
	emit(data.Digest(40000))
}`)
			write(t, dir, "data/data.go", "package data\ntype Word "+typ+"\n//go:noinline\nfunc Digest(n int)uint64{"+grow+";return h}")
			write(t, dir, "worker/worker.go", "package worker\nimport \"example.org/check/data\"\ntype Word "+typ+"\n//go:noinline\nfunc Run(c chan uint64,n int){"+grow+";c<-h;c<-data.Digest(n);<-c}")
			for _, flag := range []string{"", "example.org/check=-N -l", "example.org/check/worker=-N -l", "example.org/check/data=-N -l", "all=-l", "all=-N -l"} {
				var flags []string
				if flag != "" {
					flags = []string{"-gcflags=" + flag}
				}
				run := func(flags []string) string {
					t.Helper()
					if out, err := build(t, dir, flags...); err != nil {
						t.Fatalf("build %v: %v\n%s", flags, err, out)
					}
					app := filepath.Join(dir, "app")
					if len(flags) > 0 && flags[0] == "-ownership" {
						checkHandoffSymbols(t, app, "runtime.ownershipExchangeCore")
					}
					out, err := testenv.Command(t, app).CombinedOutput()
					if err != nil || len(out) != 3*65 {
						t.Fatalf("run %v: %v %q", flags, err, out)
					}
					return string(out)
				}
				want := run(flags)
				if got := run(append([]string{"-ownership"}, flags...)); got != want {
					t.Fatalf("capacity/content checksum %s: got %q, want %q", flag, got, want)
				}
			}
		})
	}
}

func TestWorkerSliceMappings(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	path := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "inject=mremap:error=ENOMEM", "-o", path, "true").CombinedOutput(); err != nil {
		t.Skipf("requires ptrace and strace fault injection: %v %s", err, out)
	}
	for _, scenario := range []struct{ name, wop, mop string }{
		{"parked sender", "c<-cap(s)", ""},
		{"matched sender", "c<-cap(s)", "<-c;"},
		{"parked receiver", "<-c", ""},
		{"matched receiver", "<-c", "c<-1;"},
	} {
		t.Run(scenario.name, func(t *testing.T) {
			write(t, dir, "main.go", fmt.Sprintf(`package main
//go:noinline
func w(c chan int){var s []int;for i:=range 32768 {s=append(s,i)};sum:=0;for _,v:=range s{sum+=v};c<-sum;%s;println("late",len(s))}
func main(){c:=make(chan int);go w(c);x:=<-c;%sif x==32768*32767/2 {println("pass")}}`, scenario.wop, scenario.mop))
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v\n%s", err, out)
			}
			for _, errno := range []string{"native", "ENOMEM", "EPERM", "ENOSYS", "EFAULT", "EINVAL"} {
				args := []string{"-qq", "-o", path, "-e", "trace=mmap,mremap,munmap,write"}
				if errno != "native" {
					args = append(args, "-e", "inject=mremap:error="+errno)
				}
				out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
				if err != nil || string(out) != "pass\n" {
					t.Fatalf("%s: %v %q", errno, err, out)
				}
				b, err := os.ReadFile(path)
				if err != nil {
					t.Fatal(err)
				}
				lines := strings.Split(strings.TrimSpace(string(b)), "\n")
				last := len(lines) - 1
				if last < 6 || !strings.HasPrefix(lines[last-3], `write(2, "pass\n", 5)`) {
					t.Fatalf("missing shutdown marker: %s", b)
				}
				for i := range 2 {
					_, addr, ok := strings.Cut(lines[i], "= ")
					if !ok || !strings.HasPrefix(lines[i], "mmap(NULL, 32768,") || !strings.HasPrefix(lines[last-i], "munmap("+addr+", 32768)") {
						t.Fatalf("stack release order: %s", b)
					}
				}
				if !strings.HasPrefix(lines[last-2], "munmap(") {
					t.Fatalf("slice still live: %s", b)
				}
				ledger := append(lines[:last-3], lines[last-2:]...)
				checkSliceMappings(t, strings.Join(ledger, "\n"), errno)
			}
			if scenario.name == "parked sender" {
				// The two stacks are the first two mmaps. Fail acquisition
				// of the first private slice mapping, then its final release.
				for _, fault := range []string{"mmap:error=ENOMEM:when=3", "munmap:error=ENOMEM:when=1"} {
					out, err := testenv.Command(t, "strace", "-qq", "-o", path, "-e", "inject="+fault, filepath.Join(dir, "app")).CombinedOutput()
					if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 {
						t.Fatalf("%s: %v %q", fault, err, out)
					}
				}
			}
		})
	}
}

// Only buffers read after resumption must survive the send. Main
// owns the sent pointer in both cases, including during cancellation.
func TestWorkerSlicePools(t *testing.T) {
	for _, tc := range []struct {
		name, after  string
		cells, pages int
	}{
		{"last use before send", "", 1, 0},
		{"live across wait", "println(len(small),len(large))", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
//go:noinline
func fresh(v int) *int { p:=new(int); *p=v; return p }
func worker(c chan *int) {
	var small, large []int
	for i:=range 6 {small=append(small,i)}
	for i:=range 100 {large=append(large,i)}
	sum:=0
	for _,x:=range small {sum+=x}
	for _,x:=range large {sum+=x}
	p:=fresh(sum)
	c<-p
	q:=<-c
	_=*q
	`+tc.after+`
}
func main() {
	c:=make(chan *int)
	go worker(c)
	q:=<-c
	if *q==15+4950 {println("pass")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), tc.cells, tc.pages)
			}
		})
	}
}

// A growing slice uses no private allocation while it fits the compiler's
// stack buffer. With optimizations off the first append allocates a cell.
func TestWorkerSliceStackBuffer(t *testing.T) {
	for _, n := range []int{0, 3, 4, 5} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
//go:noinline
func worker(c chan int,n int) {
	var s []int
	total:=0
	for i:=range n {s=append(s,i);total+=cap(s)}
	for _,v:=range s {total+=v}
	c<-total
	<-c
	println(len(s))
}
func main(){
	c:=make(chan int)
	go worker(c,%d)
	x:=<-c
	if x>=0 {println("pass")}
}`, n))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				cells := 0
				if n > 4 || n > 0 && len(flags) > 1 {
					cells = 1
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), cells, 0)
			}
		})
	}
}

func TestOwnedAppendBorrowCapacity(t *testing.T) {
	for _, pragma := range []string{"", "//go:noinline\n"} {
		dir := setup(t)
		write(t, dir, "capacity/capacity.go", "package capacity\n"+pragma+"func Read(s []int)int{return cap(s)}")
		write(t, dir, "main.go", `package main
import "example.org/check/capacity"
//go:noinline
func f(n int)int{
	var s []int
	total:=0
	for i:=range n{s=append(s,i);total=31*total+capacity.Read(s)}
	for _,v:=range s{total+=v}
	return total
}
func main(){v:=f(3);for i:=range 16{if v&(1<<uint(i))==0{print("0")}else{print("1")}};println("")}`)
		for _, flag := range []string{"", "example.org/check=-l", "example.org/check/capacity=-l", "all=-N -l"} {
			var args []string
			if flag != "" {
				args = []string{"-gcflags=" + flag}
			}
			if out, err := build(t, dir, args...); err != nil {
				t.Fatalf("ordinary %q: %v\n%s", flag, err, out)
			}
			want, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || len(want) != 17 {
				t.Fatalf("ordinary %q: %v %q", flag, err, want)
			}
			out, err := build(t, dir, append([]string{"-ownership"}, args...)...)
			if pragma == "" && (flag == "" || flag == "example.org/check/capacity=-l") {
				if err == nil || !strings.Contains(out, "ownership: slice capacity depends on inlining this borrow") {
					t.Fatalf("ambiguous borrow %q: %v\n%s", flag, err, out)
				}
				continue
			}
			if err != nil {
				t.Fatalf("checked %q: %v\n%s", flag, err, out)
			}
			if got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(got) != string(want) {
				t.Fatalf("checked %q: %v %q, want %q", flag, err, got, want)
			}
		}
	}
}

func TestOwnershipSlicePolicyFlags(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/data"
func main(){if data.F(4)>0{println("ok")}}`)
	write(t, dir, "data/data.go", `package data
//go:noinline
func F(n int)int{var s []int;v:=0;for i:=range n{s=append(s,i);v+=cap(s)};for _,x:=range s{v+=x};return v}`)
	for _, tc := range []struct{ flag, want string }{
		{"example.org/check=-N", "use -N -l together"},
		{"example.org/check/data=-N", "use -N -l together"},
		{"example.org/check=-d=variablemakethreshold=64", "default stack-buffer policy"},
		{"example.org/check/data=-d=variablemakethreshold=0", "default stack-buffer policy"},
		{"example.org/check/data=-d=variablemakehash=n", "default stack-buffer policy"},
	} {
		if out, err := build(t, dir, "-ownership", "-gcflags="+tc.flag); err == nil || !strings.Contains(out, tc.want) {
			t.Fatalf("%s: expected %q, got %v\n%s", tc.flag, tc.want, err, out)
		}
	}
}

// The first array must survive the overlapping copy. Cancellation at
// the second send must retire only the replacement, before either stack.
func TestSpreadCancel(t *testing.T) {
	const size = 1 << 17
	b := make([]byte, size)
	grown := cap(append(b, b...))
	for _, tc := range []struct {
		name, build, trace string
		releases           []uint64
		mappings           []int
	}{
		{"fresh", "b=append(b,input...)", "A B 1 2 -1 write -2 -B -A", []uint64{size, uint64(grown)}, []int{size, grown}},
		{"pooled", "b=append(b,input[:16384]...);b=append(b,input[16384:]...)", "A B 1 write -1 -B -A", []uint64{65536, size, uint64(grown)}, []int{grown}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
const input=%q
func worker(c chan int){
 var b []byte
 %s
 b=append(b,b...)
 if len(b)==2*len(input)&&b[len(b)-1]=='z'{c<-len(b)}
 c<-0
 println("late",len(b))
}
func main(){c:=make(chan int);go worker(c);n:=<-c;if n==2*len(input){println("pass")}}`, strings.Repeat("z", size), tc.build))
			checkLedgerProfiles(t, dir, func(r io.Reader) error {
				var sizes []uint64
				stats, err := readLedger(r, "pass\n", func(g generation, _ uint64) { sizes = append(sizes, g.size) })
				if err != nil {
					return err
				}
				if !slices.Equal(sizes, tc.releases) || stats.peakObjects != 2 {
					return fmt.Errorf("release sizes %v, want %v with overlapping lifetimes: %+v", sizes, tc.releases, stats)
				}
				return nil
			})
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.trace, tc.mappings...)
			}
		})
	}
}

// Main receives the first message in every case. Only the completed exchange permits
// execution after the second wait. Cancellation drops the two independent
// allocations while the worker's stack is still mapped.
func TestWorkerFrameMapping(t *testing.T) {
	for _, tc := range []struct{ name, exchange, driver, trace string }{
		{"matched select send", "select{case <-ch:println(1);case ch<-len(s):println(2)}", "if <-ch!=7{return}", "A B 1 2 write -2 -1 -B -A"},
		{"matched select receive", "select{case <-ch:println(1);case ch<-len(s):println(2)}", "ch<-7", "A B 1 2 write -2 -1 -B -A"},
		{"matched selected pair", "select{case _,ok:= <-ch:println(ok);case ch<-len(s):println(2)}", "ch<-7", "A B 1 2 write -2 -1 -B -A"},
		{"matched pair", "_,ok:= <-ch;println(ok)", "ch<-7", "A B 1 2 write -2 -1 -B -A"},
		{"cancel wait", "select{case <-ch:case ch<-len(s):}", "", "A B 1 2 write -2 -1 -B -A"},
		{"cancel pair", "if _,ok:= <-ch;!ok{return}", "", "A B 1 2 write -2 -1 -B -A"},
		{"cancel selected pair", "select{case _,ok:= <-ch:if !ok{return};case <-ch:}", "", "A B 1 2 write -2 -1 -B -A"},
		{"selected receive", "select{case <-ch:case <-ch:}", "ch<-7;if <-ch!=42{return}", "A B 1 2 -1 -2 -B write -A"},
		{"selected send", "select{case ch<-len(s):case ch<-len(s):}", "if <-ch!=7{return};if <-ch!=42{return}", "A B 1 2 -1 -2 -B write -A"},
		{"cancel send", "ch<-len(s)", "", "A B 1 2 write -2 -1 -B -A"},
		{"cancel receive", "<-ch", "", "A B 1 2 write -2 -1 -B -A"},
		{"complete send", "ch<-len(s)", "if <-ch!=7{return};if <-ch!=42{return}", "A B 1 2 -1 -2 -B write -A"},
		{"complete receive", "<-ch", "ch<-7;if <-ch!=42{return}", "A B 1 2 -1 -2 -B write -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", fixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(ch chan int){
	result:=0
	{
		s:=leaf.New()
		b:=leaf.Spare()
		s[0]=40
		b=append(b,2)
		ch<-len(b)
		`+tc.exchange+`
		result=int(leaf.Sum(s))+int(b[0])
	}
	ch<-result
}
func main(){
	ch:=make(chan int)
	go worker(ch)
	if <-ch!=1{return}
	`+tc.driver+`
	println("pass")
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.trace, 2*8201, 8193)
			}
		})
	}
}

// A live view holds the original mapping even after the worker parks.
// Cancellation must release both generations before unmapping its stack.
func TestLiveViewWorker(t *testing.T) {
	const size = 1 << 17
	b := make([]byte, size)
	grown := cap(append(b, b...))
	for _, tc := range []struct{ name, driver string }{
		{"cancel", ""},
		{"resume", "if <-ch!=42{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func Full()[]byte{return make([]byte,131072)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(ch chan int){
 b:=leaf.Full()
 b[0]=40
 v:=b[:1]
 b=append(b,b...)
 b[0]=2
 ch<-len(b)
 select{case ch<-int(v[0])+int(b[0]):case <-ch:}
}
func main(){ch:=make(chan int);go worker(ch);if <-ch!=262144{return};`+tc.driver+`;println("pass")}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A B 1 2 write -1 -2 -B -A", size, grown)
			}
		})
	}
}

// The second registration retires the first mapping. Cancellation
// while parked must release only the two generations still held.
func TestLoopViewWorker(t *testing.T) {
	const size = 1 << 17
	first := make([]byte, size)
	second := append(first, first...)
	third := append(second, second...)
	for _, tc := range []struct{ name, bind, send, first, driver string }{
		{"cancel", "v:=b[:1]", "int(v[0])+1", "41", ""},
		{"resume", "v:=b[:1]", "int(v[0])+1", "41", "if <-ch!=42{return}"},
		{"cancel siblings", "v:=b[:1];w:=b", "int(v[0])+int(w[0])", "80", ""},
		{"resume siblings", "v:=b[:1];w:=b", "int(v[0])+int(w[0])", "80", "if <-ch!=82{return}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func Full()[]byte{return make([]byte,131072)}
`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(ch chan int){
 b:=leaf.Full()
 b[0]=40
 for range 2{
  `+tc.bind+`
  b=append(b,b...)
  b[0]++
  ch<-len(b)
  select{case ch<-`+tc.send+`:case <-ch:}
 }
}
func main(){
 ch:=make(chan int)
 go worker(ch)
 if <-ch!=262144|| <-ch!=`+tc.first+`|| <-ch!=524288{return}
 `+tc.driver+`
 println("pass")
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A B 1 2 -1 3 write -2 -3 -B -A", size, cap(second), cap(third))
			}
		})
	}
}

// Keep independent backing arrays live in main, a parent worker and a
// child. Main returns while the others can still be parked. A resumed
// frame must run its drops without continuing the loop or timer body.
func TestSchedulerFrameLifetimes(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "time"
func makeBuffer(n int) []byte {
	size:=min(max(n,0),16384)
	b:=make([]byte,size)
	return b
}
func child(c chan<- int,d chan int){
	q:=makeBuffer(12345)
	d<-len(q)
	time.Sleep(time.Hour)
	println(len(q))
}
func worker(c chan<- int,d chan int){
	p:=makeBuffer(10001)
	go child(c,d)
	n:=<-d
	c<-len(p)+n
	for {if len(p)==0{return}}
}
func main(){
	p:=makeBuffer(8193)
	c:=make(chan int)
	d:=make(chan int)
	go worker(c,d)
	select{
	case x:=<-c:println(len(p)+x)
	case y:=<-c:println(len(p)+y)
	}
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		drops := make(map[uint64]int)
		_, err := readLedger(pipe, "30539\n", func(g generation, _ uint64) { drops[g.size]++ })
		if err != nil {
			return err
		}
		for _, size := range []uint64{8193, 10001, 12345} {
			if drops[size] != 1 {
				return fmt.Errorf("releases of %d bytes: %v", size, drops)
			}
		}
		return nil
	})
}
