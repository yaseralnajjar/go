// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

func TestValueWorker(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

func f()    {}
func main() { go f() }`)
	checkProfiles(t, dir, "")
}

// The entry owns a copy of the argument even after its parent exits.
// A successful reply on the socket also proves the child ran.
func TestValueWorkerSnapshot(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "syscall"

type request struct {
	FD  int
	Add byte
}

func reply(r request) {
	p := make([]byte, 1)
	n, e := syscall.Read(r.FD, p)
	if n == 1 && e == nil {
		p[0] += r.Add
		syscall.Write(r.FD, p)
	}
	syscall.Close(r.FD)
}
func start(r request) {
	go reply(r)
}
func main() {
	pair, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return
	}
	r := request{FD: pair[1], Add: 1}
	go start(r)
	r.Add = 3
	p := make([]byte, 1)
	p[0] = 41
	n, e := syscall.Write(pair[0], p)
	if e != nil || n != 1 {
		return
	}
	k, f := syscall.Read(pair[0], p)
	println(k, f == nil, p[0], r.Add)
	syscall.Close(pair[0])
}`)
	checkProfiles(t, dir, "1 true 42 3\n")
}

// An unbounded worker must keep yielding even without communication.
// Timer and cancellation edges remain necessary in its callees.
func TestValueWorkerShutdown(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main

import "time"

func spin() {
	for {
	}
}
func wait(n int) { time.Sleep(time.Hour); println(n) }
func main() {
	for i := range 8 {
		go wait(i)
	}
	go spin()
	time.Sleep(time.Millisecond)
	println("done")
}`)
	checkProfiles(t, dir, "done\n")
}

func TestValueWorkerReject(t *testing.T) {
	dir := setup(t)
	for _, tc := range []struct{ name, source string }{
		{"pointer", "func f(x *int){println(*x)};func main(){x:=0;go f(&x)}"},
		{"defer", "func f(){};func main(){go f();defer f()}"},
		{"indirect", "func f(k int){};func main(){h:=f;go f(1);h(2)}"},
		{"recursive launch", "func f(){go f()};func main(){go f()}"},
		{"unwind", "func f(){panic(1)};func main(){defer func(){recover()}();go f()}"},
		{"mutation", "var n int;func f(){n++};func main(){go f()}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", "package main\n"+tc.source)
			rejectProfiles(t, dir)
		})
	}
}
