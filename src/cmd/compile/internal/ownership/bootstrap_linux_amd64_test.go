// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/dwarf"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"internal/abi"
	"internal/abi/ownershipabi"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"syscall"
	"testing"
)

// Inspect the unmodified executable at the first instruction of main. No
// user-callable runtime hook or special build of the runtime is needed.
func TestBootstrapThread(t *testing.T) {
	t.Run("process_stack", func(t *testing.T) { checkBootstrapThread(t, false) })
	t.Run("owned_stack", func(t *testing.T) { checkBootstrapThread(t, true) })
	t.Run("unoptimized_owned_stack", func(t *testing.T) { checkBootstrapThread(t, true, "-gcflags=all=-N -l") })
}

func checkBootstrapThread(t *testing.T, owned bool, flags ...string) {
	dir := setup(t)
	src := "package main\nfunc main() {}\n"
	entry := "_rt0_amd64_linux_ownership"
	if owned {
		src = ownedStackFixture(1, 1024)
		entry += "_stack"
	}
	write(t, dir, "main.go", src)
	if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	path := filepath.Join(dir, "app")
	f, err := elf.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	syms, err := f.Symbols()
	if err != nil {
		t.Fatal(err)
	}
	addr := make(map[string]uint64)
	for _, s := range syms {
		addr[s.Name] = s.Value
	}
	for _, name := range []string{"runtime.ownershipStackAlloc", "runtime.ownershipStackFree", "runtime.ownershipProtectStack"} {
		if (addr[name] != 0) != owned {
			t.Fatalf("owned stack = %t, unexpected presence of %s: %#x", owned, name, addr[name])
		}
	}
	for _, name := range []string{entry, "main.main", "runtime.g0", "runtime.m0", "runtime.settls.abi0"} {
		if addr[name] == 0 {
			t.Fatalf("missing symbol %s", name)
		}
	}
	offset := bootstrapOffsets(t, f)
	runtime.LockOSThread() // ptrace requests must come from the tracing thread
	defer runtime.UnlockOSThread()
	cmd := testenv.Command(t, path)
	// Single-step a deterministic startup path. Otherwise scanning
	// the host's environment can consume an arbitrary number of steps.
	// TestOwnershipCPUFeatures covers non-empty option strings.
	cmd.Env = []string{}
	cmd.SysProcAttr = &syscall.SysProcAttr{Ptrace: true}
	if err := cmd.Start(); err != nil {
		if errors.Is(err, syscall.EPERM) {
			t.Skipf("ptrace unavailable: %v", err)
		}
		t.Fatal(err)
	}
	defer func() {
		if cmd.ProcessState == nil {
			cmd.Process.Kill()
			cmd.Wait()
		}
	}()
	pid := cmd.Process.Pid
	var regs syscall.PtraceRegs
	wait := func() {
		t.Helper()
		var status syscall.WaitStatus
		_, err := syscall.Wait4(pid, &status, 0, nil)
		for err == syscall.EINTR {
			_, err = syscall.Wait4(pid, &status, 0, nil)
		}
		if err != nil || !status.Stopped() || status.StopSignal() != syscall.SIGTRAP {
			t.Fatalf("bootstrap stopped with %v, %v", status, err)
		}
		if err := syscall.PtraceGetRegs(pid, &regs); err != nil {
			t.Fatal(err)
		}
	}
	wait()
	if regs.Rip != f.Entry || f.Entry != addr[entry] {
		t.Fatalf("initial PC %#x, ELF entry %#x, %s %#x", regs.Rip, f.Entry, entry, addr[entry])
	}
	initialSP := regs.Rsp
	stepTo := func(pc uint64, name string) {
		t.Helper()
		for steps := 0; regs.Rip != pc; steps++ {
			if pc == 0 || steps == 1024 {
				t.Fatalf("did not reach %s (current PC %#x)", name, regs.Rip)
			}
			if err := syscall.PtraceSingleStep(pid); err != nil {
				t.Fatal(err)
			}
			wait()
		}
	}
	stepTo(addr["runtime.ownershipInitCPU"], "runtime.ownershipInitCPU")
	if regs.R14 != addr["runtime.g0"] || regs.Fs_base != addr["runtime.m0"]+offset("runtime.m", "tls")+8 {
		t.Fatal("CPU initialization must run on g0 after TLS setup")
	}
	stepTo(addr["main.main"], "main.main")
	word := func(addr uint64) uint64 {
		t.Helper()
		var b [8]byte
		if n, err := syscall.PtracePeekData(pid, uintptr(addr), b[:]); err != nil || n != len(b) {
			t.Fatalf("read at %#x: %d bytes, %v", addr, n, err)
		}
		return binary.LittleEndian.Uint64(b[:])
	}
	g0, m := addr["runtime.g0"], addr["runtime.m0"]
	g := g0
	if owned {
		g = addr["runtime.ownershipMainG"]
		if g == 0 || word(m+offset("runtime.m", "curg")) != g {
			t.Fatal("main is not the current user goroutine")
		}
	}
	if regs.Fs_base != m+offset("runtime.m", "tls")+8 || regs.R14 != g || word(regs.Fs_base-8) != g {
		t.Fatalf("incorrect identity: FS base %#x, R14 %#x, g %#x, m0 %#x", regs.Fs_base, regs.R14, g, m)
	}
	if word(g+offset("runtime.g", "m")) != m || word(m+offset("runtime.m", "g0")) != g0 {
		t.Fatal("incorrect goroutine/thread links")
	}
	bounds := func(g uint64) (lo, hi uint64) {
		stack := g + offset("runtime.g", "stack")
		return word(stack + offset("runtime.stack", "lo")), word(stack + offset("runtime.stack", "hi"))
	}
	lo, hi := bounds(g0)
	if hi != initialSP || hi-lo != 64<<10 {
		t.Fatalf("g0 stack [%#x,%#x), initial SP %#x", lo, hi, initialSP)
	}
	var launcherBP uint64
	if owned {
		launcherBP = word(g0 + offset("runtime.g", "sched") + offset("runtime.gobuf", "bp"))
		if launcherBP < initialSP-1024 || launcherBP >= initialSP || word(launcherBP) != 0 {
			t.Fatalf("g0 launcher's saved frame pointer overwritten during allocation (frame at %#x)", launcherBP)
		}
		lo, hi = bounds(g)
		if hi-lo != ownershipabi.StackSize || regs.Rsp != hi-16 || word(hi-8) != 0 {
			t.Fatalf("main stack [%#x,%#x), SP %#x", lo, hi, regs.Rsp)
		}
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/maps", pid))
		if err != nil {
			t.Fatal(err)
		}
		var guarded, writable bool
		for line := range strings.SplitSeq(string(data), "\n") {
			var start, end uint64
			var perms string
			if _, err := fmt.Sscanf(line, "%x-%x %s", &start, &end, &perms); err == nil {
				guarded = guarded || start <= lo-ownershipabi.StackSize && end >= lo && perms == "---p"
				writable = writable || start <= lo && end >= hi && perms == "rw-p"
			}
		}
		if !guarded || !writable {
			t.Fatalf("expected a protected low page and writable stack [%#x,%#x):\n%s", lo, hi, data)
		}
	} else if regs.Rsp != hi-8 {
		t.Fatalf("main SP %#x, initial SP %#x", regs.Rsp, initialSP)
	}
	guard := word(g + offset("runtime.g", "stackguard0"))
	second := guard
	if owned {
		second = ^uint64(0) // No recursive step on this stack.
	}
	if guard != lo+abi.StackNosplitBase+abi.StackSmall || second != word(g+offset("runtime.g", "stackguard1")) {
		t.Fatalf("stack [%#x,%#x), guard %#x", lo, hi, guard)
	}
	if regs.Rbp != 0 || regs.Eflags&(1<<10) != 0 {
		t.Fatalf("entry frame pointer %#x, flags %#x", regs.Rbp, regs.Eflags)
	}
	if owned {
		stepTo(addr["runtime.ownershipUnmap"], "runtime.ownershipUnmap")
		if word(launcherBP) != 0 {
			t.Fatal("g0 launcher's saved frame pointer overwritten during release")
		}
		if regs.R14 != g0 || word(regs.Fs_base-8) != g0 || regs.Rsp < initialSP-1024 || regs.Rsp >= initialSP ||
			regs.Rax != lo-ownershipabi.StackSize || regs.Rbx != 2*(hi-lo) || word(m+offset("runtime.m", "curg")) != 0 {
			t.Fatalf("unexpected thread or mapping at release: R14 %#x, SP %#x, base %#x, size %d", regs.R14, regs.Rsp, regs.Rax, regs.Rbx)
		}
		if l, h := bounds(g); l != 0 || h != 0 || word(g+offset("runtime.g", "stktopsp")) != 0 {
			t.Fatal("retired goroutine still refers to its stack")
		}
		for _, field := range []string{"sp", "pc", "g", "ctxt", "lr", "bp"} {
			if word(g+offset("runtime.g", "sched")+offset("runtime.gobuf", field)) != 0 {
				t.Fatalf("retired goroutine retains sched.%s", field)
			}
		}
		stepTo(word(regs.Rsp), "return from unmap")
		// The single-threaded child is stopped before another allocation
		// can reuse these addresses. Check the guard as well as the stack.
		data, err := os.ReadFile(fmt.Sprintf("/proc/%d/maps", pid))
		if err != nil {
			t.Fatal(err)
		}
		for line := range strings.SplitSeq(string(data), "\n") {
			var start, end uint64
			if n, _ := fmt.Sscanf(line, "%x-%x", &start, &end); n == 2 && start < hi && end > lo-ownershipabi.StackSize {
				t.Fatalf("retired stack mapping still present: %s", line)
			}
		}
	}
	if err := syscall.PtraceDetach(pid); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
	}
}

