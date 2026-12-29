// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// Each active frame lends an interior pointer to its child. Reading it
// after returning also checks that growth preserves outstanding borrows.
const recursiveStack = `package main
func walk(n int, p *int) int{
	if n<=0{return *p}
	var a [128]int
	a[37]=n
	v:=walk(n-1,&a[37])
	return v+a[37]+*p
}
`

func TestRecursiveStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func main(){
	x:=0
	if walk(4096,&x)==16781312 && walk(4096,&x)==16781312 { println("pass") }
}`)
	checkProfiles(t, dir, "pass\n")
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace, app).CombinedOutput()
	if err != nil || string(out) != "pass\n" {
		t.Fatalf("trace: %v %q", err, out)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	const total = ownershipabi.MaxStackGrowth + ownershipabi.MinStackGrowth
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) < 5 || !strings.HasPrefix(lines[0], fmt.Sprintf("mmap(NULL, %d, PROT_NONE, ", total)) {
		t.Fatalf("missing stack reservation or growth: %s", data)
	}
	var base uintptr
	fields := strings.Fields(lines[0])
	if _, err := fmt.Sscanf(fields[len(fields)-1], "0x%x", &base); err != nil {
		t.Fatal(err)
	}
	match := func(i int, want string) {
		t.Helper()
		if !strings.HasPrefix(lines[i], want) || !strings.HasSuffix(lines[i], "= 0") {
			t.Fatalf("line %d: %q, want %q", i, lines[i], want)
		}
	}
	size := ownershipabi.StackSize
	match(1, fmt.Sprintf("mprotect(%#x, %d, PROT_READ|PROT_WRITE)", base+uintptr(total-size), size))
	for i := 2; i < len(lines)-1; i++ {
		if size >= ownershipabi.MaxStackGrowth {
			t.Fatalf("grew through guard: %s", data)
		}
		match(i, fmt.Sprintf("mprotect(%#x, %d, PROT_READ|PROT_WRITE)", base+uintptr(total-2*size), size))
		size *= 2
	}
	if size <= ownershipabi.MinStackGrowth {
		t.Fatalf("expected growth past the minimum reservation: %s", data)
	}
	match(len(lines)-1, fmt.Sprintf("munmap(%#x, %d)", base, total))
	// A failed extension must stop before the next frame is entered.
	out, err = testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "inject=mprotect:error=ENOMEM:when=2", app).CombinedOutput()
	if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || len(out) != 0 {
		t.Fatalf("failed growth: %v %q", err, out)
	}
}

func TestRecursiveStackLimit(t *testing.T) {
	testenv.MustHaveExecPath(t, "prlimit")
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func main(){x:=0;if walk(2048,&x)==4196352{println("grew")};_=walk(100000,&x);println("bad")}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		out, err := testenv.Command(t, "prlimit", "--as=16777216", "--", filepath.Join(dir, "app")).CombinedOutput()
		if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || string(out) != "grew\n" {
			t.Fatalf("stack limit: %v %q", err, out)
		}
	}
}

func TestRecursiveStackWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func w(c chan int){x:=0;c<-walk(4096,&x)}
func main(){c:=make(chan int);go w(c);if <-c==16781312 {println("pass")}}
`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecursiveStackOwners(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func cell(i int)*int{p:=new(int);*p=i;return p}
func inc(p *int){*p++}
func Sum(n int,x int)int{
	if n<=0{return x}
	p:=cell(n)
	defer inc(p)
	return Sum(n-1,x)+*p
}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){if leaf.Sum(1600,3)==1280803{println("pass")}}
`)
	checkProfiles(t, dir, "pass\n")
}

func TestRecursiveStackReservations(t *testing.T) {
	for _, tc := range []struct {
		name, main, worker string
		grow               [2]bool
	}{
		{"worker", "160400", "walk(400,&x)", [2]bool{false, true}},
		{"main", "walk(400,&x)", "160400", [2]bool{true, false}},
		{"both", "walk(400,&x)", "walk(400,&x)", [2]bool{true, true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recursiveStack+`
