// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// Export Count in the main package. A private helper or an imported
// template can get a poll instead of requiring a finite trip count.
func TestRankedWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "slices"
func Work(n int)int {
 var loads []int
 for i:=range n {loads=append(loads,(37*i+13)%101)}
 slices.Sort(loads)
 if !slices.IsSorted(loads){return -1}
 sum:=0
 for i,v:=range loads{sum+=i*v}
 return sum
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func Count(a,b int)int {
 n:=0
 for {
  if a>0 {a--;n++;continue}
  if b<=0 {break}
  b--;n++
 }
 return n
}
func worker(c chan int) {c<-leaf.Work(Count(57,44))}
func main(){
 c:=make(chan int)
 go worker(c)
 println(<-c)
}`)
	checkProfiles(t, dir, "338350\n")
}

func TestRankedWorkerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"empty branch", "if a>0 {a--; continue}; if b<0 {b--}"},
		{"reset", "if a>0 {a--} else {a=b}"},
		{"swap", "if a>0 {a,b=b,a} else {b--}"},
		{"wrap", "a++; if b<=0 {return a}"},
		{"continue", "if a>1 {continue}; if a>0 {a--} else {b--}"},
		{"nested", "for b>0 {b--}; b=1"},
		{"alias", "if a>0 {a--;inc(&a)} else {b--}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func inc(p *int){*p++}
func Count(a,b int)int{
 for a>0 || b>0 {`+tc.body+`}
 return a
}
func worker(c chan int){c<-Count(3,7)}
func main(){c:=make(chan int);go worker(c);println(<-c)}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err == nil || !strings.Contains(out, "potentially unbounded function") {
					t.Fatalf("%v: missing progress rejection: %v %s", flags, err, out)
				}
			}
		})
	}
}
