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
	"regexp"
	"strconv"
	"strings"
	"testing"
)

// Every worker must start before any of them can complete. Splitting
// this launch into independent batches would deadlock.
func TestWorkerGrowth(t *testing.T) {
	for _, n := range []int{63, 64, 65, 127, 128, 129, 255, 256, 257, 513, 1025} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func wait(ready chan<- int,gate <-chan int,out chan<- int,i int){
	ready<-i
	<-gate
	out<-i
}
func main(){
	const n=%d
	ready:=make(chan int)
	gate:=make(chan int)
	out:=make(chan int)
	for i:=range n{go wait(ready,gate,out,i)}
	var started,finished [n]bool
	for range n{v:=<-ready;if v<0||v>=n||started[v]{return};started[v]=true}
	close(gate)
	for range n{v:=<-out;if v<0||v>=n||finished[v]{return};finished[v]=true}
	println("ok")
}`, n))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestWorkerGrowthSelect(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func wait(ready chan<- int,left,right <-chan int,out chan<- int,i int){
	ready<-i
	select{
	case <-left: out<-i
	case <-right: out<- -1
	}
}
func main(){
	const n=299
	ready:=make(chan int)
	left:=make(chan int)
	right:=make(chan int)
	out:=make(chan int)
	for i:=range n{go wait(ready,left,right,out,i)}
	for range n{<-ready}
	close(left)
	var seen [n]bool
	for range n{v:=<-out;if v<0||v>=n||seen[v]{return};seen[v]=true}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

// Hold an independently mapped owner on every suspended stack. The
// worker table has to remain live through cancellation, including
// selections queued before a later block was allocated.
func TestWorkerGrowthRelease(t *testing.T) {
	const prelude = `package main
type page [2048]int
//go:noinline
func cell(i int)*page{p:=new(page);p[0]=i;return p}
func wait(ready chan<- int, a,b <-chan int,i int){
	p:=cell(i)
	ready<-p[0]
	select {
	case <-a: p[0]++
	case <-b: p[0]--
	}
	println("late")
}
func main(){
	ready:=make(chan int)
	a:=make(chan int)
	b:=make(chan int)
	for i:=range 64{go wait(ready,a,b,i)}
	for range 64{<-ready}
	for i:=range 193{go wait(ready,a,b,i)}
	for range 193{<-ready}
`
	for _, tc := range []struct {
		name, body, want string
		code             int
	}{
		{"cancel", `println("pass")`, "pass\n", 0},
		{"deadlock", `<-ready`, "fatal error: all goroutines are asleep - deadlock!\n", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			requireWorkerTrace(t)
			dir := setup(t)
			write(t, dir, "main.go", prelude+tc.body+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				trace := filepath.Join(dir, "trace")
				out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace, filepath.Join(dir, "app")).CombinedOutput()
				code := 0
				if e, ok := err.(*exec.ExitError); ok {
					code = e.ExitCode()
				} else if err != nil {
					t.Fatal(err)
				}
				if code != tc.code || string(out) != tc.want {
					t.Fatalf("%v: exit %d, output %q", flags, code, out)
				}
				checkStackRuns(t, trace, 258, stackRuns{full: 4}, 260, 0)
			}
		})
	}
}

// At the first launch above the inline limit, a single group reservation
// can cover all but the final worker. If the kernel refuses it, each
// worker must still be able to obtain a separate guarded stack.
func TestWorkerStackRunFallback(t *testing.T) {
	requireWorkerTrace(t)
	// The worker directory grows above 64. Its allocation precedes
	// the first stack reservation. A failed reservation can be retried
	// if a complete group remains after the individual fallback.
	for _, tc := range []struct {
		n, blocks          int
		inject             string
		denied, full, tail int
	}{
		{63, 0, "", 0, 0, 0},
		{64, 0, "", 0, 1, 0},
		{64, 0, "2", 1, 0, 0},
		{65, 1, "", 0, 1, 0},
		{65, 1, "3", 1, 1, 0},
		{65, 1, "3..5+2", 2, 0, 0},
		{66, 1, "", 0, 1, 2},
		{66, 1, "4", 1, 1, 0}, // failed tail, two single stacks
		{67, 1, "4", 1, 1, 2}, // retry after one single stack
		{127, 1, "", 0, 1, 63},
		{128, 1, "", 0, 2, 0},
		{129, 2, "", 0, 2, 0},
		{130, 2, "", 0, 2, 2},
	} {
		t.Run(fmt.Sprintf("%d/deny%d", tc.n, tc.denied), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func wait(ready chan<- int, gate <-chan int, done chan<- int){
	ready<-1
	<-gate
	done<-1
}
func main(){
	const n=%d
	ready:=make(chan int)
	gate:=make(chan int)
	done:=make(chan int)
	for range n{go wait(ready,gate,done)}
	for range n{<-ready}
	close(gate)
	for range n{<-done}
	println("ok")
}`, tc.n))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				trace := filepath.Join(dir, "trace")
				args := []string{"-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace}
				if tc.inject != "" {
					args = append(args, "-e", "inject=mmap:error=ENOMEM:when="+tc.inject)
				}
				args = append(args, filepath.Join(dir, "app"))
				if out, err := testenv.Command(t, "strace", args...).CombinedOutput(); err != nil || string(out) != "ok\n" {
					t.Fatalf("%v: %v %q", flags, err, out)
				}
				checkStackRuns(t, trace, tc.n+1, stackRuns{tc.full, tc.tail}, tc.blocks, tc.denied)
			}
		})
	}
}

