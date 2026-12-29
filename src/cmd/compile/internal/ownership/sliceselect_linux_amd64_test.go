// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
	"strings"
	"testing"
)

// The worker parks before main chooses a peer. A winning offer can
// already have been consumed when the sender resumes. Both the loser
// and every unused offer must be retired exactly once.
func TestSliceSelect(t *testing.T) {
	const values = `x:=make([]byte,8193)
 y:=make([]byte,9193)
 x=x[:8000]
 y=y[:9000]
 `
	const send = `select{case a<-x:ack<-len(y);case b<-y:ack<-len(x)}`
	const recv = `select{case p:=<-a:ack<-len(p);case q,ok:=<-b:if ok{ack<-len(q)}else{ack<-42}}`
	for _, tc := range []struct {
		name, worker, main, want string
		descriptors              int
	}{
		{"first", values + send, `p:=<-a;n:=<-ack;println(len(p),n)`, "8000 9000\n", 2},
		{"last", values + send, `q:=<-b;n:=<-ack;println(len(q),n)`, "9000 8000\n", 2},
		{"both", values + send, `n:=0;select{case p:=<-a:n=len(p);case q,ok:=<-b:if ok{n=len(q)}};other:=<-ack;println(n+other)`, "17000\n", 2},
		{"different windows", values + `select{case a<-x[2:5:6]:case b<-x[60:] :};ack<-len(y)`, `p:=<-a;n:=<-ack;println(len(p),n)`, "3 9000\n", 2},
		{"losing window", values + `select{case a<-x[2:5]:case b<-y[60:]:ack<-len(x)}`, `p:=<-b;n:=<-ack;println(len(p),n)`, "8940 8000\n", 2},
		{"whole and part", `x:=make([]byte,8193);select{case a<-x:case b<-x[1:]:}`, `p:=<-a;println(len(p))`, "8193\n", 2},
		{"withdraw windows", values + `select{case a<-x[:100]:case b<-y[200:]:}`, `println("done")`, "done\n", 2},
		{"highest bit", values + "select{" + strings.Repeat("case a<-x:", 63) + "case b<-x:};ack<-len(y)", `p:=<-b;n:=<-ack;println(len(p),n)`, "8000 9000\n", 64},
		{"all withdrawn", values + "select{" + strings.Repeat("case a<-x:case b<-y:", 32) + "}", `println("done")`, "done\n", 64},
		{"duplicate", values + `select{case a<-x:ack<-len(y);case a<-y:ack<-len(x)}`, `p:=<-a;n:=<-ack;println(len(p)+n)`, "17000\n", 2},
		{"same owner", values + `select{case a<-x:case b<-x:};ack<-len(y)`, `p:=<-a;n:=<-ack;println(len(p),n)`, "8000 9000\n", 2},
		{"word", values + `select{case a<-x:case b<-y:case <-ack:ack<-len(x)+len(y)}`, `ack<-1;n:=<-ack;println(n)`, "17000\n", 2},
		{"receive", recv, values + `b<-y;n:=<-ack;println(len(x),n)`, "8000 9000\n", 1},
		{"closed", recv, `close(b);n:=<-ack;println(n)`, "42\n", 0},
		{"sent nil", recv, `var x []byte;b<-x;n:=<-ack;println(n)`, "0\n", 1},
		{"discard", `select{case <-a:case <-b:};ack<-1`, values + `a<-x;n:=<-ack;println(len(y),n)`, "9000 1\n", 1},
		{"default", values + `select{case a<-x:case b<-y:default:ack<-len(x)+len(y)}`, `n:=<-ack;println(n)`, "17000\n", 0},
		{"cancel offers", values + send, `println("done")`, "done\n", 2},
		{"cancel sender", values + send, `p:=<-a;println(len(p))`, "8000\n", 2},
		{"cancel receiver", recv, values + `a<-x;println(len(y))`, "9000\n", 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func worker(a,b chan []byte,ack chan int){
 ack<-0
 `+tc.worker+`
}
func main(){
 a:=make(chan []byte)
 b:=make(chan []byte)
 ack:=make(chan int)
 go worker(a,b,ack)
 <-ack
 `+tc.main+`
}`)
			if tc.name == "closed" {
				// No message or backing allocation exists on either side.
				checkProfiles(t, dir, tc.want)
				return
			}
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				count := 0
				stats, err := readLedger(pipe, tc.want, func(g generation, _ uint64) {
					if g.size == 40 {
						count++
					}
				})
				if err != nil {
					return err
				}
				if count != tc.descriptors || stats.acquired != stats.released {
					return fmt.Errorf("descriptors %d, want %d, allocations %+v", count, tc.descriptors, stats)
				}
				return nil
			})
		})
	}
}

// A function whose only acquired owner starts as a nil slice still
// needs the frame audit for its other, shorter-lived allocations.
func TestZeroOwnerFrame(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func send(a chan<- []byte){
 var x,y []byte
 for i:=range 9000{x=append(x,byte(i));y=append(y,byte(i))}
 y=append(y,1)
 a<-x
}
func main(){
 a:=make(chan []byte)
 go send(a)
 p:=<-a
 println(len(p))
}`)
	checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
		stats, err := readLedger(pipe, "9000\n", func(generation, uint64) {})
		if err == nil && (stats.acquired != stats.released || stats.acquired < 3) {
			return fmt.Errorf("allocations %+v", stats)
		}
		return err
	})
}

