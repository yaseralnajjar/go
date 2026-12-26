// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"debug/elf"
	"encoding/binary"
	"fmt"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"math/bits"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

const workerHeapPrelude = `package main
//go:noinline
func page(v int) *[2048]int {p:=new([2048]int);p[2047]=v;return p}
func note(p *[2048]int){if p[2047]==17 {println("deferred")}}
func report(v int){if v==17 {println("deferred")}}
`

func TestWorkerHeapCleanup(t *testing.T)   { testWorkerHeapCleanup(t, false) }
func TestWorkerHeapLifetimes(t *testing.T) { testWorkerHeapCleanup(t, true) }

// A match need not have resumed when main prints its result. Check the
// owners still mapped at that point, including either side of a move.
// A send retains its operands through suspension. A subsequent receive
// keeps only the pages needed on resumption or borrowed by a defer.
func testWorkerHeapCleanup(t *testing.T, trace bool) {
	if trace {
		testenv.MustHaveExecPath(t, "strace")
		if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "true").CombinedOutput(); err != nil {
			t.Skipf("ptrace unavailable: %v %s", err, out)
		}
	}
	const acquire = "a:=page(17);b:=page(24);"
	const pinned = acquire + "defer note(a);"
	for _, tc := range []struct {
		name, worker, main, want string
		maps, live               int
	}{
		{"sender", pinned + "c<-a[2047]+b[2047];c<-b[2047]", "x:=<-c;if x==41{println(\"pass\")}", "pass\n", 2, 2},
		{"receiver", pinned + "c<-a[2047]+b[2047];<-c", "x:=<-c;if x==41{println(\"pass\")}", "pass\n", 2, 1},
		{"matched sender", pinned + "c<-a[2047];c<-b[2047];println(\"late\")", "x:=<-c;y:=<-c;if x+y==41{println(\"pass\")}", "pass\n", 2, 2},
		{"matched receiver", pinned + "c<-a[2047]+b[2047];<-c;println(\"late\")", "x:=<-c;c<-1;if x==41{println(\"pass\")}", "pass\n", 2, 1},
		{"compound receive", pinned + "x:=a[2047]+b[2047];c<-x;x*=<-c;if x==0{println(\"late\")}", "<-c;println(\"pass\")", "pass\n", 2, 1},
		{"matched compound receive", pinned + "x:=a[2047]+b[2047];c<-x;x*=<-c;if x==0{println(\"late\")}", "<-c;c<-0;println(\"pass\")", "pass\n", 2, 1},
		{"normal", pinned + "c<-a[2047]+b[2047]", "x:=<-c;if x==41{println(\"pass\")}", "deferred\npass\n", 2, 0},
		{"move", acquire + "if flag {q:=a;c<-q[2047]+b[2047];<-c;return};c<-b[2047];<-c", "<-c;println(\"pass\")", "pass\n", 2, 2},
		{"unmoved", acquire + "if !flag {q:=a;c<-q[2047];<-c;return};c<-b[2047];<-c", "<-c;println(\"pass\")", "pass\n", 2, 0},
		{"loop", "for i:=range 8 {p:=page(i);if i==0{continue};c<-p[2047];c<-p[2047]}", "x:=<-c;y:=<-c;z:=<-c;if x+y+z==4{println(\"pass\")}", "pass\n", 3, 1},
		{"branch initializer", pinned + "if v:=<-c;v==1 {c<-a[2047]+b[2047];<-c}", "c<-1;x:=<-c;if x==41{println(\"pass\")}", "pass\n", 2, 2},
		{"conditional receive", pinned + `c<-a[2047]+b[2047];if flag && <-c==0 {println("late")}`, `x:=<-c;if x==41{println("pass")}`, "pass\n", 2, 1},
		{"nested receive", pinned + `c<-a[2047]+b[2047];if !flag || (<-c==1 && <-c==2) {println("late")}`, `x:=<-c;c<-1;if x==41{println("pass")}`, "pass\n", 2, 1},
		{"skipped receive", pinned + `if !flag && <-c==1 {println("late")};c<-a[2047]+b[2047]`, `x:=<-c;if x==41{println("pass")}`, "deferred\npass\n", 2, 0},
		{"conditional defer", "a:=page(17);if flag {defer note(a)};c<-a[2047];<-c", "<-c;println(\"pass\")", "pass\n", 1, 1},
		{"loop defer", "a:=page(17);for range 3 {defer report(a[2047])};c<-a[2047];<-c", "<-c;println(\"pass\")", "pass\n", 1, 1},
		{"normal loop defer", "a:=page(17);for range 3 {defer report(a[2047])};c<-a[2047]", "<-c;println(\"pass\")", "deferred\ndeferred\ndeferred\npass\n", 1, 0},
		{"join moved", acquire + "if flag {q:=a;_=q[0]};c<-b[2047];<-c", "<-c;println(\"pass\")", "pass\n", 2, 0},
		{"join dead", acquire + "if !flag {q:=a;_=q[0]};c<-b[2047];<-c", "<-c;println(\"pass\")", "pass\n", 2, 0},
		{"join retained", acquire + "if !flag {q:=a;_=q[0]};c<-b[2047];<-c;note(a)", "<-c;println(\"pass\")", "pass\n", 2, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", workerHeapPrelude+"func w(c chan int,flag bool){"+tc.worker+"}\nfunc main(){c:=make(chan int);go w(c,true);"+tc.main+"}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v\n%s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				cmd := testenv.Command(t, app)
				path := filepath.Join(dir, "trace")
				if trace {
					cmd = testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", path, app)
				}
				out, err := cmd.CombinedOutput()
				if err != nil || string(out) != tc.want {
					t.Fatalf("run %v: %v %q", flags, err, out)
				}
				if trace {
					checkWorkerMappings(t, path, tc.maps, tc.live)
				}
			}
		})
	}
}