// Even the trusted bootstrap may reach the stack helpers only by the
// designated call edges. Build a runtime with an extra direct edge and
// require the link to fail before any code runs.
func TestOwnershipStackHelperEdges(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", ownedStackFixture(4, 256))
	if out, err := build(t, dir, "-ownership", "-gcflags=all=-N -l"); err != nil {
		t.Fatalf("unoptimized stack helpers: %v\n%s", err, out)
	}
	if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "pass\n" {
		t.Fatalf("unoptimized main: %v %q", err, out)
	}
	for _, helper := range []string{"ownershipStackAlloc", "ownershipStackFree", "ownershipProtectStack", "ownershipOpenStack", "ownershipReserveStack", "ownershipStackLimit", "ownershipStackGuard"} {
		t.Run(helper, func(t *testing.T) {
			checkPrivateStackCall(t, dir, "ownership_linux_amd64.s", "CALL runtime·ownershipRunMain<ABIInternal>(SB)", "CALL runtime·"+helper+"<ABIInternal>(SB)", "_rt0_amd64_linux_ownership_stack", helper)
		})
	}
	t.Run("helper address", func(t *testing.T) {
		checkPrivateStackCall(t, dir, "ownership_main_linux_amd64.s", "CALL runtime·ownershipStackAlloc<ABIInternal>(SB)", "LEAQ runtime·ownershipStackFree<ABIInternal>(SB), AX", "runtime.ownershipRunMain", "ownershipStackFree")
	})
	t.Run("Go caller", func(t *testing.T) {
		checkPrivateStackCall(t, dir, "ownership_linux_amd64.go", "func ownershipStackFree(gp *g) {", "ownershipStackAlloc(gp)", "runtime.ownershipStackFree", "ownershipStackAlloc")
	})
}

