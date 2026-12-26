// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const roleSource = `package leaf
type Block[T any] struct { Source, Result []T; Count *int }
func New[T any](p []T, n int)*Block[T]{
 return &Block[T]{Result:make([]T,4097), Count:new(n), Source:p}
}
type Packet struct { Name string; Source []byte; Saved *int; Result []byte }
func Make(p []byte, k *int, name string) *Packet {
 return &Packet{Source:p, Saved:k, Result:make([]byte,4097), Name:name}
}
`

func TestRecordRoles(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", roleSource)
	write(t, dir, "relay/relay.go", `package relay
import "example.org/check/leaf"
func Total[T ~byte](p []T) int {
 b:=leaf.New(p,20)
 if len(b.Source)==0{return 0}
 b.Result[0]=b.Source[0]
 return *b.Count+int(b.Result[0])
}
func Change(p []byte,k *int,name string) int {
 b:=leaf.Make(p,k,name)
 if len(b.Source)==0{return 0}
 b.Result[0]=b.Source[0]
 *b.Saved++
 return int(b.Result[0])+len(b.Name)
}`)
	write(t, dir, "main.go", `package main
import "example.org/check/relay"
type digit byte
func main(){
 a:=make([]digit,2)
 a[0]=22
 b:=make([]byte,2)
 b[0]=22
 k:=new(int)
 *k=40
 if relay.Total(a)==42&&relay.Total(b)==42&&relay.Change(b,k,"go")==24&&*k==41&&a[0]==digit(b[0]){println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordRoleReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"live input", "out<-p;println(b.Source[0])"},
		{"loan transfer", "out<-b.Source;println(p[0])"},
		{"output twice", "out<-b.Result;out<-b.Result"},
		{"read after output", "out<-b.Result;println(b.Result[0])"},
		{"live projection", "q:=&b.Result[0];out<-b.Result;println(*q)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", roleSource)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func emit(out chan []byte){
 p:=make([]byte,4101)
 p[0]=21
 b:=leaf.New(p,21)
 b.Result[0]=b.Source[0]
 `+tc.body+`
}
func main(){c:=make(chan []byte,2);go emit(c);b:=<-c;println(b[0])}`)
			rejectProfiles(t, dir)
		})
	}
}

// Exchanging the fresh and borrowed fields preserves the signature but
// changes both bounds and transfer obligations.
func TestRecordRoleArchive(t *testing.T) {
	const head = `type Pair struct{ Input, Output []byte }
//go:noinline
func New(p []byte)*Pair{return &Pair{`
	checkStaleEffect(t, head+"p,make([]byte,2)}}", head+"make([]byte,2),p}}", "src:=make([]byte,1);b:=leaf.New(src);b.Output[1]=42;if b.Output[1]==42", "runtime.panicBounds")
}

// The two slice headers bound the same count only while their
// respective generations are still live. A copy of the count preserves
// the relation. A shortening write invalidates just the affected side.
func TestRecordRoleBounds(t *testing.T) {
	for _, tc := range []struct {
		name, body string
		valid      bool
	}{
		{"both", "return len(b.Result[:k])+len(b.Source[k:])", true},
		{"independent", "b.Result=b.Result[:0];return k+len(b.Source[k:])", true},
		{"shorter", "b.Result=b.Result[:0];return len(b.Result[k:])", false},
		{"branch", "if flag{b.Result=b.Result[:0]};return len(b.Result[k:])", false},
		{"loop", "v:=0;for range 2{v+=len(b.Result[k:]);b.Result=b.Result[:0]};return v", false},
		{"wrong header", "other:=make([]byte,0);return len(other[k:])", false},
		{"modified count", "if flag{k++};return len(b.Source[k:])", false},
		{"strict index", "return int(b.Source[k])", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", roleSource)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func run(p []byte,flag bool) int{
 b:=leaf.New(p,0)
 n:=copy(b.Result,b.Source)
 k:=n
 `+tc.body+`
}
func main(){
 p:=make([]byte,7)
 if run(p,true)==7&&run(nil,false)==0{println("ok")}
}`)
			if tc.valid {
				checkProfiles(t, dir, "ok\n")
			} else {
				rejectProfiles(t, dir)
			}
		})
	}
}

const sizedFrames = `package leaf
type Frame[T ~byte] struct { Input, Data, Spare []T; Seq *int }
func New[T ~byte](p []T,n,m int)*Frame[T]{
 return &Frame[T]{Input:p,Data:make([]T,n,m),Spare:make([]T,0,len(p)),Seq:new(n)}
}
type Pair struct { Input, Data []byte }
func Match(p []byte)*Pair{return &Pair{Input:p,Data:make([]byte,len(p))}}
`

func TestRecordDimensions(t *testing.T) {
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", sizedFrames)
	write(t, dir, "main.go", `package main
import "example.org/check/leaf"
type digit byte
func test(k int)bool{
 if k<0||k>8{return false}
 p:=make([]digit,5)
 b:=leaf.New(p,k,8)
 if len(b.Input)!=5||len(b.Data)!=k||cap(b.Data)!=8||cap(b.Spare)!=5||len(b.Spare)!=0||*b.Seq!=k{return false}
 return true
}
func main(){
 p:=make([]byte,4097)
 p[0]=41
 b:=leaf.Match(p)
 n:=copy(b.Data,b.Input)
 if n!=4097{return}
 b.Data[0]++
 if test(0)&&test(8)&&len(b.Data)==4097&&b.Data[0]==42&&p[0]==41{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordDimensionsReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"negative", "b:=leaf.New(p,-1,8)"},
		{"reversed", "b:=leaf.New(p,8,7)"},
		{"oversized", "b:=leaf.New(p,0,1<<60)"},
		{"unchecked", "b:=leaf.New(p,k,8)"},
		{"stale", "if k<0||k>8{return};k++;b:=leaf.New(p,k,8)"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", sizedFrames)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func size(k int){
 p:=make([]byte,4097)
 `+tc.body+`
 println(len(b.Data))
}
func main(){size(8)}`)
			rejectProfilesWith(t, dir, "cannot prove nonnegative slice length")
		})
	}
}
