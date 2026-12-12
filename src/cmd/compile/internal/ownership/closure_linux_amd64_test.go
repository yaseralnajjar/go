// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"testing"
)

func TestStoredClosureWorkerLifetime(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func cell()*int{return new(int)}
func worker(c chan int){
	p:=cell();*p=10
	total:=3
	apply:=func(k int)int{
		m:=make(map[int]int);for i:=range 128{m[i]=k+i}
		total+=m[127];return total
	}
	v:=apply(2);c<-v
	k:=<-c;total++;v=apply(k);c<-v+*p
	<-c;_=apply(9);println("unexpected resume")
}
func main(){c:=make(chan int);go worker(c);a:=<-c;c<-4;b:=<-c;if a==132 && b==274{println("pass")}}
`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		checkWorkerPools(t, filepath.Join(dir, "app"), 1, 0)
	}
}
