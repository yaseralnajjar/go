// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The second descent reuses virtual addresses released by the first.
// The caller's address and value must survive both pauses.
func TestStackRetain(t *testing.T) {
	requireWorkerTrace(t)
	const walk = `
func descend(p *int,n int)int{
	if n<2{return *p}
	var frame [128]int
	frame[37]=n
	v:=descend(&frame[37],n-2)
	return v+*p+frame[37]
}

`
	const twice = `
	var a [16]int
	a[9]=42
	p:=&a[9]
	for range 2 {
		if descend(p,800)!=320842{return}
		pause(131072,1)
	}
`
	const main = `
func signal(c chan<-int) {c<-1}
func main(){c:=make(chan int);go signal(c);` + twice + `if <-c==1&&*p==42{println("ok")}}`
	const worker = `
func compute(c chan<-int){` + twice + `c<-*p}
func main(){c:=make(chan int);go compute(c);if <-c==42{println("ok")}}`
	const sleep = `import "time"
func pause(n,step int){time.Sleep(1)}
`
	const yield = `func pause(n,step int){for n>0{n-=step}}
`
	for _, tc := range []struct{ name, program string }{
		{"blocking/main", sleep + walk + main},
		{"blocking/worker", sleep + walk + worker},
		// Stay runnable long enough for a trimmed stack to become
		// eligible again, without waiting on a channel or a timer.
		{"runnable/main", yield + walk + main},
		{"runnable/worker", yield + walk + worker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.program)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				run := func(fault string) string {
					t.Helper()
					trace := filepath.Join(dir, "trace")
					args := []string{"-qq", "-e", "trace=mprotect,madvise", "-o", trace}
					if fault != "" {
						args = append(args, "-e", "inject="+fault)
					}
					out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
					if err != nil || string(out) != "ok\n" {
						t.Fatalf("%v %q: %v %s", flags, fault, err, out)
					}
					log, err := os.ReadFile(trace)
					if err != nil {
						t.Fatal(err)
					}
					return string(log)
				}
				log := run("")
				trimmed, protects, first := 0, 0, 0
				var end uint64
				var opened bool
				var protected string
				for line := range strings.SplitSeq(log, "\n") {
					switch {
					case strings.HasPrefix(line, "mprotect("):
						protects++
						if strings.Contains(line, "PROT_NONE") {
							protected = line
						} else if trimmed == 1 && strings.Contains(line, "PROT_READ|PROT_WRITE") && strings.HasSuffix(line, "= 0") {
							var addr, size uint64
							if _, err := fmt.Sscanf(line, "mprotect(0x%x, %d,", &addr, &size); err != nil {
								t.Fatal(err)
							}
							if addr+size == end {
								opened = true
							}
						}
					case strings.HasPrefix(line, "madvise("):
						var addr, size uint64
						if _, err := fmt.Sscanf(line, "madvise(0x%x, %d, MADV_DONTNEED)", &addr, &size); err != nil || size < 65536 ||
							!strings.HasSuffix(line, "= 0") || !strings.HasPrefix(protected, fmt.Sprintf("mprotect(%#x, %d, PROT_NONE)", addr, size)) ||
							!strings.HasSuffix(protected, "= 0") {
							t.Fatalf("invalid stack discard:\n%s", log)
						}
						if trimmed == 0 {
							first = protects
							end = addr + size
						}
						trimmed++
						protected = ""
					}
				}
				if trimmed != 2 || !opened {
					t.Fatalf("expected two trims separated by growth:\n%s", log)
				}
				// Failure to protect keeps the larger stack. If discard
				// fails, the next descent still has to reopen the pages.
				for _, fault := range []string{
					fmt.Sprintf("mprotect:error=ENOMEM:when=%d", first),
					"madvise:error=EINVAL:when=1",
				} {
					if log := run(fault); !strings.Contains(log, "INJECTED") {
						t.Fatalf("missing %s in trace:\n%s", fault, log)
					}
				}
			}
		})
	}
}