// Count lifetimes by base and size. The kernel can reuse an address after
// release and may return success for a duplicate munmap of the same region.
func checkWorkerMappings(t *testing.T, path string, wantMaps, wantAtWrite int, sizes ...int) {
	t.Helper()
	events := workerMappingEvents(t, path, sizes...)
	var maps, payloads, stacks, markers int
	for _, event := range events {
		if strings.HasPrefix(strings.TrimPrefix(event, "-"), "stack") {
			t.Fatalf("unexpected additional stack: %v", events)
		}
		switch event {
		case "A", "B":
			stacks++
		case "-A", "-B":
			if payloads != 0 {
				t.Fatalf("stack released with %d worker payloads live: %v", payloads, events)
			}
		case "write":
			markers++
			if payloads != wantAtWrite {
				t.Fatalf("at main's write: %d live payloads, want %d: %v", payloads, wantAtWrite, events)
			}
		default:
			if strings.HasPrefix(event, "-") {
				payloads--
			} else {
				payloads++
				maps++
			}
		}
	}
	if maps != wantMaps || stacks != 2 || markers != 1 {
		t.Fatalf("unexpected mapping lifetimes: %v", events)
	}
}

// Assign a stable label to each lifetime. The kernel may reuse the address
// of an earlier mapping and accepts an unmap of an already-unmapped range.
func workerMappingEvents(t *testing.T, trace string, payloadSizes ...int) []string {
	t.Helper()
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	return parseWorkerMappings(t, string(data), payloadSizes...)
}

