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

func TestInlineClosureCalls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func counter(s string, p *int, step int)func(int)int{
 return func(i int)int{
  step++
  *p+=len(s)+i
  return *p+step
 }
}
func run(skip bool)int{
 p:=new(int)
 next:=counter("go",p,0)
 if !skip&&next(1)!=4{return -1}
 n:=next(2)*100+next(3)
 if skip||next(4)==22{return n}
 return -1
}
func side(p *int)int{*p++;return *p}
func effect(n int)func(int)int{return func(i int)int{n+=i;return n}}
func keep(p *int)int{
 f:=effect(2)
 return f(side(p))
}
func main(){
 p:=new(int)
 if run(true)==511&&run(false)==915&&keep(p)==3&&*p==1{println("ok")}
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("%v: %v %q", flags, err, out)
		}
		if flags == nil {
			continue
		}
		dump, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main[.](run|keep)$", app).CombinedOutput()
		if err != nil || !strings.Contains(string(dump), "main.effect.func1(SB)") || strings.Contains(string(dump), "main.counter.func1(SB)") != (len(flags) > 1) {
			t.Fatalf("calls %v: %v\n%s", flags, err, dump)
		}
	}
}

func TestInlineClosureOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func counter(n int8)func(int8)int8{
 return func(x int8)int8{n+=x;return n}
}
func run(x int8)int8{
 f:=counter(126)
 g:=counter(-2)
 f(1)
 if x>0&&f(x)>0{return -1}
 a:=f(1)
 b:=g(1)
 return (f(0)-a)*2+b+g(1)+a
}
func main(){if run(1)==-128&&run(0)==127{println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}