func TestStackRetainCallers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(c chan<- int){c<-42}
func main(){c:=make(chan int);go send(c);if <-c==42{println("ok")}}`)
	for _, tc := range []struct{ target, call string }{
		{"ownershipShrinkStack", "ownershipShrinkStack(gp)"},
		{"madvise", "madvise(nil,0,_MADV_DONTNEED)"},
	} {
		t.Run(tc.target, func(t *testing.T) {
			checkPrivateStackCall(t, dir, "ownership_handoff_linux_amd64.go", "func ownershipReady(gp *g) {", tc.call, "runtime.ownershipReady", tc.target)
		})
	}
}

func checkPrivateStackCall(t *testing.T, dir, file, call, extra, caller, target string) {
	t.Helper()
	original := filepath.Join(testenv.GOROOT(t), "src", "runtime", file)
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(data), call) != 1 {
		t.Fatalf("cannot locate %q", call)
	}
	overlayDir := t.TempDir()
	write(t, overlayDir, file, strings.Replace(string(data), call, call+"\n\t"+extra, 1))
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(overlayDir, file)}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, overlayDir, "overlay.json", string(overlay))
	out, err := build(t, dir, "-ownership", "-overlay="+filepath.Join(overlayDir, "overlay.json"))
	if err == nil || !strings.Contains(out, caller+" requires a private stack transition via runtime."+target) {
		t.Fatalf("extra reference to %s: %v\n%s", target, err, out)
	}
}

// Use the Go type descriptions so an assembly offset error cannot also
// change what this test expects.
func bootstrapOffsets(t *testing.T, f *elf.File) func(string, string) uint64 {
	t.Helper()
	d, err := f.DWARF()
	if err != nil {
		t.Fatal(err)
	}
	fields := make(map[string]map[string]uint64)
	r := d.Reader()
	for {
		e, err := r.Next()
		if err != nil {
			t.Fatal(err)
		}
		if e == nil {
			break
		}
		if e.Tag != dwarf.TagStructType {
			continue
		}
		name, _ := e.Val(dwarf.AttrName).(string)
		switch name {
		case "runtime.g", "runtime.m", "runtime.p", "runtime.stack", "runtime.gobuf",
			"runtime.ownershipChannelTable", "runtime.ownershipChannelSlot",
			"runtime.ownershipWorker", "runtime.ownershipWaitState", "runtime.ownershipNativeChannel", "runtime.hchan", "runtime.waitq",
			"runtime.ownershipWaitNode", "runtime.sudog", "runtime.maybeTraceablePtr", "runtime.maybeTraceableChan",
			"runtime.ownershipScheduler", "runtime.ownershipChannel", "runtime.ownershipMailbox", "runtime.ownershipWait":
			typ, err := d.Type(e.Offset)
			if err != nil {
				t.Fatal(err)
			}
			fields[name] = make(map[string]uint64)
			for _, field := range typ.(*dwarf.StructType).Field {
				fields[name][field.Name] = uint64(field.ByteOffset)
			}
		}
	}
	return func(typ, field string) uint64 {
		t.Helper()
		v, ok := fields[typ][field]
		if !ok {
			t.Fatalf("missing DWARF member %s.%s", typ, field)
		}
		return v
	}
}

// Keep startup costs visible even in stripped binaries with no debug info.
func TestBootstrapSyscalls(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("requires strace and ptrace: %v\n%s", err, out)
	}
	write(t, dir, "main.go", "package main\nfunc main() {}\n")
	if out, err := build(t, dir, "-ownership", "-ldflags=-s -w"); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "signal=none", "-o", trace, filepath.Join(dir, "app")).CombinedOutput(); err != nil {
		t.Fatalf("strace: %v\n%s", err, out)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 3 || !strings.HasPrefix(lines[0], "execve(") ||
		!strings.HasPrefix(lines[1], "arch_prctl(ARCH_SET_FS, ") || !strings.HasSuffix(lines[1], "= 0") ||
		!strings.HasPrefix(lines[2], "exit_group(0)") {
		t.Fatalf("unexpected syscalls for empty checked main:\n%s", data)
	}
}

func TestOwnedMainStackMappings(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "inject=mprotect:error=ENOMEM:when=100", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("requires strace fault injection: %v\n%s", err, out)
	}
	write(t, dir, "main.go", ownedStackFixture(4, 256))
	if out, err := build(t, dir, "-ownership", "-ldflags=-s -w"); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	for _, fault := range []string{"none", "mmap", "mprotect", "munmap"} {
		t.Run(fault, func(t *testing.T) {
			args := []string{"-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace}
			if fault != "none" {
				args = append(args, "-e", "inject="+fault+":error=ENOMEM")
			}
			out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
			if fault == "none" {
				if err != nil {
					t.Fatal(err)
				}
			} else if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 {
				t.Fatalf("want fatal exit, got %v", err)
			}
			want := ""
			if fault == "none" || fault == "munmap" {
				want = "pass\n"
			}
			if string(out) != want {
				t.Fatalf("output %q, want %q", out, want)
			}
			data, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if !strings.HasPrefix(lines[0], "mmap(NULL, 32768, ") {
				t.Fatalf("mapping:\n%s", data)
			}
			if fault == "mmap" {
				if len(lines) != 1 || !strings.Contains(lines[0], "= -1 ENOMEM") {
					t.Fatalf("failed mapping:\n%s", data)
				}
				return
			}
			_, base, ok := strings.Cut(lines[0], "= ")
			if !ok || !strings.HasPrefix(base, "0x") || len(lines) != 3 ||
				!strings.HasPrefix(lines[1], "mprotect("+base+", 16384, PROT_NONE)") ||
				!strings.HasPrefix(lines[2], "munmap("+base+", 32768)") {
				t.Fatalf("guard and release must refer to the original mapping:\n%s", data)
			}
			for i, name := range []string{"mprotect", "munmap"} {
				line := lines[i+1]
				if name == fault && !strings.Contains(line, "= -1 ENOMEM") || name != fault && !strings.HasSuffix(line, "= 0") {
					t.Fatal(line)
				}
			}
		})
	}
}

// BenchmarkBootstrap includes exec, startup and exit of an empty main.
func BenchmarkBootstrap(b *testing.B) {
	dir := setup(b)
	write(b, dir, "main.go", "package main\nfunc main() {}\n")
	for _, mode := range []string{"ordinary", "ownership"} {
		b.Run(mode, func(b *testing.B) {
			var flags []string
			if mode == "ownership" {
				flags = append(flags, "-ownership")
			}
			if out, err := build(b, dir, flags...); err != nil {
				b.Fatalf("build: %v\n%s", err, out)
			}
			app := filepath.Join(dir, "app")
			for b.Loop() {
				if err := exec.Command(app).Run(); err != nil {
					b.Fatal(err)
				}
			}
		})
	}
}

// A deep worker must not enlarge main's stack or vice versa. Exercise
// heights above the ordinary linker's int16 saturation point and check
// the actual protected and returned mappings independently of the ELF.
func TestOwnershipStackReservations(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	const width = 64 << 10
	const small = ownershipabi.StackSize
	const large = 3*width + ownershipabi.StackPageSize
	fixture, _, _ := strings.Cut(ownedStackFixture(3, width), "func main()")
	for _, tc := range []struct {
		name, worker, main string
		sizes              [2]int
	}{
		{"worker", "f0(1)", "6", [2]int{small, large}},
		{"main", "6", "f0(1)", [2]int{large, small}},
		{"both", "f0(1)", "f0(1)", [2]int{large, large}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", fixture+`
