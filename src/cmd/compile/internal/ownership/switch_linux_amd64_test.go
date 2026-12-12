// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"internal/abi"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

const dispatchOutput = "A0\nB0\nA1\nB1\nA2\nB2\n"

// Only the driver and trampoline are replaced. Linker restrictions, the
// switch instructions and the stack allocator are the installed versions.
func setupDispatch(t testing.TB) (dir, main, driver string) {
	t.Helper()
	dir = setup(t)
	source := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "switch", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	main = source("main.go")
	driver = source("main_linux_amd64.s")
	write(t, dir, "main.go", main)
	write(t, dir, "driver.txt", driver)
	original := filepath.Join(testenv.GOROOT(t), "src", "runtime", "ownership_main_linux_amd64.s")
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(dir, "driver.txt")}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "overlay.json", string(overlay))
	return dir, main, driver
}

func TestOwnershipDispatch(t *testing.T) {
	dir, main, driver := setupDispatch(t)
	const before = "// before first dispatch"
	const first = "LEAQ FIRST, DI\n\t"
	const ready = "MOVL $const__Grunnable, AX"
	const park = "CALL runtime·ownershipPark<ABIInternal>(SB)\n\tJMP again"
	for _, tc := range []struct {
		name, replace, with string
		linkError           string
		exit                int
		signal              syscall.Signal
		want                string
	}{
		{name: "alternate", want: dispatchOutput},
		{name: "upper guard byte", replace: before, with: first + "MOVQ (g_stack+stack_lo)(DI), AX\n\tMOVB $1, -1(AX)", signal: syscall.SIGSEGV},
		{name: "lower guard byte", replace: before, with: "LEAQ SECOND, DI\n\tMOVQ (g_stack+stack_lo)(DI), AX\n\tMOVB $1, -const_ownershipGuardSize(AX)", signal: syscall.SIGSEGV},
		{name: "finished without continuation", replace: "// first finished", with: first + "MOVL $const__Grunnable, g_atomicstatus(DI)\n\tMOVQ DI, AX\n\tCALL runtime·ownershipDispatch<ABIInternal>(SB)", exit: 2, want: "A0\nB0\nA1\nB1\nA2\n"},
		{name: "reuse descriptor", replace: "// both freed", with: "LAUNCH(FIRST, 1)\n\tRUN(FIRST, const__Grunnable)\n\tRUN(FIRST, const__Grunnable)\n\tRUN(FIRST, const__Gdead)\n\tLEAQ FIRST, AX\n\tCALL runtime·ownershipStackFree<ABIInternal>(SB)", want: dispatchOutput + "A0\nA1\nA2\n"},
		{name: "double free", replace: "// both freed", with: "LEAQ FIRST, AX\n\tCALL runtime·ownershipStackFree<ABIInternal>(SB)", exit: 2, want: dispatchOutput},
		{name: "duplicate launch", replace: before, with: "LAUNCH(FIRST, 1)", exit: 2},
		{name: "interior entry PC", replace: "LEAQ runtime·ownershipMainTrampoline<ABIInternal>(SB), AX", with: "LEAQ runtime·ownershipMainTrampoline<ABIInternal>+1(SB), AX", linkError: "runtime.ownershipRunMain requires a private stack transition via runtime.ownershipMainTrampoline"},
		{name: "worker names main G", replace: ready, with: "LEAQ FIRST, DI\n\t" + ready, linkError: "runtime.ownershipMainTrampoline requires a private stack transition via runtime.ownershipMainG"},
		{name: "worker frees stack", replace: ready, with: "CALL runtime·ownershipStackFree<ABIInternal>(SB)\n\t" + ready, linkError: "runtime.ownershipMainTrampoline requires a private stack transition via runtime.ownershipStackFree"},
		{name: "tail dispatch", replace: before, with: "LEAQ FIRST, AX\n\tJMP runtime·ownershipDispatch<ABIInternal>(SB)", linkError: "runtime.ownershipRunMain requires a private stack transition via runtime.ownershipDispatch"},
		{name: "idle", replace: before, with: first + "MOVL $const__Gidle, g_atomicstatus(DI)", exit: 2},
		{name: "dead", replace: "// first finished", with: "LEAQ FIRST, AX\n\tCALL runtime·ownershipDispatch<ABIInternal>(SB)", exit: 2, want: "A0\nB0\nA1\nB1\nA2\n"},
		{name: "free suspended", replace: "// first suspended", with: "LEAQ FIRST, AX\n\tCALL runtime·ownershipStackFree<ABIInternal>(SB)", exit: 2, want: "A0\n"},
		{name: "stack base", replace: before, with: first + "MOVQ (g_stack+stack_lo)(DI), AX\n\tMOVQ AX, (g_sched+gobuf_sp)(DI)", exit: 2},
		{name: "unaligned", replace: before, with: first + "DECQ (g_sched+gobuf_sp)(DI)", exit: 2},
		{name: "above top", replace: before, with: first + "SUBQ $8, g_stktopsp(DI)", exit: 2},
		{name: "top outside mapping", replace: before, with: first + "ADDQ $8, g_stktopsp(DI)", exit: 2},
		{name: "wrong descriptor", replace: before, with: first + "MOVQ R14, (g_sched+gobuf_g)(DI)", exit: 2},
		{name: "closure context", replace: before, with: first + "MOVQ DI, (g_sched+gobuf_ctxt)(DI)", exit: 2},
		{name: "attached", replace: before, with: first + "MOVQ g_m(R14), AX\n\tMOVQ AX, g_m(DI)", exit: 2},
		{name: "busy thread", replace: before, with: first + "MOVQ g_m(R14), AX\n\tMOVQ DI, m_curg(AX)", exit: 2},
		{name: "wrong thread stack", replace: before, with: first + "MOVQ g_m(R14), AX\n\tMOVQ DI, m_g0(AX)", exit: 2},
		{name: "nil descriptor", replace: before, with: "XORL AX, AX\n\tCALL runtime·ownershipDispatch<ABIInternal>(SB)", exit: 2},
		{name: "wrong running G", replace: ready, with: "MOVQ g_m(R14), DX\n\tMOVQ $0, m_curg(DX)\n\t" + ready, exit: 2, want: "A0\n"},
		{name: "resume above top", replace: ready, with: "MOVQ SP, g_stktopsp(R14)\n\tSUBQ $8, g_stktopsp(R14)\n\t" + ready, exit: 2, want: "A0\n"},
		{name: "dead with live frame", replace: ready, with: "MOVL $const__Gdead, AX", exit: 2, want: "A0\n"},
		{name: "unknown transition", replace: ready, with: "MOVL $const__Gwaiting, AX", exit: 2, want: "A0\n"},
		{name: "driver park", replace: before, with: "CALL runtime·ownershipPark<ABIInternal>(SB)", linkError: "runtime.ownershipRunMain requires a private stack transition via runtime.ownershipPark"},
		{name: "worker dispatch", replace: park, with: "CALL runtime·ownershipDispatch<ABIInternal>(SB)\n\tJMP again", linkError: "runtime.ownershipMainTrampoline requires a private stack transition via runtime.ownershipDispatch"},
		{name: "raw restore", replace: before, with: "CALL runtime·gogo(SB)", linkError: "runtime.ownershipRunMain requires a private stack transition via runtime.gogo"},
		{name: "park address", replace: park, with: "LEAQ runtime·ownershipPark<ABIInternal>(SB), AX\n\tJMP again", linkError: "runtime.ownershipMainTrampoline requires a private stack transition via runtime.ownershipPark"},
		{name: "tail jump", replace: park, with: "JMP runtime·ownershipPark<ABIInternal>(SB)\n\tJMP again", linkError: "runtime.ownershipMainTrampoline requires a private stack transition via runtime.ownershipPark"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			body := driver
			if tc.replace != "" {
				if strings.Count(body, tc.replace) != 1 {
					t.Fatalf("cannot locate unique fixture text %q", tc.replace)
				}
				body = strings.Replace(body, tc.replace, tc.with, 1)
			}
			write(t, dir, "driver.txt", body)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				out, err := build(t, dir, append([]string{"-ownership", "-overlay=" + filepath.Join(dir, "overlay.json")}, flags...)...)
				if tc.linkError != "" {
					if err == nil || !strings.Contains(out, tc.linkError) {
						t.Fatalf("%v: want %q, got %v\n%s", flags, tc.linkError, err, out)
					}
					continue
				}
				if err != nil {
					t.Fatalf("%v: build: %v\n%s", flags, err, out)
				}
				cmd := testenv.Command(t, filepath.Join(dir, "app"))
				cmd.Dir = dir
				got, err := cmd.CombinedOutput()
				var exit *exec.ExitError
				if tc.signal != 0 {
					if !errors.As(err, &exit) || exit.Sys().(syscall.WaitStatus).Signal() != tc.signal || string(got) != tc.want {
						t.Fatalf("%v: want %v and %q, got %v and %q", flags, tc.signal, tc.want, err, got)
					}
					continue
				}
				if (tc.exit == 0 && err != nil) || (tc.exit != 0 && (!errors.As(err, &exit) || exit.ExitCode() != tc.exit)) || string(got) != tc.want {
					t.Fatalf("%v: want exit %d and %q, got %v and %q", flags, tc.exit, tc.want, err, got)
				}
			}
		})
	}
	t.Run("stack bound", func(t *testing.T) {
		write(t, dir, "driver.txt", driver)
		for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
			compile := func(width int) (string, error) {
				body := strings.Replace(main, "const width = 2048", fmt.Sprintf("const width = %d", width), 1)
				write(t, dir, "main.go", body)
				return build(t, dir, append([]string{"-ownership", "-overlay=" + filepath.Join(dir, "overlay.json")}, flags...)...)
			}
			const limit = abi.OwnershipMainStackSize
			out, err := compile(limit)
			_, msg, _ := strings.Cut(out, "ownership: ")
			var height int
			if n, _ := fmt.Sscanf(msg, "%d-byte call chain", &height); err == nil || n != 1 || height <= limit || height >= 2*limit {
				t.Fatalf("%v: cannot measure frame size: %v\n%s", flags, err, out)
			}
			exact := 2*limit - height
			if out, err := compile(exact); err != nil {
				t.Fatalf("%v: exact fit: %v\n%s", flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != dispatchOutput {
				t.Fatalf("%v: exact fit: %v %q", flags, err, out)
			}
			if out, err := compile(exact + 8); err == nil || !strings.Contains(out, "calls main.fill<") || !strings.HasSuffix(strings.TrimSpace(out), "\n    8 bytes over limit") {
				t.Fatalf("%v: one word over: %v\n%s", flags, err, out)
			}
		}
	})

}

