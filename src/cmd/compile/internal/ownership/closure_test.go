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

func TestStoredLocalFunction(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func example(n int)int {
	f:=func(x int)int{return x*3+1}
	if n<0{return f(2)}
	return f(n)+f(f(n+2))
}
func main(){if example(3)==59 && example(-1)==7{println("ok")}}
`)
	compareOutputs(t, dir, "ok\n")
	out, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main.example$", filepath.Join(dir, "app")).CombinedOutput()
	if err != nil {
		t.Fatal(err)
	}
	if count := strings.Count(string(out), "CALL main.example.func1(SB)"); count != 4 {
		t.Fatalf("direct calls = %d\n%s", count, out)
	}
}

func TestStoredLocalFunctionRejections(t *testing.T) {
	for _, tc := range []struct{ name, src string }{
		{"reassigned", "func main(){f:=func()int{return 1};f=func()int{return 2};_=f()}"},
		{"copied", "func main(){f:=func()int{return 1};q:=f;_=q()}"},
		{"address", "func main(){f:=func()int{return 1};p:=&f;_=(*p)()}"},
		{"nil_compare", "func main(){f:=func()int{return 1};_=f!=nil}"},
		{"returned", "func g()func()int{f:=func()int{return 1};return f};func main(){_=g()()}"},
		{"captured", "func main(){f:=func()int{return 1};_=func()int{return f()}()}"},
		{"defer", "func main(){f:=func(){};defer f()}"},
		{"go", "func main(){f:=func(){};go f()}"},
		{"nil_binding", "func main(){var f func()int;f=func()int{return 1};_=f()}"},
		{"if_init", "func main(){if f:=func()int{return 1};f()>0{_=f()}}"},
		{"generic_host", "func g[T ~int](x T)int{f:=func()int{return 1};return f()};func main(){_=g(1)}"},
		{"pointer_capture", "func main(){p:=new(int);f:=func()int{return *p};_=f()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+tc.src)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			out, err := build(t, dir, "-ownership")
			if err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("checked: %v %s", err, out)
			}
		})
	}
}
