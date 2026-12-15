// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// The transferred page belongs to the queue even after the producer
// unwinds. On an early return the scheduler must release the unread page.
func TestJoinedCloseLifetime(t *testing.T) {
	for _, tc := range []struct{ name, exit, drain, events string }{
		{"return", "return", `for p:=range c{if p[0]!=42{return}}`, "A B 1 -B -1 write -A"},
		{"goexit", `runtime.Goexit()`, `for p:=range c{if p[0]!=42{return}}`, "A B 1 -B -1 write -A"},
		{"recover", `panic(1)`, `for p:=range c{if p[0]!=42{return}}`, "A B 1 -B -1 write -A"},
		{"unread", `runtime.Goexit()`, "", "A B 1 -B write -1 -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			extra := ""
			if tc.exit == "runtime.Goexit()" {
				extra = `"runtime";`
			}
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import("sync";`+extra+`"example.org/check/leaf")
func main(){
	var wg sync.WaitGroup
	c:=make(chan *leaf.Page,1)
	wg.Go(func(){
		defer func(){if recover()!=nil{_=1}}()
		p:=leaf.New(42)
		c<-p
		`+tc.exit+`
	})
	wg.Wait()
	close(c)
	`+tc.drain+`
	println("pass")
}
`)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}
