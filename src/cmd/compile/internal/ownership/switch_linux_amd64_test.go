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
	"testing"
)

// Only the driver and trampoline are replaced. Linker restrictions, the
// switch instructions and the stack allocator are the installed versions.
func TestOwnershipDispatch(t *testing.T) {
	dir := setup(t)
	source := func(name string) string {
		t.Helper()
		data, err := os.ReadFile(filepath.Join("testdata", "switch", name))
		if err != nil {
			t.Fatal(err)
		}
		return string(data)
	}
	write(t, dir, "main.go", source("main.go"))
	driver := source("main_linux_amd64.s")
	const filename = "ownership_main_linux_amd64.s"
	original := filepath.Join(testenv.GOROOT(t), "src", "runtime", filename)
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(dir, filename+".txt")}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "overlay.json", string(overlay))
	const unmodified = "A0\nB0\nA1\nB1\nA2\nB2\n"
	const before = "// before first dispatch"
	const first = "LEAQ FIRST, DI\n\t"
	const ready = "MOVL $const__Grunnable, AX"
	const park = "CALL runtime·ownershipPark<ABIInternal>(SB)\n\tJMP again"
	for _, tc := range []struct {
		name, replace, with string
		linkError           string
		exit                int
		want                string
	}{
		{name: "alternate", want: unmodified},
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
			write(t, dir, filename+".txt", body)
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
				got, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
				var exit *exec.ExitError
				if (tc.exit == 0 && err != nil) || (tc.exit != 0 && (!errors.As(err, &exit) || exit.ExitCode() != tc.exit)) || string(got) != tc.want {
					t.Fatalf("%v: want exit %d and %q, got %v and %q", flags, tc.exit, tc.want, err, got)
				}
			}
		})
	}
	t.Run("stack bound", func(t *testing.T) {
		write(t, dir, filename+".txt", driver)
		for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
			compile := func(width int) (string, error) {
				main := strings.Replace(source("main.go"), "const width = 2048", fmt.Sprintf("const width = %d", width), 1)
				write(t, dir, "main.go", main)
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
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != unmodified {
				t.Fatalf("%v: exact fit: %v %q", flags, err, out)
			}
			if out, err := compile(exact + 8); err == nil || !strings.Contains(out, "8 bytes over limit") {
				t.Fatalf("%v: one word over: %v\n%s", flags, err, out)
			}
		}
	})

}
