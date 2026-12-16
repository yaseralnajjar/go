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
	const walk = `package main
import "time"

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
		time.Sleep(1)
	}
`
	for _, tc := range []struct{ name, program string }{
		{"main", `
func signal(c chan<-int) {c<-1}
func main(){c:=make(chan int);go signal(c);` + twice + `if <-c==1&&*p==42{println("ok")}}`},
		{"worker", `
func compute(c chan<-int){` + twice + `c<-*p}
func main(){c:=make(chan int);go compute(c);if <-c==42{println("ok")}}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", walk+tc.program)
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
