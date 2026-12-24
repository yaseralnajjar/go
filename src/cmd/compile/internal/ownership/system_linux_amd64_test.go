// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"bytes"
	"fmt"
	"internal/testenv"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// Compare the child's own observations with the parent's process handle.
// Calling both public wrappers in the same child would miss a shared ABI error.
func TestSystemIdentity(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("os";"syscall")
func main(){
 println(os.Getpid(),os.Getppid(),os.Getuid(),os.Geteuid(),os.Getgid(),os.Getegid())
 println(syscall.Getpgrp(),syscall.Gettid()>0)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		var buf bytes.Buffer
		cmd := testenv.Command(t, filepath.Join(dir, "app"))
		cmd.Stdout, cmd.Stderr = &buf, &buf
		if err := cmd.Run(); err != nil {
			t.Fatalf("%v: %v %s", flags, err, &buf)
		}
		want := fmt.Sprintf("%d %d %d %d %d %d\n%d true\n", cmd.Process.Pid, os.Getpid(), os.Getuid(), os.Geteuid(), os.Getgid(), os.Getegid(), syscall.Getpgrp())
		if buf.String() != want {
			t.Fatalf("%v: got %q, want %q", flags, buf.String(), want)
		}
	}
}

func TestSystemFileLimit(t *testing.T) {
	testenv.MustHaveExecPath(t, "prlimit")
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var current syscall.Rlimit
 if syscall.Getrlimit(syscall.RLIMIT_NOFILE,&current)!=nil {println("limit")}
 println(current.Cur,current.Max)
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		for _, tc := range []struct{ limits, want string }{
			{"64:128", "127 128\n"},
			{"127:128", "127 128\n"},
			{"128:128", "128 128\n"},
		} {
			out, err := testenv.Command(t, "prlimit", "--nofile="+tc.limits, "--", filepath.Join(dir, "app")).CombinedOutput()
			if err != nil || string(out) != tc.want {
				t.Fatalf("%v, limits %s: got %q, %v, want %q", flags, tc.limits, out, err, tc.want)
			}
		}
	}
}

func TestSystemRecords(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var u syscall.Utsname
 var s syscall.Sysinfo_t
 var r syscall.Rusage
 var l syscall.Rlimit
 if syscall.Uname(&u)!=nil || u.Sysname[0]!='L' || u.Machine[0]!='x' { println("uname") }
 if syscall.Sysinfo(&s)!=nil || s.Totalram==0 || s.Unit==0 { println("sysinfo") }
 r.Maxrss=-1
 if syscall.Getrusage(syscall.RUSAGE_SELF,&r)!=nil || r.Maxrss<0 || r.Utime.Usec<0 { println("usage") }
 if syscall.Getrlimit(syscall.RLIMIT_NOFILE,&l)!=nil || l.Cur==0 || l.Cur>l.Max { println("limit") }
 prio,err:=syscall.Getpriority(syscall.PRIO_PROCESS,0)
 println(prio>=1 && prio<=40,err==nil)
 pg,err:=syscall.Getpgid(syscall.Getpid())
 println(pg==syscall.Getpgrp(),err==nil)
}`)
	checkProfiles(t, dir, "true true\ntrue true\n")
}

func TestSystemErrors(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "syscall"
func main(){
 println(syscall.Uname(nil)==syscall.EFAULT,syscall.Sysinfo(nil)==syscall.EFAULT)
 println(syscall.Getrusage(syscall.RUSAGE_SELF,nil)==syscall.EFAULT)
 var r syscall.Rlimit
 println(syscall.Getrlimit(-1,&r)==syscall.EINVAL)
 n,e:=syscall.Getpgid(-1)
 println(n,e==syscall.ESRCH)
 n,e=syscall.Getpriority(99,0)
 println(n,e==syscall.EINVAL)
}`)
	checkProfiles(t, dir, "true true\ntrue\ntrue\n-1 true\n-1 true\n")
}

func TestSystemWorkers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("os";"syscall";"sync")
func main(){
 pid:=os.Getpid()
 var wg sync.WaitGroup
 for range 12 {
  wg.Go(func(){
   for range 256 {
    var r syscall.Rusage
    err:=syscall.Getrusage(syscall.RUSAGE_SELF,&r)
    if err!=nil || r.Maxrss<0 || syscall.Getpid()!=pid || syscall.Gettid()<=0 {println("bad")}
   }
  })
 }
 wg.Wait()
 println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestSystemContract(t *testing.T) {
	const (
		layout = "ztypes_linux_amd64.go"
		source = "ownership_linux_amd64.go"
		asm    = "ownership_system_linux_amd64.s"
	)
	for _, tc := range []struct{ name, pkg, file, from, to, want string }{
		{"result", "syscall", source, "func Getpid() int", "func Getpid() uint", "invalid file buffer or result type for syscall.Getpid"},
		{"argument", "syscall", source, "func Gettid() int", "func Gettid(extra int) int", "invalid file buffer or result type for syscall.Gettid"},
		{"limit", "syscall", layout, "Cur uint64\n\tMax uint64", "Max uint64\n\tCur uint64", "invalid file buffer or result type for syscall.Getrlimit"},
		{"usage", "syscall", layout, "Maxrss   int64", "Maxrss   uint64", "invalid file buffer or result type for syscall.Getrusage"},
		{"info", "syscall", layout, "Loads     [3]uint64", "Loads     [3]int64", "invalid file buffer or result type for syscall.Sysinfo"},
		{"name", "syscall", layout, "Nodename   [65]int8", "Nodename   [65]uint8", "invalid file buffer or result type for syscall.Uname"},
		{"query", "runtime", asm, "$39, AX // getpid", "$110, AX // getppid", "runtime.ownershipSysGetpid"},
		{"limit destination", "runtime", asm, "MOVQ BX, R10", "MOVQ AX, R10", "runtime.ownershipSysGetrlimit"},
		{"limit source", "runtime", asm, "MOVQ BX, DX", "MOVQ AX, DX", "runtime.ownershipSysSetrlimit"},
		{"completion", "runtime", "ownership_system_linux_amd64.go", "n := ownershipSysSysinfo(info)\n\townershipEndFile()", "n := ownershipSysSysinfo(info)", "unexpected file operation runtime.ownershipFileResult"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import "syscall"
func main(){
 var r syscall.Rlimit
 var u syscall.Utsname
 var s syscall.Sysinfo_t
 var usage syscall.Rusage
 println(syscall.Getpid(),syscall.Gettid())
 syscall.Getrlimit(0,&r)
 syscall.Getrusage(0,&usage)
 syscall.Sysinfo(&s)
 syscall.Uname(&u)
}`)
			overlay := packageSourceOverlay(t, tc.pkg, tc.file, [2]string{tc.from, tc.to})
			if out, err := build(t, dir, "-ownership", overlay); err == nil || !strings.Contains(out, "ownership:") || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}