func w(c chan int){x:=0;_=x;c<-`+tc.worker+`}
func main(){x:=0;_=x;c:=make(chan int);go w(c);v:=`+tc.main+`;if <-c==v{println("pass")}}
`)
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			app := filepath.Join(dir, "app")
			checkStackBudgets(t, app, [2]int{ownershipabi.StackSize, ownershipabi.StackSize}, tc.grow)
			if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
				t.Fatalf("growth: %v %q", err, out)
			}
		})
	}
}

// An older frame and its owner must survive extensions, and each page
// must be unmapped on its own return before main writes the result.
func TestRecursiveStackRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func sum(n int,from *[1024]int)int{
	if n<=0{return from[0]}
	var frame [1024]int
	frame[0]=n
	p:=leaf.New(n)
	value:=sum(n-1,&frame)
	return value+p[0]+from[0]
}
func main(){
	var root [1024]int
	if sum(4,&root)==20{println("pass")}
}`)
	const page = 2048 * 8
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", ownershipabi.MaxStackGrowth+ownershipabi.MinStackGrowth, page, page, page, page)
	}
}

// Enter through the small frame. The larger activation is reachable
// only across an edge cut by the stack-height pass. The growth step
// must include it before control can reach its own entry guard.
func TestMutualStack(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
func Walk(n int, p *int) int{
 if n<=0{return *p}
 x:=n
 v:=wide(n-1,&x)
 return v+x+*p
}
func wide(n int,p *int) int{
 if n<=0{return *p}
 var a [4096]int
 a[4095]=n
 v:=Walk(n-1,&a[4095])
 return v+a[4095]+*p
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan int){ x:=0;c<-leaf.Walk(32,&x) }
func main(){
 c:=make(chan int)
 go worker(c)
 x:=0
 a:=leaf.Walk(31,&x)
 b:=<-c
 if a==992&&b==1056{println("pass")}
}`)
	checkProfiles(t, dir, "pass\n")
}

func TestMutualStackRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func a(n uint)int{if n==0{return 0};p:=leaf.New(int(n));s:=b(n-1);return s+p[0]}
func b(n uint)int{if n==0{return 0};p:=leaf.New(int(n));s:=c(n-1);return s+p[0]}
func c(n uint)int{if n==0{return 0};p:=leaf.New(int(n));s:=a(n-1);return s+p[0]}
func main(){if a(4)==10{println("pass")}}`)
	const page = 2048 * 8
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v %s", err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", ownershipabi.MaxStackGrowth+ownershipabi.MinStackGrowth, page, page, page, page)
	}
}

func TestMutualStackReject(t *testing.T) {
	dir := setup(t)
	const src = `package main
func a(n int)int{if n<=0{return 0};return b(n-1)+1}
func b(n int)int{if n<=0{return 0};return a(n-1)+1}
func main(){if a(4)==4{println("pass")}}`
	for _, tc := range []struct{ name, from, to string }{
		{"increase", "a(n-1)", "a(n+1)"},
		{"reset", "return a(n-1)", "n=3;return a(n-1)"},
		{"base", "return 0", "return b(n-1)"},
		{"signed", "n<=0", "n==-1"},
		{"hidden", "return b(n-1)", "if n>40{return a(n)};return b(n-1)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", strings.Replace(src, tc.from, tc.to, 1))
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "unbounded call chain") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("%v %s", err, out)
			}
		})
	}
}

