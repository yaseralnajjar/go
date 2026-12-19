// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const initializedRecordSource = `package main
type item struct{seq int;data []byte;flag bool;copy int}
func makeItem(flag bool,seq int)*item{
 return &item{flag:flag, data:make([]byte,1,2),copy:seq,seq:seq}
}
`

func TestRecordInitializers(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"local", `
func main(){
 n:=19
 a:=makeItem(true,n)
 n++
 b:=makeItem(false,n)
 a.data[0]=3
 if a.flag && !b.flag && a.seq==19&&a.copy==19&&b.seq==20&&b.copy==20&&a.data[0]==3&&b.data[0]==0{println("ok")}
}`},
		{"transfer", `
func read(in <-chan *item,out chan<- int){
 sum:=0
 for p:=range in {
  p.data=append(p.data,3)
  p.data=append(p.data,4)
  if p.flag&&p.copy==p.seq{
   sum+=p.seq+int(p.data[0])+int(p.data[2])
  }
 }
 out<-sum
}
func main(){
 c:=make(chan *item,4)
 d:=make(chan int)
 go read(c,d)
 for i:=range 257{
  flag:=i%2==0
  p:=makeItem(flag,i)
  p.data[0]=1
  c<-p
 }
 close(c)
 result:=<-d
 if result==129*(128+5){println("ok")}
}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", initializedRecordSource+tc.body)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestRecordInitializerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"alias", `f:=makeItem;p:=f(false,2);_=p.seq`},
		{"deferred", `defer makeItem(false,next())`},
		{"hidden", `a:=makeItem(false,1);f:=makeItem;b:=f(true,next());_=a.seq;_=b.seq`},
		{"after transfer", `c:=make(chan *item,1);go read(c);p:=makeItem(true,1);c<-p;_=p.seq;close(c)`},
		{"field address", `c:=make(chan *item,1);go read(c);p:=makeItem(true,1);a:=&p.data[0];c<-p;_=*a;close(c)`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", initializedRecordSource+`
func next()int{println("next");return 1}
func read(c <-chan *item){for p:=range c{_=p.seq}}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

const initializedPacket = `package leaf
type Packet struct{Seq int;Data []byte;Flag bool;Copy int}
//go:noinline
func New(flag bool,n int)*Packet{
 return &Packet{Flag:flag,Data:make([]byte,2,4),Copy:n,Seq:n}
}
`

func TestImportedRecordInitializer(t *testing.T) {
	for _, tc := range []struct{ name, leaf, imports, helpers, body string }{
		{"local", "", "", "", "n:=41;p:=leaf.New(true,n);n++;p.Data[0]=1;if p.Flag&&p.Seq==41&&p.Copy==41&&int(p.Data[0])+p.Seq==42{println(\"ok\")}"},
		{"defining package", `func Read(n int)int{p:=New(false,n);p.Data[0]=2;return p.Copy+int(p.Data[0])}`, "", "", "if leaf.Read(40)==42{println(\"ok\")}"},
		{"middle", "", "import \"example.org/check/mid\"", "", "if mid.More(40)==42{println(\"ok\")}"},
		{"transfer", "", "", `func worker(in <-chan *leaf.Packet,out chan<- int){
 n:=0
 for p:=range in{
  p.Data=append(p.Data,1,2,3)
  if p.Seq==p.Copy&&p.Flag{n+=p.Seq+int(p.Data[0])+int(p.Data[4])}
 }
 out<-n
}`, `in:=make(chan *leaf.Packet,4)
 out:=make(chan int)
 go worker(in,out)
 for i:=range 257{
  flag:=i%2==0
  p:=leaf.New(flag,i)
  b:=p.Data
  b[0]=1
  in<-p
 }
 close(in)
 n:= <-out
 if n==129*(128+4){println("ok")}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", initializedPacket+tc.leaf)
			write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func More(n int)int{p:=leaf.New(true,n);p.Data[1]=2;return p.Seq+int(p.Data[1])}`)
			write(t, dir, "main.go", "package main\nimport \"example.org/check/leaf\"\n"+tc.imports+"\ntype Item = leaf.Packet\n"+tc.helpers+"\nfunc main(){"+tc.body+"}")
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestImportedRecordInitializerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"indirect", "f:=leaf.New;p:=f(true,1);_=p.Seq"},
		{"deferred", "defer leaf.New(true,next())"},
		{"after send", "in:=make(chan *leaf.Packet,1);go worker(in);p:=leaf.New(true,1);in<-p;_=p.Copy;close(in)"},
		{"view after send", "in:=make(chan *leaf.Packet,1);go worker(in);p:=leaf.New(false,1);b:=p.Data;in<-p;_=b[0];close(in)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", initializedPacket)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func next()int{println("called");return 1}
func worker(in <-chan *leaf.Packet){for p:=range in{_=p.Seq}}
func main(){`+tc.body+`}`)
			rejectProfiles(t, dir)
		})
	}
}

// The initializer copies one argument twice and ignores another.
// Both calls must evaluate all three arguments exactly once, in order.
func TestRecordInitializerArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", `package leaf
type Packet struct{Seq int;Data []byte;Flag bool;Copy int}
func New(flag bool,n int,_ int)*Packet{
 return &Packet{Copy:n,Data:make([]byte,1,4),Seq:n,Flag:flag}
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func first(n *int)bool{*n=10*(*n)+1;return true}
func second(n *int)int{*n=10*(*n)+2;return 41}
func unused(n *int)int{*n=10*(*n)+3;return 1}
func worker(in <-chan *leaf.Packet,out chan<- int){
 sum:=0
 for p:=range in{if p.Seq==p.Copy&&p.Flag{sum+=p.Seq+1}}
 out<-sum
}
func local()bool{
 n:=0
 p:=leaf.New(first(&n),second(&n),unused(&n))
 return n==123&&p.Seq==41&&p.Copy==41&&p.Flag
}
func main(){
 if !local(){return}
 in:=make(chan *leaf.Packet,1)
 out:=make(chan int)
 go worker(in,out)
 n:=0
 p:=leaf.New(first(&n),second(&n),unused(&n))
 in<-p
 close(in)
 if <-out==42&&n==123{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordInitializerArchive(t *testing.T) {
	const head = `type Item struct{Seq int;Data []byte}
//go:noinline
func New(n int)*Item{return &Item{Seq:n,Data:make([]byte,`
	checkStaleEffect(t, head+"2)}}", head+"1)}}", "p:=leaf.New(41);p.Data[1]=1;if p.Seq+int(p.Data[1])==42", "runtime.panicBounds")
}