// Disjoint parent and child reservations can retire in alternating
// order. A single barrier normally retires long contiguous runs. Allow
// for partial end runs and separate reservations at arbitrary addresses.
func TestInterleavedStackReleases(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		name                   string
		capacity, slots, limit int
	}{
		// One parent matches main's receive, then capacity more
		// publish into the buffer. Each retires a reusable stack
		// before the first child needs one.
		{"childworkers", 0, 258, 24},
		{"childworkers", 1, 257, 24},
		{"childworkers", 32, 226, 24},
		{"childworkers", 63, 195, 24},
		{"childworkers", 64, 194, 24},
		{"childworkers", 65, 193, 24},
		{"widegate", -1, 258, 10},
		{"branchworkers", -1, 289, 20},
	} {
		name := tc.name
		if tc.capacity >= 0 {
			name += "/" + strconv.Itoa(tc.capacity)
		}
		t.Run(name, func(t *testing.T) {
			dir := setup(t)
			source, err := os.ReadFile(filepath.Join("testdata", "bench", tc.name, "main.go"))
			if err != nil {
				t.Fatal(err)
			}
			program := string(source)
			if tc.capacity >= 0 {
				const makeChan = "make(chan int, 32)"
				if strings.Count(program, makeChan) != 1 {
					t.Fatal("missing worker buffer")
				}
				program = strings.Replace(program, makeChan, fmt.Sprintf("make(chan int, %d)", tc.capacity), 1)
			}
			write(t, dir, "main.go", program)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				// A terminal child launch publishes at the parent's
				// exit, so the next worker can reuse the retired stack
				// even when the compiler cannot inline the parent.
				slots, limit := tc.slots, tc.limit
				runs := stackRuns{(slots - 1) / ownershipabi.InlineWorkers, (slots - 1) % ownershipabi.InlineWorkers}
				if runs.tail == 1 {
					runs.tail = 0
				}
				trace := traceWorkerStacks(t, dir, flags...)
				if count := checkStackRuns(t, trace, slots, runs, 3, 0); count > limit {
					t.Fatalf("%d stack releases, want at most %d", count, limit)
				}
			}
		})
	}
}

func traceWorkerStacks(t *testing.T, dir string, flags ...string) string {
	t.Helper()
	if out, err := build(t, dir, flags...); err != nil {
		t.Fatalf("build %v: %v %s", flags, err, out)
	}
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
		t.Fatalf("%v: %v %q", flags, err, out)
	}
	return trace
}

type stackRuns struct {
	full int // complete reservations
	tail int // slots in a final partial reservation, if any
}

// Model each slot independently. A reservation starts inaccessible and
// must open exactly the upper half. A single stack arrives writable and
// must protect exactly the lower half. Neither half may be released
// until its slot has the expected guard.
func checkStackRuns(t *testing.T, path string, wantSlots int, wantRuns stackRuns, wantOther, wantDenied int) int {
	t.Helper()
	return checkSizedStackRuns(t, path, ownershipabi.StackSize, wantSlots, wantRuns, wantOther, wantDenied)
}

