// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"io"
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
					if g.size == 32 {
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
