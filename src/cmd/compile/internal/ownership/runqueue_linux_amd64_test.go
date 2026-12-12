// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"crypto/sha256"
	"debug/buildinfo"
	"debug/elf"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

func TestNativeHandoffQueue(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func worker(c chan int){
	p:=cell();*p=2
	for i:=range 600{c<-i+*p}
	<-c;println("unexpected resume")
}
func main(){
	c:=make(chan int);go worker(c)
	var sum int
	for range 600{v:=<-c;sum+=v}
	if sum==600*599/2+1200{println("pass")}
}
`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, append([]string{"-ownership"}, flags...)...); err != nil {
			t.Fatalf("build %v: %v\n%s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		info, err := buildinfo.ReadFile(app)
		if err != nil {
			t.Fatal(err)
		}
		var normalized bool
		for _, setting := range info.Settings {
			if setting.Key == "OwnershipRuntimeOptimized" {
				normalized = setting.Value == "true"
			}
		}
		if normalized != (len(flags) != 0) {
			t.Fatalf("%v: runtime flag normalization recorded as %t", flags, normalized)
		}
		obj, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^runtime.ownership(Publish|Take)$", app).CombinedOutput()
		if err != nil {
			t.Fatal(err)
		}
		for _, dest := range []string{"runtime.runqget", "runtime.runqputbatch"} {
			if strings.Count(string(obj), "CALL "+dest+"(SB)") != 1 {
				t.Fatalf("%v: missing direct %s\n%s", flags, dest, obj)
			}
		}
		checkWorkerExit(t, app, 1, 0, func(f *elf.File, syms []elf.Symbol, pid int) {
			offset := bootstrapOffsets(t, f)
			table := make(map[string]elf.Symbol)
			for _, s := range syms {
				table[s.Name] = s
			}
			checkQueueCounters(t, table["runtime.ownershipP"], pid, offset, 602)
			// Both symbols are relocation-free, so the linked bytes must be
			// identical to the upstream 1.27.5 linux/amd64 v1 archive.
			for name, want := range map[string]string{
				"runtime.runqget":      "67e45102cb6231610ca12a909a05bae313c774fa79728fc735ac4d891e3c91c3",
				"runtime.runqputbatch": "fef719527d52d8706283a255be7b641b3570b31ac9376dea22f4f9b336954941",
			} {
				s := table[name]
				if s.Size == 0 {
					t.Fatalf("missing %s", name)
				}
				section := f.Sections[s.Section]
				code := make([]byte, s.Size)
				if _, err := section.ReadAt(code, int64(s.Value-section.Addr)); err != nil {
					t.Fatal(err)
				}
				if got := fmt.Sprintf("%x", sha256.Sum256(code)); got != want {
					t.Fatalf("%s hash %s, want %s", name, got, want)
				}
			}
		})
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=runtime=-l", "-gcflags=all=-l"); err != nil {
		t.Fatalf("last matching wildcard: %v %s", err, out)
	}
	if out, err := build(t, dir, "-ownership", "-gcflags=all=-l", "-gcflags=runtime=-l"); err == nil || !strings.Contains(out, "requires optimized runtime code") {
		t.Fatalf("last matching runtime flags: %v %s", err, out)
	}
	// This counted compiler flag bypasses the driver's normalization.
	// The raw archive still has to pass the independent link-time check.
	if out, err := build(t, dir, "-ownership", "-gcflags=runtime=-l=1"); err == nil || !strings.Contains(out, "unverified native run queue entry") {
		t.Fatalf("unoptimized runtime archive: %v %s", err, out)
	}
}

func checkQueueCounters(t *testing.T, p elf.Symbol, pid int, offset func(string, string) uint64, want uint32) {
	t.Helper()
	if p.Value == 0 {
		t.Fatal("missing native P")
	}
	for _, field := range []string{"runqhead", "runqtail", "runnext"} {
		var data [8]byte
		if n, err := syscall.PtracePeekData(pid, uintptr(p.Value+offset("runtime.p", field)), data[:]); err != nil || n != len(data) {
			t.Fatalf("read %s: %d %v", field, n, err)
		}
		if field == "runnext" {
			if binary.LittleEndian.Uint64(data[:]) != 0 {
				t.Fatal("runnext occupied")
			}
		} else if count := binary.LittleEndian.Uint32(data[:]); count != want {
			t.Errorf("%s = %d, want %d", field, count, want)
		}
	}
}

// The first exchange starts the worker. The second matches it immediately
// before main returns. Only main, worker, main and the drop continuation run.
func TestNativeQueueMatchedOwner(t *testing.T) {
	for _, tc := range []struct{ name, worker, main string }{
		{"sender", "a:=cell(); c<-a; b:=cell(); c<-b", "a:=<-c; println(\"pass\"); b:=<-c; _=*a+*b"},
		{"receiver", "a:=<-c; b:=<-c; _=*a+*b", "a:=cell(); c<-a; b:=cell(); println(\"pass\"); c<-b"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc cell()*int{return new(int)}\nfunc worker(c chan *int){"+tc.worker+";println(\"late\")}\nfunc main(){c:=make(chan *int);go worker(c);"+tc.main+"}")
			if out, err := build(t, dir, "-ownership"); err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			checkWorkerExit(t, filepath.Join(dir, "app"), 2, 0, func(f *elf.File, syms []elf.Symbol, pid int) {
				for _, s := range syms {
					if s.Name == "runtime.ownershipP" {
						checkQueueCounters(t, s, pid, bootstrapOffsets(t, f), 4)
						return
					}
				}
				t.Fatal("missing native P")
			})
		})
	}
}

func TestNativeHandoffQueueFailures(t *testing.T) {
	const handoff = "ownership_handoff_linux_amd64.go"
	const start = "ownershipStartWorker()\n\t\t\townershipPublish(&ownershipWorkerG)"
	const put = "runqputbatch(&ownershipP, &q)"
	const get = "func runqget(pp *p) (gp *g, inheritTime bool) {"
	for _, tc := range []struct{ name, file, old, replacement, diagnostic, output string }{
		{"unpublished worker", handoff, start, "ownershipStartWorker()", "", ""},
		{"empty publication", handoff, "gQueue{head: u, tail: u, size: 1}", "gQueue{}", "", ""},
		{"foreign slot", handoff, put, put + "\n\townershipP.runq[tail%uint32(len(ownershipP.runq))] = 0", "", ""},
		{"full ring", handoff, put, "ownershipP.runqtail = ownershipP.runqhead + uint32(len(ownershipP.runq))\n" + put, "", ""},
		{"inlined queue read", handoff, put, "if !runqempty(&ownershipP) { ownershipFatal() }\n\t" + put, "inlines private native queue operation runtime.runqempty", ""},
		{"changed leaf", "proc.go", get, get + "\n\tif pp == nil { return nil, false }", "unverified native run queue entry runtime.runqget", ""},
		{"slow path", handoff, put, "runqput(&ownershipP, gp, false)\n" + put, "unsupported function runtime.runqput", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func worker(c chan int){c<-47}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==47{println("pass")}}
`)
			original := filepath.Join(testenv.GOROOT(t), "src", "runtime", tc.file)
			source, err := os.ReadFile(original)
			if err != nil {
				t.Fatal(err)
			}
			if strings.Count(string(source), tc.old) != 1 {
				t.Fatalf("cannot identify %q", tc.old)
			}
			write(t, dir, "replacement.txt", strings.Replace(string(source), tc.old, tc.replacement, 1))
			overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(dir, "replacement.txt")}})
			if err != nil {
				t.Fatal(err)
			}
			write(t, dir, "overlay.json", string(overlay))
			out, err := build(t, dir, "-ownership", "-overlay="+filepath.Join(dir, "overlay.json"))
			if tc.diagnostic != "" {
				if err == nil || !strings.Contains(out, tc.diagnostic) {
					t.Fatalf("link: %v %s", err, out)
				}
				return
			}
			if err != nil {
				t.Fatalf("build: %v %s", err, out)
			}
			trace, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput()
			exit, ok := err.(*exec.ExitError)
			if !ok || exit.ExitCode() != 2 || string(trace) != tc.output {
				t.Fatalf("run: %v %q", err, trace)
			}
		})
	}
}