func parseWorkerMappings(t *testing.T, data string, payloadSizes ...int) []string {
	t.Helper()
	mapping := regexp.MustCompile(`^mmap\(NULL, ([1-9][0-9]*),.* = (0x[0-9a-f]+)$`)
	remap := regexp.MustCompile(`^mremap\((0x[0-9a-f]+), ([1-9][0-9]*), ([1-9][0-9]*), MREMAP_MAYMOVE\)\s+= (0x[0-9a-f]+)$`)
	release := regexp.MustCompile(`^munmap\((0x[0-9a-f]+), ([1-9][0-9]*)\)\s+= 0$`)
	type region struct {
		names []string
		size  string
	}
	live := map[string]region{}
	var events []string
	var payloads, stacks int
	for line := range strings.SplitSeq(strings.TrimSpace(data), "\n") {
		switch {
		case strings.HasPrefix(line, "mmap"):
			m := mapping.FindStringSubmatch(line)
			if m == nil || live[m[2]].names != nil {
				t.Fatalf("unexpected acquisition: %s", line)
			}
			r := region{size: m[1]}
			// The exact-width cancellation cases release a whole run
			// together. Keep one label per stack, and require a matching
			// unmap of the complete reservation. checkStackRuns covers
			// individual permissions and partially coalesced releases.
			const stride = 2 * ownershipabi.StackSize
			slots := 0
			switch {
			case r.size == fmt.Sprint(stride):
				slots = 1
			// A worker run requires a live main stack. A bounded
			// recursive main can reserve exactly the same number of
			// inaccessible bytes before the first worker exists.
			case len(live) > 0 && r.size == fmt.Sprint(ownershipabi.InlineWorkers*stride) && strings.Contains(line, ", PROT_NONE,"):
				slots = ownershipabi.InlineWorkers
			}
			if slots != 0 {
				for range slots {
					stacks++
					label := fmt.Sprintf("stack%d", stacks)
					if stacks <= 2 {
						label = string("AB"[stacks-1])
					}
					r.names = append(r.names, label)
				}
			} else {
				if payloadSizes != nil && (payloads >= len(payloadSizes) || r.size != fmt.Sprint(payloadSizes[payloads])) {
					t.Fatalf("unexpected payload allocation %d: %s", payloads+1, line)
				}
				payloads++
				r.names = []string{fmt.Sprint(payloads)}
			}
			live[m[2]] = r
			events = append(events, r.names...)
		case strings.HasPrefix(line, "mremap"):
			m := remap.FindStringSubmatch(line)
			if m == nil || live[m[1]].size != m[2] {
				t.Fatalf("unexpected resize: %s", line)
			}
			r := live[m[1]]
			delete(live, m[1])
			if len(r.names) != 1 || live[m[4]].names != nil {
				t.Fatalf("invalid resize destination: %s", line)
			}
			r.size = m[3]
			live[m[4]] = r
			events = append(events, r.names[0]+"="+r.size)
		case strings.HasPrefix(line, "munmap"):
			m := release.FindStringSubmatch(line)
			if m == nil || live[m[1]].size != m[2] {
				t.Fatalf("unexpected release: %s", line)
			}
			for _, label := range live[m[1]].names {
				events = append(events, "-"+label)
			}
			delete(live, m[1])
		case strings.HasPrefix(line, "write("):
			if strings.HasPrefix(line, `write(2, "pass\n", 5)`) {
				events = append(events, "write")
			}
		default:
			t.Fatalf("unexpected trace: %s", line)
		}
	}
	if len(live) != 0 {
		t.Fatalf("unreleased mappings: %v", live)
	}
	return events
}

func TestWorkerHeapMappings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){c:=make(chan int);go leaf.Send(c);x:=<-c;if x==41{println("pass")}}`)
	write(t, dir, "leaf/worker.go", `package leaf
import "example.org/check/value"
func Send(c chan<- int){
	a:=value.Page(17)
	b:=value.Page(24)
	defer println("worker returned")
	c<-a[2047]+b[2047]
	c<-a[2047]-b[2047]
}`)
	write(t, dir, "value/page.go", `package value
