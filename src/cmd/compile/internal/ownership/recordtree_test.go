// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const recordTreeSource = `
type Branch struct{
 Label int
 Left,Right *Branch
 Slot *int
}
func New(label,n,unused int)*Branch{
 return &Branch{Label:label,Left:&Branch{Slot:new(n)},Right:&Branch{Label:label,Slot:new(n)},Slot:new(int)}
}`

func TestRecordTree(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"one", `
func main(){
 a:=New(2,40,0)
 *a.Left.Slot+=2
 if a.Label==2&&*a.Left.Slot==42&&*a.Right.Slot==40&&a.Right.Label==2&&*a.Slot==0{println("ok")}
}`},
		{"two", `
func main(){
 a:=New(0,11,1)
 b:=New(0,31,2)
 *a.Left.Slot=3
 *b.Right.Slot=4
 if *a.Left.Slot==3&&*b.Right.Slot==4&&*a.Right.Slot+*b.Left.Slot==42{println("ok")}
}`},
		{"argument order", `
func digit(s *int,d int)int{*s=*s*10+d;return *s}
func main(){
 var s int
 a:=New(digit(&s,1),digit(&s,2),digit(&s,3))
 if s==123&&a.Label==1&&*a.Left.Slot==12&&*a.Right.Slot==12{println("ok")}
}`},
		{"move", `
func main(){
 a:=New(0,40,0)
 l:=a.Left
 *l.Slot+=2
 if *l.Slot==42&&*a.Right.Slot==40{println("ok")}
}`},
		{"array", `
type Item struct{Data [3]*int}
func item(v int)*Item{return &Item{Data:[3]*int{2:new(v),0:new(2)}}}
func main(){
 a:=item(40)
 if *a.Data[0]+*a.Data[2]==42{println("ok")}
}`},
		{"scope", `
func main(){
 sum:=0
 for i:=range 7{
  a:=New(i,3,0)
  sum+=a.Label+*a.Left.Slot
 }
 if sum==42{println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+recordTreeSource+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecordTreeImport(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+recordTreeSource+`
func First(v int)int{n:=New(1,v,0);return *n.Left.Slot}`)
	write(t, dir, "middle/m.go", `package middle
import "example.org/check/leaf"
func Total(v int)int{
 n:=leaf.New(2,v,0)
 return n.Right.Label+*n.Left.Slot+leaf.First(v)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/middle"
import "example.org/check/leaf"
func main(){
 n:=leaf.New(3,20,0)
 if n.Label==3&&*n.Right.Slot==20&&middle.Total(20)==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordTreeReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"function value", "f:=New;fp:=&f;n:=(*fp)(0,42,0);println(n.Label)"},
		{"alias", "n:=New(0,42,0);q:=n;println(*q.Left.Slot,*n.Left.Slot)"},
		{"moved leaf", "n:=New(0,42,0);p:=n.Left.Slot;n.Right.Slot=p;println(*n.Left.Slot)"},
		{"cycle", "n:=New(0,42,0);n.Left.Left=n;println(n.Label)"},
		{"uninitialized", "n:=New(0,42,0);println(*n.Left.Left.Slot)"},
		{"identity", "n:=New(0,42,0);println(n.Left==n.Right)"},
		{"defer", "defer New(0,42,0)"},
		{"hidden replacement", "n:=New(0,42,0);n=New(1,0,0);println(n.Label)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+recordTreeSource+"\nfunc main(){"+tc.body+"}")
			rejectProfiles(t, dir)
		})
	}
}

func TestRecordTreeFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", "package main\n"+recordTreeSource+`
func step(trace *int, digit, fail int)int {
 *trace=10*(*trace)+digit
 if digit==fail {panic(1)}
 return digit
}
func attempt(fail int)(value int) {
 trace:=0
 defer func(){if recover()!=nil{value=trace}}()
 a:=New(step(&trace,1,fail),step(&trace,2,fail),step(&trace,3,fail))
 return trace+*a.Left.Slot+*a.Right.Slot+a.Label
}
func main(){
 if attempt(1)==1&&attempt(2)==12&&attempt(3)==123&&attempt(0)==128{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

const treeBuffer = `type Page struct{
 Id *int
 Data []byte
 Next *Page
}
func New(id int)*Page{
 return &Page{Id:new(id),Data:make([]byte,1,2), Next:&Page{Id:new(id),Data:make([]byte,2,4)}}
}
func Zero()*Page{return &Page{Id:new(int),Next:&Page{Id:new(42)}}}
`

func TestRecordTreeBuffer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+treeBuffer)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){
 p:=leaf.New(41)
 q:=leaf.New(0)
 z:=leaf.Zero()
 p.Data[0]=1
 p.Next.Data[1]=2
 a:=p.Next
 for i:=range 1000{a.Data=append(a.Data,byte(i))}
 *a.Id++
 if q.Data[0]==0&&q.Next.Data[1]==0&&*z.Id==0&&*z.Next.Id==42&&
  *p.Id==41&&*a.Id==42&&p.Data[0]==1&&a.Data[1]==2&&len(a.Data)==1002{
  println("ok")
 }
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordTreeArchive(t *testing.T) {
	const head = `type Page struct{Id *int; Data []byte}
//go:noinline
func New(id int)*Page{return &Page{Id:new(id), Data:make([]byte,`
	checkStaleEffect(t, head+"2)}}", head+"1)}}", "p:=leaf.New(41);p.Data[1]=1;if *p.Id+int(p.Data[1])==42", "runtime.panicBounds")
}

const pairBuffers = `
type Batch struct { Key, Value []byte }
func New()*Batch{return &Batch{Key:make([]byte,1,8),Value:make([]byte,1,8)}}
`

func TestRecordTreeBuffers(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", "package leaf\n"+pairBuffers)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func produce(out chan<- []byte){
	defer close(out)
	for i:=range 512{
		a:=leaf.New()
		a.Key[0]=byte(i)
		out<-a.Key
		a.Value[0]=byte(i+1)
		out<-a.Value
	}
}
func main(){
	out:=make(chan []byte,1)
	go produce(out)
	i:=0
	for b:=range out{
		if len(b)!=1 || cap(b)!=8 || b[0]!=byte((i+1)/2){return}
		i++
	}
	if i==1024{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordTreeBuffersReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"retained", "q:=a.Key[:];out<-a.Key;println(q[0])"},
		{"repeat", "out<-a.Key;out<-a.Value;out<-a.Key"},
		{"rebind", "a.Key=a.Value;out<-a.Key;out<-a.Value"},
		{"alias", "b:=a;out<-a.Key;println(b.Key[0])"},
		{"address", "p:=&a.Key[0];out<-a.Key;println(*p)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+pairBuffers+`
func emit(out chan<- []byte){defer close(out);a:=New();`+tc.body+`}
func main(){c:=make(chan []byte,3);go emit(c);for b:=range c{println(b[0])}}`)
			rejectProfiles(t, dir)
		})
	}
}
