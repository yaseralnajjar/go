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
		{"success observes literal", "p:=cell(1);a:=[]*int{p};i:=*p-1;defer func(){if recover()!=nil{println(1)}else{println(*a[0])}}();a[i]=cell(3)"},
		{"wrong guard", "p:=cell(1);a:=[]*int{p};i:=*p-1;defer func(){if recover()==nil && *a[0]==3 {println(1)}}();a[i]=cell(3)"},
		{"or guard", "p:=cell(1);a:=[]*int{p};i:=*p-1;defer func(){if recover()!=nil || *a[0]==3 {println(1)}}();a[i]=cell(3)"},
		{"second literal store", "p:=cell(1);a:=[]*int{p};i:=*p-1;j:=i+1;defer func(){if recover()!=nil && *a[0]==3 {println(1)}}();a[i],a[j]=cell(3),cell(4)"},
		{"wrong slot", "var a [2]*int;defer func(){if recover()==nil&&a[0]!=nil{println(*a[1])}}();a[0]=cell(1)"},
		{"nil edge", "var a [1]*int;defer func(){if recover()!=nil&&a[0]==nil{println(*a[0])}}();a[0]=cell(1)"},
		{"or edge", "var a [2]*int;defer func(){if recover()==nil&& (a[0]!=nil||a[1]!=nil){println(*a[0])}}();a[1]=cell(1)"},
		{"unguarded right", "var a [1]*int;defer func(){if recover()==nil&&(a[0]!=nil||*a[0]!=0){println(1)}}();a[0]=cell(1)"},
		{"read before guard", "var a [1]*int;defer func(){if recover()==nil&&*a[0]!=0&&a[0]!=nil{println(1)}}();a[0]=cell(1)"},
		{"guard expired", "var a [1]*int;defer func(){if recover()==nil&&a[0]!=nil{println(1)};println(*a[0])}();a[0]=cell(1)"},
		{"projected write", "var a [1]*int;defer func(){if recover()==nil&&a[0]!=nil{*a[0]=7}}();a[0]=cell(1)"},
		{"projected address", "var a [1]*int;defer func(){if recover()==nil&&a[0]!=nil{q:=&*a[0];println(*q)}}();a[0]=cell(1)"},
		{"saved reference", "var a [1]*int;defer func(){if recover()==nil&&a[0]!=nil{q:=a[0];println(*q)}}();a[0]=cell(1)"},
		{"large capture", "var a [17]*int;defer func(){if recover()==nil&&a[0]!=nil{println(*a[0])}}();a[0]=cell(1)"},
		{"slot dereference", "var a [1]*int;i:=0;defer func(){if recover()==nil{println(*a[0])}}();a[i]=cell(1)"},
		{"aliased index", "var a [1]*int;i:=0;q:=&i;*q=1;defer func(){if recover()!=nil && a[0]==nil {println(1)}}();a[i]=cell(1)"},
		{"oversized mask", "var a [65]*int;i:=0;defer func(){if recover()==nil && a[64]!=nil {println(1)}}();a[i]=cell(1)"},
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

