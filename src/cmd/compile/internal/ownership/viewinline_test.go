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

func TestInlineStringViews(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+genericStringViews)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type label string
func short(s string) string {return s[:0]}
//go:noinline
func retain(s string)string{if len(s)>0{return s[1:]};return s}
func step(p *int)int{*p++;return *p}
func main(){
 p:=new(int)
 a:="ab"
 s:=a+a
 name:=label(s)
 v:=leaf.Skip(name,step(p))
 h,t,ok:=leaf.Split(v)
 head:=short(s)
 tail:=retain(s)
 if *p==1 && head=="" && tail=="bab" && ok && h=="b" && t=="ab" {println("ok")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
		if flags == nil {
			continue
		}
		dump, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main[.]main$", app).CombinedOutput()
		if err != nil || !strings.Contains(string(dump), "main.retain(SB)") {
			t.Fatalf("calls %v: %v\n%s", flags, err, dump)
		}
		for _, target := range []string{"main.short(SB)", "leaf.Skip[", "leaf.Split["} {
			if strings.Contains(string(dump), target) != (len(flags) > 1) {
				t.Fatalf("calls %v: unexpected call presence for %s\n%s", flags, target, dump)
			}
		}
	}
}