// The first mapping is the stack. Each recursive frame then acquires
// one page and defers an observation of it. The caller's deferred
// handler must run after all four pages have been released.
func TestRecursiveUnwindRelease(t *testing.T) {
	const small, full = ownershipabi.MinStackGrowth, ownershipabi.MaxStackGrowth
	for _, tc := range []struct {
		name, base, start, setup, step string
		limit                          int
	}{
		{"explicit", "panic(from[0])", "4", "", "n-1", full},
		{"implicit", "return from[0]/n", "4", "", "n-1", full},
		{"shift", "panic(from[0])", "15", "", "n>>1", small},
		{"parent", "panic(from[0])", "15", "", "(n-1)/2", small},
		{"saved parent", "return from[0]/n", "15", "x:=n-1;next:=x>>1", "next", small},
		{"copied step", "panic(from[0])", "4", "x:=n-1;next:=x", "next", full},
		{"copied division", "return from[0]/n", "1000", "x:=n;next:=x/10", "next", small},
		{"division", "return from[0]/n", "1000", "", "n/10", small},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page,n int){if p[0]!=n{println("bad")}}
func walk(n int,from *[1024]int)int{
	if n<=0{`+tc.base+`}
	var frame [1024]int
	frame[0]=n
	p:=leaf.New(n)
	defer check(p,n)
	`+tc.setup+`
	value:=walk(`+tc.step+`,&frame)
	return value+p[0]+from[0]
}
func main(){
	var root [1024]int
	x:=42
	defer func(){if recover()!=nil&&x==42{println("pass")}}()
	x=walk(`+tc.start+`,&root)
}`)
			checkFourReleases(t, dir, tc.limit)
		})
	}
}

// The second counter increases at the outer step. Each step owns one
// page and lends a stack frame to its child. Neither obligation ends
// when the inner counter resets.
func TestRecursiveMeasureRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func check(p *leaf.Page,n int){if p[0]!=n{println("bad")}}
func walk(row, col int, from *[1024]int)int{
	if row<=0 && col<=0{panic(from[0])}
	var frame [1024]int
	n:=2*row+col
	frame[0]=n
	p:=leaf.New(n)
	defer check(p,n)
	if col>0{return walk(row,col-1,&frame)+p[0]+from[0]}
	if row>0{return walk(row-1,1,&frame)+p[0]+from[0]}
	return -1
}
func main(){
	var root [1024]int
	x:=42
	defer func(){if recover()!=nil&&x==42{println("pass")}}()
	x=walk(2,0,&root)
}`)
	checkFourReleases(t, dir, ownershipabi.MaxStackGrowth)
}

func checkFourReleases(t *testing.T, dir string, limit int) {
	t.Helper()
	compareOutputs(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		const page = 16384
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 3 4 5 -5 -4 -3 -2 write -1", limit+ownershipabi.MinStackGrowth, page, page, page, page)
	}
}