func TestStoreDynamic(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func next(v int)*int{println(v);return cell(v)}
func commit(i int){
 p:=cell(7);q:=cell(8);a:=[2]*int{p,q}
 defer func(){if recover()!=nil && *p==1 && *q==8 && *a[0]==7 && *a[1]==8 {println("partial")} else {println(*p,*q)}}()
 p,a[i],q=next(1),next(2),next(3)
}
func repeat(n uint64){
 p:=cell(7);a:=[]*int{p,p};i:=n
 defer func(){if err:=recover();err!=nil && *p==1 && *a[0]==7 && *a[1]==7 {println("partial")} else {println(*p)}}()
 p,a[i],p=cell(1),cell(2),cell(3)
}
func receive(i int8){
 c:=make(chan *int,2); c<-cell(1);c<-cell(2)
 var a [2]*int
 defer func(){if recover()!=nil && len(c)==1 && a[1]==nil {println("receive")} else {println(len(c))}}()
 select{case a[i]=<-c:default:}
}
func main(){commit(-1);commit(0);commit(1);commit(2);repeat(0);repeat(1);repeat(2);repeat(1<<64-1);receive(-128);receive(1);receive(2)}`)
	checkProfiles(t, dir, "1\n2\n3\npartial\n"+strings.Repeat("1\n2\n3\n1 3\n", 2)+"1\n2\n3\npartial\n3\n3\npartial\npartial\nreceive\n1\nreceive\n")
}

func TestStorePartialInitialization(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func store(i int8,j uint64,k int) {
 var slots [64]*int
 p:=cell(7)
 defer func(){
    if recover()!=nil {println("partial")} else {println("success")}
    println(slots[0]!=nil,slots[1]!=nil,slots[63]==nil,*p)
 }()
 slots[i],p,slots[j],slots[k]=cell(1),cell(2),cell(3),cell(4)
}
func slice(i int) {
 slots:=make([]*int,2)
 defer func(){
    if recover()!=nil && nil!=slots[0] && nil==slots[1] {println("partial")} else if slots[1]!=nil {println("success")}
 }()
 slots[0],slots[i]=cell(1),cell(2)
}
func main(){
 store(-1,0,1)
 store(0,1<<64-1,1)
 store(63,0,64)
 store(63,63,63)
 store(1,0,1)
 slice(2)
 slice(1)
}`)
	checkProfiles(t, dir, "partial\nfalse false true 7\npartial\ntrue false true 2\npartial\ntrue false false 2\nsuccess\nfalse false false 2\nsuccess\ntrue true true 2\npartial\nsuccess\n")
}

// Compare every prefix of three indexed stores with ordinary Go.
// The first two stores may coincide. A failure on the third must
// preserve their effects and the intervening whole-owner replacement.
func TestStoreIndexMatrix(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
type Offset int64
func store(i Offset, j uint64, k int8) {
 p:=cell(7)
 var a [3]*int
 defer func(){
    if recover()!=nil {print("partial ")} else {print("done ")}
    if a[0]!=nil{print(*a[0]," ")}
    if a[1]==nil || *a[1]==2 {print("skip ")} else {print(*a[1]," ")}
    if !(a[2]==nil) && *a[2]>0 {print(*a[2]," ")}
    println(*p,a[0]!=nil,a[1]!=nil,a[2]!=nil)
 }()
 a[i],a[j],p,a[k]=cell(1),cell(2),cell(3),cell(4)
}
func main(){
 for i:=-2;i<=4;i++{
   for j:=-2;j<=4;j++{
     for k:=-2;k<=4;k++{
       store(Offset(i),uint64(j),int8(k))
     }
   }
 }
 store(-1<<63,1,2)
 store(1<<63-1,2,0)
 store(0,1<<64-1,1)
 store(2,1,-128)
 store(2,1,127)
}`)
	for _, flags := range [][]string{nil, {"-gcflags=all=-N -l"}} {
		out := compareAppendOutput(t, dir, flags...)
		if strings.Count(out, "\n") != 348 || strings.Count(out, "done ") != 27 {
			t.Fatalf("unexpected matrix output: %q", out)
		}
	}
}

func TestStoreProjectedValues(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", selectFactory+`
func acquire(v int)*int{
	if v<0{panic(1)}
	return cell(v)
}
func check(i,j,n int){
	a:=make([]*int,2)
	defer func(){
		if recover()!=nil {print("partial ")}
		if (a[0]!=nil && *a[0]>0) || (a[0]!=nil && *a[0]==0) {print(*a[0]," ")}
		if nil==a[1]{println("missing")}else{println(*a[1])}
	}()
	a[i],a[j]=cell(3),acquire(n)
}
func small(v uint8)*uint8{return new(v)}
func last(i int){
	var a [64]*uint8
	defer func(){
		if recover()==nil && a[63]!=nil {println(*a[63])}
	}()
	a[i]=small(255)
}
func main(){
	check(0,1,-1)
	check(0,1,0)
	check(0,0,4)
	check(1,5,6)
	last(63)
}`)
	checkProfiles(t, dir, "partial missing\n3 0\n4 missing\npartial 3\n255\n")
}