func worker(c chan int){c<-`+tc.worker+`}
func main(){v:=`+tc.main+`;c:=make(chan int);go worker(c);x:=<-c;if x==6 && v==6{println("pass")}}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				checkReservationTable(t, app, tc.sizes)
				out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "-e", "trace=mmap,mprotect,munmap", app).CombinedOutput()
				if err != nil || string(out) != "pass\n" {
					t.Fatalf("trace: %v %q", err, out)
				}
				data, err := os.ReadFile(trace)
				if err != nil {
					t.Fatal(err)
				}
				checkStackLifetimes(t, data, tc.sizes[:])
			}
		})
	}
}

func checkReservationTable(t *testing.T, path string, want [2]int) {
	t.Helper()
	checkStackBudgets(t, path, want, [2]bool{})
}

func checkStackBudgets(t *testing.T, path string, want [2]int, recursive [2]bool) {
	t.Helper()
	budgets, _ := readStackBudgets(t, path)
	for i, size := range want {
		if step := budgets[i][1]; (step != 0) != recursive[i] || step > uint64(size) {
			t.Fatalf("stack %d: unexpected recursive step %d", i, step)
		}
		if got := budgets[i][0]; got != uint64(size) {
			t.Fatalf("reservation %d = %d, want %d", i, got, size)
		}
	}
}

