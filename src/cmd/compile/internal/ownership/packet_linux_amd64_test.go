// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"fmt"
	"path/filepath"
	"strings"
	"testing"
)

const packetLeaf = `package leaf
type Item struct{
	Seq int
	Data []byte
}
func New()*Item{return &Item{Data:make([]byte,2,4)}}
`

const packetWorker = `package main
import "example.org/check/leaf"
type Sink interface{Count(int,[]byte)int}
type offset int
func (n offset) Count(v int,b []byte)int{if len(b)!=5{return -1};return int(n)+v+int(b[0])+int(b[1])+int(b[2])+int(b[4])}

func worker(in <-chan *leaf.Item, out chan<- int){
	var s Sink=offset(1)
	sum:=0
	for p:=range in{
		p.Data=append(p.Data,3,4)
		p.Data=append(p.Data,5)
		sum+=s.Count(p.Seq,p.Data)
	}
	out<-sum
}
`

func TestPacketTransfer(t *testing.T) {
	for _, n := range []int{0, 1, 7, 256} {
		t.Run(fmt.Sprint(n), func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/packet.go", packetLeaf)
			write(t, dir, "main.go", packetWorker+fmt.Sprintf(`
func main(){
	in:=make(chan *leaf.Item,%d)
	out:=make(chan int)
	for range 3{go worker(in,out)}
	for i:=range 512{
		p:=leaf.New()
		p.Seq=i
		p.Data[0]=byte(i)
		p.Data[1]=1
		in<-p
	}
	close(in)
	n:=0
	for range 3{n+= <-out}
	if n==511*256+255*256+10*512{println("ok")}
}`, n))
			checkProfiles(t, dir, "ok\n")
		})
	}
}

