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

// The concrete receiver must be copied even if its source changes after
// the conversion. Each execution of the declaration makes a fresh copy.
func TestLocalScalarInterface(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
type N int8
type Marker interface { Value(int)int; Yes()bool }
func(n N) Value(arg int) int { n++;return int(n)+arg }
func(n N) Yes()bool{return n>0}
func Read(k int8)int{n:=N(k);var x Marker=n;n=25;v:=x.Value(4);x=n;return v+x.Value(1)}
`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next(p *int)int{*p++;return *p}
func score(n int)int{
	var s int
	for i:=range n{
		x:=leaf.Marker(leaf.N(i));a:=x.Value(next(&s));if a!=2*i+2{return -1}
		if x.Yes()!=(i>0){return -2}
		{var x leaf.Marker=leaf.N(127);if x.Value(0)!=-128{return -3}}
	}
	return s
}
func main(){if leaf.Read(3)==35 && score(30)==30{println("ok")}}
`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-l"}, {"-gcflags=all=-N -l"}} {
		for _, mode := range [][]string{nil, {"-ownership"}} {
			if out, err := build(t, dir, append(mode, flags...)...); err != nil {
				t.Fatalf("build %v %v: %v %s", mode, flags, err, out)
			}
			if out, err := testenv.Command(t, filepath.Join(dir, "app")).CombinedOutput(); err != nil || string(out) != "ok\n" {
				t.Fatalf("run %v %v: %v %q", mode, flags, err, out)
			}
		}
	}
}

func TestLocalScalarInterfaceRejections(t *testing.T) {
	const decl = "package main\ntype N int;type I interface{M()int};func(n N) M()int{return int(n)}\n"
	for _, tc := range []struct{ name, code string }{
		{"zero", "func main(){var x I;x=N(1);_=x.M()}"},
		{"nil", "func main(){var x I=N(1);x=nil;_=x.M()}"},
		{"copy", "func main(){var x I=N(1);y:=x;_=y.M()}"},
		{"addr", "func main(){var x I=N(1);p:=&x;_=(*p).M()}"},
		{"capture", "func main(){var x I=N(1);_=func()int{return x.M()}()}"},
		{"method_value", "func main(){var x I=N(1);f:=x.M;_=f()}"},
		{"defer", "func main(){var x I=N(1);defer x.M()}"},
		{"go", "func main(){var x I=N(1);go x.M()}"},
		{"assert", "func main(){var x I=N(1);_=x.(N)}"},
		{"compare", "func main(){var x I=N(1);_=x==nil}"},
		{"result", "func f()I{var x I=N(1);return x};func main(){_=f().M()}"},
		{"argument", "func f(x I)int{return x.M()};func main(){var x I=N(1);_=f(x)}"},
		{"multi_assign", "func main(){var x I=N(1);n:=2;x,n=N(3),n;_=x.M()}"},
		{"pointer_payload", "func main(){n:=N(2);var x I=&n;_=x.M()}"},
		{"moved_payload", "func main(){p:=new(N);q:=p;var x I=*p;_=x.M();_=*q}"},
		{"generic_host", "func f[T ~int](k T)int{var x I=N(k);return x.M()};func main(){_=f(1)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", decl+tc.code)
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