// Each triple holds the initial size, recursive step and limit. The final
// word bounds the suffix cleared on each fixed worker stack return.
func readStackBudgets(t *testing.T, path string) ([2][3]uint64, uint64) {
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
	for _, s := range syms {
		if s.Name != "runtime.ownershipStackSizes" {
			continue
		}
		sec := f.Sections[s.Section]
		var data [7 * 8]byte
		if s.Size != uint64(len(data)) || sec.Flags&elf.SHF_WRITE != 0 {
			t.Fatalf("invalid reservation table in %v", sec.Name)
		}
		if _, err := sec.ReadAt(data[:], int64(s.Value-sec.Addr)); err != nil {
			t.Fatal(err)
		}
		var budgets [2][3]uint64
		for i := range budgets {
			for j := range budgets[i] {
				budgets[i][j] = f.ByteOrder.Uint64(data[i*24+j*8:])
			}
			step, limit := budgets[i][1], budgets[i][2]
			if (step == 0) != (limit == 0) || limit > ownershipabi.MaxStackGrowth || limit&(limit-1) != 0 ||
				step != 0 && limit < max(step, budgets[i][0], ownershipabi.MinStackGrowth) {
				t.Fatalf("invalid stack budget %v", budgets[i])
			}
		}
		n := f.ByteOrder.Uint64(data[48:])
		if n > budgets[1][0] || n%ownershipabi.StackClearAlign != 0 || budgets[1][1] != 0 && n != 0 {
			t.Fatalf("invalid worker clear size %d for budgets %v", n, budgets)
		}
		return budgets, n
	}
	t.Fatal("missing checked stack reservation table")
	return [2][3]uint64{}, 0
}