func checkSizedStackRuns(t *testing.T, path string, size uint64, wantSlots int, wantRuns stackRuns, wantOther, wantDenied int) int {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	stride := 2 * size
	run := stride * ownershipabi.InlineWorkers
	mapping := regexp.MustCompile(`^mmap\(NULL, ([0-9]+), (PROT_NONE|PROT_READ\|PROT_WRITE), .* = (0x[0-9a-f]+)$`)
	protect := regexp.MustCompile(`^mprotect\((0x[0-9a-f]+), ([0-9]+), (PROT_NONE|PROT_READ\|PROT_WRITE)\)\s+= 0$`)
	release := regexp.MustCompile(`^munmap\((0x[0-9a-f]+), ([0-9]+)\)\s+= 0$`)
	num := func(s string) uint64 {
		u, err := strconv.ParseUint(s, 0, 64)
		if err != nil {
			t.Fatal(err)
		}
		return u
	}
	live := make(map[uint64]string)
	others := make(map[uint64]uint64)
	var first, last uint64
	var slots, reservations, extra, releases, denied int
	var runs stackRuns
	rejected := regexp.MustCompile(`^mmap\(NULL, ([0-9]+), PROT_NONE, .* = -1 ENOMEM .*\(INJECTED\)$`)
	for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
		switch {
		case strings.HasPrefix(line, "mmap("):
			if failure := rejected.FindStringSubmatch(line); failure != nil {
				if n := num(failure[1]); n < 2*stride || n > run || n%stride != 0 {
					t.Fatalf("unexpected failed reservation: %s", line)
				}
				denied++
				continue
			}
			m := mapping.FindStringSubmatch(line)
			if m == nil {
				t.Fatalf("unexpected mapping: %s", line)
			}
			n, base := num(m[1]), num(m[3])
			if first == 0 {
				first = base
			}
			if n != stride && n != run && m[2] != "PROT_NONE" {
				if others[base] != 0 || live[base] != "" {
					t.Fatalf("mapping reused: %s", line)
				}
				others[base] = n
				extra++
				continue
			}
			reservations++
			switch {
			case n == stride && m[2] == "PROT_READ|PROT_WRITE":
			case n == run && m[2] == "PROT_NONE":
				runs.full++
			case n >= 2*stride && n < run && n%stride == 0 && m[2] == "PROT_NONE" && runs.full != 0 && runs.tail == 0:
				runs.tail = int(n / stride)
			default:
				t.Fatalf("unexpected stack reservation: %s", line)
			}
			for off := uint64(0); off < n; off += stride {
				if live[base+off] != "" || others[base+off] != 0 {
					t.Fatalf("stack reused: %s", line)
				}
				live[base+off] = m[2]
				slots++
			}
		case strings.HasPrefix(line, "mprotect("):
			m := protect.FindStringSubmatch(line)
			if m == nil || num(m[2]) != size {
				t.Fatalf("unexpected protection: %s", line)
			}
			base, want := num(m[1]), "PROT_READ|PROT_WRITE"
			if m[3] != "PROT_NONE" {
				base -= size
				want = "PROT_NONE"
			}
			if live[base] != want {
				t.Fatalf("wrong stack half or repeated operation: %s", line)
			}
			live[base] = "guarded"
		case strings.HasPrefix(line, "munmap("):
			m := release.FindStringSubmatch(line)
			if m == nil {
				t.Fatalf("unexpected release: %s", line)
			}
			last = num(m[1])
			n := num(m[2])
			if n != 0 && others[last] == n {
				delete(others, last)
				continue
			}
			if n == 0 || n > run || n%stride != 0 {
				t.Fatalf("invalid stack range: %s", line)
			}
			releases++
			for off := uint64(0); off < n; off += stride {
				if live[last+off] != "guarded" {
					t.Fatalf("unprotected or duplicate release: %s", line)
				}
				delete(live, last+off)
			}
		default:
			t.Fatalf("unexpected event: %s", line)
		}
	}
	if denied != wantDenied {
		t.Errorf("got %d rejected reservations, want %d", denied, wantDenied)
	}
	if first != last || len(live) != 0 || len(others) != 0 || slots != wantSlots || runs != wantRuns || extra != wantOther || wantRuns.full > 0 && releases >= slots {
		t.Fatalf("first %#x, last %#x, %d live stacks, %d other mappings live, %d slots in %+v runs (want %+v), %d releases, %d other mappings", first, last, len(live), len(others), slots, runs, wantRuns, releases, extra)
	}
	t.Logf("%d guarded stacks, %d reservations, %d releases, %d other mappings", slots, reservations, releases, extra)
	return releases
}

// Each child returns before main acknowledges the next launch. A long
// stream needs just one guarded child stack, even when main runs between
// launches. The producer and main each keep their own live stack.
func TestWorkerStreamStacks(t *testing.T) {
	requireWorkerTrace(t)
	for _, width := range []int{128, ownershipabi.StackSize, 64 << 10} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			dir := setup(t)
			prefix, _, _ := strings.Cut(ownedStackFixture(1, width), "func main()")
			write(t, dir, "main.go", prefix+`
func leaf(out, ack chan int, i int) { out <- f0(i) }
func stream(out, ack chan int, n int) {
	for i := range n {
		go leaf(out, ack, i)
		if <-ack != i { return }
	}
	out <- n
}
func main() {
	out := make(chan int)
	ack := make(chan int)
	go stream(out, ack, 4096)
	for i := range 4096 {
		if <-out != f0(i) { return }
		ack <- i
	}
	if <-out == 4096 { println("ok") }
}`)
			size := max(ownershipabi.StackSize, width+ownershipabi.StackPageSize)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				trace := traceWorkerStacks(t, dir, flags...)
				checkReservationTable(t, filepath.Join(dir, "app"), [2]int{size, size})
				checkSizedStackRuns(t, trace, uint64(size), 3, stackRuns{}, 0, 0)
			}
		})
	}
}

