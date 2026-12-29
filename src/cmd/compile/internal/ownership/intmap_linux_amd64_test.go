// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"encoding/json"
	"fmt"
	"internal/testenv"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// A receive with no later use retires the table before parking. A
// pending send or a read after the receive keeps it until cancellation.
func TestIntegerMapWorkerCleanup(t *testing.T) {
	for _, tc := range []struct {
		name                string
		count, cells, pages int
	}{
		{"cell", 2, 1, 0}, {"page", 33, 0, 1}, {"page7KiB", 128, 0, 1}, {"mapping", 513, 0, 0},
	} {
		for _, exchange := range []string{"c<-len(m)", "<-c", "<-c;println(len(m))"} {
			t.Run(fmt.Sprintf("%s/%s", tc.name, exchange), func(t *testing.T) {
				dir := setup(t)
				src := fmt.Sprintf(`package main
func worker(c chan int){
	for round:=range 5{
		m:=make(map[int]int)
		for i:=range %d{m[i]=i+round}
		if round<3{continue}
		if round==3{break}
	}
	m:=make(map[int]int);for i:=range %d{m[i]=i}
	c<-m[%d];%s
}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==%d{println("pass")}}
`, tc.count, tc.count, tc.count-1, exchange, tc.count-1)
				write(t, dir, "main.go", src)
				cells, pages, mappings := tc.cells, tc.pages, 1
				if exchange == "<-c" {
					cells, pages, mappings = 0, 0, 0
				}
				for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
					if out, err := build(t, dir, flags...); err != nil {
						t.Fatalf("build %v: %v %s", flags, err, out)
					}
					app := filepath.Join(dir, "app")
					checkWorkerPools(t, app, cells, pages)
					if tc.count != 513 {
						continue
					}
					testenv.MustHaveExecPath(t, "strace")
					path := filepath.Join(dir, "trace")
					if out, err := testenv.Command(t, "strace", "-qq", "-e", "trace=mmap,munmap,write", "-o", path, app).CombinedOutput(); err != nil || string(out) != "pass\n" {
						t.Fatalf("trace: %v %s", err, out)
					}
					// The 7 KiB table fits in the second pool. Each of four
					// loop-local tables and the suspended table then uses
					// three mappings, of 14, 28 and 56 KiB.
					sizes := slices.Repeat([]int{14 << 10, 28 << 10, 56 << 10}, 5)
					checkWorkerMappings(t, path, len(sizes), mappings, sizes...)
				}
			})
		}
	}
}

func TestIntegerMapAllocationFailures(t *testing.T) {
	dir := setup(t)
	testenv.MustHaveExecPath(t, "strace")
	if out, err := testenv.Command(t, "strace", "-qq", "-o", os.DevNull, "true").CombinedOutput(); err != nil {
		t.Skipf("ptrace unavailable: %v %s", err, out)
	}
	write(t, dir, "main.go", `package main
func main(){m:=make(map[int]int);for i:=range 513{m[i]=i};if len(m)==513{println("pass")}}`)
	if out, err := build(t, dir, "-ownership"); err != nil {
		t.Fatalf("build: %v %s", err, out)
	}
	app := filepath.Join(dir, "app")
	elf, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "nm", app).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{" T runtime.mallocgc", " T runtime.gcStart", " T runtime.morestack", " T runtime.mapassign", " T internal/runtime/maps."} {
		if strings.Contains(string(elf), name) {
			t.Fatalf("unexpected map dependency %s", name)
		}
	}
	for _, op := range []string{"mmap", "munmap"} {
		t.Run(op, func(t *testing.T) {
			path := filepath.Join(dir, op+".trace")
			args := []string{"-qq", "-o", path, "-e", "trace=" + op + ",exit_group"}
			if out, err := testenv.Command(t, "strace", append(args, app)...).CombinedOutput(); err != nil || string(out) != "pass\n" {
				t.Fatalf("reference: %v %s", err, out)
			}
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			match := ", 28672)"
			if op == "mmap" {
				match = "NULL, 57344,"
			}
			n := 0
			found := false
			for line := range strings.SplitSeq(strings.TrimSpace(string(data)), "\n") {
				if strings.HasPrefix(line, op+"(") {
					n++
					if strings.Contains(line, match) {
						found = true
						break
					}
				}
			}
			if !found {
				t.Fatalf("missing growth syscall: %s", data)
			}
			args = append(args, "-e", fmt.Sprintf("inject=%s:error=ENOMEM:when=%d", op, n), app)
			out, err := testenv.Command(t, "strace", args...).CombinedOutput()
			if exit, ok := err.(*exec.ExitError); !ok || exit.ExitCode() != 2 || len(out) != 0 {
				t.Fatalf("injected failure: %v %q", err, out)
			}
			data, err = os.ReadFile(path)
			if err != nil || !strings.Contains(string(data), "ENOMEM") || !strings.Contains(string(data), "exit_group(2)") {
				t.Fatalf("missing injected failure: %v %s", err, data)
			}
		})
	}
}

func TestIntegerMapSuspendedOwners(t *testing.T) {
	for _, tc := range []struct {
		name, worker string
		cells        int
	}{
		{"both live", "m:=make(map[int]int);m[7]=3;c<-m[7];<-c;if m[7]!=3{println(\"bad\")}", 2},
		{"worker cleared", "m:=make(map[int]int);m[7]=3;v:=m[7];clear(m);c<-v;<-c", 1},
		{"before worker make", "c<-3;<-c;m:=make(map[int]int);m[7]=3", 1},
		{"after worker scope", "v:=0;if true{m:=make(map[int]int);m[7]=3;v=m[7]};c<-v;<-c", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc worker(c chan int){"+tc.worker+"}\n"+`func main(){
				c:=make(chan int);go worker(c);m:=make(map[int]int);m[7]=4
				r:=<-c;if r+m[7]==7{println("pass")}
			}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), tc.cells, 0)
			}
		})
	}
}

