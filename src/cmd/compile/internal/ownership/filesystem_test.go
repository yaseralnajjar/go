// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io/fs"
	"strings"
	"testing"
)

func TestFileSystemPaths(t *testing.T) {
	dir := setup(t)
	var src strings.Builder
	src.WriteString("package main\nimport \"io/fs\"\nfunc main(){\n")
	for _, name := range []string{"", ".", "..", "...", "../", ".../x", "/x", "x/", "x//y", "x/./y", "x/../z", "x/..", "x/...", "a/..x", "a/.b/c", "a/b./.", "p\\q", ":", "𐀀/.π", "a/世/界", "a/\x00/z", "a/\xff", "\xc0\x80", "\xef\xbf\xbd", "\xed\xa0\x80"} {
		fmt.Fprintf(&src, "if fs.ValidPath(%q)!=%t{return}\n", name, fs.ValidPath(name))
	}
	src.WriteString("println(\"ok\")\n}\n")
	write(t, dir, "main.go", src.String())
	checkProfiles(t, dir, "ok\n")
}

// Exercise every defined mode flag combination and every permission
// value. Repeated conversions must keep the returned string alive only
// until its final use.
func TestFileModeStrings(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "io/fs"
func main(){
 var h uint64
 for i:=range 8192{
  m:=fs.FileMode(i<<19|i&511)
  if m.IsDir()!=(i>=4096)||m.IsRegular()!=(m.Type()==0)||int(m.Perm())!=i&511{return}
  s:=m.String()
  for _,c:=range s{h=h*131+uint64(c)}
 }
 println(h)
}`)
	var h uint64
	for i := range 8192 {
		for _, c := range fs.FileMode(i<<19 | i&511).String() {
			h = h*131 + uint64(c)
		}
	}
	checkProfiles(t, dir, fmt.Sprintln(h))
}

func TestFileSystemErrorMatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "proxy/proxy.go", `package proxy
import "io/fs"
var Denied=fs.ErrPermission
func Target(i int)error{
 if i==0{return fs.ErrPermission}
 if i==1{return fs.ErrExist}
 return fs.ErrNotExist
}`)
	write(t, dir, "main.go", `package main
import("io/fs";"os";"syscall";"errors";"example.org/check/proxy")
var missing=os.ErrNotExist
var same=errors.New("permission denied")
func main(){
 if os.ErrNotExist!=fs.ErrNotExist||os.ErrExist!=fs.ErrExist||os.ErrClosed!=fs.ErrClosed||
    os.ErrInvalid!=fs.ErrInvalid||os.ErrPermission!=fs.ErrPermission{return}
 if proxy.Denied!=fs.ErrPermission||errors.Is(syscall.EPERM,same){return}
 if !errors.Is(syscall.EACCES,proxy.Denied)||!errors.Is(syscall.EPERM,fs.ErrPermission){return}
 if !errors.Is(syscall.ENOTEMPTY,fs.ErrExist)||!errors.Is(syscall.EEXIST,fs.ErrExist){return}
 if !errors.Is(syscall.ENOENT,missing)||errors.Is(missing,syscall.ENOENT){return}
 if syscall.ENOENT==missing||fs.ErrPermission==syscall.EPERM{return}
 if errors.Is(syscall.EINVAL,fs.ErrInvalid)||errors.Is(syscall.EBADF,fs.ErrClosed){return}
 for i:=range 3{
  e:=proxy.Target(i)
  if errors.Is(syscall.EACCES,e)!=(i==0)||errors.Is(syscall.EEXIST,e)!=(i==1)||errors.Is(syscall.ENOENT,e)!=(i==2){return}
  if errors.Is(e,syscall.EACCES)||errors.Is(e,syscall.EEXIST)||errors.Is(e,syscall.ENOENT){return}
 }
 println(proxy.Denied.Error())
}`)
	checkProfiles(t, dir, "permission denied\n")
}
