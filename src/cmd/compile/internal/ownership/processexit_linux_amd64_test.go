// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"context"
	"internal/testenv"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestProcessExit(t *testing.T) {
	const imports = `package main
import ("os";"syscall")
func late(){println("unexpected defer")}
func finish(code int){
 defer late()
 if code<0 {syscall.Exit(code)}
 os.Exit(code)
 println("unexpected return")
}
`
	for _, tc := range []struct{ name, body string }{
		{"main", `func main(){
 defer late()
 println("finish")
 finish(len(os.Args)-2)
}`},
		{"worker", `func launch(done chan int){
 println("finish")
 finish(len(os.Args)-2)
 done<-1
}
func main(){
 defer late()
 done:=make(chan int)
 go launch(done)
 println(<-done)
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", imports+tc.body)
			for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				for _, code := range []int{-1, 0, 1, 37, 256, 300} {
					ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
					cmd := testenv.CommandContext(t, ctx, filepath.Join(dir, "app"), make([]string, code+1)...)
					out, err := cmd.CombinedOutput()
					cancel()
					if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != code&255 || string(out) != "finish\n" {
						t.Fatalf("%v: code %d: %v %q", flags, code, err, out)
					}
				}
			}
		})
	}
}

func TestProcessExitTestDriver(t *testing.T) {
	dir := setup(t)
	write(t, dir, "app_test.go", `package example
import ("os";"testing")
func TestFirst(t *testing.T){os.Exit(0)}
func TestSecond(t *testing.T){t.Fail()}`)
	cmd := testenv.Command(t, testenv.GoToolPath(t), "test", "-buildvcs=false", "-ownership", "-c", "-o", "app.test")
	cmd.Dir = dir
	cmd.Env = append(cmd.Environ(), "CGO_ENABLED=0", "GOWORK=off", "GOFLAGS=")
	if out, err := cmd.CombinedOutput(); err == nil || !strings.Contains(string(out), "process exit bypasses the checked test driver") {
		t.Fatalf("want test driver rejection: %v %s", err, out)
	}
}

func TestProcessExitContract(t *testing.T) {
	for _, tc := range []struct{ name, pkg, file, old, replacement, want string }{
		{"status width", "syscall", "ownership_linux_amd64.go", "func Exit(code int)", "func Exit(code int32)", "invalid process exit declaration"},
		{"missing exit", "runtime", "runtime.go", "func syscall_Exit(code int) {\n\texit(int32(code))", "func syscall_Exit(code int) {", "missing file operation runtime.exit"},
		{"thread only", "runtime", "sys_linux_amd64.s", "MOVL\t$SYS_exit_group, AX", "MOVL\t$SYS_exit, AX", "unsupported function runtime.exit"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){syscall.Exit(7)}`)
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.old, tc.replacement})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}
