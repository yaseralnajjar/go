// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

const streamBuffer = `package stream
import "io"
type Buffer struct {
    Input io.Reader
    Data []byte
    Used int
    Err error
}
func (s *Buffer) Fill() (int,error) {
    if s.Used<0 || s.Used>len(s.Data){return 0,io.ErrShortBuffer}
    n,err:=s.Input.Read(s.Data[s.Used:])
    s.Used+=n
    s.Err=err
    return n,err
}
`

// The concrete type and the selector that demands its method occur
// in different dependencies. No call in the client names Read.
func TestRecordDispatch(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/buffer.go", streamBuffer)
	write(t, dir, "main.go", `package main
import ("example.org/check/stream";"strings";"io")
func main(){
    s:=stream.Buffer{Input:strings.NewReader("abc"),Data:make([]byte,8),Used:1}
    n,e:=s.Fill()
    if e!=nil||s.Err!=nil||n!=3||s.Used!=4||s.Data[1]!='a'||s.Data[3]!='c'{return}
    m,f:=s.Fill()
    if f!=io.EOF||s.Err!=io.EOF||m!=0||s.Used!=4{return}
    s.Used=-1
    k,g:=s.Fill()
    if k!=0||g!=io.ErrShortBuffer||s.Err!=io.EOF{return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordDispatchComposition(t *testing.T) {
	dir := setup(t)
	write(t, dir, "stream/buffer.go", `package stream
import "io"
type Pair struct { Input io.Reader; Data []byte; N int; Err error }
func (p *Pair) read(other *Pair)(int,error){
    if p.Err!=nil{return 0,p.Err}
    return p.Input.Read(other.Data)
}
func (p *Pair) Copy(dst *Pair) {
    n,e:=p.read(dst)
    dst.N,dst.Err=n,e
}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/stream";"strings";"io")
func main(){
    from:=stream.Pair{Input:strings.NewReader("abc"),Data:make([]byte,2)}
    to:=stream.Pair{Data:make([]byte,1)}
    from.Copy(&to)
    if to.N!=1||to.Err!=nil||to.Data[0]!='a'{return}
    from.Copy(&from)
    if from.N!=2||from.Err!=nil||from.Data[0]!='b'||from.Data[1]!='c'{return}
    from.Copy(&to)
    if to.N!=0||to.Err!=io.EOF{return}
    println("ok")
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRecordDispatchState(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type Operation interface{Apply(int)int}
type Add int
func(a Add) Apply(n int)int{return int(a)+n}
type Mul int
func(m Mul) Apply(n int)int{return int(m)*n}
type Fold struct{ Op Operation; Value int }
func(s *Fold) Update() int {next:=s.Op.Apply(s.Value);s.Value=next;return next}
func main(){
 s:=Fold{Op:Add(1),Value:6}
 a:=s.Update()
 s.Op=Mul(6)
 b:=s.Update()
 println(a,b,s.Value)
}`)
	checkProfiles(t, dir, "7 42 42\n")
}

func TestRecordDispatchReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"method value", "saved:=s.Input.Read;return saved(s.Data)"},
		{"deferred", "defer s.Input.Read(s.Data);return 0,nil"},
		{"concurrent", "go s.Input.Read(s.Data);return 0,nil"},
		{"unverified bound", "return s.Input.Read(s.Data[s.N:])"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "main.go", `package main
import ("io";"strings")
type State struct{ Input io.Reader; Data []byte; N int }
func(s *State) Read()(int,error){`+tc.body+`}
func run(n int){
 s:=State{Input:strings.NewReader("a"),Data:make([]byte,1),N:n}
 i,e:=s.Read()
 if e==nil{println(i)}
}
func main(){run(2)}`)
			rejectProfiles(t, dir)
		})
	}
}
