// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"debug/elf"
	"encoding/json"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
)

// All three entry points must obey the same CPU and OS requirements as
// rt0_go, including when the test host cannot execute a higher level.
func TestOwnershipAMD64(t *testing.T) {
	dir := setup(t)
	cmd := testenv.Command(t, testenv.GoToolPath(t), "run", "mkownershipcpu.go", "-check")
	cmd.Dir = filepath.Join(runtime.GOROOT(), "src/runtime")
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("generated startup: %v %s", err, out)
	}
	for _, level := range []string{"v1", "v2", "v3", "v4"} {
		t.Run(level, func(t *testing.T) {
			for _, tc := range []struct{ entry, src string }{
				{"", `func main(){println("pass")}`},
				{"_stack", `//go:noinline
func fill(p *[8192]byte)byte {p[8191]=42;return p[8191]}
func main(){var a [8192]byte;if fill(&a)==42{println("pass")}}`},
				{"_handoff", `func w(a,b chan int){select{case a<-1:case b<-1:}}
func main(){a:=make(chan int);b:=make(chan int);go w(a,b)
select{case x:=<-a:if x==1{println("pass")};case y:=<-b:if y==1{println("pass")}}}`},
			} {
				write(t, dir, "main.go", "package main\n"+tc.src)
				var want string
				var status int
				for _, flags := range [][]string{nil, {"-ownership"}} {
					if out, err := buildAMD64(t, dir, level, flags...); err != nil {
						t.Fatalf("build %s %v: %v %s", tc.entry, flags, err, out)
					}
					app := filepath.Join(dir, "app")
					if len(flags) != 0 {
						checkCPUEntry(t, app, tc.entry, level)
					}
					run := testenv.Command(t, app)
					output, err := run.CombinedOutput()
					if len(flags) == 0 {
						want = string(output)
						status = run.ProcessState.ExitCode()
						if !(status == 0 && want == "pass\n" || status == 1 && strings.Contains(want, level+" microarchitecture support")) {
							t.Fatalf("ordinary: %v %q", err, output)
						}
					} else if string(output) != want || run.ProcessState.ExitCode() != status {
						t.Fatalf("%s: %v %q, want status %d and %q", tc.entry, err, output, status, want)
					}
				}
			}
		})
	}
}

func checkCPUEntry(t *testing.T, path, suffix, level string) {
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
	var entry, check bool
	for _, s := range syms {
		switch s.Name {
		case "_rt0_amd64_linux_ownership" + suffix:
			entry = f.Entry == s.Value
		case "runtime.ownershipCheckCPU":
			check = true
		case "runtime.gcStart", "runtime.rt0_go":
			t.Fatalf("retained %s", s.Name)
		}
	}
	if !entry || check != (level != "v1") {
		t.Fatalf("suffix %q: entry matches %v, CPU check present %v", suffix, entry, check)
	}
}

// Simulate an unavailable CPUID leaf on an otherwise capable machine.
// The checked entry must exit before package initialization.
func TestOwnershipCPUFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\nfunc init(){println(\"early\")}\nfunc main(){println(\"late\")}")
	for _, tc := range []struct{ name, file, old, new, diagnostic string }{
		{"unsupported", "ownership_cpu_linux_amd64.s", "\tCPUID", "\tXORL AX, AX", ""},
		{"missing", "ownership_linux_amd64.s", "#include \"ownership_g0_amd64.h\"", "#define GOAMD64_v1\n#include \"ownership_g0_amd64.h\"", "startup CPU check does not match"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(runtime.GOROOT(), "src/runtime", tc.file)
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			if !strings.Contains(string(data), tc.old) {
				t.Fatal("missing test site")
			}
			write(t, dir, "replacement.txt", strings.Replace(string(data), tc.old, tc.new, 1))
			overlay, err := json.Marshal(map[string]map[string]string{"Replace": {path: filepath.Join(dir, "replacement.txt")}})
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "overlay.json", string(overlay))
			out, err := buildAMD64(t, dir, "v2", "-ownership", "-overlay="+filepath.Join(dir, "overlay.json"))
			if tc.diagnostic != "" {
				if err == nil || !strings.Contains(out, tc.diagnostic) {
					t.Fatalf("expected %q, got %v %s", tc.diagnostic, err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			buf, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			if e, ok := err.(*exec.ExitError); !ok || e.ExitCode() != 1 || string(buf) != "This program can only be run on AMD64 processors with v2 microarchitecture support.\n" {
				t.Fatalf("startup: %v %q", err, buf)
			}
		})
	}
}