// Repeated shallow yields between deep descents should allow some
// reclamation without faulting the same pages on every iteration.
func TestStackBurst(t *testing.T) {
	requireWorkerTrace(t)
	dir := setup(t)
	src, err := os.ReadFile("testdata/bench/stackburst/main.go")
	if err != nil {
		t.Fatal(err)
	}
	write(t, dir, "main.go", string(src))
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		trace := filepath.Join(dir, "trace")
		run := func(extra ...string) string {
			t.Helper()
			args := []string{"-qq", "-e", "trace=mprotect,madvise", "-o", trace}
			args = append(args, extra...)
			out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
			if err != nil || string(out) != "ok\n" {
				t.Fatalf("%v: %v %q", flags, err, out)
			}
			log, err := os.ReadFile(trace)
			if err != nil {
				t.Fatal(err)
			}
			return string(log)
		}
		// 1024 descents, each followed by two polling intervals.
		// Check a broad bound independent of the exact dispatch phase.
		log := run()
		if n := strings.Count(log, "MADV_DONTNEED"); n < 1 || n > 8 {
			t.Fatalf("%v: discarded stack pages %d times during 1024 descents", flags, n)
		}
		// Fail every protection attempt starting with the first trim.
		// No more writable pages should be needed if all trims fail.
		before, _, _ := strings.Cut(log, "madvise(")
		first := strings.Count(before, "mprotect(")
		log = run("-e", fmt.Sprintf("inject=mprotect:error=ENOMEM:when=%d+", first))
		if n := strings.Count(log, "INJECTED"); n < 1 || n > 8 || strings.Contains(log, "MADV_DONTNEED") {
			t.Fatalf("%v: unexpected stack reclaim attempts after protection failure: %d", flags, n)
		}
	}
}

// A parked descriptor call lends no pointers into discarded frames.
// Reopen the stack twice and require every frame to observe the value
// it borrowed, whether Linux retained or reclaimed the pages.
func TestStackFileRelease(t *testing.T) {
	requireWorkerTrace(t)
	for _, tc := range []struct {
		depth int
		lazy  bool
	}{{512, true}, {3200, false}} {
		t.Run(fmt.Sprint(tc.depth), func(t *testing.T) {
			dir := setup(t)
			src := strings.Replace(recursiveStack, "package main", "package main\nimport \"syscall\"", 1)
			write(t, dir, "main.go", src+fmt.Sprintf(`
func work(c chan int){
 x:=0
 for range 2 {
  if walk(%[1]d,&x)!=%[1]d*(%[1]d+1){c<-0;return}
  var b [1]byte
  n,e:=syscall.Read(0,b[:])
  if n!=0||e!=nil{c<-0;return}
 }
 c<-1
}
func main(){c:=make(chan int);go work(c);if <-c==1{println("ok")}}`, tc.depth))
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				for _, inject := range []bool{false, true} {
					if inject && !tc.lazy {
						continue
					}
					trace := filepath.Join(dir, "trace")
					args := []string{"-qq", "-o", trace, "-e", "trace=mprotect,madvise"}
					if inject {
						args = append(args, "-e", "inject=madvise:error=EINVAL:when=1")
					}
					out, err := testenv.Command(t, "strace", append(args, filepath.Join(dir, "app"))...).CombinedOutput()
					if err != nil || string(out) != "ok\n" {
						t.Fatalf("%v: %v %s", flags, err, out)
					}
					data, err := os.ReadFile(trace)
					if err != nil {
						t.Fatal(err)
					}
					log := string(data)
					var protected string
					var lazy, dropped int
					for line := range strings.SplitSeq(log, "\n") {
						if strings.HasPrefix(line, "mprotect(") && strings.Contains(line, "PROT_NONE") && strings.HasSuffix(line, "= 0") {
							protected, _, _ = strings.Cut(strings.TrimPrefix(line, "mprotect("), ", PROT_NONE")
						}
						if !strings.HasPrefix(line, "madvise(") {
							continue
						}
						if protected == "" || !strings.HasPrefix(line, "madvise("+protected+", ") {
							t.Fatalf("unguarded release:\n%s", log)
						}
						if strings.Contains(line, "MADV_FREE") {
							lazy++
							if strings.HasSuffix(line, "= 0") {
								protected = ""
							}
						} else if strings.Contains(line, "MADV_DONTNEED") && strings.HasSuffix(line, "= 0") {
							dropped++
							protected = ""
						}
					}
					if protected != "" || tc.lazy && (lazy != 2 || inject && dropped == 0) || !tc.lazy && (lazy != 0 || dropped != 2) {
						t.Fatalf("unexpected page releases for %v:\n%s", flags, log)
					}
				}
			}
		})
	}
}
