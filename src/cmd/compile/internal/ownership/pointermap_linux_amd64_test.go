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

func TestPointerTableRelease(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"disjoint keys", `
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 if p,ok:=m[1];ok{
  m[2]=leaf.New(2)
  if q:=m[2];q!=nil{p[0]+=leaf.Read(q)}
  m[2]=leaf.New(3)
  delete(m,2)
  if leaf.Read(p)==3{println("pass")}
 }`, "1 2 3 -2 -3 write -1"},
		{"disjoint panic", `
 defer func(){if recover()!=nil{println("pass")}}()
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 if p:=m[1];p!=nil{m[2]=fail();println(leaf.Read(p))}`, "1 2 -2 write -1"},
		{"helper replacement", `
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 if p,ok:=m[1];ok{leaf.Bump(p);m[1]=leaf.New(leaf.Read(p))}
 if v:=m[1];v!=nil&&leaf.Read(v)==2{delete(m,1);println("pass")}`, "1 2 -1 -2 write"},
		{"helper panic", `
 defer func(){if recover()!=nil{println("pass")}}()
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 if p,ok:=m[1];ok{stop(p)}`, "1 write -1"},
		{"helper range", `
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 sum:=0
 for _,p:=range m{leaf.Bump(p);sum+=leaf.Read(p)}
 clear(m)
 if sum==2{println("pass")}`, "1 -1 write"},
		{"delayed guard", `
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 p,ok:=m[1]
 q:=leaf.New(2)
 if ok && p[0]+q[0]==3{delete(m,1);println("pass")}`, "1 2 -1 write -2"},
		{"panic before test", `
 defer func(){if recover()!=nil{println("pass")}}()
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 p,ok:=m[1]
 q:=fail()
 if ok{println(p[0]+q[0])}`, "1 2 -2 write -1"},
		{"separate guards", `
 m:=make(map[int]*leaf.Page)
 k:=1
 m[k]=leaf.New(1)
 p,ok:=m[k]
 if ok && p[0]==1{p[1]=2}
 n:=0
 q:=m[k]
 if q!=nil{n=q[1]}
 m[k]=leaf.New(3)
 delete(m,k)
 if n==2{println("pass")}`, "1 2 -1 -2 write"},
		{"panic after guard", `
 defer func(){if recover()!=nil{println("pass")}}()
 m:=make(map[int]*leaf.Page)
 m[1]=leaf.New(1)
 p,ok:=m[1]
 if ok{p[1]=1}
 m[1]=fail()`, "1 2 -2 write -1"},
		{"projected replacement", `
	m:=make(map[int]*leaf.Page)
	m[1]=leaf.New(1)
	p,ok:=m[1]
	if !ok{return}
	m[p[0]]=leaf.New(p[0]+1)
	if q:=m[1];q!=nil&&q[0]==2{delete(m,q[0]-1);println("pass")}`, "1 2 -1 -2 write"},
		{"branch release", `
	m:=make(map[int]*leaf.Page)
	for i:=range 3 {
		m[i]=leaf.New(i+1)
		if v,ok:=m[i];ok{
			switch i{
			case 0:
				delete(m,i)
			case 1:
				if v[0]!=2{return}
				m[i]=leaf.New(4)
			default:
				if v[0]!=3{return}
				delete(m,i)
			}
		}
	}
	if v:=m[1];v!=nil && v[0]==4{println("pass")}`, "1 -1 2 3 -2 4 -4 write -3"},
		{"branch unwind", `
	defer func(){if recover()!=nil{println("pass")}}()
	m:=make(map[int]*leaf.Page)
	m[1]=leaf.New(1)
	if v,ok:=m[1];ok {
		if v[0]==1 {m[1]=fail()} else {println(v[0])}
	}`, "1 2 -2 write -1"},
		{"packed replacement", `
 type Key struct{Class int8; ID int32}
 m:=make(map[Key]*leaf.Page)
 k:=Key{-128,2}
 m[k]=leaf.New(1)
 m[Key{-128,2}]=leaf.New(2)
 m[Key{-127,2}]=leaf.New(3)
 if v,ok:=m[k];ok{n:=v[0];delete(m,k);if n==2&&len(m)==1{println("pass")}}`, "1 2 -1 3 -2 write -3"},
		{"packed unwind", `
 defer func(){if recover()!=nil{println("pass")}}()
 m:=make(map[[2]int16]*leaf.Page)
 k:=[2]int16{-1,2}
 m[k]=leaf.New(1)
 m[[2]int16{-1,2}]=fail()`, "1 2 -2 write -1"},
		{"partial literal", `
	defer func(){if recover()!=nil{println("pass")}}()
	k:=1
	m:=map[int]*leaf.Page{k:leaf.New(1),2:fail(),3:leaf.New(3)}
	_=len(m)`, "1 2 -2 write -1"},
		{"range return", `
	m:=map[int]*leaf.Page{1:leaf.New(1),2:leaf.New(2)}
	for _,p:=range m{if p[0]!=0{println("pass");return}}`, "1 2 write -2 -1"},
		{"range panic", `
	defer func(){if recover()!=nil{println("pass")}}()
	m:=map[string]*leaf.Page{"k":leaf.New(1)}
	for k,p:=range m{if p[0]==len(k){panic(1)}}`, "1 write -1"},
		{"collision", `
	k:=1
	m:=map[int]*leaf.Page{k:leaf.New(1),1:leaf.New(2)}
	if v,ok:=m[k];ok{n:=v[0];delete(m,k);if n==2{println("pass")}}`, "1 2 -1 -2 write"},
		{"replace", `
	m:=make(map[int]*leaf.Page)
	k:=1
	m[k]=leaf.New(1)
	p:=leaf.New(2)
	m[2]=p
	m[k]=leaf.New(3)
	delete(m,2)
	delete(m,2)
	m[2]=leaf.New(4)
	clear(m)
	m[k]=leaf.New(5)
	if v,ok:=m[k];ok{if v[0]==5{println("pass")}}`, "1 2 3 -1 -2 4 -4 -3 5 write -5"},
		{"unwind", `
	defer func(){if recover()!=nil{println("pass")}}()
	m:=make(map[string]*leaf.Page)
	k:="a"
	m[k]=leaf.New(1)
	m["b"]=leaf.New(2)
	panic(1)`, "1 2 -2 -1 write"},
		{"failure", `
	defer func(){if recover()!=nil{println("pass")}}()
	m:=make(map[int]*leaf.Page)
	k:=1
	m[k]=leaf.New(1)
	m[k]=fail()`, "1 2 -2 write -1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary+`
func Read(p *Page)int{return p[0]}
func Bump(p *Page){p[0]++}
`)
			src := `package main
import "example.org/check/leaf"
func main(){` + tc.body + "}\n"
			if strings.Contains(tc.body, "stop(p)") {
				src += `func stop(p *leaf.Page){leaf.Bump(p);if p[0]==2{panic(1)}}`
			}
			if strings.Contains(tc.body, "fail()") {
				src += `func fail()*leaf.Page{p:=leaf.New(2);if p[0]==2{panic(1)};return p}`
			}
			write(t, dir, "main.go", src)
			compareOutputs(t, dir, "pass\n")
			checkUnwindTrace(t, dir, tc.events)
		})
	}
}

func TestPointerTableCancel(t *testing.T) {
	for _, tc := range []struct {
		name, resume, events string
		cells                int
	}{
		{"dead", "", "A B 1 2 3 -3 -2 -1 write -B -A", 0},
		{"live", "println(len(m))", "A B 1 2 3 write -3 -2 -1 -B -A", 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", relayLibrary)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(c chan int) {
	m:=make(map[int]*leaf.Page)
	for i:=range 3 {m[i]=leaf.New(i+1)}
	c<-len(m)
	<-c
	`+tc.resume+`
}
func main(){c:=make(chan int);go worker(c);v:=<-c;if v==3{println("pass")}}`)
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("build %v: %v %s", flags, err, out)
				}
				app := filepath.Join(dir, "app")
				checkWorkerPools(t, app, tc.cells, 0)
				checkOwnershipMappingTrace(t, app, tc.events, 16384, 16384, 16384)
			}
		})
	}
}

// Each invocation allocates 4 MiB of payloads. Repeated returns and
// unwinds must fit a budget that holds only a few such generations.
func TestPointerTableBudget(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", relayLibrary)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(stop bool)(ok bool){
	defer func(){if recover()!=nil{ok=true}}()
	m:=make(map[int]*leaf.Page)
	for i:=range 256{m[i]=leaf.New(i)}
	for i:=range 128{delete(m,2*i)}
	if len(m)!=128{return false}
	if stop{panic(1)}
	if p,found:=m[255];found && p[0]==255 {return true}
	return false
}
func main(){for i:=range 48{if !run(i%2==0){return}};println("ok")}`)
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("build %v: %v %s", flags, err, out)
		}
		cmd := testenv.Command(t, "sh", "-c", `ulimit -v 32768 && exec "$1"`, "sh", filepath.Join(dir, "app"))
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ok\n" {
			t.Fatalf("run %v: %v %q", flags, err, out)
		}
	}
}