func TestPacketRelease(t *testing.T) {
	for _, tc := range []struct{ name, body, events string }{
		{"drain", "close(in);n:= <-out;if n==42{println(\"pass\")}", "A 1 B 2 -2 -1 -B write -A"},
		{"stop", "println(\"pass\")", "A 1 write -1 -A"},
		{"recover", "panic(7)", "A 1 write -1 -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", strings.Replace(packetLeaf, "2,4", "65537", 1))
			handler := ""
			if tc.name == "recover" {
				handler = `defer func(){if recover()!=nil{println("pass")}}()`
			}
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func consume(in <-chan *leaf.Item,out chan<- int){
	n:=0
	for p:=range in{
		p.Data=append(p.Data,2)
		n+=p.Seq+int(p.Data[0])+int(p.Data[65537])
	}
	out<-n
}
func main(){
	in:=make(chan *leaf.Item,1)
	out:=make(chan int)
	go consume(in,out)
	`+handler+`
	p:=leaf.New()
	p.Seq=39
	p.Data[0]=1
	in<-p
	`+tc.body+`
}`)
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

func TestPacketReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"use after send", "p:=leaf.New();in<-p;_=p.Data[0]"},
		{"second send", "p:=leaf.New();in<-p;in<-p"},
		{"move", "p:=leaf.New();q:=p;in<-p;_=q.Seq"},
		{"changed header", "p:=leaf.New();p.Data=p.Data[:1];in<-p"},
		{"header address", "p:=leaf.New();q:=&p.Data;in<-p;_=len(*q)"},
		{"late length", "p:=leaf.New();in<-p;_=len(p.Data)"},
		{"late clear", "p:=leaf.New();in<-p;clear(p.Data)"},
		{"late copy", "p:=leaf.New();in<-p;copy(p.Data,\"xx\")"},
		{"late range", "p:=leaf.New();in<-p;for _,v:=range p.Data{_=v}"},
		{"late argument", "p:=leaf.New();in<-p;read(p.Data)"},
		{"late view", "p:=leaf.New();in<-p;b:=p.Data;read(b)"},
		{"branch use", "p:=leaf.New();b:=p.Data;in<-p;if len(in)>0{clear(b)}"},
		{"backedge", "p:=leaf.New();b:=p.Data;for range 2{read(b);in<-p}"},
		{"same field", "p:=leaf.New();b:=p.Data;p.Data[1]++;read(b);in<-p"},
		{"out of bounds", "p:=leaf.New();b:=p.Data;b[2]=1;in<-p"},
		{"address of view", "p:=leaf.New();b:=p.Data;q:=&b;in<-p;read(*q)"},
		{"move through view", "p:=leaf.New();b:=p.Data;s:=b;in<-p;read(s)"},
		{"view captured", "p:=leaf.New();b:=p.Data;f:=func(){read(b)};in<-p;f()"},
		{"view deferred", "p:=leaf.New();b:=p.Data;defer read(b);in<-p"},
		{"view rebound", "p:=leaf.New();b:=p.Data;b=b[:1];in<-p;read(b)"},
		{"view launch", "p:=leaf.New();b:=p.Data;go read(b);in<-p"},
		{"view range", "p:=leaf.New();b:=p.Data;for _,v:=range b{p.Data[0]=v};in<-p"},
		{"view growth", "p:=leaf.New();b:=p.Data;b=append(b,0);in<-p"},
		{"retained backing", "p:=leaf.New();b:=p.Data;in<-p;_=b[0]"},
		{"retained element", "p:=leaf.New();b:=&p.Data[0];in<-p;_=*b"},
		{"producer growth", "p:=leaf.New();p.Data=append(p.Data,1);in<-p"},
		{"spare capacity", "p:=leaf.New();p.Data[2]=1;in<-p"},
		{"mixed factories", "p:=leaf.New();q:=leaf.Other();in<-p;in<-q"},
		{"nil", "p:=leaf.New();in<-p;in<-nil"},
		{"alias", "p:=leaf.New();other:=in;in<-p;close(other);close(in)"},
		{"another launch", "p:=leaf.New();in<-p;go consume(make(chan *leaf.Item))"},
		{"worker value", "p:=leaf.New();in<-p;f:=consume;fp:=&f;go (*fp)(in)"},
		{"closure", "p:=leaf.New();in<-p;f:=func()int{return p.Seq};_=f()"},
		{"identity", "p:=leaf.New();if p!=nil{in<-p}"},
		{"raw receive", "p:=leaf.New();in<-p;q:=<-in;_=q.Seq"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", packetLeaf+`func Other()*Item{return &Item{Data:make([]byte,1,4)}}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func read(b []byte)int{return len(b)}
func consume(c <-chan *leaf.Item){for p:=range c{_=p.Seq}}
func main(){
	in:=make(chan *leaf.Item,2)
	go consume(in)
	`+tc.body+`
}`)
			rejectProfiles(t, dir)
		})
	}
}

// A later operand panics after construction of the first owned field.
// Recovery must see an empty frame, including when the first field's
// backing allocation is retained by a synchronous borrower.
func TestPacketConstructionFailure(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/item.go", strings.Replace(packetLeaf, "2,4", "8193", 1))
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func invalid(s []byte)int{if len(s)>0{panic(1)};return 0}
func build(){
	p:=leaf.New()
	p.Data[0]=1
	p.Seq=invalid(p.Data)
	println("unreachable")
}
func main(){
	defer func(){if recover()!=nil{println("pass")}}()
	build()
	println("bad")
}`)
	checkProfiles(t, dir, "pass\n")
	for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
		if out, err := build(t, dir, flags...); err != nil {
			t.Fatalf("%v: %v %s", flags, err, out)
		}
		checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "1 -1 write", 8193)
	}
}

// The first acknowledgment proves that the receiver grew the buffer.
// On the second send it still owns the replacement and the inline array.
// Shutdown must retire both, including on the parent's panic edge.
func TestPacketBlockedWorker(t *testing.T) {
	for _, failure := range []bool{false, true} {
		dir := setup(t)
		write(t, dir, "leaf/item.go", strings.Replace(packetLeaf, "2,4", "65537", 1))
		handler, finish := "", "println(\"pass\")"
		if failure {
			handler = `defer func(){if recover()!=nil{println("pass")}}()`
			finish = "panic(1)"
		}
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func consume(in <-chan *leaf.Item,out chan<- int){
	for p:=range in{
		p.Data=append(p.Data,2)
		out<-int(p.Data[65537])
		out<-p.Seq
		println("bad")
	}
}
func main(){
	in:=make(chan *leaf.Item,1)
	out:=make(chan int)
	go consume(in,out)
	`+handler+`
	p:=leaf.New()
	p.Seq=7
	in<-p
	n:=<-out
	if n==2{`+finish+`}
}`)
		checkProfiles(t, dir, "pass\n")
		for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
			if out, err := build(t, dir, flags...); err != nil {
				t.Fatalf("%v: %v %s", flags, err, out)
			}
			checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), "A 1 B 2 write -2 -1 -B -A", 65552, 90112)
		}
	}
}

func TestPacketWorkerReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"valid", "_=p.Data[0]"},
		{"rebind", "p=leaf.New();_=p.Seq"},
		{"transfer through copy", "q:=p;other:=make(chan *leaf.Item,1);other<-q;_=p.Seq"},
		{"capture", "f:=func()int{return int(p.Data[0])};_=f()"},
		{"store", "saved=p.Data"},
		{"address", "q:=&p.Data;_=len(*q)"},
		{"alias after growth", "p.Data=append(p.Data,3,4,5);b:=p.Data;p.Data=append(p.Data,6);_=b[0]"},
		{"append during range", "for range p.Data{p.Data=append(p.Data,3)}"},
		{"deferred loan", "defer inspect(p.Data);p.Data=append(p.Data,3)"},
		{"send record", "other:=make(chan *leaf.Item,1);other<-p"},
		{"identity", "_=p==nil"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/item.go", packetLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func inspect(s []byte)int{return len(s)}
func consume(in <-chan *leaf.Item){
	var saved []byte
	for p:=range in{`+tc.body+`}
	_=len(saved)
}
func main(){
	in:=make(chan *leaf.Item,1)
	go consume(in)
	p:=leaf.New()
	in<-p
	close(in)
}`)
			if out, err := build(t, dir); err != nil {
				t.Fatalf("ordinary: %v %s", err, out)
			}
			if tc.name == "valid" {
				if out, err := build(t, dir, "-ownership"); err != nil {
					t.Fatalf("positive control: %v %s", err, out)
				}
				return
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
				t.Fatalf("want checked rejection: %v %s", err, out)
			}
		})
	}
}