// Only a pure forwarding parent can disappear. Keep a separate
// stack for every leaf, even when the same target is launched twice.
func TestForwardedGroupStacks(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		name, pragma, extra string
		slots               int
	}{
		{"forward", "", "", 4},
		{"noinline", "//go:noinline\n", "", 5},
		{"work", "", "c<-v+2", 5},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			receive := ""
			want := 22
			if tc.extra != "" {
				receive = "x:=<-c;total+=x"
				want += 9
			}
			write(t, dir, "main.go", fmt.Sprintf(`package main
func first(c chan int,v int){c<-v}
func second(c chan int,v int){c<-v+1}
%sfunc launch(c chan int,v int){
    go first(c,v)
    go second(c,v)
    go first(c,v)
    %s
}
func main(){
    c:=make(chan int)
    go launch(c,7)
    total:=0
    for range 3{v:=<-c;total+=v}
    %s
    if total==%d{println("ok")}
}`, tc.pragma, tc.extra, receive, want))
			for _, cfg := range []struct {
				flags []string
				slots int
			}{
				{[]string{"-ownership"}, tc.slots},
				{[]string{"-ownership", "-gcflags=all=-N -l"}, 5},
				{[]string{"-ownership", "-gcflags=all=-l"}, 5},
			} {
				trace := traceWorkerStacks(t, dir, cfg.flags...)
				checkStackRuns(t, trace, cfg.slots, stackRuns{}, 0, 0)
			}
		})
	}
}

// Both optional launches read the same immutable record as the mandatory
// launch. Skipping either one must preserve the identity of the other two.
// In particular a guard may not repeat an effectful argument.
func TestGuardedGroupStacks(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		name, pragma, cond string
		direct             bool
	}{
		{"forward", "", "a&1 == 0", true},
		{"noinline", "//go:noinline\n", "a&1 == 0", false},
		{"call", "", "even(a)", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", fmt.Sprintf(`package main
func next(p *int)int{*p++;return *p}
func even(n int)bool{return n&1==0}
func left(a int,c chan int,b int){c<-100*a+b}
func right(a int,c chan int,b int){c<-100*b+a}
%sfunc launch(a int,c chan int,b int){
    if %s {go left(a,c,b)}
    go right(a,c,b)
    if b>2 {go left(a,c,b)}
}
func main(){
    c:=make(chan int)
    x:=0
    go launch(next(&x),c,next(&x))
    if x!=2{return}
    for i:=range uint8(4){go launch(int(i),c,int(i)+1)}
    total:=0
    for range 9{v:=<-c;total+=v}
    if total==1918{println("ok")}
}`, tc.pragma, tc.cond))
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}, {"-gcflags=all=-l"}} {
				trace := traceWorkerStacks(t, dir, append([]string{"-ownership"}, flags...)...)
				slots := 15 // main, five parents and nine leaves
				if tc.direct && len(flags) == 0 {
					slots -= 5
				}
				checkStackRuns(t, trace, slots, stackRuns{}, 0, 0)
			}
		})
	}
}

// The last ordinal tests the high bit of a positive signed launch
// mask. Larger groups keep the parent and take the nested dispatch path.
func TestGroupWidth(t *testing.T) {
	requireWorkerTrace(t)
	for _, width := range []int{2, 3, 31, 32, 62, 63, 64, 65} {
		t.Run(strconv.Itoa(width), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func first(c chan int,n int){c<-n}
func last(c chan int,n int){c<-n+1}
func parent(c chan int,n int){
    go first(c,n)
`+strings.Repeat("if n<0{go first(c,n)}\n", width-2)+`
    if n>0{go last(c,n)}
}
func main(){
    c:=make(chan int)
    go parent(c,20)
    x:=<-c
    y:=<-c
    if x+y==41{println("ok")}
}`)
			slots := 3
			if width > 63 {
				slots++
			}
			trace := traceWorkerStacks(t, dir, "-ownership")
			checkStackRuns(t, trace, slots, stackRuns{}, 0, 0)
		})
	}
}
