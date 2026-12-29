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

func TestInlinePredicates(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "sort"

//go:noinline
func keep(i int)bool{return i>=3}

func find(s []int,v int)int{
 return sort.Search(len(s),func(i int)bool{return s[i]>=v})
}

func count(s []int,v int)int{
 n:=0
 sort.Search(len(s),func(i int)bool{n++;return s[i]>=v})
 return n
}

func main(){
 a:=[]int{2,4,6,8,10}
 if find(a,5)==2&&find(a,12)==5&&find(a[:0],7)==0&&
    count(a,5)==2&&sort.Search(5,keep)==3{
   println("ok")
 }
}`)
	for _, flags := range [][]string{nil, {"-ownership"}, {"-ownership", "-gcflags=all=-l"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		if out, err := testenv.Command(t, app).CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
		if len(flags) == 0 {
			continue
		}
		dump, err := testenv.Command(t, testenv.GoToolPath(t), "tool", "objdump", "-s", "^main[.][.]ownershipTemplate", app).CombinedOutput()
		if err != nil || len(dump) == 0 {
			t.Fatalf("objdump: %v %s", err, dump)
		}
		for _, target := range []string{"main.find.func1(SB)", "main.count.func1(SB)", "main.keep(SB)"} {
			want := len(flags) > 1 || target != "main.find.func1(SB)"
			if strings.Contains(string(dump), target) != want {
				t.Fatalf("call %s with %v, want present=%v\n%s", target, flags, want, dump)
			}
		}
	}
}
