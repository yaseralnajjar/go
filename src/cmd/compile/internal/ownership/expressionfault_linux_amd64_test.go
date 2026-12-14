// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestExpressionFaultRelease(t *testing.T) {
	const src = `package main
//go:noinline
func page(i int)*[2048]int{p:=new([2048]int);p[0]=i;return p}
func run(i,j,d int,skip bool){
 a:=page(1)
 b:=page(2)
 s:="AB"
 defer func(){if recover()!=nil{println("pass")}}()
 if skip || s[i]==65 && (int(s[j])+1)/d>0 {
  if a[0]+b[0]==3{println("pass")}
 }
}
`
	for _, tc := range []struct{ name, args string }{
		{"skip", "9,9,0,true"},
		{"first", "-1,9,0,false"},
		{"second", "0,2,0,false"},
		{"third", "0,1,0,false"},
		{"success", "0,1,1,false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", src+"func main(){run("+tc.args+")}")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 write -2 -1")
			}
		})
	}
}
