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
		{"effects", `p:=makeItem(false,next());_=p.seq`},
		{"hidden", `a:=makeItem(false,1);b:=makeItem(true,next());_=a.seq;_=b.seq`},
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
