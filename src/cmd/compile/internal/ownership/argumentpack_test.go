// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import "testing"

// A forwarding package imports the original variadic declaration.
// Each call needs its own ordered set of concrete argument types, even
// when two calls have the same arity and the same types in another order.
func TestInterfaceArguments(t *testing.T) {
	dir := setup(t)
	write(t, dir, "report/report.go", `package report
import "strconv"
func Line(prefix string,args ...any) string {
 b:=make([]byte,0,8)
 b=append(b,prefix...)
 for _,arg:=range args{
  b=append(b,' ')
  switch x:=arg.(type){
  case int: b=strconv.AppendInt(b,int64(x),10)
  case string: b=append(b,x...)
  case bool: b=strconv.AppendBool(b,x)
  }
 }
 b=append(b,'\n')
 return string(b)
}`)
	write(t, dir, "adapter/adapter.go", `package adapter
import "example.org/check/report"
func Send(xs ...any)string{return report.Line("data",xs...)}`)
	write(t, dir, "main.go", `package main
import ("example.org/check/adapter";"example.org/check/report")
func main(){
 print(adapter.Send(23,"test",true))
 print(adapter.Send(false,-10,"value"))
 print(adapter.Send())
 print(report.Line("r","abc",-10))
}`)
	checkProfiles(t, dir, "data 23 test true\ndata false -10 value\ndata\nr abc -10\n")
}

func TestInterfaceArgumentCalls(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
type size interface{Len()int}
type a int
type b int
func(x a)Len()int{return int(x)}
func(x b)Len()int{return int(x)*2}
func sum(xs ...size)int{
 n:=0
 for i,v:=range xs{
  n+=v.Len()+i
 }
 return n+len(xs)+cap(xs)
}
func step(i int)int{println(i);return i}
func main(){
 println(sum(a(step(2)),b(step(3))),sum(b(1),a(4)),sum(),sum(nil...))
}`)
	checkProfiles(t, dir, "2\n3\n13 11 0 0\n")
}

func TestInterfaceArgumentReject(t *testing.T) {
	for _, tc := range []struct{ name, body string }{
		{"rebind", "xs=nil"},
		{"replace", "xs[0]=false"},
		{"alias", "ys:=xs;ys[0]=1"},
		{"address", "p:=&xs;*p=nil"},
		{"capture", "go func(){println(len(xs))}()"},
		{"mutate index", "for i,x:=range xs{i++;println(i);use(x)}"},
		{"mutate value", "for _,x:=range xs{x=3;use(x)}"},
		{"delayed", "for _,x:=range xs{defer use(x)}"},
		{"concurrent", "for _,x:=range xs{go use(x)}"},
		{"address value", "for _,x:=range xs{p:=&x;*p=0;use(x)}"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := setup(t)
			write(t, dir, "leaf/leaf.go", `package leaf
func use(x any){switch v:=x.(type){case int:println(v)}}
func Visit(xs ...any){`+tc.body+`}`)
			write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){leaf.Visit(1,2)}`)
			rejectProfiles(t, dir)
		})
	}
}

func TestInterfaceArgumentNestedRange(t *testing.T) {
	dir := setup(t)
	write(t, dir, "main.go", `package main
func sum(args ...any)int{
 n:=0
 for _,v:=range args{
  switch x:=v.(type){
  case string: for _,k:=range x{n+=int(k)}
  case int:n+=x
  }
 }
 return n
}
func main(){println(sum("AB",1),sum("Z",0,"a"))}
`)
	checkProfiles(t, dir, "132 187\n")
}
