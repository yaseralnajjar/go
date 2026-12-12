// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/dwarf"
	"debug/elf"
	"encoding/binary"
	"errors"
	"internal/testenv"
	"os/exec"
	"path/filepath"
	"runtime"
	"syscall"
	"testing"
)

// Inspect the unmodified executable at the first instruction of main. No
// user-callable runtime hook or special build of the runtime is needed.
func TestBootstrapThread(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nfunc main() {}\n")
	if out, err := build(t, dir, "-ownership"); err != nil {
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
	for _, name := range []string{"main.main", "runtime.g0", "runtime.m0", "runtime.settls.abi0"} {
		if addr[name] == 0 {
			t.Fatalf("missing symbol %s", name)
		}
	}
	offset := bootstrapOffsets(t, f)
	runtime.LockOSThread() // ptrace requests must come from the tracing thread
	defer runtime.UnlockOSThread()
	cmd := testenv.Command(t, path)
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
	var initialSP uint64
	for steps := 0; ; steps++ {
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
		if steps == 0 {
			initialSP = regs.Rsp
		}
		if regs.Rip == addr["main.main"] {
			break
		}
		if steps == 128 {
			t.Fatal("bootstrap did not reach main")
		}
		if err := syscall.PtraceSingleStep(pid); err != nil {
			t.Fatal(err)
		}
	}
	word := func(addr uint64) uint64 {
		t.Helper()
		var b [8]byte
		if n, err := syscall.PtracePeekData(pid, uintptr(addr), b[:]); err != nil || n != len(b) {
			t.Fatalf("read at %#x: %d bytes, %v", addr, n, err)
		}
		return binary.LittleEndian.Uint64(b[:])
	}
	g, m := addr["runtime.g0"], addr["runtime.m0"]
	if regs.Fs_base != m+offset("runtime.m", "tls")+8 || regs.R14 != g || word(regs.Fs_base-8) != g {
		t.Fatalf("incorrect thread identity: FS base %#x, R14 %#x, g0 %#x, m0 %#x", regs.Fs_base, regs.R14, g, m)
	}
	if word(g+offset("runtime.g", "m")) != m || word(m+offset("runtime.m", "g0")) != g {
		t.Fatal("g0 and m0 do not refer to each other")
	}
	stack := g + offset("runtime.g", "stack")
	lo := word(stack + offset("runtime.stack", "lo"))
	hi := word(stack + offset("runtime.stack", "hi"))
	guard := word(g + offset("runtime.g", "stackguard0"))
	if hi != initialSP || regs.Rsp != hi-8 || hi-lo != 64<<10 || guard <= lo || guard >= regs.Rsp ||
		guard != word(g+offset("runtime.g", "stackguard1")) {
		t.Fatalf("stack [%#x,%#x), guard %#x, SP %#x, initial SP %#x", lo, hi, guard, regs.Rsp, initialSP)
	}
	if regs.Rbp != 0 || regs.Eflags&(1<<10) != 0 {
		t.Fatalf("entry frame pointer %#x, flags %#x", regs.Rbp, regs.Eflags)
	}
	if err := syscall.PtraceDetach(pid); err != nil {
		t.Fatal(err)
	}
	if err := cmd.Wait(); err != nil {
		t.Fatal(err)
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
		case "runtime.g", "runtime.m", "runtime.stack":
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
