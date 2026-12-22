// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
)

// Observe the actual bitmap updates. Even main must take the atomic path
// in an executable with workers, before and after they run.
func TestOwnershipPoolMode(t *testing.T) {
	const branch = "if ownershipSerial {"
	const cas = "return atomic.Cas64((*uint64)(b), old, next)"
	overlay := runtimeSourceOverlay(t, "ownership_linux_amd64.go",
		[2]string{branch, branch + `ownershipWrite("s")`},
		[2]string{cas, `ownershipWrite("a");` + cas})
	const header = `package main
//go:noinline
func cell(n int)*int{return new(n)}
//go:noinline
func step(n int) int { p:=cell(n);return *p+1 }
`
	for _, tc := range []struct{ name, entry, body, want string }{
		{"direct", "", "func main(){if step(41)==42{println(\"ok\")}}", "ssok\n"},
		{"stack", "_stack", `//go:noinline
func fill(a *[8192]byte) int {a[8191]=41;return step(int(a[8191]))}
func main(){var a [8192]byte;if fill(&a)==42{println("ok")}}`, "ssok\n"},
		{"workers", "_handoff", `func worker(c chan int){v:=step(39);c<-v}
func main(){a:=step(0);c:=make(chan int);go worker(c);b:=<-c
 if step(a+b)==42 {println("ok")}}`, "aaaaaaok\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", header+tc.body)
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, append([]string{"-ownership", overlay}, flags...)...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				checkCPUEntry(t, app, tc.entry, "v1")
				if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != tc.want {
					t.Fatalf("%v: %v %q, want %q", flags, err, out, tc.want)
				}
			}
		})
	}
}

func TestOwnershipPrivatePoolMode(t *testing.T) {
	const spawn = "ownershipHandoff.requested++"
	const launch = "CALL runtime·ownershipSchedule<ABIInternal>(SB)"
	for _, tc := range []struct{ name, file, old, change, want string }{
		{"startup", "ownership_handoff_linux_amd64.s", launch, "MOVB $1, runtime·ownershipSerial(SB)\n\t" + launch, "references private allocation mode"},
		{"worker", "ownership_handoff_linux_amd64.go", spawn, "ownershipSerial=true;" + spawn, "references private allocation mode"},
		{"bitmap", "ownership_handoff_linux_amd64.go", spawn, "ownershipUsed[0]=1;" + spawn, "private pool storage"},
		{"transfer", "ownership_handoff_linux_amd64.go", spawn, "ownershipTransferStorage(nil, 1, nil);" + spawn, "private allocator operation"},
		{"resize", "ownership_handoff_linux_amd64.go", spawn, "ownershipResize(nil, 1, 2);" + spawn, "private allocator operation"},
		{"pages", "ownership_handoff_linux_amd64.go", spawn, "ownershipPagesUsed=1;" + spawn, "private pool storage"},
		{"span", "ownership_handoff_linux_amd64.go", spawn, "ownershipSpanUsed[0]=1;" + spawn, "private pool storage"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func worker(c chan int){c<-42}
func main(){c:=make(chan int);go worker(c);if <-c==42{println("ok")}}`)
			overlay := runtimeSourceOverlay(t, tc.file, [2]string{tc.old, tc.change})
			for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
				out, err := build(t, dir, append([]string{"-ownership", overlay}, flags...)...)
				if err == nil || !strings.Contains(out, tc.want) {
					t.Fatalf("%v: want %q, got %v %s", flags, tc.want, err, out)
				}
			}
		})
	}
}
