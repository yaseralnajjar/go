// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const streamConstructor = streamBuffer + `
func create(input io.Reader, size int) *Buffer {
    return &Buffer{Data:make([]byte,size), Input:input}
}
func Default(input io.Reader)*Buffer{return create(input,3)}
func (s *Buffer) Read(dst []byte)(int,error){
    if s.Err!=nil{return 0,s.Err}
    if len(dst)==0{return 0,nil}
    n,e:=s.Input.Read(dst)
    s.Used+=n
    s.Err=e
    return n,e
}
`

func TestRecordInputBorrow(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/buffer.go", streamConstructor)
	write(t, dir, "adapter/open.go", `package adapter
import ("example.org/check/stream";"io")
func Open(r io.Reader)*stream.Buffer{return stream.Default(r)}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/adapter";"strings";"io")
func main(){
    s:=adapter.Open(strings.NewReader("abcdef"))
    n,e:=s.Fill()
    if n!=3||e!=nil||s.Data[0]!='a'||s.Data[2]!='c'{return}
    b:=make([]byte,6)
    k,f:=s.Read(b[1:1])
    if k!=0||f!=nil{return}
    j,g:=s.Read(b[1:4:4])
    if j!=3||g!=nil||b[0]!=0||b[1]!='d'||b[3]!='f'||b[4]!=0||s.Used!=6{return}
    m,h:=s.Read(b)
    if m!=0||h!=io.EOF||s.Err!=io.EOF{return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordInputOrder(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Operation interface{ Apply(int)int }
type Add int
func (a Add) Apply(x int)int{return x+int(a)}
func next(n *int)Add{*n++;return Add(*n)}
func value(n *int)int{*n++;return *n}
type State struct{ Left,Right,Again Operation; Value int }
func makeState(a Operation,v int,b Operation)*State{return &State{Right:b,Value:v,Left:a,Again:a}}
func main(){
 i:=0
 s:=makeState(next(&i),value(&i),next(&i))
 a:=s.Left.Apply(s.Value)
 b:=s.Right.Apply(s.Value)
 c:=s.Again.Apply(s.Value)
 println(i,a,b,c)
}`)
	checkProfiles(t, dir, "3 3 5 3\n")
}

func TestRecordInputCount(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
import ("io";"strings")
type State struct{Input io.Reader; Data []byte}
func newState(r io.Reader)*State{return &State{Input:r,Data:make([]byte,8)}}
func (s *State) Read(dst []byte)(int,error){
 n,e:=s.Input.Read(dst)
 dst=dst[:n]
 return len(dst),e
}
func main(){
 s:=newState(strings.NewReader("a"))
 b:=make([]byte,4)
 n,e:=s.Read(b)
 println(n,e==nil,b[0],len(b),s.Data[0])
}`)
	checkProfiles(t, dir, "1 true 97 4 0\n")
}

func TestRecordInputEscape(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"deferred borrower", "defer s.Input.Read(dst);return 0,nil"},
		{"worker borrower", "go s.Input.Read(dst);return 0,nil"},
		{"escaped view", "s.Data=dst;return 0,nil"},
		{"stale destination", "n,e:=s.Input.Read(dst);n++;dst=dst[:n];return len(dst),e"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("io";"strings")
type State struct {Input io.Reader; Data []byte}
func newState(r io.Reader)*State{return &State{Input:r,Data:make([]byte,8)}}
func (s *State) Read(dst []byte)(int,error){`+tc.body+`}
func main(){
 s:=newState(strings.NewReader("a"))
 b:=make([]byte,1)
 n,e:=s.Read(b)
 if e==nil{println(n,b[0],s.Data[0])}
}`)
			rejectProfiles(t, dir)
		})
	}
}