// A deep main frame must not enlarge the worker clear range. Include
// multiple launches so a shallow first worker cannot hide a deeper one.
func TestWorkerStackClear(t *testing.T) {
	dir := setup(t)
	const page = ownershipabi.StackPageSize
	for _, width := range []int{128, page, 2 * page, 3 * page, 4 * page} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			fixture, _, _ := strings.Cut(ownedStackFixture(1, width), "func main()")
			write(t, dir, "main.go", fixture+`
func light(c chan int) { c <- 1 }
func heavy(c chan int) { c <- f0(2) }
func main() {
	var a [32768]byte
	a[0] = 1
	c := make(chan int)
	d := make(chan int)
	go light(c)
	go heavy(d)
	x := <-c
	y := <-d
	if x == int(a[0]) && y == 2 { println("pass") }
}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				path := filepath.Join(dir, "app")
				budgets, n := readStackBudgets(t, path)
				if n <= uint64(width) || n >= uint64((width/page+1)*page) {
					t.Fatalf("expected a partial page beyond %d bytes, got %d, budgets %v", width, n, budgets)
				}
				if out, err := testenv.Command(t, path).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("run: %v %q", err, out)
				}
			}
		})
	}
}

// The fallback buffer would exceed the minimum stack on its own.
// A WriterTo call must not reserve it, even with optimizations disabled.
func TestCopyFastStack(t *testing.T) {
	dir := setup(t)
	prefix, _, _ := strings.Cut(ownedStackFixture(1, 8192), "func main()")
	prefix = strings.Replace(prefix, "package main", "package main\nimport \"io\"", 1)
	write(t, dir, "main.go", prefix+`
type source int
type sink int
func(source)Read(b []byte)(int,error){return 0,io.EOF}
func(source)WriteTo(w io.Writer)(int64,error){return 9,nil}
func(sink)Write(b []byte)(int,error){return len(b),nil}
func main(){
	n,e:=io.Copy(sink(1),source(2))
	if n==9 && e==nil && f0(1)==1 {println("pass")}
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		path := filepath.Join(dir, "app")
		checkReservationTable(t, path, [2]int{ownershipabi.StackSize, ownershipabi.StackSize})
		if out, err := testenv.Command(t, path).CombinedOutput(); err != nil || string(out) != "pass\n" {
			t.Fatalf("run: %v %q", err, out)
		}
	}
	checkNoAllocations(t, dir, []byte("pass\n"))
}

// Protect unused whole pages. Mark the unused prefix of the last
// partial page and check it after each retirement. This detects both
// stores beyond the final PC/SP bound and excessive clearing.
func TestProtectedWorkerStack(t *testing.T) {
	const anchor = "lo := uintptr(usable)"
	const protect = `if n := ownershipStackSizes.workerClear; gp != &ownershipMainG && n != 0 && n < size {
		unused := (size - n) &^ (ownershipabi.StackPageSize - 1)
		if unused != 0 && !ownershipProtectStack(usable, unused) {
			ownershipFatal()
		}
		for i := unused; i < size-n; i++ {
			*(*byte)(unsafe.Add(usable, i)) = 0xa5
		}
	}
	`
	const clearStack = "memclrNoHeapPointers(unsafe.Pointer(hi-n), n)"
	const check = `
		for i := (size - n) &^ (ownershipabi.StackPageSize - 1); i < size-n; i++ {
			if *(*byte)(unsafe.Pointer(hi-size+i)) != 0xa5 {
				ownershipFatal()
			}
		}`
	overlay := stackRuntimeOverlay(t, [2]string{anchor, protect + anchor}, [2]string{clearStack, clearStack + check})
	const page = ownershipabi.StackPageSize
	for _, width := range []int{256, page, 2 * page} {
		t.Run(fmt.Sprint(width), func(t *testing.T) {
			dir := setup(t)
			prefix, _, _ := strings.Cut(ownedStackFixture(1, width), "func main()")
			prefix = strings.Replace(prefix, "package main", "package main\nimport \"sync\"", 1)
			write(t, dir, "main.go", prefix+`
func main(){
	var wg sync.WaitGroup
	var result [8]int
	for r:=range 64 {
		for i:=range 8 {
			wg.Go(func(){result[i]=f0((r+i)&7)})
		}
		wg.Wait()
		for i,v:=range result {
			if v!=(r+i)&7{return}
		}
	}
	println("pass")
}`)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, append([]string{"-ownership", overlay}, flags...)...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				path := filepath.Join(dir, "app")
				budgets, n := readStackBudgets(t, path)
				if n <= uint64(width) || n >= uint64(width/page+1)*page || n >= budgets[1][0] {
					t.Fatalf("expected unused pages, got %d for %v", n, budgets)
				}
				if out, err := testenv.Command(t, path).CombinedOutput(); err != nil || string(out) != "pass\n" {
					t.Fatalf("run: %v %q", err, out)
				}
			}
			// Ensure the test actually exercises the cache. A single
			// additional cleared byte must trip the partial-page check.
			if width == 256 {
				const excess = "memclrNoHeapPointers(unsafe.Pointer(hi-n-1), n+1)"
				bad := stackRuntimeOverlay(t, [2]string{anchor, protect + anchor}, [2]string{clearStack, excess + check})
				if out, err := build(t, dir, "-ownership", bad); err != nil {
					t.Fatalf("build control: %v %s", err, out)
				}
				out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(out) != 0 {
					t.Fatalf("excess clear escaped check: %v %q", err, out)
				}
			}
		})
	}
}

