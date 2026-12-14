// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestPointerTable(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Name string
type Dict map[Name]*int
func run(n int,s string)bool{
	m:=make(map[int]*int)
	for i:=range n {m[i]=cell(i)}
	for i:=range n {
		if p,ok:=m[i];ok {if *p!=i{return false}}else{return false}
		if i%2==0 {delete(m,i);delete(m,i)}
	}
	if len(m)!=n/2{return false}
	for i:=range n {
		if p:=m[i];p!=nil {if i%2==0 || *p!=i{return false}}else if i%2!=0{return false}
		p:=new(int);*p=i+1
		m[i]=p
	}
	for i:=range n {if p:=m[i];p!=nil {if *p!=i+1{return false}}else{return false}}
	clear(m)
	if len(m)!=0{return false}
	a:=make(Dict)
	k:=Name(s)
	a[k]=cell(1)
	a[""]=cell(3)
	a["abc"]=cell(2)
	if len(a)!=2{return false}
	if v,ok:=a[k];ok {if *v!=2{return false}}else{return false}
	delete(a,k)
	if v:=a[k];v!=nil{return false}
	b:=make(map[bool]*int)
	active:=len(a)==1
	b[active]=cell(4)
	b[false]=new(int)
	if v,ok:=b[true];ok{return *v==4}
	return false
}
func main(){if run(2048,"abc"){println("ok")}}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerTableReject(t *testing.T) {
	const table = "m:=make(map[int]*int);k:=1;p:=cell(42);"
	for _, tc := range []struct{ name, body string }{
		{"after transfer", "m[k]=p;_=*p"},
		{"duplicate", "m[k]=p;m[2]=p"},
		{"nil", "m[k]=nil;_=*p"},
		{"unchecked", "m[k]=p;_=*m[k]"},
		{"absent", "m[k]=p;if v:=m[0];v!=nil{}else{_=*v}"},
		{"delete during loan", "m[k]=p;if v,ok:=m[k];ok{delete(m,k);_=*v}"},
		{"replace during loan", "m[k]=p;if v:=m[k];v!=nil{m[k]=cell(3);_=*v}"},
		{"clear during loan", "m[k]=p;if v,ok:=m[k];ok{clear(m);_=*v}"},
		{"conditional move", "if k>0{m[k]=p};_=*p"},
		{"pending defer", "defer read(p);m[k]=p"},
		{"other entry", "m[k]=p;if v:=m[k];v!=nil{m[2]=v}"},
		{"move loan", "m[k]=p;if v,ok:=m[k];ok{q:=v;_=*q}"},
		{"capture", "m[k]=p;if v,ok:=m[k];ok{defer func(){_=*v}()}"},
		{"address", "m[k]=p;if v,ok:=m[k];ok{read(&*v)}"},
		{"return via loan", "m[k]=p;if v,ok:=m[k];ok{read(v)}"},
		{"invalidating parallel assignment", "m[k]=p;if v,ok:=m[k];ok{*v,m[k]=0,cell(2)}"},
		{"invalid disjunction", "m[k]=p;if v,ok:=m[2];!ok || *v==0{*v=1}"},
		{"different guard", "m[k]=p;if v,ok:=m[2];k==0 || !ok || *v==0{}"},
		{"borrowed", "m[k]=p;v:=cell(1);bad(v)"},
		{"stack", "n:=3;m[k]=&n;_=*p"},
		{"loop", "for range 2 {m[k]=p}"},
		{"absent test", "m[k]=p;if v,ok:=m[2];!ok && *v!=0{}"},
		{"guard disjunction", "m[k]=p;if v,ok:=m[2];ok || *v!=0{}"},
		{"late guard", "m[k]=p;if v,ok:=m[2];*v!=0 && ok{}"},
		{"assign after lookup", "m[k]=p;if v,ok:=m[k];ok{v=cell(2);_=*v}"},
		{"wrong guard", "m[k]=p;if v,ok:=m[2];!ok{_=*v}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			src := selectFactory + "func read(*int){}\n"
			if tc.name == "borrowed" {
				src += "func bad(p *int){m:=make(map[int]*int);i:=1;m[i]=p}\n"
			}
			write(t, dir, "main.go", src+"func main(){"+table+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership rejection: %v %s", err, out)
			}
		})
	}
}

func TestPointerTableGuard(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func main(){
	m:=make(map[int]*int)
	m[0]=cell(9)
	if p,ok:=m[0];ok && *p>0 && *p<10 {println("present")}
	if p,ok:=m[1];ok && *p!=0 {println("bad")}
	if p:=m[1];p!=nil && *p==1 {println("bad")}
	if p,ok:=m[0];!ok{return}else if *p!=9{return}
	if p:=m[0];p==nil{return}else if *p!=9{return}
	if p:=m[1];p==nil{println("absent")}else{_=*p}
}`)
	checkProfiles(t, dir, "present\nabsent\n")
}

func TestPointerTableWidths(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func small(n byte)*[3]byte{p:=new([3]byte);p[2]=n;return p}
func large(n byte)*[9]byte{p:=new([9]byte);p[8]=n;return p}
func main(){
	a:=make(map[int]*[3]byte)
	b:=make(map[int]*[9]byte)
	for i:=range 512 {a[i]=small(byte(i)); b[i]=large(byte(i))}
	for i:=range 512 {
		if p,ok:=a[i];!ok{return}else if p[2]!=byte(i){return}
		if p,ok:=b[i];!ok{return}else if p[8]!=byte(i){return}
		delete(a,i)
		delete(b,i)
		a[i+512]=new([3]byte)
		b[i+512]=new([9]byte)
	}
	for i:=range 512{
		if p,ok:=a[i+512];!ok{return}else if p[2]!=0{return}
		if p,ok:=b[i+512];!ok{return}else if p[8]!=0{return}
	}
	println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPointerTableExclusive(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Pair struct{ A,B int }
func main(){
	m:=make(map[int]*int)
	for i:=range 1024 {
		k:=i%17
		if p,ok:=m[k]; ok {
			*p++
		} else {
			m[k]=cell(1)
		}
	}
	total:=0
	for k:=range 17{
		if p,ok:=m[k]; !ok || *p<=0 {return} else {total+=*p;*p=0}
		if p:=m[k]; p==nil || *p!=0 {return} else {*p+=2}
		if p:=m[k];p!=nil && *p==2 {*p--}else{return}
	}
	pairs:=make(map[string]*Pair)
	pairs["key"]=new(Pair)
	if v,ok:=pairs["key"];ok{v.A=total;v.B++;v.A,v.B=v.B,v.A}
	if v:=pairs["key"];v!=nil && v.A==1 && v.B==1024 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}
