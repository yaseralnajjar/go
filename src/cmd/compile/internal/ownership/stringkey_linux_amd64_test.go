// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestStringKeyLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"overwrite", `m:=make(map[string]int)
			{x:=s+"";m[x]=1;m[x]+=2}
			if m[input]==3{println("pass")}`, "1 2 -1 write -2", []int{8193, 8193}},
		{"delete", `m:=make(map[string]int)
			{x:=s+"";m[x]=1}
			delete(m,input)
			if len(m)==0{println("pass")}`, "1 2 -1 -2 write", []int{8193, 8193}},
		{"literal first", `m:=make(map[string]int)
			m[input]=1
			{x:=s+"";m[x]++}
			if m[input]==2{println("pass")}`, "1 -1 write", []int{8193}},
		{"substring", `m:=make(map[string]int)
			{x:=s+s;if len(x)>8193{y:=x[8193:];m[y]=3}}
			if m[input]!=3{return}
			clear(m)
			println("pass")`, "1 2 -1 -2 write", []int{16386, 8193}},
		{"unwind", `defer func(){if recover()!=nil{println("pass")}}()
			m:=make(map[string]int)
			{x:=s+"";m[x]=1}
			if m[input]==1{panic(1)}`, "1 2 -1 write -2", []int{8193, 8193}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
const input="`+strings.Repeat("q", 8193)+`"
func run(s string){`+tc.body+`}
func main(){run(input)}`)
			compareOutputs(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build: %v %s", err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}

func TestStringKeyCancellation(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
const input="`+strings.Repeat("q", 8193)+`"
func worker(c chan int){
	m:=make(map[string]int)
	s:=input
	{x:=s+"";m[x]=42}
	c<-m[input]
	<-c
}
func main(){c:=make(chan int);go worker(c);if <-c==42{println("pass")}}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build: %v %s", err, out)
		}
		app := filepath.Join(dir, "app")
		checkOwnershipMappingTrace(t, app, "A B 1 2 -1 -2 write -B -A", 8193, 8193)
		checkWorkerPools(t, app, 0, 0)
	}
}

// Each round reuses all 64 keys, but the next generation has different
// bytes. At the final send, only the last 64 independent copies and
// the table should still be live. Cancellation must release all of them.
func TestStringKeyChurn(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func worker(c chan int) {
    m:=make(map[string]int)
    b:=make([]byte, 17)
    for round:=range 1<<14 {
        b[1]=byte(round)
        b[2]=byte(round>>8)
        for i:=range 64 {
            b[0]=byte(i)
            key:=string(b)
            m[key]=round+i
            m[key]++
        }
        if len(m)!=64 {c<-0;return}
        for i:=range 64 {
            b[0]=byte(63-i)
            key:=string(b)
            if m[key]!=round+64-i {c<-0;return}
            if round!=1<<14-1 {delete(m,key)}
        }
    }
    c<-len(m)
    <-c
    println(len(m))
}
func main(){
    c:=make(chan int)
    go worker(c)
    n:=<-c
    if n==64{println("pass")}
}`)
	compareOutputs(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		app := filepath.Join(dir, "app")
		checkOwnershipMappingTrace(t, app, "A B write -B -A")
		checkWorkerPools(t, app, 64, 1)
	}
}

func TestTableKeyLifetime(t *testing.T) {
	for _, tc := range []struct {
		name, body, events string
		sizes              []int
	}{
		{"add", `m:=make(map[string]int);m[words[0]]++;m[words[0]]+=2;if m[input]==3{println("pass")}`, "write", nil},
		{"store", `m:=make(map[string]int);m[array[0]]=4;delete(m,input);m[words[0]]=5;if m[input]==5{println("pass")}`, "write", nil},
		{"pointer", `m:=make(map[string]*int);p:=new(int);*p=7;m[words[0]]=p;delete(m,input);if len(m)==0{println("pass")}`, "write", nil},
		{"duplicate", `m:=make(map[string]int);{x:=s+"";m[x]=2};m[words[0]]++;if m[input]==3{println("pass")}`, "1 2 -1 write -2", []int{8193, 8193}},
		{"unwind", `defer func(){if recover()!=nil{println("pass")}}();m:=make(map[string]int);m[words[0]]=4;if m[input]==4{panic(1)}`, "write", nil},
		{"parameter", `m:=make(map[string]int);m[s]++;if m[input]==1{println("pass")}`, "1 write -1", []int{8193}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
const input="`+strings.Repeat("z", 8193)+`"
var words=[]string{input}
var array=[1]string{input}
//go:noinline
func run(s string){if len(words)==0{return};`+tc.body+`}
func main(){run(input)}`)
			compareOutputs(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events, tc.sizes...)
			}
		})
	}
}