// Calls and receives in a select send run on entry in source order.
// The worker may suspend with several earlier values still live.
func TestSliceOperands(t *testing.T) {
	const helpers = `package main
func data(n int) []byte {
 var b []byte
 for i:=range n {b=append(b,byte(i))}
 return b
}
func size(a,b []byte)int{return len(a)+len(b)}
func step(p *int,n int)int{*p=*p*10+n;return n}
`
	for _, tc := range []struct{ name, program, want string }{
		{"pipeline", `
func produce(a chan<- []byte){a<-make([]byte,1234);a<-data(10);a<-nil;a<-make([]byte,0)}
func forward(a <-chan []byte,b chan<- []byte){for range 4{b<- <-a}}
func main(){
 a:=make(chan []byte)
 b:=make(chan []byte)
 go produce(a)
 go forward(a,b)
 n:=size(<-b,<-b)
 p:=<-b
 q:=<-b
 println(n,p==nil,q==nil)
}`, "1244 true false\n"},
		{"order", `
func worker(a chan<- []byte,c,done chan<- int){
 i:=0;select{case a<-data(step(&i,1)):case c<-step(&i,2):case a<-data(step(&i,3)):default:done<-i}
}
func main(){
 a:=make(chan []byte);c:=make(chan int);done:=make(chan int)
 go worker(a,c,done)
 println(<-done)
}`, "123\n"},
		{"factory", `
func worker(a,b chan<- []byte,done chan<- int){
 done<-0
 select {case a<-make([]byte,12345):done<-1;case b<-data(9000):done<-2}
}
func main(){
 a:=make(chan []byte);b:=make(chan []byte);ack:=make(chan int)
 go worker(a,b,ack)
 <-ack
 println(len(<-b),<-ack)
}`, "9000 2\n"},
		{"receive order", `
func worker(a <-chan []byte,b chan<- []byte,done chan<- int){
 select {case b<- <-a:done<-1;case b<- <-a:done<-2}
}
func main(){
 a:=make(chan []byte);b:=make(chan []byte);ack:=make(chan int)
 go worker(a,b,ack)
 a<-data(9000);a<-data(7000)
 n:=len(<-b)
 i:=<-ack
 println(n+2000*i)
}`, "11000\n"},
		{"cancel during evaluation", `
func worker(a,b chan []byte) {
 select {case b<-make([]byte,8000):case b<- <-a:case b<- <-a:}
}
func main(){
 a:=make(chan []byte);b:=make(chan []byte)
 go worker(a,b)
 a<-make([]byte,9000)
 println("done")
}`, "done\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", helpers+tc.program)
			checkLedgerProfiles(t, dir, func(pipe io.Reader) error {
				stats, err := readLedger(pipe, tc.want, func(generation, uint64) {})
				if err == nil && (stats.acquired < 2 || stats.acquired != stats.released) {
					return fmt.Errorf("allocations %+v", stats)
				}
				return err
			})
		})
	}
}

func TestSliceOperandReject(t *testing.T) {
	for _, tc := range []struct{ name, worker, main string }{
		{"borrowed result", "p:=make([]byte,9000);a<-view(p)", "println(len(<-a))"},
		{"losing view", "p:=make([]byte,9000);select{case a<-view(p):case a<-make([]byte,32):}", "println(len(<-a))"},
		{"moved interior", "p:=make([]byte,9000);a<-p[1:];println(len(p))", "println(len(<-a))"},
		{"capacity", "a<-data(1000)", "println(cap(<-a))"},
		{"through call", "a<-data(1000)", "println(storage(<-a))"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
func view(b []byte)[]byte{return b[:]}
func storage(b []byte)int{return cap(b)}
func data(n int)[]byte{var b []byte;for i:=range n {b=append(b,byte(i))};return b}
func worker(a chan<- []byte){`+tc.worker+`}
func main(){a:=make(chan []byte);go worker(a);`+tc.main+`}`)
			rejectProfiles(t, dir)
		})
	}
}
