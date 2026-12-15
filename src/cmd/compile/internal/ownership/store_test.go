// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

func TestStoreCommitOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func next(v int)*int{
	if v==1 {println("one")}
	if v==2 {println("two")}
	if v==3 {println("three")}
	return cell(v)
}
func commit(){
	p:=cell(7); q:=cell(8)
	a:=[2]*int{p,q}
	i:=-1
	defer func(){if recover()!=nil && *p==1 && *q==8 && *a[0]==7 && *a[1]==8 {println("commit")}}()
	p,a[i],q=next(1),next(2),next(3)
}
func repeated(){
	p:=cell(7)
	a:=[]*int{p,p}
	i:=len(a)
	defer func(){if recover()!=nil && *p==2 && *a[0]==7 && *a[1]==7 {println("repeat")}}()
	p,p,a[i]=cell(1),cell(2),cell(3)
}
func receive(){
	c:=make(chan *int,2)
	c<-cell(1)
	p:=cell(2)
	c<-p
	var a [2]*int
	i:=len(a)
	defer func(){if recover()!=nil && len(c)==1 && a[1]==nil {println("receive")}}()
	a[i]=<-c
}
func main(){commit();repeated();receive()}`)
	checkProfiles(t, dir, "one\ntwo\nthree\ncommit\nrepeat\nreceive\n")
}

func TestStoreProofReject(t *testing.T) {
	const start = "p:=cell(7);a:=[]*int{p};i:=len(a);"
	const end = "defer func(){if recover()!=nil && *a[0]==7 {println(\"x\")}}();p,a[i]=cell(1),cell(2)"
	const queue = "c:=make(chan *int,1);"
	const receive = "var a [1]*int;i:=len(a);defer func(){if recover()!=nil && len(c)==0 && a[0]==nil{println(\"x\")}}();"
	for _, tc := range []struct{ name, body string }{
		{"index changed", start + "i=0;" + end},
		{"owner changed", start + "p=cell(8);" + end},
		{"aliased", start + "b:=a;_=b;" + end},
		{"handler writes", start + "defer func(){if recover()!=nil{*a[0]=8}}();p,a[i]=cell(1),cell(2)"},
		{"other capture", start + "defer func(){_=a}();" + end},
		{"effectful index", start + "_=i;defer func(){if recover()!=nil{_=*a[0]}}();a[*cell(1)]=cell(2)"},
		{"empty", queue + receive + "select{case a[i]=<-c:default:}"},
		{"overfull", queue + "c<-cell(1);c<-cell(2);" + receive + "a[i]=<-c"},
		{"already received", queue + "c<-cell(1);q:=<-c;_=*q;" + receive + "select{case a[i]=<-c:default:}"},
		{"multiple choices", queue + "c<-cell(1);" + receive + "select{case a[i]=<-c:case <-c:}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", selectFactory+"func main(){"+tc.body+"}")
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("expected ownership diagnostic: %v %s", err, out)
			}
		})
	}
}

// The saved arguments follow the status and captures. The frozen
// store destinations must still refer to their pre-commit owners.
func TestRecoveryStoreArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func main(){
    p:=cell(7)
    a:=[1]*int{p}
    i:=-1
    defer func(index int){
        if recover()!=nil&&index== -1&&*p==1&&*a[0]==7{println("commit")}
    }(i)
    p,a[i]=cell(1),cell(2)
}`)
	checkProfiles(t, dir, "commit\n")
}