func stackRuntimeOverlay(t *testing.T, edits ...[2]string) string {
	t.Helper()
	return runtimeSourceOverlay(t, "ownership_linux_amd64.go", edits...)
}

func runtimeSourceOverlay(t *testing.T, file string, edits ...[2]string) string {
	t.Helper()
	return packageSourceOverlay(t, "runtime", file, edits...)
}

func packageSourceOverlay(t *testing.T, pkg, file string, edits ...[2]string) string {
	t.Helper()
	original := filepath.Join(testenv.GOROOT(t), "src", pkg, file)
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	source := string(data)
	for _, edit := range edits {
		if strings.Count(source, edit[0]) != 1 {
			t.Fatalf("cannot locate source edit %q", edit[0])
		}
		source = strings.Replace(source, edit[0], edit[1], 1)
	}
	overlayDir := t.TempDir()
	write(t, overlayDir, file, source)
	spec, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(overlayDir, file)}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, overlayDir, "overlay.json", string(spec))
	return "-overlay=" + filepath.Join(overlayDir, "overlay.json")
}

func TestWorkerStackLayout(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", ownedStackFixture(1, 8192))
	const anchor = "workerClear: ownershipabi.StackSize,"
	overlay := stackRuntimeOverlay(t, [2]string{anchor, "workerClear: ownershipabi.StackPageSize,"})
	if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership: invalid stack reservation layout") {
		t.Fatalf("inconsistent worker table: %v %s", err, out)
	}
}
