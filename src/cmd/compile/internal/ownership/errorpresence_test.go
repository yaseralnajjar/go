// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

// The payload contains both a borrowed input and another error. Neither
// may escape if the only observable result is success or failure.
func errorRecordPackage(t *testing.T) string {
	t.Helper()
	dir := setup(t)
	write(t, dir, "leaf/leaf.go", `package leaf
import "errors"
type Fault struct { Op, Path string; Err error }
func(e *Fault) Error() string {return e.Op+" "+e.Path+": "+e.Err.Error()}
func(e *Fault) Unwrap() error {return e.Err}
func Parse(s string)(int,error){
 if len(s)>0{
  err:=errors.ErrUnsupported
  return len(s),&Fault{Op:"parse",Path:s,Err:err}
 }
 return 0,nil
}`)
	write(t, dir, "mid/mid.go", `package mid
import "example.org/check/leaf"
func Try(s string)(int,error){return leaf.Parse(s)}
func Check(s string)(err error){
 _,err=Try(s)
 return
}
func Copy(s string)error{
 _,e:=Try(s)
 saved:=e
 e=nil
 return saved
}`)
	return dir
}

func TestErrorPresence(t *testing.T) {
	dir := errorRecordPackage(t)
	write(t, dir, "main.go", `package main
import ("example.org/check/mid";"errors")
func main(){
 var err error
 for i:=range 8 {
  s:=""
  if i%2==0{s="bad"}
  n,err:=mid.Try(s)
  if n!=len(s)||(err!=nil)!=(i%2==0){return}
  saved:=err
  saved,err=nil,saved
  if !errors.Is(saved,nil)||errors.Is(err,nil)!=(n==0){return}
  if e:=mid.Copy(s);(nil==e)!=(n==0){return}
 }
 err=mid.Check("bad")
 if err!=nil{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestRejectErrorPresence(t *testing.T) {
	dir := errorRecordPackage(t)
	for _, tc := range []struct{ name, body string }{
		{"message", `_,e:=mid.Try("x");if e!=nil{println(e.Error())}`},
		{"named", `e:=mid.Check("x");if e!=nil{println(e.Error())}`},
		{"copy", `e:=mid.Copy("x");y:=e;e=nil;if y!=nil{println(y.Error())}`},
		{"assign", `var e error;_,e=mid.Try("x");if e!=nil{println(e.Error())}`},
		{"swap", `e:=mid.Check("x");var y error;y,e=e,y;if y!=nil{println(y.Error())}`},
		{"loop", `var e error;for range 3{if e!=nil{println(e.Error())};e=mid.Check("x")}`},
		{"sentinel", `e:=mid.Copy("x");println(errors.ErrUnsupported==e)`},
		{"identity", `e:=mid.Check("x");var f error;println(e==f)`},
		{"unwrap", `e:=mid.Copy("x");println(errors.Is(e,errors.ErrUnsupported))`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write(t, dir, "main.go", `package main
import ("example.org/check/mid";"errors")
func main(){if errors.Is(errors.ErrUnsupported,nil){return};`+tc.body+`}`)
			if out, err := build(t, dir); err != nil {
				t.Fatal(err, out)
			}
			if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "presence-only error") {
				t.Fatalf("build: %v %s", err, out)
			}
		})
	}
}

func TestErrorRecordEvaluation(t *testing.T) {
	dir := setup(t)
	for _, value := range []string{`side()`, `s[0]`, `1/x`} {
		write(t, dir, "leaf/leaf.go", `package leaf
type Fault struct { Code byte }
func(e *Fault) Error()string{return "fault"}
func side()byte{println("called");return 1}
func Parse(s string,x byte)error{return &Fault{Code:`+value+`}}`)
		write(t, dir, "main.go", `package main
import "example.org/check/leaf"
func main(){e:=leaf.Parse("",0);println(e!=nil)}`)
		if out, err := build(t, dir); err != nil {
			t.Fatal(err, out)
		}
		if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") {
			t.Fatalf("%s: %v %s", value, err, out)
		}
	}
}

func TestStaleErrorPresence(t *testing.T) {
	const header = `type Fault struct{ Text string }
func(e *Fault)Error()string{return e.Text}
func New(s string)error{return &Fault{Text:s}}
func Check(x byte)error{if x==0{return nil};`
	checkStaleEffect(t, header+"return nil}", header+"return &Fault{Text:\"fault\"}}", `e:=leaf.Check(0);if e==nil||e.Error()=="fault"`, "presence-only error")
}
