// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestRangeLiteral(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type A [4]int
type S []int
func next(p *int)int{ *p++;return *p }
func main(){
	n,sum:=0,0
	for _,v:=range (A{3:next(&n),0:next(&n)}){sum=sum*10+v}
	if n!=2||sum!=2001{return}
	for _,v:=range (S{next(&n),next(&n)}){sum=sum*10+v;break}
	if n!=4||sum!=20013{return}
	for i:=range []int{next(&n),next(&n)}{sum+=i}
	for range []int{} {return}
	if n==6 && sum==20014{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRangeLiteralReject(t *testing.T) {
	for _, tc := range []struct{ name, code, want string }{
		{"sparse slice", "for range []int{10:1}{}", "positional scalar"},
		{"array move", "p:=new(int);q:=p;for _,v:=range [1]int{*p}{_=v};_=q", "ownership:"},
		{"slice move", "p:=new(int);q:=p;for _,v:=range []int{*p}{_=v};_=q", "ownership:"},
		{"pointer", "p:=new(int);for _,v:=range [1]*int{p}{_=v}", "ownership:"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\nfunc main(){"+tc.code+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, tc.want) || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want %q: %v %s", tc.want, err, out)
			}
		})
	}
}