// The checked programs here never call clear themselves. Poisoning the record
// on every generated scope exit turns a repeated drop into an observable error,
// even for a map that never allocated. Each new make must reset the record.
func TestIntegerMapDropPoison(t *testing.T) {
	dir := setup(t)
	const file = "ownership_intmap_linux_amd64.go"
	original := filepath.Join(testenv.GOROOT(t), "src", "runtime", file)
	data, err := os.ReadFile(original)
	if err != nil {
		t.Fatal(err)
	}
	const clear = "func ownershipIntMapClear(m *ownershipIntMap) {"
	if strings.Count(string(data), clear) != 1 {
		t.Fatal("missing map clear primitive")
	}
	start := strings.Index(string(data), clear)
	before, body := string(data[:start]), string(data[start:])
	end := strings.Index(body, "\n}")
	if end < 0 {
		t.Fatal("incomplete map clear primitive")
	}
	body = strings.Replace(body[:end], clear, clear+"\nif m.capacity == ^uintptr(0) { ownershipFatal() }", 1) +
		"\nm.capacity = ^uintptr(0)" + body[end:]
	overlayDir := t.TempDir()
	write(t, overlayDir, file, before+body)
	overlay, err := json.Marshal(map[string]map[string]string{"Replace": {original: filepath.Join(overlayDir, file)}})
	if err != nil {
		t.Fatal(err)
	}
	write(t, overlayDir, "overlay.json", string(overlay))
	write(t, dir, "main.go", `package main
func get(n int)int{
	h:=0
	for i:=range 12{
		m:=make(map[int]int)
		if i==0 && n<0{return 9}
		for j:=range 129{m[j]=j+i}
		if i==1{continue};if i==4{break};if i==n{return m[128]}
		h+=m[128]
	}
	return h
}
func worker(c chan int){m:=make(map[int]int);for i:=range 513{m[i]=i};c<-m[512];<-c}
func main(){
	c:=make(chan int);go worker(c)
	m:=make(map[int]int);m[0]=7
	for j:=range 1024{i:=j+1;if i%2==0{m[i]+=m[0]}else{m[i]=len(m)}}
	v:=<-c
	if v==512 && m[512]==7 && m[513]==513 && get(2)==130 && get(10)==389 && get(-1)==9 {println("ok")}
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		args := append([]string{"-ownership", "-overlay=" + filepath.Join(overlayDir, "overlay.json")}, flags...)
		if out, err := build(t, dir, args...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}

func TestGenericMapIterationRelease(t *testing.T) {
	dir := setup(t)
	write(t, dir, "table/table.go", `package table
func Count[K ~int](k K)int{
	m:=make(map[K]bool);for i:=range 24{m[k+K(i)]=i%2==0}
	if v,ok:=m[k];v&&ok{return len(m)}
	return 0
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/table"
type Key int
func worker(c chan int){n:=0;for i:=range 1000{n+=table.Count(Key(i))};c<-n;<-c}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==24000{println("pass")}}
`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 0, 0)
	}
}

// Growth through a borrower replaces the caller's allocation. A copy of
// the map header would lose the new mapping or drop the superseded one.
func TestMapBorrowRelease(t *testing.T) {
	for _, tc := range []struct{ name, body, want string }{
		{"return", `
func run()int{m:=make(map[int]int);leaf.Forward(m,257);leaf.Fill(m,513);return m[512]}
func main(){if run()==1024{println("pass")}}`, "1 2 -1 3 -2 -3 write"},
		{"recover", `
func fill(m map[int]int){leaf.Forward(m,513);panic("stop")}
func run(){m:=make(map[int]int);fill(m)}
func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 -1 3 -2 -3 write"},
		{"deferred growth", `
func run(){m:=make(map[int]int);a:=m;defer leaf.Fill(a,513);leaf.Fill(m,257);panic("stop")}
func main(){defer func(){if recover()!=nil{println("pass")}}();run()}`, "1 2 -1 3 -2 -3 write"},
		{"last send", `
func worker(c chan int){m:=make(map[int]int);leaf.Forward(m,513);c<-m[512];<-c}
func main(){c:=make(chan int);go worker(c);if <-c==1024{println("pass")}}`, "A B 1 2 -1 3 -2 -3 write -B -A"},
		{"blocked", `
func worker(c chan int){m:=make(map[int]int);leaf.Forward(m,513);c<-m[512];<-c;println(m[512])}
func main(){c:=make(chan int);go worker(c);if <-c==1024{println("pass")}}`, "A B 1 2 -1 3 -2 write -3 -B -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", mapWriters)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.body)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.want, 14<<10, 28<<10, 56<<10)
			}
		})
	}
}

// Drop the worker's final table whether shutdown cancels a send, a
// receive, or a pending selection. Only the packed word crosses the
// channel. The table stays with the suspended worker.
func TestMapWordCancellation(t *testing.T) {
	for _, tc := range []struct{ name, wait string }{
		{"send", "c<-m[126]"},
		{"receive", "<-c"},
		{"select", "select{case c<-m[126]:case <-c:}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", recordChannel+`
func worker(c chan item){
	m:=make(map[int]item)
	for i:=range 128{m[i]=value(i)}
	c<-m[42]
	`+tc.wait+`
	println(len(m))
}
func main(){
	c:=make(chan item)
	go worker(c)
	v:=<-c
	if good(v){println("pass")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkWorkerPools(t, filepath.Join(dir, "app"), 0, 1)
			}
		})
	}
}
