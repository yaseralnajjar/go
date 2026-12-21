// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestLogicalUnwindCleanup(t *testing.T) {
	const prefix = `package main
import "example.org/check/leaf"
func next(x int)bool{if x==0{panic(x)};return x>0}
func run(x,y,i int)bool{
	a:=leaf.New()
	b:=leaf.NewPage()
	a[0]=1
	b[0]=2
	`
	// On a completed assignment the last read of a precedes the
	// return. A fault in that assignment still unwinds b before a.
	for _, tc := range []struct {
		name, body, args string
		want             bool
		drops            string
	}{
		{"left", "return next(x)&&next(y)&&a[i]==1&&b[0]==2", "0,2,0", false, "-2 -1"},
		{"right", "return next(x)&&next(y)&&a[i]==1&&b[0]==2", "1,0,0", false, "-2 -1"},
		{"return", "return next(x)&&next(y)&&a[i]==1&&b[0]==2", "1,2,0", true, "-2 -1"},
		{"skip", "return !next(x)||next(y)&&a[i]==1&&b[0]==2", "-1,0,7", true, "-2 -1"},
		{"bounds", "if next(x)&&a[i]==1&&next(y){return b[0]==2};return false", "1,0,7", false, "-2 -1"},
		{"index only", "if x!=0&&a[i]==1{return next(y)&&b[0]==2};return false", "1,0,7", false, "-2 -1"},
		{"assign", "ok:=!(next(x)&&(!next(y)||a[i]!=1));return ok&&b[0]==2", "1,0,0", false, "-2 -1"},
		{"success", "ok:=!(next(x)&&(!next(y)||a[i]!=1));return ok&&b[0]==2", "1,2,0", true, "-1 -2"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/factory.go", mixedLeaf)
			success, failure := "missed", "pass"
			if tc.want {
				success, failure = failure, success
			}
			write(t, dir, "main.go", prefix+tc.body+`
}
func main(){
	defer func(){if recover()!=nil{println("`+failure+`")}}()
	ok:=run(`+tc.args+`)
	if ok{println("`+success+`")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 2 "+tc.drops+" write", 16402, 12289)
			}
		})
	}
}

func TestLogicalUnwindLoopRelease(t *testing.T) {
	for _, tc := range []struct {
		name, args, trace string
		sizes             []int
	}{
		{"first", "0,2", "1 -1 write", []int{16402}},
		{"second", "1,2", "1 2 -2 -1 write", []int{16402, 12289}},
		{"after continue", "2,3", "1 2 -2 3 -3 -1 write", []int{16402, 12289, 12289}},
		{"skip", "2,2", "1 2 -2 3 -3 -1 write", []int{16402, 12289, 12289}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/factory.go", mixedLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next(i,stop int)bool{if i==stop{panic(1)};return true}
func run(stop,limit int)int{
	a:=leaf.New()
	for i:=0;i<limit && next(i,stop);i++ {
		b:=leaf.NewPage()
		b[0]=1
		a[0]+=leaf.Word(b[0])
		if i==1{continue}
	}
	return int(a[0])
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	v:=run(`+tc.args+`)
	if v==2{println("pass")}
}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.trace, tc.sizes...)
			}
		})
	}
}
