// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestWorkerScanWords(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import "bufio"
func work(out chan<- int){
 p:=make([]byte,10);copy(p,"\u3000π\u00a0abc")
 n,v,e:=bufio.ScanWords(p,true)
 if e!=nil||string(v)!="π"{out<-0;return}
 out<-n
}
func main(){c:=make(chan int);go work(c);println(<-c)}`)
	checkProfiles(t, dir, "7\n")
}

const cursorWorker = `package main
import "example.org/check/leaf"
func worker(out chan<- int){
 p:=make([]byte,4)
 n,e:=leaf.Consume(p)
 if e!=nil{out<-0;return}
 out<-n
}
func main(){out:=make(chan int);go worker(out);println(<-out)}
`

func TestCursorProgress(t *testing.T) {
	for _, tc := range []struct {
		name, decode, step string
		ok                 bool
	}{
		{"entire", "return len(p)", "w=decode(p[i:])", true},
		{"guard", "if len(p)==0{return 0};return 1", "w=decode(p[i:])", true},
		{"snapshot", "n:=len(p);if n<1{return 0};b:=p[0];if b==0{return 1};return n", "w=decode(p[i:])", true},
		{"join", "return len(p)", "if i==0{w=decode(p[i:])}else{k:=decode(p[i:]);w=k}", true},
		{"zero", "return 0", "w=decode(p[i:])", false},
		{"short", "if len(p)<2{return 0};return 2", "w=decode(p[i:])", false},
		{"conditional", "if len(p)==0{return 0};if p[0]==0{return 0};return 1", "w=decode(p[i:])", false},
		{"wrong arm", "if len(p)!=0{return 0};return len(p)", "w=decode(p[i:])", false},
		{"bypass", "return len(p)", "if i==0{w=0;continue};w=decode(p[i:])", false},
		{"replace", "return len(p)", "w=decode(p[i:]);if i==0{w=0}", false},
		{"skipped", "return len(p)", "w=0;if i!=0{w=decode(p[i:])}", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func decode(p []byte)int{`+tc.decode+`}
func Consume(p []byte)(int,error){
 i:=0
 for w:=0;i<len(p);i+=w{`+tc.step+`}
 return i,nil
}`)
			write(t, dir, "main.go", cursorWorker)
			if tc.ok {
				checkProfiles(t, dir, "4\n")
			} else {
				rejectProfilesWith(t, dir, "potentially unbounded function")
			}
		})
	}
}

// A call that may return zero on an empty suffix is still a strict
// advance on the first step. Subsequent steps may already be at EOF.
// Each must use the current cursor, including on a continue edge.
func TestCursorBodyProgress(t *testing.T) {
	const (
		unbounded = "potentially unbounded function"
		bounds    = "runtime.panicBounds"
	)
	for _, tc := range []struct {
		name, body, reject string
	}{
		{"body", "w:=width(p[i:]);i+=w", ""},
		{"assignment", "w:=width(p[i:]);i=i+w", ""},
		{"continue", "if i==0{w:=width(p[i:]);i+=w;continue};w:=width(p[i:]);i+=w", ""},
		{"break", "if i==1{break};w:=width(p[i:]);i+=w", ""},
		{"twice", "w:=width(p[i:]);i+=w;v:=width(p[i:]);i+=v", ""},
		{"bypass", "w:=width(p[i:]);if i==1{continue};i+=w", unbounded},
		{"nested continue", "w:=width(p[i:]);for range 1{continue Next};i+=w", unbounded},
		{"one arm", "if i==1{w:=width(p[i:]);i+=w}", unbounded},
		{"reused width", "w:=width(p[i:]);i+=w;i+=w", bounds},
		{"wrong suffix", "w:=width(p[1:]);i+=w", bounds},
		{"changed width", "w:=width(p[i:]);if i==1{w=0};i+=w", unbounded},
		{"reset", "w:=width(p[i:]);i+=w;i=0", unbounded},
		{"empty suffix", "w:=width(p[len(p):]);i+=w", unbounded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			label := ""
			if tc.name == "nested continue" {
				label = "Next:"
			}
			write(t, dir, "leaf/leaf.go", `package leaf
//go:noinline
func width(s []byte)int{return len(s)}
func Consume(p []byte)(int,error){
 i:=0
 `+label+`for i<len(p){`+tc.body+`}
 return i,nil
}`)
			write(t, dir, "main.go", cursorWorker)
			if tc.reject == "" {
				checkProfiles(t, dir, "4\n")
			} else {
				rejectProfilesWith(t, dir, tc.reject)
			}
		})
	}
}