//go:noinline
func Page(v int)*[2048]int{p:=new([2048]int);p[2047]=v;return p}`)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=example.org/check/leaf=-N -l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=write,mmap,munmap", "-o", trace, filepath.Join(dir, "app")).CombinedOutput()
		if err != nil || string(out) != "pass\n" {
			t.Fatalf("trace %v: %v %q", flags, err, out)
		}
		data, err := os.ReadFile(trace)
		if err != nil {
			t.Fatal(err)
		}
		lines := strings.Split(strings.TrimSpace(string(data)), "\n")
		if len(lines) != 9 || !strings.HasPrefix(lines[4], `write(2, "pass\n", 5)`) {
			t.Fatalf("unexpected output/lifetime:\n%s", data)
		}
		seen := map[string]bool{}
		for i, size := range []string{"32768", "32768", "16384", "16384"} {
			_, addr, ok := strings.Cut(lines[i], "= ")
			if !ok || !strings.HasPrefix(lines[i], "mmap(NULL, "+size+",") || !strings.HasPrefix(addr, "0x") || seen[addr] ||
				!strings.HasPrefix(lines[8-i], "munmap("+addr+", "+size+")") || !strings.HasSuffix(lines[8-i], "= 0") {
				t.Fatalf("incorrect release:\n%s", data)
			}
			seen[addr] = true
		}
	}
}

// Observe both pools at main's write while the worker is suspended, then
// again at process exit. No inspection code is linked into the executable.
func TestWorkerHeapPoolRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func cell(v int)*int{p:=new(int);*p=v;return p}
//go:noinline
func page(v int)*[512]int{p:=new([512]int);p[511]=v;return p}
func report(v int){if v==1 {println("deferred")}}
func w(c chan int){
	a:=cell(1);b:=page(2);d:=page(3);e:=page(4)
	f:=page(1);g:=page(1);h:=page(1);i:=page(1);j:=page(1);k:=page(1)
	for range 3 {defer report(*a)}
	c<-*a+b[511]+d[511]+e[511]+f[511]+g[511]+h[511]+i[511]+j[511]+k[511]
	<-c
	println(b[511]+d[511]+e[511]+f[511]+g[511]+h[511]+i[511]+j[511]+k[511])
}
func main(){
	a:=cell(3);b:=page(2)
	c:=make(chan int);go w(c);x:=<-c
	if x+*a+b[511]==21{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
		checkWorkerPools(t, app, 2, 10)
	}
}

// With every worker holding a page, both subsequent allocations must use
// overflow mappings. Main exits with one matched and 63 waiting senders.
func TestWorkerPoolPressure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
//go:noinline
func page(v int)*[512]int{p:=new([512]int); p[511]=v; return p}
func w(c chan int) {
	p:=page(1)
	c<-p[511]
	c<-p[511]
}
func main() {
	c:=make(chan int)
	for range 64 {go w(c)}
	x:=<-c
	a:=page(2); b:=page(3)
	if x+a[511]+b[511]==6{println("pass")}
}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		checkWorkerPools(t, app, 0, 64)
		var events []string
		for i := 3; i <= 65; i++ {
			events = append(events, fmt.Sprintf("stack%d", i))
		}
		want := "A B " + strings.Join(events, " ") + " 1 2 write -2 -1 -B -" + strings.Join(events, " -") + " -A"
		checkOwnershipMappingTrace(t, app, want, 4096, 4096)
	}
}

func checkWorkerPools(t *testing.T, path string, cells, pages int) {
	t.Helper()
	checkWorkerExit(t, path, cells, pages, nil)
}

func checkWorkerExit(t *testing.T, path string, cells, pages int, atExit func(*elf.File, []elf.Symbol, int)) {
	t.Helper()
	checkWorkerSnapshots(t, path, cells, pages, nil, atExit)
}

func checkWorkerSnapshots(t *testing.T, path string, cells, pages int, atWrite, atExit func(*elf.File, []elf.Symbol, int)) {
	t.Helper()
	traceWorkerSnapshots(t, path, cells, pages, 0, "pass\n", atWrite, atExit)
}

func traceWorkerSnapshots(t *testing.T, path string, cells, pages, exitCode int, wantOutput string, atWrite, atExit func(*elf.File, []elf.Symbol, int)) {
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
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	cmd := testenv.Command(t, path)
	cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	var out bytes.Buffer
	cmd.Stderr = &out
	if err := cmd.Start(); err != nil {
		if os.IsPermission(err) {
			t.Skipf("ptrace unavailable: %v", err)
		}
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			// A failed assertion can leave the tracee stopped with
			// PTRACE_O_TRACEEXIT enabled. Detach before waiting for its exit.
			syscall.PtraceDetach(cmd.Process.Pid)
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	pid := cmd.Process.Pid
	var status syscall.WaitStatus
	if _, err = syscall.Wait4(pid, &status, 0, nil); err != nil || !status.Stopped() {
		t.Fatalf("exec stop: %v %v", status, err)
	}
	checkPools := func(cells, pages int) {
		t.Helper()
		pools := 0
		for _, sym := range syms {
			var want int
			switch sym.Name {
			case "runtime.ownershipUsed":
				want = cells
			case "runtime.ownershipPagesUsed":
				want = pages
			default:
				continue
			}
			if sym.Value%8 != 0 || sym.Size == 0 || sym.Size%8 != 0 {
				t.Fatalf("invalid pool bitmap %s at %#x, size %d", sym.Name, sym.Value, sym.Size)
			}
			data := make([]byte, sym.Size)
			if n, err := syscall.PtracePeekData(pid, uintptr(sym.Value), data); err != nil || n != len(data) {
				t.Fatalf("read %s: %d %v", sym.Name, n, err)
			}
			got := 0
			for off := 0; off < len(data); off += 8 {
				got += bits.OnesCount64(binary.LittleEndian.Uint64(data[off:]))
			}
			if got != want {
				t.Errorf("%s has %d live slots (%x), want %d", sym.Name, got, data, want)
			}
			pools++
		}
		if pools != 2 {
			t.Fatal("missing ownership pool bitmaps")
		}
	}
	if err := syscall.PtraceSetOptions(pid, syscall.PTRACE_O_TRACESYSGOOD|syscall.PTRACE_O_TRACEEXIT); err != nil {
		t.Fatal(err)
	}
	for {
		if err := syscall.PtraceSyscall(pid, 0); err != nil {
			t.Fatal(err)
		}
		if _, err := syscall.Wait4(pid, &status, 0, nil); err != nil || status.StopSignal() != syscall.SIGTRAP|0x80 {
			t.Fatalf("syscall stop: %v %v", status, err)
		}
		var regs syscall.PtraceRegs
		if err := syscall.PtraceGetRegs(pid, &regs); err != nil {
			t.Fatal(err)
		}
		if regs.Orig_rax == syscall.SYS_WRITE && regs.Rdi == 2 {
			break
		}
	}
	checkPools(cells, pages)
	if atWrite != nil {
		atWrite(f, syms, pid)
	}
	if err = syscall.PtraceCont(pid, 0); err != nil {
		t.Fatal(err)
	}
	if _, err = syscall.Wait4(pid, &status, 0, nil); err != nil || status.TrapCause() != syscall.PTRACE_EVENT_EXIT {
		t.Fatalf("exit stop: %v %v", status, err)
	}
	if exitCode == 0 {
		checkPools(0, 0)
	}
	if atExit != nil {
		atExit(f, syms, pid)
	}
	if err = syscall.PtraceCont(pid, 0); err != nil {
		t.Fatal(err)
	}
	if err = cmd.Wait(); cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != exitCode || out.String() != wantOutput {
		t.Fatalf("exit: %v %q, want status %d and %q", err, out.String(), exitCode, wantOutput)
	}
}
