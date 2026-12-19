// Copyright 2026 The Go Authors. All rights reserved.
// Use of this source code is governed by a BSD-style
// license that can be found in the LICENSE file.

package ownership_test

import (
	"strings"
	"testing"
)

const messageSource = `package problem
type detail struct {text string}
func (e *detail) Error() string {return e.text}
func New(s string)error{return &detail{text:s}}
`

func TestErrorMessage(t *testing.T) {
	dir := setup(t)
	write(t, dir, "problem/problem.go", messageSource)
	write(t, dir, "main.go", `package main
import (
 "errors"
 "example.org/check/problem"
)
var calls int
func check(text string)bool{
 a:=errors.New(text)
 b:=errors.New(text)
 c:=problem.New(text)
 calls++
 return a!=nil&&nil!=b&&a==a&&a!=b&&a!=c&&a.Error()==text&&c.Error()==text
}
func main(){
 if !check("")||!check("test")||calls!=2{return}
 if problem.New("direct").Error()!="direct"{return}
 s:=make([]byte,4)
 s[0]='g';s[1]='o'
 msg:=string(s)
 a:=errors.New(msg)
 s[1]='x'
 if a!=nil&&len(a.Error())==4&&a.Error()[1]=='o'{println("ok")}
}`)
	checkProfiles(t, dir, "ok\n")
}

func TestErrorMessageReject(t *testing.T) {
	dir := setup(t)
	const main = `package main
import "example.org/check/problem"
func main(){e:=problem.New("test");if e.Error()=="test"{println("ok")}}
`
	for _, src := range []string{
		strings.Replace(messageSource, "return e.text", "println(e.text);return e.text", 1),
		strings.Replace(messageSource, "return e.text", `return "other"`, 1),
		strings.Replace(messageSource, "text:s", `text:"other"`, 1),
		strings.Replace(messageSource, "return &detail", "println(s);return &detail", 1),
		strings.Replace(messageSource, "return &detail", `if s==""{return nil};return &detail`, 1),
	} {
		write(t, dir, "problem/problem.go", src)
		write(t, dir, "main.go", main)
		rejectMessageProgram(t, dir, src)
	}
	write(t, dir, "problem/problem.go", messageSource)
	for _, body := range []string{
		"e=nil;_=e",
		"e=problem.New(\"other\");_=e",
		"p:=&e;_=*p",
		"other:=e;_=other.Error()",
		"f:=func()string{return e.Error()};_=f()",
		"defer e.Error()",
		"_=e;f:=problem.New;_=f(\"other\")",
		"_=e;problem.New(\"ignored\")",
		"_,ok:=e.(interface{Error()string});_=ok",
	} {
		write(t, dir, "main.go", strings.Replace(main, `if e.Error()=="test"{println("ok")}`, body, 1))
		rejectMessageProgram(t, dir, body)
	}
}

func rejectMessageProgram(t *testing.T, dir, src string) {
	t.Helper()
	if out, err := build(t, dir); err != nil {
		t.Fatalf("ordinary %s: %v %s", src, err, out)
	}
	if out, err := build(t, dir, "-ownership"); err == nil || !strings.Contains(out, "ownership:") || strings.Contains(out, "internal compiler error") {
		t.Errorf("expected rejection for %s: %v %s", src, err, out)
	}
}