func TestRecursiveStackFaults(t *testing.T) {
	testenv.MustHaveExecPath(t, "strace")
	dir := setup(t)
	write(t, dir, "main.go", recursiveStack+`
func main(){v:=0;if walk(4096,&v)==16781312{println("pass")}}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	for _, tc := range []struct {
		name, injection string
		limit           int
		success         bool
	}{
		{"retry", "mmap:error=ENOMEM:when=1", ownershipabi.MaxStackGrowth / 2, true},
		{"minimum", "mmap:error=ENOMEM", 0, false},
		{"denied", "mmap:error=EPERM:when=1", 0, false},
		{"initial pages", "mprotect:error=ENOMEM:when=1", ownershipabi.MaxStackGrowth, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "trace=mmap,mprotect,munmap", "-e", "inject="+tc.injection, app).CombinedOutput()
			if tc.success {
				if err != nil || string(out) != "pass\n" {
					t.Fatalf("retry: %v %q", err, out)
				}
			} else if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("failure: %v %q", err, out)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if tc.limit == 0 {
				want := 1
				if tc.name == "minimum" {
					for size := ownershipabi.MaxStackGrowth; size > ownershipabi.MinStackGrowth; size /= 2 {
						want++
					}
				}
				if len(lines) != want {
					t.Fatalf("expected %d failed reservations: %s", want, data)
				}
				for i, line := range lines {
					size := ownershipabi.MinStackGrowth + (ownershipabi.MaxStackGrowth >> i)
					if !strings.HasPrefix(line, fmt.Sprintf("mmap(NULL, %d, PROT_NONE,", size)) || !strings.Contains(line, "= -1") {
						t.Fatalf("unexpected retry: %s", line)
					}
				}
				return
			}
			total := tc.limit + ownershipabi.MinStackGrowth
			var base uintptr
			for _, line := range lines {
				if strings.HasPrefix(line, fmt.Sprintf("mmap(NULL, %d, PROT_NONE,", total)) {
					_, result, _ := strings.Cut(line, "= ")
					if _, err := fmt.Sscanf(result, "0x%x", &base); err != nil {
						t.Fatal(err)
					}
				}
			}
			last := lines[len(lines)-1]
			if base == 0 || !strings.HasPrefix(last, fmt.Sprintf("munmap(%#x, %d)", base, total)) || !strings.HasSuffix(last, "= 0") {
				t.Fatalf("missing matching release: %s", data)
			}
		})
	}
}

func TestRecursiveStackReuse(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nimport \"sync\"\n"+strings.TrimPrefix(recursiveStack, "package main\n")+`
func visit(n int)int{v:=0;return walk(n,&v)}
func main(){
	var wg sync.WaitGroup
	var out [4]int
	for round:=range 17{
		for i:=range 4{
			wg.Go(func(){out[i]=visit(1100+round+i)})
		}
		wg.Wait()
		for i,x:=range out{
			n:=1100+round+i
			if x!=n*(n+1){return}
		}
	}
	println("pass")
}`)
	checkProfiles(t, dir, "pass\n")
}

// The initial mapping and the guard must accommodate a large, non-power-
// of-two activation. Never halve a failed reservation below this budget.
func TestLargeRecursiveStack(t *testing.T) {
	dir := setup(t)
	body := strings.Replace(recursiveStack, "[128]int", "[163840]int", 1)
	write(t, dir, "main.go", body+`
func main(){x:=0;if walk(4,&x)==20 {println("pass")}}`)
	checkProfiles(t, dir, "pass\n")
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	budgets, _ := readStackBudgets(t, app)
	budget := budgets[0]
	const page = ownershipabi.StackPageSize
	guard := max(budget[0], (budget[1]+page-1)/page*page)
	if guard <= ownershipabi.MinStackGrowth || guard >= 2*ownershipabi.MinStackGrowth || budget[1] == 0 {
		t.Fatalf("unexpected stack budget %v", budget)
	}
	for _, fail := range []bool{false, true} {
		args := []string{"-qq", "-o", trace, "-e", "trace=mmap,mprotect,munmap"}
		if fail {
			args = append(args, "-e", "inject=mmap:error=ENOMEM")
		}
		out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput()
		data, readErr := os.ReadFile(trace)
		if readErr != nil {
			t.Fatal(readErr)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		limit := uint64(ownershipabi.MaxStackGrowth)
		if fail {
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("exhausted reservation: %v %q", err, out)
			}
			for _, line := range lines {
				if limit < guard || !strings.HasPrefix(line, fmt.Sprintf("mmap(NULL, %d, PROT_NONE,", guard+limit)) || !strings.Contains(line, "= -1") {
					t.Fatalf("unexpected reservation retry: %s", data)
				}
				limit /= 2
			}
			if limit >= guard {
				t.Fatalf("missing reservation retry: %s", data)
			}
			continue
		}
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("trace: %v %q", err, out)
		}
		size := guard + limit
		if len(lines) < 4 || !strings.HasPrefix(lines[0], fmt.Sprintf("mmap(NULL, %d, PROT_NONE,", size)) {
			t.Fatalf("unexpected reservation: %s", data)
		}
		_, base, _ := strings.Cut(lines[0], "= ")
		last := lines[len(lines)-1]
		if !strings.HasPrefix(last, fmt.Sprintf("munmap(%s, %d)", base, size)) || !strings.HasSuffix(last, "= 0") {
			t.Fatalf("unmatched release: %s", data)
		}
	}
}