// A record's original header resides in a heap object. Splitting it
// must preserve the ordinary append capacity on every iteration.
func TestPacketAppendCapacity(t *testing.T) {
	for _, initial := range []string{"0,1", "1,1", "0,4"} {
		dir := setup(t)
		write(t, dir, "leaf/item.go", strings.Replace(packetLeaf, "2,4", initial, 1))
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func consume(in <-chan *leaf.Item,out chan<- int){
	n:=0
	for p:=range in{
		p.Data=append(p.Data,1,2,3)
		n=64*n+cap(p.Data)
	}
	out<-n
}
func main(){
	in:=make(chan *leaf.Item,2)
	out:=make(chan int)
	go consume(in,out)
	for range 2{p:=leaf.New();in<-p}
	close(in)
	n:=<-out
	if n==65*8{println("grew")}else if n==65*4{println("kept")}else{println("unexpected")}
}`)
		want := "grew\n"
		if initial == "0,4" {
			want = "kept\n"
		}
		checkProfiles(t, dir, want)
	}
}

func TestPacketLocal(t *testing.T) {
	const source = `package main
type item struct{seq int;data []byte}
func makeItem()*item{return &item{data:make([]byte,65537,65538)}}
func reader(in <-chan *item,out chan<- int){
 n:=0
 for p:=range in{
  p.data=append(p.data,1)
  p.data=append(p.data,2)
  n+=p.seq+int(p.data[65536])+int(p.data[65537])+int(p.data[65538])
 }
 out<-n
}
func main(){
 in:=make(chan *item,1)
 out:=make(chan int)
 go reader(in,out)
 p:=makeItem()
 p.seq=38
 b:=p.data
 b[65536]=1
 in<-p
`
	for _, tc := range []struct{ name, end, events string }{
		{"drain", `close(in);n:=<-out;if n==42{println("pass")}`, "A 1 B 2 -2 -1 -B write -A"},
		{"stop", `println("pass")`, "A 1 write -1 -A"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", source+tc.end+"}")
			checkProfiles(t, dir, "pass\n")
			for _, flags := range [][]string{{"-ownership"}, {"-ownership", "-gcflags=all=-N -l"}} {
				if out, err := build(t, dir, flags...); err != nil {
					t.Fatalf("%v: %v %s", flags, err, out)
				}
				checkOwnershipMappingTrace(t, filepath.Join(dir, "app"), tc.events)
			}
		})
	}
}

func TestPacketLocalReject(t *testing.T) {
	for _, tc := range []struct{ name, factory, send string }{
		{"effect", `println("side effect");return &item{data:make([]byte,4)}`, `in<-p`},
		{"initializer", `return &item{seq:42,data:make([]byte,4)}`, `in<-p`},
		{"alias", `return &item{data:make([]byte,4)}`, `a:=p.data;in<-p;_=a[0]`},
		{"spare", `return &item{data:make([]byte,1,4)}`, `p.data[1]=1;in<-p`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
type item struct{seq int;data []byte}
func makeItem()*item{`+tc.factory+`}
func reader(in <-chan *item){for p:=range in{_=p.seq}}
func main(){in:=make(chan *item,1);go reader(in);p:=makeItem();`+tc.send+`;close(in)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestPacketProducer(t *testing.T) {
	for _, tc := range []struct{ name, fill string }{
		{"bulk", `copy(p.Data,"large");clear(p.Data);p.Seq=copy(p.Data,[]byte{19,21,99});if p.Data==nil || cap(p.Data)!=4 || len(p.Data)!=2{return}`},
		{"call", `p.Seq=fill(p.Data)`},
		{"range", `copy(p.Data,[]byte{19,21}); for _,v:=range p.Data{p.Seq+=int(v)};p.Seq-=38`},
		{"view", `b:=p.Data;p.Seq=fill(b);if len(b)!=2||cap(b)!=4{return}`},
		{"branch", `b:=p.Data;if i%2==0{p.Seq=copy(b,[]byte{19,21})}else{p.Seq=fill(b)}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/packet.go", packetLeaf)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"

func fill(b []byte)int{if len(b)!=2||cap(b)!=4{return -1};b[0]=19;b[1]=21;return 2}
func drain(in <-chan *leaf.Item,out chan<- int){
 sum:=0
 for p:=range in{
 if len(p.Data)!=2||cap(p.Data)!=4{sum--}
 sum+=p.Seq+int(p.Data[0])+int(p.Data[1])
 }
 out<-sum
}
func main(){
 in:=make(chan *leaf.Item,7)
 out:=make(chan int)
 for range 2{go drain(in,out)}
 for i:=range 256{
 _=i
 p:=leaf.New()
 `+tc.fill+`
 in<-p
 }
 close(in)
 a:= <-out
 b:= <-out
 if a+b==42*256{println("ok")}
}`)
			checkProfiles(t, dir, "ok\n")
		})
	}
}

// Neither a zero length nor unused capacity implies a nil backing
// array. Only the receiver may extend the original header.
func TestPacketEmptyView(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/packet.go", strings.Replace(packetLeaf, "[]byte,2,4", "[]byte,0,4", 1))
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func worker(in <-chan *leaf.Item,out chan<- int){
 n:=0
 for p:=range in{
 if p.Data!=nil && len(p.Data)==0 && cap(p.Data)==4{
 p.Data=append(p.Data,42)
 n+=int(p.Data[0])
 }
 }
 out<-n
}
func main(){
 in:=make(chan *leaf.Item)
 out:=make(chan int)
 go worker(in,out)
 p:=leaf.New()
 b:=p.Data
 if b==nil || len(b)!=0 || cap(b)!=4{return}
 in<-p
 close(in)
 if <-out==42{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

// A worker can receive an intact record on one channel and send a
// detached field from another record on a second channel. The two
// layouts are discovered at different points in lowering.
func TestPacketFieldTransfer(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", packetLeaf)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
`+treeBuffer+`
func split(in <-chan *leaf.Item, out chan<- []byte) {
	defer close(out)
	for p := range in {
		a := New(p.Seq)
		a.Next.Data[0] = p.Data[0]
		a.Next.Data[1] = byte(*a.Id)
		out <- a.Next.Data
	}
}
func main(){
	in := make(chan *leaf.Item, 1)
	out := make(chan []byte, 2)
	go split(in, out)
	p := leaf.New()
	p.Seq = 2
	p.Data[0] = 40
	in <- p
	close(in)
	sum := 0
	for data := range out {
		if len(data) != 2 || cap(data) != 4 {return}
		sum += int(data[0]) + int(data[1])
	}
	if sum == 42 {println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestPacketFieldReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"duplicate", "out<-p.Data; out<-p.Data"},
		{"length", "out<-p.Data; println(len(p.Data))"},
		{"write", "out<-p.Data; p.Data[0]=1"},
		{"move", "q:=p.Next; out<-q.Data; p.Next.Data[0]++"},
		{"borrow", "b:=p.Data[:2]; out<-p.Data; println(b[1])"},
		{"capture", "f:=func(){p.Data[0]++}; out<-p.Data; f()"},
		{"conflicting layouts", "out<-p.Data; out<-p.Next.Data"},
		{"replace", "p.Data=make([]byte,1,3); out<-p.Data"},
		{"grow", "p.Data=append(p.Data,1); out<-p.Data"},
		{"backedge", "for range 2{out<-p.Data}"},
		{"conditional", "if *p.Id!=0 {out<-p.Data}; out<-p.Data"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", "package main\n"+treeBuffer+`
func produce(out chan<- []byte){
	defer close(out)
	p:=New(42)
	`+tc.body+`
}
func main(){
	out:=make(chan []byte,2)
	go produce(out)
	for b:=range out{println(b[0])}
}`)
			rejectProfiles(t, dir)
		})
	}
}