// The driver keeps both mappings live until both Gs have finished, then
// frees them in reverse order. A park or resume must not remap either G.
func TestOwnershipDispatchMappings(t *testing.T) {
	dir, _, _ := setupDispatch(t)
	testenv.MustHaveExecPath(t, "strace")
	trace := filepath.Join(dir, "trace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", trace, "true").CombinedOutput(); err != nil {
		t.Skipf("requires strace and ptrace: %v\n%s", err, out)
	}
	if out, err := build(t, dir, "-ownership", "-overlay="+filepath.Join(dir, "overlay.json")); err != nil {
		t.Fatalf("build: %v\n%s", err, out)
	}
	if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,mprotect,munmap", "-o", trace, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != dispatchOutput {
		t.Fatalf("trace: %v %q", err, out)
	}
	data, err := os.ReadFile(trace)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected two map/protect/unmap sets:\n%s", data)
	}
	var previous string
	for i := range 2 {
		mapping, guard, release := lines[2*i], lines[2*i+1], lines[5-i]
		_, base, ok := strings.Cut(mapping, "= ")
		if !ok || !strings.HasPrefix(mapping, "mmap(NULL, 32768, ") || !strings.HasPrefix(base, "0x") || base == previous ||
			!strings.HasPrefix(guard, "mprotect("+base+", 16384, PROT_NONE)") || !strings.HasSuffix(guard, "= 0") ||
			!strings.HasPrefix(release, "munmap("+base+", 32768)") || !strings.HasSuffix(release, "= 0") {
			t.Fatalf("incorrect stack lifetime:\n%s", data)
		}
		previous = base
	}
}

// Each dispatch includes a round trip through g0 and the checked fixture
// calls. The fast path does no I/O after the first three rounds per G.
func BenchmarkOwnershipDispatch(b *testing.B) {
	dir, _, _ := setupDispatch(b)
	const extra = 100000
	const dispatches = 2 * (3 + extra)
	flags := fmt.Sprintf("-asmflags=runtime=-D=EXTRA_ROUNDS=%d", extra)
	if out, err := build(b, dir, "-ownership", flags, "-overlay="+filepath.Join(dir, "overlay.json")); err != nil {
		b.Fatalf("build: %v\n%s", err, out)
	}
	app := filepath.Join(dir, "app")
	for b.Loop() {
		if out, err := testenv.Command(b, app).CombinedOutput(); err != nil || string(out) != dispatchOutput {
			b.Fatalf("run: %v %q", err, out)
		}
	}
	b.ReportMetric(float64(b.Elapsed().Nanoseconds())/(float64(b.N)*dispatches), "ns/dispatch")
}
